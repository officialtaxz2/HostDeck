package caddy

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdminAddr(t *testing.T) {
	for _, c := range []struct{ config, network, addr string }{
		{`{}`, "tcp", "localhost:2019"},
		{`{"admin":{"listen":":2020"}}`, "tcp", "localhost:2020"},
		{`{"admin":{"listen":"tcp/127.0.0.1:2019"}}`, "tcp", "127.0.0.1:2019"},
		{`{"admin":{"listen":"unix//run/caddy/admin.sock|0200"}}`, "unix", "/run/caddy/admin.sock"},
	} {
		network, addr, err := adminAddr([]byte(c.config))
		if err != nil || network != c.network || addr != c.addr {
			t.Errorf("%s: %q %q %v", c.config, network, addr, err)
		}
	}
	if _, _, err := adminAddr([]byte(`{"admin":{"disabled":true}}`)); err != ErrNoAdmin {
		t.Errorf("abgeschaltet: %v", err)
	}
	if _, _, err := adminAddr([]byte(`kaputt`)); err == nil {
		t.Error("kaputte Konfiguration ohne Fehler")
	}
}

// Startable ruft caddy validate als Benutzer des Dienstes auf, mit allen
// Gruppen der Unit, und zitiert kein Geheimnis.
func TestStartable(t *testing.T) {
	var name string
	var args []string
	var out string
	var fail error
	c := &Caddy{Bin: "/usr/bin/caddy", Config: "/etc/caddy/Caddyfile", TempDir: t.TempDir(), Run: func(_ context.Context, env []string, n string, a ...string) ([]byte, error) {
		name, args = n, a
		if !strings.HasPrefix(env[0], "HOME=") {
			t.Errorf("ohne eigenen Ordner: %v", env)
		}
		return []byte(out), fail
	}}
	ctx := context.Background()
	if err := c.Startable(ctx); err != nil || name != c.Bin || args[0] != "validate" {
		t.Fatalf("root: %s %v %v", name, args, err)
	}
	fail = errors.New("exit status 1")
	for msg, want := range map[string]string{
		"Error: loading certificates: open /etc/ssl/x.pem: permission denied": "Error: loading certificates: open /etc/ssl/x.pem: permission denied",
		"Error: provider: API token 'geheim' appears invalid":                 "Error: provider: API token '…' appears invalid",
	} {
		out = msg
		if err := c.Startable(ctx); err == nil || err.Error() != want {
			t.Errorf("%q: %v", msg, err)
		}
	}
	out = "setpriv: setresuid failed: Operation not permitted"
	if err := c.Startable(ctx); !errors.Is(err, ErrNoCheck) {
		t.Errorf("setpriv: %v", err)
	}
	c.User = "gibt-es-hier-nicht"
	if err := c.Startable(ctx); !errors.Is(err, ErrNoCheck) {
		t.Errorf("Benutzer fehlt: %v", err)
	}
	// Als anderer Benutzer: nur mit root.
	u, err := user.Lookup("nobody")
	if os.Getuid() != 0 || err != nil {
		t.Skip("braucht root und den Benutzer nobody")
	}
	fail, c.User, c.Groups = nil, "nobody", []string{"daemon"}
	g, err := user.LookupGroup("daemon")
	if err != nil {
		t.Skip("keine Gruppe daemon")
	}
	if err := c.Startable(ctx); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ")
	if name != "setpriv" || !strings.HasPrefix(line, "--reuid "+u.Uid+" --regid "+u.Gid+" --groups ") || !strings.Contains(line, ","+g.Gid+" -- /usr/bin/caddy validate ") {
		t.Fatalf("%s %s", name, line)
	}
	// Mit dem echten Runner: Der Ordner gehört dem Benutzer, und er kann
	// nicht lesen, was nur root darf.
	dir := t.TempDir()
	for _, p := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.TempDir, c.Run, c.Groups = dir, Exec, nil
	c.Bin, c.Config = filepath.Join(dir, "caddy"), filepath.Join(dir, "Caddyfile")
	if err := os.WriteFile(c.Bin, []byte("#!/bin/sh\ntouch \"$HOME/x\" && cat \"$3\" 2>&1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Startable(ctx); err == nil || !strings.Contains(err.Error(), "ermission denied") {
		t.Fatalf("600: %v", err)
	}
	if err := os.Chmod(c.Config, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.Startable(ctx); err != nil {
		t.Fatalf("644: %v", err)
	}
}
