package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/update"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// followRig ist ein Hauptserver mit Version 2.0.0 und vier Nebenservern:
// power (amd64, 1.9.0), mini (arm64, 1.9.0), neu (amd64, 2.0.0) und
// vorne (amd64, 2.1.0).
type followRig struct {
	f     *follower
	mu    sync.Mutex
	list  []verbund.Status
	sent  []string
	notes []string
	err   map[string]error
	now   time.Time
	// Gleichzeitig laufende Send-Aufrufe (höchstens einer).
	active, most int
}

func newFollowRig(t *testing.T, installed bool) *followRig {
	t.Helper()
	dir := t.TempDir()
	if installed {
		writeInstalled(t, dir, "2.0.0")
	}
	r := &followRig{now: time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC), err: map[string]error{}}
	r.list = []verbund.Status{
		nebenStatus("power", "amd64", "1.9.0", verbund.StateUp),
		nebenStatus("mini", "arm64", "1.9.0", verbund.StateUp),
		nebenStatus("neu", "amd64", "2.0.0", verbund.StateUp),
		nebenStatus("vorne", "amd64", "2.1.0", verbund.StateUp),
	}
	r.f = r.follower(dir)
	return r
}

func (r *followRig) follower(dir string) *follower {
	return &follower{
		Dir:     dir,
		Version: "2.0.0",
		List: func() []verbund.Status {
			r.mu.Lock()
			defer r.mu.Unlock()
			return append([]verbund.Status(nil), r.list...)
		},
		Kept: func(arch string) (update.Header, bool) {
			if arch == "amd64" {
				return update.Header{Version: "2.0.0", Arch: "amd64"}, true
			}
			return update.Header{}, false
		},
		Send: func(ctx context.Context, name string) (string, error) {
			r.mu.Lock()
			r.active++
			r.most = max(r.most, r.active)
			r.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			r.mu.Lock()
			defer r.mu.Unlock()
			r.active--
			r.sent = append(r.sent, name)
			if err := r.err[name]; err != nil {
				return "", err
			}
			return name + " spielt Version 2.0.0 ein", nil
		},
		Note: func(name, text, level string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notes = append(r.notes, level+"|"+text)
		},
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.now
		},
	}
}

func (r *followRig) set(name, have string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.list {
		if r.list[i].Name == name {
			r.list[i].Hello.Version = have
		}
	}
}

func (r *followRig) later(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *followRig) take() (sent, notes []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent, notes = r.sent, r.notes
	r.sent, r.notes = nil, nil
	return
}

func nebenStatus(name, arch, have, state string) verbund.Status {
	return verbund.Status{Server: verbund.Server{Name: name, Arch: arch}, State: state, Hello: &verbund.Hello{Version: have, Arch: arch, Dienst: true}}
}

