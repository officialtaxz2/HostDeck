package serverebene

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/inventory"
)

func put(t *testing.T, root, p, s string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(full, mode)
}

func read(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Beide Server kennen root mit der ID, unter der der Test läuft; so geht
// chown auch ohne root.
func fakeIDs(t *testing.T, root string, more ...string) {
	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	put(t, root, "/etc/passwd", "root:x:"+me+"::/root:/bin/bash\n"+strings.Join(more, ""), 0o644)
	put(t, root, "/etc/group", fmt.Sprintf("root:x:%d:\ncrontab:x:%d:\n", os.Getgid(), os.Getgid()), 0o644)
}

func oldServer(t *testing.T) Source {
	root := t.TempDir()
	fakeIDs(t, root)
	put(t, root, "/etc/timezone", "Europe/Berlin\n", 0o644)
	put(t, root, "/etc/sysctl.conf", "# Vorgabe\nnet.ipv4.ip_forward=1\n", 0o644)
	put(t, root, "/etc/sysctl.d/60-vpn.conf", "vm.max_map_count = 262144\n", 0o644)
	put(t, root, "/etc/crontab", "SHELL=/bin/sh\n17 * * * * root cd / && run-parts --report /etc/cron.hourly\n0 4 * * * root /opt/tools/aufraeumen.sh\n", 0o644)
	put(t, root, "/var/spool/cron/crontabs/root", "MAILTO=\"\"\n30 3 * * * /opt/docker/pensum/backup.sh --geheim\n", 0o600)
	put(t, root, "/var/spool/cron/crontabs/demo", "@reboot /home/demo/start.sh\n", 0o600)
	put(t, root, "/etc/cron.daily/logs-leeren", "#!/bin/bash\necho\n", 0o755)
	put(t, root, "/etc/systemd/system/sync.service", "[Service]\nExecStart=/usr/local/bin/sync-it --fest\nEnvironmentFile=/etc/sync.env\nEnvironmentFile=-/etc/sync-optional.env\n", 0o644)
	put(t, root, "/etc/systemd/system/sync.timer", "[Timer]\nOnCalendar=daily\n", 0o644)
	put(t, root, "/etc/systemd/system/sync.service.d/override.conf", "[Service]\nNice=10\n", 0o644)
	put(t, root, "/etc/systemd/system/mnt-daten.mount", "[Mount]\nWhat=/dev/sdb1\n", 0o644)
	put(t, root, "/root/.ssh/id_ed25519", "PRIVAT\n", 0o600)
	put(t, root, "/root/.ssh/id_ed25519.pub", "ssh-ed25519 AAAA root@alt\n", 0o644)
	put(t, root, "/root/.ssh/known_hosts", "github.com ssh-ed25519 AAAAgh\n", 0o644)
	put(t, root, "/root/.ssh/authorized_keys", "ssh-ed25519 AAAAdemo demo@pc\n# alt\nssh-ed25519 AAAAhandy handy\n", 0o600)
	put(t, root, "/root/.docker/config.json", `{"auths":{"ghcr.io":{"auth":"Z2VoZWlt"}}}`, 0o600)
	inv := &inventory.Inventory{
		Tasks: []inventory.Task{
			{Kind: "cron", Source: "/etc/crontab", User: "root", Schedule: "0 4 * * *", When: "täglich 04:00", Command: "/opt/tools/aufraeumen.sh"},
			{Kind: "cron", Source: "/etc/cron.daily/logs-leeren", User: "root", Schedule: "täglich", When: "täglich", Command: "/etc/cron.daily/logs-leeren"},
			{Kind: "cron", Source: "/var/spool/cron/crontabs/demo", User: "demo", Schedule: "@reboot", Command: "/home/demo/start.sh"},
			{Kind: "cron", Source: "/var/spool/cron/crontabs/root", User: "root", Schedule: "30 3 * * *", When: "täglich 03:30", Command: "/opt/docker/pensum/backup.sh --geheim"},
			{Kind: "dienst", Source: "/etc/systemd/system/mnt-daten.mount", Name: "mnt-daten.mount", Enabled: true},
			{Kind: "timer", Source: "/etc/systemd/system/sync.service", Name: "sync.service", Timer: "sync.timer", When: "täglich", Enabled: true},
		},
		Settings: []inventory.Setting{{Path: "/etc/sysctl.conf", Change: inventory.ChangeModified}, {Path: "/etc/sysctl.d/60-vpn.conf", Change: inventory.ChangeAdded},
			{Path: "/etc/ssh/sshd_config", Change: inventory.ChangeModified}, {Path: "/etc/caddy/Caddyfile", Change: inventory.ChangeModified}, {Path: "/etc/cron.d/x", Change: inventory.ChangeAdded}},
	}
	return Source{Root: root, Inv: inv, Host: "alt"}
}

func byKey(items []Item) map[string]Item {
	m := map[string]Item{}
	for _, it := range items {
		m[it.Key] = it
	}
	return m
}

func TestQuelle(t *testing.T) {
	s := oldServer(t)
	m := byKey(s.Items())
	if it := m["zeitzone"]; it.TimeZone != "Europe/Berlin" || it.Selectable() {
		t.Errorf("Zeitzone: %+v", it)
	}
	k := m["kernel"]
	if len(k.Files) != 1 || k.Files[0].Path != SysctlFile || !strings.Contains(string(k.Files[0].Data), "net.ipv4.ip_forward = 1\nvm.max_map_count = 262144\n") || k.Selectable() {
		t.Errorf("Kernel: %+v", k)
	}
	ct := m["aufgabe:/etc/crontab"]
	if f := ct.Files[0]; f.Path != CrontabFile || strings.Contains(string(f.Data), "run-parts") || !strings.Contains(string(f.Data), "SHELL=/bin/sh\n0 4 * * * root /opt/tools/aufraeumen.sh\n") {
		t.Errorf("/etc/crontab: %q", f.Data)
	}
	if strings.Join(ct.Needs, " ") != "/opt/tools/aufraeumen.sh" || strings.Join(ct.Users, " ") != "root" {
		t.Errorf("/etc/crontab braucht %v, Benutzer %v", ct.Needs, ct.Users)
	}
	rc := m["aufgabe:/var/spool/cron/crontabs/root"]
	if f := rc.Files[0]; f.How != HowCrontab || f.Owner != "root" || f.Group != "crontab" || f.Mode != 0o600 || rc.Title != "Cronjobs von root (1)" {
		t.Errorf("Crontab root: %+v %+v", rc, f)
	}
	if strings.Join(rc.Needs, " ") != "/opt/docker/pensum/backup.sh" {
		t.Errorf("braucht %v", rc.Needs)
	}
	if mz := m["aufgabe:/var/spool/cron/crontabs/demo"]; strings.Join(mz.Users, " ") != "demo" {
		t.Errorf("Crontab demo: %+v", mz)
	}
	if sk := m["aufgabe:/etc/cron.daily/logs-leeren"]; sk.Files[0].Mode != 0o755 || strings.Join(sk.Needs, " ") != "/bin/bash" {
		t.Errorf("Skript: %+v", sk)
	}
	sy := m["aufgabe:/etc/systemd/system/sync.service"]
	var paths []string
	for _, f := range sy.Files {
		paths = append(paths, f.Path)
	}
	if strings.Join(paths, " ") != "/etc/systemd/system/sync.service /etc/systemd/system/sync.timer /etc/systemd/system/sync.service.d/override.conf" {
		t.Errorf("Timer-Dateien: %v", paths)
	}
	if strings.Join(sy.Units, " ") != "sync.timer" || strings.Join(sy.Needs, " ") != "/etc/sync.env /usr/local/bin/sync-it" || sy.Title != "Timer sync (täglich)" {
		t.Errorf("Timer: %+v", sy)
	}
	if mt := m["aufgabe:/etc/systemd/system/mnt-daten.mount"]; mt.Manual == "" || mt.Selectable() || len(mt.Files) != 0 {
		t.Errorf("Laufwerk: %+v", mt)
	}
	ssh := m["zugang:ssh:/root"]
	paths = nil
	for _, f := range ssh.Files {
		paths = append(paths, f.Path+":"+f.How)
	}
	if strings.Join(paths, " ") != "/root/.ssh/id_ed25519:datei /root/.ssh/id_ed25519.pub:datei /root/.ssh/known_hosts:zeilen" || ssh.Files[0].Mode != 0o600 || ssh.Files[0].DirMode != 0o700 {
		t.Errorf("SSH: %v %+v", paths, ssh.Files[0])
	}
	if lg := m["zugang:login:/root"]; len(lg.Files[0].Lines) != 2 || lg.Title != "Login-Schlüssel für root (2)" {
		t.Errorf("Login: %+v", lg)
	}
	if !dockerHelper([]byte(`{"auths":{"ghcr.io":{}},"credsStore":"desktop"}`)) || !dockerHelper([]byte(`{"auths":{"ghcr.io":{}}}`)) || dockerHelper([]byte(`{"auths":{"ghcr.io":{"auth":"eA=="}}}`)) {
		t.Error("Schlüsselspeicher nicht erkannt")
	}
	if dk := m["zugang:docker:/root"]; strings.Join(dk.Files[0].Names, " ") != "ghcr.io" || registryNames([]string{"https://index.docker.io/v1/", "ghcr.io"}) != "Docker Hub, ghcr.io" {
		t.Errorf("Docker: %+v", dk)
	}
	if r := strings.Join(s.Rest(), " "); r != "/etc/ssh/sshd_config" {
		t.Errorf("Rest: %s", r)
	}

	// Ohne Haken nur das Automatische und das zum Nachsehen, ohne Inhalte.
	lv := Choose(s.Items(), map[string]bool{"zugang:ssh:/root": true}, false)
	var keys []string
	for _, it := range lv.Items {
		keys = append(keys, it.Key)
		for _, f := range it.Files {
			if f.Data != nil {
				t.Errorf("Vorschau mit Inhalt: %s", f.Path)
			}
		}
	}
	if strings.Join(keys, " ") != "zeitzone kernel aufgabe:/etc/systemd/system/mnt-daten.mount zugang:ssh:/root" {
		t.Errorf("gewählt: %v", keys)
	}
	b, _ := json.Marshal(lv)
	if bytes.Contains(b, []byte("PRIVAT")) || bytes.Contains(b, []byte("Z2VoZWlt")) {
		t.Errorf("Geheimnis in der Vorschau: %s", b)
	}
}

type fakeRun struct {
	root  string
	calls []string
}

func (f *fakeRun) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if name == "apt-get" {
		os.MkdirAll(filepath.Join(f.root, "/var/spool/cron/crontabs"), 0o755)
		os.MkdirAll(filepath.Join(f.root, "/usr/sbin"), 0o755)
		return nil, os.WriteFile(filepath.Join(f.root, "/usr/sbin/cron"), nil, 0o755)
	}
	return nil, nil
}

