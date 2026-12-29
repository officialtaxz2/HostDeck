package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/ort"
	"github.com/officialtaxz2/hostdeck/internal/remote"
	"github.com/officialtaxz2/hostdeck/internal/restore"
	"github.com/officialtaxz2/hostdeck/internal/update"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// nebenGespraech ist das Gespräch des Nebenservers im Test, mit einem
// Dienst, der nur antwortet.
func nebenGespraech(dataDir, machine string) http.Handler {
	d := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"version":"neben"}`)
	})
	g := &verbund.Gespraech{DataDir: dataDir, Version: version,
		Base: func() verbund.Hello {
			return verbund.Hello{Arch: "amd64", Host: "power-host", MachineID: machine, System: "Debian"}
		},
		Dial: func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go verbund.ServeConn(context.Background(), d, a)
			return b, nil
		},
	}
	return g.Handler()
}

func pairRig(t *testing.T) (*verbundServers, *fakeTarget, dienst.MoveTarget, string) {
	t.Helper()
	m, f, target := moveRig(t)
	neben := t.TempDir()
	f.gespraech = nebenGespraech(neben, "m-power")
	store := &verbund.Store{Dir: filepath.Join(t.TempDir(), "verbund")}
	v := &verbund.Verbund{Store: store, Version: version}
	return &verbundServers{V: v, Store: store, Moves: m}, f, target, neben
}

func TestKoppelnMitPasswort(t *testing.T) {
	s, f, target, neben := pairRig(t)
	f.onPair = func(cfg remote.Config) {
		k, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(cfg.Pair.Key))
		if err := verbund.SaveNeben(neben, &verbund.Neben{Haupt: cfg.Pair.Haupt, Name: cfg.Pair.Name, Key: ssh.FingerprintSHA256(k)}); err != nil {
			t.Error(err)
		}
	}
	var out syncBuilder
	in := &autoInput{}
	code := s.Pair(context.Background(), dienst.PairRequest{Name: "power", Host: target.Host, Port: target.Port, User: "root", Password: "richtig"}, in, &out)
	if code != restore.ExitOK {
		t.Fatalf("Code %d:\n%s", code, out.String())
	}
	if f.err != nil {
		t.Fatal(f.err)
	}
	signer, _ := s.Store.Signer()
	f.mu.Lock()
	pair := f.pair
	f.mu.Unlock()
	if pair == nil || pair.Pair.Name != "power" || pair.Pair.Haupt != s.Store.Self() || pair.Pair.Key != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) {
		t.Fatalf("Anweisung: %+v", pair)
	}
	if strings.Contains(pair.Password, "richtig") || strings.Contains(out.String(), "richtig") {
		t.Fatal("Passwort weitergegeben oder ausgegeben")
	}
	srv, ok := s.Store.Get("power")
	if !ok || srv.HostKey != ssh.FingerprintSHA256(f.key.PublicKey()) || srv.MachineID != "m-power" || srv.Way != "passwort" || srv.Arch != "amd64" {
		t.Fatalf("Eintrag: %+v", srv)
	}
	if !strings.Contains(out.String(), "✓ power ist gekoppelt") || !strings.Contains(out.String(), "Ist das dein Server power?") && !askedYours(in, "dein Server power") {
		t.Fatalf("Ausgabe:\n%s", out.String())
	}
}

func askedYours(in *autoInput, s string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, q := range in.asked {
		if strings.Contains(q.Text, s) {
			return true
		}
	}
	return false
}

// Server ohne root-Anmeldung: Der Hauptserver meldet sich als debian an, und
// sudo verlangt dessen Passwort.
func TestKoppelnAlsBenutzerMitSudo(t *testing.T) {
	for _, tc := range []struct {
		name, sudo, want string
		ok               bool
	}{
		{"sudo ohne Passwort", "", "✓ power ist gekoppelt", true},
		{"sudo mit Passwort", "richtig", "sudo verlangt dort ein Passwort; HostDeck nimmt das von debian", true},
		{"darf kein sudo", "anderes", "debian wird auf power mit sudo nicht root", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, target, neben := pairRig(t)
			f.user, f.sudo = "debian", tc.sudo
			f.onPair = func(cfg remote.Config) {
				_ = verbund.SaveNeben(neben, &verbund.Neben{Haupt: cfg.Pair.Haupt, Name: cfg.Pair.Name})
			}
			var out syncBuilder
			code := s.Pair(context.Background(), dienst.PairRequest{Name: "power", Host: target.Host, Port: target.Port, User: "debian", Password: "richtig"}, &autoInput{}, &out)
			_, paired := s.Store.Get("power")
			if (code == restore.ExitOK) != tc.ok || paired != tc.ok || !strings.Contains(out.String(), tc.want) || f.err != nil {
				t.Fatalf("Code %d, gekoppelt %v, %v:\n%s", code, paired, f.err, out.String())
			}
			if strings.Contains(out.String(), "richtig") {
				t.Fatal("Passwort in der Ausgabe")
			}
		})
	}
}

func TestSshdSperrtRoot(t *testing.T) {
	for in, want := range map[string]string{
		"port 22\npermitrootlogin prohibit-password\n":      "",
		"allowusers debian\nallowusers anna\n":              "AllowUsers debian anna",
		"allowusers debian\nallowusers root@203.0.113.10\n": "",
		"allowusers *\n":                   "",
		"allowusers !root\nallowusers *\n": "",
		"denyusers !root\ndenyusers *\n":   "DenyUsers *",
		"denyusers root\n":                 "DenyUsers root",
		"denyusers root@10.*\n":            "",
		"denyusers anna\n":                 "",
		"allowgroups sudo\n":               "AllowGroups sudo",
		"allowgroups sudo root\n":          "",
		"allowgroups sshleute\n":           "",
		"denygroups sshleute\n":            "DenyGroups sshleute",
		"denygroups ro*\n":                 "DenyGroups ro*",
	} {
		if got := sshdDeniesRoot(in, []string{"root", "sshleute"}); got != want {
			t.Errorf("%q: %q statt %q", in, got, want)
		}
	}
	// Ohne bekannte Gruppen sperrt HostDeck nicht auf Verdacht.
	if got := sshdDeniesRoot("allowgroups sudo\n", nil); got != "" {
		t.Errorf("ohne Gruppen: %q", got)
	}
}

func TestKoppelnMitPasswortFremderHauptserver(t *testing.T) {
	s, f, target, neben := pairRig(t)
	// Drüben steht ein anderer Hauptserver in der Markierung.
	f.onPair = func(cfg remote.Config) {
		_ = verbund.SaveNeben(neben, &verbund.Neben{Haupt: "anderer"})
	}
	var out syncBuilder
	code := s.Pair(context.Background(), dienst.PairRequest{Name: "power", Host: target.Host, Port: target.Port, User: "root", Password: "richtig"}, &autoInput{}, &out)
	if code == restore.ExitOK || !strings.Contains(out.String(), "nicht mit diesem Hauptserver gekoppelt") {
		t.Fatalf("Code %d:\n%s", code, out.String())
	}
	if _, ok := s.Store.Get("power"); ok {
		t.Fatal("trotzdem eingetragen")
	}
}

func TestKoppelnMitBefehl(t *testing.T) {
	s, f, target, neben := pairRig(t)
	cmd, err := s.Command("power", target.Host, target.Port)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd.Command, "--version "+version) || !strings.Contains(cmd.Command, "--nebenserver power") || !strings.Contains(cmd.Command, "--code "+cmd.Code) || strings.ContainsAny(cmd.Command, "\n") {
		t.Fatalf("Befehl: %s", cmd.Command)
	}
	// Was der Befehl drüben tut: Schlüssel eintragen, Kopplung offen.
	signer, _ := s.Store.Signer()
	f.mu.Lock()
	f.paired = signer.PublicKey()
	f.mu.Unlock()
	if err := verbund.SaveNeben(neben, &verbund.Neben{Haupt: s.Store.Self(), Name: "power", Code: verbund.HashCode(strings.ToLower(cmd.Code))}); err != nil {
		t.Fatal(err)
	}
	var out syncBuilder
	in := &autoInput{}
	if code := s.Connect(context.Background(), "power", in, &out); code != restore.ExitOK {
		t.Fatalf("Code %d:\n%s", code, out.String())
	}
	if n := verbund.LoadNeben(neben); n == nil || n.Code != "" {
		t.Fatalf("Kopplung drüben noch offen: %+v", n)
	}
	if !askedYours(in, "Fingerabdruck") {
		t.Fatal("Fingerabdruck nicht gefragt")
	}
	srv, ok := s.Store.Get("power")
	if !ok || srv.Way != "befehl" || srv.HostKey != ssh.FingerprintSHA256(f.key.PublicKey()) {
		t.Fatalf("Eintrag: %+v", srv)
	}
	if _, ok := s.Store.Offer("power"); ok {
		t.Fatal("Angebot bleibt")
	}
}

func TestKoppelnMitBefehlFalscherCode(t *testing.T) {
	s, f, target, neben := pairRig(t)
	if _, err := s.Command("power", target.Host, target.Port); err != nil {
		t.Fatal(err)
	}
	signer, _ := s.Store.Signer()
	f.mu.Lock()
	f.paired = signer.PublicKey()
	f.mu.Unlock()
	_ = verbund.SaveNeben(neben, &verbund.Neben{Haupt: s.Store.Self(), Code: verbund.HashCode("ANDERER-CODE")})
	var out syncBuilder
	if code := s.Connect(context.Background(), "power", &autoInput{}, &out); code == restore.ExitOK || !strings.Contains(out.String(), "Einmal-Code passt nicht") {
		t.Fatalf("Code %d:\n%s", code, out.String())
	}
	// Abgelehnter Fingerabdruck: nichts passiert.
	out = syncBuilder{}
	in := &autoInput{pick: func(q backup.Question) string { return "nein" }}
	if code := s.Connect(context.Background(), "power", in, &out); code == restore.ExitOK || !strings.Contains(out.String(), "nicht bestätigt") {
		t.Fatalf("Code %d:\n%s", code, out.String())
	}
}

func testNebenSetup(t *testing.T) *nebenSetup {
	t.Helper()
	dir := t.TempDir()
	signer, _ := (&verbund.Store{Dir: filepath.Join(dir, "haupt")}).Signer()
	return &nebenSetup{
		Haupt: "haupt", Name: "power", Key: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
		DataDir: filepath.Join(dir, "daten"), Keys: filepath.Join(dir, "root", ".ssh", "authorized_keys"), StateDir: filepath.Join(dir, "root", ".hostdeck"),
		SSHD: func(context.Context) (string, error) {
			return "permitrootlogin prohibit-password\npubkeyauthentication yes\n", nil
		},
		Out: io.Discard,
	}
}

func TestNebenEinrichten(t *testing.T) {
	s := testNebenSetup(t)
	installed := false
	s.Install = func(context.Context) error { installed = true; return nil }
	discovered := 0
	s.Discover = func(context.Context) error { discovered++; return nil }
	if err := s.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Ohne Bestandsaufnahme ließe sich der Server im Leitstand nicht bedienen.
	if discovered != 1 {
		t.Fatalf("erste Bestandsaufnahme %d-mal gestartet", discovered)
	}
	os.MkdirAll(filepath.Join(s.DataDir, filepath.Base(ort.ResultDir)), 0o700)
	os.WriteFile(filepath.Join(s.DataDir, filepath.Base(ort.ResultDir), "inventory.json"), []byte("{}"), 0o600)
	n := verbund.LoadNeben(s.DataDir)
	if n == nil || n.Haupt != "haupt" || n.Name != "power" || n.Code != "" || !installed {
		t.Fatalf("Markierung: %+v, eingerichtet %v", n, installed)
	}
	b, _ := os.ReadFile(s.Keys)
	if !strings.HasPrefix(string(b), `restrict,command="`+verbund.GespraechCommand+`" ssh-ed25519 `) {
		t.Fatalf("authorized_keys:\n%s", b)
	}
	pw := backupPasswordFile(s.StateDir)
	if _, err := os.Stat(pw); err != nil {
		t.Fatal("kein Backup-Passwort angelegt")
	}
	if _, err := os.Stat(backup.UnconfirmedPath(pw)); err != nil {
		t.Fatal("Backup-Passwort gilt als notiert")
	}
	// Das Protokoll des Nebenservers sagt, von wem er gesteuert wird.
	if j, _ := os.ReadFile(filepath.Join(s.DataDir, ort.JournalFile)); !strings.Contains(string(j), "Als Nebenserver power mit haupt gekoppelt (mit Passwort") {
		t.Fatalf("Protokoll:\n%s", j)
	}
	// Ein zweiter Lauf (gleicher Hauptserver) geht und lässt das Passwort.
	old, _ := os.ReadFile(pw)
	if err := s.check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(pw); string(now) != string(old) {
		t.Fatal("Backup-Passwort ersetzt")
	}
	if discovered != 1 {
		t.Fatal("Bestandsaufnahme trotz vorhandener noch einmal gestartet")
	}
	// Mit einem anderen Hauptserver: nein.
	s2 := *s
	s2.Haupt = "anderer"
	if err := s2.check(context.Background()); err == nil || !strings.Contains(err.Error(), "schon mit dem Hauptserver haupt") {
		t.Fatalf("anderer Hauptserver: %v", err)
	}
	// Entkoppeln am Server.
	side := &nebenSide{DataDir: s.DataDir, Keys: s.Keys}
	msg, err := side.Leave(false)
	if err != nil || !strings.Contains(msg, "entfernt") {
		t.Fatalf("Entkoppeln: %q %v", msg, err)
	}
	if verbund.LoadNeben(s.DataDir) != nil {
		t.Fatal("Markierung bleibt")
	}
	if b, _ := os.ReadFile(s.Keys); strings.TrimSpace(string(b)) != "" {
		t.Fatalf("Schlüssel bleibt:\n%s", b)
	}
}

func TestNebenEinrichtenAbgelehnt(t *testing.T) {
	cases := map[string]func(s *nebenSetup){
		"PermitRootLogin no": func(s *nebenSetup) {
			s.SSHD = func(context.Context) (string, error) { return "permitrootlogin no\n", nil }
		},
		"AuthorizedKeysFile anders": func(s *nebenSetup) {
			s.SSHD = func(context.Context) (string, error) {
				return "permitrootlogin prohibit-password\nauthorizedkeysfile /etc/ssh/keys/%u\n", nil
			}
		},
		"AuthorizedKeysFile none": func(s *nebenSetup) {
			s.SSHD = func(context.Context) (string, error) { return "authorizedkeysfile none\n", nil }
		},
		"ungültig": func(s *nebenSetup) { s.Key = "kein schlüssel" },
		"restrict": func(s *nebenSetup) { s.Key = `command="sh" ` + s.Key },
		"freigeschaltet": func(s *nebenSetup) {
			os.MkdirAll(s.DataDir, 0o700)
			os.WriteFile(filepath.Join(s.DataDir, ort.AccessFile), []byte(`{"adresse":"hostdeck.example.de"}`), 0o600)
		},
		"Hauptserver": func(s *nebenSetup) {
			st := &verbund.Store{Dir: filepath.Join(s.DataDir, verbund.Dir)}
			st.Add(verbund.Server{Name: "mini"})
		},
	}
	for name, set := range cases {
		s := testNebenSetup(t)
		set(s)
		if err := s.check(context.Background()); err == nil {
			t.Errorf("%s: angenommen", name)
		}
	}
}

func TestBackupPasswortImLeitstand(t *testing.T) {
	dir := t.TempDir()
	b := &backupSecret{StateDir: filepath.Join(dir, "state"), Repo: filepath.Join(dir, "repo")}
	if _, _, _, err := b.Reveal(false); !errors.Is(err, dienst.ErrNoSecret) {
		t.Fatalf("ohne Passwort: %v", err)
	}
	if err := b.Noted(); !errors.Is(err, dienst.ErrNoSecret) {
		t.Fatalf("notiert ohne Passwort: %v", err)
	}
	pw, unconfirmed, created, err := b.Reveal(true)
	if err != nil || !created || !unconfirmed || len(pw) != 35 {
		t.Fatalf("anlegen: %q %v %v %v", pw, unconfirmed, created, err)
	}
	if err := b.Noted(); err != nil {
		t.Fatal(err)
	}
	pw2, unconfirmed, created, err := b.Reveal(true)
	if err != nil || created || unconfirmed || pw2 != pw {
		t.Fatalf("zweites Mal: %q %v %v %v", pw2, unconfirmed, created, err)
	}
	// Liegen Backups ohne Passwort da, legt HostDeck keins an.
	b2 := &backupSecret{StateDir: filepath.Join(dir, "state2"), Repo: filepath.Join(dir, "repo2")}
	os.MkdirAll(b2.Repo, 0o700)
	os.WriteFile(filepath.Join(b2.Repo, "config"), []byte("x"), 0o600)
	if _, _, _, err := b2.Reveal(true); err == nil || !strings.Contains(err.Error(), "liegen schon Backups") {
		t.Fatalf("Backups ohne Passwort: %v", err)
	}
}

func TestUpdateFuerNebenserverAufheben(t *testing.T) {
	dir := t.TempDir()
	recv := func(h update.Header, err error, read int) func(context.Context, io.Reader) (update.Header, error) {
		return func(_ context.Context, r io.Reader) (update.Header, error) {
			if read < 0 {
				io.Copy(io.Discard, r)
			} else {
				io.CopyN(io.Discard, r, int64(read))
			}
			return h, err
		}
	}
	keep := keepUpdate(dir, recv(update.Header{Version: "2.0", Arch: "amd64"}, nil, -1))
	if _, err := keep(context.Background(), strings.NewReader("HDU-INHALT")); err != nil {
		t.Fatal(err)
	}
	s := &verbundServers{UpdateDir: dir}
	path, h, ok := s.keptUpdate("amd64")
	if !ok || h.Version != "2.0" {
		t.Fatalf("aufgehoben: %v %+v", ok, h)
	}
	if b, _ := os.ReadFile(path); string(b) != "HDU-INHALT" {
		t.Fatalf("Inhalt: %q", b)
	}
	// Abgelehnte Datei: nichts aufheben, die vorige bleibt.
	keep = keepUpdate(dir, recv(update.Header{Version: "3.0", Arch: "amd64"}, update.ErrSignature, 3))
	if _, err := keep(context.Background(), strings.NewReader("BOESE")); err == nil {
		t.Fatal("Fehler verschluckt")
	}
	if _, h, _ := s.keptUpdate("amd64"); h.Version != "2.0" {
		t.Fatalf("nach Ablehnung: %+v", h)
	}
	if es, _ := os.ReadDir(dir); len(es) != 2 {
		t.Fatalf("Reste im Ordner: %v", es)
	}
	if _, _, ok := s.keptUpdate("arm64"); ok {
		t.Fatal("falscher Prozessor")
	}
}

func TestLotseNimmtKopplungMit(t *testing.T) {
	for _, n := range []string{"verbund/liste.json", "verbund/schluessel"} {
		if !takeoverAllowed(n) {
			t.Errorf("%s zieht nicht mit", n)
		}
	}
	for _, n := range []string{"verbund/stand/power.json", "nebenserver.json", "verbund/../anmeldung.json"} {
		if takeoverAllowed(n) {
			t.Errorf("%s zieht mit", n)
		}
	}
}

func TestSSHDWerte(t *testing.T) {
	m := sshdValues("PermitRootLogin prohibit-password\nport 22\n\n")
	if m["permitrootlogin"] != "prohibit-password" || m["port"] != "22" {
		t.Fatalf("%v", m)
	}
	if got := osRelease(filepath.Join(t.TempDir(), "fehlt")); got != "" {
		t.Fatal(got)
	}
	p := filepath.Join(t.TempDir(), "os-release")
	os.WriteFile(p, []byte("NAME=x\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n"), 0o644)
	if got := osRelease(p); got != "Debian GNU/Linux 13 (trixie)" {
		t.Fatal(got)
	}
	_ = time.Second
}

func TestSshdKeyFiles(t *testing.T) {
	files, raw := sshdKeyFiles("port 22\nauthorizedkeysfile .ssh/authorized_keys .ssh/authorized_keys2\n", "/root")
	if raw != ".ssh/authorized_keys .ssh/authorized_keys2" || len(files) != 2 || files[0] != "/root/.ssh/authorized_keys" {
		t.Fatalf("%v %q", files, raw)
	}
	if files, _ := sshdKeyFiles("authorizedkeysfile %h/.ssh/authorized_keys /etc/ssh/%u.keys\n", "/root"); len(files) != 2 || files[0] != "/root/.ssh/authorized_keys" || files[1] != "/etc/ssh/root.keys" {
		t.Fatalf("%v", files)
	}
	if _, raw := sshdKeyFiles("port 22\n", "/root"); raw != "" {
		t.Fatalf("ohne Zeile: %q", raw)
	}
}
