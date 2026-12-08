package dienst

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/hinweise"
	"github.com/officialtaxz2/hostdeck/internal/melden"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/sitzung"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// Mehrere Server (Plan „Mehrere Server“, Etappe 1). Auf dem Hauptserver
// führt der Dienst die Liste der Nebenserver und reicht Aufträge aus dem
// Browser mit ?server=NAME über das Gespräch weiter. Auf einem Nebenserver
// nimmt er Aufträge des Hauptservers an, die „hostdeck gespraech“ als root
// mit dessen Namen schickt.

// ViaLeitstand ist der Weg einer Anfrage, die der Hauptserver über das
// Gespräch schickt.
const ViaLeitstand = "Leitstand"

// Servers ist der Verbund auf dem Hauptserver.
type Servers interface {
	// Self ist der Name dieses Servers in der Liste.
	Self() string
	List() []verbund.Status
	Offers() []verbund.Offer
	Has(name string) bool
	// Forward reicht einen Auftrag aus dem Browser weiter.
	Forward(w http.ResponseWriter, r *http.Request, name, from string)
	// Pair koppelt mit Adresse und Root-Passwort (Weg im Browser).
	Pair(ctx context.Context, req PairRequest, in backup.Input, out io.Writer) int
	// Command legt eine Kopplung mit Befehl an.
	Command(name, host string, port int) (PairCommand, error)
	DropOffer(name string) error
	// Connect verbindet eine Kopplung mit Befehl, sobald der Befehl drüben
	// lief.
	Connect(ctx context.Context, name string, in backup.Input, out io.Writer) int
	// Unpair entkoppelt; remove nimmt HostDeck drüben auch weg. Der Text
	// sagt, was passiert ist.
	Unpair(ctx context.Context, name string, remove bool) (string, error)
	Recheck(name string) bool
	// Update bringt einen Server auf die Version dieses Servers.
	Update(ctx context.Context, name string) (string, error)
	// Follow sagt je Nebenserver mit anderer Version, wie es mit dem
	// Nachziehen auf die Version dieses Servers steht.
	Follow() map[string]UpdateFollow
	// UpdateAll bringt alle Nebenserver, die es brauchen, nacheinander im
	// Hintergrund auf die Version dieses Servers; der Text sagt, wen.
	UpdateAll(ctx context.Context) (string, error)
	// Key ist der Fingerabdruck des Schlüssels dieses Hauptservers.
	Key() string
	// Open schickt einen internen Auftrag ohne Zeitgrenze und gibt die
	// Antwort zum Lesen zurück (Projekt verschieben).
	Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error)
}

// UpdateFollow ist der Stand eines Nebenservers beim Nachziehen auf die
// Version des Hauptservers.
type UpdateFollow struct {
	Version string `json:"version"` // die des Hauptservers
	Have    string `json:"hat"`
	Arch    string `json:"arch,omitempty"`
	// State: sendet, gesendet (spielt ein), geplant (kommt von selbst),
	// fehlgeschlagen, datei-fehlt (keine Datei für seine Bauart), neuer
	// (der Nebenserver ist neuer als der Hauptserver) oder von-hand (das
	// Update des Hauptservers ist nicht als geglückt vermerkt; nur der
	// Knopf zieht nach).
	State     string     `json:"zustand"`
	Error     string     `json:"fehler,omitempty"`
	At        *time.Time `json:"zeit,omitempty"`
	Next      *time.Time `json:"naechster,omitempty"`
	Reachable bool       `json:"erreichbar"`
}

// PairRequest ist ein Koppeln im Browser.
type PairRequest struct {
	Name     string `json:"name"`
	Host     string `json:"adresse"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"benutzer,omitempty"`
	Password string `json:"passwort"`
	// GitAccess: nach dem Koppeln den Git-Zugang von root mitgeben.
	GitAccess bool `json:"git_zugang,omitempty"`
}

// PairCommand ist der Befehl für den Nebenserver.
type PairCommand struct {
	Command string    `json:"befehl"`
	Code    string    `json:"code"`
	Until   time.Time `json:"gilt_bis"`
}

