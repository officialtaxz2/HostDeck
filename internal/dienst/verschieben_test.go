package dienst

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/dnscheck"
	"github.com/officialtaxz2/hostdeck/internal/lauf"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
	"github.com/officialtaxz2/hostdeck/internal/verschieben"
)

// fakeShift ist ein Server beim Verschieben, der sich merkt, was er tun
// sollte.
type fakeShift struct {
	mu          sync.Mutex
	name        string
	calls       []string
	got         []byte   // empfangene Daten (Ziel)
	notOK       bool     // Unpack: läuft nicht
	packFail    string   // Pack scheitert
	onUnpack    func()   // vor Unpack, etwa ein Neustart des Dienstes
	confirmFail int      // so oft scheitert Confirm
	open        []string // Unfinished
	src         ShiftSource
	tgt         ShiftTarget
	cmds        []string // Unpack: eigene Befehle angelegt
}

func (f *fakeShift) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeShift) list() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeShift) SourceCheck(_ context.Context, projects []string) (ShiftSource, error) {
	f.note("SourceCheck")
	return f.src, nil
}
func (f *fakeShift) TargetCheck(_ context.Context, need ShiftNeed) (ShiftTarget, error) {
	f.note("TargetCheck " + strings.Join(need.Projects, ","))
	return f.tgt, nil
}
func (f *fakeShift) Pack(_ context.Context, id, password string, projects []string, sink *verschieben.Sink) error {
	f.note("Pack " + strings.Join(projects, ","))
	if f.packFail != "" {
		return errors.New(f.packFail)
	}
	body := []byte("Daten von " + f.name)
	sum := sha256.Sum256(body)
	if err := sink.Line("packe"); err != nil {
		return err
	}
	if err := sink.Put(verschieben.Frame{Kind: verschieben.KindData, Name: hex.EncodeToString(sum[:]), Body: body}); err != nil {
		return err
	}
	return sink.Put(verschieben.Frame{Kind: verschieben.KindEnd, Body: []byte(`{"lauf":"20261206-120000"}`)})
}
func (f *fakeShift) Receive(_ context.Context, id, password string, r io.Reader, out io.Writer) error {
	f.note("Receive")
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.got = b
	f.mu.Unlock()
	return err
}
func (f *fakeShift) Unpack(_ context.Context, id string, out io.Writer) (ShiftUnpacked, error) {
	f.note("Unpack")
	if f.onUnpack != nil {
		f.onUnpack()
		return ShiftUnpacked{}, errors.New("Verbindung weg")
	}
	fmt.Fprintln(out, "spiele zurück")
	if f.notOK {
		return ShiftUnpacked{OK: false, Problems: []string{"web läuft nicht"}}, nil
	}
	return ShiftUnpacked{OK: true, Commands: f.cmds}, nil
}
func (f *fakeShift) Release(_ context.Context, id string, fwd ShiftForward, out io.Writer) error {
	f.note("Release " + fwd.IP + " " + strings.Join(fwd.Hosts, ","))
	return nil
}
func (f *fakeShift) Confirm(context.Context, string, io.Writer) error {
	f.note("Confirm")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.confirmFail > 0 {
		f.confirmFail--
		return errors.New("Platte voll")
	}
	return nil
}
func (f *fakeShift) Resume(context.Context, string, io.Writer) error { f.note("Resume"); return nil }
func (f *fakeShift) Unforward(context.Context, string, io.Writer) error {
	f.note("Unforward")
	return nil
}
func (f *fakeShift) Halt(context.Context, string, io.Writer) error    { f.note("Halt"); return nil }
func (f *fakeShift) Discard(context.Context, string, io.Writer) error { f.note("Discard"); return nil }
func (f *fakeShift) FinishPlan(context.Context, string) (ShiftFinish, error) {
	f.note("FinishPlan")
	return ShiftFinish{Remove: []string{"alte Fassung"}}, nil
}
func (f *fakeShift) Finish(context.Context, string, io.Writer) error { f.note("Finish"); return nil }
func (f *fakeShift) Expired(id string, out io.Writer)                { f.note("Expired " + id) }
func (f *fakeShift) Unfinished() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.open...)
}

// shiftServers: Der Hauptserver „haupt“ mit einem Nebenserver „power“, der
// im selben Prozess läuft.
type shiftServers struct {
	fakeServers
	power *Dienst
}

