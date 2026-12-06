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
	if mc := Describe(inv, "mcserver"); !strings.Contains(strings.Join(mc.Problems, " "), "Panel") {
		t.Errorf("Panel ohne Hinweis: %+v", mc.Problems)
	}
	if x := Describe(inv, "gibtsnicht"); len(x.Problems) == 0 {
		t.Error("unbekanntes Projekt ohne Problem")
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