// ServerPage ist die Antwort auf GET /api/server.
type ServerPage struct {
	Self    string           `json:"selbst"`
	Key     string           `json:"schluessel,omitempty"`
	Servers []verbund.Status `json:"server"`
	Offers  []verbund.Offer  `json:"offen"`
	Job     *BackupJob       `json:"auftrag,omitempty"`
	JobName string           `json:"auftrag_server,omitempty"`
	// Neben: Dieser Server ist selbst ein Nebenserver (Notausgang).
	Neben *NebenInfo `json:"nebenserver,omitempty"`
	// Stand ist der Kurzstand dieses Servers für seine Zeile.
	Stand *Kurzstand `json:"stand,omitempty"`
	// Follow: Nebenserver, die noch nicht die Version dieses Servers haben.
	Follow map[string]UpdateFollow `json:"nachziehen,omitempty"`
	// Git: was dieser Server als Git-Zugang weitergeben kann; nil: nichts.
	Git *GitAccessInfo `json:"git_zugang,omitempty"`
}

// NebenInfo sagt im Notausgang eines Nebenservers, zu welchem
// Hauptserver er gehört.
type NebenInfo struct {
	Haupt   string    `json:"hauptserver"`
	Name    string    `json:"name,omitempty"`
	Since   time.Time `json:"seit"`
	Pending bool      `json:"offen,omitempty"`
}

// ---------- Anmeldung über das Gespräch ----------

type leitstandKey struct{}

// leitstand erkennt einen Auftrag des Hauptservers: Er kommt von root
// (hostdeck gespraech), trägt dessen Namen, und dieser Server ist mit genau
// diesem Hauptserver gekoppelt und bestätigt. Andere Benutzer des Servers
// und die Website können die Kopfzeile nicht setzen, weil nur root zählt.
func (d *Dienst) leitstand(r *http.Request) (string, bool) {
	h := r.Header.Get(verbund.HeaderLeitstand)
	if h == "" || d.Neben == nil {
		return "", false
	}
	if uid, ok := r.Context().Value(ctxKey{}).(int); !ok || uid != d.AdminUID {
		return "", false
	}
	n := d.Neben()
	if n == nil || n.Code != "" || n.Haupt != h || !verbund.ValidName(h) {
		return "", false
	}
	return h, true
}

// fromLeitstand lässt nur Aufträge des Hauptservers durch.
func (d *Dienst) fromLeitstand(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(leitstandKey{}).(string); !ok {
			writeJSON(w, http.StatusForbidden, apiError{Error: "Das darf nur der Hauptserver."})
			return
		}
		next(w, r)
	}
}

// serveLeitstand bedient einen Auftrag des Hauptservers. Anmeldung und
// Bestätigung hat der Hauptserver geprüft.
func (d *Dienst) serveLeitstand(w http.ResponseWriter, r *http.Request, haupt string, next http.HandlerFunc) {
	if !verbund.Allowed(r.URL.Path) {
		writeJSON(w, http.StatusForbidden, apiError{Error: "Diesen Auftrag nimmt ein Nebenserver nicht an."})
		return
	}
	now := d.now()
	info := sitzung.Info{Created: now, Seen: now, Via: ViaLeitstand, Gate: "Leitstand " + haupt, Confirmed: now.Add(time.Minute)}
	ctx := context.WithValue(r.Context(), sessionKey{}, info)
	ctx = context.WithValue(ctx, leitstandKey{}, haupt)
	next(w, r.WithContext(ctx))
}

// forwardTo reicht einen Auftrag mit ?server=NAME an einen Nebenserver.
// false: Er gilt für diesen Server.
func (d *Dienst) forwardTo(w http.ResponseWriter, r *http.Request, confirmed bool) bool {
	name := r.URL.Query().Get("server")
	if name == "" {
		return false
	}
	if d.Verbund == nil {
		if d.Neben != nil && d.Neben() != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "Dieser Server ist ein Nebenserver; andere Server zeigt der Leitstand des Hauptservers."})
			return true
		}
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(name) + "“ gibt es hier nicht."})
		return true
	}
	if name == d.Verbund.Self() {
		return false
	}
	if !d.Verbund.Has(name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(name) + "“ gibt es hier nicht."})
		return true
	}
	gate, addr := visitor(r)
	if confirmed && r.Method == http.MethodPost {
		// Schritte mit Passwort stehen auch hier im Protokoll: wer was
		// ausgelöst hat. Was drüben geschah, steht drüben.
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Auftrag an " + name + ": " + clip(r.URL.Path), Addr: addr, Gate: gate})
	}
	d.Verbund.Forward(w, r, name, addr)
	return true
}

