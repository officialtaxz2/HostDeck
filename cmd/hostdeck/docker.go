package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/restore"
)

// Docker einrichten: im Leitstand (Knopf „Docker einrichten“) und beim
// Koppeln eines Nebenservers. Läuft Docker schon, ändert es nichts; ist es
// installiert, aber gestoppt, startet es den Dienst; fehlt nur Compose,
// installiert es nur das Plugin nach (Docker läuft weiter); sonst
// installiert es Docker samt Compose (installDocker).
type dockerSetup struct {
	// Version fragt Docker und Compose; Look sucht ein Programm; Start
	// startet den Dienst; Install installiert Docker, Compose nur das
	// Compose-Plugin. nil: das echte System.
	Version func(ctx context.Context) (engine, compose string, err error)
	Look    func(name string) (string, error)
	Start   func(ctx context.Context) error
	Install func(ctx context.Context, w io.Writer) error
	Compose func(ctx context.Context, w io.Writer) error
	// Lock nimmt die Laufsperre; nil: keine (beim Koppeln hält sie schon
	// der Lauf „Als Nebenserver koppeln“).
	Lock func(w io.Writer) (release func(), ok bool)
}

func systemDockerSetup() *dockerSetup {
	return &dockerSetup{
		Lock: func(w io.Writer) (func(), bool) {
			l, ok := takeLauf("Docker einrichten", w)
			if !ok {
				return nil, false
			}
			return func() {
				if l != nil {
					l.Release()
				}
			}, true
		},
	}
}

