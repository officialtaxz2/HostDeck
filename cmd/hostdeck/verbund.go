package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/melden"
	"github.com/officialtaxz2/hostdeck/internal/ort"
	"github.com/officialtaxz2/hostdeck/internal/outdir"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/remote"
	"github.com/officialtaxz2/hostdeck/internal/restore"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
	"github.com/officialtaxz2/hostdeck/internal/update"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// Mehrere Server: die Teile auf der Seite des Programms. Der Hauptserver
// koppelt Nebenserver (mit Root-Passwort oder mit Befehl) und hält die
// Verbindungen; ein Nebenserver bedient mit „hostdeck gespraech“ die
// Aufträge des Hauptservers.

// ---------- dieser Rechner ----------

// machineHello beschreibt diesen Rechner für Hallo und Kurzstand.
func machineHello() verbund.Hello {
	host, _ := os.Hostname()
	return verbund.Hello{Arch: runtime.GOARCH, Host: host, MachineID: readMachineID(), System: osRelease("/etc/os-release")}
}

func readMachineID() string {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// osRelease liest PRETTY_NAME, etwa „Debian GNU/Linux 13 (trixie)“.
func osRelease(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

// selfName ist der Vorschlag für den Namen des Hauptservers.
func selfName() string {
	host, _ := os.Hostname()
	if n := verbund.CleanName(host); verbund.ValidName(n) {
		return n
	}
	return "hauptserver"
}

// ---------- hostdeck gespraech (Nebenserver) ----------

// gespraechCmd ist der feste Befehl hinter dem Schlüssel des Hauptservers:
// HTTP über Ein- und Ausgabe der SSH-Sitzung, weitergereicht an den Dienst.
func gespraechCmd(ctx context.Context, stdin io.Reader, stdout io.WriteCloser, stderr io.Writer) int {
	signal.Ignore(syscall.SIGPIPE, syscall.SIGHUP)
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "hostdeck gespraech läuft nur als fester Befehl hinter dem Schlüssel des Hauptservers (root).")
		return 2
	}
	g := &verbund.Gespraech{Socket: ort.DienstSocket, DataDir: ort.DataDir, Version: version, Base: machineHello, Stale: replacedSince()}
	conn := verbund.PipeConn(stdin, stdout, nil)
	if err := verbund.ServeConn(ctx, g.Handler(), conn); err != nil {
		fmt.Fprintf(stderr, "Fehler: %v\n", err)
		return 1
	}
	return 0
}

// replacedSince merkt sich das laufende Programm und sagt später, ob auf der
// Platte inzwischen ein anderes liegt (Update eingespielt oder entfernt).
func replacedSince() func() bool {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	start, err := os.Stat(exe)
	if err != nil {
		return nil
	}
	return func() bool {
		now, err := os.Stat(exe)
		return err != nil || !os.SameFile(start, now)
	}
}

// ---------- Nebenserver einrichten ----------

// nebenSetup macht diesen Server zum Nebenserver eines Hauptservers. Beide
// Wege (Browser mit Passwort und Befehl mit Einmal-Code) enden hier.
type nebenSetup struct {
	Haupt string // Name des Hauptservers
	Name  string // Name dieses Servers dort
	Key   string // öffentlicher Schlüssel des Hauptservers (authorized_keys, ohne Optionen)
	Base  string // https://… des Leitstands; leer: unbekannt
	Code  string // Prüfsumme des Einmal-Codes (Weg mit Befehl); leer: sofort bestätigt

	DataDir  string // /var/lib/hostdeck
	Keys     string // /root/.ssh/authorized_keys
	StateDir string // /root/.hostdeck (Backup-Passwort)
	// Install richtet HostDeck als Dienst ein (Weboberfläche nur für den
	// Notausgang). SSHD liefert die Ausgabe von sshd -T.
	Install func(ctx context.Context) error
	SSHD    func(ctx context.Context) (string, error)
	// Discover startet die erste Bestandsaufnahme im Dienst, wenn es noch
	// keine gibt: Ohne sie lässt sich der Server im Leitstand nicht
	// bedienen. nil: keine.
	Discover func(ctx context.Context) error
	// Docker richtet Docker samt Compose ein, wenn es fehlt: Ohne Docker
	// lässt sich auf dem Nebenserver nichts bedienen oder hinverschieben.
	// nil: nicht prüfen.
	Docker     *dockerSetup
	needDocker string // was fehlt; leer: Docker läuft schon
	// Caddy richtet Caddy als Dienst ein, wenn es fehlt: Ohne Caddy ziehen
	// keine Domains hierher um. nil: nicht prüfen.
	Caddy        *caddySetup
	needCaddy    string // was fehlt; leer: Caddy läuft schon
	caddyBlocked string // warum HostDeck Caddy nicht einrichtet
	caddyOrder   bool   // Caddy läuft, ist aber noch nicht geordnet
	Now          func() time.Time
	Out          io.Writer
}

func (s *nebenSetup) printf(format string, args ...any) { fmt.Fprintf(s.Out, format, args...) }

// pub prüft den Schlüssel des Hauptservers.
func (s *nebenSetup) pub() (ssh.PublicKey, error) {
	k, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(s.Key))
	if err != nil || len(opts) > 0 || len(strings.TrimSpace(string(rest))) > 0 {
		return nil, errors.New("der Schlüssel des Hauptservers ist ungültig")
	}
	return k, nil
}

