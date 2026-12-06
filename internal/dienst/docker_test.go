package dienst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/web"
)

type fakeDockerSetup struct {
	mu    sync.Mutex
	ready bool
	fail  bool
	gate  chan struct{}
}

func (f *fakeDockerSetup) Ready(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ready {
		return "29.1 mit Compose 2.40", nil
	}
	return "", errors.New("Docker ist hier nicht installiert")
}

func (f *fakeDockerSetup) Setup(_ context.Context, w io.Writer) error {
	fmt.Fprintln(w, "  Docker samt Compose installieren …")
	<-f.gate
	if f.fail {
		return errors.New("kein Internet")
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	fmt.Fprintln(w, "  ✓ Docker 29.1 mit Compose 2.40 läuft")
	return nil
}

func TestDockerEinrichtenImLeitstand(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := &fakeDockerSetup{fail: fail, gate: make(chan struct{})}
		r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Docker = f })
		ctx := context.Background()
		if err := r.c.SetPassword(ctx, testPW); err != nil {
			t.Fatal(err)
		}
		sid, err := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
		if err != nil {
			t.Fatal(err)
		}
		if code, b := r.api(t, "GET", "/api/docker/einrichten", sid, ""); code != 200 || !strings.Contains(b, `"bereit":false`) || !strings.Contains(b, "nicht installiert") {
			t.Fatalf("Zustand: %d %s", code, b)
		}
		// Einrichten ändert den Server: nur mit Bestätigung.
		if code, b := r.api(t, "POST", "/api/docker/einrichten", sid, ""); code != http.StatusForbidden || !strings.Contains(b, `"bestaetigen":true`) {
			t.Fatalf("ohne Bestätigung: %d %s", code, b)
		}
		r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
		if code, b := r.api(t, "POST", "/api/docker/einrichten", sid, ""); code != http.StatusAccepted || !strings.Contains(b, `"laeuft":true`) {
			t.Fatalf("Start: %d %s", code, b)
		}
		if code, _ := r.api(t, "POST", "/api/docker/einrichten", sid, ""); code != http.StatusConflict {
			t.Fatalf("zweimal: %d", code)
		}
		close(f.gate)
		var b string
		for i := 0; i < 100; i++ {
			_, b = r.api(t, "GET", "/api/docker/einrichten", sid, "")
			if strings.Contains(b, `"laeuft":false`) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		want := `"bereit":true`
		if fail {
			want = "✗ kein Internet"
		}
		if !strings.Contains(b, want) || !strings.Contains(b, "installieren …") {
			t.Fatalf("fail=%v: Ende: %s", fail, b)
		}
		if !fail {
			if code, _ := r.api(t, "POST", "/api/docker/einrichten", sid, ""); code != http.StatusConflict {
				t.Errorf("läuft schon: %d", code)
			}
		}
	}
	// Ohne Docker-Einrichtung (etwa nicht als root): 404.
	r, _ := doorRigWith(t, nil, nil)
	ctx := context.Background()
	r.c.SetPassword(ctx, testPW)
	sid, _ := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	if code, _ := r.api(t, "GET", "/api/docker/einrichten", sid, ""); code != http.StatusNotFound {
		t.Errorf("ohne: %d", code)
	}
}

// Der Kurzstand nennt, was Docker fehlt, auch wenn nur Compose fehlt (dann
// gibt es gruppen). Er fragt höchstens jede Minute, nach dem Einrichten
// gleich neu.
func TestKurzstandDockerFehlt(t *testing.T) {
	now := time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)
	f := &fakeDockerSetup{gate: make(chan struct{})}
	d := &Dienst{Docker: f, Now: func() time.Time { return now }}
	if got := d.kurzstand().DockerMissing; got != "Docker ist hier nicht installiert" {
		t.Fatalf("fehlt: %q", got)
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	if got := d.kurzstand().DockerMissing; got == "" {
		t.Error("vor Ablauf der Minute schon neu gefragt")
	}
	now = now.Add(61 * time.Second)
	if got := d.kurzstand().DockerMissing; got != "" {
		t.Errorf("nach einer Minute: %q", got)
	}
	d.dkAt, d.dkMiss = now, "alt"
	d.mu.Lock()
	d.dkAt = time.Time{} // wie nach „Docker einrichten“
	d.mu.Unlock()
	if got := d.kurzstand().DockerMissing; got != "" {
		t.Errorf("nach dem Einrichten: %q", got)
	}
	if b, _ := json.Marshal((&Dienst{}).kurzstand()); strings.Contains(string(b), "docker_fehlt") {
		t.Errorf("ohne Docker-Einrichtung: %s", b)
	}
}
