package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/domains"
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
	if len(rec.Groups) != 2 || !rec.Groups[0].Compose || rec.Groups[0].Paths[0] != "/opt/a" || rec.Groups[0].KeptOff[0] != "a-web-1" || rec.Images[0] != "a:1" || rec.Managed[0] != "0f3a" || strings.Join(rec.Commands, ",") != "a,b" {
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

// Bestätigen startet eine Kopie nur wieder, wenn das Ziel sie angehalten
// hat, weil sich der Hauptserver nicht mehr meldete; nach Zurück nicht.
// Loslassen ein zweites Mal ist nichts Neues.
func TestConfirmNachAblauf(t *testing.T) {
	s := &projectShifter{Data: t.TempDir()}
	put := func(st shiftState) {
		t.Helper()
		if err := os.MkdirAll(s.dir(st.ID), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.save(&st); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	put(shiftState{ID: "20261206-120000-aaaaaa", Role: "ziel", Stage: dstHalted})
	if err := s.Confirm(ctx, "20261206-120000-aaaaaa", io.Discard); err == nil {
		t.Fatal("angehaltene Kopie nach Zurück bestätigt")
	}
	put(shiftState{ID: "20261206-120000-bbbbbb", Role: "ziel", Stage: dstHalted, Lapsed: true})
	if err := s.Confirm(ctx, "20261206-120000-bbbbbb", io.Discard); err != nil {
		t.Fatal(err)
	}
	st, err := s.load("20261206-120000-bbbbbb", "ziel")
	if err != nil || st.Stage != dstConfirmed || st.Lapsed {
		t.Fatalf("Stand: %+v %v", st, err)
	}
	put(shiftState{ID: "20261206-120000-cccccc", Role: "quelle", Stage: srcReleased})
	if err := s.Release(ctx, "20261206-120000-cccccc", dienst.ShiftForward{}, io.Discard); err != nil {
		t.Fatalf("zweites Loslassen: %v", err)
	}
	put(shiftState{ID: "20261206-120000-dddddd", Role: "quelle", Stage: srcResumed})
	if err := s.Release(ctx, "20261206-120000-dddddd", dienst.ShiftForward{}, io.Discard); err == nil {
		t.Fatal("Loslassen nach Wiederstart geht durch")
	}
}

// Die Vorschau nimmt die Domains aus einer frischen Erfassung wie das
// Packen: Eine Domain, die nach der letzten Bestandsaufnahme dazukam, muss
// sie sehen, sonst prüft sie Caddy auf dem Ziel nicht.
func TestSourceCheckDomainsFrisch(t *testing.T) {
	result := t.TempDir()
	stored := inventory.Inventory{Projects: []inventory.Project{{Key: "project:neko", Name: "neko", DirExists: true}}}
	b, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result, "inventory.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := &inventory.Inventory{Projects: []inventory.Project{{Key: "project:neko", Name: "neko", DirExists: true, Domains: []string{"neko.example.org"}}}}
	s := &projectShifter{Data: t.TempDir(), Result: result, Discover: func(context.Context) (*inventory.Inventory, error) { return fresh, nil }}
	src, err := s.SourceCheck(context.Background(), []string{"neko"})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Projects) != 1 || len(src.Projects[0].Domains) != 1 || src.Projects[0].Domains[0] != "neko.example.org" {
		t.Fatalf("Domains: %+v", src.Projects)
	}
	if why, ok := src.Sites["neko.example.org"]; !ok || why == "" {
		t.Fatalf("Seite ohne Caddy: %q %v", why, ok)
	}

	s.Discover = func(context.Context) (*inventory.Inventory, error) { return nil, errors.New("Docker antwortet nicht") }
	if _, err := s.SourceCheck(context.Background(), []string{"neko"}); err == nil {
		t.Fatal("Vorschau ohne frische Erfassung")
	}
}

// Ohne Caddy hier fängt das Zurückspielen gar nicht erst an, wenn
// Domains mitkommen.
func TestUnpackOhneCaddy(t *testing.T) {
	const id = "20261207-120000-aaaaaa"
	end := verschieben.Ende{Run: "20261207-120000", Projects: []string{"neko"},
		Sites: []verschieben.SiteFile{{Hosts: []string{"neko.example.org"}, Name: "neko.example.org.caddy", Text: "neko.example.org {\n}\n"}}}
	notFound := &domains.Service{Find: func(context.Context) (*caddy.Caddy, error) { return nil, caddy.ErrNotFound }}
	for name, dms := range map[string]*domains.Service{"ohne Dienst": nil, "Caddy fehlt": notFound} {
		s := &projectShifter{Data: t.TempDir(), Domains: dms}
		if err := os.MkdirAll(s.dir(id), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := s.save(&shiftState{ID: id, Role: "ziel", Stage: dstReceived}); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(end)
		if err := os.WriteFile(filepath.Join(s.dir(id), "ende.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := s.Unpack(context.Background(), id, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "Zurückgespielt wurde nichts") || !strings.Contains(err.Error(), "neko.example.org") {
			t.Fatalf("%s: %v", name, err)
		}
		st, _ := s.load(id, "ziel")
		if st == nil || st.Stage != dstReceived {
			t.Fatalf("%s: Stand %+v", name, st)
		}
	}
}

// Hat die Domain schon ihre eigene Datei, stehen aber andere noch im
// Caddyfile, kann Caddy hier nach dem Umzug nicht weiterleiten (PutSite
// verlangt ein geordnetes Caddy). Die Vorschau sagt das vorher; vorher
// brach der Umzug erst beim Loslassen ab und nahm alles zurück.
func TestSourceCheckCaddyUngeordnet(t *testing.T) {
	result := t.TempDir()
	inv := inventory.Inventory{Projects: []inventory.Project{{Key: "project:neko", Name: "neko", DirExists: true, Domains: []string{"neko.example.org"}}}}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(result, "inventory.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	etc := t.TempDir()
	cfg := filepath.Join(etc, "Caddyfile")
	if err := os.MkdirAll(filepath.Join(etc, domains.SitesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, domains.SitesDir, "neko.example.org.caddy"), []byte("neko.example.org {\n\treverse_proxy localhost:8082\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dm := &domains.Service{Find: func(context.Context) (*caddy.Caddy, error) { return &caddy.Caddy{Config: cfg}, nil }, StateFile: filepath.Join(t.TempDir(), "domains.json")}
	s := &projectShifter{Data: t.TempDir(), Result: result, Domains: dm, Discover: func(context.Context) (*inventory.Inventory, error) { return &inv, nil }}
	for name, c := range map[string]struct {
		file string
		bad  bool
	}{
		"ungeordnet": {"import sites/*.caddy\n\nalt.example.org {\n\treverse_proxy localhost:8081\n}\n", true},
		"geordnet":   {domains.Skeleton, false},
	} {
		if err := os.WriteFile(cfg, []byte(c.file), 0o644); err != nil {
			t.Fatal(err)
		}
		src, err := s.SourceCheck(context.Background(), []string{"neko"})
		if err != nil {
			t.Fatal(err)
		}
		why, ok := src.Sites["neko.example.org"]
		if !ok || why != "" {
			t.Fatalf("%s: Seite %q %v", name, why, ok)
		}
		said := strings.Join(src.Problems, "\n")
		if c.bad != (len(src.Problems) == 1 && strings.Contains(said, "noch nicht geordnet") && strings.Contains(said, "neko.example.org")) {
			t.Fatalf("%s: Probleme %q", name, src.Problems)
		}
	}
}
