package aktualisieren

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/befehl"
)

// fakeFS spielt das Dateisystem des Projektordners.
type fakeFS struct {
	dirs, files map[string]bool
	acc         Account
}

type fakeFI struct {
	name string
	dir  bool
}

func (i fakeFI) Name() string { return filepath.Base(i.name) }
func (i fakeFI) Size() int64  { return 1 }
func (i fakeFI) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (i fakeFI) ModTime() time.Time { return time.Time{} }
func (i fakeFI) IsDir() bool        { return i.dir }
func (i fakeFI) Sys() any           { return nil }

func (f *fakeFS) Stat(p string) (os.FileInfo, error) {
	switch {
	case f.dirs[p]:
		return fakeFI{p, true}, nil
	case f.files[p]:
		return fakeFI{p, false}, nil
	}
	return nil, fs.ErrNotExist
}

func (f *fakeFS) Resolve(p string) (string, error) {
	if f.dirs[p] || f.files[p] {
		return filepath.Clean(p), nil
	}
	return "", fs.ErrNotExist
}

func (f *fakeFS) Account(string) (Account, error) { return f.acc, nil }

const setupCmd = "bash setup.sh --no-cache"

// buildAndUp spielt ein setup.sh, das die App neu baut und mit Compose
// neu startet.
func buildAndUp(f *fakeServer, _ CommandSpec, out io.Writer) (int, error) {
	io.WriteString(out, "Baue …\n")
	f.tags["shop-app"] = idNew
	f.recreate("app")
	return 0, nil
}

