package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/neueversion"
	"github.com/officialtaxz2/hostdeck/internal/outdir"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/update"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// Updates nachziehen: Hat der Hauptserver ein Update über den Leitstand
// eingespielt und läuft die neue Version (eingespielt.json), bringt er jeden
// erreichbaren Nebenserver mit älterer Version und gleicher Bauart auf
// dieselbe Version, einen nach dem anderen, mit der aufgehobenen Datei. Der
// Nebenserver prüft die Signatur selbst und hat seinen eigenen Rückweg.
// Jeder Server bekommt eine Version einmal von selbst; ging es schief, holt
// der Knopf „Alle auf Version X bringen“ es nach. Ist ein Server gerade
// beschäftigt oder nicht verbunden, versucht der Hauptserver es später
// wieder.

// followFile hält im Update-Ordner, was beim Nachziehen schon geschah.
const followFile = "nachziehen.json"

// Zustände eines Servers beim Nachziehen (dienst.UpdateFollow).
const (
	followSending = "sendet"         // Datei geht gerade hinüber
	followSent    = "gesendet"       // angenommen, der Server spielt ein
	followDone    = "fertig"         // lief schon mit der Version; nicht noch einmal von selbst
	followPlanned = "geplant"        // kommt von selbst (auch: wartet auf nächsten Versuch)
	followFailed  = "fehlgeschlagen" // nicht übernommen; Knopf
	followNoFile  = "datei-fehlt"    // keine Datei für seine Bauart
	followNewer   = "neuer"          // der Server ist neuer als der Hauptserver
	followManual  = "von-hand"       // Update des Hauptservers nicht als geglückt vermerkt
)

var (
	// followRetry: Pausen nach einem Versuch, der am Zustand des Servers
	// scheiterte (beschäftigt, Verbindung weg).
	followRetry = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	// followEvery: so oft sieht der Hauptserver nach, ob ein Server nachzuziehen ist.
	followEvery = time.Minute
	// followSettle: Frühestens so lange nach dem Senden gilt eine neue
	// Verbindung mit alter Version als gescheitertes Update; followGiveUp:
	// so lange ohne neue Version, dann auch ohne neue Verbindung.
	followSettle = 20 * time.Second
	followGiveUp = 10 * time.Minute
)

// followRec ist der Stand eines Servers in followFile.
type followRec struct {
	Version string    `json:"version"`
	State   string    `json:"zustand"`
	At      time.Time `json:"zeit"`
	Error   string    `json:"fehler,omitempty"`
	Tries   int       `json:"versuche,omitempty"`
	Next    time.Time `json:"naechster,omitzero"`
	// Manual: Der Knopf hat es angestoßen; es braucht dann nicht das
	// eingespielte Update des Hauptservers.
	Manual bool `json:"von_hand,omitempty"`
}

// follower zieht die Nebenserver nach.
type follower struct {
	Dir     string // Update-Ordner des Hauptservers
	Version string // laufende Version
	List    func() []verbund.Status
	// Kept ist die aufgehobene Update-Datei für eine Bauart.
	Kept func(arch string) (update.Header, bool)
	// Send bringt einen Server auf diese Version (verbundServers.Update).
	Send func(ctx context.Context, name string) (string, error)
	// Note schreibt ins Protokoll; level nicht leer: auch als Ereignis
	// (ueberwachung.Level…), bei Warnungen auch als Mitteilung.
	Note func(name, text, level string)
	Log  func(format string, args ...any)
	Now  func() time.Time

	mu      sync.Mutex
	recs    map[string]followRec
	loaded  bool
	sending string
	send    sync.Mutex // einer nach dem anderen
}

func (f *follower) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *follower) logf(format string, args ...any) {
	if f.Log != nil {
		f.Log(format, args...)
	}
}

func (f *follower) note(name, text, level string) {
	if f.Note != nil {
		f.Note(name, text, level)
	}
}

// load liest followFile einmal; f.mu ist gehalten.
func (f *follower) load() {
	if f.loaded {
		return
	}
	f.loaded = true
	f.recs = map[string]followRec{}
	b, err := os.ReadFile(filepath.Join(f.Dir, followFile))
	if err == nil {
		_ = json.Unmarshal(b, &f.recs)
	}
	if f.recs == nil {
		f.recs = map[string]followRec{}
	}
}

