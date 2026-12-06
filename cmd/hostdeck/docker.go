package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/restore"
)

// Docker einrichten: im Leitstand (Knopf „Docker einrichten“) und beim
// Koppeln eines Nebenservers. Läuft Docker schon, ändert es nichts; ist es
// installiert, aber gestoppt, startet es den Dienst; sonst installiert es
// Docker samt Compose mit dem offiziellen Skript von get.docker.com.
type dockerSetup struct {
	// Version fragt Docker und Compose; Look sucht ein Programm; Start
	// startet den Dienst; Install installiert. nil: das echte System.
	Version func(ctx context.Context) (engine, compose string, err error)
	Look    func(name string) (string, error)
	Start   func(ctx context.Context) error
	Install func(ctx context.Context, w io.Writer) error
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
	// Installiert, aber gestoppt: nur den Dienst starten. Fehlt nur
	// Compose, bringt das Skript das Plugin mit.
	if _, lerr := s.look("docker"); lerr == nil && engine == "" {
		fmt.Fprintln(w, "  Docker ist installiert, antwortet aber nicht: Dienst starten …")
		if err := s.start(ctx); err != nil {
			fmt.Fprintf(w, "  ! Starten ging nicht: %v\n", err)
		} else if engine, compose, err = s.version(ctx); err == nil {
			fmt.Fprintf(w, "  ✓ Docker %s mit Compose %s läuft\n", engine, compose)
			return nil
		}
	}
	fmt.Fprintln(w, "  Docker samt Compose mit dem offiziellen Skript von get.docker.com installieren (ein bis drei Minuten) …")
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