// check sagt, ob dieser Server Nebenserver werden kann. Er ändert nichts.
func (s *nebenSetup) check(ctx context.Context) error {
	if !verbund.ValidName(s.Haupt) || !verbund.ValidName(s.Name) {
		return errors.New("Name des Hauptservers oder dieses Servers ungültig")
	}
	if _, err := s.pub(); err != nil {
		return err
	}
	if n := verbund.LoadNeben(s.DataDir); n != nil && n.Haupt != s.Haupt {
		return fmt.Errorf("dieser Server ist schon mit dem Hauptserver %s gekoppelt. Entkopple ihn zuerst dort im Leitstand (Seite Server) oder hier: sudo hostdeck entkoppeln", n.Haupt)
	}
	if l, err := (&verbund.Store{Dir: filepath.Join(s.DataDir, verbund.Dir)}).Servers(); err == nil && len(l) > 0 {
		return fmt.Errorf("dieser Server ist selbst Hauptserver für %d Server. Ein Hauptserver kann nicht Nebenserver werden", len(l))
	}
	if _, err := os.Stat(filepath.Join(s.DataDir, ort.AccessFile)); err == nil {
		where := ""
		if st, _ := loadAccess(s.DataDir); st != nil {
			where = " (https://" + st.Domain + ")"
		}
		return fmt.Errorf("der Leitstand dieses Servers ist von außen freigeschaltet%s. Ein Nebenserver wird nur über den Hauptserver bedient: zuerst hier zurücknehmen mit sudo hostdeck freischalten --zuruecknehmen", where)
	}
	if loadCopy(s.DataDir) != nil {
		return errors.New("auf diesem Server steht eine Probe-Kopie eines Leitstands. Entferne sie zuerst im Leitstand des alten Servers (Seite Umzug)")
	}
	if s.SSHD != nil {
		out, err := s.SSHD(ctx)
		if err == nil {
			cfg := sshdValues(out)
			if v := cfg["permitrootlogin"]; v == "no" {
				return errors.New("sshd erlaubt root keine Anmeldung (PermitRootLogin no). Der Hauptserver meldet sich nach dem Koppeln als root an, nur mit seinem Schlüssel und nur für einen festen Befehl. Erlaube auf diesem Server genau das und kopple dann noch einmal; mit Passwort bleibt root gesperrt: echo 'PermitRootLogin forced-commands-only' | sudo tee /etc/ssh/sshd_config.d/00-hostdeck.conf && sudo systemctl reload ssh")
			}
			if why := sshdDeniesRoot(out, rootGroups()); why != "" {
				return fmt.Errorf("sshd lässt root nicht herein (%s). Der Hauptserver meldet sich nach dem Koppeln als root an, nur mit seinem Schlüssel und nur für einen festen Befehl: root in /etc/ssh/sshd_config dort zulassen, SSH neu laden und dann noch einmal koppeln", why)
			}
			if v := cfg["pubkeyauthentication"]; v == "no" {
				return errors.New("sshd erlaubt keine Anmeldung mit Schlüssel (PubkeyAuthentication no). Bitte in /etc/ssh/sshd_config auf yes setzen und SSH neu laden")
			}
			if files, raw := sshdKeyFiles(out, filepath.Dir(filepath.Dir(s.Keys))); raw != "" && !slices.Contains(files, s.Keys) {
				return fmt.Errorf("sshd liest die Schlüssel von root nicht aus %s (AuthorizedKeysFile %s). Dort trägt HostDeck den Schlüssel des Hauptservers ein: in /etc/ssh/sshd_config „AuthorizedKeysFile .ssh/authorized_keys“ ergänzen und SSH neu laden", s.Keys, raw)
			}
		}
	}
	return nil
}

// sshdKeyFiles liest aus der Ausgabe von sshd -T, aus welchen Dateien sshd
// die Schlüssel von root liest (home: dessen Heimatordner). raw ist der
// Wert wie in der Ausgabe; leer: Die Zeile fehlt.
func sshdKeyFiles(out, home string) (files []string, raw string) {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || !strings.EqualFold(f[0], "authorizedkeysfile") {
			continue
		}
		raw = strings.Join(f[1:], " ")
		for _, p := range f[1:] {
			p = strings.NewReplacer("%h", home, "%u", "root", "%U", "0", "%%", "%").Replace(p)
			if !filepath.IsAbs(p) {
				p = filepath.Join(home, p)
			}
			files = append(files, filepath.Clean(p))
		}
	}
	return files, raw
}

// sshdDeniesRoot nennt die Zeile aus der Ausgabe von sshd -T, die root
// aussperrt, etwa „AllowUsers debian“ auf Servern, die nur einen Benutzer
// mit sudo vorsehen; leer: keine. groups sind die Gruppen von root; ohne
// sie zählen AllowGroups und DenyGroups nicht. Muster mit @Rechner sperren
// nicht, weil hier niemand weiß, von welcher Adresse der Hauptserver kommt.
// Ein „!“ davor ist in diesen Listen für sshd kein „nicht“, nur ein Zeichen.
func sshdDeniesRoot(out string, groups []string) string {
	lists := map[string][]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			k := strings.ToLower(f[0])
			lists[k] = append(lists[k], f[1:]...)
		}
	}
	root := []string{"root"}
	for _, k := range []struct {
		name  string
		names []string
		deny  bool
	}{{"DenyUsers", root, true}, {"AllowUsers", root, false}, {"DenyGroups", groups, true}, {"AllowGroups", groups, false}} {
		list := lists[strings.ToLower(k.name)]
		if len(list) == 0 || len(k.names) == 0 {
			continue
		}
		hit := ""
		for _, p := range list {
			name, host, _ := strings.Cut(p, "@")
			if k.deny && host != "" {
				continue
			}
			if slices.ContainsFunc(k.names, func(n string) bool { ok, _ := path.Match(name, n); return ok }) {
				hit = p
				break
			}
		}
		if k.deny && hit != "" {
			return k.name + " " + hit
		}
		if !k.deny && hit == "" {
			return k.name + " " + strings.Join(list, " ")
		}
	}
	return ""
}

// rootGroups sind die Namen der Gruppen, in denen root hier ist; leer, wenn
// sie sich nicht lesen lassen.
func rootGroups() []string {
	u, err := user.Lookup("root")
	if err != nil {
		return nil
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil
	}
	var out []string
	for _, id := range ids {
		if g, err := user.LookupGroupId(id); err == nil {
			out = append(out, g.Name)
		}
	}
	return out
}

// sshdValues liest die Ausgabe von sshd -T.
func sshdValues(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			m[strings.ToLower(f[0])] = strings.ToLower(f[1])
		}
	}
	return m
}

// plan beschreibt, was apply tut.
func (s *nebenSetup) plan() []string {
	p := []string{
		"HostDeck als Dienst einrichten oder auf Version " + version + " bringen; die Weboberfläche nur für den Notausgang, nie von außen erreichbar",
		"Markierung: Nebenserver von " + s.Haupt + " (Name dort: " + s.Name + ")",
	}
	if _, err := os.Stat(backupPasswordFile(s.StateDir)); errors.Is(err, fs.ErrNotExist) {
		p = append(p, "Backup-Passwort anlegen (du siehst es danach im Leitstand)")
	}
	if s.needDocker != "" {
		p = append(p, dockerPlan(s.needDocker))
	}
	if s.needCaddy != "" && s.caddyBlocked == "" {
		p = append(p, caddyPlan(s.needCaddy))
	}
	p = append(p, "Schlüssel von "+s.Haupt+" in "+s.Keys+" eintragen, mit restrict und festem Befehl „"+verbund.GespraechCommand+"“: keine Shell, keine Weiterleitung, kein Agent")
	return p
}

