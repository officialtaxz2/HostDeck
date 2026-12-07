package dienst

// Projekt verschieben (Etappe 3 im Plan „Mehrere Server“): die Seite jedes
// Servers. Der Hauptserver führt den Umzug (verschieben_haupt.go) und
// spricht dazu mit Quelle und Ziel, auch wenn eins davon er selbst ist.
// Jeder Auftrag geht an POST /api/gespraech/verschieben und antwortet als
// Zeilen (NDJSON): Ausgabe {"zeile": …}, am Ende {"ergebnis": …} oder
// {"fehler": …}. Der Datenstrom läuft getrennt: GET …/verschieben/paket
// liefert ihn von der Quelle, POST …/verschieben/eingang nimmt ihn auf dem
// Ziel an.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/lauf"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
	"github.com/officialtaxz2/hostdeck/internal/verschieben"
)

// Pfade des Gesprächs fürs Verschieben.
const (
	shiftPath   = verbund.InternalPrefix + "verschieben"
	shiftPack   = verbund.InternalPrefix + "verschieben/paket"
	shiftIntake = verbund.InternalPrefix + "verschieben/eingang"
)

// IntakePath nimmt den Datenstrom an; er darf größer sein als andere
// Aufträge.
const IntakePath = shiftIntake

// ShiftLease ist so lange gültig, wie der Hauptserver sich meldet. Bleibt
// er länger weg, gibt der Server die Sperre frei und räumt auf (Quelle:
// Projekt wieder starten; Ziel: halb fertige Kopie anhalten).
var ShiftLease = 10 * time.Minute

// Shifter ist, was ein Server beim Verschieben tut. Die Umsetzung (Docker,
// restic, Caddy) liegt in cmd/hostdeck.
type Shifter interface {
	// SourceCheck beschreibt die Projekte für die Vorschau (Quelle).
	SourceCheck(ctx context.Context, projects []string) (ShiftSource, error)
	// TargetCheck prüft, ob das Ziel passt.
	TargetCheck(ctx context.Context, need ShiftNeed) (ShiftTarget, error)
	// Pack hält die Projekte an und gibt ihre Daten in den Strom (Quelle).
	// Danach bleiben sie aus, vermerkt als unterbrochen: Endet der Umzug
	// ohne Freigabe, startet Resume sie wieder (auch die Rettung nach einem
	// Neustart des Dienstes).
	Pack(ctx context.Context, id, password string, projects []string, sink *verschieben.Sink) error
	// Receive schreibt den Strom ins Arbeitsverzeichnis des Umzugs (Ziel).
	Receive(ctx context.Context, id, password string, r io.Reader, out io.Writer) error
	// Unpack spielt auf dem Ziel zurück und richtet Domains und Ports ein.
	Unpack(ctx context.Context, id string, out io.Writer) (ShiftUnpacked, error)
	// Release (Quelle): Das Ziel läuft. Die alte Fassung bleibt aus (startet
	// auch nach einem Neustart nicht), ihre Domains leiten zum Ziel weiter.
	Release(ctx context.Context, id string, fwd ShiftForward, out io.Writer) error
	// Confirm (Ziel): Die Kopie ist jetzt die echte; Ablauf der Sperre
	// hält sie nicht mehr an. Hat das Ziel sie angehalten, weil sich der
	// Hauptserver nicht mehr meldete, startet Confirm sie wieder: Der
	// Hauptserver bestätigt erst, wenn die Quelle losgelassen hat.
	Confirm(ctx context.Context, id string, out io.Writer) error
	// Resume (Quelle): wieder starten, Weiterleitung zurücknehmen (Abbruch
	// oder Zurück).
	Resume(ctx context.Context, id string, out io.Writer) error
	// Unforward (Quelle): Weiterleitungen abschalten; die Domains zeigen
	// jetzt aufs Ziel.
	Unforward(ctx context.Context, id string, out io.Writer) error
	// Halt (Ziel): Kopie anhalten und ihre Domains abschalten (Zurück).
	Halt(ctx context.Context, id string, out io.Writer) error
	// Discard (Ziel): halb fertige oder angehaltene Kopie entfernen.
	Discard(ctx context.Context, id string, out io.Writer) error
	// FinishPlan nennt, was Abschließen hier löscht; Finish tut es.
	FinishPlan(ctx context.Context, id string) (ShiftFinish, error)
	Finish(ctx context.Context, id string, out io.Writer) error
	// Expired: Der Hauptserver meldet sich nicht mehr.
	Expired(id string, out io.Writer)
	// Unfinished nennt die Umzüge, die hier mitten in einem Schritt stehen
	// (Quelle packt oder hält an, Ziel empfängt oder hat ausgepackt).
	Unfinished() []string
}

