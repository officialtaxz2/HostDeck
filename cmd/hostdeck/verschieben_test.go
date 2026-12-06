package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/inventory"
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
	e.Managed = []string{"0f3a9c1e-3333-4a6b-9c1d-000000000003"}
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
		"Spielserver":     func(e *verschieben.Ende) { e.Managed = []string{"--rm"} },
		"Spielserver /":   func(e *verschieben.Ende) { e.Managed = []string{"a/b"} },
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
	st := &shiftState{Projects: []string{"a", "b"}, Dirs: []string{"/opt/a"}, Volumes: []string{"a_db"}, Images: []string{"a:1"}, Marked: []string{"a-web-1"}, Managed: []string{"0f3a"}}
	rec := sourceRecord(st)
	if len(rec.Groups) != 2 || !rec.Groups[0].Compose || rec.Groups[0].Paths[0] != "/opt/a" || rec.Groups[0].KeptOff[0] != "a-web-1" || rec.Images[0] != "a:1" || rec.Managed[0] != "0f3a" {
		t.Fatalf("%+v", rec)
	}
}

// Nach einem Neustart des Dienstes räumt der Server nur Umzüge auf, die
// mitten in einem Schritt standen.
func TestUnfinished(t *testing.T) {
	s := &projectShifter{Data: t.TempDir()}
	states := []shiftState{
		{ID: "20261206-120000-aaaaaa", Role: "quelle", Stage: srcPacking},
		{ID: "20261206-120000-bbbbbb", Role: "quelle", Stage: srcReleased},
		{ID: "20261206-120000-cccccc", Role: "ziel", Stage: dstReceiving},
		{ID: "20261206-120000-dddddd", Role: "ziel", Stage: dstConfirmed},
		{ID: "20261206-120000-eeeeee", Role: "quelle", Stage: srcResumed},
	}
	for i := range states {
		if err := os.MkdirAll(s.dir(states[i].ID), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.save(&states[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(s.Data, shiftDirName, "kein-umzug"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := s.Unfinished()
	want := []string{"20261206-120000-aaaaaa", "20261206-120000-cccccc"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Unfinished: %v, erwartet %v", got, want)
	}
}

func TestMakeOwnedDirs(t *testing.T) {
	home := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	d, err := makeOwnedDirs(home, []string{".local", "share", "caddy"}, uid, gid)
	if err != nil || d != filepath.Join(home, ".local", "share", "caddy") {
		t.Fatalf("%q %v", d, err)
	}
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("Ordner: %v %v", fi, err)
	}
	// Ein Verweis an der Stelle eines Ordners wird nicht verfolgt.
	if err := os.Symlink(t.TempDir(), filepath.Join(d, "certificates")); err != nil {
		t.Fatal(err)
	}
	if _, err := makeOwnedDirs(d, []string{"certificates", "acme"}, uid, gid); err == nil {
		t.Fatal("Verweis angenommen")
	}
}

// Ob ein Spielserver läuft, sagt der Zustand jetzt; die Ports bleiben aus
// der Bestandsaufnahme, auch wenn das Panel den Container gelöscht hat.
func TestLiveManaged(t *testing.T) {
	inv := &inventory.Inventory{Managed: []inventory.Managed{
		{Key: "managed:a", Name: "a", Container: true, Running: true},
		{Key: "managed:b", Name: "b", Container: true, Running: false},
		{Key: "managed:c", Name: "c"},
	}}
	liveManaged(inv, betrieb.Snapshot{Containers: []betrieb.Container{{Name: "b", Running: true}, {Name: "x", Running: true}}})
	got := ""
	for _, m := range inv.Managed {
		got += fmt.Sprintf("%s:%v/%v ", m.Name, m.Container, m.Running)
	}
	if got != "a:false/false b:true/true c:false/false " {
		t.Fatal(got)
	}
}