// apply richtet den Nebenserver ein. Die Schlüssel-Zeile kommt zuletzt:
// Erst wenn alles steht, kann der Hauptserver sich verbinden.
func (s *nebenSetup) apply(ctx context.Context) error {
	pub, err := s.pub()
	if err != nil {
		return err
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	n := &verbund.Neben{Haupt: s.Haupt, Name: s.Name, Key: ssh.FingerprintSHA256(pub), Since: now(), Code: s.Code, Base: s.Base}
	if err := verbund.SaveNeben(s.DataDir, n); err != nil {
		return fmt.Errorf("Markierung: %v", err)
	}
	s.printf("  ✓ Markierung: Nebenserver von %s\n", s.Haupt)
	if s.Install != nil {
		s.printf("  HostDeck als Dienst einrichten …\n")
		if err := s.Install(ctx); err != nil {
			return fmt.Errorf("HostDeck einrichten: %v", err)
		}
		s.printf("  ✓ HostDeck %s läuft als Dienst (Weboberfläche nur für den Notausgang)\n", version)
	}
	if s.needDocker != "" && s.Docker != nil {
		s.printf("  Docker einrichten …\n")
		// Scheitert es, bleibt die Kopplung: Docker lässt sich später im
		// Leitstand nachholen.
		if err := s.Docker.setup(ctx, s.Out); err != nil {
			s.printf("  ! Docker: %v. Nachholen im Leitstand des Hauptservers: Übersicht, Spalte %s, „Docker einrichten“\n", err, s.Name)
		}
	}
	if s.needCaddy != "" && s.caddyBlocked == "" && s.Caddy != nil {
		s.printf("  Caddy einrichten …\n")
		// Wie bei Docker: Scheitert es, bleibt die Kopplung.
		if err := s.Caddy.setup(ctx, s.Out); err != nil {
			s.printf("  ! Caddy: %v. Nachholen im Leitstand des Hauptservers: %s wählen, Seite Domains, „Caddy einrichten“\n", err, s.Name)
		}
	}
	created, err := ensureBackupPassword(s.StateDir, filepath.Join(s.DataDir, ort.BackupRepo))
	switch {
	case err != nil:
		s.printf("  ! Backup-Passwort: %v\n", err)
	case created:
		s.printf("  ✓ Backup-Passwort angelegt; du siehst es im Leitstand unter Server › %s\n", s.Name)
	}
	if err := verbund.AddKey(s.Keys, verbund.AuthorizedLine(pub, s.Haupt)); err != nil {
		return fmt.Errorf("Schlüssel eintragen: %v", err)
	}
	s.printf("  ✓ Schlüssel von %s eingetragen (nur „hostdeck gespraech“)\n", s.Haupt)
	if _, err := os.Stat(filepath.Join(s.DataDir, filepath.Base(ort.ResultDir), "inventory.json")); errors.Is(err, fs.ErrNotExist) && s.Discover != nil {
		if err := s.Discover(ctx); err != nil {
			s.printf("  ! Erste Bestandsaufnahme: %v (sie läuft sonst heute Nacht)\n", err)
		} else {
			s.printf("  ✓ Erste Bestandsaufnahme startet gleich im Hintergrund\n")
		}
	}
	way := "mit Passwort"
	if s.Code != "" {
		way = "mit Befehl"
	}
	_ = (&protokoll.Log{File: filepath.Join(s.DataDir, ort.JournalFile)}).Add(protokoll.Entry{Kind: protokoll.Verbund,
		Text: "Als Nebenserver " + s.Name + " mit " + s.Haupt + " gekoppelt (" + way + ", Schlüssel " + n.Key + ")", Addr: dienst.AdminAddr})
	return nil
}

// ensureBackupPassword legt ein Backup-Passwort an, wenn es keins gibt
// und noch keine Backups im Ordner liegen. Es gilt als nicht notiert,
// bis du es im Leitstand oder am Server bestätigst.
func ensureBackupPassword(stateDir, repo string) (bool, error) {
	pw := backupPasswordFile(stateDir)
	backup.RemoveDanglingPassword(pw)
	if _, err := os.Stat(pw); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(repo, "config")); err == nil {
		return false, fmt.Errorf("im Backup-Ordner %s liegen schon Backups, aber das Passwort dazu fehlt in %s", repo, pw)
	}
	np, err := backup.NewPassword()
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return false, err
	}
	if err := outdir.WritePrivate(backup.UnconfirmedPath(pw), nil); err != nil {
		return false, err
	}
	if err := outdir.WritePrivate(pw, []byte(np+"\n")); err != nil {
		os.Remove(backup.UnconfirmedPath(pw))
		return false, err
	}
	return true, nil
}

// hostKeys liefert die Fingerabdrücke der SSH-Schlüssel dieses Servers.
func hostKeys(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "ssh_host_*_key.pub"))
	sort.Strings(files)
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		k, _, _, _, err := ssh.ParseAuthorizedKey(b)
		if err != nil {
			continue
		}
		out = append(out, ssh.FingerprintSHA256(k)+" ("+k.Type()+")")
	}
	return out
}

func systemNebenSetup(w io.Writer) (*nebenSetup, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	in, err := systemInstaller(io.Discard)
	if err != nil {
		return nil, err
	}
	return &nebenSetup{
		DataDir: ort.DataDir, Keys: verbund.RootKeys, StateDir: dir, Out: w,
		Install: in.install,
		Docker:  &dockerSetup{},
		Caddy:   &caddySetup{},
		Discover: func(ctx context.Context) error {
			// Der Dienst startet nach dem Einrichten gerade neu.
			c := dienst.NewClient(ort.DienstSocket)
			var err error
			for i := 0; i < 20; i++ {
				var se *dienst.StatusError
				if err = c.StartDiscover(ctx); err == nil || errors.As(err, &se) {
					return err
				}
				time.Sleep(500 * time.Millisecond)
			}
			return err
		},
		SSHD: func(ctx context.Context) (string, error) {
			out, err := exec.CommandContext(ctx, "sh", "-c", "sshd -T 2>/dev/null || /usr/sbin/sshd -T 2>/dev/null").Output()
			return string(out), err
		},
	}, nil
}

