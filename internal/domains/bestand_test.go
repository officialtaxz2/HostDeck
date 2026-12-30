package domains

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Für die Prüfung: alle Seiten ohne Abfrage, und welche davon nicht
// hierher zeigen müssen.
func TestListed(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	sites, env, err := e.s.Listed(ctx)
	if err != nil || env || len(sites) != 5 {
		t.Fatalf("%d Seiten, env %v, %v", len(sites), env, err)
	}
	for _, s := range sites {
		if s.Elsewhere || s.Live != nil {
			t.Errorf("%v: Elsewhere %v, Live %v", s.Hosts, s.Elsewhere, s.Live)
		}
	}

	write(t, e.cfg, read(t, e.cfg)+`
intern.example.org {
	tls internal
	reverse_proxy 127.0.0.1:3020
}

vpn.example.org {
	bind 10.8.0.1
	reverse_proxy 127.0.0.1:3021
}

mail.example.org {
	tls admin@example.org
	reverse_proxy 127.0.0.1:3022
}
`)
	write(t, filepath.Join(e.proj, "cloud.caddy"), "play.example.org {\n\treverse_proxy {$PLAY_ZIEL}\n}\n")
	sites, env, err = e.s.Listed(ctx)
	if err != nil || !env {
		t.Fatalf("env %v, %v", env, err)
	}
	got := map[string]bool{}
	for _, s := range sites {
		got[s.Hosts[0]] = s.Elsewhere
	}
	for h, want := range map[string]bool{"intern.example.org": true, "vpn.example.org": true, "mail.example.org": false, "work.example.org": false} {
		if v, ok := got[h]; !ok || v != want {
			t.Errorf("%s: Elsewhere %v (da: %v), erwartet %v", h, v, ok, want)
		}
	}
}

// Nach einem Umzug leitet HostDeck die Domain hier nur noch weiter.
func TestListedNachUmzug(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(e.dir, "sites")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, e.cfg, "import sites/*.caddy\n")
	write(t, filepath.Join(dir, "work.example.org.caddy"), string(ForwardSite([]string{"work.example.org"}, "203.0.113.7")))
	sites, _, err := e.s.Listed(context.Background())
	if err != nil || len(sites) != 1 || !sites[0].Elsewhere {
		t.Fatalf("%+v %v", sites, err)
	}
}
