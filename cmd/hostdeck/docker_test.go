package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/restore"
)

// fakeDocker spielt ein System nach: installiert oder nicht, Dienst an
// oder aus, Compose da oder nicht.
type fakeDocker struct {
	bin, running, compose bool
	installs, starts      int
	composes              int
	installErr            error
}

func (f *fakeDocker) setup() *dockerSetup {
	return &dockerSetup{
		Version: func(context.Context) (string, string, error) {
			switch {
			case !f.bin || !f.running:
				return "", "", errors.New("docker version: Cannot connect")
			case !f.compose:
				return "29.1", "", errors.New("das Compose-Plugin von Docker fehlt")
			}
			return "29.1", "2.40", nil
		},
		Look: func(string) (string, error) {
			if !f.bin {
				return "", errors.New("nicht gefunden")
			}
			return "/usr/bin/docker", nil
		},
		Start: func(context.Context) error {
			f.starts++
			if f.bin {
				f.running = true
			}
			return nil
		},
		Install: func(context.Context, io.Writer) error {
			f.installs++
			if f.installErr != nil {
				return f.installErr
			}
			f.bin, f.running, f.compose = true, true, true
			return nil
		},
		Compose: func(context.Context, io.Writer) error {
			f.composes++
			f.compose = true
			return nil
		},
	}
}

func TestDockerEinrichten(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name             string
		f                fakeDocker
		ready            string // Wort in der Antwort von Ready
		installs, starts int
		composes         int
		fail             bool
	}{
		{"läuft schon", fakeDocker{bin: true, running: true, compose: true}, "", 0, 0, 0, false},
		{"fehlt", fakeDocker{}, "nicht installiert", 1, 1, 0, false},
		{"gestoppt", fakeDocker{bin: true, compose: true}, "antwortet aber nicht", 0, 1, 0, false},
		// Nur das Plugin: Docker wird weder neu installiert noch neu gestartet.
		{"ohne Compose", fakeDocker{bin: true, running: true}, "Compose-Plugin fehlt", 0, 0, 1, false},
		{"Skript scheitert", fakeDocker{installErr: errors.New("kein Internet")}, "nicht installiert", 1, 0, 0, true},
	}
	for _, c := range cases {
		f := c.f
		s := f.setup()
		_, err := s.Ready(ctx)
		if (c.ready == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.ready)) {
			t.Errorf("%s: Ready %v", c.name, err)
		}
		var out strings.Builder
		err = s.Setup(ctx, &out)
		if (err != nil) != c.fail || f.installs != c.installs || f.starts != c.starts || f.composes != c.composes {
			t.Errorf("%s: Fehler %v, %d-mal installiert, %d-mal gestartet, %d-mal Compose\n%s", c.name, err, f.installs, f.starts, f.composes, out.String())
		}
		if !c.fail {
			if _, err := s.Ready(ctx); err != nil {
				t.Errorf("%s: danach %v", c.name, err)
			}
		}
	}
}

