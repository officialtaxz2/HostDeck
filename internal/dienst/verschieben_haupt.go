package dienst

// Projekt verschieben: der Hauptserver führt den Umzug. Vorschau, Start
// mit einem Knopf (anhalten, kopieren, starten), Weiterleitung und
// DNS-Prüfung, Zurück und Abschließen (Entscheidungen 5 und 6).

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/dnscheck"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/units"
	"github.com/officialtaxz2/hostdeck/internal/verschieben"
)

// Phasen eines Umzugs.
const (
	PhaseStart    = "start"         // Sperren, Datenstrom, Zurückspielen
	PhaseRelease  = "freigeben"     // das Ziel läuft; Quelle lässt los
	PhaseConfirm  = "bestaetigen"   // die Quelle hat losgelassen; das Ziel bestätigt noch
	PhaseMoved    = "umgezogen"     // fertig; die alte Fassung ist aus
	PhaseBack     = "zurueck"       // zurückgenommen: die alte Fassung läuft wieder
	PhaseDone     = "abgeschlossen" // die nicht mehr gebrauchte Fassung ist gelöscht
	PhaseAborted  = "abgebrochen"   // gescheitert, die alte Fassung läuft wieder
	PhaseAttend   = "pruefen"       // gescheitert, und das Aufräumen auch: bitte ansehen
	shiftKeepDays = 7
)

// ShiftDomain ist eine Domain eines verschobenen Projekts.
type ShiftDomain struct {
	Host     string     `json:"domain"`
	Want     string     `json:"soll"`            // Adresse des Ziels
	Now      []string   `json:"jetzt,omitempty"` // laut zuständigem Nameserver
	TTL      int        `json:"ttl,omitempty"`   // Sekunden, vor dem Umzug
	Switched *time.Time `json:"umgestellt,omitempty"`
	Checked  *time.Time `json:"geprueft,omitempty"`
	Error    string     `json:"fehler,omitempty"`
}

// ShiftMove ist ein Umzug von Projekten zwischen zwei Servern.
type ShiftMove struct {
	ID       string        `json:"id"`
	Projects []string      `json:"projekte"`
	From     string        `json:"von"`
	To       string        `json:"nach"`
	Phase    string        `json:"phase"`
	Started  time.Time     `json:"start"`
	Moved    *time.Time    `json:"umgezogen,omitempty"`
	Ended    *time.Time    `json:"ende,omitempty"`
	Pause    int64         `json:"pause_s,omitempty"`
	IP       string        `json:"ip,omitempty"`
	Domains  []ShiftDomain `json:"domains,omitempty"`
	Forward  bool          `json:"weiterleitung,omitempty"`
	Due      *time.Time    `json:"faellig,omitempty"` // Abschließen ab hier
	Reminded bool          `json:"erinnert,omitempty"`
	Error    string        `json:"fehler,omitempty"`
	Running  string        `json:"laeuft,omitempty"`            // Schritt, der gerade läuft
	Games    []string      `json:"spielserver,omitempty"`       // Spielserver der Panels (Titel)
	Retry    *time.Time    `json:"naechster_versuch,omitempty"` // Bestätigen: nächster Versuch
	Tries    int           `json:"versuche,omitempty"`
	Bytes    int64         `json:"bytes,omitempty"`
	Lines    []string      `json:"zeilen"`
	First    int           `json:"erste"`
}

// shiftBook hält die Umzüge des Hauptservers.
type shiftBook struct {
	mu    sync.Mutex
	moves []*ShiftMove
	busy  map[string]bool // Umzüge mit laufendem Schritt
	bytes map[string]*atomic.Int64
	once  sync.Once
}

const maxShiftLines = 3000

func (d *Dienst) book() *shiftBook {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.moves == nil {
		d.moves = &shiftBook{busy: map[string]bool{}, bytes: map[string]*atomic.Int64{}}
		if d.ShiftFile != "" {
			if b, err := os.ReadFile(d.ShiftFile); err == nil {
				_ = json.Unmarshal(b, &d.moves.moves)
			}
			// Nach einem Neustart läuft hier kein Schritt mehr.
			for _, m := range d.moves.moves {
				m.Running = ""
			}
		}
	}
	return d.moves
}

// saveMoves schreibt verschiebungen.json. Der Aufrufer hält b.mu.
func (d *Dienst) saveMoves(b *shiftBook) {
	if d.ShiftFile == "" {
		return
	}
	data, err := json.MarshalIndent(b.moves, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(d.ShiftFile), 0o700); err != nil {
		d.logf("verschiebungen.json: %v", err)
		return
	}
	tmp := d.ShiftFile + ".neu"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err == nil {
		err = os.Rename(tmp, d.ShiftFile)
		if err != nil {
			d.logf("verschiebungen.json: %v", err)
		}
	}
}

func (b *shiftBook) find(id string) *ShiftMove {
	for _, m := range b.moves {
		if m.ID == id {
			return m
		}
	}
	return nil
}

// update ändert einen Umzug unter der Sperre und speichert.
func (d *Dienst) update(id string, f func(m *ShiftMove)) {
	b := d.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	if m := b.find(id); m != nil {
		f(m)
		d.saveMoves(b)
	}
}

// logMove hängt eine Zeile an die Ausgabe eines Umzugs.
func (d *Dienst) logMove(id, line string) {
	b := d.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.find(id)
	if m == nil {
		return
	}
	m.Lines = append(m.Lines, line)
	if over := len(m.Lines) - maxShiftLines; over > 0 {
		m.Lines = append([]string(nil), m.Lines[over:]...)
		m.First += over
	}
	d.saveMoves(b)
}

// moveWriter macht aus Ausgabe Zeilen eines Umzugs.
type moveWriter struct {
	d    *Dienst
	id   string
	mu   sync.Mutex
	part []byte
}

func (w *moveWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.part = append(w.part, p...)
	var lines []string
	for {
		i := strings.IndexByte(string(w.part), '\n')
		if i < 0 {
			break
		}
		lines = append(lines, strings.TrimRight(string(w.part[:i]), "\r "))
		w.part = w.part[i+1:]
	}
	w.mu.Unlock()
	for _, l := range lines {
		w.d.logMove(w.id, l)
	}
	return len(p), nil
}

func (d *Dienst) self() string {
	if d.Verbund == nil {
		return ""
	}
	return d.Verbund.Self()
}

// ---------- Aufträge an Quelle und Ziel ----------

