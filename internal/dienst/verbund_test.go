package dienst

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/hinweise"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

// fakeServers ist der Verbund für Tests: Er merkt sich Weitergereichtes.
type fakeServers struct {
	mu       sync.Mutex
	forwards []string
	follow   map[string]UpdateFollow
}

func (f *fakeServers) Self() string { return "haupt" }
func (f *fakeServers) List() []verbund.Status {
	return []verbund.Status{{Server: verbund.Server{Name: "power"}, State: verbund.StateUp}}
}
func (f *fakeServers) Offers() []verbund.Offer  { return nil }
func (f *fakeServers) Has(name string) bool     { return name == "power" }
func (f *fakeServers) DropOffer(string) error   { return nil }
func (f *fakeServers) Recheck(name string) bool { return name == "power" }
func (f *fakeServers) Key() string              { return "SHA256:test" }
func (f *fakeServers) Open(context.Context, string, string, string, http.Header, io.Reader) (*http.Response, error) {
	return nil, errors.New("nicht im Test")
}
func (f *fakeServers) Command(string, string, int) (PairCommand, error) {
	return PairCommand{Command: "curl …", Code: "ABCD-EFGH-IJKL", Until: time.Now().Add(time.Minute)}, nil
}
func (f *fakeServers) Pair(context.Context, PairRequest, backup.Input, io.Writer) int { return 0 }
func (f *fakeServers) Connect(context.Context, string, backup.Input, io.Writer) int   { return 0 }
func (f *fakeServers) Unpair(context.Context, string, bool) (string, error)           { return "weg", nil }
func (f *fakeServers) Update(context.Context, string) (string, error)                 { return "läuft", nil }
func (f *fakeServers) Follow() map[string]UpdateFollow {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.follow
}
func (f *fakeServers) UpdateAll(context.Context) (string, error) {
	return "power bekommt Version 2.0", nil
}
func (f *fakeServers) Forward(w http.ResponseWriter, r *http.Request, name, from string) {
	f.mu.Lock()
	f.forwards = append(f.forwards, r.Method+" "+r.URL.RequestURI()+" "+name+" "+from)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"von": name})
}

type fakeNeben struct {
	mu      sync.Mutex
	adopted []SharedNotify
}

func (f *fakeNeben) Adopt(s SharedNotify) error {
	f.mu.Lock()
	f.adopted = append(f.adopted, s)
	f.mu.Unlock()
	return nil
}
func (f *fakeNeben) Leave(bool) (string, error) { return "entkoppelt", nil }

type fakeSecret struct{ revealed int }

func (f *fakeSecret) Reveal(create bool) (string, bool, bool, error) {
	f.revealed++
	return "abcde-fghij", true, false, nil
}
func (f *fakeSecret) Noted() error { return nil }

