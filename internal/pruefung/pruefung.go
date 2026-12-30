// Package pruefung sucht nach Problemen, die schon länger da sind und bisher
// niemandem auffielen: ein Caddyfile, das nie geladen wurde, eine Domain,
// deren DNS woanders hinzeigt, Container, die nach einem Neustart des Servers
// aus blieben, und Spuren von Fehlern älterer HostDeck-Versionen.
//
// Die Überwachung sagt, was gerade ausfällt. Die Prüfung sagt, was beim
// nächsten Neustart, Neuladen oder Aktualisieren ausfallen würde. Es sind
// feste Regeln; sie lesen nur. Wo es sicher geht, bietet die Prüfung einen
// Knopf an: wie jeder Eingriff mit Vorschau, Passwort und Rückweg.
package pruefung

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/dnscheck"
	"github.com/officialtaxz2/hostdeck/internal/dockerapi"
	"github.com/officialtaxz2/hostdeck/internal/domains"
	"github.com/officialtaxz2/hostdeck/internal/hinweise"
	"github.com/officialtaxz2/hostdeck/internal/inventory"
)

// Fehler, die der Dienst in Antworten übersetzt.
var (
	ErrNotFound = errors.New("diesen Befund gibt es nicht mehr; bitte neu prüfen")
	ErrNoFix    = errors.New("dafür hat HostDeck keinen Knopf; die Handgriffe stehen beim Befund")
	ErrChanged  = errors.New("seit der Vorschau hat sich etwas geändert; bitte die Vorschau neu öffnen")
	ErrRunning  = errors.New("die Prüfung läuft gerade")
)

// Step ist ein Handgriff, den nur ein Mensch machen kann.
type Step struct {
	Text string `json:"text"`
	Cmd  string `json:"befehl,omitempty"` // zum Kopieren, fürs Terminal des Servers
}

// Finding ist ein Problem.
type Finding struct {
	Key     string `json:"schluessel"` // stabil, etwa neustart:shop
	Rule    string `json:"regel"`
	Level   string `json:"stufe"` // err, warn
	Topic   string `json:"thema"` // Eintrag der Seitenleiste, unter dem es zählt
	Subject string `json:"betrifft,omitempty"`
	Title   string `json:"titel"`
	Text    string `json:"text"`
	Steps   []Step `json:"handgriffe,omitempty"`
	// Fix ist die Beschriftung des Knopfs; leer: HostDeck behebt es nicht.
	Fix string `json:"beheben,omitempty"`
	// Link führt zu einer Seite, auf der man es selbst ändert.
	Link  string     `json:"link,omitempty"`
	Go    string     `json:"knopf,omitempty"`
	Since time.Time  `json:"seit"`
	Kept  *time.Time `json:"so_gelassen,omitempty"`
}

// Check ist das Ergebnis einer Regel.
type Check struct {
	Rule  string `json:"regel"`
	Topic string `json:"thema"`
	Title string `json:"titel"`
	Count int    `json:"befunde"`
	// Skipped: warum HostDeck das hier nicht prüfen konnte.
	Skipped string `json:"uebersprungen,omitempty"`
	// Partial: was HostDeck dabei nicht beurteilen konnte.
	Partial string `json:"teilweise,omitempty"`
}

// Done ist etwas, das HostDeck behoben hat und zurücknehmen kann.
type Done struct {
	ID    string          `json:"id"`
	Rule  string          `json:"regel"`
	Title string          `json:"titel"`
	At    time.Time       `json:"zeit"`
	Data  json.RawMessage `json:"daten"`
}

// DoneView ist Done für den Leitstand.
type DoneView struct {
	Key   string    `json:"schluessel"`
	Title string    `json:"titel"`
	At    time.Time `json:"zeit"`
}