func writeInstalled(t *testing.T, dir, v string) {
	t.Helper()
	b, _ := json.Marshal(update.Header{Version: v, Arch: "amd64", OS: "linux", Made: time.Now()})
	if err := os.WriteFile(filepath.Join(dir, installedFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasNote(notes []string, level, part string) bool {
	for _, n := range notes {
		if strings.HasPrefix(n, level+"|") && strings.Contains(n, part) {
			return true
		}
	}
	return false
}

// Nach dem Update des Hauptservers bekommt jeder ältere Nebenserver
// gleicher Bauart die Version einmal von selbst; der arm64-Server bekommt
// eine Warnung (einmal), der gleiche und der neuere nichts.
func TestNachziehenNachUpdate(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.f.CheckAll(ctx)
	sent, notes := r.take()
	if strings.Join(sent, ",") != "power" {
		t.Fatalf("gesendet an %v", sent)
	}
	if !hasNote(notes, "", "Update für power weitergereicht (von selbst") || !hasNote(notes, ueberwachung.LevelWarn, "mini (arm64) braucht noch Version 2.0.0") {
		t.Fatalf("Notizen: %v", notes)
	}
	v := r.f.View()
	if v["power"].State != followSent || v["mini"].State != followNoFile || v["vorne"].State != followNewer {
		t.Fatalf("Ansicht: %+v", v)
	}
	if _, ok := v["neu"]; ok {
		t.Fatal("neu hat schon die Version")
	}
	// Ein zweiter Durchgang schickt nichts nochmal und warnt nicht nochmal.
	r.f.CheckAll(ctx)
	if sent, notes := r.take(); len(sent) != 0 || len(notes) != 0 {
		t.Fatalf("zweiter Durchgang: %v %v", sent, notes)
	}
	// power kommt mit der neuen Version zurück.
	r.set("power", "2.0.0")
	r.f.Check(ctx, "power", true)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelOK, "power läuft jetzt mit Version 2.0.0") {
		t.Fatalf("Notizen: %v", notes)
	}
	if _, ok := r.f.View()["power"]; ok {
		t.Fatal("power steht noch in der Ansicht")
	}
}

// Kam der Hauptserver nicht über den Leitstand auf seine Version (oder ist
// sein Update noch nicht bestätigt), zieht er nicht von selbst nach.
func TestNachziehenNurNachEingespieltemUpdate(t *testing.T) {
	r := newFollowRig(t, false)
	r.f.CheckAll(context.Background())
	if sent, notes := r.take(); len(sent) != 0 || len(notes) != 0 {
		t.Fatalf("ohne eingespieltes Update: %v %v", sent, notes)
	}
	if v := r.f.View(); v["power"].State != followManual {
		t.Fatalf("Ansicht: %+v", v)
	}
	// Eine andere eingespielte Version zählt nicht.
	writeInstalled(t, r.f.Dir, "1.9.0")
	r.f.CheckAll(context.Background())
	if sent, _ := r.take(); len(sent) != 0 {
		t.Fatalf("mit altem eingespielten Update: %v", sent)
	}
	// Der Knopf geht trotzdem.
	text, err := r.f.All(context.Background())
	if err != nil || !strings.Contains(text, "power bekommt Version 2.0.0") || !strings.Contains(text, "mini (keine Update-Datei für arm64)") {
		t.Fatalf("Knopf: %q %v", text, err)
	}
	waitSent(t, r, "power")
}

func waitSent(t *testing.T, r *followRig, want string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		r.mu.Lock()
		got := strings.Join(r.sent, ",")
		r.mu.Unlock()
		// Erst wenn der Stand geschrieben ist: Sonst schriebe der Durchgang
		// noch, während der Test schon aufräumt.
		if rec, _ := r.f.rec(want); got == want && rec.State == followSent {
			r.take()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("gesendet an %v, erwartet %s", r.sent, want)
}

// Übernimmt der Nebenserver die Version nicht (sein Rückweg), meldet der
// Hauptserver das einmal und schickt nicht wieder von selbst; der Knopf
// versucht es noch einmal.
func TestNachziehenFehlgeschlagen(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.f.CheckAll(ctx)
	r.take()
	// Neue Verbindung (aus anderem Grund) gleich nach dem Senden: zählt
	// noch nicht.
	r.later(5 * time.Second)
	r.f.Check(ctx, "power", false)
	if _, notes := r.take(); len(notes) != 0 {
		t.Fatalf("zu früh: %v", notes)
	}
	r.later(time.Minute)
	r.f.Check(ctx, "power", false)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelWarn, "power hat Version 2.0.0 nicht übernommen und läuft mit 1.9.0") {
		t.Fatalf("Notizen: %v", notes)
	}
	if v := r.f.View()["power"]; v.State != followFailed {
		t.Fatalf("Ansicht: %+v", v)
	}
	r.later(time.Hour)
	r.f.CheckAll(ctx)
	if sent, notes := r.take(); len(sent) != 0 || len(notes) != 0 {
		t.Fatalf("nach Fehlschlag von selbst: %v %v", sent, notes)
	}
	if _, err := r.f.All(ctx); err != nil {
		t.Fatal(err)
	}
	waitSent(t, r, "power")
	if v := r.f.View()["power"]; v.State != followSent {
		t.Fatalf("nach Knopf: %+v", v)
	}
}

// Ohne neue Verbindung gilt ein Update nach followGiveUp als gescheitert.
func TestNachziehenOhneNeueVerbindung(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.f.CheckAll(ctx)
	r.take()
	r.later(time.Minute)
	r.f.CheckAll(ctx)
	if _, notes := r.take(); len(notes) != 0 {
		t.Fatalf("zu früh: %v", notes)
	}
	r.later(followGiveUp)
	r.f.CheckAll(ctx)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelWarn, "nicht übernommen") {
		t.Fatalf("Notizen: %v", notes)
	}
}

// Ist der Nebenserver beschäftigt, versucht es der Hauptserver später
// wieder; lehnt er die Datei ab, bleibt es dabei.
func TestNachziehenSpaeterOderNie(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.err["power"] = &verbund.CallError{Code: http.StatusConflict, Msg: "Gerade läuft „Backup“"}
	r.f.CheckAll(ctx)
	if sent, notes := r.take(); len(sent) != 1 || hasNote(notes, ueberwachung.LevelWarn, "power") {
		t.Fatalf("beschäftigt: %v %v", sent, notes)
	}
	v := r.f.View()["power"]
	if v.State != followPlanned || !strings.Contains(v.Error, "Backup") || v.Next == nil || !v.Next.Equal(r.now.Add(followRetry[0])) {
		t.Fatalf("Ansicht: %+v", v)
	}
	r.later(30 * time.Second)
	r.f.CheckAll(ctx)
	if sent, _ := r.take(); len(sent) != 0 {
		t.Fatalf("vor dem nächsten Versuch: %v", sent)
	}
	r.later(time.Minute)
	r.f.CheckAll(ctx)
	if sent, _ := r.take(); len(sent) != 1 {
		t.Fatalf("nächster Versuch: %v", sent)
	}
	if v := r.f.View()["power"]; v.Next == nil || !v.Next.Equal(r.now.Add(followRetry[1])) {
		t.Fatalf("zweite Pause: %+v", v)
	}
	r.later(time.Hour)
	r.err["power"] = &verbund.CallError{Code: http.StatusUnprocessableEntity, Msg: "Die Signatur stimmt nicht"}
	r.f.CheckAll(ctx)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelWarn, "Update auf 2.0.0 für power nicht eingespielt (von selbst nach dem Update des Hauptservers): Die Signatur stimmt nicht") {
		t.Fatalf("Notizen: %v", notes)
	}
	r.later(time.Hour)
	r.f.CheckAll(ctx)
	if sent, _ := r.take(); len(sent) != 0 {
		t.Fatalf("nach Ablehnung: %v", sent)
	}
	if !transient(errors.New("power ist gerade nicht verbunden")) || transient(&verbund.CallError{Code: http.StatusRequestEntityTooLarge}) {
		t.Fatal("transient")
	}
}