func (s *dockerSetup) version(ctx context.Context) (string, string, error) {
	if s.Version != nil {
		return s.Version(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return (&restore.CLI{}).Version(ctx)
}

func (s *dockerSetup) look(name string) (string, error) {
	if s.Look != nil {
		return s.Look(name)
	}
	return exec.LookPath(name)
}

// Ready sagt in Worten, was fehlt.
func (s *dockerSetup) Ready(ctx context.Context) (string, error) {
	engine, compose, err := s.version(ctx)
	if err == nil {
		return engine + " mit Compose " + compose, nil
	}
	if _, lerr := s.look("docker"); lerr != nil {
		return "", errors.New("Docker ist hier nicht installiert")
	}
	if engine != "" {
		return "", fmt.Errorf("Docker %s läuft, aber das Compose-Plugin fehlt", engine)
	}
	return "", errors.New("Docker ist installiert, antwortet aber nicht (Dienst gestoppt?)")
}

// Setup richtet Docker ein und prüft danach, ob es mit Compose antwortet.
func (s *dockerSetup) Setup(ctx context.Context, w io.Writer) error {
	if s.Lock != nil {
		release, ok := s.Lock(w)
		if !ok {
			return errors.New("gerade läuft etwas anderes; danach noch einmal versuchen")
		}
		defer release()
	}
	return s.setup(ctx, w)
}

func (s *dockerSetup) setup(ctx context.Context, w io.Writer) error {
	engine, compose, err := s.version(ctx)
	if err == nil {
		fmt.Fprintf(w, "  ✓ Docker %s mit Compose %s läuft schon\n", engine, compose)
		return nil
	}
	// Docker läuft, nur Compose fehlt: nur das Plugin nachinstallieren. Das
	// Skript würde die Docker-Pakete ersetzen und den Dienst neu starten,
	// laufende Container hielten dabei an.
	if engine != "" {
		fmt.Fprintf(w, "  Docker %s läuft, nur das Compose-Plugin fehlt: es nachinstallieren (Docker und Projekte laufen weiter) …\n", engine)
		install := s.Compose
		if install == nil {
			install = installCompose
		}
		if err := install(ctx, w); err != nil {
			return fmt.Errorf("Compose-Plugin nachinstallieren: %v. Docker selbst blieb unverändert", err)
		}
		if engine, compose, err = s.version(ctx); err != nil {
			return fmt.Errorf("danach antwortet Compose nicht: %v. Docker selbst blieb unverändert", err)
		}
		fmt.Fprintf(w, "  ✓ Docker %s mit Compose %s läuft\n", engine, compose)
		return nil
	}
	// Installiert, aber gestoppt: nur den Dienst starten.
	if _, lerr := s.look("docker"); lerr == nil {
		fmt.Fprintln(w, "  Docker ist installiert, antwortet aber nicht: Dienst starten …")
		if err := s.start(ctx); err != nil {
			fmt.Fprintf(w, "  ! Starten ging nicht: %v\n", err)
		} else if engine, compose, err = s.version(ctx); err == nil {
			fmt.Fprintf(w, "  ✓ Docker %s mit Compose %s läuft\n", engine, compose)
			return nil
		}
	}
	fmt.Fprintln(w, "  Docker samt Compose installieren (ein bis drei Minuten) …")
	install := s.Install
	if install == nil {
		install = installDocker
	}
	if err := install(ctx, w); err != nil {
		return err
	}
	// Das Skript startet Docker meist selbst; sicher ist sicher.
	_ = s.start(ctx)
	if engine, compose, err = s.version(ctx); err != nil {
		return fmt.Errorf("nach der Installation antwortet Docker nicht: %v", err)
	}
	fmt.Fprintf(w, "  ✓ Docker %s mit Compose %s läuft\n", engine, compose)
	return nil
}

func (s *dockerSetup) start(ctx context.Context) error {
	if s.Start != nil {
		return s.Start(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", "enable", "--now", "docker").CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl enable --now docker: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// dockerPlan sagt in der Vorschau des Koppelns, was mit Docker geschieht;
// why ist die Antwort von Ready.
func dockerPlan(why string) string {
	switch {
	case strings.Contains(why, "Compose-Plugin fehlt"):
		return why + ": nur das Compose-Plugin nachinstallieren (Docker läuft weiter)"
	case strings.Contains(why, "antwortet aber nicht"):
		return why + ": den Docker-Dienst starten; klappt das nicht, Docker samt Compose einrichten"
	}
	return why + ": Docker samt Compose einrichten, mit dem offiziellen Skript von get.docker.com, auf Debian testing oder unstable aus Debians eigenen Paketen (ein bis drei Minuten, braucht Internet)"
}

// installCompose installiert nur das Compose-Plugin aus den Paketquellen
// des Servers: docker-compose-plugin (Quelle von Docker), docker-compose-v2
// (Ubuntu) oder docker-compose (Debian ab 13 mit Plugin), was es gibt.
func installCompose(ctx context.Context, w io.Writer) error {
	if _, err := exec.LookPath("apt-get"); err != nil {
		return errors.New("ohne apt-get geht das hier nicht von selbst; installiere das Paket docker-compose-plugin von Hand")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	pw := &prefixWriter{w: w, prefix: "      "}
	if err := aptRun(ctx, pw, "update", "-q"); err != nil {
		return err
	}
	for _, pkg := range []string{"docker-compose-plugin", "docker-compose-v2", "docker-compose"} {
		out, err := exec.CommandContext(ctx, "apt-cache", "policy", pkg).Output()
		if err != nil || !composeCandidate(pkg, string(out)) {
			continue
		}
		fmt.Fprintf(w, "    Paket %s\n", pkg)
		return aptRun(ctx, pw, "install", "-y", "-q", pkg)
	}
	return errors.New("keine Paketquelle hier bietet ein Compose-Plugin an (docker-compose-plugin, docker-compose-v2 oder docker-compose)")
}

// aptRun ruft apt-get ohne Rückfragen auf; die Ausgabe geht nach w.
func aptRun(ctx context.Context, w io.Writer, args ...string) error {
	c := exec.CommandContext(ctx, "apt-get", args...)
	c.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
	c.Stdout, c.Stderr = w, w
	if err := c.Run(); err != nil {
		return fmt.Errorf("apt-get %s: %v", args[0], err)
	}
	return nil
}

// dockerFromDebian sagt, ob Docker aus Debians eigenen Paketen kommen
// muss: auf Debian testing und unstable („forky/sid“ in debian_version).
// Für sie hat download.docker.com keine Pakete; das Skript von
// get.docker.com trüge eine Quelle ein, an der jedes apt update scheitert.
// Ubuntu trägt auch „…/sid“ ein, zählt aber nicht (ID ist ubuntu).
func dockerFromDebian(osRelease, debianVersion string) bool {
	id := ""
	for _, l := range strings.Split(osRelease, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ID="); ok {
			id = strings.Trim(v, `"'`)
		}
	}
	v := strings.TrimSpace(debianVersion)
	return id == "debian" && v != "" && (v[0] < '0' || v[0] > '9')
}

// composeCandidate sagt, ob apt-cache policy für pkg eine Fassung mit
// Compose-Plugin anbietet. docker-compose vor 2 (Debian 12) ist das alte
// Programm ohne Plugin.
func composeCandidate(pkg, policy string) bool {
	for _, l := range strings.Split(policy, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "Candidate:")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" || v == "(none)" {
			return false
		}
		if pkg != "docker-compose" {
			return true
		}
		if i := strings.Index(v, ":"); i >= 0 { // Epoche
			v = v[i+1:]
		}
		major, _, _ := strings.Cut(v, ".")
		n, err := strconv.Atoi(major)
		return err == nil && n >= 2
	}
	return false
}
