package dienst

import (
	"context"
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

type fakeCaddySetup struct {
	mu      sync.Mutex
	ready   bool
	blocked string
	fail    bool
	gate    chan struct{}
}

func (f *fakeCaddySetup) Missing(context.Context) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ready {
		return ""
	}
	return "Caddy ist hier nicht installiert"
}

func (f *fakeCaddySetup) Blocked(context.Context) string { return f.blocked }

func (f *fakeCaddySetup) Setup(_ context.Context, w io.Writer) error {
	fmt.Fprintln(w, "  Caddy aus der offiziellen Paketquelle von Caddy installieren …")
	<-f.gate
	if f.fail {
		return errors.New("kein Internet")
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	fmt.Fprintln(w, "  ✓ Caddy läuft als Dienst")
	return nil
}

func TestCaddyEinrichtenImLeitstand(t *testing.T) {
	login := func(t *testing.T, r *rig) string {
		t.Helper()
		ctx := context.Background()
		if err := r.c.SetPassword(ctx, testPW); err != nil {
			t.Fatal(err)
		}
		sid, err := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
		if err != nil {
			t.Fatal(err)
		}
		return sid
	}
	for _, fail := range []bool{false, true} {
		f := &fakeCaddySetup{fail: fail, gate: make(chan struct{})}
		r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Caddy = f })
		sid := login(t, r)
		if code, b := r.api(t, "GET", "/api/caddy/einrichten", sid, ""); code != 200 || !strings.Contains(b, `"bereit":false`) || !strings.Contains(b, "nicht installiert") {
			t.Fatalf("Zustand: %d %s", code, b)
		}
		if code, b := r.api(t, "POST", "/api/caddy/einrichten", sid, ""); code != http.StatusForbidden || !strings.Contains(b, `"bestaetigen":true`) {
			t.Fatalf("ohne Bestätigung: %d %s", code, b)
		}
		r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
		if code, b := r.api(t, "POST", "/api/caddy/einrichten", sid, ""); code != http.StatusAccepted || !strings.Contains(b, `"laeuft":true`) {
			t.Fatalf("Start: %d %s", code, b)
		}
		if code, _ := r.api(t, "POST", "/api/caddy/einrichten", sid, ""); code != http.StatusConflict {
			t.Fatalf("zweimal: %d", code)
		}
		close(f.gate)
		var b string
		for i := 0; i < 100; i++ {
			_, b = r.api(t, "GET", "/api/caddy/einrichten", sid, "")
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
			if code, _ := r.api(t, "POST", "/api/caddy/einrichten", sid, ""); code != http.StatusConflict {
				t.Errorf("läuft schon: %d", code)
			}
		}
	}

	// Ein anderer Webserver auf 80/443: kein Start, der Grund steht in der
	// Antwort.
	f := &fakeCaddySetup{blocked: "Auf Port 80 lauscht hier schon ein anderes Programm", gate: make(chan struct{})}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Caddy = f })
	sid := login(t, r)
	if code, b := r.api(t, "GET", "/api/caddy/einrichten", sid, ""); code != 200 || !strings.Contains(b, `"belegt":"Auf Port 80`) {
		t.Fatalf("Zustand belegt: %d %s", code, b)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, b := r.api(t, "POST", "/api/caddy/einrichten", sid, ""); code != http.StatusConflict || !strings.Contains(b, "Port 80") {
		t.Fatalf("belegt: %d %s", code, b)
	}

	// Ohne Caddy-Einrichtung: 404.
	r, _ = doorRigWith(t, nil, nil)
	sid = login(t, r)
	if code, _ := r.api(t, "GET", "/api/caddy/einrichten", sid, ""); code != http.StatusNotFound {
		t.Errorf("ohne: %d", code)
	}
}