// Overview ist die Antwort auf GET /api/pruefung.
type Overview struct {
	At       *time.Time `json:"stand_von,omitempty"`
	Running  bool       `json:"laeuft"`
	Findings []Finding  `json:"befunde"`
	Checks   []Check    `json:"pruefungen"`
	Done     []DoneView `json:"behoben"`
	Error    string     `json:"fehler,omitempty"`
}

// Plan ist die Vorschau; dieselben Felder wie bei der Leistung.
type Plan struct {
	Key     string   `json:"schluessel"`
	Title   string   `json:"titel"`
	Problem string   `json:"problem,omitempty"`
	What    []string `json:"betroffen,omitempty"` // Container, Dateien …
	Steps   []string `json:"schritte"`
	Effect  string   `json:"auswirkung,omitempty"`
	Back    string   `json:"rueckweg,omitempty"`
	Notes   []string `json:"hinweise,omitempty"`
	OK      string   `json:"ok"`
	Stand   string   `json:"stand"`

	// seed geht in stand ein: was die Vorschau nicht ganz zeigt.
	seed string
}

// UndoPrefix steht vor der ID, wenn Plan und Apply etwas zurücknehmen.
const UndoPrefix = "zurueck:"

// Docker ist der Teil von dockerapi.Ops, den die Prüfung braucht.
type Docker interface {
	List(ctx context.Context) ([]dockerapi.OpsContainer, error)
	Inspect(ctx context.Context, id string) (dockerapi.Container, error)
	SetRestartPolicy(ctx context.Context, id, policy string) error
}

// Projects ist der Teil von aktualisieren.Updater, den die Prüfung braucht.
type Projects interface {
	ComposeProblems(ctx context.Context) ([]aktualisieren.ProjectProblem, error)
	GitProblems(ctx context.Context) []aktualisieren.GitProblem
	Tracked(ctx context.Context, dir string) (string, []aktualisieren.TrackedFile, error)
	Dirs(ctx context.Context) (map[string]aktualisieren.ProjectDir, error)
}

// Service prüft und behebt. Eine Regel, deren Quelle fehlt (nil), wird
// übersprungen.
type Service struct {
	File    string // Bericht, „bewusst so lassen“ und Rückwege
	Version string

	Caddy     func(ctx context.Context) (*caddy.Caddy, error)
	Sites     func(ctx context.Context) (sites []domains.Site, env bool, err error)
	Probe     caddy.Prober
	Lookup    func(ctx context.Context, host string) dnscheck.Answer
	Local     func() []net.IP
	Docker    Docker
	States    func(ctx context.Context) (betrieb.Snapshot, error)
	Projects  Projects
	Inventory func() *inventory.Inventory
	Run       func(ctx context.Context, name string, args ...string) ([]byte, error)
	AptDir    string // leer: /etc/apt/sources.list.d
	OSRelease string // leer: /etc/os-release
	HTTP      *http.Client

	// Away: Dieser Server ist eine Probe-Kopie oder abgelöst. Seine Domains
	// zeigen absichtlich woanders hin, und er zählt keine Warnungen.
	Away func() bool
	// Busy nennt den Lauf, der gerade am Server arbeitet; leer: keiner.
	Busy func() string
	// Changed läuft, wenn sich die Befunde geändert haben können.
	Changed func()
	Log     func(format string, args ...any)
	Now     func() time.Time
	// Settle: So lange wartet die Prüfung, bevor sie eine Abweichung bei
	// Caddy glaubt (Standard 3 s).
	Settle time.Duration
	// First und Quiet: Wartezeit nach dem Start des Dienstes und nach einem
	// Anstoß (Standard 2 min, 20 s).
	First, Quiet time.Duration

	mu      sync.Mutex
	st      *state
	running bool
	fail    string
	kick    chan struct{}
}

type state struct {
	At       *time.Time           `json:"stand_von,omitempty"`
	Version  string               `json:"version"`
	Findings []Finding            `json:"befunde"`
	Checks   []Check              `json:"pruefungen"`
	Kept     map[string]time.Time `json:"so_gelassen,omitempty"`
	Done     []Done               `json:"behoben,omitempty"`
}