func newServer(t *testing.T) (*Target, *fakeRun, string) {
	root := t.TempDir()
	fakeIDs(t, root)
	put(t, root, "/etc/timezone", "Etc/UTC\n", 0o644)
	put(t, root, "/root/.ssh/authorized_keys", "ssh-ed25519 AAAAdemo demo@pc\n", 0o600)
	put(t, root, "/root/.docker/config.json", `{"auths":{"docker.io":{"auth":"aGllcg=="}}}`, 0o600)
	put(t, root, "/etc/systemd/system/sync.service.d/override.conf", "[Service]\nNice=5\n", 0o644)
	put(t, root, "/usr/local/bin/sync-it", "", 0o755)
	put(t, root, "/bin/bash", "", 0o755)
	fr := &fakeRun{root: root}
	return &Target{Root: root, Run: fr.run}, fr, root
}

func TestVorschauAendertNichts(t *testing.T) {
	s := oldServer(t)
	all := map[string]bool{}
	for _, it := range s.Items() {
		all[it.Key] = true
	}
	tg, fr, root := newServer(t)
	var out bytes.Buffer
	res := tg.Do(context.Background(), Choose(s.Items(), all, false), &out)
	got := out.String()
	for _, want := range []string{
		"· Zeitzone: hier Etc/UTC, am Umzugstag stellt HostDeck Europe/Berlin ein",
		"· Kernel-Einstellungen (2): käme am Umzugstag dazu",
		"· Cronjobs von root (1): cron ist hier nicht installiert",
		"! Cronjobs von demo (1): Benutzer demo gibt es hier nicht",
		"! Laufwerk mnt-daten.mount: Laufwerke sind",
		"· Timer sync (täglich): käme am Umzugstag dazu und würde eingeschaltet",
		"! Timer sync (täglich): /etc/systemd/system/sync.service.d/override.conf liegt hier schon anders",
		"! Timer sync (täglich) braucht /etc/sync.env",
		"· SSH-Schlüssel von root: id_ed25519: käme am Umzugstag dazu",
		"· Login-Schlüssel für root (2): käme am Umzugstag dazu (1 Zeile)",
		"· Docker-Anmeldung von root: ghcr.io: käme am Umzugstag dazu (1 Registry)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fehlt %q in\n%s", want, got)
		}
	}
	if len(fr.calls) != 0 {
		t.Errorf("Vorschau ruft auf: %v", fr.calls)
	}
	if _, err := os.Stat(filepath.Join(root, SysctlFile)); err == nil {
		t.Error("Vorschau hat geschrieben")
	}
	if res.Warn == 0 || res.Add == 0 {
		t.Errorf("Zählung %+v", res)
	}
}

