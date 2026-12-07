package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/domains"
	"github.com/officialtaxz2/hostdeck/internal/restore"
)

// fakeCaddyHost spielt Caddy als Paket und Dienst nach.
type fakeCaddyHost struct {
	cfg                      string // Caddyfile
	installed, running       bool
	busy                     map[int]bool
	installs, starts, checks int
	installErr, validateErr  error
	defaultCfg               string // was das Paket als Caddyfile mitbringt
}

func (f *fakeCaddyHost) Present(context.Context) bool { return f.installed }
func (f *fakeCaddyHost) Install(context.Context) error {
	f.installs++
	if f.installErr != nil {
		return f.installErr
	}
	f.installed = true
	if _, err := os.Stat(f.cfg); errors.Is(err, os.ErrNotExist) {
		_ = os.WriteFile(f.cfg, []byte(f.defaultCfg), 0o644)
	}
	return nil
}
func (f *fakeCaddyHost) Validate(context.Context, string) error { f.checks++; return f.validateErr }
func (f *fakeCaddyHost) Start(context.Context) (bool, string) {
	f.starts++
	f.running = true
	return true, ""
}

func (f *fakeCaddyHost) setup() *caddySetup {
	return &caddySetup{
		Host:   f,
		Config: f.cfg,
		Busy:   func(p int) bool { return !f.running && f.busy[p] },
		Find: func(context.Context) (*caddy.Caddy, error) {
			if !f.running {
				return nil, caddy.ErrNotFound
			}
			return &caddy.Caddy{Config: f.cfg}, nil
		},
	}
}

