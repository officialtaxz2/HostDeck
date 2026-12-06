package verschieben

import (
	"strings"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/fixture"
	"github.com/officialtaxz2/hostdeck/internal/manifest"
)

func TestManifestNimmtAllesMit(t *testing.T) {
	inv := fixture.Beispiel(t, 1).Run(t)
	m, problems := Manifest(inv, nil, []string{"pensum"})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	p := m.Projects["pensum"]
	if p == nil || p.Decision != "take" || len(m.Projects) != 1 {
		t.Fatalf("Auswahl: %+v", m.Projects)
	}
	for svc, s := range p.Services {
		if s.Image != "image-save" {
			t.Errorf("%s: Image %q, erwartet image-save (das Ziel lädt nichts aus einer Registry)", svc, s.Image)
		}
	}
	if d := p.Data["volume:pensum_pensum_db"]; d == nil || d.Strategy != "dump" {
		t.Errorf("Datenbank: %+v", d)
	}
	for k, d := range p.Data {
		if d.Strategy != "dump" && d.Strategy != "stop-copy" && d.Strategy != "skip" {
			t.Errorf("%s: Strategie %q", k, d.Strategy)
		}
	}
}

func TestManifestBehaeltBewusstAusgelassenes(t *testing.T) {
	inv := fixture.Beispiel(t, 1).Run(t)
	user := manifest.Propose(inv)
	var key string
	for k := range user.Projects["pensum"].Data {
		if k != "volume:pensum_pensum_db" {
			key = k
			break
		}
	}
	if key == "" {
		t.Skip("pensum hat nur die Datenbank")
	}
	user.Projects["pensum"].Data[key] = &manifest.Data{Strategy: "skip", Reason: "Cache"}
	m, problems := Manifest(inv, user, []string{"pensum"})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if d := m.Projects["pensum"].Data[key]; d.Strategy != "skip" || !strings.Contains(d.Reason, "Cache") {
		t.Fatalf("%s: %+v", key, d)
	}
}

func TestManifestUnbekanntesProjekt(t *testing.T) {
	inv := fixture.Beispiel(t, 1).Run(t)
	if _, problems := Manifest(inv, nil, []string{"gibtsnicht"}); len(problems) == 0 {
		t.Fatal("unbekanntes Projekt geht durch")
	}
}

func TestDescribe(t *testing.T) {
	inv := fixture.Beispiel(t, 1).Run(t)
	p := Describe(inv, "pensum")
	if len(p.Problems) > 0 || len(p.Containers) == 0 || p.Dir == "" {
		t.Fatalf("pensum: %+v", p)
	}
	if len(p.DBs) == 0 {
		t.Errorf("pensum ohne Datenbank: %+v", p)
	}
	if w := Describe(inv, "work"); len(w.Problems) == 0 {
		t.Errorf("work (Ordner fehlt) ohne Problem: %+v", w)
	}
	if x := Describe(inv, "gibtsnicht"); len(x.Problems) == 0 {
		t.Error("unbekanntes Projekt ohne Problem")
	}
}