func (s *shiftServers) Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error) {
	if name != "power" {
		return nil, errors.New("unbekannter Server")
	}
	req := httptest.NewRequest(method, path, body).WithContext(ctx)
	req.Header = hdr
	rec := httptest.NewRecorder()
	switch strings.SplitN(path, "?", 2)[0] {
	case shiftPath:
		s.power.handleShift(rec, req)
	case shiftPack:
		s.power.handleShiftPack(rec, req)
	case shiftIntake:
		s.power.handleShiftIntake(rec, req)
	default:
		return nil, errors.New("unbekannter Pfad " + path)
	}
	resp := rec.Result()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("%d %s", resp.StatusCode, b)
	}
	return resp, nil
}

type shiftRig struct {
	haupt, power *Dienst
	hs, ps       *fakeShift
	mu           sync.Mutex
	now          time.Time
	dns          map[string][]string
}

func (r *shiftRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *shiftRig) later(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func newShiftRig(t *testing.T) *shiftRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &shiftRig{now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), dns: map[string][]string{}}
	r.hs = &fakeShift{name: "haupt", src: ShiftSource{Arch: "amd64", Projects: []verschieben.Project{{Name: "shop", Size: 1 << 20, Domains: []string{"shop.example.org"}, Ports: []verschieben.Port{{Proto: "tcp", Port: 25565}}}}}}
	r.ps = &fakeShift{name: "power", tgt: ShiftTarget{Arch: "amd64", Docker: "27.0", Free: 100 << 30, Caddy: "da", IPs: []string{"203.0.113.7"}}}
	r.power = &Dienst{RunDir: t.TempDir(), Shift: r.ps, Now: r.clock, ctx: ctx}
	r.haupt = &Dienst{RunDir: t.TempDir(), Shift: r.hs, Now: r.clock, ctx: ctx, ShiftFile: filepath.Join(t.TempDir(), "verschiebungen.json"),
		Verbund: &shiftServers{power: r.power},
		Resolve: func(_ context.Context, host string) dnscheck.Answer {
			r.mu.Lock()
			defer r.mu.Unlock()
			a := dnscheck.Answer{Host: host}
			for _, ip := range r.dns[host] {
				a.Records = append(a.Records, dnscheck.Record{Type: "A", IP: net.ParseIP(ip), TTL: 3600})
			}
			return a
		}}
	r.dns["shop.example.org"] = []string{"198.51.100.1"}
	t.Cleanup(func() {
		cancel()
		r.haupt.wg.Wait()
		r.power.wg.Wait()
	})
	return r
}

func (r *shiftRig) start(t *testing.T) string {
	t.Helper()
	req := ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "power"}
	p, err := r.haupt.shiftPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if p.Problem != "" {
		t.Fatalf("Vorschau: %s", p.Problem)
	}
	req.Stand = p.Stand
	b, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	r.haupt.handleShiftStart(rec, httptest.NewRequest(http.MethodPost, "/api/verschieben/starten", strings.NewReader(string(b))))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("starten: %d %s", rec.Code, rec.Body)
	}
	var res map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	r.idle(t)
	return res["id"]
}

// idle wartet, bis kein Schritt eines Umzugs mehr läuft.
func (r *shiftRig) idle(t *testing.T) {
	t.Helper()
	for i := 0; i < 500; i++ {
		b := r.haupt.book()
		b.mu.Lock()
		n := len(b.busy)
		b.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Umzug wird nicht fertig")
}

func TestVerschiebenAblauf(t *testing.T) {
	r := newShiftRig(t)
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m == nil || m.Phase != PhaseMoved {
		t.Fatalf("Umzug: %+v", m)
	}
	if !m.Forward || m.IP != "203.0.113.7" || m.Due == nil {
		t.Fatalf("Umzug: Weiterleitung %v, IP %q, fällig %v", m.Forward, m.IP, m.Due)
	}
	if got := r.hs.list(); !slices.Equal(got, []string{"SourceCheck", "SourceCheck", "Pack shop", "Release 203.0.113.7 shop.example.org"}) {
		t.Fatalf("Quelle: %v", got)
	}
	if got := r.ps.list(); !slices.Equal(got, []string{"TargetCheck shop", "TargetCheck shop", "Receive", "Unpack", "Confirm"}) {
		t.Fatalf("Ziel: %v", got)
	}
	// Das Ziel bekommt den Strom ohne Textzeilen, mit dem Ende.
	fr := verschieben.NewReader(strings.NewReader(string(r.ps.got)))
	var kinds []string
	for {
		f, err := fr.Next()
		if err != nil {
			break
		}
		kinds = append(kinds, f.Kind)
	}
	if !slices.Contains(kinds, verschieben.KindData) || kinds[len(kinds)-1] != verschieben.KindEnd {
		t.Fatalf("Strom am Ziel: %v", kinds)
	}
	// Beide Sperren sind wieder frei.
	for _, d := range []*Dienst{r.haupt, r.power} {
		if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
			t.Fatalf("Sperre steht noch: %v", info.Text())
		}
	}
	if !strings.Contains(strings.Join(m.Lines, "\n"), "haupt: packe") {
		t.Fatalf("Ablauf ohne Ausgabe der Quelle:\n%s", strings.Join(m.Lines, "\n"))
	}
	// Ein zweiter Umzug derselben Projekte geht erst nach Abschließen.
	p, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "power"})
	if err != nil || !strings.Contains(p.Problem, "schon ein Umzug") {
		t.Fatalf("zweite Vorschau: %q %v", p.Problem, err)
	}
}

