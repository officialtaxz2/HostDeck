package restore

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/befehl"
)

func cmdFile(t *testing.T, project, command string) *befehl.Datei {
	t.Helper()
	d, err := befehl.New(project, command, "", "", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// Der eigene Befehl kommt nur für Compose-Projekte mit, die zurückkommen,
// und steht in der Vorschau.
func TestBefehlImPlan(t *testing.T) {
	rf, inv := testRun()
	bad := cmdFile(t, "shop", "x")
	bad.Aktualisieren.Befehl = "echo \x00"
	rf.Commands = []*befehl.Datei{cmdFile(t, "shop", "bash setup.sh --no-cache"), cmdFile(t, "solo", "true"), cmdFile(t, "weg", "true"), bad, nil}
	p := Build(rf, inv)
	if len(p.Commands) != 1 || p.Commands[0].Projekt != "shop" {
		t.Fatalf("Befehle: %+v", p.Commands)
	}
	if !strings.Contains(strings.Join(p.Warnings, "|"), "ungültig") {
		t.Errorf("Warnungen: %v", p.Warnings)
	}
	var out bytes.Buffer
	p.Write(&out)
	if !strings.Contains(out.String(), "Eigene Befehle beim Aktualisieren (gelten hier sofort") || !strings.Contains(out.String(), "shop: bash setup.sh --no-cache") {
		t.Errorf("Vorschau:\n%s", out.String())
	}
}

func TestBefehlKommtAn(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	// am Server gesetzt: bleibt
	here := cmdFile(t, "blog", "make deploy")
	if _, err := store.Put(here); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	j := &Job{Commands: store, CommandOrigin: befehl.Verschieben, Out: &out, Now: func() time.Time { return now }}
	p := &Plan{Source: "vps1", Commands: []*befehl.Datei{cmdFile(t, "shop", "bash setup.sh"), cmdFile(t, "kaputt", "true"), cmdFile(t, "blog", "anders")}}
	rec := &Record{Groups: []GroupRecord{{Name: "shop", Compose: true}, {Name: "kaputt", Compose: true, Errors: []string{"Start ging nicht"}}, {Name: "blog", Compose: true}}}
	j.keepCommands(p, rec)
	d, _, err := store.Get("shop")
	if err != nil || d.Herkunft.Art != befehl.Verschieben || d.Herkunft.Von != "vps1" || !d.Herkunft.Zeit.Equal(now) || d.Aktualisieren.Befehl != "bash setup.sh" {
		t.Fatalf("shop: %+v %v", d, err)
	}
	if _, _, err := store.Get("kaputt"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("Befehl für ein Projekt, das nicht sauber zurückkam: %v", err)
	}
	if d, _, _ := store.Get("blog"); d.Aktualisieren.Befehl != "make deploy" {
		t.Errorf("am Server gesetzter Befehl überschrieben: %+v", d)
	}
	if strings.Join(rec.Commands, ",") != "shop" {
		t.Errorf("Record: %v", rec.Commands)
	}
	for _, want := range []string{"✓ shop: bash setup.sh", "Gilt hier sofort", "! kaputt", "! blog: Hier gilt schon ein am Server gesetzter Befehl (make deploy)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("Ausgabe ohne %q:\n%s", want, out.String())
		}
	}
	// Backup ist der Standard.
	j2 := &Job{Commands: store, Out: &out, Now: func() time.Time { return now }}
	j2.keepCommands(&Plan{Source: "vps1", Commands: []*befehl.Datei{cmdFile(t, "neko", "true")}}, &Record{Groups: []GroupRecord{{Name: "neko", Compose: true}}})
	if d, _, _ := store.Get("neko"); d == nil || d.Herkunft.Art != befehl.Backup || !strings.Contains(d.Herkunft.Text(), "aus dem Backup von vps1") {
		t.Errorf("neko: %+v", d)
	}
	// Nur die Ankunft aus dem Backup merkt sich das Zurückspielen für den
	// Dienst vor; beim Verschieben meldet er sie selbst.
	if got, _ := store.TakeArrived(); strings.Join(got, ",") != "neko" {
		t.Errorf("vorgemerkt: %v", got)
	}
	// Ein früher mitgebrachter Befehl wird ersetzt, und die Ausgabe sagt es.
	j2.keepCommands(&Plan{Source: "vps2", Commands: []*befehl.Datei{cmdFile(t, "neko", "bash neu.sh")}}, &Record{Groups: []GroupRecord{{Name: "neko", Compose: true}}})
	if !strings.Contains(out.String(), "Ersetzt den früher mitgebrachten Befehl: true") {
		t.Errorf("Ausgabe:\n%s", out.String())
	}
}

// Entfernen der Kopie (oder der alten Fassung nach dem Verschieben) nimmt
// die eigenen Befehle der Projekte mit, fremde bleiben.
func TestWipeNimmtBefehlMit(t *testing.T) {
	rec := &Record{Groups: []GroupRecord{{Name: "shop", Compose: true}}, Commands: []string{"shop", "ohne"}}
	p, _, out, _ := probeRig(t, nil)
	p.Commands = &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	for _, n := range []string{"shop", "blog"} {
		if _, err := p.Commands.Put(cmdFile(t, n, "true")); err != nil {
			t.Fatal(err)
		}
	}
	remove, _ := p.WipePlan(context.Background(), rec)
	if got := strings.Join(remove, "|"); !strings.Contains(got, "Eigener Befehl beim Aktualisieren von shop") || strings.Contains(got, "ohne") {
		t.Errorf("Plan: %v", remove)
	}
	if err := p.Wipe(context.Background(), rec); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, _, err := p.Commands.Get("shop"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("shop: %v", err)
	}
	if _, _, err := p.Commands.Get("blog"); err != nil {
		t.Errorf("blog: %v", err)
	}
	if !strings.Contains(out.String(), "Eigener Befehl entfernt: shop") {
		t.Errorf("Ausgabe:\n%s", out)
	}
}

func TestProbeEntfernenNimmtBefehlMit(t *testing.T) {
	rec := &Record{Run: "r1", Source: "alt", Groups: []GroupRecord{{Name: "app", Compose: true}}, Commands: []string{"app"}}
	p, _, out, _ := probeRig(t, rec, "entfernen")
	p.Commands = &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	if _, err := p.Commands.Put(cmdFile(t, "app", "true")); err != nil {
		t.Fatal(err)
	}
	if code := p.Remove(context.Background()); code != ExitOK {
		t.Fatalf("code %d\n%s", code, out)
	}
	if _, _, err := p.Commands.Get("app"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("app: %v\n%s", err, out)
	}
}