// cmdRig: Projekt „shop“ mit eigenem Befehl, ein neuer Commit auf der
// Gegenstelle ändert setup.sh.
func cmdRig(t *testing.T, command string) (*fakeServer, *Updater) {
	t.Helper()
	f := newFakeServer()
	f.git.remoteHead = commit2
	f.git.log = []string{"2222222 setup.sh: neuer Schritt"}
	f.git.changed = []string{"setup.sh", "Dockerfile"}
	f.script = buildAndUp
	u := newUpdater(t, f, nil)
	u.Befehle = &befehl.Store{Dir: t.TempDir()}
	u.local = &fakeFS{dirs: map[string]bool{shopDir: true, shopDir + "/app": true}, files: map[string]bool{shopDir + "/setup.sh": true},
		acc: Account{Name: "root", Docker: true}}
	d, err := befehl.New("shop", command, "", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Befehle.Put(d); err != nil {
		t.Fatal(err)
	}
	return f, u
}

func planOf(t *testing.T, u *Updater) Plan {
	t.Helper()
	pl, err := u.Plan(context.Background(), "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

func bindOf(pl Plan) Binding { return Binding{Target: pl.Command.Target, Sum: pl.Command.Sum} }

func TestCommandPlan(t *testing.T) {
	_, u := cmdRig(t, setupCmd)
	pl := planOf(t, u)
	if pl.Problem != "" || pl.Command == nil {
		t.Fatalf("Plan: %+v", pl)
	}
	cp := pl.Command
	if cp.Command != setupCmd || cp.Dir != shopDir || cp.User != "root" || !cp.Docker || cp.Timeout != "45 min" || !cp.FromHere {
		t.Errorf("Befehl: %+v", cp)
	}
	if cp.Target != commit2 || cp.Head != ShortID(commit1) || len(cp.Commits) != 1 || cp.Sum == "" {
		t.Errorf("Git: %+v", cp)
	}
	if strings.Join(cp.Called, ",") != "setup.sh" || strings.Join(cp.Touched, ",") != "setup.sh" {
		t.Errorf("Dateien: aufgerufen %v, betroffen %v", cp.Called, cp.Touched)
	}
	if len(pl.Options) != 0 || strings.Join(pl.Services, ",") != "app,db,redis" {
		t.Errorf("Auswahl %v, Dienste %v", pl.Options, pl.Services)
	}
	all := strings.Join(pl.Steps, "\n") + strings.Join(pl.Notes, "\n")
	for _, want := range []string{"auf 222222222222 vorspulen", "Rückfall sichern", setupCmd, "ändern setup.sh", "db ist eine Datenbank"} {
		if !strings.Contains(all, want) {
			t.Errorf("Vorschau ohne %q:\n%s", want, all)
		}
	}
}

func TestCommandPlanProblems(t *testing.T) {
	t.Run("nicht in Git", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.git.untracked = map[string]bool{"setup.sh": true}
		if pl := planOf(t, u); !strings.Contains(pl.Problem, "setup.sh liegt nicht in Git") {
			t.Errorf("Problem: %q", pl.Problem)
		}
	})
	t.Run("lokal geändert", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.git.modified = map[string]bool{"setup.sh": true}
		pl := planOf(t, u)
		if !strings.Contains(pl.Problem, "lokal geändert") {
			t.Errorf("Problem: %q", pl.Problem)
		}
		// Auch ein Start mit passender Bindung läuft dann nicht.
		_, err := u.DoCommand(context.Background(), "shop", Binding{Target: commit1, Sum: pl.Command.Sum}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "lokal geändert") {
			t.Errorf("Lauf: %v", err)
		}
	})
	// Wer in den Projektordner schreiben kann, darf den Schutz nicht
	// abschalten, indem er Git kaputt macht oder entfernt.
	t.Run("Git abgelehnt", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.gitRefused = "in .git/config steht „core.fsmonitor“"
		pl := planOf(t, u)
		if !strings.Contains(pl.Problem, "core.fsmonitor") || !strings.Contains(pl.Problem, "setup.sh") {
			t.Errorf("Problem: %q", pl.Problem)
		}
		_, err := u.DoCommand(context.Background(), "shop", Binding{Sum: pl.Command.Sum}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "core.fsmonitor") {
			t.Errorf("Lauf: %v", err)
		}
		// Auch „ohne Git erlaubt“ hilft hier nicht.
		d, _ := befehl.New("shop", setupCmd, "", "", time.Now())
		d.Aktualisieren.OhneGit = true
		u.Befehle.Put(d)
		if pl := planOf(t, u); !strings.Contains(pl.Problem, "core.fsmonitor") {
			t.Errorf("mit --ohne-git: %q", pl.Problem)
		}
	})
	t.Run("Git abgelehnt, Befehl ohne Datei", func(t *testing.T) {
		f, u := cmdRig(t, "docker compose build --pull")
		f.gitRefused = "in .git/config steht „core.fsmonitor“"
		if pl := planOf(t, u); pl.Problem != "" || !strings.Contains(strings.Join(pl.Notes, " "), "ohne Git vorzuspulen") {
			t.Errorf("Plan: %q %v", pl.Problem, pl.Notes)
		}
	})
	t.Run("ohne Git", func(t *testing.T) {
		_, u := cmdRig(t, setupCmd)
		u.GitCheck = func(string) (GitRepo, error) { return GitRepo{}, errNoGit }
		pl := planOf(t, u)
		if !strings.Contains(pl.Problem, "liegt nicht in Git") || !strings.Contains(pl.Problem, "--ohne-git") {
			t.Errorf("Problem: %q", pl.Problem)
		}
		_, err := u.DoCommand(context.Background(), "shop", Binding{Sum: pl.Command.Sum}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "liegt nicht in Git") {
			t.Errorf("Lauf: %v", err)
		}
		fc, err := u.CheckFile(context.Background(), mustCommand(t, u))
		if err != nil || !strings.Contains(strings.Join(fc.Warnings, " "), "startet so nichts") {
			t.Errorf("Setzen: %+v %v", fc, err)
		}
		// Am Server ausdrücklich erlaubt: Der Befehl läuft, mit Hinweis.
		d, _ := befehl.New("shop", setupCmd, "", "", time.Now())
		d.Aktualisieren.OhneGit = true
		sum, _ := u.Befehle.Put(d)
		pl = planOf(t, u)
		if pl.Problem != "" || !strings.Contains(strings.Join(pl.Notes, " "), "--ohne-git") || !strings.Contains(pl.Back, "kommen die Images von selbst") {
			t.Fatalf("Plan: %q %v %q", pl.Problem, pl.Notes, pl.Back)
		}
		res, err := u.DoCommand(context.Background(), "shop", Binding{Sum: sum}, io.Discard)
		if err != nil || !res.OK {
			t.Errorf("Lauf: %+v %v", res, err)
		}
	})
	t.Run("Ordner außerhalb", func(t *testing.T) {
		_, u := cmdRig(t, setupCmd)
		u.local.(*fakeFS).dirs["/etc"] = true
		d, _ := befehl.New("shop", setupCmd, "/etc", "", time.Now())
		u.Befehle.Put(d)
		if pl := planOf(t, u); !strings.Contains(pl.Problem, "liegt nicht im Projektordner") {
			t.Errorf("Problem: %q", pl.Problem)
		}
	})
	t.Run("Prüfen vor dem Setzen", func(t *testing.T) {
		_, u := cmdRig(t, setupCmd)
		check := func(dir string) (FileCheck, error) {
			d, err := befehl.New("shop", setupCmd, dir, "90m", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			return u.CheckFile(context.Background(), d)
		}
		fc, err := check("")
		if err != nil || fc.RunAs.User != "root" || fc.RunAs.Dir != shopDir || fc.RunAs.Timeout != "1 h 30 min" || !strings.Contains(strings.Join(fc.Warnings, " "), "als root") {
			t.Errorf("root: %+v %v", fc, err)
		}
		u.local.(*fakeFS).acc = Account{Owner: &Owner{UID: 1000, GID: 1000, Home: "/home/a"}, Name: "a", Docker: true}
		if fc, _ := check(""); !strings.Contains(strings.Join(fc.Warnings, " "), "a darf Docker benutzen") {
			t.Errorf("Docker: %+v", fc)
		}
		u.local.(*fakeFS).acc = Account{Owner: &Owner{UID: 1000, GID: 1000, Home: "/home/a"}, Name: "a"}
		if fc, _ := check(""); len(fc.Warnings) != 0 || fc.RunAs.Docker {
			t.Errorf("ohne Docker: %+v", fc)
		}
		// Ob es einen Pfad außerhalb des Projekts gibt, verrät die Prüfung nicht.
		u.local.(*fakeFS).dirs["/etc"] = true
		_, e1 := check("/etc")
		_, e2 := check("/gibtsnicht")
		if e1 == nil || e2 == nil || !strings.Contains(e1.Error(), "liegt nicht im Projektordner") || strings.Replace(e2.Error(), "/gibtsnicht", "/etc", 1) != e1.Error() {
			t.Errorf("außerhalb: %v / %v", e1, e2)
		}
		if _, err := check(shopDir + "/fehlt"); err == nil || !strings.Contains(err.Error(), "gibt es nicht") || strings.Contains(err.Error(), "no such") {
			t.Errorf("fehlt: %v", err)
		}
		if fc, err := check(shopDir + "/app"); err != nil || fc.RunAs.Dir != shopDir+"/app" {
			t.Errorf("Unterordner: %+v %v", fc, err)
		}
	})
	t.Run("Gegenstelle antwortet nicht", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.git.fetchFail = true
		pl := planOf(t, u)
		if pl.Problem != "" || !pl.Command.Unknown || pl.Command.Target != commit1 || !strings.Contains(strings.Join(pl.Notes, " "), "Neue Commits unbekannt") {
			t.Errorf("Plan: %+v %v", pl.Command, pl.Notes)
		}
	})
	t.Run("ohne Docker", func(t *testing.T) {
		_, u := cmdRig(t, setupCmd)
		u.local.(*fakeFS).acc = Account{Owner: &Owner{UID: 1000, GID: 1000, Home: "/home/a"}, Name: "a"}
		if pl := planOf(t, u); !strings.Contains(strings.Join(pl.Notes, " "), "als a ohne Zugriff auf Docker") {
			t.Errorf("Hinweise: %v", pl.Notes)
		}
	})
	t.Run("kaputte Datei", func(t *testing.T) {
		_, u := cmdRig(t, setupCmd)
		os.WriteFile(filepath.Join(u.Befehle.Dir, "shop.json"), []byte("{"), 0o600)
		if pl := planOf(t, u); !strings.Contains(pl.Problem, "nicht lesbar") {
			t.Errorf("Problem: %q", pl.Problem)
		}
		if _, err := u.Do(context.Background(), "shop", []string{"app"}, io.Discard); err == nil {
			t.Error("Standardweg trotz kaputter Befehlsdatei")
		}
	})
}