// ---------- Kurzstand ----------

// Kurzstand ist der kleine Stand eines Servers für die Seite Server und
// die Übersicht des Hauptservers: GET /api/kurzstand, auf jedem Server.
type Kurzstand struct {
	Version   string  `json:"version"`
	Arch      string  `json:"arch,omitempty"`
	Host      string  `json:"rechner,omitempty"`
	System    string  `json:"system,omitempty"`
	Cores     int     `json:"kerne,omitempty"`
	RAM       int64   `json:"ram_gesamt,omitempty"`
	CPU       float64 `json:"cpu"` // % aller Kerne
	RAMUsed   int64   `json:"ram"` // Byte
	DiskTotal int64   `json:"platte_gesamt,omitempty"`
	DiskUsed  int64   `json:"platte"` // Byte auf /
	// Containers und Running zählen Container, Projects die Projekte mit
	// Containern.
	Containers int `json:"container"`
	Running    int `json:"laufen"`
	Projects   int `json:"projekte"`
	// Alerts sind die laufenden Warnungen, die nicht bewusst so gelassen
	// sind.
	Alerts []KurzAlert `json:"warnungen"`
	// Backup ist die Stufe des Backups (ok, idle, warn, err).
	Backup     string     `json:"backup,omitempty"`
	BackupAt   *time.Time `json:"backup_zuletzt,omitempty"`
	Haupt      string     `json:"hauptserver,omitempty"`
	MeasuredAt *time.Time `json:"stand_von,omitempty"`
	// Groups sind die Projekte und Container dieses Servers mit Zustand
	// und Verbrauch, für Übersicht und Projekte des Hauptservers (Spalte
	// und Gruppe je Server). null: Docker antwortet nicht; [] heißt
	// Docker läuft, aber ohne Projekte (deshalb ohne omitempty).
	Groups []KurzGruppe `json:"gruppen"`
	// DockerMissing sagt, warum Docker mit Compose nicht bereit ist (auch
	// wenn nur Compose fehlt und gruppen deshalb da ist); leer: bereit
	// oder unbekannt. Die Übersicht zeigt dann „Docker einrichten“.
	DockerMissing string `json:"docker_fehlt,omitempty"`
}

// KurzGruppe ist ein Projekt, ein Container allein oder die Server eines
// Panels im Kurzstand: Wort und Stufe aus dem Betrieb (eine Quelle), dazu
// Prozessor und Arbeitsspeicher jetzt.
type KurzGruppe struct {
	Key     string `json:"schluessel"`
	Name    string `json:"name"`
	Word    string `json:"wort"`
	Level   string `json:"stufe"`
	Text    string `json:"text,omitempty"`
	Total   int    `json:"gesamt"`
	Running int    `json:"laufen"`
	// Relevant zählt die Container, die laufen sollen (ohne erledigte Jobs
	// und nie gelaufene); danach richten sich Starten und Stoppen.
	Relevant int      `json:"relevant"`
	CPU      *float64 `json:"cpu,omitempty"`
	Mem      int64    `json:"speicher,omitempty"`
	Managed  bool     `json:"verwaltet,omitempty"`
}

// MaxKurzGruppen begrenzt die Gruppen im Kurzstand; der Hauptserver holt
// ihn alle 30 Sekunden.
const MaxKurzGruppen = 200

// kurzGruppen liest die Gruppen aus dem Betrieb, mit kurzer Frist.
func (d *Dienst) kurzGruppen() []KurzGruppe {
	if d.Containers == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := d.Containers.List(ctx)
	if err != nil {
		return nil
	}
	by := map[string]*KurzGruppe{}
	out := make([]KurzGruppe, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		if len(out) == MaxKurzGruppen {
			break
		}
		out = append(out, KurzGruppe{Key: g.Key, Name: g.Name, Word: g.Word, Level: g.Level, Text: g.Text, Total: g.Total, Running: g.Running, Relevant: g.Relevant(), Managed: g.Managed})
	}
	for i := range out {
		by[out[i].Key] = &out[i]
	}
	for _, c := range snap.Containers {
		k, _ := betrieb.GroupKey(c)
		g := by[k]
		if g == nil {
			continue
		}
		g.Mem += c.Mem
		if c.CPU != nil {
			v := *c.CPU
			if g.CPU != nil {
				v += *g.CPU
			}
			g.CPU = &v
		}
	}
	return out
}