// shiftCall schickt einen Auftrag an einen Server (auch an sich selbst)
// und gibt seine Ausgabe an out.
func (d *Dienst) shiftCall(ctx context.Context, server string, req shiftReq, out io.Writer, res any) error {
	if out == nil {
		out = io.Discard
	}
	if server == d.self() {
		if d.Shift == nil {
			return errors.New("Projekte verschieben geht auf diesem Server nicht")
		}
		v, err := d.shiftOp(ctx, req, out)
		if err != nil || res == nil || v == nil {
			return err
		}
		b, _ := json.Marshal(v)
		return json.Unmarshal(b, res)
	}
	body, _ := json.Marshal(req)
	resp, err := d.Verbund.Open(ctx, server, http.MethodPost, shiftPath, http.Header{"Content-Type": {"application/json"}}, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var l shiftLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch {
		case l.Error != "":
			return errors.New(l.Error)
		case l.Result != nil:
			if res != nil {
				return json.Unmarshal(l.Result, res)
			}
			return nil
		default:
			fmt.Fprintln(out, l.Line)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("Verbindung zu %s: %v", server, err)
	}
	return fmt.Errorf("%s hat den Auftrag nicht zu Ende beantwortet", server)
}

// shiftPackOpen öffnet den Datenstrom der Quelle.
func (d *Dienst) shiftPackOpen(ctx context.Context, server, id, password string, projects []string) (io.ReadCloser, error) {
	if server == d.self() {
		if !d.touchLease(id) {
			return nil, errNoLease
		}
		pr, pw := io.Pipe()
		go func() {
			stop := d.keepLease(ctx, id)
			defer stop()
			sink := verschieben.NewSink(pw, nil)
			if err := d.Shift.Pack(ctx, id, password, projects, sink); err != nil {
				_ = sink.Put(verschieben.Frame{Kind: verschieben.KindFail, Body: []byte(clipLong(err.Error()))})
			}
			pw.Close()
		}()
		return pr, nil
	}
	body, _ := json.Marshal(map[string]any{"id": id, "passwort": password, "projekte": projects})
	resp, err := d.Verbund.Open(ctx, server, http.MethodPost, shiftPack, http.Header{"Content-Type": {"application/json"}}, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// shiftIntake gibt den Strom r an das Ziel.
func (d *Dienst) shiftIntake(ctx context.Context, server, id, password string, r io.Reader) error {
	if server == d.self() {
		if !d.touchLease(id) {
			return errNoLease
		}
		stop := d.keepLease(ctx, id)
		defer stop()
		return d.Shift.Receive(ctx, id, password, r, io.Discard)
	}
	resp, err := d.Verbund.Open(ctx, server, http.MethodPost, shiftIntake+"?id="+id, http.Header{shiftPasswordHeader: {password}}, r)
	if err != nil {
		return fmt.Errorf("%s: %w", server, err)
	}
	resp.Body.Close()
	return nil
}

// ---------- Vorschau ----------

// ShiftRequest ist ein Umzug aus dem Leitstand.
type ShiftRequest struct {
	Projects []string `json:"projekte"`
	From     string   `json:"von"`
	To       string   `json:"nach"`
	Stand    string   `json:"stand,omitempty"`
}

// ShiftCheck ist eine Zeile der Prüfung.
type ShiftCheck struct {
	Level string `json:"stufe"` // ok, warn, err
	Text  string `json:"text"`
}

// ShiftPreview ist die Vorschau eines Umzugs.
type ShiftPreview struct {
	Projects []verschieben.Project `json:"projekte"`
	From     string                `json:"von"`
	To       string                `json:"nach"`
	Related  map[string][]string   `json:"zusammen,omitempty"`
	Checks   []ShiftCheck          `json:"pruefungen"`
	Steps    []string              `json:"schritte"`
	Pause    string                `json:"pause"`
	DNS      []ShiftDomain         `json:"dns,omitempty"`
	IP       string                `json:"ip,omitempty"`
	Back     string                `json:"rueckweg"`
	Problem  string                `json:"problem,omitempty"`
	Stand    string                `json:"stand"`
	// Games: die Spielserver der Panels, die mit umziehen (Titel).
	Games []string `json:"spielserver,omitempty"`

	need ShiftNeed
}

// panelChecks sagt, was beim Umzug eines Panels im Panel umzustellen ist
// und was sich für die Spieler ändert. Was im Panel eingetragen ist, liest
// HostDeck nicht (das stünde in seiner Datenbank); es nennt, wo du
// nachsiehst.
func panelChecks(add func(level, text string), req ShiftRequest, pr verschieben.Project, from, to []string, ip string) {
	oldIP, newIP := "der alten Adresse", "der Adresse von "+req.To
	if len(from) > 0 {
		oldIP = from[0]
	}
	if ip != "" {
		newIP = ip
	}
	add("warn", pr.Name+": Sieh im Panel unter Admin › Nodes nach, was beim Knoten als Adresse steht (URL, Public URL, SFTP Host). Ein Name zieht mit seinem DNS-Eintrag mit; stell ihn wie die Domains auf "+newIP+" um. Steht dort "+oldIP+", trag "+newIP+" ein. Steht dort localhost oder der Name eines Containers (Panel und Wings im selben Projekt), bleibt es, wie es ist.")
	var bound, players, noCtr []string
	for _, g := range pr.Panel.Servers {
		if !g.Container {
			noCtr = append(noCtr, g.Title())
		}
		var ps []string
		for _, x := range g.Ports {
			if x.Specific() && !slices.Contains(to, x.IP) {
				bound = append(bound, g.Title()+" ("+x.IP+":"+fmt.Sprint(x.Port)+")")
			}
			if net.ParseIP(x.IP) == nil || !net.ParseIP(x.IP).IsLoopback() {
				ps = append(ps, fmt.Sprint(x.Port))
			}
		}
		if len(ps) > 0 {
			players = append(players, g.Title()+" über Port "+strings.Join(uniqStrings(ps), ", "))
		}
	}
	if len(bound) > 0 {
		add("warn", pr.Name+": Diese Spielserver sind an eine Adresse gebunden, die es auf "+req.To+" nicht gibt: "+strings.Join(bound, ", ")+". Stell ihre Allocation im Panel auf "+newIP+" oder 0.0.0.0 um, sonst starten sie drüben nicht.")
	}
	if len(noCtr) > 0 {
		add("warn", pr.Name+": Bei "+strings.Join(noCtr, ", ")+" gibt es gerade keinen Container; an welche Adresse ihre Allocation gebunden ist, sieht HostDeck dann nicht. Steht dort im Panel "+oldIP+", stell sie auf "+newIP+" oder 0.0.0.0 um.")
	}
	if len(players) > 0 {
		add("warn", pr.Name+": Spieler erreichen "+strings.Join(players, "; ")+" danach unter "+newIP+" statt "+oldIP+". Verbinden sie sich über eine Domain (auch mit SRV-Eintrag), stell deren A-Eintrag auf "+newIP+" um.")
	}
}

func uniqStrings(xs []string) []string {
	var out []string
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// ShiftThroughput schätzt die Pause: Byte je Sekunde für Kopieren und
// Zurückspielen zusammen. Eine Schätzung, die Vorschau sagt das.
var ShiftThroughput int64 = 25 << 20

func (d *Dienst) shiftResolve(ctx context.Context, host string) dnscheck.Answer {
	if d.Resolve != nil {
		return d.Resolve(ctx, host)
	}
	r := &dnscheck.Resolver{Timeout: 5 * time.Second}
	return r.Lookup(ctx, host)
}

func (d *Dienst) shiftPreview(ctx context.Context, req ShiftRequest) (ShiftPreview, error) {
	p := ShiftPreview{From: req.From, To: req.To, Checks: []ShiftCheck{}, Steps: []string{}}
	if d.Verbund == nil || d.Shift == nil {
		return p, errors.New("Projekte verschieben geht nur auf dem Hauptserver mit gekoppelten Servern")
	}
	if len(req.Projects) == 0 || len(req.Projects) > 20 {
		return p, errors.New("Bitte ein bis 20 Projekte wählen")
	}
	seen := map[string]bool{}
	for _, n := range req.Projects {
		if n == "" || seen[n] || strings.ContainsAny(n, "/\\ \x00") || len(n) > 100 {
			return p, errors.New("Ungültige Projektnamen")
		}
		seen[n] = true
	}
	sort.Strings(req.Projects)
	if req.From == req.To {
		return p, errors.New("Quelle und Ziel sind derselbe Server")
	}
	for _, s := range []string{req.From, req.To} {
		if s != d.self() && !d.Verbund.Has(s) {
			return p, fmt.Errorf("Einen Server „%s“ gibt es hier nicht", clip(s))
		}
	}
	if m := d.activeMove(req.Projects, req.From); m != nil {
		p.Problem = "Für " + strings.Join(m.Projects, ", ") + " steht schon ein Umzug nach " + m.To + " (" + phaseText(m.Phase) + "). Erst abschließen oder zurücknehmen."
	}
	err := func(level, text string) {
		p.Checks = append(p.Checks, ShiftCheck{Level: level, Text: text})
		if level == "err" && p.Problem == "" {
			p.Problem = text
		}
	}
	var src ShiftSource
	if e := d.shiftCall(ctx, req.From, shiftReq{Op: opSourceCheck, Projects: req.Projects}, nil, &src); e != nil {
		return p, fmt.Errorf("%s: %v", req.From, e)
	}
	p.Projects, p.Related = src.Projects, src.Related
	need := ShiftNeed{Projects: req.Projects, Arch: src.Arch, RAM: src.RAM}
	for _, pr := range src.Projects {
		for _, x := range pr.Problems {
			err("err", x)
		}
		if pr.Dir != "" {
			need.Dirs = append(need.Dirs, pr.Dir)
		}
		need.Dirs = append(need.Dirs, pr.Outside...)
		need.Volumes = append(need.Volumes, pr.Volumes...)
		need.Containers = append(need.Containers, pr.Containers...)
		need.Networks = append(need.Networks, pr.Networks...)
		need.Ports = append(need.Ports, pr.Ports...)
		need.Domains = append(need.Domains, pr.Domains...)
		if pr.Panel != nil {
			for _, g := range pr.Panel.Servers {
				// Wings legt ihre Container drüben unter demselben Namen an.
				need.Containers = append(need.Containers, g.Name)
				p.Games = append(p.Games, g.Title())
			}
		}
		if pr.Size < 0 || need.Size < 0 {
			need.Size = -1
		} else {
			need.Size += pr.Size
		}
	}
	for _, x := range src.Problems {
		err("err", x)
	}
	if src.Busy != "" {
		err("err", req.From+": "+src.Busy+". Erst danach geht der Umzug.")
	}
	var tgt ShiftTarget
	if e := d.shiftCall(ctx, req.To, shiftReq{Op: opTargetCheck, Need: &need}, nil, &tgt); e != nil {
		return p, fmt.Errorf("%s: %v", req.To, e)
	}
	for _, x := range tgt.Problems {
		err("err", req.To+": "+x)
	}
	if tgt.Busy != "" {
		err("err", req.To+": "+tgt.Busy+". Erst danach geht der Umzug.")
	}
	// Was passt: der Reihe nach, damit die Liste ruhig liest.
	if tgt.Docker != "" {
		err("ok", req.To+": Docker "+tgt.Docker)
	}
	if tgt.Arch != "" && src.Arch != "" {
		if tgt.Arch == src.Arch {
			err("ok", "Gleiche Prozessorart ("+src.Arch+"): Die Images laufen drüben.")
		}
	}
	switch {
	case need.Size < 0:
		err("warn", "Die Größe ist nicht ganz bekannt (eine Bestandsaufnahme mit Größen fehlt). Frei auf "+req.To+": "+units.HumanSize(tgt.Free)+".")
	case tgt.Free > 0 && need.Size*2+1<<30 > tgt.Free:
		err("err", fmt.Sprintf("Auf %s ist zu wenig Platz: frei %s, gebraucht etwa %s (Daten und für die Dauer des Umzugs ihre Kopie).", req.To, units.HumanSize(tgt.Free), units.HumanSize(need.Size*2+1<<30)))
	case tgt.Free > 0:
		err("ok", fmt.Sprintf("Platz auf %s: frei %s, gebraucht etwa %s.", req.To, units.HumanSize(tgt.Free), units.HumanSize(need.Size*2)))
	}
	if need.RAM > 0 && tgt.RAMFree > 0 {
		if need.RAM > tgt.RAMFree {
			err("warn", fmt.Sprintf("Die Projekte brauchen gerade %s Arbeitsspeicher, auf %s sind %s frei. Es kann eng werden.", units.HumanSize(need.RAM), req.To, units.HumanSize(tgt.RAMFree)))
		} else {
			err("ok", fmt.Sprintf("Arbeitsspeicher: gebraucht etwa %s, frei %s.", units.HumanSize(need.RAM), units.HumanSize(tgt.RAMFree)))
		}
	}
	if len(need.Ports) > 0 {
		var ps []string
		for _, x := range need.Ports {
			ps = append(ps, x.Key())
		}
		if len(ps) == 1 {
			err("ok", "Port "+ps[0]+" ist auf "+req.To+" frei.")
		} else {
			err("ok", "Ports "+strings.Join(ps, ", ")+" sind auf "+req.To+" frei.")
		}
	}
	for _, x := range tgt.Notes {
		err("warn", req.To+": "+x)
	}
	for _, x := range src.Notes {
		err("warn", x)
	}
	for _, name := range slices.Sorted(maps.Keys(src.Commands)) {
		if tgt.Commands {
			err("warn", name+" bringt einen eigenen Befehl beim Aktualisieren mit: "+clipLong(src.Commands[name])+". Er gilt auf "+req.To+" sofort; Herkunft und Wortlaut stehen dort in der Vorschau des Aktualisierens.")
		} else {
			err("warn", req.To+" kennt keine eigenen Befehle (älteres HostDeck): "+name+" kommt ohne seinen Befehl an und aktualisiert dort mit Compose. Erst "+req.To+" aktualisieren, dann verschieben.")
		}
	}
	for _, pr := range src.Projects {
		for _, x := range pr.Notes {
			err("warn", pr.Name+": "+x)
		}
	}
	for host, why := range src.Sites {
		if why != "" {
			err("err", host+": "+why)
		}
	}
	for name, why := range src.Related {
		err("warn", fmt.Sprintf("%s hängt mit zusammen (%s). Am besten zieht es mit um; wähle es dazu mit aus.", name, strings.Join(why, ", ")))
	}
	if len(tgt.IPs) > 0 {
		p.IP = tgt.IPs[0]
	}
	if len(need.Domains) > 0 && p.IP == "" {
		err("err", "Die Adresse von "+req.To+" ist unbekannt; ohne sie kann HostDeck die Domains nicht weiterleiten.")
	}
	if len(need.Domains) > 0 && tgt.Caddy != "da" {
		switch tgt.Caddy {
		case "fehlt":
			err("err", "Auf "+req.To+" läuft kein Caddy. Für die Domains der Projekte braucht es Caddy als Dienst: Wähle "+req.To+", öffne die Seite Domains und nimm „Caddy einrichten“.")
		default:
			err("err", "Caddy auf "+req.To+" ist noch nicht geordnet. Öffne Domains von "+req.To+" und ordne es einmal; dann zieht HostDeck die Domains mit.")
		}
	}
	if len(tgt.Closed) > 0 {
		err("warn", "Auf "+req.To+" hält HostDeck die Ports "+strings.Join(tgt.Closed, ", ")+" geschlossen. Der Umzug öffnet sie dort, damit das Projekt erreichbar bleibt.")
	}
	for _, h := range need.Domains {
		a := d.shiftResolve(ctx, h)
		dom := ShiftDomain{Host: h, Want: p.IP}
		ttl := 0
		for _, r := range a.Records {
			dom.Now = append(dom.Now, r.IP.String())
			if int(r.TTL) > ttl {
				ttl = int(r.TTL)
			}
		}
		dom.TTL, dom.Error = ttl, a.Err
		p.DNS = append(p.DNS, dom)
	}
	for _, x := range p.DNS {
		if x.TTL > 300 {
			err("warn", fmt.Sprintf("%s: Der DNS-Eintrag gilt %s lang (TTL). Stell die TTL am Tag vorher beim DNS-Anbieter auf 300 Sekunden; dann wirkt die Umstellung schnell und die Weiterleitung läuft nur kurz.", x.Host, shortDur(time.Duration(x.TTL)*time.Second)))
		}
	}
	if p.IP != "" {
		var ps []string
		for _, x := range need.Ports {
			if !x.Game {
				ps = append(ps, x.Key())
			}
		}
		if len(ps) > 0 {
			err("warn", "Wer direkt über Port "+strings.Join(ps, ", ")+" verbindet (etwa Spieler eines Spielservers), erreicht das Projekt danach unter "+p.IP+" statt unter der alten Adresse.")
		}
	}
	for _, pr := range src.Projects {
		if pr.Panel != nil {
			panelChecks(err, req, pr, src.IPs, tgt.IPs, p.IP)
		}
	}
	if p.IP != "" {
		err("warn", "Verbindungen der Projekte nach außen kommen danach von "+p.IP+". Freigaben nach Adresse (Allowlist einer API oder Datenbank, SPF-Eintrag beim Mailversand) brauchen die neue Adresse.")
	}
	// Pause: geschätzt aus der Größe.
	secs := int64(60)
	if need.Size > 0 {
		secs += need.Size / ShiftThroughput
	}
	p.Pause = pauseText(secs, need.Size)
	p.Steps = shiftSteps(req, p, len(need.Domains) > 0)
	if len(p.Games) > 0 {
		p.Back += " Spielserver, die du drüben gestartet hast, stoppst du vor „Zurück“ im Panel."
	}
	p.Back = "Bis du abschließt, bleibt die alte Fassung auf " + req.From + " liegen, angehalten. „Zurück“ startet sie wieder und hält die neue an; was die Projekte seit dem Umzug auf " + req.To + " geschrieben haben, ist dann nicht dabei. Abschließen löscht die alte Fassung; nach " + fmt.Sprint(shiftKeepDays) + " Tagen erinnert HostDeck daran."
	p.need = need
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s|%s|%d\n", req.From, req.To, strings.Join(req.Projects, ","), p.Problem, need.Size)
	for _, c := range p.Checks {
		if c.Level != "ok" {
			fmt.Fprintf(h, "%s|%s\n", c.Level, c.Text)
		}
	}
	p.Stand = hex.EncodeToString(h.Sum(nil))[:16]
	return p, nil
}

func pauseText(secs, size int64) string {
	min := (secs + 59) / 60
	t := fmt.Sprintf("etwa %d Minuten", min)
	if min <= 1 {
		t = "etwa eine Minute"
	}
	if size > 0 {
		t += " (geschätzt aus " + units.HumanSize(size) + "; die echte Dauer hängt an Platte und Leitung)"
	}
	return t
}

func shiftSteps(req ShiftRequest, p ShiftPreview, domains bool) []string {
	list := strings.Join(req.Projects, ", ")
	steps := []string{
		"Sperre auf " + req.From + " und " + req.To + ": Dort läuft währenddessen nichts anderes (kein Backup, kein Aktualisieren).",
		"Auf " + req.From + " hält HostDeck " + list + " an. Datenbanken sichert es vorher als Dump; der Zähler der Zeilen prüft sie drüben.",
		"Die Daten (Ordner, Volumes, Dumps, Images) gehen als ein Strom über diesen Hauptserver nach " + req.To + ", verschlüsselt mit einem Passwort nur für diesen Umzug. Ein Backup-Passwort braucht es nicht.",
		"Auf " + req.To + " spielt HostDeck sie zurück und startet die Projekte.",
	}
	if len(p.Games) > 0 {
		steps = append(steps, "Die Spielserver startet HostDeck nicht: Du startest sie danach im Panel, wenn die Adresse des Knotens stimmt.")
	}
	if domains {
		var hs []string
		for _, x := range p.DNS {
			hs = append(hs, x.Host)
		}
		steps = append(steps,
			"Caddy auf "+req.To+" bekommt die Domains "+strings.Join(hs, ", ")+" mit ihren Zertifikaten. Auf "+req.From+" leitet Caddy sie danach zu "+req.To+" weiter, bis der DNS-Eintrag umgestellt ist.")
	}
	steps = append(steps,
		"Die alte Fassung auf "+req.From+" bleibt angehalten liegen und startet auch nach einem Neustart nicht von selbst. Klappt ein Schritt nicht, startet HostDeck sie sofort wieder.")
	if domains {
		steps = append(steps, "Danach stellst du nur den DNS-Eintrag um. HostDeck prüft beim zuständigen Nameserver und schaltet die Weiterleitung ab, wenn die alte Adresse abgelaufen ist.")
	}
	return steps
}

// activeMove ist ein laufender oder noch nicht abgeschlossener Umzug, der
// eines der Projekte betrifft.
func (d *Dienst) activeMove(projects []string, from string) *ShiftMove {
	b := d.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.moves {
		switch m.Phase {
		case PhaseDone, PhaseAborted:
			continue
		}
		if m.From != from && m.To != from {
			continue
		}
		for _, p := range projects {
			if slices.Contains(m.Projects, p) {
				c := *m
				return &c
			}
		}
	}
	return nil
}

// NebenNoLotse sagt, warum der Lotse auf einem Nebenserver nicht geht.
const NebenNoLotse = "Dieser Server ist ein Nebenserver. Der Lotse zieht nur den Hauptserver um; seine Kopplung käme nicht mit. Projekte dieses Servers ziehst du im Leitstand des Hauptservers mit „Projekt verschieben“ um, oder du entkoppelst ihn vorher."

// lotseBlocked sagt, warum der Lotse gerade nicht geht; leer: geht. Auf
// einem Nebenserver nie; auf dem Hauptserver kein Umzugstag, solange
// Verschiebungen offen sind: Der neue Leitstand kennte sie nicht
// (Weiterleitung, Erinnerung, Zurück und Abschließen).
func (d *Dienst) lotseBlocked(kind MoveKind) string {
	if d.Neben != nil && d.Neben() != nil {
		return NebenNoLotse
	}
	if kind != MoveDay {
		return ""
	}
	b := d.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	var open []string
	for _, m := range b.moves {
		if m.Phase != PhaseDone && m.Phase != PhaseAborted {
			open = append(open, strings.Join(m.Projects, ", ")+" ("+m.From+" → "+m.To+", "+phaseText(m.Phase)+")")
		}
	}
	if len(open) == 0 {
		return ""
	}
	return "Erst die offenen Verschiebungen abschließen: " + strings.Join(open, "; ") + ". Der neue Leitstand wüsste sonst nichts von ihnen. Abschließen oder Zurück geht unter Projekte."
}

func phaseText(p string) string {
	switch p {
	case PhaseStart, PhaseRelease:
		return "läuft gerade"
	case PhaseConfirm:
		return "wartet auf die Bestätigung des Ziels"
	case PhaseMoved:
		return "umgezogen, nicht abgeschlossen"
	case PhaseBack:
		return "zurückgenommen, nicht abgeschlossen"
	case PhaseAttend:
		return "braucht deinen Blick"
	}
	return p
}

// ---------- Leitstand ----------

// ShiftReply ist GET /api/verschieben.
type ShiftReply struct {
	Moves []*ShiftMove `json:"umzuege"`
}

func (d *Dienst) handleShifts(w http.ResponseWriter, r *http.Request) {
	b := d.book()
	b.mu.Lock()
	out := make([]*ShiftMove, 0, len(b.moves))
	for i := len(b.moves) - 1; i >= 0; i-- {
		c := *b.moves[i]
		c.Lines = append([]string{}, c.Lines...)
		c.Domains = append([]ShiftDomain(nil), c.Domains...)
		if n := b.bytes[c.ID]; n != nil {
			c.Bytes = n.Load()
		}
		out = append(out, &c)
	}
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, ShiftReply{Moves: out})
}

func decodeShift(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("Ungültiger Auftrag.")
	}
	return nil
}

func (d *Dienst) handleShiftPlan(w http.ResponseWriter, r *http.Request) {
	var req ShiftRequest
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	p, err := d.shiftPreview(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func newShiftID(now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return now.Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

func (d *Dienst) handleShiftStart(w http.ResponseWriter, r *http.Request) {
	var req ShiftRequest
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	p, err := d.shiftPreview(ctx, req)
	cancel()
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	if p.Problem != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: p.Problem})
		return
	}
	if p.Stand != req.Stand {
		writeJSON(w, http.StatusConflict, apiError{Error: "Seit der Vorschau hat sich etwas geändert; bitte die Vorschau noch einmal öffnen."})
		return
	}
	b := d.book()
	b.mu.Lock()
	for _, m := range b.moves {
		if b.busy[m.ID] {
			b.mu.Unlock()
			writeJSON(w, http.StatusConflict, apiError{Error: "Gerade läuft schon ein Schritt eines Umzugs (" + strings.Join(m.Projects, ", ") + "). Bitte warten."})
			return
		}
	}
	now := d.now()
	sort.Strings(req.Projects)
	m := &ShiftMove{ID: newShiftID(now), Projects: req.Projects, From: req.From, To: req.To, Phase: PhaseStart,
		Started: now, IP: p.IP, Domains: p.DNS, Running: "Umzug", Lines: []string{}, Games: p.Games}
	b.moves = append(b.moves, m)
	b.busy[m.ID] = true
	b.bytes[m.ID] = &atomic.Int64{}
	d.saveMoves(b)
	b.mu.Unlock()
	gate, addr := visitor(r)
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Projekt verschieben gestartet: " + strings.Join(req.Projects, ", ") + " von " + req.From + " nach " + req.To, Addr: addr, Gate: gate})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		d.runShift(d.context(), m.ID, req, p.need, gate, addr)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"id": m.ID})
}

// shiftBeat hält die Sperren auf beiden Seiten am Leben, bis stop.
func (d *Dienst) shiftBeat(ctx context.Context, id string, servers []string) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				for _, s := range servers {
					bctx, c := context.WithTimeout(ctx, 30*time.Second)
					_ = d.shiftCall(bctx, s, shiftReq{Op: opBeat, ID: id}, nil, nil)
					c()
				}
			}
		}
	}()
	return cancel
}

