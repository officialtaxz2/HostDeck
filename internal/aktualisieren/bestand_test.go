package aktualisieren

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComposeWhy(t *testing.T) {
	for msg, want := range map[string]string{
		`error while interpolating services.app.environment.X: required variable DB_PASSWORD is missing a value: bitte setzen`: "Die Variable DB_PASSWORD hat keinen Wert. Steht sie in der .env?",
		`env file /opt/shop/.env not found: stat /opt/shop/.env: no such file or directory`:                                    "Die Datei /opt/shop/.env fehlt.",
		`yaml: line 12: did not find expected key`:                                                                             "Der Fehler steht in Zeile 12.",
		"yaml: unmarshal errors:\n  line 7: cannot unmarshal !!str `geheim` into int":                                          "Der Fehler steht in Zeile 7.",
		`services.app.environment.DB_PASSWORD "geheim" is not valid`:                                                           "",
	} {
		if got := composeWhy(msg); got != want || strings.Contains(got, "geheim") {
			t.Errorf("%q: %q, erwartet %q", msg, got, want)
		}
	}
}

func TestComposeProblems(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	f := newFakeServer()
	f.dir = dir
	u := newUpdater(t, f, nil)
	// Die Compose-Datei fehlt.
	got, err := u.ComposeProblems(ctx)
	if err != nil || len(got) != 1 || got[0].Project != "shop" || got[0].Missing != filepath.Join(dir, "compose.yaml") {
		t.Fatalf("Datei fehlt: %+v %v", got, err)
	}
	// Da und lesbar.
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err = u.ComposeProblems(ctx); err != nil || len(got) != 0 {
		t.Fatalf("alles gut: %+v %v", got, err)
	}
	// Compose versteht sie nicht; was in der Zeile steht, bleibt hier.
	f.configErr = "yaml: line 3: could not find expected ':' near 'PASSWORT geheim'"
	if got, err = u.ComposeProblems(ctx); err != nil || len(got) != 1 || got[0].Missing != "" || got[0].Why != "Der Fehler steht in Zeile 3." {
		t.Fatalf("kaputt: %+v %v", got, err)
	}
	// Ohne das Compose-Plugin scheitert „config“ bei jeder Datei; das ist
	// kein Fehler der Datei.
	f.noCompose = true
	if got, err = u.ComposeProblems(ctx); !errors.Is(err, ErrNoCompose) || len(got) != 1 || !got[0].Unclear || got[0].Why != "" {
		t.Fatalf("ohne Compose: %+v %v", got, err)
	}
	f.noCompose = false
	// Bei einem Projekt, das ganz aus ist, zählt nur, ob die Datei da ist.
	for _, c := range f.ctrs {
		c.running = false
	}
	if got, err = u.ComposeProblems(ctx); err != nil || len(got) != 1 || !got[0].Unclear || got[0].Running {
		t.Fatalf("aus: %+v %v", got, err)
	}
	if err := os.Remove(filepath.Join(dir, "compose.yaml")); err != nil {
		t.Fatal(err)
	}
	if got, err = u.ComposeProblems(ctx); err != nil || len(got) != 1 || got[0].Missing == "" || got[0].Running {
		t.Fatalf("aus und Datei weg: %+v %v", got, err)
	}
}

// Kommt Git nicht an den Quelltext, meldet das die Prüfung; ein Fehler des
// Netzes geht von selbst vorbei.
func TestGitProblems(t *testing.T) {
	ctx := context.Background()
	f := newFakeServer()
	u := newUpdater(t, f, map[string]string{"library/postgres:17": dgDB, "library/redis:7": dgRedis})
	for _, c := range []struct {
		msg  string
		want int
	}{
		{"", 0},
		{"fatal: Authentication failed for 'https://git.example.org/shop.git/'", 1},
		{"fatal: unable to access 'https://git.example.org/': Could not resolve host: git.example.org", 1},
	} {
		f.git.lsErr = c.msg
		if _, err := u.Check(ctx, ""); err != nil {
			t.Fatal(err)
		}
		got := u.GitProblems(ctx)
		if len(got) != c.want {
			t.Fatalf("%q: %+v", c.msg, got)
		}
		if c.want == 1 && (got[0].Project != "shop" || got[0].Dir != shopDir+"/app" || got[0].Unclear == strings.Contains(c.msg, "Authentication failed")) {
			t.Errorf("%+v", got[0])
		}
	}
	// Behoben, aber noch nicht neu nachgesehen: GitProblems fragt selbst.
	f.git.lsErr = "fatal: Authentication failed"
	if _, err := u.Check(ctx, ""); err != nil {
		t.Fatal(err)
	}
	f.git.lsErr = ""
	if got := u.GitProblems(ctx); len(got) != 0 {
		t.Fatalf("danach: %+v", got)
	}
}

func TestTracked(t *testing.T) {
	ctx := context.Background()
	f := newFakeServer()
	u := newUpdater(t, f, nil)
	f.git.stage = "100644 1111111111111111111111111111111111111111 0\tapp/main.go\x00100755 1111111111111111111111111111111111111111 0\tstart.sh\x00" +
		"120000 1111111111111111111111111111111111111111 0\tverweis\x00160000 1111111111111111111111111111111111111111 0\tmodul\x00"
	top, files, err := u.Tracked(ctx, shopDir)
	if err != nil || top != shopDir || len(files) != 2 || files[0] != (TrackedFile{Path: "app/main.go"}) || files[1] != (TrackedFile{Path: "start.sh", Exec: true}) {
		t.Fatalf("%q %+v %v", top, files, err)
	}
	// Ruft HostDeck dort kein Git auf, gibt es nichts zu prüfen.
	f.gitRefused = "gehört einem anderen Konto"
	if top, files, err = u.Tracked(ctx, shopDir); err != nil || top != "" || files != nil {
		t.Fatalf("abgelehnt: %q %+v %v", top, files, err)
	}
}