// KurzAlert ist eine Warnung im Kurzstand.
type KurzAlert struct {
	Key   string `json:"schluessel,omitempty"`
	Level string `json:"stufe"`
	Title string `json:"titel"`
	Text  string `json:"text,omitempty"`
	Link  string `json:"link,omitempty"`
	// Topic: Eintrag der Seitenleiste, unter dem die Warnung auf ihrem
	// Server zählt (hinweise.TopicOf).
	Topic string `json:"thema,omitempty"`
	// Since: seit wann, bei Warnungen der Überwachung; sonst leer.
	Since *time.Time `json:"seit,omitempty"`
}

func (d *Dienst) kurzstand() Kurzstand {
	k := Kurzstand{Version: d.Version, Alerts: []KurzAlert{}, Groups: d.kurzGruppen(), DockerMissing: d.dockerMissing()}
	if d.Machine != nil {
		m := d.Machine()
		k.Arch, k.Host, k.System = m.Arch, m.Host, m.System
	}
	if d.Neben != nil {
		if n := d.Neben(); n != nil {
			k.Haupt = n.Haupt
		}
	}
	if d.Monitor == nil {
		k.Alerts = d.kurzAlerts(nil)
		return k
	}
	s := d.Monitor.Snapshot()
	k.MeasuredAt = s.At
	k.Cores, k.RAM = s.Info.Cores, s.Info.RAMTotal
	k.CPU = s.Values[ueberwachung.KeyCPU]
	k.RAMUsed = int64(s.Values[ueberwachung.KeyRAM])
	// Die Platte des Systems: / oder, wo / nicht messbar ist (etwa ein
	// overlay), die am nächsten an / eingehängte.
	best := ""
	for _, disk := range s.Info.Disks {
		if best == "" || disk.Mount == "/" || (best != "/" && len(disk.Mount) < len(best)) {
			best, k.DiskTotal, k.DiskUsed = disk.Mount, disk.Total, disk.Used
		}
	}
	projects := map[string]bool{}
	for _, c := range s.Info.Containers {
		k.Containers++
		if c.State == "running" {
			k.Running++
		}
		if c.Project != "" {
			projects[c.Project] = true
		}
	}
	k.Projects = len(projects)
	if a := s.Alerts; a != nil {
		k.Backup, k.BackupAt = a.Backup.Level, a.Backup.At
	}
	k.Alerts = d.kurzAlerts(s.Alerts)
	return k
}

// kurzAlerts sind die Warnungen dieses Servers, wie er sie selbst zählt:
// rot und gelb aus den Hinweisen (Überwachung, Sicherheit, neue Version,
// Bestandsaufnahme), nicht was du bewusst so gelassen hast. Der
// Hauptserver zählt sie für diesen Server genauso (Regel der Warnungen).
// Ohne Hinweise bleiben die Warnungen der Überwachung.
func (d *Dienst) kurzAlerts(a *ueberwachung.RulesView) []KurzAlert {
	out := []KurzAlert{}
	since := map[string]time.Time{}
	if a != nil {
		for _, x := range a.Active {
			since[x.Key] = x.Since
		}
	}
	at := func(key string) *time.Time {
		if t, ok := since[key]; ok && !t.IsZero() {
			return &t
		}
		return nil
	}
	if d.Hints != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		rep := d.Hints.Hints(ctx)
		cancel()
		for _, h := range rep.Hints {
			if h.Level != hinweise.Err && h.Level != hinweise.Warn {
				continue
			}
			out = append(out, KurzAlert{Key: h.Key, Level: h.Level, Title: h.Title, Text: h.Text, Link: h.Link, Topic: h.Topic, Since: at(h.Key)})
		}
	} else if a != nil {
		for _, x := range a.Active {
			if x.Accepted != nil {
				continue
			}
			out = append(out, KurzAlert{Key: x.Key, Level: x.Level, Title: x.Title, Text: x.Text, Link: x.Link, Topic: hinweise.TopicOf(x.Key, x.Link), Since: at(x.Key)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Level == ueberwachung.LevelErr && out[j].Level != ueberwachung.LevelErr
	})
	return out
}

func (d *Dienst) handleKurzstand(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.kurzstand())
}

// ---------- Seite Server (Hauptserver) ----------