// lockBoth nimmt die Sperren immer in derselben Reihenfolge (nach Namen),
// damit sich zwei Umzüge nie gegenseitig blockieren.
func (d *Dienst) lockBoth(ctx context.Context, id, from, to, what string, out io.Writer) ([]string, error) {
	order := []string{from, to}
	sort.Strings(order)
	var taken []string
	for _, s := range order {
		if err := d.shiftCall(ctx, s, shiftReq{Op: opLock, ID: id, What: what}, out, nil); err != nil {
			d.unlockAll(id, taken)
			return nil, fmt.Errorf("%s: %v", s, err)
		}
		taken = append(taken, s)
	}
	fmt.Fprintf(out, "✓ Sperre auf %s\n", strings.Join(order, " und "))
	return taken, nil
}

// relock nimmt die Sperre eines Umzugs auf einem Server wieder (oder
// verlängert sie), etwa nachdem der Dienst dort neu gestartet wurde.
func (d *Dienst) relock(ctx context.Context, server, id string, out io.Writer) {
	if err := d.shiftCall(ctx, server, shiftReq{Op: opLock, ID: id, What: "Projekt verschieben: aufräumen"}, nil, nil); err != nil {
		fmt.Fprintf(out, "! %s: Sperre: %v\n", server, err)
	}
}