func TestUmzugstagUebernimmt(t *testing.T) {
	s := oldServer(t)
	all := map[string]bool{}
	for _, it := range s.Items() {
		all[it.Key] = true
	}
	tg, fr, root := newServer(t)
	put(t, root, "/etc/sync.env", "X=1\n", 0o600)
	var out bytes.Buffer
	tg.Do(context.Background(), Choose(s.Items(), all, true), &out)
	got := out.String()
	for _, want := range []string{
		"✓ Zeitzone auf Europe/Berlin gestellt (vorher Etc/UTC)",
		"✓ Kernel-Einstellungen (2): übernommen",
		"✓ Cronjobs von root (1): übernommen",
		"✓ Timer sync (täglich): übernommen und eingeschaltet",
		"! Timer sync (täglich): /etc/systemd/system/sync.service.d/override.conf liegt hier schon anders",
		"✓ Login-Schlüssel für root (2): übernommen",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fehlt %q in\n%s", want, got)
		}
	}
	calls := strings.Join(fr.calls, "\n")
	for _, want := range []string{"timedatectl set-timezone Europe/Berlin", "sysctl -p " + SysctlFile, "apt-get install -y -q cron", "systemctl daemon-reload", "systemctl enable --now sync.timer"} {
		if !strings.Contains(calls, want) {
			t.Errorf("Aufruf fehlt %q:\n%s", want, calls)
		}
	}
	if b := read(t, root, "/var/spool/cron/crontabs/root"); !strings.Contains(b, "/opt/docker/pensum/backup.sh --geheim") {
		t.Errorf("Crontab: %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(root, "/var/spool/cron/crontabs/root")); fi.Mode().Perm() != 0o600 {
		t.Errorf("Crontab-Rechte %v", fi.Mode())
	}
	if fi, _ := os.Stat(filepath.Join(root, "/root/.ssh/id_ed25519")); fi.Mode().Perm() != 0o600 {
		t.Errorf("Schlüssel-Rechte %v", fi.Mode())
	}
	if b := read(t, root, "/root/.ssh/authorized_keys"); b != "ssh-ed25519 AAAAdemo demo@pc\nssh-ed25519 AAAAhandy handy\n" {
		t.Errorf("authorized_keys: %q", b)
	}
	if b := read(t, root, "/etc/systemd/system/sync.service.d/override.conf"); b != "[Service]\nNice=5\n" {
		t.Errorf("Vorhandenes überschrieben: %q", b)
	}
	var cfg struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}
	if err := json.Unmarshal([]byte(read(t, root, "/root/.docker/config.json")), &cfg); err != nil || len(cfg.Auths) != 2 {
		t.Errorf("Docker: %v %v", cfg.Auths, err)
	}

	// Ein zweites Mal ist alles schon da.
	out.Reset()
	fr.calls = nil
	put(t, root, "/etc/timezone", "Europe/Berlin\n", 0o644)
	tg.Do(context.Background(), Choose(s.Items(), all, true), &out)
	for _, want := range []string{"✓ Kernel-Einstellungen (2): schon so da", "✓ Login-Schlüssel für root (2): schon so da", "✓ Docker-Anmeldung von root: ghcr.io: schon so da"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("zweites Mal fehlt %q in\n%s", want, out.String())
		}
	}
}