// maxDone: so viele Rückwege hebt die Prüfung auf.
const maxDone = 10

// verdict ist das Urteil einer Regel. Was sie geprüft und für gut befunden
// hat, steht nirgends darin; nur dafür verfällt ein „bewusst so lassen“.
type verdict struct {
	out []Finding
	// skip: Hier gibt es nichts zu prüfen, mit Grund.
	skip string
	// part: Einen Teil konnte die Regel nicht beurteilen, mit Grund.
	part string
	// unsure sind Schlüssel, die sie gerade nicht beurteilen konnte: Der alte
	// Befund bleibt stehen.
	unsure []string
	// idle sind Schlüssel, um die es gerade nicht geht, etwa ein gestoppter
	// Container: Der Befund geht, „bewusst so lassen“ bleibt.
	idle []string
}

func skipped(why string) (verdict, error) { return verdict{skip: why}, nil }

// rule ist eine Regel. Ein Fehler heißt: Es ging gerade gar nicht; dann
// bleibt stehen, was die Regel zuletzt fand.
type rule struct {
	id, topic, title string
	many             string // Titel des Hinweises bei mehreren Befunden, %d die Zahl
	run              func(s *Service, ctx context.Context) (verdict, error)
}

// Regeln, in der Reihenfolge der Seite.
const (
	RuleCaddyfile = "caddyfile"
	RuleLoaded    = "caddy-geladen"
	RuleDNS       = "dns"
	RuleTarget    = "ziel"
	RuleBoot      = "autostart"
	RuleRestart   = "neustart"
	RuleCompose   = "compose"
	RuleData      = "datenbank"
	RuleGit       = "git"
	RuleRights    = "rechte"
	RuleApt       = "paketquelle"
)

var rules = []rule{
	{RuleCaddyfile, hinweise.TopicDomains, "Caddy kann mit dem Caddyfile starten", "", (*Service).checkCaddyfile},
	{RuleLoaded, hinweise.TopicDomains, "Caddy läuft mit dem Caddyfile von der Platte", "", (*Service).checkLoaded},
	{RuleDNS, hinweise.TopicDomains, "Domains zeigen auf diesen Server", "%d Domains zeigen nicht hierher", (*Service).checkDNS},
	{RuleTarget, hinweise.TopicDomains, "Domains führen zu festen Adressen", "%d Domains führen zu einer wechselnden Adresse", (*Service).checkTargets},
	{RuleBoot, hinweise.TopicProjects, "Caddy und Docker starten mit dem Server", "%d Dienste starten nicht mit dem Server", (*Service).checkBoot},
	{RuleRestart, hinweise.TopicProjects, "Container starten nach einem Server-Neustart", "%d Projekte bleiben nach einem Server-Neustart aus", (*Service).checkRestart},
	{RuleCompose, hinweise.TopicProjects, "Compose-Dateien sind da und lesbar", "Bei %d Projekten stimmt die Compose-Datei nicht", (*Service).checkCompose},
	{RuleData, hinweise.TopicProjects, "Datenbanken speichern an einem festen Ort", "%d Datenbanken speichern ohne festen Ort", (*Service).checkData},
	{RuleGit, hinweise.TopicProjects, "HostDeck kommt an den Quelltext", "Bei %d Projekten geht Git nicht", (*Service).checkGit},
	{RuleRights, hinweise.TopicProjects, "Container dürfen die Projektdateien lesen", "Bei %d Projekten sind Dateien gesperrt", (*Service).checkRights},
	{RuleApt, hinweise.TopicSecurity, "Paketquellen gibt es noch", "%d Paketquellen gibt es nicht mehr", (*Service).checkApt},
}