// save schreibt followFile; f.mu ist gehalten.
func (f *follower) save() {
	b, _ := json.Marshal(f.recs)
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		f.logf("Nachziehen: %v", err)
		return
	}
	if err := outdir.WritePrivate(filepath.Join(f.Dir, followFile), b); err != nil {
		f.logf("Nachziehen: %v", err)
	}
}

func (f *follower) rec(name string) (followRec, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.load()
	r, ok := f.recs[name]
	if ok && r.Version != f.Version {
		return followRec{}, false
	}
	return r, ok
}

func (f *follower) put(name string, r followRec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.load()
	r.Version = f.Version
	f.recs[name] = r
	f.save()
}

func (f *follower) drop(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.load()
	if _, ok := f.recs[name]; ok {
		delete(f.recs, name)
		f.save()
	}
}

// installed sagt, ob diese Version über den Leitstand eingespielt wurde und
// angelaufen ist: Erst dann zieht der Hauptserver von selbst nach, damit
// kein Nebenserver eine Version bekommt, die hier gleich wieder weicht.
func (f *follower) installed() bool {
	h, ok := readInstalled(f.Dir)
	return ok && h.Version == f.Version
}

func archOf(st verbund.Status) string {
	if st.Hello != nil && st.Hello.Arch != "" {
		return st.Hello.Arch
	}
	return st.Arch
}

// haveOf ist die Version eines Servers: aus dem Hallo, sonst (antwortet er
// seit dem Start dieses Dienstes nicht) aus seinem letzten Kurzstand.
func haveOf(st verbund.Status) string {
	if st.Hello != nil {
		return st.Hello.Version
	}
	var k struct {
		Version string `json:"version"`
	}
	if len(st.Stand) > 0 && json.Unmarshal(st.Stand, &k) == nil {
		return k.Version
	}
	return ""
}

func reachable(st verbund.Status) bool {
	return st.Hello != nil && (st.State == verbund.StateUp || st.State == verbund.StateUpdate)
}

// Check sieht nach einem Server gleich nach einer neuen Verbindung;
// renewed: Die Verbindung davor endete, weil HostDeck dort erneuert wurde.
func (f *follower) Check(ctx context.Context, name string, renewed bool) {
	for _, st := range f.List() {
		if st.Name == name {
			f.check(ctx, st, true, renewed)
			return
		}
	}
}

// CheckAll sieht nach allen Servern, einen nach dem anderen.
func (f *follower) CheckAll(ctx context.Context) {
	list := f.List()
	f.prune(list)
	for _, st := range list {
		if ctx.Err() != nil {
			return
		}
		f.check(ctx, st, false, false)
	}
}

// prune vergisst entkoppelte Server.
func (f *follower) prune(list []verbund.Status) {
	have := map[string]bool{}
	for _, st := range list {
		have[st.Name] = true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.load()
	changed := false
	for name := range f.recs {
		if !have[name] {
			delete(f.recs, name)
			changed = true
		}
	}
	if changed {
		f.save()
	}
}

// Run sieht regelmäßig nach, bis ctx endet.
func (f *follower) Run(ctx context.Context) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.CheckAll(ctx)
		}
	}
}