func (d *Dienst) serverPage(from int) ServerPage {
	k := d.kurzstand()
	p := ServerPage{Servers: []verbund.Status{}, Offers: []verbund.Offer{}, Stand: &k}
	if d.Neben != nil {
		if n := d.Neben(); n != nil {
			// Nur das Nötige: Prüfsumme und Schlüssel bleiben auf dem Server.
			p.Neben = &NebenInfo{Haupt: n.Haupt, Name: n.Name, Since: n.Since, Pending: n.Code != ""}
		}
	}
	if d.Verbund == nil {
		return p
	}
	p.Self, p.Key = d.Verbund.Self(), d.Verbund.Key()
	p.Servers = d.Verbund.List()
	p.Git = d.gitAccessInfo()
	if f := d.Verbund.Follow(); len(f) > 0 {
		p.Follow = f
	}
	if o := d.Verbund.Offers(); o != nil {
		p.Offers = o
		for i := range p.Offers {
			p.Offers[i].Code = "" // nur die Prüfsumme; trotzdem nicht hinaus
		}
	}
	d.mu.Lock()
	p.Job = runSnapshot(d.srun, from)
	p.JobName = d.sname
	d.mu.Unlock()
	return p
}

func (d *Dienst) handleServers(w http.ResponseWriter, r *http.Request) {
	from, _ := strconv.Atoi(r.URL.Query().Get("ab"))
	writeJSON(w, http.StatusOK, d.serverPage(from))
}

// pairBlocked sagt, warum hier gerade nicht gekoppelt werden kann.
func (d *Dienst) pairBlocked() string {
	if d.Verbund == nil {
		if d.Neben != nil && d.Neben() != nil {
			return "Dieser Server ist selbst ein Nebenserver. Server koppelst du im Leitstand des Hauptservers."
		}
		return "Server koppeln geht hier nicht."
	}
	if why := d.copyBlocked("Server koppeln"); why != "" {
		return why
	}
	if d.Replaced != nil && d.Replaced() != nil {
		return "Dieser Server ist durch einen neuen abgelöst. Server koppelst du im Leitstand des neuen Servers."
	}
	return ""
}

// checkPairName prüft Name und Adresse für eine neue Kopplung.
func (d *Dienst) checkPairName(name, host string, port int) string {
	switch {
	case !verbund.ValidName(name):
		return "Der Name darf nur Kleinbuchstaben, Ziffern und Bindestriche enthalten (höchstens 32 Zeichen), etwa power oder mini."
	case name == d.Verbund.Self():
		return "„" + name + "“ heißt schon dieser Server. Wähle einen anderen Namen."
	case d.Verbund.Has(name):
		return "Einen Server „" + name + "“ gibt es schon. Wähle einen anderen Namen oder entkopple ihn zuerst."
	case strings.TrimSpace(host) == "" || strings.ContainsAny(host, " /@\t\r\n"):
		return "Bitte die Adresse des Servers angeben (IP-Adresse oder Name, ohne https:// und ohne Benutzer)."
	case port < 1 || port > 65535:
		return "Der SSH-Port muss zwischen 1 und 65535 liegen."
	}
	return ""
}

// startServerJob startet Koppeln oder Verbinden im Hintergrund.
func (d *Dienst) startServerJob(w http.ResponseWriter, r *http.Request, name, what string, run func(ctx context.Context, in backup.Input, out io.Writer) int) {
	gate, addr := visitor(r)
	d.mu.Lock()
	if d.srun != nil && d.srun.job.Running {
		d.mu.Unlock()
		writeJSON(w, http.StatusConflict, apiError{Error: "Es läuft schon eine Kopplung (" + d.sname + "). Warte, bis sie fertig ist, oder brich sie ab."})
		return
	}
	run0 := &backupRun{
		job:    &BackupJob{Running: true, Kind: what, Started: d.now(), Lines: []string{}},
		answer: make(chan string, 1),
		addr:   addr, gate: gate,
	}
	base := d.ctx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	run0.cancel = cancel
	d.srun, d.sname = run0, name
	d.mu.Unlock()
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: what + " " + name + " gestartet", Addr: addr, Gate: gate})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer cancel()
		out := jobOutput{d: d, run: run0}
		code := run(ctx, jobInput{d: d, run: run0}, out)
		out.Write([]byte("\n"))
		d.mu.Lock()
		run0.closing = true
		run0.job.Question = nil
		cancelled := run0.job.Cancelled
		d.mu.Unlock()
		text := what + " " + name + ": fertig, verbunden"
		switch {
		case cancelled:
			text = what + " " + name + " abgebrochen"
		case code != 0:
			text = what + " " + name + " gescheitert, siehe Seite Server"
		}
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: text, Addr: addr, Gate: gate})
		if code == 0 && !cancelled {
			_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapServer, Level: ueberwachung.LevelOK, Title: name + " gekoppelt", Text: "Der Server erscheint jetzt im Leitstand.", Link: "#/server/" + name})
		}
		now := d.now()
		d.mu.Lock()
		run0.job.Running = false
		run0.job.Done = &now
		run0.job.Code = code
		d.mu.Unlock()
	}()
	writeJSON(w, http.StatusAccepted, d.serverPage(0))
}

