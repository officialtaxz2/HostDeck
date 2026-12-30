//go:build unix

package pruefung

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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

var ctx = context.Background()

func keys(fs []Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Key)
	}
	return strings.Join(out, " ")
}

// ---------- Attrappen ----------

type fakeDocker struct {
	list    []dockerapi.OpsContainer
	inspect map[string]dockerapi.Container
	policy  map[string]string
	fail    string
}

func (f *fakeDocker) List(context.Context) ([]dockerapi.OpsContainer, error) { return f.list, nil }
func (f *fakeDocker) Inspect(_ context.Context, id string) (dockerapi.Container, error) {
	return f.inspect[id], nil
}
func (f *fakeDocker) SetRestartPolicy(_ context.Context, id, p string) error {
	if id == f.fail {
		return errors.New("Docker sagt nein")
	}
	if f.policy == nil {
		f.policy = map[string]string{}
	}
	f.policy[id] = p
	return nil
}

type fakeProjects struct {
	dirs    map[string]string
	compose []aktualisieren.ProjectProblem
	git     []aktualisieren.GitProblem
	files   []aktualisieren.TrackedFile
	err     error
}

func (f *fakeProjects) ComposeProblems(context.Context) ([]aktualisieren.ProjectProblem, error) {
	return f.compose, f.err
}
func (f *fakeProjects) GitProblems() []aktualisieren.GitProblem { return f.git }
func (f *fakeProjects) Tracked(_ context.Context, dir string) (string, []aktualisieren.TrackedFile, error) {
	return dir, f.files, nil
}
func (f *fakeProjects) Dirs(context.Context) (map[string]string, error) { return f.dirs, nil }

func newService(t *testing.T) *Service {
	t.Helper()
	return &Service{File: filepath.Join(t.TempDir(), "p.json"), Version: "1", AptDir: filepath.Join(t.TempDir(), "fehlt"), Settle: time.Millisecond}
}

func run(t *testing.T, s *Service) Overview {
	t.Helper()
	if err := s.CheckNow(ctx); err != nil {
		t.Fatal(err)
	}
	return s.Overview()
}

// ---------- Caddy ----------

// fakeCaddy spielt caddy adapt, systemctl reload und die Admin-API.
type fakeCaddy struct {
	mu      sync.Mutex
	config  string // Pfad des „Caddyfile“; sein Inhalt ist hier schon JSON
	running string
	loads   int
	broken  bool // Neuladen geht nicht
	srv     *httptest.Server
}

func newCaddy(t *testing.T, disk, running string) (*fakeCaddy, func(context.Context) (*caddy.Caddy, error)) {
	t.Helper()
	f := &fakeCaddy{config: filepath.Join(t.TempDir(), "Caddyfile")}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/load" {
			b, _ := io.ReadAll(r.Body)
			f.running = string(b)
			f.loads++
			return
		}
		_, _ = io.WriteString(w, f.running)
	}))
	t.Cleanup(f.srv.Close)
	f.running = f.conf(running)
	f.write(t, f.conf(disk))
	c := &caddy.Caddy{Bin: "caddy", Config: f.config, Service: caddy.Unit, TempDir: t.TempDir(), Run: func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		b, err := os.ReadFile(f.config)
		if err != nil {
			return nil, err
		}
		if name == "systemctl" {
			if f.broken {
				return []byte("ging nicht"), errors.New("exit 1")
			}
			f.running = string(b)
			return nil, nil
		}
		if !json.Valid(b) {
			return []byte("Error: Caddyfile:3: unrecognized directive: revers_proxy"), errors.New("exit 1")
		}
		return b, nil
	}}
	return f, func(context.Context) (*caddy.Caddy, error) { return c, nil }
}