// check sieht nach einem Server. fresh: gleich nach einer neuen
// Verbindung; renewed: Sie folgt darauf, dass HostDeck dort erneuert wurde.
//
// Die Version im Hallo ist die des Programms auf der Platte des Servers.
// Nach dem Austausch zeigt sie die neue Version, auch solange der Dienst
// sie noch erprobt; nimmt er den Rückweg, wieder die alte. Deshalb bleibt
// der Eintrag nach dem Erfolg stehen („fertig“): Kommt die alte Version
// zurück, ist das ein Fehlschlag und kein Anlass, die Datei noch einmal zu
// schicken.
func (f *follower) check(ctx context.Context, st verbund.Status, fresh, renewed bool) {
	if !reachable(st) {
		return
	}
	name, have := st.Name, st.Hello.Version
	r, ok := f.rec(name)
	if have == f.Version {
		if ok && (r.State == followSent || r.State == followFailed) && st.Hello.Dienst {
			text := name + " läuft jetzt mit Version " + f.Version + " wie der Hauptserver"
			if r.State == followFailed {
				text = name + " läuft jetzt doch mit Version " + f.Version + " wie der Hauptserver"
			}
			r.State, r.Error, r.At = followDone, "", f.now()
			f.put(name, r)
			f.note(name, text, ueberwachung.LevelOK)
		}
		return
	}
	if !neueversion.Newer(have, f.Version) {
		return
	}
	if ok && (r.State == followSent || r.State == followDone) {
		// Nach dem Senden startet die alte Version dort nur noch beim
		// Rückweg neu: Eine Verbindung nach dem Erneuern mit alter Version
		// heißt „nicht übernommen“, ohne zu warten.
		waited := f.now().Sub(r.At)
		if r.State == followDone || renewed || fresh && waited >= followSettle || waited >= followGiveUp {
			r.State, r.Error = followFailed, name+" läuft mit Version "+have
			f.put(name, r)
			f.note(name, name+" hat Version "+f.Version+" nicht übernommen und läuft mit "+have+". Warum, steht im Protokoll von "+name+"; nochmal versuchen: Einstellungen › Updates, „Alle auf Version "+f.Version+" bringen“", ueberwachung.LevelWarn)
		}
		return
	}
	if ok && r.State == followFailed {
		return
	}
	if !f.installed() && !(ok && r.Manual) {
		return
	}
	arch := archOf(st)
	if h, kept := f.Kept(arch); !kept || h.Version != f.Version {
		if !ok || r.State != followNoFile {
			f.put(name, followRec{State: followNoFile, At: f.now(), Manual: r.Manual})
			f.note(name, name+" ("+arch+") braucht noch Version "+f.Version+": Für "+arch+" liegt hier keine Update-Datei. Lade sie unter Server › "+name+" hoch", ueberwachung.LevelWarn)
		}
		return
	}
	if ok && !r.Next.IsZero() && f.now().Before(r.Next) {
		return
	}
	f.sendTo(ctx, name, r)
}

// sendTo schickt die Datei; einer nach dem anderen.
func (f *follower) sendTo(ctx context.Context, name string, r followRec) {
	f.send.Lock()
	defer f.send.Unlock()
	// Inzwischen kann ein anderer Durchgang ihn erledigt oder einen Versuch
	// gemacht haben, nach dem erst später wieder einer dran ist.
	if cur, ok := f.rec(name); ok && (cur.State == followSent || cur.State == followFailed || cur.State == followDone || f.now().Before(cur.Next)) {
		return
	}
	f.mu.Lock()
	f.sending = name
	f.mu.Unlock()
	msg, err := f.Send(ctx, name)
	f.mu.Lock()
	f.sending = ""
	f.mu.Unlock()
	how := "von selbst nach dem Update des Hauptservers"
	if r.Manual {
		how = "mit „Alle auf Version " + f.Version + " bringen“"
	}
	switch {
	case err == nil:
		f.put(name, followRec{State: followSent, At: f.now(), Manual: r.Manual})
		f.note(name, "Update für "+name+" weitergereicht ("+how+"): "+msg, "")
	case transient(err):
		r.Tries++
		r.State, r.Error, r.At = followPlanned, err.Error(), f.now()
		r.Next = r.At.Add(followRetry[min(r.Tries, len(followRetry))-1])
		f.put(name, r)
		f.logf("Nachziehen: %s: %v; nächster Versuch %s", name, err, r.Next.Local().Format("15:04"))
	default:
		f.put(name, followRec{State: followFailed, At: f.now(), Error: err.Error(), Manual: r.Manual})
		f.note(name, "Update auf "+f.Version+" für "+name+" nicht eingespielt ("+how+"): "+err.Error(), ueberwachung.LevelWarn)
	}
}

// transient: Es lag am Zustand des Servers (beschäftigt, nicht verbunden,
// Leitung weg); ein späterer Versuch kann gehen. Lehnt der Server die
// Datei selbst ab (Signatur, Bauart, älter), bleibt es dabei.
func transient(err error) bool {
	var ce *verbund.CallError
	if !errors.As(err, &ce) {
		return true
	}
	switch ce.Code {
	case http.StatusConflict, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusTooManyRequests:
		return true
	}
	return false
}

// pending sagt, ob ein Update auf diese Version gerade eingespielt wird
// (der Kopf liegt noch neben dem Programm; markInstalled macht daraus
// eingespielt.json): Dann folgt das Nachziehen gleich.
func (f *follower) pending() bool {
	var h update.Header
	b, err := os.ReadFile(filepath.Join(f.Dir, "hostdeck"+headSuffix))
	return err == nil && json.Unmarshal(b, &h) == nil && h.Version == f.Version
}

