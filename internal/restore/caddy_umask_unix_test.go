//go:build unix

package restore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type keyTransport struct{ key []byte }

func (k keyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(k.key)), Header: http.Header{}}, nil
}

// Der Knopf „Caddy einrichten“ läuft im Dienst mit UMask 0077. Schlüssel und
// Quelle von Caddy muss apt trotzdem als _apt lesen können (0644), auch wenn
// ein früherer Lauf sie mit 0600 hinterlassen hat. Scheitert apt, nimmt
// Install heraus, was es selbst neu angelegt hat; Vorhandenes bleibt.
func TestCaddyInstallUnterUmask(t *testing.T) {
	key, err := os.ReadFile("testdata/caddy-stable.gpg.key")
	if err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	for _, c := range []struct {
		name    string
		before  bool // Dateien lagen schon (mit 0600)
		failApt string
	}{
		{name: "frisch"},
		{name: "vorher 0600", before: true},
		{name: "apt update scheitert", failApt: "update"},
		{name: "apt install scheitert", failApt: "install"},
		{name: "scheitert, Dateien lagen schon", before: true, failApt: "update"},
	} {
		root := t.TempDir()
		for _, d := range []string{"etc/apt/sources.list.d", "usr/share/keyrings"} {
			if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		files := []string{filepath.Join(root, CaddyKeyring), filepath.Join(root, CaddySourceList)}
		if c.before {
			for _, f := range files {
				if err := os.WriteFile(f, []byte("alt"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		var calls []string
		s := &SystemCaddy{Root: root, HTTP: &http.Client{Transport: keyTransport{key}},
			Run: func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
				calls = append(calls, name+" "+strings.Join(args, " "))
				if c.failApt != "" && name == "apt-get" && args[0] == c.failApt {
					return []byte("E: kaputt"), errors.New("exit status 100")
				}
				return nil, nil
			}}
		err := s.Install(context.Background())
		if (c.failApt != "") != (err != nil) {
			t.Fatalf("%s: %v", c.name, err)
		}
		for _, f := range files {
			fi, serr := os.Stat(f)
			switch {
			case c.failApt != "" && !c.before:
				if serr == nil {
					t.Errorf("%s: %s blieb liegen", c.name, f)
				}
			case serr != nil:
				t.Errorf("%s: %s fehlt: %v", c.name, f, serr)
			case fi.Mode().Perm() != 0o644:
				t.Errorf("%s: %s hat %v, erwartet 0644", c.name, f, fi.Mode().Perm())
			}
		}
		if c.failApt != "" && !c.before && !strings.Contains(err.Error(), "wieder herausgenommen") {
			t.Errorf("%s: Meldung %v", c.name, err)
		}
		if c.failApt == "" && len(calls) != 2 {
			t.Errorf("%s: Aufrufe %v", c.name, calls)
		}
	}
}