// Einer nach dem anderen, auch wenn mehrere Verbindungen zugleich kommen;
// nicht erreichbare Server holen es nach, sobald sie antworten. Der Stand
// übersteht einen Neustart des Hauptservers.
func TestNachziehenNacheinander(t *testing.T) {
	r := newFollowRig(t, true)
	r.list = append(r.list, nebenStatus("klein", "amd64", "1.8.0", verbund.StateUp), nebenStatus("weg", "amd64", "1.9.0", verbund.StateDown))
	ctx := context.Background()
	var wg sync.WaitGroup
	for _, n := range []string{"power", "klein", "weg", "power"} {
		wg.Add(1)
		go func() { defer wg.Done(); r.f.Check(ctx, n, false) }()
	}
	wg.Wait()
	sent, _ := r.take()
	if len(sent) != 2 || r.most != 1 {
		t.Fatalf("gesendet %v, zugleich %d", sent, r.most)
	}
	if v := r.f.View()["weg"]; v.State != followPlanned || v.Reachable {
		t.Fatalf("weg: %+v", v)
	}
	// Neustart des Hauptservers: power und klein spielen ein, nichts doppelt.
	r.f = r.follower(r.f.Dir)
	r.mu.Lock()
	for i := range r.list {
		if r.list[i].Name == "weg" {
			r.list[i].State = verbund.StateUp
		}
	}
	r.mu.Unlock()
	r.f.CheckAll(ctx)
	if sent, _ := r.take(); strings.Join(sent, ",") != "weg" {
		t.Fatalf("nach Neustart: %v", sent)
	}
	// Entkoppelte Server verschwinden aus der Ablage.
	r.mu.Lock()
	r.list = r.list[:1]
	r.mu.Unlock()
	r.f.CheckAll(ctx)
	b, _ := os.ReadFile(filepath.Join(r.f.Dir, followFile))
	if strings.Contains(string(b), "klein") {
		t.Fatalf("Ablage: %s", b)
	}
}