// pairAgentCmd ist die Aktion nebenserver-koppeln des Agenten (Weg im
// Browser): Vorschau, Rückfrage, Einrichten.
func pairAgentCmd(ctx context.Context, cfg remote.Config, in backup.Input, w io.Writer) int {
	if os.Geteuid() != 0 {
		fmt.Fprintln(w, "  ✗ Dafür braucht HostDeck root.")
		return restore.ExitBlocked
	}
	if fi, err := os.Stat("/run/systemd/system"); err != nil || !fi.IsDir() {
		fmt.Fprintln(w, "  ✗ Auf diesem Server läuft kein systemd; HostDeck als Dienst braucht systemd.")
		return restore.ExitBlocked
	}
	if cfg.Pair == nil {
		fmt.Fprintln(w, "  ✗ Angaben zum Koppeln fehlen.")
		return restore.ExitBlocked
	}
	s, err := systemNebenSetup(w)
	if err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitBlocked
	}
	s.Haupt, s.Name, s.Key, s.Base = cfg.Pair.Haupt, cfg.Pair.Name, cfg.Pair.Key, cfg.Pair.Base
	return runNebenSetup(ctx, s, in, w)
}

func runNebenSetup(ctx context.Context, s *nebenSetup, in backup.Input, w io.Writer) int {
	lock, ok := takeLauf("Als Nebenserver koppeln", w)
	if !ok {
		return restore.ExitBlocked
	}
	defer lock.Release()
	if err := s.check(ctx); err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitBlocked
	}
	if s.Docker != nil {
		if _, err := s.Docker.Ready(ctx); err != nil {
			s.needDocker = err.Error()
		}
	}
	if s.Caddy != nil {
		if s.needCaddy = s.Caddy.Missing(ctx); s.needCaddy != "" {
			s.caddyBlocked = s.Caddy.Blocked(ctx)
		} else {
			s.caddyOrder = s.Caddy.Unordered(ctx)
		}
	}
	fmt.Fprintf(w, "\nVorschau: Das passiert auf diesem Server\n")
	for _, p := range s.plan() {
		fmt.Fprintf(w, "  · %s\n", p)
	}
	switch {
	case s.caddyBlocked != "":
		fmt.Fprintf(w, "  ! Caddy: %s. Domains ziehen erst hierher um, wenn Caddy hier läuft.\n", s.caddyBlocked)
	case s.caddyOrder:
		fmt.Fprintf(w, "  ! Caddy: %s.\n", caddyOrderHint)
	}
	fmt.Fprintln(w, "  Projekte, Container und ein schon laufendes Caddy bleiben, wie sie sind.")
	if in != nil {
		ans, err := in.Ask(ctx, backup.Question{
			Text: "Jetzt koppeln? Tippe ja:",
			Note: "Danach steuert " + s.Haupt + " diesen Server über den eingeschränkten Schlüssel. Entkoppeln geht jederzeit im Leitstand oder hier mit sudo hostdeck entkoppeln.",
			Choices: []backup.Choice{
				{Label: "Jetzt koppeln", Answer: "ja"},
				{Label: "Abbrechen", Answer: "nein"},
			},
		})
		if err != nil || !strings.EqualFold(strings.TrimSpace(ans), "ja") {
			fmt.Fprintln(w, "  Abgebrochen; nichts geändert.")
			return restore.ExitBlocked
		}
	}
	fmt.Fprintln(w)
	if err := s.apply(ctx); err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitFailed
	}
	return restore.ExitOK
}

// nebenserverCmd ist der Weg mit Befehl: Das Installationsskript ruft
// „hostdeck nebenserver“ mit Name, Schlüssel und Einmal-Code auf.
func nebenserverCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("nebenserver", flag.ContinueOnError)
	fl.SetOutput(stderr)
	haupt := fl.String("hauptserver", "", "")
	name := fl.String("name", "", "")
	key := fl.String("schluessel", "", "")
	code := fl.String("code", "", "")
	base := fl.String("leitstand", "", "")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "hostdeck nebenserver läuft auf dem Server als root (über den Befehl aus dem Leitstand).")
		return 2
	}
	if *haupt == "" || *name == "" || *key == "" || *code == "" {
		fmt.Fprintln(stderr, "Aufruf: sudo hostdeck nebenserver --hauptserver NAME --name NAME --schluessel 'ssh-ed25519 …' --code XXXX-XXXX-XXXX\nDen ganzen Befehl zeigt der Leitstand des Hauptservers unter Server › Server hinzufügen › Mit Befehl.")
		return 2
	}
	if *base != "" && !strings.HasPrefix(*base, "https://") {
		fmt.Fprintln(stderr, "--leitstand muss mit https:// beginnen.")
		return 2
	}
	s, err := systemNebenSetup(stdout)
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %v\n", err)
		return 1
	}
	s.Haupt, s.Name, s.Key, s.Base, s.Code = *haupt, *name, *key, *base, verbund.HashCode(*code)
	fmt.Fprintf(stdout, "Koppeln als Nebenserver %s von %s\n", *name, *haupt)
	if c := runNebenSetup(ctx, s, nil, stdout); c != restore.ExitOK {
		return 1
	}
	fmt.Fprintf(stdout, "\nFertig. Jetzt im Leitstand von %s bei %s auf „Verbinden“ klicken.\n", *haupt, *name)
	if keys := hostKeys("/etc/ssh"); len(keys) > 0 {
		fmt.Fprintln(stdout, "Der Leitstand zeigt dabei den Fingerabdruck dieses Servers; er muss einer von diesen sein:")
		for _, k := range keys {
			fmt.Fprintf(stdout, "  %s\n", k)
		}
	}
	return 0
}

// entkoppelnCmd entkoppelt einen Nebenserver am Server selbst.
func entkoppelnCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("entkoppeln", flag.ContinueOnError)
	fl.SetOutput(stderr)
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "hostdeck entkoppeln braucht root: sudo hostdeck entkoppeln")
		return 2
	}
	n := verbund.LoadNeben(ort.DataDir)
	if n == nil {
		k, _ := verbund.RemoveKeys(verbund.RootKeys)
		if k > 0 {
			fmt.Fprintf(stdout, "Dieser Server war mit keinem Hauptserver gekoppelt; %d alte Schlüssel-Zeile(n) von HostDeck entfernt.\n", k)
			return 0
		}
		fmt.Fprintln(stdout, "Dieser Server ist mit keinem Hauptserver gekoppelt. Nichts zu tun.")
		return 0
	}
	side := &nebenSide{DataDir: ort.DataDir, Keys: verbund.RootKeys}
	msg, err := side.leave()
	if err != nil {
		fmt.Fprintf(stderr, "Fehler: %v\n", err)
		return 1
	}
	(&protokoll.Log{File: filepath.Join(ort.DataDir, ort.JournalFile)}).Add(protokoll.Entry{Kind: protokoll.Verbund, Text: "Am Server entkoppelt von " + n.Haupt + ". " + msg, Addr: dienst.AdminAddr})
	fmt.Fprintf(stdout, "Entkoppelt von %s. %s\nIm Leitstand von %s erscheint der Server jetzt als nicht erreichbar; dort unter Server › Entkoppeln aus der Liste nehmen.\nHostDeck bleibt hier eingerichtet; ganz entfernen: sudo hostdeck deinstallieren\n", n.Haupt, msg, n.Haupt)
	// Den Dienst neu starten, damit er die übernommenen Mitteilungen
	// vergisst; Fehler sind hier nicht schlimm.
	_ = exec.CommandContext(ctx, "systemctl", "try-restart", ort.UnitDienst).Run()
	return 0
}