func (d *Dienst) unlockAll(id string, servers []string) {
	for i := len(servers) - 1; i >= 0; i-- {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = d.shiftCall(ctx, servers[i], shiftReq{Op: opUnlock, ID: id}, nil, nil)
		cancel()
	}
}

func newShiftPassword() string {
	pw, err := backup.NewPassword()
	if err != nil {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}
	return pw
}

// runShift führt den Umzug: sperren, Strom, zurückspielen, loslassen.
func (d *Dienst) runShift(ctx context.Context, id string, req ShiftRequest, need ShiftNeed, gate, addr string) {
	out := &moveWriter{d: d, id: id}
	b := d.book()
	defer func() {
		b.mu.Lock()
		delete(b.busy, id)
		if m := b.find(id); m != nil {
			m.Running = ""
			if n := b.bytes[id]; n != nil {
				m.Bytes = n.Load()
			}
		}
		d.saveMoves(b)
		b.mu.Unlock()
	}()
	list := strings.Join(req.Projects, ", ")
	what := "Projekt verschieben: " + list + " von " + req.From + " nach " + req.To
	taken, err := d.lockBoth(ctx, id, req.From, req.To, what, out)
	if err != nil {
		d.shiftFailed(id, "Nicht gestartet: "+err.Error(), false, gate, addr)
		return
	}
	defer d.unlockAll(id, taken)
	stopBeat := d.shiftBeat(ctx, id, taken)
	defer stopBeat()

	pw := newShiftPassword()
	fmt.Fprintf(out, "\nDaten von %s nach %s\n", req.From, req.To)
	start := d.now()
	src, err := d.shiftPackOpen(ctx, req.From, id, pw, req.Projects)
	if err != nil {
		d.shiftFailed(id, "Datenstrom von "+req.From+": "+err.Error(), false, gate, addr)
		return
	}
	pr, pwr := io.Pipe()
	intake := make(chan error, 1)
	go func() {
		err := d.shiftIntake(ctx, req.To, id, pw, pr)
		pr.CloseWithError(errors.New("Ziel hat den Strom beendet"))
		intake <- err
	}()
	b.mu.Lock()
	counter := b.bytes[id]
	b.mu.Unlock()
	rerr := verschieben.Route(src, pwr, func(l string) { fmt.Fprintln(out, "  "+req.From+": "+l) }, counter)
	src.Close()
	if rerr != nil {
		pwr.CloseWithError(rerr)
	} else {
		pwr.Close()
	}
	ierr := <-intake
	if rerr != nil || ierr != nil {
		why := rerr
		var fe *verschieben.FailError
		if why == nil || (!errors.As(why, &fe) && ierr != nil) {
			why = ierr
		}
		if why == nil {
			why = ierr
		}
		fmt.Fprintf(out, "✗ %v\n", why)
		d.shiftUndo(ctx, id, req, false, out)
		d.shiftFailed(id, "Abgebrochen beim Kopieren: "+why.Error(), true, gate, addr)
		return
	}
	fmt.Fprintf(out, "✓ %s übertragen\n", units.HumanSize(counter.Load()))

	fmt.Fprintf(out, "\nAuf %s zurückspielen und starten\n", req.To)
	var up ShiftUnpacked
	uerr := d.shiftCall(ctx, req.To, shiftReq{Op: opUnpack, ID: id}, prefixed(out, "  "+req.To+": "), &up)
	if uerr == nil && !up.OK {
		uerr = errors.New(strings.Join(append([]string{"Auf " + req.To + " läuft nicht alles"}, up.Problems...), "; "))
	}
	if uerr != nil {
		fmt.Fprintf(out, "✗ %v\n", uerr)
		d.shiftUndo(ctx, id, req, true, out)
		d.shiftFailed(id, "Abgebrochen beim Zurückspielen: "+uerr.Error(), true, gate, addr)
		return
	}
	pause := d.now().Sub(start)
	// Hat das Ziel seine Sperre verloren (etwa ein Neustart des Dienstes
	// dort), hat es seine Kopie angehalten. Dann zurück, solange die Quelle
	// noch nicht losgelassen hat.
	if err := d.shiftCall(ctx, req.To, shiftReq{Op: opBeat, ID: id}, nil, nil); err != nil {
		fmt.Fprintf(out, "✗ %s: %v\n", req.To, err)
		d.shiftUndo(ctx, id, req, true, out)
		d.shiftFailed(id, "Abgebrochen vor dem Loslassen: "+req.To+" hält den Umzug nicht mehr: "+err.Error(), true, gate, addr)
		return
	}
	d.update(id, func(m *ShiftMove) { m.Phase = PhaseRelease; m.Pause = int64(pause.Seconds()) })
	fmt.Fprintf(out, "\n%s läuft auf %s. Die alte Fassung auf %s bleibt aus.\n", list, req.To, req.From)
	ip := ""
	d.update(id, func(m *ShiftMove) { ip = m.IP })
	if err := d.shiftCall(ctx, req.From, shiftReq{Op: opRelease, ID: id, Forward: &ShiftForward{IP: ip, Hosts: shiftHosts(need.Domains)}}, prefixed(out, "  "+req.From+": "), nil); err != nil {
		fmt.Fprintf(out, "✗ %s: %v\n", req.From, err)
		d.shiftUndo(ctx, id, req, true, out)
		d.shiftFailed(id, "Abgebrochen beim Loslassen auf "+req.From+": "+err.Error(), true, gate, addr)
		return
	}
	// Ab hier ist die Kopie auf dem Ziel die einzige Fassung: HostDeck
	// verwirft sie nicht mehr von selbst, sondern bestätigt, bis es klappt.
	d.update(id, func(m *ShiftMove) { m.Phase = PhaseConfirm })
	err = d.confirmTarget(ctx, id, req.To, out)
	for _, wait := range ShiftConfirmWaits {
		if err == nil {
			break
		}
		fmt.Fprintf(out, "! %s hat noch nicht bestätigt (%v); neuer Versuch in %s\n", req.To, err, shortDur(wait))
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		err = d.confirmTarget(ctx, id, req.To, out)
	}
	if err != nil {
		d.confirmWaiting(id, err, gate, addr)
		return
	}
	d.shiftMoved(id, out, gate, addr)
}