func (f *fakeCaddy) write(t *testing.T, s string) {
	t.Helper()
	if err := os.WriteFile(f.config, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// conf baut eine Konfiguration mit den Hosts (durch Leerzeichen getrennt).
func (f *fakeCaddy) conf(hosts string) string {
	var routes []string
	for _, h := range strings.Fields(hosts) {
		routes = append(routes, `{"match":[{"host":["`+h+`"]}],"handle":[{"handler":"static_response"}]}`)
	}
	return `{"admin":{"listen":"` + f.srv.Listener.Addr().String() + `"},"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[` + strings.Join(routes, ",") + `]}}}}}`
}

func okProbe(context.Context, string) caddy.Answer { return caddy.Answer{Status: 200} }

func TestCaddyGeaendertAberNichtGeladen(t *testing.T) {
	s := newService(t)
	f, find := newCaddy(t, "a.de neu.de", "a.de alt.de")
	s.Caddy, s.Probe = find, okProbe
	ov := run(t, s)
	if keys(ov.Findings) != RuleLoaded {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	x := ov.Findings[0]
	if !strings.Contains(x.Text, "neu.de") || !strings.Contains(x.Text, "alt.de") || x.Fix == "" || x.Topic != hinweise.TopicDomains {
		t.Fatalf("Befund: %+v", x)
	}
	p, err := s.Plan(ctx, RuleLoaded)
	if err != nil || p.Problem != "" || len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "alt.de") {
		t.Fatalf("Vorschau: %+v %v", p, err)
	}
	// Ohne die passende Vorschau passiert nichts.
	if _, err := s.Apply(ctx, RuleLoaded, "falsch"); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, RuleLoaded, p.Stand); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.running, "neu.de") || len(s.Overview().Findings) != 0 {
		t.Fatalf("nicht geladen: %s", f.running)
	}
	if ov := run(t, s); len(ov.Findings) != 0 {
		t.Fatalf("danach noch: %s", keys(ov.Findings))
	}
}

func TestCaddyNeuLadenGehtZurueck(t *testing.T) {
	s := newService(t)
	f, find := newCaddy(t, "a.de b.de", "a.de")
	s.Caddy = find
	before := f.running
	// Nach dem Neuladen antwortet a.de nicht mehr.
	s.Probe = func(context.Context, string) caddy.Answer {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.running != before {
			return caddy.Answer{Status: 502}
		}
		return caddy.Answer{Status: 200}
	}
	run(t, s)
	c, _ := find(ctx)
	d, err := c.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := &caddy.Applier{Caddy: c, Probe: s.Probe}
	var undone *caddy.ErrUndone
	if err := a.LoadDisk(ctx, d); !errors.As(err, &undone) || !strings.Contains(err.Error(), "a.de") {
		t.Fatalf("Fehler: %v", err)
	}
	if f.running != before || f.loads != 1 {
		t.Fatalf("nicht zurück (%d): %s", f.loads, f.running)
	}
	// Lädt Caddy die Datei gar nicht, bleibt alles, wie es ist.
	f.broken = true
	if err := a.LoadDisk(ctx, d); !errors.As(err, &undone) || f.running != before {
		t.Fatalf("Fehler: %v", err)
	}
}

func TestCaddyfileKaputt(t *testing.T) {
	s := newService(t)
	f, find := newCaddy(t, "a.de", "a.de")
	s.Caddy = find
	f.write(t, "a.de {\n\n revers_proxy x\n}\n")
	ov := run(t, s)
	if keys(ov.Findings) != RuleCaddyfile || ov.Findings[0].Level != hinweise.Err || ov.Findings[0].Fix != "" {
		t.Fatalf("Befunde: %+v", ov.Findings)
	}
	if _, err := s.Plan(ctx, RuleCaddyfile); !errors.Is(err, ErrNoFix) {
		t.Fatal(err)
	}
	// Mit Variablen der Umgebung weiß HostDeck es nicht sicher.
	f.write(t, "{$SEITE} {\n revers_proxy x\n}\n")
	ov = run(t, s)
	if len(ov.Findings) != 0 || ov.Checks[0].Skipped != envNote {
		t.Fatalf("mit {$…}: %+v %+v", ov.Findings, ov.Checks[0])
	}
}