// Beim Koppeln richtet HostDeck Docker ein, wenn es fehlt; scheitert das,
// bleibt die Kopplung und der Hinweis sagt, wo es nachzuholen ist.
func TestNebenKoppelnMitDocker(t *testing.T) {
	for _, fail := range []bool{false, true} {
		s := testNebenSetup(t)
		f := &fakeDocker{}
		if fail {
			f.installErr = errors.New("kein Internet")
		}
		s.Docker = f.setup()
		var out syncBuilder
		s.Out = &out
		in := &autoInput{pick: func(q backup.Question) string { return "ja" }}
		code := runNebenSetup(context.Background(), s, in, &out)
		text := out.String()
		if code != restore.ExitOK || f.installs != 1 {
			t.Fatalf("fail=%v: Code %d, %d-mal installiert\n%s", fail, code, f.installs, text)
		}
		if !strings.Contains(text, "Docker ist hier nicht installiert: Docker samt Compose einrichten") {
			t.Errorf("Vorschau nennt Docker nicht:\n%s", text)
		}
		if fail != strings.Contains(text, "„Docker einrichten“") {
			t.Errorf("fail=%v: Hinweis zum Nachholen:\n%s", fail, text)
		}
		if b, _ := os.ReadFile(s.Keys); !strings.Contains(string(b), "restrict,") {
			t.Errorf("fail=%v: Schlüssel fehlt", fail)
		}
	}
	// Läuft Docker, steht es nicht in der Vorschau.
	s := testNebenSetup(t)
	f := &fakeDocker{bin: true, running: true, compose: true}
	s.Docker = f.setup()
	var out syncBuilder
	if code := runNebenSetup(context.Background(), s, nil, &out); code != restore.ExitOK || strings.Contains(out.String(), "Compose einrichten") || f.installs != 0 {
		t.Fatalf("Code %d, %d-mal installiert\n%s", code, f.installs, out.String())
	}
}

// Auf Debian testing und unstable hat download.docker.com keine Pakete;
// dort kommt Docker aus Debian. Ubuntu schreibt auch „…/sid“, zählt aber nicht.
func TestDockerAusDebian(t *testing.T) {
	cases := []struct {
		osRelease, debian string
		want              bool
	}{
		{"PRETTY_NAME=\"Debian GNU/Linux forky/sid\"\nNAME=\"Debian GNU/Linux\"\nVERSION_CODENAME=forky\nID=debian\n", "forky/sid\n", true},
		{"ID=\"debian\"\n", "trixie/sid", true},
		{"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nVERSION_ID=\"13\"\nID=debian\n", "13.2\n", false},
		{"ID=debian\n", "12.11", false},
		{"NAME=\"Ubuntu\"\nID=ubuntu\nID_LIKE=debian\n", "trixie/sid\n", false},
		{"ID=raspbian\nID_LIKE=debian\n", "forky/sid", false},
		{"ID=debian\n", "", false},
	}
	for _, c := range cases {
		if got := dockerFromDebian(c.osRelease, c.debian); got != c.want {
			t.Errorf("%q / %q: %v, erwartet %v", c.osRelease, c.debian, got, c.want)
		}
	}
}

// Die Vorschau des Koppelns nennt je Fall, was mit Docker geschieht.
func TestDockerPlan(t *testing.T) {
	for _, c := range []struct{ why, want, not string }{
		{"Docker 29.1 läuft, aber das Compose-Plugin fehlt", "nur das Compose-Plugin", "get.docker.com"},
		{"Docker ist installiert, antwortet aber nicht (Dienst gestoppt?)", "den Docker-Dienst starten", ""},
		{"Docker ist hier nicht installiert", "Debians eigenen Paketen", ""},
	} {
		got := dockerPlan(c.why)
		if !strings.Contains(got, c.want) || (c.not != "" && strings.Contains(got, c.not)) {
			t.Errorf("%s: %s", c.why, got)
		}
	}
}

// Debian 12 bietet docker-compose 1.29 ohne Plugin an; das zählt nicht.
func TestComposeKandidat(t *testing.T) {
	pol := func(v string) string {
		return "docker-compose:\n  Installed: (none)\n  Candidate: " + v + "\n  Version table:\n"
	}
	for _, c := range []struct {
		pkg, policy string
		want        bool
	}{
		{"docker-compose", pol("1.29.2-3"), false},
		{"docker-compose", pol("2.26.1-4"), true},
		{"docker-compose", pol("1:2.40.3-1"), true},
		{"docker-compose", pol("(none)"), false},
		{"docker-compose-plugin", pol("5.8.1-1~debian.13~trixie"), true},
		{"docker-compose-v2", "", false},
	} {
		if got := composeCandidate(c.pkg, c.policy); got != c.want {
			t.Errorf("%s %q: %v", c.pkg, c.policy, got)
		}
	}
}
