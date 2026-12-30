package dienst

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/lauf"
	"github.com/officialtaxz2/hostdeck/internal/pruefung"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

type fakeCheck struct {
	mu      sync.Mutex
	checked int
	kept    bool
	applied []string
}

func (f *fakeCheck) Overview() pruefung.Overview {
	return pruefung.Overview{Findings: []pruefung.Finding{{Key: "neustart:shop", Rule: pruefung.RuleRestart, Title: "shop bleibt aus"}}}
}

func (f *fakeCheck) CheckNow(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked++
	return nil
}

func (f *fakeCheck) Plan(_ context.Context, key string) (pruefung.Plan, error) {
	switch key {
	case "neustart:shop":
		return pruefung.Plan{Key: key, Stand: "c1", OK: "Neustart-Regel setzen"}, nil
	case "git:shop":
		return pruefung.Plan{}, pruefung.ErrNoFix
	}
	return pruefung.Plan{}, pruefung.ErrNotFound
}

func (f *fakeCheck) Apply(_ context.Context, key, stand string) (string, error) {
	if stand != "c1" {
		return "", pruefung.ErrChanged
	}
	f.applied = append(f.applied, key)
	return "shop startet jetzt mit dem Server.", nil
}

func (f *fakeCheck) Keep(key string, on bool) (string, error) {
	if key != "neustart:shop" {
		return "", pruefung.ErrNotFound
	}
	f.kept = on
	return "Bewusst so gelassen: shop bleibt aus.", nil
}

func (f *fakeCheck) Kick()                {}
func (f *fakeCheck) Loop(context.Context) {}

func TestPruefungImLeitstand(t *testing.T) {
	fc, fh := &fakeCheck{}, &forgetHints{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Check, d.Hints = fc, fh })
	ctx := context.Background()
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	sid, err := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"starten", "vorschau", "beheben", "so-lassen"} {
		if code, _ := r.api(t, "POST", "/api/pruefung/"+p, "", `{"schluessel":"neustart:shop"}`); code != http.StatusUnauthorized {
			t.Errorf("%s ohne Anmeldung: %d", p, code)
		}
	}
	if code, _ := r.api(t, "GET", "/api/pruefung", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("ohne Anmeldung: %d", code)
	}
	if code, b := r.api(t, "GET", "/api/pruefung", sid, ""); code != 200 || !strings.Contains(b, `"schluessel":"neustart:shop"`) {
		t.Fatalf("Stand: %d %s", code, b)
	}

	// Prüfen läuft im Hintergrund und braucht kein Passwort.
	if code, _ := r.api(t, "POST", "/api/pruefung/starten", sid, ""); code != http.StatusAccepted {
		t.Fatalf("Starten: %d", code)
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		fc.mu.Lock()
		n := fc.checked
		fc.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("es wurde nicht geprüft")
		}
	}

	for key, want := range map[string]int{"gibt:es-nicht": http.StatusNotFound, "git:shop": http.StatusBadRequest, "neustart:shop": 200} {
		if code, b := r.api(t, "POST", "/api/pruefung/vorschau", sid, `{"schluessel":"`+key+`"}`); code != want {
			t.Errorf("Vorschau %s: %d %s", key, code, b)
		}
	}
	const fix = `{"schluessel":"neustart:shop","stand":"c1"}`
	if code, b := r.api(t, "POST", "/api/pruefung/beheben", sid, fix); code != http.StatusForbidden || !strings.Contains(b, `"bestaetigen":true`) {
		t.Fatalf("ohne Passwort: %d %s", code, b)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, _ := r.api(t, "POST", "/api/pruefung/beheben", sid, `{"schluessel":"neustart:shop"}`); code != http.StatusBadRequest {
		t.Errorf("ohne Vorschau: %d", code)
	}
	if code, _ := r.api(t, "POST", "/api/pruefung/beheben", sid, `{"schluessel":"neustart:shop","stand":"alt"}`); code != http.StatusConflict {
		t.Errorf("alter Stand: %d", code)
	}
	// Läuft gerade etwas anderes, sagt HostDeck es, statt zu warten.
	l, err := lauf.TakeIn(r.d.RunDir, "Backup")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"beheben", "starten"} {
		if code, b := r.api(t, "POST", "/api/pruefung/"+p, sid, fix); code != http.StatusConflict || !strings.Contains(b, "Backup") {
			t.Errorf("%s gesperrt: %d %s", p, code, b)
		}
	}
	l.Release()
	if len(fc.applied) != 0 {
		t.Fatalf("schon geändert: %v", fc.applied)
	}
	if code, b := r.api(t, "POST", "/api/pruefung/beheben", sid, fix); code != 200 || !strings.Contains(b, "startet jetzt mit dem Server") {
		t.Fatalf("Beheben: %d %s", code, b)
	}
	if c, _ := lauf.CurrentIn(r.d.RunDir); c != nil {
		t.Errorf("Sperre bleibt: %+v", c)
	}

	before := fh.forgot
	if code, _ := r.api(t, "POST", "/api/pruefung/so-lassen", sid, `{"schluessel":"neustart:shop"}`); code != 200 || !fc.kept || fh.forgot == before {
		t.Errorf("so lassen: %d, %v", code, fc.kept)
	}
	if code, _ := r.api(t, "POST", "/api/pruefung/so-lassen", sid, `{"schluessel":"neustart:shop","zuruecknehmen":true}`); code != 200 || fc.kept {
		t.Errorf("wieder melden: %d, %v", code, fc.kept)
	}
	if code, _ := r.api(t, "POST", "/api/pruefung/so-lassen", sid, `{"schluessel":"x"}`); code != http.StatusNotFound {
		t.Errorf("unbekannt so lassen: %d", code)
	}
	jr := journal(t, r)
	for _, want := range []string{"pruefung|Beheben ging nicht", "pruefung|shop startet jetzt mit dem Server.", "pruefung|Bewusst so gelassen", "203.0.113.9"} {
		if !strings.Contains(jr, want) {
			t.Errorf("Protokoll ohne %q: %s", want, jr)
		}
	}
}
