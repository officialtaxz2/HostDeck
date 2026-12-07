package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/domains"
	"github.com/officialtaxz2/hostdeck/internal/restore"
)

// Caddy einrichten: im Leitstand (Seite Domains, „Caddy einrichten“) und
// beim Koppeln eines Nebenservers. Läuft Caddy schon, ändert es nichts. Sonst
// installiert es Caddy aus der offiziellen Paketquelle, wenn es fehlt, gibt
// einem unberührten Caddyfile aus dem Paket die geordnete Form (eine Datei
// je Domain), prüft die Konfiguration und startet den Dienst. Lauscht schon
// etwas anderes auf Port 80 oder 443 (etwa nginx oder Traefik), richtet es
// nichts ein: Caddy käme nicht hoch oder nähme den Seiten dort den Port.
type caddySetup struct {
	// Host installiert, prüft und startet Caddy; Find findet den laufenden
	// Dienst; Busy sagt, ob auf einem TCP-Port etwas lauscht. nil: das echte
	// System.
	Host caddyHost
	Find func(ctx context.Context) (*caddy.Caddy, error)
	Busy func(port int) bool
	// Config ist das Caddyfile; leer: /etc/caddy/Caddyfile.
	Config string
	// Lock nimmt die Laufsperre; nil: keine (beim Koppeln hält sie schon der
	// Lauf „Als Nebenserver koppeln“).
	Lock func(w io.Writer) (release func(), ok bool)
}

// caddyHost ist Caddy als Paket und systemd-Dienst (restore.SystemCaddy).
type caddyHost interface {
	Present(ctx context.Context) bool
	Install(ctx context.Context) error
	Validate(ctx context.Context, config string) error
	Start(ctx context.Context) (bool, string)
}

