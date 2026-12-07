//go:build unix

package aktualisieren

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// syncBuf ist ein Puffer, den der Test lesen darf, während der Befehl
// schreibt.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRunCommandReal(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("ohne bash")
	}
	t.Setenv("GEHEIM", "darf-nicht-durch")
	dir := t.TempDir()
	var out syncBuf
	code, err := Exec{}.RunCommand(context.Background(), CommandSpec{Dir: dir, Timeout: 10 * time.Second,
		Script: `pwd; env | sort; read -r x && echo "eingabe:$x"; echo fehler >&2; exit 3`}, &out)
	if err != nil || code != 3 {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{dir + "\n", "PATH=/usr/local/sbin:", "HOME=/root", "LANG=C.UTF-8", "LC_ALL=C.UTF-8", "fehler"} {
		if !strings.Contains(s, want) {
			t.Errorf("Ausgabe ohne %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "GEHEIM") || strings.Contains(s, "eingabe:") {
		t.Errorf("Umgebung oder Eingabe durchgereicht:\n%s", s)
	}
	n := 0
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "=") {
			n++
		}
	}
	// bash setzt selbst PWD, SHLVL und _.
	if n > 7 {
		t.Errorf("zu viel Umgebung (%d Zeilen):\n%s", n, s)
	}
}

func TestRunCommandTimeoutKillsGroup(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("ohne bash")
	}
	old := killDelay
	killDelay = 300 * time.Millisecond
	defer func() { killDelay = old }()
	mark := t.TempDir() + "/lebt"
	// Ein Hintergrundprozess, der SIGTERM ignoriert und die Ausgabe offen
	// hält, darf das Ende nicht aufhalten.
	script := `(trap "" TERM; while true; do date +%s%N > ` + mark + `; sleep 0.05; done) & sleep 60`
	start := time.Now()
	code, err := Exec{}.RunCommand(context.Background(), CommandSpec{Dir: t.TempDir(), Script: script, Timeout: 500 * time.Millisecond}, &syncBuf{})
	took := time.Since(start)
	if !errors.Is(err, ErrTimeout) || code != -1 {
		t.Fatalf("%d %v", code, err)
	}
	if took > 10*time.Second {
		t.Errorf("Ende kam erst nach %s", took)
	}
	time.Sleep(killDelay + 300*time.Millisecond)
	a, _ := os.ReadFile(mark)
	time.Sleep(300 * time.Millisecond)
	b, _ := os.ReadFile(mark)
	if string(a) != string(b) {
		t.Error("Hintergrundprozess lebt nach dem Zeitlimit weiter")
	}
}

func TestRunCommandBackgroundAfterExit(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("ohne bash")
	}
	old := killDelay
	killDelay = 200 * time.Millisecond
	defer func() { killDelay = old }()
	start := time.Now()
	dir := t.TempDir()
	out := &syncBuf{}
	code, err := Exec{}.RunCommand(context.Background(), CommandSpec{Dir: dir, Script: `sleep 30 & echo $! > bg.pid; echo fertig`, Timeout: time.Minute}, out)
	if err != nil || code != 0 {
		t.Fatalf("%d %v", code, err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("Wait hing %s am Hintergrundprozess", took)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "bg.pid"))
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	// Der Hintergrundprozess endet mit dem Befehl.
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("sleep %d läuft nach dem Befehl weiter", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "Hintergrundprozesse des Befehls") {
		t.Errorf("Ausgabe: %s", out.String())
	}
}

func TestRunCommandAsOwnerWithGroups(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("braucht root")
	}
	dir, err := os.MkdirTemp("", "hostdeck-besitzer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	acc, err := lookupAccount(dir)
	if err != nil || acc.Owner == nil || acc.Owner.UID != 65534 {
		t.Fatalf("%+v %v", acc, err)
	}
	var out syncBuf
	code, err := Exec{}.RunCommand(context.Background(), CommandSpec{Dir: dir, Script: `id -u; id -G`, Owner: acc.Owner,
		Groups: []uint32{65534, 4242}, Timeout: 10 * time.Second}, &out)
	if err != nil || code != 0 {
		t.Fatalf("%d %v %s", code, err, out.String())
	}
	if s := out.String(); !strings.HasPrefix(s, "65534\n") || !strings.Contains(s, "4242") {
		t.Errorf("Benutzer oder Zusatzgruppen fehlen:\n%s", s)
	}
}