// ShiftConfirmWaits: Abstände der Versuche, das Ziel bestätigen zu lassen,
// solange der Umzug läuft. Danach versucht es watchShifts weiter
// (ShiftConfirmRetry, verdoppelt bis ShiftConfirmRetryMax).
var (
	ShiftConfirmWaits    = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute}
	ShiftConfirmRetry    = 5 * time.Minute
	ShiftConfirmRetryMax = time.Hour
)

// shiftHosts nennt jede Domain einmal.
func shiftHosts(domains []string) []string {
	var hosts []string
	for _, x := range domains {
		if !slices.Contains(hosts, x) {
			hosts = append(hosts, x)
		}
	}
	return hosts
}

// confirmTarget lässt das Ziel die Kopie bestätigen. Ein Neustart des
// Dienstes dort nimmt die Sperre mit; relock nimmt sie wieder. Hat das Ziel
// die Kopie inzwischen angehalten, weil sich der Hauptserver nicht mehr
// meldete, startet es sie beim Bestätigen wieder.
func (d *Dienst) confirmTarget(ctx context.Context, id, to string, out io.Writer) error {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	d.relock(cctx, to, id, out)
	return d.shiftCall(cctx, to, shiftReq{Op: opConfirm, ID: id}, prefixed(out, "  "+to+": "), nil)
}