func TestUmzugstagLehntSymlinkAb(t *testing.T) {
	s := oldServer(t)
	tg, _, root := newServer(t)
	os.RemoveAll(filepath.Join(root, "/root/.ssh"))
	os.Symlink(filepath.Join(root, "/etc"), filepath.Join(root, "/root/.ssh"))
	var out bytes.Buffer
	tg.Do(context.Background(), Choose(s.Items(), map[string]bool{"zugang:ssh:/root": true}, true), &out)
	if !strings.Contains(out.String(), "✗ SSH-Schlüssel von root") {
		t.Errorf("Symlink: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "/etc/id_ed25519")); err == nil {
		t.Error("durch den Symlink geschrieben")
	}
}

func TestAlteAdresse(t *testing.T) {
	root := t.TempDir()
	put(t, root, "/opt/app/.env", "API=http://203.0.113.180:8080\nNICHT=1203.0.113.180\nAUCH_NICHT=203.0.113.1801\n", 0o600)
	put(t, root, "/opt/app/sub/conf.yml", "a: 1\nhost: 203.0.113.180\n", 0o644)
	put(t, root, "/opt/app/node_modules/x.js", "203.0.113.180", 0o644)
	put(t, root, "/opt/app/db/pg.conf", "203.0.113.180", 0o644)
	put(t, root, "/opt/app/bild.bin", "\x00\x01203.0.113.180", 0o644)
	put(t, root, "/etc/hosts", "203.0.113.180 vps1\n", 0o644)
	put(t, root, "/opt/app/server/logs/latest.log.txt", "203.0.113.180", 0o644)
	put(t, root, "/opt/app/app.log", "203.0.113.180", 0o644)
	put(t, root, "/opt/app/app.log.2.gz", "203.0.113.180", 0o644)
	put(t, root, "/etc/v6", "addr 2a01:4f8::1;\nnicht 2a01:4f8::10\n", 0o644)
	hits, cut := FindAddress(context.Background(), root, []string{"/opt/app", "/opt/app/sub", "/etc"}, []string{"/opt/app/db"}, []string{"203.0.113.180", "2a01:4f8::1"}, DefaultLimits)
	var got []string
	for _, h := range hits {
		got = append(got, fmt.Sprintf("%s:%d", h.Path, h.Line))
	}
	if strings.Join(got, " ") != "/etc/hosts:1 /etc/v6:1 /opt/app/.env:1 /opt/app/sub/conf.yml:2" || cut {
		t.Errorf("Funde %v (abgebrochen %v)", got, cut)
	}
	if _, cut := FindAddress(context.Background(), root, []string{"/opt/app"}, nil, []string{"203.0.113.180"}, Limits{Files: 1, Bytes: 1 << 20, Hits: 10}); !cut {
		t.Error("Grenze greift nicht")
	}
}

// Git-Zugang für einen Nebenserver: nur ~/.ssh (ohne authorized_keys) und
// ~/.gitconfig von root; drüben bleibt Vorhandenes, known_hosts bekommt nur
// fehlende Zeilen.
func TestGitZugang(t *testing.T) {
	s := oldServer(t)
	put(t, s.Root, "/root/.gitconfig", "[user]\n\tname = Server\n", 0o664)
	it, ok := s.GitAccess()
	if !ok {
		t.Fatal("kein Git-Zugang")
	}
	var paths []string
	for _, f := range it.Files {
		paths = append(paths, f.Path+":"+f.How)
	}
	if strings.Join(paths, " ") != "/root/.ssh/id_ed25519:datei /root/.ssh/id_ed25519.pub:datei /root/.ssh/known_hosts:zeilen /root/.gitconfig:datei" ||
		it.Title != "Git-Zugang von root (~/.ssh/id_ed25519, ~/.ssh/id_ed25519.pub, ~/.ssh/known_hosts, ~/.gitconfig)" {
		t.Fatalf("Punkt: %v %q", paths, it.Title)
	}
	if _, ok := (Source{Root: t.TempDir()}).GitAccess(); ok {
		t.Error("ohne Dateien trotzdem ein Punkt")
	}

	neu := t.TempDir()
	fakeIDs(t, neu)
	put(t, neu, "/root/.ssh/known_hosts", "gitlab.com ssh-ed25519 AAAAgl\n", 0o600)
	put(t, neu, "/root/.gitconfig", "[user]\n\tname = Neu\n", 0o644)
	tg := &Target{Root: neu, When: "beim Übernehmen"}
	lv := Level{Items: Strip([]Item{it})}
	if err := CheckGitAccess(&lv); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if res := tg.Do(context.Background(), lv, &out); res.Warn != 1 || !strings.Contains(out.String(), "käme beim Übernehmen dazu") || !strings.Contains(out.String(), "/root/.gitconfig liegt hier schon anders") {
		t.Errorf("Vorschau: %+v\n%s", res, out.String())
	}
	if _, err := os.Stat(filepath.Join(neu, "/root/.ssh/id_ed25519")); err == nil {
		t.Fatal("Vorschau hat geschrieben")
	}
	lv = Level{Apply: true, Items: []Item{it}}
	if err := CheckGitAccess(&lv); err != nil || lv.Items[0].Files[3].Mode != 0o644 {
		t.Fatalf("Prüfen: %v %o", err, lv.Items[0].Files[3].Mode)
	}
	out.Reset()
	tg.Do(context.Background(), lv, &out)
	if read(t, neu, "/root/.ssh/id_ed25519") != "PRIVAT\n" || read(t, neu, "/root/.ssh/known_hosts") != "gitlab.com ssh-ed25519 AAAAgl\ngithub.com ssh-ed25519 AAAAgh\n" ||
		read(t, neu, "/root/.gitconfig") != "[user]\n\tname = Neu\n" {
		t.Errorf("übernommen:\n%s", out.String())
	}
	if fi, _ := os.Stat(filepath.Join(neu, "/root/.ssh/id_ed25519")); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("Rechte: %v", fi)
	}

	// Mehr als Git-Zugang nimmt der Nebenserver nicht an.
	bad := func(name string, change func(it *Item)) {
		x, _ := s.GitAccess()
		x.Files = append([]File(nil), x.Files...)
		change(&x)
		if err := CheckGitAccess(&Level{Items: []Item{x}}); err == nil {
			t.Errorf("%s: angenommen", name)
		}
	}
	bad("authorized_keys", func(it *Item) { it.Files[0].Path = "/root/.ssh/authorized_keys" })
	bad("rc", func(it *Item) { it.Files[0].Path = "/root/.ssh/rc" })
	bad("anderer Ordner", func(it *Item) { it.Files[0].Path = "/etc/cron.d/x" })
	bad("Unterordner", func(it *Item) { it.Files[0].Path = "/root/.ssh/../.bashrc" })
	bad("anderer Benutzer", func(it *Item) { it.Files[0].Owner = "demo" })
	bad("Dienst", func(it *Item) { it.Units = []string{"x.service"} })
	bad("known_hosts als Datei", func(it *Item) { it.Files[2].How = HowFile })
	bad("setuid", func(it *Item) { it.Files[0].Mode = 0o4755 })
	if err := CheckGitAccess(&Level{}); err == nil {
		t.Error("leer angenommen")
	}
}