// ---------- Nebenserver: Aufträge des Hauptservers ----------

// nebenSide tut auf dem Nebenserver, was der Hauptserver aufträgt.
type nebenSide struct {
	DataDir string
	Keys    string
	Notify  *melden.Service // nil: nur Markierung
	// Remove nimmt HostDeck nach dem Entkoppeln ganz weg (im Hintergrund).
	Remove func() error
}

func (s *nebenSide) Adopt(sh dienst.SharedNotify) error {
	n := verbund.LoadNeben(s.DataDir)
	if n == nil {
		return errors.New("dieser Server ist nicht gekoppelt")
	}
	if sh.Base != "" && !strings.HasPrefix(sh.Base, "https://") {
		return errors.New("Adresse des Leitstands ungültig")
	}
	if sh.Name != "" && !verbund.ValidName(sh.Name) {
		return errors.New("Name ungültig")
	}
	if s.Notify != nil {
		if err := s.Notify.Adopt(sh.Config); err != nil {
			return err
		}
	}
	if (sh.Name != "" && sh.Name != n.Name) || sh.Base != n.Base {
		if sh.Name != "" {
			n.Name = sh.Name
		}
		n.Base = sh.Base
		return verbund.SaveNeben(s.DataDir, n)
	}
	return nil
}

func (s *nebenSide) Leave(remove bool) (string, error) {
	msg, err := s.leave()
	if err != nil {
		return "", err
	}
	if remove && s.Remove != nil {
		if err := s.Remove(); err != nil {
			return msg + " HostDeck ließ sich nicht entfernen: " + err.Error(), nil
		}
		msg += " HostDeck wird jetzt entfernt; die Daten bleiben in " + s.DataDir + "."
	}
	return msg, nil
}

func (s *nebenSide) leave() (string, error) {
	n, err := verbund.RemoveKeys(s.Keys)
	if err != nil {
		return "", fmt.Errorf("Schlüssel-Zeile: %v", err)
	}
	if err := verbund.RemoveNeben(s.DataDir); err != nil {
		return "", err
	}
	if s.Notify != nil {
		_ = s.Notify.Adopt(melden.Config{})
	}
	msg := "Schlüssel des Hauptservers entfernt"
	if n == 0 {
		msg = "Keine Schlüssel-Zeile mehr gefunden"
	}
	return msg + "; dieser Server ist wieder eigenständig.", nil
}

// removeLater nimmt HostDeck in einer eigenen Unit weg: Der Dienst, der das
// anstößt, endet dabei selbst.
func removeLater() error {
	unit := "hostdeck-entfernen-" + strconv.FormatInt(time.Now().Unix(), 10)
	out, err := exec.Command("systemd-run", "--unit="+unit, "--collect", "--no-block", "--quiet", "--on-active=5",
		"--description=HostDeck: nach dem Entkoppeln entfernen", ort.Prog, "deinstallieren", "--ja").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---------- Backup-Passwort im Leitstand (N1) ----------

type backupSecret struct {
	StateDir string // /root/.hostdeck
	Repo     string // Backup-Ordner
}

func (b *backupSecret) Reveal(create bool) (string, bool, bool, error) {
	pw := backupPasswordFile(b.StateDir)
	backup.RemoveDanglingPassword(pw)
	created := false
	data, err := os.ReadFile(pw)
	if errors.Is(err, fs.ErrNotExist) {
		if !create {
			return "", false, false, dienst.ErrNoSecret
		}
		if created, err = ensureBackupPassword(b.StateDir, b.Repo); err != nil {
			return "", false, false, err
		}
		data, err = os.ReadFile(pw)
	}
	if err != nil {
		return "", false, false, err
	}
	_, uerr := os.Stat(backup.UnconfirmedPath(pw))
	return strings.TrimSpace(string(data)), uerr == nil, created, nil
}

func (b *backupSecret) Noted() error {
	pw := backupPasswordFile(b.StateDir)
	if _, err := os.Stat(pw); err != nil {
		return dienst.ErrNoSecret
	}
	err := os.Remove(backup.UnconfirmedPath(pw))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// ---------- Hauptserver: Verbund ----------

// verbundServers ist die Seite Server des Hauptservers.
type verbundServers struct {
	V     *verbund.Verbund
	Store *verbund.Store
	// Moves meldet sich mit Passwort an und bringt HostDeck hinüber (wie
	// beim Probe-Umzug).
	Moves     *serverMoves
	UpdateDir string // aufgehobene Update-Datei des Hauptservers
	Base      func() string
	Now       func() time.Time

	mu     sync.Mutex
	pushed map[string]string // Prüfsumme der zuletzt weitergegebenen Mitteilungen
	notify *melden.Service
	follow *follower // zieht Nebenserver auf die Version dieses Servers nach
}

func (s *verbundServers) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *verbundServers) Self() string {
	if n := s.Store.Self(); n != "" {
		return n
	}
	return selfName()
}

func (s *verbundServers) List() []verbund.Status  { return s.V.List() }
func (s *verbundServers) Offers() []verbund.Offer { return s.Store.Offers() }
func (s *verbundServers) Has(name string) bool    { return s.V.Has(name) }
func (s *verbundServers) Recheck(name string) bool {
	return s.V.Recheck(name)
}
func (s *verbundServers) DropOffer(name string) error { return s.Store.DropOffer(name) }

func (s *verbundServers) Forward(w http.ResponseWriter, r *http.Request, name, from string) {
	s.V.Forward(w, r, name, from)
}

// Open schickt einen internen Auftrag ohne Zeitgrenze (Projekt verschieben).
func (s *verbundServers) Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error) {
	return s.V.Open(ctx, name, method, path, hdr, body)
}