func TestVerschiebenScheitertUndStartetWieder(t *testing.T) {
	r := newShiftRig(t)
	r.ps.notOK = true
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseAborted || !strings.Contains(m.Error, "web läuft nicht") {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.hs.list(); !slices.Contains(got, "Resume") || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "Release") }) {
		t.Fatalf("Quelle: %v", got)
	}
	if got := r.ps.list(); !slices.Contains(got, "Discard") || slices.Contains(got, "Confirm") {
		t.Fatalf("Ziel: %v", got)
	}
}

func TestVerschiebenPackenScheitert(t *testing.T) {
	r := newShiftRig(t)
	r.hs.packFail = "Platte voll"
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseAborted || !strings.Contains(m.Error, "Platte voll") {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.ps.list(); slices.Contains(got, "Unpack") {
		t.Fatalf("Ziel hat ausgepackt: %v", got)
	}
}

func TestVerschiebenDNSSchaltetWeiterleitungAb(t *testing.T) {
	r := newShiftRig(t)
	id := r.start(t)
	ctx := context.Background()
	r.haupt.checkShiftDNS(ctx, id)
	if m := r.haupt.moveCopy(id); m.Domains[0].Switched != nil || !m.Forward {
		t.Fatalf("DNS zeigt noch nicht um: %+v", m.Domains[0])
	}
	r.mu.Lock()
	r.dns["shop.example.org"] = []string{"203.0.113.7"}
	r.mu.Unlock()
	r.haupt.checkShiftDNS(ctx, id)
	if m := r.haupt.moveCopy(id); m.Domains[0].Switched == nil || !m.Forward {
		t.Fatalf("umgestellt, Weiterleitung bleibt bis zum Ablauf: %+v", m)
	}
	if slices.Contains(r.hs.list(), "Unforward") {
		t.Fatal("Weiterleitung zu früh abgeschaltet")
	}
	r.later(2 * time.Hour) // TTL vorher: 3600 s
	r.haupt.checkShiftDNS(ctx, id)
	if m := r.haupt.moveCopy(id); m.Forward {
		t.Fatal("Weiterleitung nach Ablauf der TTL noch an")
	}
	if !slices.Contains(r.hs.list(), "Unforward") {
		t.Fatalf("Quelle: %v", r.hs.list())
	}
}

func postID(t *testing.T, h http.HandlerFunc, id string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"id":"`+id+`"}`)))
	return rec
}

func TestVerschiebenZurueckUndAbschliessen(t *testing.T) {
	r := newShiftRig(t)
	id := r.start(t)
	if rec := postID(t, r.haupt.handleShiftBack, id); rec.Code != http.StatusAccepted {
		t.Fatalf("Zurück: %d %s", rec.Code, rec.Body)
	}
	r.idle(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseBack || m.Forward {
		t.Fatalf("nach Zurück: %s", m.Phase)
	}
	if !slices.Contains(r.ps.list(), "Halt") || !slices.Contains(r.hs.list(), "Resume") {
		t.Fatalf("Zurück: Ziel %v, Quelle %v", r.ps.list(), r.hs.list())
	}
	// Zurück geht nur einmal.
	if rec := postID(t, r.haupt.handleShiftBack, id); rec.Code != http.StatusConflict {
		t.Fatalf("zweites Zurück: %d", rec.Code)
	}
	rec := postID(t, r.haupt.handleShiftFinishPlan, id)
	var p ShiftStepPreview
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	if p.Problem != "" || len(p.Remove) != 2 || !strings.HasPrefix(p.Remove[0], "haupt: ") {
		t.Fatalf("Vorschau Abschließen: %+v", p)
	}
	if rec := postID(t, r.haupt.handleShiftFinish, id); rec.Code != http.StatusAccepted {
		t.Fatalf("Abschließen: %d %s", rec.Code, rec.Body)
	}
	r.idle(t)
	if m := r.haupt.moveCopy(id); m.Phase != PhaseDone {
		t.Fatalf("nach Abschließen: %s %q", m.Phase, m.Error)
	}
	if !slices.Contains(r.ps.list(), "Finish") || !slices.Contains(r.hs.list(), "Finish") {
		t.Fatal("Abschließen nicht auf beiden Servern")
	}
}

func TestVerschiebenNurMitSperre(t *testing.T) {
	r := newShiftRig(t)
	ctx := context.Background()
	id := "20261206-120000-abcd"
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opUnpack, ID: id}, io.Discard); !errors.Is(err, errNoLease) {
		t.Fatalf("ohne Sperre: %v", err)
	}
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opLock, ID: id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	// Die Sperre ist die Laufsperre: Ein Backup wartet so lange.
	if _, err := lauf.TakeIn(r.power.RunDir, "Backup"); err == nil {
		t.Fatal("Laufsperre nicht genommen")
	}
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opUnpack, ID: id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	// Ungültige Kennungen kommen nicht durch.
	rec := httptest.NewRecorder()
	r.power.handleShift(rec, httptest.NewRequest(http.MethodPost, shiftPath, strings.NewReader(`{"op":"verwerfen","id":"../x"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Kennung ../x: %d", rec.Code)
	}
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opUnlock, ID: id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if l, err := lauf.TakeIn(r.power.RunDir, "Backup"); err != nil {
		t.Fatalf("Sperre nicht frei: %v", err)
	} else {
		l.Release()
	}
}