// ShiftSource beschreibt die Quelle für die Vorschau.
type ShiftSource struct {
	Host     string                `json:"rechner"`
	Arch     string                `json:"arch"`
	IPs      []string              `json:"adressen,omitempty"`
	Projects []verschieben.Project `json:"projekte"`
	// Related: Projekte, die mit den gewählten zusammenhängen, mit Grund.
	Related map[string][]string `json:"zusammen,omitempty"`
	// Sites: Domain → Problem; leer: eigene Datei, zieht mit um.
	Sites    map[string]string `json:"seiten,omitempty"`
	RAM      int64             `json:"ram"` // Arbeitsspeicher der Projekte jetzt
	Busy     string            `json:"belegt,omitempty"`
	Problems []string          `json:"probleme,omitempty"`
	Notes    []string          `json:"hinweise,omitempty"`
	// Commands: Projekt → eigener Befehl beim Aktualisieren; er zieht mit.
	Commands map[string]string `json:"befehle,omitempty"`
}

// ShiftNeed ist, was das Ziel für die Projekte bieten muss.
type ShiftNeed struct {
	Projects   []string           `json:"projekte"`
	Dirs       []string           `json:"ordner,omitempty"`
	Volumes    []string           `json:"volumes,omitempty"`
	Containers []string           `json:"container,omitempty"`
	Networks   []string           `json:"netze,omitempty"`
	Ports      []verschieben.Port `json:"ports,omitempty"`
	Domains    []string           `json:"domains,omitempty"`
	Size       int64              `json:"groesse"`
	RAM        int64              `json:"ram"`
	Arch       string             `json:"arch"`
}

// ShiftTarget ist die Prüfung des Ziels.
type ShiftTarget struct {
	Host     string   `json:"rechner"`
	Arch     string   `json:"arch"`
	IPs      []string `json:"adressen,omitempty"`
	Docker   string   `json:"docker,omitempty"` // Version; leer: fehlt
	Free     int64    `json:"frei"`             // Byte, wo die Daten hinkommen
	RAMFree  int64    `json:"ram_frei"`
	Caddy    string   `json:"caddy"` // da, fehlt, ungeordnet
	Closed   []string `json:"geschlossen,omitempty"`
	Busy     string   `json:"belegt,omitempty"`
	Problems []string `json:"probleme,omitempty"`
	Notes    []string `json:"hinweise,omitempty"`
	// Commands: Das Ziel nimmt eigene Befehle beim Aktualisieren an. Ein
	// älteres HostDeck sagt nichts dazu; dann kommen sie nicht mit.
	Commands bool `json:"befehle,omitempty"`
}

// ShiftUnpacked ist das Ergebnis auf dem Ziel.
type ShiftUnpacked struct {
	OK bool `json:"ok"`
	// Commands: Projekte, deren eigener Befehl hier angelegt wurde.
	Commands   []string `json:"befehle,omitempty"`
	NotRunning []string `json:"laufen_nicht,omitempty"`
	Domains    []string `json:"domains,omitempty"` // eingerichtet
	Problems   []string `json:"probleme,omitempty"`
}

// ShiftForward sagt der Quelle, wohin ihre Domains weiterleiten.
type ShiftForward struct {
	IP    string   `json:"ip"`
	Hosts []string `json:"domains"`
}

// ShiftFinish ist die Vorschau von Abschließen auf einem Server.
type ShiftFinish struct {
	Remove   []string `json:"loeschen"`
	Keep     []string `json:"bleibt,omitempty"`
	Problems []string `json:"probleme,omitempty"`
}

// shiftReq ist ein Auftrag an POST /api/gespraech/verschieben.
type shiftReq struct {
	Op       string        `json:"op"`
	ID       string        `json:"id,omitempty"`
	Projects []string      `json:"projekte,omitempty"`
	Need     *ShiftNeed    `json:"bedarf,omitempty"`
	Forward  *ShiftForward `json:"weiterleitung,omitempty"`
	// What steht in der Laufsperre (sperren).
	What string `json:"was,omitempty"`
}