func (s *verbundServers) Key() string {
	if k := s.Store.PublicKey(); k != nil {
		return ssh.FingerprintSHA256(k)
	}
	return ""
}

func (s *verbundServers) base() string {
	if s.Base != nil {
		return s.Base()
	}
	return ""
}

// self legt den eigenen Namen beim ersten Koppeln fest.
func (s *verbundServers) self() (string, error) {
	return s.Store.SetSelf(s.Self())
}

// Pair koppelt mit Adresse und Passwort: anmelden wie beim Probe-Umzug,
// HostDeck hinüberbringen, dort einrichten, dann mit dem Schlüssel neu
// verbinden und das Hallo prüfen.
func (s *verbundServers) Pair(ctx context.Context, req dienst.PairRequest, in backup.Input, w io.Writer) int {
	self, err := s.self()
	if err != nil {
		fmt.Fprintf(w, "✗ %v\n", err)
		return restore.ExitBlocked
	}
	signer, err := s.Store.Signer()
	if err != nil {
		fmt.Fprintf(w, "✗ Schlüssel des Hauptservers: %v\n", err)
		return restore.ExitBlocked
	}
	// Eigene Hülle je Lauf: nur die Texte nennen den Server beim Namen.
	o := s.Moves
	m := &serverMoves{Dir: o.Dir, Exe: o.Exe, Dial: o.Dial, MachineID: o.MachineID, StartWait: o.StartWait, Heartbeat: o.Heartbeat, KeepAlive: o.KeepAlive, Target: req.Name}
	t := dienst.MoveTarget{Host: req.Host, Port: req.Port, User: req.User, Password: req.Password}
	fmt.Fprintf(w, "Verbinde mit %s …\n", t)
	client, err := m.connect(ctx, t, in, w)
	if err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitBlocked
	}
	defer client.Close()
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	cfg := &remote.Config{Action: remote.ActionPair, Pair: &remote.Pair{Haupt: self, Name: req.Name, Key: key, Base: s.base()}}
	code, err := m.agent(ctx, client, moveTakeover, "", "", cfg, in, w)
	if err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitBlocked
	}
	if code != restore.ExitOK {
		return code
	}
	client.Close()
	addr := net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
	fp, typ := m.knownKey(addr)
	return s.finish(ctx, verbund.Server{Name: req.Name, Host: req.Host, Port: req.Port, HostKey: fp, HostKeyType: typ, Way: "passwort"}, "", self, w)
}

// finish verbindet mit dem Schlüssel, prüft das Hallo und trägt den Server
// ein. code ist beim Weg mit Befehl die Prüfsumme des Einmal-Codes.
func (s *verbundServers) finish(ctx context.Context, srv verbund.Server, code, self string, w io.Writer) int {
	fmt.Fprintf(w, "\nVerbinde mit dem eingeschränkten Schlüssel …\n")
	var client *ssh.Client
	var err error
	// sshd liest authorized_keys bei jeder Anmeldung; ein kurzer zweiter
	// Versuch fängt einen Server ab, der gerade neu startet.
	for try := 0; try < 3; try++ {
		if client, err = s.V.Client(ctx, srv); err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitFailed
	}
	defer client.Close()
	var h verbund.Hello
	for try := 0; try < 10; try++ {
		if h, err = verbund.HelloOnce(ctx, client, code); err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	switch {
	case err != nil:
		fmt.Fprintf(w, "  ✗ HostDeck auf %s antwortet nicht über den Schlüssel (%v)\n", srv.Name, err)
		return restore.ExitFailed
	case h.Haupt != self:
		fmt.Fprintf(w, "  ✗ %s ist nicht mit diesem Hauptserver gekoppelt (dort eingetragen: %q)\n", srv.Name, h.Haupt)
		return restore.ExitFailed
	case code != "" && !h.CodeOK && h.Pending:
		fmt.Fprintf(w, "  ✗ Der Einmal-Code passt nicht. Leg den Server neu an und führe den neuen Befehl aus.\n")
		return restore.ExitFailed
	case h.Pending:
		fmt.Fprintf(w, "  ✗ Die Kopplung ist dort noch offen.\n")
		return restore.ExitFailed
	case h.MachineID != "" && h.MachineID == readMachineID():
		fmt.Fprintf(w, "  ✗ %s ist dieser Server selbst.\n", srv.Addr())
		return restore.ExitFailed
	}
	for _, x := range s.V.List() {
		if h.MachineID != "" && x.MachineID == h.MachineID && x.Name != srv.Name {
			fmt.Fprintf(w, "  ! Derselbe Rechner stand schon als %s in der Liste; der Eintrag fällt weg.\n", x.Name)
		}
	}
	srv.MachineID, srv.Arch, srv.Since = h.MachineID, h.Arch, s.now()
	if err := s.Store.Add(srv); err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitFailed
	}
	s.V.Sync()
	fmt.Fprintf(w, "  ✓ %s ist gekoppelt: HostDeck %s, %s, %s (%s)\n", srv.Name, h.Version, h.Host, h.System, h.Arch)
	if h.Protocol != verbund.Protocol {
		fmt.Fprintf(w, "  ! %s hat eine andere Version von HostDeck; bring sie unter Server auf %s.\n", srv.Name, version)
	}
	return restore.ExitOK
}