func TestVerschiebenVorschauPrueft(t *testing.T) {
	r := newShiftRig(t)
	r.ps.tgt.Problems = []string{"Port tcp/25565 ist hier schon belegt (minecraft)."}
	r.ps.tgt.Closed = []string{"tcp/25565"}
	p, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "power"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Problem, "schon belegt") {
		t.Fatalf("Problem: %q", p.Problem)
	}
	text := ""
	for _, c := range p.Checks {
		text += c.Level + ": " + c.Text + "\n"
	}
	for _, want := range []string{"TTL am Tag vorher", "unter 203.0.113.7", "SPF", "geschlossen"} {
		if !strings.Contains(text, want) {
			t.Errorf("Vorschau ohne %q:\n%s", want, text)
		}
	}
	if len(p.DNS) != 1 || p.DNS[0].TTL != 3600 {
		t.Fatalf("DNS: %+v", p.DNS)
	}
	if _, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "haupt"}); err == nil {
		t.Fatal("Quelle gleich Ziel geht durch")
	}
	if _, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"../x"}, From: "haupt", To: "power"}); err == nil {
		t.Fatal("ungültiger Projektname geht durch")
	}
	// Ohne gleichen Stand startet nichts.
	rec := httptest.NewRecorder()
	r.ps.tgt.Problems = nil
	r.haupt.handleShiftStart(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"projekte":["shop"],"von":"haupt","nach":"power","stand":"alt"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("alter Stand: %d %s", rec.Code, rec.Body)
	}
}

// Startet der Dienst auf dem Ziel mitten im Umzug neu, ist seine Sperre
// weg. Der Hauptserver nimmt sie fürs Aufräumen wieder, sonst bliebe die
// halbe Kopie liegen.
func TestVerschiebenZielNeuGestartet(t *testing.T) {
	r := newShiftRig(t)
	r.ps.onUnpack = func() {
		r.power.shift.mu.Lock()
		all := r.power.shift.all
		r.power.shift.all = nil
		r.power.shift.mu.Unlock()
		for _, l := range all {
			l.lock.Release()
		}
	}
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseAborted || strings.Contains(m.Error, "nicht entfernen") {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.ps.list(); !slices.Contains(got, "Discard") {
		t.Fatalf("Ziel hat nicht aufgeräumt: %v", got)
	}
	if got := r.hs.list(); !slices.Contains(got, "Resume") {
		t.Fatalf("Quelle läuft nicht wieder: %v", got)
	}
	for _, d := range []*Dienst{r.haupt, r.power} {
		if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
			t.Fatalf("Sperre steht noch: %v", info.Text())
		}
	}
}