// Ändert ein anderer Lauf gerade Caddy, darf die Prüfung den Zwischenstand
// nicht melden.
func TestCaddyWaehrendEinesLaufs(t *testing.T) {
	s := newService(t)
	f, find := newCaddy(t, "a.de b.de", "a.de")
	s.Caddy = find
	n := 0
	s.Busy = func() string {
		n++
		if n < 4 {
			return "Domain anlegen"
		}
		if n == 4 {
			f.mu.Lock()
			f.running = f.conf("a.de b.de")
			f.mu.Unlock()
		}
		return ""
	}
	if ov := run(t, s); len(ov.Findings) != 0 {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
}

// ---------- DNS und Ziele ----------

func site(host string, ups ...string) domains.Site {
	return domains.Site{Hosts: []string{host}, Kind: domains.KindOwn, Upstreams: ups}
}

func answer(recs ...string) dnscheck.Answer {
	a := dnscheck.Answer{Missing: len(recs) == 0}
	for _, r := range recs {
		ip, typ := net.ParseIP(r), "AAAA"
		if ip.To4() != nil {
			typ = "A"
		}
		a.Records = append(a.Records, dnscheck.Record{Type: typ, IP: ip})
	}
	return a
}

func dnsService(t *testing.T, local []string, dns map[string]dnscheck.Answer) *Service {
	s := newService(t)
	s.Local = func() (out []net.IP) {
		for _, l := range local {
			out = append(out, net.ParseIP(l))
		}
		return out
	}
	s.Lookup = func(_ context.Context, h string) dnscheck.Answer { return dns[h] }
	s.Sites = func(context.Context) ([]domains.Site, bool, error) {
		var out []domains.Site
		for _, h := range sortedKeys(dns) {
			out = append(out, site(h))
		}
		return out, false, nil
	}
	return s
}

func TestDNS(t *testing.T) {
	const here, here6 = "203.0.113.10", "2001:db8::10"
	s := dnsService(t, []string{here, here6, "172.17.0.1", "fd00::1"}, map[string]dnscheck.Answer{
		"a-gut.de":      answer(here, here6),
		"b-weg.de":      answer("198.51.100.7"),
		"c-ohne.de":     answer(),
		"d-sechs.de":    answer(here, "2001:db8::99"),
		"e-wolke.de":    answer("104.16.1.1", "2606:4700::1"),
		"f-stumm.de":    {Err: "keine Antwort"},
		"g-intern.lan":  answer("10.0.0.1"),
		"h-privat.de":   answer("192.168.0.4"),
		"*.i-platz.de":  answer("198.51.100.7"),
		"j-mehrere.de":  answer("198.51.100.7", here),
		"203.0.113.200": answer("198.51.100.7"),
	})
	ov := run(t, s)
	if got, want := keys(ov.Findings), "dns:b-weg.de dns:c-ohne.de dns:d-sechs.de"; got != want {
		t.Fatalf("Befunde: %s\nerwartet: %s", got, want)
	}
	if x := ov.Findings[0]; !strings.Contains(x.Steps[0].Text, here) || !strings.Contains(x.Text, "198.51.100.7") {
		t.Fatalf("%+v", x)
	}
	// Eine Probe-Kopie bekommt absichtlich keinen Besuch.
	s.Away = func() bool { return true }
	if ov := run(t, s); len(ov.Findings) != 0 || len(s.Hints()) != 0 {
		t.Fatalf("Probe-Kopie: %s", keys(ov.Findings))
	}
}

func TestDNSHinterNAT(t *testing.T) {
	s := dnsService(t, []string{"10.0.0.4"}, map[string]dnscheck.Answer{
		"a.de": answer("203.0.113.10"), "b.de": answer("203.0.113.10"), "c.de": answer("198.51.100.7"),
	})
	if ov := run(t, s); keys(ov.Findings) != "dns:c.de" {
		t.Fatalf("Mehrheit: %s", keys(ov.Findings))
	}
	// Was ins eigene Netz zeigt (VPN), stimmt nicht mit ab: Sonst gälte die
	// eine öffentliche Domain als falsch.
	s = dnsService(t, []string{"10.0.0.4"}, map[string]dnscheck.Answer{
		"nas.de": answer("10.0.0.4"), "foto.de": answer("10.0.0.4"), "wiki.de": answer("10.0.0.4"), "a.de": answer("203.0.113.10"),
	})
	if ov := run(t, s); len(ov.Findings) != 0 {
		t.Fatalf("mit VPN-Domains: %s", keys(ov.Findings))
	}
	// Ohne Mehrheit weiß HostDeck es nicht und meldet nichts Falsches.
	s = dnsService(t, []string{"10.0.0.4"}, map[string]dnscheck.Answer{"a.de": answer("203.0.113.10"), "c.de": answer("198.51.100.7")})
	if ov := run(t, s); len(ov.Findings) != 0 || !strings.Contains(ov.Checks[2].Skipped, "NAT") {
		t.Fatalf("ohne Mehrheit: %s %+v", keys(ov.Findings), ov.Checks[2])
	}
}

// Geht das DNS gerade gar nicht, bleibt der letzte Stand stehen, samt
// „bewusst so lassen“.
func TestFehlerBehaeltDenStand(t *testing.T) {
	dns := map[string]dnscheck.Answer{"b.de": answer("198.51.100.7")}
	s := dnsService(t, []string{"203.0.113.10"}, dns)
	run(t, s)
	if _, err := s.Keep("dns:b.de", true); err != nil {
		t.Fatal(err)
	}
	if len(s.Hints()) != 0 {
		t.Fatal("bewusst Gelassenes zählt noch")
	}
	dns["b.de"] = dnscheck.Answer{Err: "Zeit um"}
	ov := run(t, s)
	if keys(ov.Findings) != "dns:b.de" || ov.Findings[0].Kept == nil || !strings.Contains(ov.Checks[2].Skipped, "ging gerade nicht") {
		t.Fatalf("%+v %+v", ov.Findings, ov.Checks[2])
	}
	// Behoben, dann neu aufgetreten: Es meldet sich wieder.
	dns["b.de"] = answer("203.0.113.10")
	run(t, s)
	dns["b.de"] = answer("198.51.100.7")
	if ov := run(t, s); len(ov.Findings) != 1 || ov.Findings[0].Kept != nil || len(s.Hints()) != 1 {
		t.Fatalf("%+v", ov.Findings)
	}
}

func opsContainer(t *testing.T, js string) dockerapi.OpsContainer {
	t.Helper()
	var c dockerapi.OpsContainer
	if err := json.Unmarshal([]byte(js), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestZiele(t *testing.T) {
	s := newService(t)
	s.Docker = &fakeDocker{list: []dockerapi.OpsContainer{
		opsContainer(t, `{"Id":"1","Names":["/web"],"Ports":[{"IP":"127.0.0.1","PrivatePort":3000,"PublicPort":8080,"Type":"tcp"}],"NetworkSettings":{"Networks":{"n":{"IPAddress":"172.18.0.3"}}}}`),
		opsContainer(t, `{"Id":"2","Names":["/fest"],"NetworkSettings":{"Networks":{"n":{"IPAddress":"172.18.0.9","IPAMConfig":{"IPv4Address":"172.18.0.9"}}}}}`),
		opsContainer(t, `{"Id":"3","Names":["/ohne"],"NetworkSettings":{"Networks":{"n":{"IPAddress":"172.18.0.4","IPAMConfig":{}}}}}`),
	}}
	off := site("aus.de", "172.18.0.3:3000")
	off.Kind = domains.KindOff
	s.Sites = func(context.Context) ([]domains.Site, bool, error) {
		return []domains.Site{site("a.de", "172.18.0.3:3000"), site("b.de", "127.0.0.1:8080"), site("c.de", "172.18.0.9:80"), site("d.de", "http://172.18.0.4"), off}, false, nil
	}
	ov := run(t, s)
	if keys(ov.Findings) != "ziel:a.de ziel:d.de" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	if !strings.Contains(ov.Findings[0].Steps[0].Text, "127.0.0.1:8080") || !strings.Contains(ov.Findings[1].Steps[0].Cmd, "127.0.0.1:80:80") {
		t.Fatalf("%+v", ov.Findings)
	}
}

// ---------- Projekte ----------

func restartService(t *testing.T) (*Service, *fakeDocker) {
	old, fresh := time.Now().Add(-48*time.Hour), time.Now().Add(-time.Minute)
	cs := []betrieb.Container{
		{Name: "shop-web", Project: "shop", Service: "web", RestartPolicy: "no", Running: true, Since: &old},
		{Name: "shop-db", Project: "shop", Service: "db", RestartPolicy: "on-failure", Running: true, Since: &old},
		{Name: "shop-ok", Project: "shop", Service: "ok", RestartPolicy: "always", Running: true, Since: &old},
		{Name: "neu", RestartPolicy: "no", Running: true, Since: &fresh},
		{Name: "spiel", RestartPolicy: "no", Running: true, Since: &old, ManagedBy: "panel"},
		{Name: "aus", RestartPolicy: "no", Since: &old},
		{Name: "wegwerf", RestartPolicy: "no", Running: true, Since: &old},
		{Name: "einmal", RestartPolicy: "no", Running: true, Since: &old},
		{Name: "cron-web", Project: "cron", RestartPolicy: "no", Running: true, Since: &old},
		{Name: "allein", RestartPolicy: "", Running: true, Since: &old},
	}
	d := &fakeDocker{inspect: map[string]dockerapi.Container{"id-wegwerf": {HostConfig: dockerapi.HostConfig{AutoRemove: true}}}}
	for _, c := range cs {
		o := dockerapi.OpsContainer{ID: "id-" + c.Name, Names: []string{"/" + c.Name}}
		if c.Name == "einmal" {
			o.Labels = map[string]string{labelOneoff: "True"}
		}
		d.list = append(d.list, o)
	}
	s := newService(t)
	s.Docker = d
	s.States = func(context.Context) (betrieb.Snapshot, error) { return betrieb.Snapshot{Containers: cs}, nil }
	s.Inventory = func() *inventory.Inventory {
		return &inventory.Inventory{
			Projects: []inventory.Project{{Name: "cron", WorkingDir: "/opt/cron"}, {Name: "shop", WorkingDir: "/opt/shop"}},
			Tasks: []inventory.Task{
				{Kind: "cron", Schedule: "@reboot", Enabled: true, Command: "cd /opt/cron && docker compose up -d"},
				{Kind: "cron", Schedule: "0 3 * * *", Enabled: true, Command: "cd /opt/shop && docker compose exec db dump"},
			},
		}
	}
	return s, d
}

func TestNeustartRegel(t *testing.T) {
	s, d := restartService(t)
	ov := run(t, s)
	if keys(ov.Findings) != "neustart:allein neustart:shop" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	if h := s.Hints(); len(h) != 1 || h[0].Title != "2 Projekte bleiben nach einem Server-Neustart aus" || h[0].Go != "Beheben" || h[0].Topic != hinweise.TopicProjects {
		t.Fatalf("Hinweis: %+v", h)
	}
	p, err := s.Plan(ctx, "neustart:shop")
	if err != nil || len(p.What) != 2 || len(p.Notes) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.Apply(ctx, "neustart:shop", p.Stand); err != nil {
		t.Fatal(err)
	}
	if d.policy["id-shop-web"] != goodPolicy || d.policy["id-shop-db"] != goodPolicy || len(d.policy) != 2 {
		t.Fatalf("Regeln: %v", d.policy)
	}
	ov = s.Overview()
	if keys(ov.Findings) != "neustart:allein" || len(ov.Done) != 1 {
		t.Fatalf("%+v", ov)
	}
	// Zurück auf genau die alten Regeln.
	u, err := s.Plan(ctx, ov.Done[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, ov.Done[0].Key, u.Stand); err != nil {
		t.Fatal(err)
	}
	if d.policy["id-shop-web"] != "no" || d.policy["id-shop-db"] != "on-failure" || len(s.Overview().Done) != 0 {
		t.Fatalf("Regeln: %v", d.policy)
	}
}

// Geht nur ein Teil, meldet HostDeck den Fehler, und der andere Teil bleibt
// zurücknehmbar.
func TestNeustartRegelNurZumTeil(t *testing.T) {
	s, d := restartService(t)
	run(t, s)
	d.fail = "id-shop-db"
	p, _ := s.Plan(ctx, "neustart:shop")
	if _, err := s.Apply(ctx, "neustart:shop", p.Stand); err == nil || !strings.Contains(err.Error(), "shop-db") {
		t.Fatalf("Fehler: %v", err)
	}
	ov := s.Overview()
	if keys(ov.Findings) != "neustart:allein neustart:shop" || len(ov.Done) != 1 {
		t.Fatalf("%+v", ov)
	}
}

func TestComposeUndGit(t *testing.T) {
	s := newService(t)
	s.Projects = &fakeProjects{
		dirs:    map[string]string{"a": "/opt/a"},
		compose: []aktualisieren.ProjectProblem{{Project: "a", Dir: "/opt/a's", Missing: "/opt/a's/compose.yml"}, {Project: "b", Dir: "/opt/b", Why: "Der Fehler steht in Zeile 4."}},
		git:     []aktualisieren.GitProblem{{Project: "a", Why: "Permission denied (publickey)"}, {Project: "laeuft-nicht", Why: "x"}},
	}
	ov := run(t, s)
	if keys(ov.Findings) != "compose:a compose:b git:a" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	if !strings.Contains(ov.Findings[1].Text, "Zeile 4") {
		t.Fatalf("%+v", ov.Findings[1])
	}
}

func TestDatenbanken(t *testing.T) {
	inv := &inventory.Inventory{
		Projects: []inventory.Project{{Key: "project:p", Name: "p", WorkingDir: "/opt/p"}},
		Volumes:  []inventory.Volume{{Key: "volume:x", Name: "abc", Anonymous: true}, {Key: "volume:gut", Name: "gut"}},
		Containers: []inventory.Container{
			{Key: "1", Name: "p-db", Project: "project:p", Service: "db", Running: true, DB: &inventory.DB{Engine: "postgres", DataKey: "volume:x"}, Mounts: []inventory.Mount{{Destination: "/var/lib/postgresql/data", DataKey: "volume:x"}}},
			{Key: "2", Name: "gut", Running: true, DB: &inventory.DB{Engine: "postgres", DataKey: "volume:gut"}},
			{Key: "3", Name: "cache", Running: true, DB: &inventory.DB{Engine: "redis", DataKey: "volume:x"}},
			{Key: "4", Name: "innen", Running: true, DB: &inventory.DB{Engine: "mariadb"}},
			{Key: "5", Name: "aus", DB: &inventory.DB{Engine: "postgres", DataKey: "volume:x"}},
		},
		Findings: []inventory.Finding{{Level: inventory.LevelWarn, Code: "db-ohne-volume", Subject: "4"}},
	}
	s := newService(t)
	s.Inventory = func() *inventory.Inventory { return inv }
	ov := run(t, s)
	if keys(ov.Findings) != "datenbank:p-db datenbank:innen" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	if x := ov.Findings[0]; len(x.Steps) != 4 || !strings.Contains(x.Steps[1].Cmd, "-v abc:/von:ro") || !strings.Contains(x.Steps[2].Cmd, "/var/lib/postgresql/data") {
		t.Fatalf("%+v", x)
	}
}

func TestRechte(t *testing.T) {
	dir := t.TempDir()
	mk := func(p string, mode os.FileMode) string {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	conf := mk(".git/config", 0o644)
	page := mk("html/index.html", 0o600)
	script := mk("start.sh", 0o700)
	good := mk("gut.txt", 0o644)
	secret := mk("api-token.txt", 0o600)
	mk("private/x.txt", 0o644)
	outside := filepath.Join(t.TempDir(), "geheim")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "verweis")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := newService(t)
	pr := &fakeProjects{dirs: map[string]string{"p": dir, "q": dir}}
	for _, f := range []string{"html/index.html", "start.sh", "gut.txt", "api-token.txt", "private/x.txt", "verweis", "weg.txt"} {
		pr.files = append(pr.files, aktualisieren.TrackedFile{Path: f})
	}
	s.Projects = pr
	mode := func(p string) os.FileMode {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	ov := run(t, s)
	if keys(ov.Findings) != "rechte:p" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	p, err := s.Plan(ctx, "rechte:p")
	if err != nil || strings.Join(p.What, " ") != "private html/index.html start.sh" || len(p.Notes) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := s.Apply(ctx, "rechte:p", p.Stand); err != nil {
		t.Fatal(err)
	}
	if mode(page) != 0o644 || mode(script) != 0o755 || mode(filepath.Join(dir, "private")) != 0o755 || mode(secret) != 0o600 || mode(outside) != 0o600 || mode(good) != 0o644 {
		t.Fatal("Rechte falsch gesetzt")
	}
	if ov := run(t, s); len(ov.Findings) != 0 {
		t.Fatalf("danach noch: %s", keys(ov.Findings))
	}
	// Was sich seitdem geändert hat, lässt das Zurücknehmen in Ruhe.
	if err := os.Chmod(script, 0o750); err != nil {
		t.Fatal(err)
	}
	key := s.Overview().Done[0].Key
	u, err := s.Plan(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := s.Apply(ctx, key, u.Stand); err != nil || !strings.Contains(msg, "2 von 3") {
		t.Fatalf("%s %v", msg, err)
	}
	if mode(page) != 0o600 || mode(script) != 0o750 {
		t.Fatal("nicht zurück")
	}
	// Ganz für sich geklont: Absicht.
	if err := os.Chmod(conf, 0o600); err != nil {
		t.Fatal(err)
	}
	if ov := run(t, s); len(ov.Findings) != 0 {
		t.Fatalf("privater Klon: %s", keys(ov.Findings))
	}
}

// Tauscht jemand die Datei zwischen Vorschau und Knopf gegen eine
// Verknüpfung, fasst HostDeck das Ziel nicht an.
func TestRechteOhneVerknuepfung(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "schatten")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(dir, "h")); err != nil {
		t.Fatal(err)
	}
	done, err := setModes(dir, []locked{{"a", 0o600, 0o644}, {"d/schatten", 0o600, 0o644}, {"h", 0o600, 0o644}, {"../x", 0o600, 0o644}}, false)
	if err == nil || len(done) != 0 {
		t.Fatalf("%v %v", done, err)
	}
	if fi, _ := os.Stat(outside); fi.Mode().Perm() != 0o600 {
		t.Fatal("Datei außerhalb geändert")
	}
}

// ---------- Server ----------

func TestAutostart(t *testing.T) {
	state := map[string]string{"caddy.service": "disabled", "docker.service": "disabled", "docker.socket": "enabled"}
	var calls []string
	s := newService(t)
	s.Run = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "is-enabled":
			if v := state[args[1]]; v != "enabled" {
				return []byte(v + "\n"), errors.New("exit 1")
			}
			return []byte("enabled\n"), nil
		case "is-active":
			return []byte("active\n"), nil
		}
		calls = append(calls, strings.Join(args, " "))
		state[args[1]] = args[0] + "d"
		return nil, nil
	}
	ov := run(t, s)
	if keys(ov.Findings) != "autostart:caddy.service" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	p, err := s.Plan(ctx, "autostart:caddy.service")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, "autostart:caddy.service", p.Stand); err != nil {
		t.Fatal(err)
	}
	key := s.Overview().Done[0].Key
	p, _ = s.Plan(ctx, key)
	if _, err := s.Apply(ctx, key, p.Stand); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ", ") != "enable caddy.service, disable caddy.service" {
		t.Fatalf("Aufrufe: %v", calls)
	}
}