// Command legt eine Kopplung mit Befehl an.
func (s *verbundServers) Command(name, host string, port int) (dienst.PairCommand, error) {
	self, err := s.self()
	if err != nil {
		return dienst.PairCommand{}, err
	}
	signer, err := s.Store.Signer()
	if err != nil {
		return dienst.PairCommand{}, err
	}
	code, until, err := s.Store.NewOffer(name, host, port)
	if err != nil {
		return dienst.PairCommand{}, err
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return dienst.PairCommand{Command: pairCommandLine(self, name, key, code, s.base()), Code: code, Until: until}, nil
}

// pairCommandLine ist der Befehl für den Nebenserver: das Installations-
// skript dieser Version (es prüft Signatur und Prüfsumme), das HostDeck in
// derselben Version einrichtet und den Server koppelt.
func pairCommandLine(self, name, key, code, base string) string {
	v := strings.TrimPrefix(version, "v")
	args := "--version " + v + " --nebenserver " + name + " --hauptserver " + self + " --code " + code + " --schluessel '" + key + "'"
	if base != "" {
		args += " --leitstand " + base
	}
	return "curl -fsSL https://github.com/officialtaxz2/HostDeck/releases/download/v" + v + "/install.sh | sudo bash -s -- " + args
}

// Connect verbindet eine Kopplung mit Befehl: Fingerabdruck bestätigen,
// mit dem Schlüssel anmelden, Einmal-Code im Hallo.
func (s *verbundServers) Connect(ctx context.Context, name string, in backup.Input, w io.Writer) int {
	o, ok := s.Store.Offer(name)
	if !ok {
		fmt.Fprintf(w, "✗ Für %s gibt es keinen gültigen Befehl mehr.\n", name)
		return restore.ExitBlocked
	}
	self, err := s.self()
	if err != nil {
		fmt.Fprintf(w, "✗ %v\n", err)
		return restore.ExitBlocked
	}
	srv := verbund.Server{Name: name, Host: o.Host, Port: o.Port, Way: "befehl"}
	fmt.Fprintf(w, "Verbinde mit %s …\n", srv.Addr())
	fp, typ, err := s.peekKey(ctx, srv.Addr())
	if err != nil {
		fmt.Fprintf(w, "  ✗ %v\n", err)
		return restore.ExitBlocked
	}
	fmt.Fprintf(w, "  %s meldet sich mit dem Schlüssel %s\n", srv.Addr(), fp)
	ans, err := in.Ask(ctx, backup.Question{
		Text: "Stimmt der Fingerabdruck? Tippe ja:",
		Note: "Der Befehl hat am Ende die Fingerabdrücke des Servers gezeigt. Steht " + fp + " darunter, ist es dein Server. Sonst könnte sich ein anderer Rechner als " + name + " ausgeben: dann abbrechen.",
		Choices: []backup.Choice{
			{Label: "Ja, der Fingerabdruck stimmt", Answer: "ja"},
			{Label: "Abbrechen", Answer: "nein"},
		},
	})
	if err != nil || !strings.EqualFold(strings.TrimSpace(ans), "ja") {
		fmt.Fprintln(w, "  Abgebrochen; der Schlüssel des Servers ist nicht bestätigt.")
		return restore.ExitBlocked
	}
	srv.HostKey, srv.HostKeyType = fp, typ
	return s.finish(ctx, srv, o.Code, self, w)
}

// peekKey holt den Schlüssel eines Servers, ohne sich anzumelden.
func (s *verbundServers) peekKey(ctx context.Context, addr string) (fp, typ string, err error) {
	var key ssh.PublicKey
	m := s.Moves
	_, herr := m.handshake(ctx, addr, &ssh.ClientConfig{
		User: "root",
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			key = k
			return errKeySeen
		},
	})
	if key == nil {
		return "", "", fmt.Errorf("%s ist nicht erreichbar (%v). Stimmen Adresse und Port, und läuft dort SSH?", addr, plainNetErr(herr))
	}
	return ssh.FingerprintSHA256(key), key.Type(), nil
}

// Unpair entkoppelt: drüben Schlüssel-Zeile und Markierung weg (auf Wunsch
// HostDeck ganz), hier aus der Liste.
func (s *verbundServers) Unpair(ctx context.Context, name string, remove bool) (string, error) {
	var msg string
	var out struct {
		Text string `json:"text"`
	}
	err := s.V.Call(ctx, name, http.MethodPost, verbund.InternalPrefix+"entkoppeln", map[string]any{"entfernen": remove}, &out)
	if err != nil {
		msg = name + " war nicht erreichbar (" + err.Error() + "). Dort steht noch die Schlüssel-Zeile; entfernen am Server mit sudo hostdeck entkoppeln."
	} else {
		msg = out.Text
	}
	if _, err := s.Store.Remove(name); err != nil {
		return "", err
	}
	s.mu.Lock()
	delete(s.pushed, name)
	s.mu.Unlock()
	s.V.Sync()
	return msg, nil
}

// ---------- Updates weiterreichen ----------

// keptUpdate ist die aufgehobene Update-Datei des Hauptservers für arch.
func (s *verbundServers) keptUpdate(arch string) (path string, h update.Header, ok bool) {
	path = filepath.Join(s.UpdateDir, "weiter-"+arch+".hdu")
	b, err := os.ReadFile(path + ".kopf")
	if err != nil || json.Unmarshal(b, &h) != nil {
		return "", h, false
	}
	if _, err := os.Stat(path); err != nil {
		return "", h, false
	}
	return path, h, true
}

// Update bringt einen Server auf die Version dieses Servers. Hat er einen
// anderen Prozessor, braucht es die Update-Datei für ihn.
func (s *verbundServers) Update(ctx context.Context, name string) (string, error) {
	st, ok := s.V.Get(name)
	if !ok {
		return "", errors.New("Einen Server „" + name + "“ gibt es hier nicht.")
	}
	arch := st.Arch
	if st.Hello != nil && st.Hello.Arch != "" {
		arch = st.Hello.Arch
	}
	if st.Hello != nil && st.Hello.Version == version {
		return "", errors.New(name + " hat schon Version " + version + ".")
	}
	path, h, ok := s.keptUpdate(arch)
	if !ok || h.Version != version {
		return "", fmt.Errorf("Für %s (%s) liegt hier keine Update-Datei von Version %s. Lade unter Server › %s die Update-Datei mit „%s“ im Namen hoch.", name, arch, version, name, arch)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if _, err := s.V.Upload(ctx, name, f, fi.Size()); err != nil {
		return "", err
	}
	return name + " spielt Version " + version + " ein; die Signatur hat " + name + " selbst geprüft.", nil
}

// Follow: wie es mit dem Nachziehen der Nebenserver steht.
func (s *verbundServers) Follow() map[string]dienst.UpdateFollow {
	if s.follow == nil {
		return nil
	}
	return s.follow.View()
}

// UpdateAll bringt alle Nebenserver, die es brauchen, auf diese Version.
func (s *verbundServers) UpdateAll(ctx context.Context) (string, error) {
	if s.follow == nil {
		return "", errors.New("Nachziehen geht hier nicht.")
	}
	return s.follow.All(ctx)
}

// newFollower baut das Nachziehen für die Nebenserver dieses Servers.
func (s *verbundServers) newFollower(note func(name, text, level string)) *follower {
	return &follower{
		Dir:     s.UpdateDir,
		Version: version,
		List:    s.V.List,
		Kept: func(arch string) (update.Header, bool) {
			_, h, ok := s.keptUpdate(arch)
			return h, ok
		},
		Send: s.Update,
		Note: note,
		Log:  s.V.Log,
	}
}

// keepUpdate hebt eine angenommene Update-Datei für die Nebenserver auf.
// Der Dienst ruft receive mit einem Leser, der dabei mitschreibt.
func keepUpdate(dir string, receive func(ctx context.Context, body io.Reader) (update.Header, error)) func(ctx context.Context, body io.Reader) (update.Header, error) {
	return func(ctx context.Context, body io.Reader) (update.Header, error) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return receive(ctx, body)
		}
		tmp, err := os.CreateTemp(dir, "weiter-*.teil")
		if err != nil {
			return receive(ctx, body)
		}
		defer os.Remove(tmp.Name())
		tee := io.TeeReader(body, tmp)
		h, err := receive(ctx, tee)
		// Was der Empfang nicht gelesen hat, gehört nicht dazu: Die Datei
		// ist nur vollständig, wenn die Signatur sie ganz geprüft hat.
		if cerr := tmp.Close(); err != nil || cerr != nil {
			return h, err
		}
		if h.Arch == "" || strings.ContainsAny(h.Arch, "/\\.") {
			return h, nil
		}
		dst := filepath.Join(dir, "weiter-"+h.Arch+".hdu")
		if os.Rename(tmp.Name(), dst) == nil {
			head, _ := json.Marshal(h)
			_ = outdir.WritePrivate(dst+".kopf", head)
		}
		return h, nil
	}
}