func TestWeiterreichenMitServerWahl(t *testing.T) {
	fs := &fakeServers{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Verbund = fs })
	ctx := context.Background()
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	sid, _ := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	// Ohne Anmeldung geht nichts hinüber.
	if code, _ := r.api(t, "GET", "/api/kurzstand?server=power", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("ohne Anmeldung: %d", code)
	}
	if code, b := r.api(t, "GET", "/api/kurzstand?server=power", sid, ""); code != http.StatusOK || !strings.Contains(b, `"von":"power"`) {
		t.Fatalf("weitergereicht: %d %s", code, b)
	}
	// Der eigene Name und kein Name: hier.
	if code, b := r.api(t, "GET", "/api/kurzstand?server=haupt", sid, ""); code != http.StatusOK || !strings.Contains(b, `"version"`) {
		t.Fatalf("eigener Server: %d %s", code, b)
	}
	if code, _ := r.api(t, "GET", "/api/kurzstand?server=mini", sid, ""); code != http.StatusNotFound {
		t.Fatalf("unbekannter Server: %d", code)
	}
	// Ein Schritt mit Passwort braucht die Bestätigung hier, bevor er
	// hinübergeht.
	if code, _ := r.api(t, "POST", "/api/update?server=power", sid, "x"); code != http.StatusForbidden {
		t.Fatalf("ohne Bestätigung: %d", code)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, _ := r.api(t, "POST", "/api/update?server=power", sid, "x"); code != http.StatusOK {
		t.Fatalf("mit Bestätigung: %d", code)
	}
	fs.mu.Lock()
	got := strings.Join(fs.forwards, "\n")
	fs.mu.Unlock()
	if got != "GET /api/kurzstand?server=power power 203.0.113.9\nPOST /api/update?server=power power 203.0.113.9" {
		t.Fatalf("weitergereicht:\n%s", got)
	}
	if j := journal(t, r); !strings.Contains(j, "verbund|Auftrag an power: /api/update|203.0.113.9") {
		t.Errorf("Protokoll:\n%s", j)
	}
	// Seite Server.
	code, b := r.api(t, "GET", "/api/server", sid, "")
	var p ServerPage
	if code != http.StatusOK || json.Unmarshal([]byte(b), &p) != nil || p.Self != "haupt" || len(p.Servers) != 1 || p.Key != "SHA256:test" {
		t.Fatalf("Seite Server: %d %s", code, b)
	}
	if strings.Contains(b, `"nachziehen"`) {
		t.Fatalf("Nachziehen ohne Anlass: %s", b)
	}
	// Nachziehen: Stand auf der Seite, Knopf „Alle auf Version X bringen“.
	fs.mu.Lock()
	fs.follow = map[string]UpdateFollow{"power": {Version: "2.0.0", Have: "1.9.0", State: "fehlgeschlagen", Error: "Signatur", Reachable: true}}
	fs.mu.Unlock()
	if code, b := r.api(t, "GET", "/api/server", sid, ""); code != http.StatusOK || !strings.Contains(b, `"nachziehen":{"power":{"version":"2.0.0","hat":"1.9.0","zustand":"fehlgeschlagen"`) {
		t.Fatalf("Seite mit Nachziehen: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/update-alle", sid, `{}`); code != http.StatusOK || !strings.Contains(b, "power bekommt Version 2.0") {
		t.Fatalf("Alle aktualisieren: %d %s", code, b)
	}
	if j := journal(t, r); !strings.Contains(j, "update|Alle Nebenserver auf diese Version bringen: power bekommt Version 2.0") {
		t.Errorf("Protokoll:\n%s", j)
	}
	// Namen prüfen.
	if code, b := r.api(t, "POST", "/api/server/befehl", sid, `{"name":"haupt","adresse":"203.0.113.5"}`); code != http.StatusBadRequest || !strings.Contains(b, "heißt schon dieser Server") {
		t.Fatalf("eigener Name: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/befehl", sid, `{"name":"power","adresse":"203.0.113.5"}`); code != http.StatusBadRequest || !strings.Contains(b, "gibt es schon") {
		t.Fatalf("doppelter Name: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/befehl", sid, `{"name":"Mini Server","adresse":"203.0.113.5"}`); code != http.StatusBadRequest || !strings.Contains(b, "Kleinbuchstaben") {
		t.Fatalf("ungültiger Name: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/befehl", sid, `{"name":"mini","adresse":"root@203.0.113.5"}`); code != http.StatusBadRequest || !strings.Contains(b, "Adresse") {
		t.Fatalf("Adresse mit Benutzer: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/befehl", sid, `{"name":"mini","adresse":"203.0.113.5"}`); code != http.StatusOK || !strings.Contains(b, `"befehl"`) {
		t.Fatalf("Befehl: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/server/entkoppeln", sid, `{"name":"power"}`); code != http.StatusOK || !strings.Contains(b, "weg") {
		t.Fatalf("Entkoppeln: %d %s", code, b)
	}
	if j := journal(t, r); !strings.Contains(j, "verbund|Befehl zum Koppeln für mini (203.0.113.5) erzeugt") || !strings.Contains(j, "verbund|Entkoppelt: power. weg") {
		t.Errorf("Protokoll:\n%s", j)
	}
}

func TestAuftragVomHauptserver(t *testing.T) {
	marker := &verbund.Neben{Haupt: "haupt", Name: "power"}
	var mu sync.Mutex
	nb := &fakeNeben{}
	sec := &fakeSecret{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) {
		d.Neben = func() *verbund.Neben { mu.Lock(); defer mu.Unlock(); return marker }
		d.NebenSide = nb
		d.Secret = sec
	})
	ctx := context.Background()
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, haupt, body string) (int, string) {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, "http://hostdeck-dienst"+path, rd)
		if haupt != "" {
			req.Header.Set(verbund.HeaderLeitstand, haupt)
		}
		req.Header.Set(web.GateHeader, "Leitstand haupt")
		req.Header.Set(web.AddrHeader, "Hauptserver haupt (198.51.100.7)")
		return r.do(t, req)
	}
	if code, _ := call("GET", "/api/kurzstand", "haupt", ""); code != http.StatusOK {
		t.Fatalf("Kurzstand vom Hauptserver: %d", code)
	}
	// Der Hauptserver hat bestätigt; hier gilt das als frisch.
	if code, b := call("POST", "/api/backup/passwort", "haupt", `{}`); code != http.StatusOK || !strings.Contains(b, "abcde-fghij") {
		t.Fatalf("Backup-Passwort vom Hauptserver: %d %s", code, b)
	}
	if code, _ := call("POST", verbund.InternalPrefix+"mitteilungen", "haupt", `{"einstellungen":{},"name":"power"}`); code != http.StatusNoContent || len(nb.adopted) != 1 {
		t.Fatalf("Mitteilungen: %d %d", code, len(nb.adopted))
	}
	// Nur für den Hauptserver selbst: auch vom Hauptserver nicht.
	if code, _ := call("GET", "/api/sitzung", "haupt", ""); code != http.StatusForbidden {
		t.Fatalf("Sitzung: %d", code)
	}
	// Falscher Name, offene Kopplung, keine Markierung: keine Anmeldung.
	if code, _ := call("GET", "/api/kurzstand", "boese", ""); code != http.StatusUnauthorized {
		t.Fatalf("falscher Hauptserver: %d", code)
	}
	mu.Lock()
	marker = &verbund.Neben{Haupt: "haupt", Code: "x"}
	mu.Unlock()
	if code, _ := call("GET", "/api/kurzstand", "haupt", ""); code != http.StatusUnauthorized {
		t.Fatalf("offene Kopplung: %d", code)
	}
	mu.Lock()
	marker = &verbund.Neben{Haupt: "haupt"}
	mu.Unlock()
	// Ein Browser hier (Notausgang) darf die internen Aufträge nicht.
	sid, _ := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, b := r.api(t, "POST", verbund.InternalPrefix+"entkoppeln", sid, `{}`); code != http.StatusForbidden || !strings.Contains(b, "nur der Hauptserver") {
		t.Fatalf("interner Auftrag aus dem Browser: %d %s", code, b)
	}
	if code, b := r.api(t, "GET", "/api/kurzstand?server=power", sid, ""); code != http.StatusBadRequest || !strings.Contains(b, "Nebenserver") {
		t.Fatalf("Server-Wahl auf dem Nebenserver: %d %s", code, b)
	}
	if j := journal(t, r); !strings.Contains(j, "geheimnis|Backup-Passwort im Leitstand angezeigt|Hauptserver haupt (198.51.100.7)") {
		t.Errorf("Protokoll:\n%s", j)
	}
}

func TestLeitstandKopfzeileNurVonRoot(t *testing.T) {
	r, _ := doorRigWith(t, nil, func(d *Dienst) {
		d.AdminUID = me() + 1 // die Anfrage kommt von der Website, nicht von root
		d.Neben = func() *verbund.Neben { return &verbund.Neben{Haupt: "haupt"} }
	})
	req, _ := http.NewRequest("GET", "http://hostdeck-dienst/api/kurzstand", nil)
	req.Header.Set(verbund.HeaderLeitstand, "haupt")
	if code, _ := r.do(t, req); code != http.StatusUnauthorized {
		t.Fatalf("Kopfzeile von der Website: %d", code)
	}
}

func TestBackupPasswortNurFrischBestaetigt(t *testing.T) {
	sec := &fakeSecret{}
	r, c := doorRigWith(t, nil, func(d *Dienst) { d.Secret = sec })
	ctx := context.Background()
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	sid, _ := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	if code, _ := r.api(t, "POST", "/api/backup/passwort", sid, `{}`); code != http.StatusForbidden {
		t.Fatalf("ohne Bestätigung: %d", code)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	req, _ := http.NewRequest("POST", "http://hostdeck-dienst/api/backup/passwort", strings.NewReader(`{}`))
	req.Header.Set(web.SessionHeader, sid)
	req.Header.Set(web.GateHeader, "Test")
	req.Header.Set(web.AddrHeader, "203.0.113.9")
	resp, err := r.c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"unbestaetigt":true`) || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("frisch bestätigt: %d %s %q", resp.StatusCode, b, resp.Header.Get("Cache-Control"))
	}
	// Nach zwei Minuten gilt die Bestätigung noch für andere Schritte, fürs
	// Backup-Passwort aber nicht mehr.
	c.add(2 * time.Minute)
	if code, b := r.api(t, "POST", "/api/backup/passwort", sid, `{}`); code != http.StatusForbidden || !strings.Contains(b, `"frisch":true`) {
		t.Fatalf("nach zwei Minuten: %d %s", code, b)
	}
	if code, _ := r.api(t, "POST", "/api/backup/passwort/notiert", sid, ``); code != http.StatusNoContent {
		t.Fatalf("notiert: %d", code)
	}
	if sec.revealed != 1 {
		t.Fatalf("%d mal gezeigt", sec.revealed)
	}
	if j := journal(t, r); !strings.Contains(j, "geheimnis|Backup-Passwort im Leitstand angezeigt|203.0.113.9") || !strings.Contains(j, "geheimnis|Backup-Passwort als notiert bestätigt") {
		t.Errorf("Protokoll:\n%s", j)
	}
}

type snapMonitor struct{ s ueberwachung.Snapshot }

func (m snapMonitor) Run(context.Context)             {}
func (m snapMonitor) Snapshot() ueberwachung.Snapshot { return m.s }
func (m snapMonitor) History(string, []string, int, bool) (ueberwachung.History, error) {
	return ueberwachung.History{}, nil
}
func (m snapMonitor) LiveView(int64, []string) ueberwachung.LiveView { return ueberwachung.LiveView{} }

// Der Kurzstand nimmt die Platte des Systems: /, sonst die am nächsten an
// / eingehängte (im Container ist / ein overlay und fehlt in der Liste).
func TestKurzstandPlatte(t *testing.T) {
	for _, c := range []struct {
		disks []ueberwachung.DiskInfo
		want  int64
	}{
		{[]ueberwachung.DiskInfo{{Mount: "/srv/daten", Total: 9}, {Mount: "/", Total: 5}, {Mount: "/boot", Total: 1}}, 5},
		{[]ueberwachung.DiskInfo{{Mount: "/srv/daten", Total: 9}, {Mount: "/var/lib/docker", Total: 7}, {Mount: "/home", Total: 3}}, 3},
		{nil, 0},
	} {
		d := &Dienst{Monitor: snapMonitor{ueberwachung.Snapshot{Info: ueberwachung.Info{Disks: c.disks}}}}
		if got := d.kurzstand().DiskTotal; got != c.want {
			t.Errorf("%v: Platte %d, erwartet %d", c.disks, got, c.want)
		}
	}
}

// snapContainers liefert einen festen Stand des Betriebs.
type snapContainers struct {
	fakeContainers
	snap betrieb.Snapshot
	err  error
}

func (s *snapContainers) List(context.Context) (betrieb.Snapshot, error) { return s.snap, s.err }

func TestKurzstandGruppen(t *testing.T) {
	cpu := func(v float64) *float64 { return &v }
	cs := []betrieb.Container{
		{Name: "shop-web", Project: "shop", CPU: cpu(1.5), Mem: 100},
		{Name: "shop-db", Project: "shop", CPU: cpu(0.5), Mem: 50},
		{Name: "solo", Mem: 7},
	}
	snap := betrieb.Snapshot{Containers: cs, Groups: []betrieb.Group{
		{Key: "c:solo", Name: "solo", Word: "gestoppt", Level: "idle", Total: 1},
		{Key: "p:shop", Name: "shop", Word: "läuft", Level: "ok", Total: 2, Running: 2},
	}}
	d := &Dienst{Containers: &snapContainers{snap: snap}}
	g := d.kurzstand().Groups
	if len(g) != 2 || g[1].Name != "shop" || g[1].Word != "läuft" || g[1].Mem != 150 || g[1].CPU == nil || *g[1].CPU != 2 {
		t.Fatalf("Gruppen: %+v", g)
	}
	if g[0].CPU != nil || g[0].Mem != 7 {
		t.Errorf("Container ohne Messung: %+v", g[0])
	}
	// Antwortet Docker nicht, fehlen die Gruppen (nil), statt leer zu sein.
	d = &Dienst{Containers: &snapContainers{err: io.EOF}}
	if g := d.kurzstand().Groups; g != nil {
		t.Errorf("ohne Docker: %+v", g)
	}
}

// listHints liefert feste Hinweise.
type listHints []hinweise.Hint

func (l listHints) Hints(context.Context) hinweise.Reply { return hinweise.Reply{Hints: l} }

// Der Kurzstand trägt die Warnungen, die der Server selbst zählt: rot und
// gelb aus den Hinweisen, mit Thema und Schlüssel, die Zeit von der
// Überwachung; Blaues zählt nicht (Regel der Warnungen).
func TestKurzstandWarnungenAusHinweisen(t *testing.T) {
	since := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	snap := ueberwachung.Snapshot{Alerts: &ueberwachung.RulesView{Active: []ueberwachung.Alert{{Key: "backup", Level: "warn", Title: "Backup alt", Since: since}}}}
	d := &Dienst{Monitor: snapMonitor{snap}, Hints: listHints{
		{Key: "backup", Level: hinweise.Warn, Title: "Backup alt", Link: "#/backup", Topic: hinweise.TopicBackup},
		{Key: "schutz-wartet", Level: hinweise.Acc, Title: "Änderung wartet", Link: "#/sicherheit", Topic: hinweise.TopicSecurity},
		{Key: "bestandsaufnahme", Level: hinweise.Warn, Title: "1 Warnung aus der Bestandsaufnahme", Link: "#/auswahl/bereich/warnungen", Topic: hinweise.TopicBackup},
		{Key: "schutz-verloren", Level: hinweise.Err, Title: "Regeln fehlen", Link: "#/sicherheit", Topic: hinweise.TopicSecurity},
	}}
	a := d.kurzstand().Alerts
	if len(a) != 3 || a[0].Key != "schutz-verloren" || a[1].Key != "backup" || a[2].Key != "bestandsaufnahme" {
		t.Fatalf("Warnungen: %+v", a)
	}
	if a[1].Topic != hinweise.TopicBackup || a[1].Since == nil || !a[1].Since.Equal(since) || a[2].Since != nil {
		t.Errorf("Thema und Zeit: %+v / %+v", a[1], a[2])
	}
	b, _ := json.Marshal(a[2])
	if strings.Contains(string(b), "seit") || !strings.Contains(string(b), `"thema":"backup"`) {
		t.Errorf("JSON: %s", b)
	}
	// Ohne Hinweise: die Warnungen der Überwachung, ohne so gelassene.
	kept := since
	snap.Alerts.Active = append(snap.Alerts.Active, ueberwachung.Alert{Key: "seite:a.example", Level: "err", Link: "#/domains", Since: since, Accepted: &kept})
	d = &Dienst{Monitor: snapMonitor{snap}}
	a = d.kurzstand().Alerts
	if len(a) != 1 || a[0].Key != "backup" || a[0].Topic != hinweise.TopicBackup {
		t.Fatalf("nur Überwachung: %+v", a)
	}
}