func TestAptSources(t *testing.T) {
	list := "# deb https://aus.example x main\ndeb [arch=amd64 signed-by=/k.gpg] https://d.example/linux/debian sid stable # Docker\ndeb-src http://f.example/repo ./\ndeb cdrom:[x]/ y z\n"
	got := aptSources("a.list", []byte(list))
	want := []aptSource{{"https://d.example/linux/debian", "sid"}, {"http://f.example/repo", "./"}, {}}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("%+v", got)
	}
	if u := got[1].release()[0]; u != "http://f.example/repo/InRelease" {
		t.Fatal(u)
	}
	src := "Types: deb\nURIs: https://a.example/x\nSuites: eins\n zwei\nSigned-By:\n -----BEGIN\n .\n\nEnabled: no\nURIs: https://aus.example\nSuites: x\n"
	got = aptSources("a.sources", []byte(src))
	if len(got) != 2 || got[0].suite != "eins" || got[1].suite != "zwei" {
		t.Fatalf("%+v", got)
	}
}

func TestPaketquelle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/dists/gut/"), strings.HasPrefix(r.URL.Path, "/dists/alt/") && strings.HasSuffix(r.URL.Path, "/Release"):
		case strings.HasPrefix(r.URL.Path, "/dists/zu/"):
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := newService(t)
	s.AptDir = t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(s.AptDir, name)
		if err := os.WriteFile(p, []byte(strings.ReplaceAll(body, "URL", srv.URL)), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dead := write("docker.list", "deb [arch=amd64] URL sid stable\n")
	write("beides.list", "deb URL gut main\ndeb URL weg main\n")
	write("gut.list", "deb URL gut main\ndeb URL alt main\ndeb URL zu main\n")
	write("tot.sources", "Types: deb\nURIs: http://127.0.0.1:1/\nSuites: x\n")
	write("alt.list.save", "deb URL sid stable\n")
	ov := run(t, s)
	if keys(ov.Findings) != "paketquelle:beides.list paketquelle:docker.list" {
		t.Fatalf("Befunde: %s", keys(ov.Findings))
	}
	if ov.Findings[0].Fix != "" || ov.Findings[1].Fix == "" {
		t.Fatalf("%+v", ov.Findings)
	}
	p, err := s.Plan(ctx, "paketquelle:docker.list")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, "paketquelle:docker.list", p.Stand); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead + ".disabled"); err != nil {
		t.Fatal(err)
	}
	key := s.Overview().Done[0].Key
	p, _ = s.Plan(ctx, key)
	if _, err := s.Apply(ctx, key, p.Stand); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dead); err != nil || !bytes.Contains(b, []byte("sid")) {
		t.Fatal("Quelle nicht zurück", err)
	}
}