// confirmWaiting hält fest, dass das Ziel noch nicht bestätigt hat, und
// legt den nächsten Versuch fest. Beim ersten Mal kommt eine Mitteilung.
func (d *Dienst) confirmWaiting(id string, cause error, gate, addr string) {
	var m ShiftMove
	d.update(id, func(x *ShiftMove) {
		x.Tries++
		wait := ShiftConfirmRetry
		for i := 1; i < x.Tries && wait < ShiftConfirmRetryMax; i++ {
			wait *= 2
		}
		wait = min(wait, ShiftConfirmRetryMax)
		next := d.now().Add(wait)
		x.Retry = &next
		x.Error = x.To + " hat die Kopie noch nicht bestätigt (" + clip(cause.Error()) + "). Die alte Fassung auf " + x.From + " ist aus. HostDeck versucht es in " + shortDur(wait) + " wieder und verwirft die Kopie nicht von selbst. Willst du lieber zurück auf " + x.From + ", geht das mit „Zurück“, sobald " + x.To + " erreichbar ist."
		m = *x
	})
	list := strings.Join(m.Projects, ", ")
	d.logMove(id, "! "+m.Error)
	if m.Tries == 1 {
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Projekt verschieben wartet auf " + m.To + ": " + list + ". " + cause.Error(), Addr: addr, Gate: gate})
		_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapProject, Level: ueberwachung.LevelWarn, Title: "Projekt verschieben wartet", Text: list + ": " + m.To + " hat die Kopie noch nicht bestätigt. HostDeck versucht es weiter.", Link: "#/projekte"})
	}
}

// shiftMoved schließt einen Umzug ab, den das Ziel bestätigt hat.
func (d *Dienst) shiftMoved(id string, out io.Writer, gate, addr string) {
	now := d.now()
	due := now.Add(shiftKeepDays * 24 * time.Hour)
	var m ShiftMove
	d.update(id, func(x *ShiftMove) {
		x.Phase, x.Moved, x.Due, x.Forward = PhaseMoved, &now, &due, len(x.Domains) > 0
		x.Retry, x.Error = nil, ""
		m = *x
	})
	list := strings.Join(m.Projects, ", ")
	pause := time.Duration(m.Pause) * time.Second
	fmt.Fprintf(out, "\n✓ Umgezogen in %s Pause.\n", shortDur(pause))
	if len(m.Domains) > 0 {
		var hosts []string
		for _, x := range m.Domains {
			hosts = append(hosts, x.Host)
		}
		fmt.Fprintf(out, "Stelle jetzt den DNS-Eintrag von %s auf %s um. Bis dahin leitet %s weiter.\n", strings.Join(shiftHosts(hosts), ", "), m.IP, m.From)
	}
	if len(m.Games) > 0 {
		fmt.Fprintf(out, "Starte die Spielserver jetzt im Panel, sobald die Adresse des Knotens dort auf %s zeigt.\n", m.To)
	}
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Projekt verschoben: " + list + " läuft jetzt auf " + m.To + " (Pause " + shortDur(pause) + ")", Addr: addr, Gate: gate})
	_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapProject, Level: ueberwachung.LevelOK, Title: "Projekt verschoben", Text: list + " läuft jetzt auf " + m.To + ".", Link: "#/projekte"})
}

func shortDur(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d >= time.Hour {
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

type prefixOut struct {
	w      io.Writer
	prefix string
}

func (p prefixOut) Write(b []byte) (int, error) {
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if l == "" {
			continue
		}
		if _, err := io.WriteString(p.w, p.prefix+l); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func prefixed(w io.Writer, prefix string) io.Writer { return prefixOut{w: w, prefix: prefix} }

// shiftUndo nimmt einen gescheiterten Umzug zurück: Kopie auf dem Ziel
// weg, alte Fassung wieder an. Eigener Kontext: auch nach Abbruch.
func (d *Dienst) shiftUndo(_ context.Context, id string, req ShiftRequest, unpacked bool, out io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	fmt.Fprintf(out, "\nZurück auf den Stand vorher\n")
	// Ein Neustart des Dienstes dort nimmt die Sperre mit; ohne sie nähme
	// der Server das Aufräumen nicht an.
	d.relock(ctx, req.To, id, out)
	if err := d.shiftCall(ctx, req.To, shiftReq{Op: opDiscard, ID: id}, prefixed(out, "  "+req.To+": "), nil); err != nil {
		fmt.Fprintf(out, "✗ %s: Kopie entfernen: %v\n", req.To, err)
		d.update(id, func(m *ShiftMove) {
			m.Error = "Die halbe Kopie auf " + req.To + " ließ sich nicht entfernen: " + err.Error()
		})
	}
	d.relock(ctx, req.From, id, out)
	if err := d.shiftCall(ctx, req.From, shiftReq{Op: opResume, ID: id}, prefixed(out, "  "+req.From+": "), nil); err != nil {
		fmt.Fprintf(out, "✗ %s: wieder starten: %v\n", req.From, err)
		d.update(id, func(m *ShiftMove) {
			m.Phase = PhaseAttend
			m.Error = "Die Projekte auf " + req.From + " ließen sich nicht wieder starten: " + err.Error()
		})
		return
	}
	fmt.Fprintf(out, "✓ %s läuft wieder auf %s.\n", strings.Join(req.Projects, ", "), req.From)
}

// shiftFailed hält einen gescheiterten Umzug fest.
func (d *Dienst) shiftFailed(id, why string, undone bool, gate, addr string) {
	now := d.now()
	var list, to string
	d.update(id, func(m *ShiftMove) {
		if m.Phase != PhaseAttend {
			m.Phase = PhaseAborted
		}
		if m.Error == "" {
			m.Error = why
		} else {
			m.Error = why + ". " + m.Error
		}
		m.Ended = &now
		list, to = strings.Join(m.Projects, ", "), m.To
	})
	d.logMove(id, "✗ "+why)
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Projekt verschieben nach " + to + " gescheitert: " + list + ". " + why, Addr: addr, Gate: gate})
	_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapProject, Level: ueberwachung.LevelErr, Title: "Projekt verschieben gescheitert", Text: list + ": " + clip(why), Link: "#/projekte"})
}

// ---------- Zurück und Abschließen ----------

// ShiftStepPreview ist die Vorschau von Zurück oder Abschließen.
type ShiftStepPreview struct {
	ID      string   `json:"id"`
	Steps   []string `json:"schritte"`
	Remove  []string `json:"loeschen,omitempty"`
	Notes   []string `json:"hinweise,omitempty"`
	Problem string   `json:"problem,omitempty"`
	Back    string   `json:"rueckweg,omitempty"`
}

func (d *Dienst) moveCopy(id string) *ShiftMove {
	b := d.book()
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.find(id)
	if m == nil {
		return nil
	}
	c := *m
	return &c
}

func (d *Dienst) backPreview(m *ShiftMove) ShiftStepPreview {
	p := ShiftStepPreview{ID: m.ID}
	list := strings.Join(m.Projects, ", ")
	if m.Phase != PhaseMoved && m.Phase != PhaseConfirm {
		p.Problem = "Zurück geht nur nach einem fertigen Umzug, der noch nicht abgeschlossen ist."
		return p
	}
	p.Steps = []string{
		"Auf " + m.To + " hält HostDeck " + list + " an (startet auch nach einem Neustart nicht) und schaltet ihre Domains dort ab.",
		"Auf " + m.From + " startet die alte Fassung wieder, mit ihren Domains wie vor dem Umzug.",
	}
	p.Notes = []string{"Was " + list + " seit dem Umzug auf " + m.To + " geschrieben hat, ist in der alten Fassung nicht dabei. Die angehaltene Kopie bleibt auf " + m.To + " liegen, bis du abschließt."}
	if len(m.Domains) > 0 {
		p.Notes = append(p.Notes, "Hast du den DNS-Eintrag schon umgestellt, stell ihn wieder auf "+m.From+" zurück.")
	}
	if len(m.Games) > 0 {
		p.Steps[0] = "Auf " + m.To + " hält HostDeck " + list + " an (startet auch nach einem Neustart nicht) und schaltet ihre Domains dort ab. Laufen dort noch Spielserver, bricht es vorher ab, ohne etwas zu ändern: Stoppe sie zuerst im Panel."
		p.Notes = append(p.Notes, "Hast du im Panel die Adresse des Knotens oder Allocations geändert, stell sie wieder auf "+m.From+" zurück. Die Spielserver startest du danach im Panel.")
	}
	p.Back = "Danach kannst du jederzeit neu verschieben."
	return p
}

func (d *Dienst) finishPreview(ctx context.Context, m *ShiftMove) ShiftStepPreview {
	p := ShiftStepPreview{ID: m.ID}
	if m.Phase != PhaseMoved && m.Phase != PhaseBack {
		p.Problem = "Abschließen geht nach einem Umzug oder nach Zurück."
		return p
	}
	old := m.From
	if m.Phase == PhaseBack {
		old = m.To
	}
	for _, s := range []string{m.From, m.To} {
		var f ShiftFinish
		if err := d.shiftCall(ctx, s, shiftReq{Op: opFinishPlan, ID: m.ID}, nil, &f); err != nil {
			p.Problem = s + ": " + err.Error()
			return p
		}
		for _, x := range f.Remove {
			p.Remove = append(p.Remove, s+": "+x)
		}
		for _, x := range f.Keep {
			p.Notes = append(p.Notes, s+": bleibt liegen: "+x)
		}
		for _, x := range f.Problems {
			if p.Problem == "" {
				p.Problem = s + ": " + x
			}
		}
	}
	p.Steps = []string{"HostDeck löscht die Fassung auf " + old + ", die nicht mehr läuft (Liste unten), und die Arbeitsdateien des Umzugs auf beiden Servern."}
	if m.Phase == PhaseMoved && m.Forward {
		p.Steps = append(p.Steps, "Die Weiterleitung auf "+m.From+" geht mit weg. Zeigt der DNS-Eintrag noch nicht auf "+m.To+", sind die Domains danach nicht erreichbar.")
		if !allSwitched(m.Domains) {
			p.Notes = append(p.Notes, "Der DNS-Eintrag zeigt laut zuständigem Nameserver noch nicht überall auf "+m.To+".")
		}
	}
	p.Back = "Das lässt sich nicht rückgängig machen; Backups des Servers bleiben, wie sie sind."
	return p
}

func allSwitched(ds []ShiftDomain) bool {
	for _, x := range ds {
		if x.Switched == nil {
			return false
		}
	}
	return true
}

type shiftIDReq struct {
	ID string `json:"id"`
}

func (d *Dienst) shiftStepTarget(w http.ResponseWriter, r *http.Request) *ShiftMove {
	var req shiftIDReq
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: err.Error()})
		return nil
	}
	m := d.moveCopy(req.ID)
	if m == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Diesen Umzug gibt es nicht."})
		return nil
	}
	return m
}