// Auf Servern mit einem Benutzer wie debian statt root bekommt auch er den
// Git-Zugang; wer kein sudo hat oder kein Benutzer unter /home ist, nicht.
func TestGitZugangFuerBenutzerMitSudo(t *testing.T) {
	it, ok := oldServer(t).GitAccess()
	if !ok {
		t.Fatal("kein Git-Zugang")
	}
	neu := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	put(t, neu, "/etc/passwd", fmt.Sprintf("root:x:0:0::/root:/bin/bash\ndebian:x:%d:%d::/home/debian:/bin/bash\nanna:x:1001:1001::/home/anna:/bin/bash\nsvc:x:900:900::/var/lib/svc:/bin/sh\nweg:x:1002:1002::/home/weg:/bin/bash\n", uid+1000000, gid), 0o644)
	put(t, neu, "/etc/group", fmt.Sprintf("root:x:0:\nsudo:x:27:debian,svc,weg\ndebian:x:%d:\nanna:x:1001:\n", gid), 0o644)
	put(t, neu, "/home/debian/.profile", "", 0o644)
	put(t, neu, "/home/anna/.profile", "", 0o644)
	got := GitAccessForAdmins(neu, it)
	if len(got) != 1 {
		t.Fatalf("%d Punkte: %+v", len(got), got)
	}
	d := got[0]
	if !strings.HasPrefix(d.Title, "Git-Zugang von debian (~/.ssh/id_ed25519") || d.Users[0] != "debian" || len(d.Files) != len(it.Files) {
		t.Fatalf("Punkt: %+v", d)
	}
	for i, f := range d.Files {
		if !strings.HasPrefix(f.Path, "/home/debian/.ssh/") || f.Owner != "debian" || f.Mode != it.Files[i].Mode || f.Hash != it.Files[i].Hash {
			t.Errorf("Datei: %+v", f)
		}
	}
	if it.Files[0].Path != "/root/.ssh/id_ed25519" || it.Users[0] != "root" {
		t.Error("der Punkt von root hat sich geändert")
	}
	if GitAccessForAdmins(t.TempDir(), it) != nil {
		t.Error("ohne /etc/group trotzdem ein Punkt")
	}
}