// Ein Panel zieht mit allen Spielservern um; laufen dürfen sie dabei nicht,
// und ihre Ports prüft das Ziel mit, ohne auf sie zu warten.
func TestDescribePanel(t *testing.T) {
	inv := fixture.Beispiel(t, 1).Run(t)
	mc := Describe(inv, "mcserver")
	if mc.Panel == nil || len(mc.Panel.Servers) != 2 || mc.Panel.Root != "/opt/calagopus/wings" {
		t.Fatalf("Panel: %+v", mc.Panel)
	}
	if len(mc.Problems) != 1 || !strings.Contains(mc.Problems[0], "läuft noch: Hallo.") || !strings.Contains(mc.Problems[0], "im Panel") {
		t.Errorf("laufender Spielserver: %q", mc.Problems)
	}
	game := map[string]bool{}
	for _, p := range mc.Ports {
		game[p.Key()] = p.Game
	}
	// tcp/25599: Port aus server.properties des Servers ohne Container.
	if !game["tcp/25567"] || !game["udp/19144"] || !game["tcp/25599"] || game["tcp/2022"] {
		t.Errorf("Ports: %+v", mc.Ports)
	}
	notes := strings.Join(mc.Notes, " ")
	if !strings.Contains(notes, "Panel mit 2 Spielservern:") || strings.Contains(notes, "kennt HostDeck die Ports nicht") {
		t.Errorf("Hinweise: %q", mc.Notes)
	}
	if strings.Contains(notes, "calagopus-web hat Zugriff auf Docker") {
		t.Errorf("Wings braucht Docker; kein Hinweis nötig: %q", mc.Notes)
	}
	// Ohne Port in den Dateien: Hinweis, im Panel nachzusehen.
	for i := range inv.Managed {
		inv.Managed[i].Port = 0
	}
	if mc := Describe(inv, "mcserver"); !strings.Contains(strings.Join(mc.Notes, " "), "Für Alt kennt HostDeck die Ports nicht") {
		t.Errorf("Hinweise ohne Port: %q", mc.Notes)
	}
	// Im Panel gestoppt: Der Umzug geht.
	for i := range inv.Managed {
		inv.Managed[i].Running = false
	}
	if mc := Describe(inv, "mcserver"); len(mc.Problems) > 0 {
		t.Errorf("alles gestoppt, trotzdem: %q", mc.Problems)
	}
}

func TestGameServerTitle(t *testing.T) {
	for _, c := range []struct {
		g    GameServer
		want string
	}{
		{GameServer{Name: "0f3a9c1e-1111", Label: "„Survival“, Welt welt"}, "Survival"},
		{GameServer{Name: "0f3a9c1e-1111", Label: "Welt kreativ"}, "Welt kreativ"},
		{GameServer{Name: "0f3a9c1e-1111"}, "Spielserver 0f3a9c1e"},
		{GameServer{Name: "0f3a9c1e-1111", Display: "Spielserver 0f3a9c1e-1111"}, "Spielserver 0f3a9c1e-1111"},
	} {
		if got := c.g.Title(); got != c.want {
			t.Errorf("%+v: %q", c.g, got)
		}
	}
}

func TestPortSpecific(t *testing.T) {
	for ip, want := range map[string]bool{"": false, "0.0.0.0": false, "::": false, "127.0.0.1": false, "::1": false, "203.0.113.5": true, "2001:db8::5": true} {
		if (Port{IP: ip}).Specific() != want {
			t.Errorf("%q: %v", ip, !want)
		}
	}
}

func TestCertRelUndSiteName(t *testing.T) {
	ok := []string{
		"certificates/acme-v02.api.letsencrypt.org-directory/shop.example.net/shop.example.net.crt",
		"certificates/acme-v02.api.letsencrypt.org-directory/shop.example.net/shop.example.net.key",
		"certificates/x/shop.example.net/shop.example.net.json",
	}
	for _, r := range ok {
		if !CertRel(r, "shop.example.net") {
			t.Errorf("abgelehnt: %s", r)
		}
	}
	bad := []string{
		"certificates/x/andere.example.net/andere.example.net.crt",
		"certificates/../shop.example.net/shop.example.net.crt",
		"certificates/x/shop.example.net/../../../etc/passwd",
		"acme/x/shop.example.net/shop.example.net.crt",
		"certificates/.x/shop.example.net/shop.example.net.crt",
		"certificates/x/shop.example.net/shop.example.net.pem",
		"certificates/x/y/shop.example.net/shop.example.net.crt",
	}
	for _, r := range bad {
		if CertRel(r, "shop.example.net") {
			t.Errorf("durchgelassen: %s", r)
		}
	}
	for n, want := range map[string]bool{"shop.example.net.caddy": true, "../x.caddy": false, ".x.caddy": false, "x.conf": false, "a/b.caddy": false} {
		if SiteName(n) != want {
			t.Errorf("SiteName(%q) = %v", n, !want)
		}
	}
}

func TestPortKey(t *testing.T) {
	if k := (Port{Proto: "udp", Port: 27015}).Key(); k != "udp/27015" {
		t.Fatal(k)
	}
}