func (d *Dienst) handleShiftBackPlan(w http.ResponseWriter, r *http.Request) {
	if m := d.shiftStepTarget(w, r); m != nil {
		writeJSON(w, http.StatusOK, d.backPreview(m))
	}
}

func (d *Dienst) handleShiftFinishPlan(w http.ResponseWriter, r *http.Request) {
	m := d.shiftStepTarget(w, r)
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	writeJSON(w, http.StatusOK, d.finishPreview(ctx, m))
}

// startStep startet Zurück oder Abschließen im Hintergrund.
func (d *Dienst) startStep(w http.ResponseWriter, r *http.Request, m *ShiftMove, what string, run func(ctx context.Context, m *ShiftMove, out io.Writer) error) {
	b := d.book()
	b.mu.Lock()
	for _, x := range b.moves {
		if b.busy[x.ID] {
			b.mu.Unlock()
			writeJSON(w, http.StatusConflict, apiError{Error: "Gerade läuft schon ein Schritt eines Umzugs. Bitte warten."})
			return
		}
	}
	b.busy[m.ID] = true
	if x := b.find(m.ID); x != nil {
		x.Running = what
		x.Error = ""
	}
	d.saveMoves(b)
	b.mu.Unlock()
	gate, addr := visitor(r)
	list := strings.Join(m.Projects, ", ")
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: what + " gestartet: " + list, Addr: addr, Gate: gate})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		out := &moveWriter{d: d, id: m.ID}
		fmt.Fprintf(out, "\n%s\n", what)
		ctx := d.context()
		taken, err := d.lockBoth(ctx, m.ID, m.From, m.To, what+": "+list, out)
		if err == nil {
			stop := d.shiftBeat(ctx, m.ID, taken)
			err = run(ctx, m, out)
			stop()
			d.unlockAll(m.ID, taken)
		}
		b.mu.Lock()
		delete(b.busy, m.ID)
		if x := b.find(m.ID); x != nil {
			x.Running = ""
			if err != nil {
				x.Error = what + ": " + err.Error()
			}
		}
		d.saveMoves(b)
		b.mu.Unlock()
		text := what + " fertig: " + list
		if err != nil {
			fmt.Fprintf(out, "✗ %v\n", err)
			text = what + " gescheitert: " + list + ". " + err.Error()
		}
		d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: text, Addr: addr, Gate: gate})
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"id": m.ID})
}

func (d *Dienst) handleShiftBack(w http.ResponseWriter, r *http.Request) {
	m := d.shiftStepTarget(w, r)
	if m == nil {
		return
	}
	if p := d.backPreview(m); p.Problem != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: p.Problem})
		return
	}
	d.startStep(w, r, m, "Zurück", func(ctx context.Context, m *ShiftMove, out io.Writer) error {
		if err := d.shiftCall(ctx, m.To, shiftReq{Op: opHalt, ID: m.ID}, prefixed(out, "  "+m.To+": "), nil); err != nil {
			return fmt.Errorf("%s: anhalten: %v", m.To, err)
		}
		if err := d.shiftCall(ctx, m.From, shiftReq{Op: opResume, ID: m.ID}, prefixed(out, "  "+m.From+": "), nil); err != nil {
			d.update(m.ID, func(x *ShiftMove) { x.Phase = PhaseAttend })
			return fmt.Errorf("%s: wieder starten: %v. Die Projekte laufen gerade nirgends; bitte auf %s nachsehen", m.From, err, m.From)
		}
		now := d.now()
		due := now.Add(shiftKeepDays * 24 * time.Hour)
		d.update(m.ID, func(x *ShiftMove) {
			x.Phase, x.Forward, x.Due, x.Reminded, x.Retry = PhaseBack, false, &due, false, nil
		})
		fmt.Fprintf(out, "✓ %s läuft wieder auf %s.\n", strings.Join(m.Projects, ", "), m.From)
		return nil
	})
}

func (d *Dienst) handleShiftFinish(w http.ResponseWriter, r *http.Request) {
	m := d.shiftStepTarget(w, r)
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	p := d.finishPreview(ctx, m)
	cancel()
	if p.Problem != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: p.Problem})
		return
	}
	d.startStep(w, r, m, "Abschließen", func(ctx context.Context, m *ShiftMove, out io.Writer) error {
		var errs []string
		for _, s := range []string{m.From, m.To} {
			if err := d.shiftCall(ctx, s, shiftReq{Op: opFinish, ID: m.ID}, prefixed(out, "  "+s+": "), nil); err != nil {
				errs = append(errs, s+": "+err.Error())
			}
		}
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "; ") + ". Ein zweiter Versuch räumt den Rest auf")
		}
		now := d.now()
		d.update(m.ID, func(x *ShiftMove) { x.Phase, x.Ended, x.Forward = PhaseDone, &now, false })
		fmt.Fprintf(out, "✓ Abgeschlossen.\n")
		return nil
	})
}