// View sagt für jeden Nebenserver, der nicht die Version des Hauptservers
// hat, wie es mit dem Nachziehen steht.
func (f *follower) View() map[string]dienst.UpdateFollow {
	out := map[string]dienst.UpdateFollow{}
	auto := f.installed() || f.pending()
	f.mu.Lock()
	sending := f.sending
	f.mu.Unlock()
	for _, st := range f.List() {
		have := haveOf(st)
		if have == "" || have == f.Version {
			continue
		}
		v := dienst.UpdateFollow{Version: f.Version, Have: have, Arch: archOf(st), Reachable: reachable(st)}
		r, ok := f.rec(st.Name)
		switch {
		case sending == st.Name:
			v.State = followSending
		case !neueversion.Newer(have, f.Version):
			if neueversion.Newer(f.Version, have) {
				v.State = followNewer
			} else {
				continue // Testversionen: nichts zu vergleichen
			}
		case ok && (r.State == followSent || r.State == followFailed):
			v.State, v.Error = r.State, r.Error
			at := r.At
			v.At = &at
		case ok && r.State == followDone:
			// Lief schon mit der Version und ist wieder zurück; der nächste
			// Durchgang meldet es.
			v.State, v.Error = followFailed, st.Name+" läuft mit Version "+have
			at := r.At
			v.At = &at
		default:
			h, kept := f.Kept(v.Arch)
			switch {
			case !kept || h.Version != f.Version:
				v.State = followNoFile
			case auto || ok && r.Manual:
				v.State = followPlanned
				if ok && r.Error != "" {
					v.Error = r.Error
					if !r.Next.IsZero() {
						next := r.Next
						v.Next = &next
					}
				}
			default:
				// Das Einspielen hier ist nicht als geglückt vermerkt: nur
				// mit dem Knopf.
				v.State = followManual
			}
		}
		out[st.Name] = v
	}
	return out
}

// All bringt alle Nebenserver, die es brauchen und können, auf diese
// Version (Knopf „Alle auf Version X bringen“): Es gibt neue Versuche frei
// und schickt die Dateien nacheinander im Hintergrund. Der Text sagt, was
// passiert.
func (f *follower) All(ctx context.Context) (string, error) {
	var run, later, skip []string
	for _, st := range f.List() {
		have := haveOf(st)
		if have == "" || have == f.Version || !neueversion.Newer(have, f.Version) {
			continue
		}
		arch := archOf(st)
		if h, ok := f.Kept(arch); !ok || h.Version != f.Version {
			skip = append(skip, st.Name+" (keine Update-Datei für "+arch+")")
			continue
		}
		if r, ok := f.rec(st.Name); ok && r.State == followSent && f.now().Sub(r.At) < followGiveUp {
			continue // spielt gerade ein
		}
		f.put(st.Name, followRec{State: followPlanned, At: f.now(), Manual: true})
		if reachable(st) {
			run = append(run, st.Name)
		} else {
			later = append(later, st.Name)
		}
	}
	sort.Strings(run)
	sort.Strings(later)
	if len(run) == 0 && len(later) == 0 {
		if len(skip) > 0 {
			return "", errors.New("Gerade lässt sich kein Server nachziehen: " + strings.Join(skip, ", ") + ".")
		}
		return "", errors.New("Alle Nebenserver haben schon Version " + f.Version + " oder spielen sie gerade ein.")
	}
	var parts []string
	if len(run) > 0 {
		go f.CheckAll(context.WithoutCancel(ctx))
		parts = append(parts, joinNames(run)+" "+map[bool]string{true: "bekommt", false: "bekommen nacheinander"}[len(run) == 1]+" Version "+f.Version+"; jeder prüft die Signatur selbst.")
	}
	if len(later) > 0 {
		parts = append(parts, joinNames(later)+" "+map[bool]string{true: "antwortet", false: "antworten"}[len(later) == 1]+" gerade nicht und "+map[bool]string{true: "bekommt", false: "bekommen"}[len(later) == 1]+" Version "+f.Version+", sobald "+map[bool]string{true: "er", false: "sie"}[len(later) == 1]+" wieder da "+map[bool]string{true: "ist", false: "sind"}[len(later) == 1]+".")
	}
	text := strings.Join(parts, " ")
	if len(skip) > 0 {
		text += " Nicht dabei: " + strings.Join(skip, ", ") + "."
	}
	return text, nil
}

func joinNames(n []string) string {
	if len(n) < 2 {
		return strings.Join(n, "")
	}
	return strings.Join(n[:len(n)-1], ", ") + " und " + n[len(n)-1]
}