// Pfade zu /root/.ssh könnte der Benutzer nicht lesen; seine config zeigt
// auf die eigenen Dateien. Vorschau (ohne Inhalt) und Übernahme sagen
// dasselbe, auch beim zweiten Mal.
func TestGitZugangPfadeFuerBenutzerMitSudo(t *testing.T) {
	alt := Source{Root: t.TempDir()}
	fakeIDs(t, alt.Root)
	cfg := "Host github.com\n  IdentityFile /root/.ssh/deploy\n  UserKnownHostsFile ~/.ssh/known_hosts\n"
	put(t, alt.Root, "/root/.ssh/deploy", "PRIVAT\n", 0o600)
	put(t, alt.Root, "/root/.ssh/config", cfg, 0o600)
	put(t, alt.Root, "/root/.gitconfig", "[core]\n\tsshCommand = ssh -i /root/.ssh/deploy\n", 0o644)
	it, ok := alt.GitAccess()
	if !ok {
		t.Fatal("kein Git-Zugang")
	}
	neu := t.TempDir()
	put(t, neu, "/etc/passwd", fmt.Sprintf("root:x:0:0::/root:/bin/bash\ndebian:x:%d:%d::/home/debian:/bin/bash\n", os.Getuid()+1000000, os.Getgid()), 0o644)
	put(t, neu, "/etc/group", fmt.Sprintf("root:x:0:\nsudo:x:27:debian\ndebian:x:%d:\n", os.Getgid()), 0o644)
	put(t, neu, "/home/debian/.profile", "", 0o644)

	want := map[string]string{
		"/home/debian/.ssh/deploy": "PRIVAT\n",
		"/home/debian/.ssh/config": "Host github.com\n  IdentityFile /home/debian/.ssh/deploy\n  UserKnownHostsFile ~/.ssh/known_hosts\n",
		"/home/debian/.gitconfig":  "[core]\n\tsshCommand = ssh -i /home/debian/.ssh/deploy\n",
	}
	got := GitAccessForAdmins(neu, it)
	if len(got) != 1 || len(got[0].Files) != len(want) {
		t.Fatalf("Punkte: %+v", got)
	}
	for _, f := range got[0].Files {
		if string(f.Data) != want[f.Path] || f.Hash != hashOf(f.Data) {
			t.Errorf("%s: %q", f.Path, f.Data)
		}
		put(t, neu, f.Path, string(f.Data), os.FileMode(f.Mode))
	}
	if string(it.Files[1].Data) != cfg {
		t.Error("die config von root hat sich geändert")
	}
	// Vorschau, wenn alles schon da ist: gleich, keine Abweichung.
	for _, f := range GitAccessForAdmins(neu, Strip([]Item{it})[0])[0].Files {
		if f.Hash != hashOf([]byte(want[f.Path])) {
			t.Errorf("Vorschau hält %s für anders", f.Path)
		}
	}
	// Ein Inhalt, der nicht zur Prüfsumme passt, bleibt unverändert und
	// fällt beim Übernehmen durch.
	bad := it
	bad.Files = append([]File(nil), it.Files...)
	bad.Files[1].Hash = "falsch"
	if f := GitAccessForAdmins(neu, bad)[0].Files[1]; f.Hash != "falsch" || string(f.Data) != cfg {
		t.Errorf("falsche Prüfsumme: %+v", f)
	}
}