// handleShiftDNS prüft die Domains eines Umzugs sofort.
func (d *Dienst) handleShiftDNS(w http.ResponseWriter, r *http.Request) {
	m := d.shiftStepTarget(w, r)
	if m == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	d.checkShiftDNS(ctx, m.ID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- Im Hintergrund: DNS, Weiterleitung, Erinnerung ----------

// ShiftDNSEvery ist der Abstand der DNS-Prüfung.
var ShiftDNSEvery = 5 * time.Minute

// watchShifts prüft regelmäßig die Domains umgezogener Projekte, schaltet
// die Weiterleitung ab, wenn die alte Adresse abgelaufen ist, und erinnert
// ans Abschließen. Beim Start bringt es Umzüge zu Ende, die ein Neustart
// des Dienstes unterbrochen hat.
func (d *Dienst) watchShifts(ctx context.Context) {
	d.resumeShifts(ctx)
	t := time.NewTicker(ShiftDNSEvery)
	defer t.Stop()
	for {
		b := d.book()
		b.mu.Lock()
		var ids []string
		for _, m := range b.moves {
			if m.Phase == PhaseMoved || m.Phase == PhaseBack {
				ids = append(ids, m.ID)
			}
		}
		b.mu.Unlock()
		d.retryConfirms(ctx)
		for _, id := range ids {
			d.checkShiftDNS(ctx, id)
			d.remindShift(id)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// resumeShifts: Ein Umzug, den ein Neustart dieses Dienstes mitten im Lauf
// traf, wird zu Ende gebracht oder zurückgenommen. Zurückgenommen wird nur,
// solange die Quelle nicht losgelassen hat; danach bestätigt retryConfirms.
func (d *Dienst) resumeShifts(ctx context.Context) {
	b := d.book()
	b.mu.Lock()
	var todo []ShiftMove
	for _, m := range b.moves {
		if (m.Phase == PhaseStart || m.Phase == PhaseRelease) && !b.busy[m.ID] {
			todo = append(todo, *m)
		}
	}
	b.mu.Unlock()
	for _, m := range todo {
		out := &moveWriter{d: d, id: m.ID}
		fmt.Fprintf(out, "\nDer Hauptserver wurde mitten im Umzug neu gestartet.\n")
		req := ShiftRequest{Projects: m.Projects, From: m.From, To: m.To}
		if m.Phase == PhaseRelease && d.releaseAgain(ctx, &m, out) == nil {
			d.update(m.ID, func(x *ShiftMove) { x.Phase = PhaseConfirm })
			err := d.confirmTarget(ctx, m.ID, m.To, out)
			d.unlockAll(m.ID, []string{m.From, m.To})
			if err != nil {
				d.confirmWaiting(m.ID, err, "", "Hauptserver")
				continue
			}
			d.shiftMoved(m.ID, out, "", "Hauptserver")
			continue
		}
		d.shiftUndo(ctx, m.ID, req, true, out)
		d.unlockAll(m.ID, []string{m.From, m.To})
		d.shiftFailed(m.ID, "Abgebrochen: Der Hauptserver wurde mitten im Umzug neu gestartet", true, "", "Hauptserver")
	}
}

// releaseAgain bringt das Loslassen zu Ende, das ein Neustart unterbrochen
// hat: nur, wenn das Ziel seine Kopie noch hält (sonst hat es sie
// angehalten, und der Umzug wird zurückgenommen). Hat die Quelle schon
// losgelassen, ist das Loslassen ein zweites Mal nichts Neues.
func (d *Dienst) releaseAgain(ctx context.Context, m *ShiftMove, out io.Writer) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := d.shiftCall(cctx, m.To, shiftReq{Op: opBeat, ID: m.ID}, nil, nil); err != nil {
		fmt.Fprintf(out, "✗ %s: %v\n", m.To, err)
		return err
	}
	d.relock(cctx, m.From, m.ID, out)
	var hosts []string
	for _, x := range m.Domains {
		hosts = append(hosts, x.Host)
	}
	err := d.shiftCall(cctx, m.From, shiftReq{Op: opRelease, ID: m.ID, Forward: &ShiftForward{IP: m.IP, Hosts: shiftHosts(hosts)}}, prefixed(out, "  "+m.From+": "), nil)
	if err != nil {
		fmt.Fprintf(out, "✗ %s: %v\n", m.From, err)
	}
	return err
}

// retryConfirms lässt das Ziel Umzüge bestätigen, bei denen das noch nicht
// geklappt hat. Die Quelle hat dort losgelassen: Die Kopie auf dem Ziel ist
// die einzige Fassung und wird nie von selbst verworfen.
func (d *Dienst) retryConfirms(ctx context.Context) {
	b := d.book()
	b.mu.Lock()
	now := d.now()
	var due []ShiftMove
	for _, m := range b.moves {
		if m.Phase == PhaseConfirm && !b.busy[m.ID] && (m.Retry == nil || !now.Before(*m.Retry)) {
			b.busy[m.ID] = true
			m.Running = "Bestätigen"
			due = append(due, *m)
		}
	}
	if len(due) > 0 {
		d.saveMoves(b)
	}
	b.mu.Unlock()
	for _, m := range due {
		out := &moveWriter{d: d, id: m.ID}
		fmt.Fprintf(out, "\n%s die Kopie bestätigen lassen (Versuch %d)\n", m.To, m.Tries+1)
		err := d.confirmTarget(ctx, m.ID, m.To, out)
		d.unlockAll(m.ID, []string{m.To})
		b.mu.Lock()
		delete(b.busy, m.ID)
		if x := b.find(m.ID); x != nil {
			x.Running = ""
		}
		d.saveMoves(b)
		b.mu.Unlock()
		if err != nil {
			fmt.Fprintf(out, "✗ %v\n", err)
			d.confirmWaiting(m.ID, err, "", "Hauptserver")
			continue
		}
		d.shiftMoved(m.ID, out, "", "Hauptserver")
	}
}

func (d *Dienst) checkShiftDNS(ctx context.Context, id string) {
	m := d.moveCopy(id)
	if m == nil || m.Phase != PhaseMoved || len(m.Domains) == 0 {
		return
	}
	now := d.now()
	doms := append([]ShiftDomain(nil), m.Domains...)
	for i := range doms {
		a := d.shiftResolve(ctx, doms[i].Host)
		doms[i].Now, doms[i].Error = nil, a.Err
		ok := len(a.Records) > 0
		for _, r := range a.Records {
			doms[i].Now = append(doms[i].Now, r.IP.String())
			if !sameIP(r.IP, doms[i].Want) {
				ok = false
			}
		}
		t := now
		doms[i].Checked = &t
		if ok && doms[i].Switched == nil {
			doms[i].Switched = &t
		}
		if !ok {
			doms[i].Switched = nil
		}
	}
	d.update(id, func(x *ShiftMove) { x.Domains = doms })
	if !m.Forward || !allSwitched(doms) {
		return
	}
	// Die alte Adresse darf abgelaufen sein: TTL ab der Umstellung.
	for _, x := range doms {
		wait := time.Duration(x.TTL) * time.Second
		if wait <= 0 {
			wait = time.Hour
		}
		if now.Before(x.Switched.Add(wait)) {
			return
		}
	}
	out := &moveWriter{d: d, id: id}
	fmt.Fprintf(out, "\nDNS zeigt auf %s, die alte Adresse ist abgelaufen: Weiterleitung auf %s abschalten\n", m.To, m.From)
	err := d.shiftCall(ctx, m.From, shiftReq{Op: opUnforward, ID: id}, prefixed(out, "  "+m.From+": "), nil)
	if errors.Is(err, errNoLease) || (err != nil && strings.Contains(err.Error(), errNoLease.Error())) {
		// Ohne Sperre: einmal sperren, dann nochmal.
		if taken, lerr := d.lockBoth(ctx, id, m.From, m.To, "Weiterleitung abschalten", out); lerr == nil {
			err = d.shiftCall(ctx, m.From, shiftReq{Op: opUnforward, ID: id}, prefixed(out, "  "+m.From+": "), nil)
			d.unlockAll(id, taken)
		} else {
			err = lerr
		}
	}
	if err != nil {
		fmt.Fprintf(out, "✗ %v (HostDeck versucht es wieder)\n", err)
		return
	}
	d.update(id, func(x *ShiftMove) { x.Forward = false })
	fmt.Fprintf(out, "✓ Weiterleitung abgeschaltet.\n")
	d.note(protokoll.Entry{Kind: protokoll.Verbund, Text: "Weiterleitung auf " + m.From + " abgeschaltet: " + strings.Join(m.Projects, ", ") + " (DNS zeigt auf " + m.To + ")", Addr: "Hauptserver"})
}

func sameIP(ip net.IP, want string) bool {
	w := net.ParseIP(want)
	return w != nil && ip.Equal(w)
}

func (d *Dienst) remindShift(id string) {
	m := d.moveCopy(id)
	if m == nil || m.Due == nil || m.Reminded || d.now().Before(*m.Due) {
		return
	}
	d.update(id, func(x *ShiftMove) { x.Reminded = true })
	list := strings.Join(m.Projects, ", ")
	where := m.From
	if m.Phase == PhaseBack {
		where = m.To
	}
	_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapProject, Level: ueberwachung.LevelWarn,
		Title: "Umzug abschließen", Text: fmt.Sprintf("%s: Die alte Fassung liegt seit %d Tagen angehalten auf %s. Abschließen gibt den Platz frei.", list, shiftKeepDays, where), Link: "#/projekte"})
}