// handlePair: POST /api/server/koppeln {name, adresse, port, benutzer, passwort}
func (d *Dienst) handlePair(w http.ResponseWriter, r *http.Request) {
	if why := d.pairBlocked(); why != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: why})
		return
	}
	var req PairRequest
	if !decode(w, r, &req) {
		return
	}
	req.Name, req.Host, req.User = strings.TrimSpace(req.Name), strings.TrimSpace(req.Host), strings.TrimSpace(req.User)
	if req.Port == 0 {
		req.Port = 22
	}
	if req.User == "" {
		req.User = "root"
	}
	if why := d.checkPairName(req.Name, req.Host, req.Port); why != "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: why})
		return
	}
	if req.Password == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Bitte das Passwort des Servers angeben. Ohne Passwort-Anmeldung per SSH: Koppeln mit Befehl."})
		return
	}
	gate, addr := visitor(r)
	d.startServerJob(w, r, req.Name, "Koppeln", func(ctx context.Context, in backup.Input, out io.Writer) int {
		code := d.Verbund.Pair(ctx, req, in, out)
		if code == 0 && req.GitAccess {
			d.pairGitAccess(ctx, req.Name, out, gate, addr)
		}
		return code
	})
}

// handlePairCommand: POST /api/server/befehl {name, adresse, port}
func (d *Dienst) handlePairCommand(w http.ResponseWriter, r *http.Request) {
	if why := d.pairBlocked(); why != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: why})
		return
	}
	var req PairRequest
	if !decode(w, r, &req) {
		return
	}
	req.Name, req.Host = strings.TrimSpace(req.Name), strings.TrimSpace(req.Host)
	if req.Port == 0 {
		req.Port = 22
	}
	if why := d.checkPairName(req.Name, req.Host, req.Port); why != "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: why})
		return
	}
	c, err := d.Verbund.Command(req.Name, req.Host, req.Port)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	gate, addr := visitor(r)
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Befehl zum Koppeln für " + req.Name + " (" + clip(req.Host) + ") erzeugt, gilt bis " + c.Until.Local().Format("15:04"), Addr: addr, Gate: gate})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, c)
}

type serverNameRequest struct {
	Name   string `json:"name"`
	Remove bool   `json:"entfernen,omitempty"`
	// GitAccess: beim Verbinden (Koppeln mit Befehl) den Git-Zugang
	// mitgeben.
	GitAccess bool `json:"git_zugang,omitempty"`
}

// handleConnect: POST /api/server/verbinden {name}
func (d *Dienst) handleConnect(w http.ResponseWriter, r *http.Request) {
	if why := d.pairBlocked(); why != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: why})
		return
	}
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	found := false
	for _, o := range d.Verbund.Offers() {
		found = found || o.Name == req.Name
	}
	if !found {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Für „" + clip(req.Name) + "“ gibt es keinen gültigen Befehl mehr. Leg den Server neu an; der Einmal-Code gilt 30 Minuten."})
		return
	}
	gate, addr := visitor(r)
	d.startServerJob(w, r, req.Name, "Verbinden", func(ctx context.Context, in backup.Input, out io.Writer) int {
		code := d.Verbund.Connect(ctx, req.Name, in, out)
		if code == 0 && req.GitAccess {
			d.pairGitAccess(ctx, req.Name, out, gate, addr)
		}
		return code
	})
}