func ruleByID(id string) *rule {
	for i := range rules {
		if rules[i].id == id {
			return &rules[i]
		}
	}
	return nil
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

func (s *Service) busy() string {
	if s.Busy != nil {
		return s.Busy()
	}
	return ""
}

func (s *Service) away() bool { return s.Away != nil && s.Away() }

// loaded liefert den gespeicherten Stand. Aufrufer hält s.mu.
func (s *Service) loaded() *state {
	if s.st == nil {
		s.st = &state{}
		if b, err := os.ReadFile(s.File); err == nil {
			if err := json.Unmarshal(b, s.st); err != nil {
				s.logf("Prüfung: %s ist nicht lesbar, HostDeck prüft neu: %v", s.File, err)
				s.st = &state{}
			}
		}
	}
	if s.st.Kept == nil {
		s.st.Kept = map[string]time.Time{}
	}
	return s.st
}

// save schreibt den Stand: erst daneben, dann umbenannt. Aufrufer hält s.mu.
func (s *Service) save() error {
	b, err := json.MarshalIndent(s.st, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.File), 0o700); err != nil {
		return err
	}
	tmp := s.File + ".neu"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.File)
}

// Overview ist der letzte Stand; es prüft nicht neu.
func (s *Service) Overview() Overview {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loaded()
	ov := Overview{At: st.At, Running: s.running, Error: s.fail, Findings: []Finding{}, Checks: []Check{}, Done: []DoneView{}}
	for _, f := range st.Findings {
		if t, ok := st.Kept[f.Key]; ok {
			f.Kept = &t
		}
		ov.Findings = append(ov.Findings, f)
	}
	ov.Checks = append(ov.Checks, st.Checks...)
	for i := len(st.Done) - 1; i >= 0; i-- {
		d := st.Done[i]
		ov.Done = append(ov.Done, DoneView{UndoPrefix + d.ID, d.Title, d.At})
	}
	return ov
}

// CheckNow prüft alles einmal. Läuft schon eine Prüfung: ErrRunning.
func (s *Service) CheckNow(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return ErrRunning
	}
	s.running, s.fail = true, ""
	old := slices.Clone(s.loaded().Findings)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res := make([]verdict, len(rules))
	errs := make([]error, len(rules))
	for i, r := range rules {
		res[i], errs[i] = r.run(s, ctx)
	}

	now := s.now()
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if s.Changed != nil {
			s.Changed()
		}
	}()
	s.running = false
	if err := ctx.Err(); err != nil {
		// Der Dienst hält an oder die Zeit ist um: der alte Stand gilt.
		s.fail = "Die Prüfung wurde nicht fertig."
		return err
	}
	st := s.loaded()
	since := map[string]time.Time{}
	for _, f := range old {
		since[f.Key] = f.Since
	}
	st.Findings, st.Checks = nil, nil
	open := map[string]bool{} // Regeln, die hier nichts beurteilt haben
	stay := map[string]bool{} // Schlüssel, deren „bewusst so lassen“ bleibt
	for i, r := range rules {
		v := res[i]
		if err := errs[i]; err != nil {
			v = verdict{skip: "ging gerade nicht: " + clip(err.Error(), 200)}
		}
		open[r.id] = v.skip != ""
		out := v.out
		for _, f := range old {
			has := slices.ContainsFunc(out, func(x Finding) bool { return x.Key == f.Key })
			if f.Rule == r.id && !has && (errs[i] != nil || slices.Contains(v.unsure, f.Key)) {
				out = append(out, f)
			}
		}
		for _, k := range v.idle {
			stay[k] = true
		}
		for _, f := range out {
			stay[f.Key] = true
			f.Rule, f.Topic, f.Kept = r.id, r.topic, nil
			if f.Level == "" {
				f.Level = hinweise.Warn
			}
			f.Since = now
			if t, ok := since[f.Key]; ok {
				f.Since = t
			}
			st.Findings = append(st.Findings, f)
		}
		st.Checks = append(st.Checks, Check{Rule: r.id, Topic: r.topic, Title: r.title, Count: len(out), Skipped: v.skip, Partial: v.part})
	}
	// Was HostDeck geprüft hat und nicht mehr findet, gilt nicht mehr als
	// bewusst gelassen: Tritt es neu auf, meldet es sich wieder.
	for k := range st.Kept {
		id, _, _ := strings.Cut(k, ":")
		if !stay[k] && !open[id] {
			delete(st.Kept, k)
		}
	}
	st.At, st.Version = &now, s.Version
	if err := s.save(); err != nil {
		s.fail = "Der Bericht ließ sich nicht speichern: " + err.Error()
		return err
	}
	return nil
}