// Nach einem Neustart räumt ein Nebenserver Umzüge auf, die mitten in
// einem Schritt standen, und gibt die Sperre danach frei.
func TestVerschiebenAufraeumenNachNeustart(t *testing.T) {
	f := &fakeShift{name: "power", open: []string{"20261206-120000-abcdef"}}
	d := &Dienst{RunDir: t.TempDir(), Shift: f, ctx: context.Background()}
	d.recoverShifts(context.Background())
	if got := f.list(); !slices.Equal(got, []string{"Expired 20261206-120000-abcdef"}) {
		t.Fatalf("aufgeräumt: %v", got)
	}
	if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
		t.Fatalf("Sperre steht noch: %v", info.Text())
	}
	if d.touchLease("20261206-120000-abcdef") {
		t.Fatal("Sperre des Umzugs steht noch")
	}
}

// Hält nach einem Update noch das Einrichten die Laufsperre, wartet das
// Aufräumen darauf.
func TestVerschiebenAufraeumenWartetAufSperre(t *testing.T) {
	tries, wait := ShiftRecoverTries, ShiftRecoverWait
	ShiftRecoverTries, ShiftRecoverWait = 50, 10*time.Millisecond
	t.Cleanup(func() { ShiftRecoverTries, ShiftRecoverWait = tries, wait })
	f := &fakeShift{name: "power", open: []string{"20261206-120000-abcdef"}}
	d := &Dienst{RunDir: t.TempDir(), Shift: f, ctx: context.Background()}
	busy, err := lauf.TakeIn(d.RunDir, "Einrichten")
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(60 * time.Millisecond); busy.Release() }()
	d.recoverShifts(context.Background())
	if got := f.list(); !slices.Equal(got, []string{"Expired 20261206-120000-abcdef"}) {
		t.Fatalf("aufgeräumt: %v", got)
	}
}

// Ein Panel zieht als Ganzes um: Die Vorschau sagt, was im Panel zu prüfen
// ist (Knoten, gebundene Allocations) und was sich für Spieler ändert. Ihre
// Ports prüft das Ziel, und der Umzug merkt sich die Spielserver.
func TestVerschiebenPanel(t *testing.T) {
	r := newShiftRig(t)
	r.hs.src.IPs = []string{"198.51.100.1"}
	r.hs.src.Projects[0].Panel = &verschieben.Panel{Root: "/srv/panel", Servers: []verschieben.GameServer{
		{Name: "0f3a9c1e-3333-4a6b-9c1d-000000000003", Label: "Survival", Container: true, Ports: []verschieben.Port{{Proto: "tcp", Port: 25566, IP: "198.51.100.1", Game: true}}},
		{Name: "0f3a9c1e-4444-4a6b-9c1d-000000000004", Container: true, Ports: []verschieben.Port{{Proto: "udp", Port: 27015, IP: "0.0.0.0", Game: true}}},
		{Name: "0f3a9c1e-5555-4a6b-9c1d-000000000005", Label: "Event", Ports: []verschieben.Port{{Proto: "tcp", Port: 25568, Game: true}}},
	}}
	r.hs.src.Projects[0].Ports = append(r.hs.src.Projects[0].Ports, verschieben.Port{Proto: "tcp", Port: 25566, IP: "198.51.100.1", Game: true}, verschieben.Port{Proto: "udp", Port: 27015, IP: "0.0.0.0", Game: true})
	p, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "power"})
	if err != nil || p.Problem != "" {
		t.Fatalf("%v %q", err, p.Problem)
	}
	text := ""
	for _, c := range p.Checks {
		text += c.Level + ": " + c.Text + "\n"
	}
	for _, want := range []string{
		"Admin › Nodes", "Steht dort 198.51.100.1, trag 203.0.113.7 ein",
		"an eine Adresse gebunden, die es auf power nicht gibt: Survival (198.51.100.1:25566)",
		"Spieler erreichen Survival über Port 25566; Spielserver 0f3a9c1e über Port 27015; Event über Port 25568 danach unter 203.0.113.7 statt 198.51.100.1",
		"Bei Event gibt es gerade keinen Container",
		"Wer direkt über Port tcp/25565 verbindet",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Vorschau ohne %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Wer direkt über Port tcp/25565, tcp/25566") {
		t.Errorf("Spiel-Ports gehören in den Hinweis für Spieler:\n%s", text)
	}
	if !slices.Contains(p.need.Containers, "0f3a9c1e-3333-4a6b-9c1d-000000000003") {
		t.Errorf("Container der Spielserver prüft das Ziel nicht: %v", p.need.Containers)
	}
	if !strings.Contains(strings.Join(p.Steps, " "), "startet HostDeck nicht: Du startest sie danach im Panel") {
		t.Errorf("Schritte: %q", p.Steps)
	}
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseMoved || len(m.Games) != 3 {
		t.Fatalf("Umzug: %+v", m)
	}
	if !strings.Contains(strings.Join(m.Lines, "\n"), "Starte die Spielserver jetzt im Panel, sobald die Adresse des Knotens dort auf power zeigt") {
		t.Errorf("Zeilen:\n%s", strings.Join(m.Lines, "\n"))
	}
	if b := r.haupt.backPreview(m); !strings.Contains(strings.Join(b.Steps, " "), "Stoppe sie zuerst im Panel") {
		t.Errorf("Zurück: %+v", b)
	}
}