func TestCaddyEinrichten(t *testing.T) {
	paket, err := os.ReadFile("../../internal/domains/testdata/Caddyfile.paket")
	if err != nil {
		t.Fatal(err)
	}
	const own = "shop.example.org {\n\treverse_proxy 127.0.0.1:8080\n}\n"
	ctx := context.Background()
	cases := []struct {
		name             string
		f                fakeCaddyHost
		have             string // Caddyfile vorher; leer: keins
		missing          string // Wort in Missing
		installs, starts int
		fail             string // Wort im Fehler
		skeleton         bool   // danach geordnet aus dem Skeleton
	}{
		{name: "läuft schon", f: fakeCaddyHost{installed: true, running: true}, have: own},
		{name: "fehlt", f: fakeCaddyHost{}, missing: "nicht installiert", installs: 1, starts: 1, skeleton: true},
		// Ein Caddyfile von früher (Paket entfernt, Datei blieb) bleibt.
		{name: "fehlt, eigenes Caddyfile", f: fakeCaddyHost{}, have: own, missing: "nicht installiert", installs: 1, starts: 1},
		{name: "gestoppt", f: fakeCaddyHost{installed: true}, have: own, missing: "läuft aber nicht", starts: 1},
		{name: "gestoppt, Paket-Caddyfile", f: fakeCaddyHost{installed: true}, have: string(paket), missing: "läuft aber nicht", starts: 1, skeleton: true},
		{name: "Port 80 belegt", f: fakeCaddyHost{busy: map[int]bool{80: true}}, missing: "nicht installiert", fail: "Port 80"},
		{name: "beide belegt", f: fakeCaddyHost{installed: true, busy: map[int]bool{80: true, 443: true}}, have: own, missing: "läuft aber nicht", fail: "Ports 80 und 443"},
		{name: "kein Internet", f: fakeCaddyHost{installErr: errors.New("kein Internet")}, missing: "nicht installiert", installs: 1, fail: "kein Internet"},
		{name: "Konfiguration falsch", f: fakeCaddyHost{installed: true, validateErr: errors.New("Zeile 3")}, have: own, missing: "läuft aber nicht", fail: "bleibt aus"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		f := c.f
		f.cfg, f.defaultCfg = filepath.Join(dir, "Caddyfile"), string(paket)
		if c.have != "" {
			if err := os.WriteFile(f.cfg, []byte(c.have), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		s := f.setup()
		if got := s.Missing(ctx); (c.missing == "") != (got == "") || !strings.Contains(got, c.missing) {
			t.Errorf("%s: Missing %q", c.name, got)
		}
		var out strings.Builder
		err := s.Setup(ctx, &out)
		if (c.fail == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.fail)) {
			t.Errorf("%s: Fehler %v\n%s", c.name, err, out.String())
		}
		if f.installs != c.installs || f.starts != c.starts {
			t.Errorf("%s: %d-mal installiert, %d-mal gestartet\n%s", c.name, f.installs, f.starts, out.String())
		}
		b, _ := os.ReadFile(f.cfg)
		if c.skeleton {
			if string(b) != domains.Skeleton {
				t.Errorf("%s: Caddyfile nicht geordnet:\n%s", c.name, b)
			}
			fi, err := os.Stat(filepath.Join(dir, "sites"))
			if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
				t.Errorf("%s: sites/: %v %v", c.name, fi, err)
			}
			if fi, _ := os.Stat(f.cfg); fi.Mode().Perm() != 0o644 {
				t.Errorf("%s: Caddyfile %v", c.name, fi.Mode())
			}
		} else if c.have != "" && string(b) != c.have {
			t.Errorf("%s: Caddyfile geändert:\n%s", c.name, b)
		}
		if c.fail == "" && s.Missing(ctx) != "" {
			t.Errorf("%s: danach %q", c.name, s.Missing(ctx))
		}
	}
}

// Die Vorschau des Koppelns nennt je Fall, was mit Caddy geschieht.
func TestCaddyPlan(t *testing.T) {
	if got := caddyPlan("Caddy ist hier installiert, läuft aber nicht"); !strings.Contains(got, "Caddy starten") {
		t.Error(got)
	}
	if got := caddyPlan("Caddy ist hier nicht installiert"); !strings.Contains(got, "offiziellen Paketquelle") || !strings.Contains(got, "geordnet") {
		t.Error(got)
	}
}

// Beim Koppeln richtet HostDeck Caddy ein, wenn es fehlt; belegt ein
// anderer Webserver Port 80 oder 443, nicht, und die Kopplung geht trotzdem.
func TestNebenKoppelnMitCaddy(t *testing.T) {
	paket, _ := os.ReadFile("../../internal/domains/testdata/Caddyfile.paket")
	for _, c := range []struct {
		name         string
		f            fakeCaddyHost
		installs     int
		plan, notice string // in der Ausgabe
		not          string // nicht in der Ausgabe
	}{
		{name: "fehlt", installs: 1, plan: "Caddy aus der offiziellen Paketquelle", notice: "✓ Caddyfile geordnet", not: "„Caddy einrichten“"},
		{name: "kein Internet", f: fakeCaddyHost{installErr: errors.New("kein Internet")}, installs: 1, plan: "Caddy aus der offiziellen Paketquelle", notice: "„Caddy einrichten“"},
		{name: "nginx", f: fakeCaddyHost{busy: map[int]bool{80: true, 443: true}}, notice: "Ports 80 und 443", not: "Caddy einrichten …"},
		{name: "läuft", f: fakeCaddyHost{installed: true, running: true}, not: "Caddy einrichten …"},
	} {
		s := testNebenSetup(t)
		f := c.f
		f.cfg, f.defaultCfg = filepath.Join(t.TempDir(), "Caddyfile"), string(paket)
		if f.running {
			_ = os.WriteFile(f.cfg, []byte(domains.Skeleton), 0o644)
		}
		s.Caddy = f.setup()
		var out syncBuilder
		s.Out = &out
		in := &autoInput{pick: func(q backup.Question) string { return "ja" }}
		code := runNebenSetup(context.Background(), s, in, &out)
		text := out.String()
		if code != restore.ExitOK || f.installs != c.installs {
			t.Fatalf("%s: Code %d, %d-mal installiert\n%s", c.name, code, f.installs, text)
		}
		for _, w := range []string{c.plan, c.notice} {
			if w != "" && !strings.Contains(text, w) {
				t.Errorf("%s: %q fehlt:\n%s", c.name, w, text)
			}
		}
		if c.not != "" && strings.Contains(text, c.not) {
			t.Errorf("%s: %q steht drin:\n%s", c.name, c.not, text)
		}
		if b, _ := os.ReadFile(s.Keys); !strings.Contains(string(b), "restrict,") {
			t.Errorf("%s: Schlüssel fehlt", c.name)
		}
	}
}