// Kick stößt eine Prüfung an, etwa nach der Bestandsaufnahme oder einer
// Änderung an Caddy. Mehrere Anstöße kurz hintereinander ergeben eine.
func (s *Service) Kick() {
	select {
	case s.kicks() <- struct{}{}:
	default:
	}
}

func (s *Service) kicks() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kick == nil {
		s.kick = make(chan struct{}, 1)
	}
	return s.kick
}

// maxAge: Ist der Bericht beim Start des Dienstes älter (oder von einer
// anderen Version), prüft HostDeck gleich.
const maxAge = 26 * time.Hour

// Loop prüft nach dem Start und nach jedem Anstoß, bis ctx endet.
func (s *Service) Loop(ctx context.Context) {
	first, quiet := s.First, s.Quiet
	if first == 0 {
		first = 2 * time.Minute
	}
	if quiet == 0 {
		quiet = 20 * time.Second
	}
	kicks := s.kicks()
	s.mu.Lock()
	st := s.loaded()
	due := st.At == nil || st.Version != s.Version || s.now().Sub(*st.At) > maxAge
	s.mu.Unlock()
	if due {
		if !sleep(ctx, first) {
			return
		}
		s.settledRun(ctx)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-kicks:
		}
		if !sleep(ctx, quiet) {
			return
		}
		s.settledRun(ctx)
	}
}