// dropLeases spielt einen Neustart des Dienstes: Die Sperren sind weg.
func dropLeases(d *Dienst) {
	d.shift.mu.Lock()
	all := d.shift.all
	d.shift.all = nil
	d.shift.mu.Unlock()
	for _, l := range all {
		l.lock.Release()
	}
}

func quickConfirm(t *testing.T) {
	waits := ShiftConfirmWaits
	ShiftConfirmWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { ShiftConfirmWaits = waits })
}

func countOf(xs []string, x string) int {
	n := 0
	for _, y := range xs {
		if y == x {
			n++
		}
	}
	return n
}

// Scheitert das Bestätigen einmal, versucht es der Umzug gleich wieder.
func TestVerschiebenBestaetigenEinmalGescheitert(t *testing.T) {
	quickConfirm(t)
	r := newShiftRig(t)
	r.ps.confirmFail = 1
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseMoved || m.Error != "" {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.ps.list(); countOf(got, "Confirm") != 2 || slices.Contains(got, "Discard") {
		t.Fatalf("Ziel: %v", got)
	}
}

// Bestätigt das Ziel dauerhaft nicht, meldet der Umzug nicht „umgezogen“,
// verwirft nichts und versucht es im Hintergrund weiter, bis es klappt.
func TestVerschiebenBestaetigenWartet(t *testing.T) {
	quickConfirm(t)
	r := newShiftRig(t)
	r.ps.confirmFail = 3
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseConfirm || !strings.Contains(m.Error, "noch nicht bestätigt") || m.Retry == nil || m.Tries != 1 {
		t.Fatalf("Umzug: %s %q %v %d", m.Phase, m.Error, m.Retry, m.Tries)
	}
	if got := r.ps.list(); slices.Contains(got, "Discard") || slices.Contains(got, "Halt") {
		t.Fatalf("Ziel hat verworfen: %v", got)
	}
	if got := r.hs.list(); slices.Contains(got, "Resume") {
		t.Fatalf("Quelle läuft wieder: %v", got)
	}
	if info, _ := lauf.CurrentIn(r.power.RunDir); info != nil {
		t.Fatalf("Sperre auf dem Ziel steht noch: %v", info.Text())
	}
	// Ein Neustart des Hauptservers nimmt den Umzug nicht zurück.
	r.haupt.resumeShifts(context.Background())
	if m := r.haupt.moveCopy(id); m.Phase != PhaseConfirm {
		t.Fatalf("nach Neustart: %s", m.Phase)
	}
	// Vor dem nächsten Versuch passiert nichts.
	r.haupt.retryConfirms(context.Background())
	if got := r.ps.list(); countOf(got, "Confirm") != 3 {
		t.Fatalf("zu früh versucht: %v", got)
	}
	// Scheitert auch der Versuch im Hintergrund, wächst der Abstand.
	r.ps.confirmFail = 1
	r.later(ShiftConfirmRetry)
	r.haupt.retryConfirms(context.Background())
	m = r.haupt.moveCopy(id)
	if m.Phase != PhaseConfirm || m.Tries != 2 || m.Retry.Sub(r.clock()) != 2*ShiftConfirmRetry || m.Running != "" {
		t.Fatalf("zweiter Versuch: %s %d %v %q", m.Phase, m.Tries, m.Retry, m.Running)
	}
	r.later(2 * ShiftConfirmRetry)
	r.haupt.retryConfirms(context.Background())
	m = r.haupt.moveCopy(id)
	if m.Phase != PhaseMoved || m.Error != "" || m.Retry != nil || m.Due == nil || !m.Forward {
		t.Fatalf("Umzug: %s %q %v", m.Phase, m.Error, m.Retry)
	}
	for _, d := range []*Dienst{r.haupt, r.power} {
		if info, _ := lauf.CurrentIn(d.RunDir); info != nil {
			t.Fatalf("Sperre steht noch: %v", info.Text())
		}
	}
	if got := r.ps.list(); slices.Contains(got, "Discard") {
		t.Fatalf("Ziel hat verworfen: %v", got)
	}
}

// Während das Ziel nicht bestätigt, geht Zurück; danach wird nicht mehr
// bestätigt.
func TestVerschiebenBestaetigenWartetZurueck(t *testing.T) {
	quickConfirm(t)
	r := newShiftRig(t)
	r.ps.confirmFail = 3
	id := r.start(t)
	if p := r.haupt.backPreview(r.haupt.moveCopy(id)); p.Problem != "" {
		t.Fatalf("Zurück: %s", p.Problem)
	}
	if rec := postID(t, r.haupt.handleShiftBack, id); rec.Code != http.StatusAccepted {
		t.Fatalf("Zurück: %d %s", rec.Code, rec.Body)
	}
	r.idle(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseBack || m.Retry != nil {
		t.Fatalf("Umzug: %s %v", m.Phase, m.Retry)
	}
	r.later(time.Hour)
	r.haupt.retryConfirms(context.Background())
	if got := r.ps.list(); countOf(got, "Confirm") != 3 {
		t.Fatalf("nach Zurück bestätigt: %v", got)
	}
}

// restartAfterUnpack: Nach der Antwort auf Unpack startet der Dienst des
// Ziels neu (seine Sperren sind weg).
type restartAfterUnpack struct{ *shiftServers }

func (s *restartAfterUnpack) Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error) {
	var buf []byte
	if body != nil {
		buf, _ = io.ReadAll(body)
	}
	resp, err := s.shiftServers.Open(ctx, name, method, path, hdr, strings.NewReader(string(buf)))
	if err == nil && strings.Contains(string(buf), `"op":"`+opUnpack+`"`) {
		dropLeases(s.power)
	}
	return resp, err
}

// Startet der Dienst des Ziels zwischen Auspacken und Loslassen neu, hat er
// seine Kopie angehalten: Die Quelle lässt dann nicht los, der Umzug wird
// zurückgenommen.
func TestVerschiebenZielNeuGestartetVorLoslassen(t *testing.T) {
	r := newShiftRig(t)
	r.haupt.Verbund = &restartAfterUnpack{shiftServers: r.haupt.Verbund.(*shiftServers)}
	id := r.start(t)
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseAborted || !strings.Contains(m.Error, "vor dem Loslassen") {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.hs.list(); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "Release") }) || !slices.Contains(got, "Resume") {
		t.Fatalf("Quelle: %v", got)
	}
	if got := r.ps.list(); !slices.Contains(got, "Discard") || slices.Contains(got, "Confirm") {
		t.Fatalf("Ziel: %v", got)
	}
}