// Der Knopf ohne etwas zu tun sagt das.
func TestNachziehenKnopfNichtsZuTun(t *testing.T) {
	r := newFollowRig(t, true)
	r.list = r.list[2:] // neu und vorne
	if _, err := r.f.All(context.Background()); err == nil || !strings.Contains(err.Error(), "schon Version 2.0.0") {
		t.Fatalf("%v", err)
	}
	r.list = append(r.list, nebenStatus("mini", "arm64", "1.9.0", verbund.StateUp))
	if _, err := r.f.All(context.Background()); err == nil || !strings.Contains(err.Error(), "mini (keine Update-Datei für arm64)") {
		t.Fatalf("%v", err)
	}
}

// Solange das Update des Hauptservers noch angelaufen wird (Kopf neben dem
// Programm), zeigt die Ansicht „kommt gleich“ statt „nur mit Knopf“.
func TestNachziehenWaehrendEinspielen(t *testing.T) {
	r := newFollowRig(t, false)
	b, _ := json.Marshal(update.Header{Version: "2.0.0", Arch: "amd64", Made: time.Now()})
	if err := os.WriteFile(filepath.Join(r.f.Dir, "hostdeck"+headSuffix), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := r.f.View()["power"]; v.State != followPlanned {
		t.Fatalf("Ansicht: %+v", v)
	}
	r.f.CheckAll(context.Background())
	if sent, _ := r.take(); len(sent) != 0 {
		t.Fatalf("vor der Bestätigung gesendet: %v", sent)
	}
}

// Antwortet ein Server seit dem Start des Hauptservers nicht, kommt seine
// Version aus dem letzten Kurzstand: Die Ansicht sagt, dass er nachzieht.
func TestNachziehenAusKurzstand(t *testing.T) {
	r := newFollowRig(t, true)
	weg := verbund.Status{Server: verbund.Server{Name: "weg", Arch: "amd64"}, State: verbund.StateDown, Stand: json.RawMessage(`{"version":"1.9.0","arch":"amd64"}`)}
	r.list = []verbund.Status{weg}
	if v := r.f.View()["weg"]; v.State != followPlanned || v.Reachable || v.Have != "1.9.0" {
		t.Fatalf("Ansicht: %+v", v)
	}
	// Der Knopf merkt ihn vor und sagt das, statt einen Fehler zu melden.
	text, err := r.f.All(context.Background())
	if err != nil || text != "weg antwortet gerade nicht und bekommt Version 2.0.0, sobald er wieder da ist." {
		t.Fatalf("Knopf: %q %v", text, err)
	}
}

// Nimmt der Nebenserver gleich den Rückweg, verbindet der Hauptserver nach
// dem Erneuern dort neu und sieht die alte Version: sofort „nicht
// übernommen“, nicht erst nach followGiveUp.
func TestNachziehenRueckwegSofort(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.f.CheckAll(ctx)
	r.take()
	r.later(5 * time.Second)
	r.f.Check(ctx, "power", true)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelWarn, "power hat Version 2.0.0 nicht übernommen und läuft mit 1.9.0") {
		t.Fatalf("Notizen: %v", notes)
	}
	if v := r.f.View()["power"]; v.State != followFailed {
		t.Fatalf("Ansicht: %+v", v)
	}
	if text, err := r.f.All(ctx); err != nil || !strings.Contains(text, "power bekommt") {
		t.Fatalf("Knopf lässt power aus: %q %v", text, err)
	}
	waitSent(t, r, "power")
}