// ---------- Ablauf ----------

func TestSpeichernUndLaden(t *testing.T) {
	s, _ := restartService(t)
	run(t, s)
	if _, err := s.Keep("neustart:shop", true); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(s.File); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatal("Bericht:", err)
	}
	n := &Service{File: s.File}
	ov := n.Overview()
	if len(ov.Findings) != 2 || ov.Findings[1].Kept == nil || ov.At == nil || len(ov.Checks) != len(rules) {
		t.Fatalf("%+v", ov)
	}
	if _, err := n.Keep("gibt-es-nicht", true); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if h := n.Hints(); len(h) != 1 || h[0].Title != "allein bleibt nach einem Server-Neustart aus" {
		t.Fatalf("%+v", h)
	}
}

func TestLoop(t *testing.T) {
	s := newService(t)
	s.First, s.Quiet = time.Millisecond, time.Millisecond
	n := make(chan struct{}, 10)
	s.Changed = func() { n <- struct{}{} }
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Loop(c); close(done) }()
	wait := func() {
		t.Helper()
		select {
		case <-n:
		case <-time.After(5 * time.Second):
			t.Fatal("keine Prüfung")
		}
	}
	wait() // nach dem Start: noch kein Bericht
	s.Kick()
	wait()
	cancel()
	<-done
	// Frischer Bericht derselben Version: beim Start nicht noch einmal.
	c, cancel = context.WithCancel(ctx)
	done = make(chan struct{})
	go func() { s.Loop(c); close(done) }()
	select {
	case <-n:
		t.Fatal("unnötige Prüfung")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-done
}

// Jede Regel mit mehreren möglichen Befunden hat einen Titel dafür.
func TestRegelnVollstaendig(t *testing.T) {
	for _, r := range rules {
		if r.many == "" && r.id != RuleCaddyfile && r.id != RuleLoaded {
			t.Errorf("%s: kein Titel für mehrere", r.id)
		}
		if r.many != "" && strings.Count(r.many, "%d") != 1 {
			t.Errorf("%s: %q", r.id, r.many)
		}
	}
}

// Das Ganze mit echtem Git: verwaltete Dateien, Rechte aus umask 077.
func TestRechteMitGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("kein git")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "ä b.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fremd.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "ä b.txt")
	if err := os.Chmod(filepath.Join(dir, ".git/config"), 0o644); err != nil {
		t.Fatal(err)
	}
	u := &aktualisieren.Updater{CLI: aktualisieren.Exec{}}
	top, files, err := u.Tracked(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := scanLocked(top, files)
	if err != nil || len(out) != 1 || out[0].Path != "ä b.txt" {
		t.Fatalf("%+v %v", out, err)
	}
}