func TestCommandRun(t *testing.T) {
	f, u := cmdRig(t, setupCmd)
	pl := planOf(t, u)
	// Nach der Vorschau kommt noch ein Commit: Er läuft nicht mit.
	f.git.remoteHead = "3333333333333333333333333333333333333333"
	var out bytes.Buffer
	res, err := u.DoCommand(context.Background(), "shop", bindOf(pl), &out)
	if err != nil || !res.OK {
		t.Fatalf("%v %+v\n%s", err, res, out.String())
	}
	if f.git.head != commit2 {
		t.Errorf("Git auf %s, nicht auf dem Commit der Vorschau", f.git.head)
	}
	if len(res.Changed) != 1 || res.Changed[0].Service != "app" || !res.GitChanged || res.Exit == nil || *res.Exit != 0 {
		t.Errorf("Ergebnis: %+v", res)
	}
	if len(f.specs) != 1 || f.specs[0].Dir != shopDir || f.specs[0].Script != setupCmd || f.specs[0].Timeout != befehl.DefaultTimeout || f.specs[0].Owner != nil {
		t.Errorf("Lauf: %+v", f.specs)
	}
	fb := u.LastFallback("shop")
	if fb == nil || len(fb.Services) != 1 || fb.Services[0].Tag != FallbackTag("shop", "app") || fb.Services[0].New != idNew ||
		len(fb.Git) != 1 || fb.Git[0].Head != commit1 || fb.Git[0].New != commit2 {
		t.Fatalf("Rückfall: %+v", fb)
	}
	for ref := range f.tags {
		if strings.HasSuffix(ref, ":lauf") {
			t.Errorf("Zwischenname blieb: %s", ref)
		}
	}
	if _, err := os.Stat(filepath.Join(u.StateDir, runFile("shop"))); err == nil {
		t.Error("Lauf-Datei blieb")
	}
	logs, _ := filepath.Glob(filepath.Join(u.StateDir, "ausgabe-shop-*.log"))
	if len(logs) != 1 {
		t.Fatalf("Ausgabe-Dateien: %v", logs)
	}
	if b, _ := os.ReadFile(logs[0]); !strings.Contains(string(b), "Baue …") {
		t.Errorf("Ausgabe-Datei: %s", b)
	}
	if !strings.Contains(out.String(), "Alles läuft. Der Stand von vorher bleibt als Rückfall.") {
		t.Errorf("Ausgabe:\n%s", out.String())
	}

	// Zurück auf vorher: Image und Git.
	rp, err := u.RevertPlan("shop")
	if err != nil || rp.Problem != "" {
		t.Fatalf("%v %+v", err, rp)
	}
	rv, err := u.Revert(context.Background(), "shop", io.Discard)
	if err != nil || !rv.OK || f.ctr("app").image != idOld || f.git.head != commit1 {
		t.Errorf("Zurück: %v %+v, App %s, Git %s", err, rv, f.ctr("app").image, f.git.head)
	}
}

