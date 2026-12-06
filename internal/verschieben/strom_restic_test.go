package verschieben

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestResticDurchDenStrom sichert mit dem echten restic über das Relay und
// spielt aus dem Repository zurück, das Ingest auf der anderen Seite
// geschrieben hat. Nur mit HOSTDECK_RESTIC=/pfad/zu/restic.
func TestResticDurchDenStrom(t *testing.T) {
	bin := os.Getenv("HOSTDECK_RESTIC")
	if bin == "" {
		t.Skip("HOSTDECK_RESTIC nicht gesetzt")
	}
	tmp := t.TempDir()
	src := filepath.Join(tmp, "quelle")
	os.MkdirAll(filepath.Join(src, "unter"), 0o755)
	big := strings.Repeat("Daten für den Umzug ", 400000)
	os.WriteFile(filepath.Join(src, "a.txt"), []byte(big), 0o644)
	os.WriteFile(filepath.Join(src, "unter", "b.txt"), []byte("b"), 0o644)
	pw := filepath.Join(tmp, "pw")
	os.WriteFile(pw, []byte("geheim-zum-test"), 0o600)

	pr, pwr := io.Pipe()
	sink := NewSink(pwr, nil)
	rl, err := NewRelay(filepath.Join(tmp, "relay"), "hd", "k", sink)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rl)
	defer srv.Close()
	dst := filepath.Join(tmp, "ziel")
	got := make(chan error, 1)
	var rec Received
	go func() {
		var err error
		rec, err = Ingest(pr, dst, nil)
		io.Copy(io.Discard, pr)
		got <- err
	}()
	run := func(env []string, args ...string) string {
		cmd := exec.CommandContext(context.Background(), bin, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	relayEnv := []string{"RESTIC_REPOSITORY=rest:" + srv.URL + "/", "RESTIC_PASSWORD_FILE=" + pw,
		"RESTIC_REST_USERNAME=hd", "RESTIC_REST_PASSWORD=k", "RESTIC_CACHE_DIR=" + filepath.Join(tmp, "cache")}
	run(relayEnv, "init")
	run(relayEnv, "backup", "--host", "q", "--tag", "vorlauf", src)
	os.WriteFile(filepath.Join(src, "unter", "b.txt"), []byte("b geändert"), 0o644)
	run(relayEnv, "backup", "--force", "--host", "q", "--tag", "final", src)
	if err := sink.Put(Frame{Kind: KindEnd, Body: []byte(`{"ok":true}`)}); err != nil {
		t.Fatal(err)
	}
	pwr.Close()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if rec.Objects == 0 || string(rec.End) != `{"ok":true}` {
		t.Fatalf("empfangen: %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(tmp, "relay", "data")); err == nil {
		entries, _ := filepath.Glob(filepath.Join(tmp, "relay", "data", "*", "*"))
		if len(entries) > 0 {
			t.Fatalf("Daten liegen auf der Quelle: %v", entries)
		}
	}
	localEnv := []string{"RESTIC_REPOSITORY=" + dst, "RESTIC_PASSWORD_FILE=" + pw, "RESTIC_CACHE_DIR=" + filepath.Join(tmp, "cache2")}
	run(localEnv, "check", "--read-data")
	out := filepath.Join(tmp, "zurueck")
	run(localEnv, "restore", "latest", "--tag", "final", "--target", out)
	b, err := os.ReadFile(filepath.Join(out, src, "unter", "b.txt"))
	if err != nil || string(b) != "b geändert" {
		t.Fatalf("b.txt: %q %v", b, err)
	}
	a, _ := os.ReadFile(filepath.Join(out, src, "a.txt"))
	if string(a) != big {
		t.Fatal("a.txt kam anders an")
	}
}