func systemCaddySetup() *caddySetup {
	return &caddySetup{
		Lock: func(w io.Writer) (func(), bool) {
			l, ok := takeLauf("Caddy einrichten", w)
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

func (s *caddySetup) host() caddyHost {
	if s.Host != nil {
		return s.Host
	}
	return &restore.SystemCaddy{}
}

func (s *caddySetup) find(ctx context.Context) (*caddy.Caddy, error) {
	if s.Find != nil {
		return s.Find(ctx)
	}
	return caddy.Find(ctx, caddy.Exec)
}

func (s *caddySetup) busy(port int) bool {
	if s.Busy != nil {
		return s.Busy(port)
	}
	return restore.LocalHost{}.PortBusy(port)
}

func (s *caddySetup) config() string {
	if s.Config != "" {
		return s.Config
	}
	return "/etc/caddy/Caddyfile"
}

// Missing sagt in Worten, was fehlt; leer: Caddy läuft als Dienst.
func (s *caddySetup) Missing(ctx context.Context) string {
	if _, err := s.find(ctx); err == nil {
		return ""
	}
	if s.host().Present(ctx) {
		return "Caddy ist hier installiert, läuft aber nicht"
	}
	return "Caddy ist hier nicht installiert"
}

// Blocked sagt, warum HostDeck Caddy hier nicht einrichtet; leer: nichts
// im Weg. Läuft Caddy schon, ist nichts im Weg.
func (s *caddySetup) Blocked(ctx context.Context) string {
	if _, err := s.find(ctx); err == nil {
		return ""
	}
	var ports []string
	for _, p := range []int{80, 443} {
		if s.busy(p) {
			ports = append(ports, fmt.Sprint(p))
		}
	}
	switch len(ports) {
	case 0:
		return ""
	case 1:
		return "Auf Port " + ports[0] + " lauscht hier schon ein anderes Programm, wohl ein anderer Webserver (nginx, Traefik, Apache). HostDeck richtet Caddy daneben nicht ein, damit die Seiten dort weiterlaufen"
	default:
		return "Auf den Ports 80 und 443 lauscht hier schon ein anderes Programm, wohl ein anderer Webserver (nginx, Traefik, Apache). HostDeck richtet Caddy daneben nicht ein, damit die Seiten dort weiterlaufen"
	}
}

// Unordered sagt, ob ein laufendes Caddy noch nicht geordnet ist (Domains
// im Caddyfile statt je in einer eigenen Datei).
func (s *caddySetup) Unordered(ctx context.Context) bool {
	return (&domains.Service{Find: s.find}).CaddyState(ctx) == "ungeordnet"
}

// Setup richtet Caddy ein; es nimmt die Laufsperre selbst.
func (s *caddySetup) Setup(ctx context.Context, w io.Writer) error {
	if s.Lock != nil {
		release, ok := s.Lock(w)
		if !ok {
			return errors.New("gerade läuft etwas anderes; danach noch einmal versuchen")
		}
		defer release()
	}
	return s.setup(ctx, w)
}

const caddyOrderHint = "Die Domains stehen noch im Caddyfile. Ordne Caddy einmal auf der Seite Domains; erst dann lassen sich Domains anlegen und mit Projekten verschieben"

func (s *caddySetup) setup(ctx context.Context, w io.Writer) error {
	if _, err := s.find(ctx); err == nil {
		fmt.Fprintf(w, "  ✓ Caddy läuft schon als Dienst\n")
		if s.Unordered(ctx) {
			fmt.Fprintf(w, "  ! %s.\n", caddyOrderHint)
		}
		return nil
	}
	if why := s.Blocked(ctx); why != "" {
		return errors.New(why)
	}
	h := s.host()
	if !h.Present(ctx) {
		fmt.Fprintf(w, "  Caddy aus der offiziellen Paketquelle von Caddy installieren …\n")
		if err := h.Install(ctx); err != nil {
			return fmt.Errorf("Caddy installieren: %v", err)
		}
		fmt.Fprintf(w, "  ✓ Caddy installiert\n")
	}
	cfg := s.config()
	b, err := os.ReadFile(cfg)
	switch {
	case errors.Is(err, fs.ErrNotExist) || (err == nil && domains.PackageDefault(b)):
		if err := writeSkeleton(cfg); err != nil {
			return fmt.Errorf("Caddyfile einrichten: %v", err)
		}
		fmt.Fprintf(w, "  ✓ Caddyfile geordnet: Jede Domain bekommt ihre eigene Datei in %s\n", filepath.Join(filepath.Dir(cfg), domains.SitesDir))
	case err != nil:
		return fmt.Errorf("Caddyfile lesen: %v", err)
	}
	if err := h.Validate(ctx, cfg); err != nil {
		return fmt.Errorf("Caddy lehnt seine Konfiguration ab (%v); Caddy bleibt aus", err)
	}
	ok, why := h.Start(ctx)
	if !ok {
		return fmt.Errorf("Caddy startet nicht: %s", why)
	}
	if _, err := s.find(ctx); err != nil {
		return fmt.Errorf("Caddy läuft danach nicht als Dienst: %v", err)
	}
	fmt.Fprintf(w, "  ✓ Caddy läuft als Dienst und startet auch nach einem Neustart\n")
	if s.Unordered(ctx) {
		fmt.Fprintf(w, "  ! %s.\n", caddyOrderHint)
	}
	return nil
}

// writeSkeleton gibt dem Caddyfile die geordnete Form und legt sites/ an.
// Der Dienst von HostDeck läuft mit UMask 0077; Caddy (eigener Benutzer)
// muss beides lesen können.
func writeSkeleton(cfg string) error {
	dir := filepath.Join(filepath.Dir(cfg), domains.SitesDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	tmp := cfg + ".hostdeck-neu"
	if err := os.WriteFile(tmp, []byte(domains.Skeleton), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cfg); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// caddyPlan ist die Zeile der Vorschau beim Koppeln.
func caddyPlan(why string) string {
	if strings.Contains(why, "läuft aber nicht") {
		return "Caddy starten (" + why + "); es startet danach auch nach einem Neustart"
	}
	return "Caddy aus der offiziellen Paketquelle von Caddy installieren und geordnet einrichten (eine Datei je Domain), damit Domains hierher umziehen und hier angelegt werden können"
}