func TestCommandBinding(t *testing.T) {
	f, u := cmdRig(t, setupCmd)
	pl := planOf(t, u)
	ctx := context.Background()
	if _, err := u.DoCommand(ctx, "shop", Binding{Target: pl.Command.Target}, io.Discard); !errors.Is(err, ErrBadChoice) {
		t.Errorf("ohne Prüfsumme: %v", err)
	}
	// Befehl nach der Vorschau geändert.
	d, _ := befehl.New("shop", "bash anderes.sh", "", "", time.Now())
	u.Befehle.Put(d)
	if _, err := u.DoCommand(ctx, "shop", bindOf(pl), io.Discard); !errors.Is(err, ErrBadChoice) || !strings.Contains(err.Error(), "seit der Vorschau geändert") {
		t.Errorf("geänderter Befehl: %v", err)
	}
	// Git-Stand seit der Vorschau verschoben.
	d, _ = befehl.New("shop", setupCmd, "", "", time.Now())
	u.Befehle.Put(d)
	pl = planOf(t, u)
	f.git.split = true
	if _, err := u.DoCommand(ctx, "shop", bindOf(pl), io.Discard); !errors.Is(err, ErrBadChoice) || !strings.Contains(err.Error(), "Git-Stand") {
		t.Errorf("abgewichener Stand: %v", err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "tag ") || strings.HasPrefix(c, "git merge ") {
			t.Errorf("trotzdem etwas getan: %s", c)
		}
	}
	if len(f.specs) != 0 {
		t.Errorf("Befehl lief: %v", f.specs)
	}
	// Ein Start ohne Bindung (älterer Leitstand) geht nicht, auch nicht auf
	// dem Standardweg.
	if _, err := u.Do(ctx, "shop", []string{"app"}, io.Discard); !errors.Is(err, ErrBadChoice) || !strings.Contains(err.Error(), "Leitstand zu alt") {
		t.Errorf("Start ohne Bindung: %v", err)
	}
}

