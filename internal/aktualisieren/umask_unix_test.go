//go:build unix

package aktualisieren

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Der Dienst läuft mit umask 077. Was Git auscheckt und was der eigene
// Befehl anlegt, muss trotzdem für alle lesbar sein (Labor 07.12.: nginx
// bekam 403 auf eine frisch ausgecheckte index.html).
func TestUmaskFuerGitUndBefehl(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("ohne git")
	}
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	ctx := context.Background()
	src, dst := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.email", "t@example.org"}, {"config", "user.name", "T"}} {
		if _, err := (Exec{}).Run(ctx, src, nil, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "index.html"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "index.html"}, {"commit", "-q", "-m", "v1"}} {
		if _, err := (Exec{}).Run(ctx, src, nil, "git", args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (Exec{}).Run(ctx, dst, nil, "git", "clone", "-q", src, "w"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dst, "w", "index.html"))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("ausgecheckt: %v %v", fi.Mode(), err)
	}
	if _, err := (Exec{}).RunCommand(ctx, CommandSpec{Dir: dst, Script: "echo x > neu.txt", Timeout: time.Minute}, &syncBuf{}); err != nil {
		t.Fatal(err)
	}
	fi, err = os.Stat(filepath.Join(dst, "neu.txt"))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("vom Befehl angelegt: %v %v", fi.Mode(), err)
	}
}