// Das Hallo zeigt die Version des Programms auf der Platte, auch während
// der Dienst sie noch erprobt. Kommt danach die alte zurück (langsamer
// Rückweg), ist das ein Fehlschlag, und der Hauptserver schickt die Datei
// nicht in einer Schleife wieder. Läuft sie später doch, wird entwarnt.
func TestNachziehenRueckwegNachErfolg(t *testing.T) {
	r := newFollowRig(t, true)
	ctx := context.Background()
	r.f.CheckAll(ctx)
	r.take()
	// Neue Version auf der Platte, Dienst antwortet noch nicht: abwarten.
	r.mu.Lock()
	r.list[0].Hello.Version, r.list[0].Hello.Dienst = "2.0.0", false
	r.mu.Unlock()
	r.f.Check(ctx, "power", true)
	if _, notes := r.take(); len(notes) != 0 {
		t.Fatalf("ohne Dienst: %v", notes)
	}
	r.mu.Lock()
	r.list[0].Hello.Dienst = true
	r.mu.Unlock()
	r.later(10 * time.Second)
	r.f.CheckAll(ctx)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelOK, "power läuft jetzt mit Version 2.0.0") {
		t.Fatalf("Notizen: %v", notes)
	}
	// Rückweg nach einer Minute.
	r.later(time.Minute)
	r.set("power", "1.9.0")
	r.f.Check(ctx, "power", true)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelWarn, "power hat Version 2.0.0 nicht übernommen") {
		t.Fatalf("Notizen: %v", notes)
	}
	for i := 0; i < 3; i++ {
		r.later(time.Hour)
		r.f.CheckAll(ctx)
		r.f.Check(ctx, "power", true)
	}
	if sent, notes := r.take(); len(sent) != 0 || len(notes) != 0 {
		t.Fatalf("nach dem Rückweg von selbst: %v %v", sent, notes)
	}
	// Läuft die Version später doch (etwa nach Warten auf die Laufsperre):
	// Entwarnung.
	r.set("power", "2.0.0")
	r.f.CheckAll(ctx)
	if _, notes := r.take(); !hasNote(notes, ueberwachung.LevelOK, "power läuft jetzt doch mit Version 2.0.0") {
		t.Fatalf("Notizen: %v", notes)
	}
}

// Wartet ein Durchgang auf einen anderen, der gerade einen Versuch hatte,
// hält er dessen Pause ein.
func TestNachziehenPauseNachWarten(t *testing.T) {
	r := newFollowRig(t, true)
	r.err["power"] = &verbund.CallError{Code: http.StatusConflict, Msg: "beschäftigt"}
	rec, _ := r.f.rec("power")
	r.f.CheckAll(context.Background())
	r.take()
	// Ein zweiter Durchgang, der vor dem ersten angesetzt war, kommt erst
	// jetzt an die Reihe.
	r.f.sendTo(context.Background(), "power", rec)
	if sent, _ := r.take(); len(sent) != 0 {
		t.Fatalf("Pause übergangen: %v", sent)
	}
}