// handleDropOffer: POST /api/server/verwerfen {name}
func (d *Dienst) handleDropOffer(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) || d.Verbund == nil {
		return
	}
	if err := d.Verbund.DropOffer(req.Name); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	gate, addr := visitor(r)
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Befehl zum Koppeln für " + clip(req.Name) + " verworfen", Addr: addr, Gate: gate})
	writeJSON(w, http.StatusOK, d.serverPage(0))
}

func (d *Dienst) handleServerAnswer(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	run := d.srun
	d.mu.Unlock()
	d.answerRun(w, r, run)
}

func (d *Dienst) handleServerCancel(w http.ResponseWriter, r *http.Request) {
	gate, addr := visitor(r)
	d.mu.Lock()
	run := d.srun
	ok := run != nil && run.job.Running && !run.closing
	if ok {
		run.job.Cancelled = true
	}
	d.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusConflict, apiError{Error: "Es läuft gerade keine Kopplung."})
		return
	}
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Koppeln abbrechen angefordert", Addr: addr, Gate: gate})
	run.cancel()
	w.WriteHeader(http.StatusNoContent)
}

// handleUnpair: POST /api/server/entkoppeln {name, entfernen}
func (d *Dienst) handleUnpair(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	if d.Verbund == nil || !d.Verbund.Has(req.Name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(req.Name) + "“ gibt es hier nicht."})
		return
	}
	msg, err := d.Verbund.Unpair(r.Context(), req.Name, req.Remove)
	gate, addr := visitor(r)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Entkoppelt: " + req.Name + ". " + msg, Addr: addr, Gate: gate})
	_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapServer, Level: ueberwachung.LevelInfo, Title: req.Name + " entkoppelt", Text: msg, Link: "#/server"})
	d.sendNotice(melden.Message{Title: req.Name + " entkoppelt", Text: msg, Priority: 3, Tags: []string{"link"}, Tag: "verbund-" + req.Name})
	writeJSON(w, http.StatusOK, map[string]any{"text": msg, "seite": d.serverPage(0)})
}

// handleRecheck: POST /api/server/pruefen {name}
func (d *Dienst) handleRecheck(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	if d.Verbund == nil || !d.Verbund.Recheck(req.Name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(req.Name) + "“ gibt es hier nicht."})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleServerUpdate: POST /api/server/update {name}
func (d *Dienst) handleServerUpdate(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	if d.Verbund == nil || !d.Verbund.Has(req.Name) {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Einen Server „" + clip(req.Name) + "“ gibt es hier nicht."})
		return
	}
	gate, addr := visitor(r)
	msg, err := d.Verbund.Update(r.Context(), req.Name)
	if err != nil {
		d.note(protokoll.Entry{Kind: protokoll.Update, Text: "Update für " + req.Name + " nicht gestartet: " + clip(err.Error()), Addr: addr, Gate: gate})
		code := http.StatusConflict
		var ce *verbund.CallError
		if errors.As(err, &ce) {
			code = ce.Code
		}
		writeJSON(w, code, apiError{Error: err.Error()})
		return
	}
	d.note(protokoll.Entry{Kind: protokoll.Update, Text: "Update für " + req.Name + " weitergereicht: " + clip(msg), Addr: addr, Gate: gate})
	writeJSON(w, http.StatusOK, map[string]any{"text": msg})
}

// handleServerUpdateAll: POST /api/server/update-alle
func (d *Dienst) handleServerUpdateAll(w http.ResponseWriter, r *http.Request) {
	if d.Verbund == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Hier gibt es keine Nebenserver."})
		return
	}
	gate, addr := visitor(r)
	msg, err := d.Verbund.UpdateAll(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
		return
	}
	d.note(protokoll.Entry{Kind: protokoll.Update, Text: "Alle Nebenserver auf diese Version bringen: " + clip(msg), Addr: addr, Gate: gate})
	writeJSON(w, http.StatusOK, map[string]any{"text": msg, "seite": d.serverPage(0)})
}

// sendNotice schickt eine Mitteilung aufs Handy, wenn Nachrichten
// eingerichtet sind.
func (d *Dienst) sendNotice(m melden.Message) {
	if s, ok := d.Notify.(interface{ Send(melden.Message) }); ok && s != nil {
		s.Send(m)
	}
}

// ---------- Aufträge des Hauptservers auf dem Nebenserver ----------