// ---------- Mitteilungen weitergeben ----------

// pushNotify gibt die Mitteilungs-Einstellungen an einen Server weiter,
// wenn sie sich seit dem letzten Mal geändert haben (force: immer).
func (s *verbundServers) pushNotify(ctx context.Context, name string, force bool) {
	if s.notify == nil {
		return
	}
	sh := dienst.SharedNotify{Config: s.notify.Shared(), Base: s.base(), Name: name}
	b, _ := json.Marshal(sh)
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	s.mu.Lock()
	if s.pushed == nil {
		s.pushed = map[string]string{}
	}
	same := s.pushed[name] == h
	s.mu.Unlock()
	if same && !force {
		return
	}
	if err := s.V.Call(ctx, name, http.MethodPost, verbund.InternalPrefix+"mitteilungen", sh, nil); err != nil {
		s.V.Log("Verbund: Mitteilungen an %s: %v", name, err)
		return
	}
	s.mu.Lock()
	s.pushed[name] = h
	s.mu.Unlock()
}

// pushAll gibt geänderte Einstellungen an alle verbundenen Server weiter.
func (s *verbundServers) pushAll(ctx context.Context) {
	for _, st := range s.V.List() {
		if st.State == verbund.StateUp {
			s.pushNotify(ctx, st.Name, false)
		}
	}
}

// ---------- Verdrahtung ----------

// withVerbund richtet im Dienst ein, was zu „Mehrere Server“ gehört:
// auf jedem Server Kurzstand, Backup-Passwort und Nebenserver-Seite, auf
// einem Server ohne Markierung die Liste der Nebenserver.
func withVerbund(ctx context.Context, d *dienst.Dienst, data string, notify *melden.Service, moves *serverMoves, log io.Writer) {
	d.Machine = machineHello
	d.Neben = func() *verbund.Neben { return verbund.LoadNeben(data) }
	if dir, err := stateDir(); err == nil {
		d.Secret = &backupSecret{StateDir: dir, Repo: filepath.Join(data, ort.BackupRepo)}
	}
	d.NebenSide = &nebenSide{DataDir: data, Keys: verbund.RootKeys, Notify: notify, Remove: removeLater}
	if verbund.LoadNeben(data) != nil {
		// Ein Nebenserver hat keine eigenen Nebenserver.
		return
	}
	store := &verbund.Store{Dir: filepath.Join(data, verbund.Dir)}
	logf := func(format string, args ...any) { fmt.Fprintf(log, format+"\n", args...) }
	v := &verbund.Verbund{
		Store:   store,
		Version: version,
		Quiet: func() bool {
			return d.Copy != nil && d.Copy() != nil || d.Replaced != nil && d.Replaced() != nil
		},
		Log: logf,
	}
	s := &verbundServers{V: v, Store: store, Moves: moves, UpdateDir: filepath.Join(data, "update"), notify: notify}
	s.Base = func() string {
		if d.Access != nil {
			if dom := d.Access.Domain(); dom != "" {
				return "https://" + dom
			}
		}
		return ""
	}
	v.Self = s.Self()
	v.Event = func(name, text string, up bool) {
		if d.Journal != nil {
			_ = d.Journal.Add(protokoll.Entry{Kind: protokoll.Verbund, Text: text, Addr: "Server (Verbindung)"})
		}
		level, tag := ueberwachung.LevelErr, "rotating_light"
		if up {
			level, tag = ueberwachung.LevelOK, "white_check_mark"
		}
		_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapServer, Level: level, Title: text, Link: "#/server/" + name})
		if notify != nil {
			m := melden.Message{Title: text, Priority: 4, Tags: []string{tag}, Tag: "verbund-" + name}
			if up {
				m.Priority = 2
			}
			if b := s.Base(); b != "" {
				m.Click = b + "/#/server/" + name
			}
			notify.Send(m)
		}
	}
	s.follow = s.newFollower(func(name, text, level string) {
		if d.Journal != nil {
			_ = d.Journal.Add(protokoll.Entry{Kind: protokoll.Update, Text: text, Addr: "Server (Update)"})
		}
		if level == "" {
			return
		}
		_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapUpdate, Level: level, Title: text, Link: "#/server/" + name})
		if notify != nil && level != ueberwachung.LevelOK {
			m := melden.Message{Title: text, Priority: 3, Tags: []string{"warning"}, Tag: "nachziehen-" + name}
			if b := s.Base(); b != "" {
				m.Click = b + "/#/server/" + name
			}
			notify.Send(m)
		}
	})
	v.Connected = func(ctx context.Context, name string, renewed bool) {
		s.pushNotify(ctx, name, true)
		// Nicht in der Verbindung warten: Eine Update-Datei braucht eine Weile.
		go s.follow.Check(ctx, name, renewed)
	}
	if notify != nil {
		notify.Changed = func() {
			cctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			s.pushAll(cctx)
		}
	}
	if moves != nil {
		s.Moves = moves
	} else {
		s.Moves = &serverMoves{Dir: filepath.Join(data, ort.MoveDir)}
	}
	d.Verbund = s
	if d.Update != nil {
		d.Update = keepUpdate(s.UpdateDir, d.Update)
	}
	go v.Run(ctx)
	go s.follow.Run(ctx)
}