func TestCommandFails(t *testing.T) {
	t.Run("Exit-Code", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.script = func(f *fakeServer, _ CommandSpec, _ io.Writer) (int, error) {
			f.tags["shop-app"] = idNew
			f.recreate("app")
			return 2, nil
		}
		pl := planOf(t, u)
		var out bytes.Buffer
		res, err := u.DoCommand(context.Background(), "shop", bindOf(pl), &out)
		if err != nil || res.OK || !res.RolledBack || res.Partial || !strings.Contains(res.Problem, "mit Code 2") {
			t.Fatalf("%v %+v\n%s", err, res, out.String())
		}
		if f.ctr("app").image != idOld || f.git.head != commit1 || u.LastFallback("shop") != nil {
			t.Errorf("nicht zurück: App %s, Git %s, Rückfall %+v", f.ctr("app").image, f.git.head, u.LastFallback("shop"))
		}
	})
	t.Run("Zeitlimit", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.script = func(*fakeServer, CommandSpec, io.Writer) (int, error) { return -1, ErrTimeout }
		pl := planOf(t, u)
		res, _ := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
		if !res.RolledBack || !strings.Contains(res.Problem, "länger als 45 min") {
			t.Errorf("%+v", res)
		}
	})
	t.Run("Dienst bleibt stehen", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.script = func(f *fakeServer, _ CommandSpec, _ io.Writer) (int, error) {
			f.tags["shop-app"] = idNew
			f.broken[idNew] = true
			f.recreate("app")
			return 0, nil
		}
		pl := planOf(t, u)
		res, _ := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
		if !res.RolledBack || f.ctr("app").image != idOld || !f.ctr("app").running {
			t.Errorf("%+v, App %+v", res, f.ctr("app"))
		}
	})
	t.Run("Rückfall gelöscht", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.script = func(f *fakeServer, _ CommandSpec, _ io.Writer) (int, error) {
			f.tags["shop-app"] = idNew
			f.recreate("app")
			for ref, id := range f.tags { // docker image prune -a
				if id == idOld {
					delete(f.tags, ref)
				}
			}
			return 1, nil
		}
		pl := planOf(t, u)
		res, _ := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
		if res.RolledBack || !res.Partial || !strings.Contains(res.Problem, "app: das alte Image fehlt") {
			t.Errorf("%+v", res)
		}
		if !strings.Contains(res.Text(), "nur teilweise zurückgestellt") {
			t.Errorf("Protokoll: %s", res.Text())
		}
	})
	t.Run("Git geht nicht zurück", func(t *testing.T) {
		f, u := cmdRig(t, setupCmd)
		f.script = func(f *fakeServer, _ CommandSpec, _ io.Writer) (int, error) {
			f.git.resetFail = true
			return 1, nil
		}
		pl := planOf(t, u)
		res, _ := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
		if !res.Partial || !strings.Contains(res.Problem, "Git in /opt/shop blieb auf 222222222222") {
			t.Errorf("%+v", res)
		}
	})
}

func TestCommandReconcile(t *testing.T) {
	// Das Skript baut nur; HostDeck legt die App mit dem neuen Image an.
	f, u := cmdRig(t, setupCmd)
	f.script = func(f *fakeServer, _ CommandSpec, _ io.Writer) (int, error) {
		f.tags["shop-app"] = idNew
		return 0, nil
	}
	pl := planOf(t, u)
	res, err := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
	if err != nil || !res.OK || f.ctr("app").image != idNew || !f.called("up --detach --no-deps --no-build --pull never app") {
		t.Errorf("%v %+v %v", err, res, f.calls)
	}
}