// sshKey macht ein Schlüsselpaar: privat (OpenSSH-Format) und öffentlich
// (Zeile für authorized_keys).
func sshKey(t *testing.T) (string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(blk)), string(ssh.MarshalAuthorizedKey(pk))
}

func TestGitZugangPlan(t *testing.T) {
	s := Source{Root: t.TempDir()}
	fakeIDs(t, s.Root)
	privA, pubA := sshKey(t)
	privB, pubB := sshKey(t)
	privC, _ := sshKey(t)
	put(t, s.Root, "/root/.ssh/id_ed25519", privA, 0o600)
	put(t, s.Root, "/root/.ssh/id_ed25519.pub", pubA, 0o644)
	put(t, s.Root, "/root/.ssh/deploy", privB, 0o600) // ohne .pub, nur über config
	put(t, s.Root, "/root/.ssh/fremd", privC, 0o600)  // weder .pub noch config: bleibt
	put(t, s.Root, "/root/.ssh/config", "Host github.com\n  IdentityFile ~/.ssh/deploy\n  IdentityFile=/opt/keys/gh\nHost x\n\tidentityfile %d/.ssh/authorized_keys\n  IdentityFile ~/.ssh/fehlt\n", 0o600)
	put(t, s.Root, "/root/.ssh/authorized_keys", "# Anmeldung\nkaputt\n"+pubB, 0o600)

	p := s.GitPlan()
	if got := strings.Join(p.Shown, " "); got != "~/.ssh/id_ed25519 ~/.ssh/id_ed25519.pub ~/.ssh/deploy ~/.ssh/config" {
		t.Errorf("Dateien: %s", got)
	}
	// deploy meldet sich hier als root an (öffentlicher Teil aus dem
	// privaten Schlüssel, weil die .pub fehlt).
	if strings.Join(p.Login, " ") != "~/.ssh/deploy" {
		t.Errorf("Anmeldung: %v", p.Login)
	}
	if len(p.Notes) != 2 || !strings.Contains(p.Notes[0], "/opt/keys/gh") || !strings.Contains(p.Notes[1], "%d/.ssh/authorized_keys") {
		t.Errorf("Hinweise: %q", p.Notes)
	}
	it, ok := s.GitAccess()
	if !ok || len(it.Files) != 4 || it.Title != GitAccessTitle(p.Shown) {
		t.Fatalf("Punkt: %v %+v", ok, it.Title)
	}
	if err := CheckGitAccess(&Level{Items: []Item{it}}); err != nil {
		t.Errorf("Prüfen: %v", err)
	}
	// Steht der Schlüssel mit .pub in authorized_keys, zählt er auch.
	put(t, s.Root, "/root/.ssh/authorized_keys2", pubA, 0o600)
	if got := strings.Join(s.GitPlan().Login, " "); got != "~/.ssh/id_ed25519 ~/.ssh/deploy" {
		t.Errorf("Anmeldung mit authorized_keys2: %s", got)
	}
	if names, notes := identityFiles([]byte("IdentityFile none\n# IdentityFile ~/.ssh/x\nIdentityFile \"~/.ssh/mit leer\"\n")); len(names) != 1 || names[0] != "mit leer" || len(notes) != 0 {
		t.Errorf("config: %q %q", names, notes)
	}
}