func addMove(r *shiftRig, m *ShiftMove) {
	b := r.haupt.book()
	b.mu.Lock()
	b.moves = append(b.moves, m)
	b.mu.Unlock()
}

// Ein Neustart des Hauptservers beim Loslassen: Hält das Ziel die Kopie
// noch, bringt er Loslassen und Bestätigen zu Ende; sonst nimmt er zurück.
func TestVerschiebenHauptNeuGestartetBeimLoslassen(t *testing.T) {
	const id = "20261206-120000-abcdef"
	r := newShiftRig(t)
	addMove(r, &ShiftMove{ID: id, Projects: []string{"shop"}, From: "haupt", To: "power", Phase: PhaseRelease, IP: "203.0.113.7",
		Domains: []ShiftDomain{{Host: "shop.example.org", Want: "203.0.113.7"}}, Running: "Umzug", Lines: []string{}})
	if err := r.power.takeLease(id, "Umzug"); err != nil {
		t.Fatal(err)
	}
	r.haupt.resumeShifts(context.Background())
	m := r.haupt.moveCopy(id)
	if m.Phase != PhaseMoved || !m.Forward {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.hs.list(); !slices.Equal(got, []string{"Release 203.0.113.7 shop.example.org"}) {
		t.Fatalf("Quelle: %v", got)
	}
	if got := r.ps.list(); !slices.Equal(got, []string{"Confirm"}) {
		t.Fatalf("Ziel: %v", got)
	}

	r2 := newShiftRig(t)
	addMove(r2, &ShiftMove{ID: id, Projects: []string{"shop"}, From: "haupt", To: "power", Phase: PhaseRelease, Lines: []string{}})
	r2.haupt.resumeShifts(context.Background())
	if m := r2.haupt.moveCopy(id); m.Phase != PhaseAborted {
		t.Fatalf("Umzug: %s", m.Phase)
	}
	if got := r2.ps.list(); !slices.Contains(got, "Discard") || slices.Contains(got, "Confirm") {
		t.Fatalf("Ziel: %v", got)
	}
	if got := r2.hs.list(); !slices.Contains(got, "Resume") || slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "Release") }) {
		t.Fatalf("Quelle: %v", got)
	}
}