func TestCommandNothingChanged(t *testing.T) {
	f, u := cmdRig(t, setupCmd)
	f.git.remoteHead = commit1
	f.script = func(*fakeServer, CommandSpec, io.Writer) (int, error) { return 0, nil }
	old := Fallback{Project: "shop", Time: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), Services: []FallbackService{{Service: "app", Tag: FallbackTag("shop", "app"), ImageID: idOld, New: idNew}}}
	if err := u.saveJSON(fallbackFile("shop"), old); err != nil {
		t.Fatal(err)
	}
	pl := planOf(t, u)
	res, err := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
	if err != nil || !res.OK || len(res.Changed) != 0 || res.GitChanged {
		t.Fatalf("%v %+v", err, res)
	}
	if fb := u.LastFallback("shop"); fb == nil || !fb.Time.Equal(old.Time) {
		t.Errorf("alter Rückfall ersetzt: %+v", fb)
	}
	if !strings.Contains(res.Text(), "eigener Befehl lief, Images und Git unverändert") {
		t.Errorf("Protokoll: %s", res.Text())
	}
}

func TestCommandGitOnly(t *testing.T) {
	f, u := cmdRig(t, setupCmd)
	f.script = func(*fakeServer, CommandSpec, io.Writer) (int, error) { return 0, nil }
	pl := planOf(t, u)
	res, err := u.DoCommand(context.Background(), "shop", bindOf(pl), io.Discard)
	if err != nil || !res.OK || !res.GitChanged || !strings.Contains(res.Text(), "neuer Git-Stand") {
		t.Fatalf("%v %+v", err, res)
	}
	rp, err := u.RevertPlan("shop")
	if err != nil || rp.Problem != "" {
		t.Fatalf("%v %+v", err, rp)
	}
	rv, err := u.Revert(context.Background(), "shop", io.Discard)
	if err != nil || !rv.OK || f.git.head != commit1 {
		t.Errorf("%v %+v Git %s", err, rv, f.git.head)
	}
	// Geht Git nicht zurück, sagt Revert das.
	f.git.head = commit2
	fb := u.LastFallback("shop")
	fb.Reverted = nil
	u.saveJSON(fallbackFile("shop"), fb)
	f.git.resetFail = true
	rv, _ = u.Revert(context.Background(), "shop", io.Discard)
	if rv.OK || !rv.Partial {
		t.Errorf("%+v", rv)
	}
}

func TestCommandRecover(t *testing.T) {
	f, u := cmdRig(t, setupCmd)
	// Der Dienst starb mitten im Befehl: Git vorgespult, App neu.
	lr := Fallback{Project: "shop", Time: time.Now().UTC(), Services: []FallbackService{{Service: "app", Ref: "shop-app", ImageID: idOld, Tag: runTag("shop", "app")}},
		Git: []FallbackGit{{Dir: shopDir, Head: commit1, New: commit2}}}
	f.tags[runTag("shop", "app")] = idOld
	u.saveJSON(runFile("shop"), lr)
	f.git.head = commit2
	f.tags["shop-app"] = idNew
	f.recreate("app")
	texts := u.Recover(context.Background())
	if len(texts) != 1 || !strings.Contains(texts[0], "liegt als Rückfall bereit") {
		t.Fatalf("%v", texts)
	}
	fb := u.LastFallback("shop")
	if fb == nil || len(fb.Services) != 1 || fb.Services[0].New != idNew || len(fb.Git) != 1 || f.tags[FallbackTag("shop", "app")] != idOld || f.tags[runTag("shop", "app")] != "" {
		t.Errorf("Rückfall %+v, Tags %v", fb, f.tags)
	}
	if again := u.Recover(context.Background()); len(again) != 0 {
		t.Errorf("zweimal: %v", again)
	}
}

func TestCheckWithCommand(t *testing.T) {
	_, u := cmdRig(t, setupCmd)
	rep, err := u.Check(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	pc := rep.Projects[0]
	if pc.Own == nil || pc.Own.State != Newer || pc.Own.Command != setupCmd || pc.NewerCount() < 1 {
		t.Errorf("%+v", pc.Own)
	}
}

func mustCommand(t *testing.T, u *Updater) *befehl.Datei {
	t.Helper()
	d, _, err := u.Befehle.Get("shop")
	if err != nil {
		t.Fatal(err)
	}
	return d
}