// shiftLine ist eine Zeile der Antwort.
type shiftLine struct {
	Line   string          `json:"zeile,omitempty"`
	Result json.RawMessage `json:"ergebnis,omitempty"`
	Error  string          `json:"fehler,omitempty"`
}

// Aufträge.
const (
	opSourceCheck = "quelle-pruefen"
	opTargetCheck = "ziel-pruefen"
	opLock        = "sperren"
	opBeat        = "puls"
	opUnlock      = "freigeben"
	opUnpack      = "auspacken"
	opRelease     = "loslassen"
	opConfirm     = "bestaetigen"
	opResume      = "wieder-starten"
	opUnforward   = "weiterleitung-aus"
	opHalt        = "anhalten"
	opDiscard     = "verwerfen"
	opFinishPlan  = "abschluss-vorschau"
	opFinish      = "abschliessen"
)

var shiftIDRE = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[a-z0-9]{4,12}$`)

// ValidShiftID prüft die Kennung eines Umzugs; sie steht in Ordnernamen.
func ValidShiftID(id string) bool { return shiftIDRE.MatchString(id) }

// lease ist die Laufsperre eines Umzugs auf diesem Server.
type lease struct {
	lock  *lauf.Lock
	until time.Time
}

// shiftLocks hält die Sperren der Umzüge (meist höchstens eine).
type shiftLocks struct {
	mu   sync.Mutex
	all  map[string]*lease
	once sync.Once
}

func (d *Dienst) takeLease(id, what string) error {
	d.shift.mu.Lock()
	defer d.shift.mu.Unlock()
	if d.shift.all == nil {
		d.shift.all = map[string]*lease{}
	}
	if l := d.shift.all[id]; l != nil {
		l.until = d.now().Add(ShiftLease)
		return nil
	}
	if what == "" {
		what = "Projekt verschieben"
	}
	lk, err := lauf.TakeIn(d.RunDir, what)
	if err != nil {
		return err
	}
	d.shift.all[id] = &lease{lock: lk, until: d.now().Add(ShiftLease)}
	d.shift.once.Do(func() {
		d.wg.Add(1)
		go func() { defer d.wg.Done(); d.watchLeases() }()
	})
	return nil
}

// touchLease verlängert die Sperre; false: Es gibt keine.
func (d *Dienst) touchLease(id string) bool {
	d.shift.mu.Lock()
	defer d.shift.mu.Unlock()
	l := d.shift.all[id]
	if l == nil {
		return false
	}
	l.until = d.now().Add(ShiftLease)
	return true
}

func (d *Dienst) dropLease(id string) {
	d.shift.mu.Lock()
	l := d.shift.all[id]
	delete(d.shift.all, id)
	d.shift.mu.Unlock()
	if l != nil {
		l.lock.Release()
	}
}

// watchLeases gibt Sperren frei, zu denen sich der Hauptserver nicht mehr
// meldet, und lässt den Server aufräumen.
func (d *Dienst) watchLeases() {
	ctx := d.context()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := d.now()
		var gone []string
		d.shift.mu.Lock()
		for id, l := range d.shift.all {
			if now.After(l.until) {
				gone = append(gone, id)
			}
		}
		d.shift.mu.Unlock()
		for _, id := range gone {
			d.logf("Projekt verschieben %s: Der Hauptserver meldet sich nicht mehr; HostDeck räumt auf", id)
			if d.Shift != nil {
				d.Shift.Expired(id, &logWriter{d: d})
			}
			d.dropLease(id)
		}
	}
}

// ShiftRecoverTries und ShiftRecoverWait: Wie oft und in welchem Abstand
// recoverShifts die Laufsperre versucht.
var (
	ShiftRecoverTries = 40
	ShiftRecoverWait  = 15 * time.Second
)

// recoverShifts: Ein Neustart dieses Dienstes nimmt die Sperren der Umzüge
// mit, und ohne Sperre führt der Hauptserver einen halben Umzug nicht
// weiter. Wie beim Ablauf der Sperre startet die Quelle die Projekte wieder,
// und das Ziel hält seine Kopie an; das Entfernen übernimmt der Hauptserver.
func (d *Dienst) recoverShifts(ctx context.Context) {
	for _, id := range d.Shift.Unfinished() {
		// Nach einem Update hält oft noch das Einrichten die Laufsperre.
		var err error
		for try := 0; ; try++ {
			if err = d.takeLease(id, "Projekt verschieben: aufräumen"); err == nil || try >= ShiftRecoverTries {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(ShiftRecoverWait):
			}
		}
		if err != nil {
			d.logf("Projekt verschieben %s: nach dem Neustart nicht aufgeräumt (%v)", id, err)
			continue
		}
		d.logf("Projekt verschieben %s: HostDeck wurde mitten im Umzug neu gestartet und räumt auf", id)
		d.Shift.Expired(id, &logWriter{d: d})
		d.dropLease(id)
	}
}

// logWriter schreibt Ausgabe ins Log des Dienstes.
type logWriter struct{ d *Dienst }

func (l *logWriter) Write(p []byte) (int, error) {
	for _, s := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if s != "" {
			l.d.logf("  %s", s)
		}
	}
	return len(p), nil
}

// keepLease verlängert die Sperre, solange ein langer Auftrag läuft.
func (d *Dienst) keepLease(ctx context.Context, id string) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				d.touchLease(id)
			}
		}
	}()
	return cancel
}

// lineOut schreibt Zeilen als NDJSON und gibt sie sofort weiter.
type lineOut struct {
	mu   sync.Mutex
	w    io.Writer
	fl   http.Flusher
	part []byte
}

func newLineOut(w http.ResponseWriter) *lineOut {
	fl, _ := w.(http.Flusher)
	return &lineOut{w: w, fl: fl}
}

func (o *lineOut) send(l shiftLine) {
	b, _ := json.Marshal(l)
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = o.w.Write(append(b, '\n'))
	if o.fl != nil {
		o.fl.Flush()
	}
}

// Write macht aus Ausgabe Zeilen.
func (o *lineOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	o.part = append(o.part, p...)
	var lines []string
	for {
		i := strings.IndexByte(string(o.part), '\n')
		if i < 0 {
			break
		}
		lines = append(lines, strings.TrimRight(string(o.part[:i]), "\r "))
		o.part = o.part[i+1:]
	}
	o.mu.Unlock()
	for _, l := range lines {
		o.send(shiftLine{Line: l})
	}
	return len(p), nil
}

func (o *lineOut) end(v any, err error) {
	o.mu.Lock()
	rest := strings.TrimSpace(string(o.part))
	o.part = nil
	o.mu.Unlock()
	if rest != "" {
		o.send(shiftLine{Line: rest})
	}
	if err != nil {
		o.send(shiftLine{Error: err.Error()})
		return
	}
	b, _ := json.Marshal(v)
	if v == nil {
		b = []byte("{}")
	}
	o.send(shiftLine{Result: b})
}

// handleShift nimmt einen Auftrag des Hauptservers an (oder vom
// Hauptserver an sich selbst, siehe shiftLocal).
func (d *Dienst) handleShift(w http.ResponseWriter, r *http.Request) {
	if d.Shift == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "Projekte verschieben geht auf diesem Server nicht."})
		return
	}
	var req shiftReq
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Ungültiger Auftrag."})
		return
	}
	if req.ID != "" && !ValidShiftID(req.ID) {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Ungültige Kennung des Umzugs."})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	out := newLineOut(w)
	res, err := d.shiftOp(r.Context(), req, out)
	out.end(res, err)
}

var errNoLease = errors.New("dieser Umzug hält hier keine Sperre (mehr): Der Hauptserver hat sich zu lange nicht gemeldet, oder HostDeck wurde hier neu gestartet; der Server hat aufgeräumt")

func (d *Dienst) shiftOp(ctx context.Context, req shiftReq, out io.Writer) (any, error) {
	needID := func() error {
		if req.ID == "" {
			return errors.New("Kennung des Umzugs fehlt")
		}
		return nil
	}
	needLease := func() error {
		if err := needID(); err != nil {
			return err
		}
		if !d.touchLease(req.ID) {
			return errNoLease
		}
		return nil
	}
	switch req.Op {
	case opSourceCheck:
		res, err := d.Shift.SourceCheck(ctx, req.Projects)
		if err == nil {
			if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
				res.Busy = info.Text()
			}
		}
		return res, err
	case opTargetCheck:
		if req.Need == nil {
			return nil, errors.New("Bedarf fehlt")
		}
		res, err := d.Shift.TargetCheck(ctx, *req.Need)
		if err == nil {
			if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
				res.Busy = info.Text()
			}
		}
		return res, err
	case opLock:
		if err := needID(); err != nil {
			return nil, err
		}
		return nil, d.takeLease(req.ID, req.What)
	case opBeat:
		return nil, needLease()
	case opFinishPlan:
		// Nur lesen: Die Vorschau braucht keine Sperre.
		if err := needID(); err != nil {
			return nil, err
		}
		return d.Shift.FinishPlan(ctx, req.ID)
	case opUnlock:
		if err := needID(); err != nil {
			return nil, err
		}
		if d.touchLease(req.ID) {
			d.dropLease(req.ID)
			// Projekte kamen oder gingen: Die Seiten zeigen den neuen Stand
			// erst nach einer Bestandsaufnahme.
			if d.Discover != nil {
				_ = d.StartDiscover("nach Projekt verschieben")
			}
		}
		return nil, nil
	}
	if err := needLease(); err != nil {
		return nil, err
	}
	stop := d.keepLease(ctx, req.ID)
	defer stop()
	switch req.Op {
	case opUnpack:
		up, err := d.Shift.Unpack(ctx, req.ID, out)
		if err == nil {
			d.noteArrivedCommands(up.Commands, false)
		}
		return up, err
	case opRelease:
		if req.Forward == nil {
			return nil, errors.New("Weiterleitung fehlt")
		}
		return nil, d.Shift.Release(ctx, req.ID, *req.Forward, out)
	case opConfirm:
		return nil, d.Shift.Confirm(ctx, req.ID, out)
	case opResume:
		return nil, d.Shift.Resume(ctx, req.ID, out)
	case opUnforward:
		return nil, d.Shift.Unforward(ctx, req.ID, out)
	case opHalt:
		return nil, d.Shift.Halt(ctx, req.ID, out)
	case opDiscard:
		return nil, d.Shift.Discard(ctx, req.ID, out)
	case opFinish:
		return nil, d.Shift.Finish(ctx, req.ID, out)
	}
	return nil, fmt.Errorf("unbekannter Auftrag „%s“", clip(req.Op))
}

// handleShiftPack liefert den Datenstrom der Quelle. Die Sperre muss
// stehen; das Passwort des Wegwerf-Repositorys kommt im Auftrag.
func (d *Dienst) handleShiftPack(w http.ResponseWriter, r *http.Request) {
	if d.Shift == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "Projekte verschieben geht auf diesem Server nicht."})
		return
	}
	var req struct {
		ID       string   `json:"id"`
		Password string   `json:"passwort"`
		Projects []string `json:"projekte"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || !ValidShiftID(req.ID) || len(req.Password) < 20 || len(req.Projects) == 0 {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Ungültiger Auftrag."})
		return
	}
	if !d.touchLease(req.ID) {
		writeJSON(w, http.StatusConflict, apiError{Error: errNoLease.Error()})
		return
	}
	stop := d.keepLease(r.Context(), req.ID)
	defer stop()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	flush := func() {
		if fl != nil {
			fl.Flush()
		}
	}
	sink := verschieben.NewSink(w, flush)
	if err := d.Shift.Pack(r.Context(), req.ID, req.Password, req.Projects, sink); err != nil {
		_ = sink.Put(verschieben.Frame{Kind: verschieben.KindFail, Body: []byte(clipLong(err.Error()))})
	}
}

// handleShiftIntake nimmt den Datenstrom auf dem Ziel an. Das Passwort
// steht in der Kopfzeile, weil der Rumpf der Strom ist.
func (d *Dienst) handleShiftIntake(w http.ResponseWriter, r *http.Request) {
	if d.Shift == nil {
		writeJSON(w, http.StatusNotImplemented, apiError{Error: "Projekte verschieben geht auf diesem Server nicht."})
		return
	}
	id := r.URL.Query().Get("id")
	pw := r.Header.Get(shiftPasswordHeader)
	if !ValidShiftID(id) || len(pw) < 20 {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Ungültiger Auftrag."})
		return
	}
	if !d.touchLease(id) {
		writeJSON(w, http.StatusConflict, apiError{Error: errNoLease.Error()})
		return
	}
	stop := d.keepLease(r.Context(), id)
	defer stop()
	err := d.Shift.Receive(r.Context(), id, pw, bufio.NewReaderSize(r.Body, 1<<20), io.Discard)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// shiftPasswordHeader trägt das Passwort des Wegwerf-Repositorys zum Ziel.
const shiftPasswordHeader = "X-Hostdeck-Umzug-Passwort"