// settledRun wartet, bis kein Lauf mehr am Server arbeitet, und prüft dann.
func (s *Service) settledRun(ctx context.Context) {
	for s.busy() != "" {
		if !sleep(ctx, 15*time.Second) {
			return
		}
	}
	if err := s.CheckNow(ctx); err != nil && !errors.Is(err, ErrRunning) && ctx.Err() == nil {
		s.logf("Prüfung: %v", err)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Keep lässt einen Befund bewusst so (on) oder nimmt das zurück.
func (s *Service) Keep(key string, on bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.loaded()
	i := slices.IndexFunc(st.Findings, func(f Finding) bool { return f.Key == key })
	if i < 0 {
		return "", ErrNotFound
	}
	msg := "Prüfung: bewusst so gelassen: " + st.Findings[i].Title
	if on {
		st.Kept[key] = s.now()
	} else {
		delete(st.Kept, key)
		msg = "Prüfung: meldet sich wieder: " + st.Findings[i].Title
	}
	return msg, s.save()
}

// Hints sind die Befunde für „Braucht dich“: ein Hinweis je Regel, damit ein
// alter Server beim ersten Mal nicht zwanzig Zeilen bekommt. Bewusst
// Gelassenes zählt nicht.
func (s *Service) Hints() []hinweise.Hint {
	if s.away() {
		return nil
	}
	ov := s.Overview()
	var out []hinweise.Hint
	for _, r := range rules {
		var fs []Finding
		for _, f := range ov.Findings {
			if f.Rule == r.id && f.Kept == nil {
				fs = append(fs, f)
			}
		}
		if len(fs) == 0 {
			continue
		}
		h := hinweise.Hint{Key: "pruefung:" + r.id, Level: hinweise.Warn, Icon: r.topic, Topic: r.topic,
			Title: fs[0].Title, Text: fs[0].Text, Link: "#/pruefung", Go: "Ansehen"}
		var names []string
		for _, f := range fs {
			if f.Level == hinweise.Err {
				h.Level = hinweise.Err
			}
			if f.Fix != "" {
				h.Go = "Beheben"
			}
			names = append(names, f.Subject)
		}
		if len(fs) > 1 {
			h.Title = fmt.Sprintf(r.many, len(fs))
			h.Text = list(names, 5) + ". Unter Prüfung steht, woran es liegt und was hilft."
		}
		out = append(out, h)
	}
	return out
}

// Plan ist die Vorschau eines Knopfs; key ist der Schlüssel des Befunds oder
// UndoPrefix und die ID aus Overview.Done.
func (s *Service) Plan(ctx context.Context, key string) (Plan, error) {
	p, _, err := s.plan(ctx, key)
	return p, err
}

// Apply führt aus, was die Vorschau stand gezeigt hat.
func (s *Service) Apply(ctx context.Context, key, stand string) (string, error) {
	p, do, err := s.plan(ctx, key)
	if err != nil {
		return "", err
	}
	if p.Problem != "" {
		return "", errors.New(p.Problem)
	}
	if p.Stand != stand {
		return "", ErrChanged
	}
	msg, done, err := do(ctx)
	s.mu.Lock()
	st := s.loaded()
	if id, ok := strings.CutPrefix(key, UndoPrefix); ok && err == nil {
		st.Done = slices.DeleteFunc(st.Done, func(d Done) bool { return d.ID == id })
	} else if err == nil {
		// Gleich weg; die Prüfung danach bestätigt es.
		st.Findings = slices.DeleteFunc(st.Findings, func(f Finding) bool { return f.Key == key })
		for i := range st.Checks {
			st.Checks[i].Count = 0
			for _, f := range st.Findings {
				if f.Rule == st.Checks[i].Rule {
					st.Checks[i].Count++
				}
			}
		}
	}
	if done != nil {
		done.At = s.now()
		done.ID = strconv.FormatInt(done.At.UnixNano(), 36)
		st.Done = append(st.Done, *done)
		if n := len(st.Done) - maxDone; n > 0 {
			st.Done = st.Done[n:]
		}
	}
	serr := s.save()
	s.mu.Unlock()
	if s.Changed != nil {
		s.Changed()
	}
	s.Kick()
	if err != nil {
		return "", err
	}
	if serr != nil && done != nil {
		msg += " Den Rückweg konnte HostDeck nicht speichern: " + serr.Error()
	}
	return msg, nil
}

// doFunc behebt etwas. done ist der Rückweg; er zählt auch, wenn err gesetzt
// ist und nur ein Teil ging.
type doFunc func(ctx context.Context) (msg string, done *Done, err error)

func (s *Service) plan(ctx context.Context, key string) (Plan, doFunc, error) {
	s.mu.Lock()
	st := s.loaded()
	var f *Finding
	var d *Done
	if id, ok := strings.CutPrefix(key, UndoPrefix); ok {
		for _, x := range st.Done {
			if x.ID == id {
				d = &x
			}
		}
	} else {
		for _, x := range st.Findings {
			if x.Key == key {
				f = &x
			}
		}
	}
	s.mu.Unlock()
	var p Plan
	var do doFunc
	var err error
	switch {
	case d != nil:
		p, do, err = s.planUndo(ctx, *d)
	case f == nil:
		return Plan{}, nil, ErrNotFound
	case f.Fix == "":
		return Plan{}, nil, ErrNoFix
	default:
		p, do, err = s.planFix(ctx, *f)
	}
	if err != nil {
		return Plan{}, nil, err
	}
	p.Key = key
	b, _ := json.Marshal(p)
	h := sha256.Sum256(append(b, p.seed...))
	p.Stand = hex.EncodeToString(h[:])[:16]
	return p, do, nil
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}

// clipFront kürzt vorn: Bei Meldungen von Caddy steht der Grund am Ende.
func clipFront(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return "… " + string(r[len(r)-n:])
	}
	return s
}

// list zählt höchstens max Namen auf.
func list(names []string, max int) string {
	if len(names) <= max {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:max], ", ") + fmt.Sprintf(" und %d weitere", len(names)-max)
}