// Fiel der Hauptserver nach dem Loslassen lange aus, hat das Ziel seine
// Kopie angehalten und die Sperre freigegeben. Bestätigen nimmt die Sperre
// wieder; verworfen wird nichts.
func TestVerschiebenHauptLangeWegNachLoslassen(t *testing.T) {
	const id = "20261206-120000-abcdef"
	r := newShiftRig(t)
	addMove(r, &ShiftMove{ID: id, Projects: []string{"shop"}, From: "haupt", To: "power", Phase: PhaseConfirm, Lines: []string{}})
	r.haupt.resumeShifts(context.Background())
	r.haupt.retryConfirms(context.Background())
	if m := r.haupt.moveCopy(id); m.Phase != PhaseMoved {
		t.Fatalf("Umzug: %s %q", m.Phase, m.Error)
	}
	if got := r.ps.list(); !slices.Equal(got, []string{"Confirm"}) {
		t.Fatalf("Ziel: %v", got)
	}
	if got := r.hs.list(); len(got) != 0 {
		t.Fatalf("Quelle: %v", got)
	}
	if info, _ := lauf.CurrentIn(r.power.RunDir); info != nil {
		t.Fatalf("Sperre steht noch: %v", info.Text())
	}
}

// Der Lotse geht nicht auf einem Nebenserver und auf dem Hauptserver keinen
// Umzugstag, solange Verschiebungen offen sind.
func TestLotseGesperrt(t *testing.T) {
	r := newShiftRig(t)
	if why := r.haupt.lotseBlocked(MoveDay); why != "" {
		t.Fatalf("ohne Verschiebung gesperrt: %s", why)
	}
	addMove(r, &ShiftMove{ID: "20261206-120000-aaaaaa", Projects: []string{"alt"}, From: "haupt", To: "power", Phase: PhaseDone})
	addMove(r, &ShiftMove{ID: "20261206-120000-bbbbbb", Projects: []string{"shop"}, From: "haupt", To: "power", Phase: PhaseMoved})
	if why := r.haupt.lotseBlocked(MoveDay); !strings.Contains(why, "shop (haupt → power") || strings.Contains(why, "alt") {
		t.Fatalf("Umzugstag: %q", why)
	}
	if why := r.haupt.lotseBlocked(MoveRun); why != "" {
		t.Fatalf("Probe-Umzug gesperrt: %s", why)
	}
	r.power.Neben = func() *verbund.Neben { return &verbund.Neben{Haupt: "haupt", Name: "power"} }
	if why := r.power.lotseBlocked(MovePlan); why != NebenNoLotse {
		t.Fatalf("Nebenserver: %q", why)
	}
}