// SharedNotify ist, was der Hauptserver an Mitteilungs-Einstellungen
// weitergibt (POST /api/gespraech/mitteilungen).
type SharedNotify struct {
	Config melden.Config `json:"einstellungen"`
	// Base ist die Adresse des Leitstands für Links in Mitteilungen.
	Base string `json:"leitstand,omitempty"`
	// Name ist der Name, unter dem der Hauptserver diesen Server führt.
	Name string `json:"name,omitempty"`
}

// NebenSide ist, was ein Nebenserver für den Hauptserver tut.
type NebenSide interface {
	// Adopt übernimmt Mitteilungs-Einstellungen, Name und Adresse des
	// Leitstands.
	Adopt(s SharedNotify) error
	// Leave entkoppelt diesen Server: Schlüssel-Zeile und Markierung weg,
	// übernommene Mitteilungen aus. remove nimmt HostDeck danach ganz weg.
	Leave(remove bool) (string, error)
}

func (d *Dienst) handleAdopt(w http.ResponseWriter, r *http.Request) {
	var req SharedNotify
	dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	if err := d.NebenSide.Adopt(req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *Dienst) handleLeave(w http.ResponseWriter, r *http.Request) {
	var req serverNameRequest
	if !decode(w, r, &req) {
		return
	}
	gate, addr := visitor(r)
	msg, err := d.NebenSide.Leave(req.Remove)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Vom Hauptserver entkoppelt. " + msg, Addr: addr, Gate: gate})
	writeJSON(w, http.StatusOK, map[string]any{"text": msg})
}

// ---------- Backup-Passwort (N1) ----------

// BackupSecret zeigt das Backup-Passwort im Leitstand, nur auf Wunsch und
// nach frischer Bestätigung mit dem Leitstand-Passwort.
type BackupSecret interface {
	// Reveal liefert das Passwort und ob sein Notieren noch offen ist.
	// create legt es an, wenn es fehlt; created sagt, ob das geschah.
	Reveal(create bool) (pw string, unconfirmed, created bool, err error)
	// Noted bestätigt, dass das Passwort notiert ist.
	Noted() error
}

// FreshConfirm ist, wie frisch die Bestätigung für das Backup-Passwort
// sein muss: Wer es sehen will, tippt das Leitstand-Passwort dafür neu ein.
const FreshConfirm = time.Minute

// ErrNoSecret: Es gibt kein Backup-Passwort.
var ErrNoSecret = errors.New("Es gibt noch kein Backup-Passwort.")

type secretRequest struct {
	Create bool `json:"anlegen,omitempty"`
}

// handleBackupSecret: POST /api/backup/passwort {anlegen}
func (d *Dienst) handleBackupSecret(w http.ResponseWriter, r *http.Request) {
	var req secretRequest
	if !decode(w, r, &req) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	gate, addr := visitor(r)
	pw, unconfirmed, created, err := d.Secret.Reveal(req.Create)
	switch {
	case errors.Is(err, ErrNoSecret):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "fehlt": true})
		return
	case err != nil:
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
		return
	}
	text := "Backup-Passwort im Leitstand angezeigt"
	if created {
		text = "Backup-Passwort angelegt und im Leitstand angezeigt"
	}
	d.note(protokoll.Entry{Kind: protokoll.Geheimnis, Text: text, Addr: addr, Gate: gate})
	host := ""
	if d.Machine != nil {
		host = d.Machine().Host
	}
	msg := "Jemand hat im Leitstand das Backup-Passwort angezeigt (" + addr + ")."
	if host != "" {
		msg += "\nServer: " + host
	}
	d.sendNotice(melden.Message{Title: text, Text: msg, Priority: 4, Tags: []string{"key"}})
	writeJSON(w, http.StatusOK, map[string]any{"passwort": pw, "unbestaetigt": unconfirmed, "angelegt": created})
}

// handleBackupSecretNoted: POST /api/backup/passwort/notiert
func (d *Dienst) handleBackupSecretNoted(w http.ResponseWriter, r *http.Request) {
	if err := d.Secret.Noted(); err != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: err.Error()})
		return
	}
	gate, addr := visitor(r)
	d.note(protokoll.Entry{Kind: protokoll.Geheimnis, Text: "Backup-Passwort als notiert bestätigt", Addr: addr, Gate: gate})
	w.WriteHeader(http.StatusNoContent)
}
