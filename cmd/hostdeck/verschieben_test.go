package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/verschieben"
)

func TestCheckEnde(t *testing.T) {
	ok := func() verschieben.Ende {
		return verschieben.Ende{Run: "20261206-120000", Projects: []string{"shop"},
			Sites: []verschieben.SiteFile{{Hosts: []string{"shop.example.org", "*.shop.example.org"}, Name: "shop.example.org.caddy", Text: "shop.example.org {\n}\n"}},
			Certs: []verschieben.CertFile{
				{Rel: "certificates/acme/shop.example.org/shop.example.org.crt"},
				{Rel: "certificates/acme/wildcard_.shop.example.org/wildcard_.shop.example.org.key"},
			}}
	}
	e := ok()
	if err := checkEnde(&e); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*verschieben.Ende){
		"Lauf":            func(e *verschieben.Ende) { e.Run = "../x" },
		"Projekt":         func(e *verschieben.Ende) { e.Projects = []string{"a/b"} },
		"ohne Projekte":   func(e *verschieben.Ende) { e.Projects = nil },
		"Seite":           func(e *verschieben.Ende) { e.Sites[0].Name = "../../etc/caddy/Caddyfile" },
		"fremde Domain":   func(e *verschieben.Ende) { e.Certs[0].Rel = "certificates/acme/bank.example/bank.example.crt" },
		"Pfad hinaus":     func(e *verschieben.Ende) { e.Certs[0].Rel = "certificates/acme/shop.example.org/../../../x" },
		"Seite ohne Host": func(e *verschieben.Ende) { e.Sites[0].Hosts = nil },
	}
	for name, f := range bad {
		e := ok()
		f(&e)
		if err := checkEnde(&e); err == nil {
			t.Errorf("%s: angenommen", name)
		}
	}
}

func TestCertFiles(t *testing.T) {
	data := t.TempDir()
	d := filepath.Join(data, "certificates", "acme-v02", "shop.example.org")
	_ = os.MkdirAll(d, 0o700)
	for _, ext := range []string{".crt", ".key", ".json", ".alt"} {
		_ = os.WriteFile(filepath.Join(d, "shop.example.org"+ext), []byte("x"), 0o600)
	}
	got := certFiles(data, "shop.example.org")
	if len(got) != 3 {
		t.Fatalf("%v", got)
	}
	if len(certFiles("", "shop.example.org")) != 0 || len(certFiles(data, "andere.example.org")) != 0 {
		t.Fatal("Zertifikate ohne Datenordner oder für eine andere Domain")
	}
}

func TestSourceRecord(t *testing.T) {
	st := &shiftState{Projects: []string{"a", "b"}, Dirs: []string{"/opt/a"}, Volumes: []string{"a_db"}, Images: []string{"a:1"}, Marked: []string{"a-web-1"}}
	rec := sourceRecord(st)
	if len(rec.Groups) != 2 || !rec.Groups[0].Compose || rec.Groups[0].Paths[0] != "/opt/a" || rec.Groups[0].KeptOff[0] != "a-web-1" || rec.Images[0] != "a:1" {
		t.Fatalf("%+v", rec)
	}
}
