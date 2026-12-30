package caddy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Die Admin-Schnittstelle von Caddy (Standard localhost:2019) sagt, womit
// Caddy gerade wirklich läuft. HostDeck liest sie, um zu merken, ob das
// Caddyfile auf der Platte schon geladen ist, und legt darüber die alte
// Konfiguration zurück, wenn nach dem Neuladen eine Seite schlechter
// antwortet.

// ErrNoAdmin: Die Admin-Schnittstelle ist abgeschaltet.
var ErrNoAdmin = errors.New("die Admin-Schnittstelle von Caddy ist abgeschaltet")

const defaultAdmin = "localhost:2019"

// adminAddr liest die Adresse der Admin-Schnittstelle aus einer
// Konfiguration (Ausgabe von Adapt).
func adminAddr(config []byte) (network, addr string, err error) {
	var c struct {
		Admin struct {
			Disabled bool   `json:"disabled"`
			Listen   string `json:"listen"`
		} `json:"admin"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return "", "", err
	}
	if c.Admin.Disabled {
		return "", "", ErrNoAdmin
	}
	a := c.Admin.Listen
	if a == "" {
		a = defaultAdmin
	}
	if p, ok := strings.CutPrefix(a, "unix/"); ok {
		// unix//run/caddy.sock, auch mit Rechten: unix//run/caddy.sock|0200
		p, _, _ = strings.Cut(p, "|")
		return "unix", p, nil
	}
	a = strings.TrimPrefix(a, "tcp/")
	if strings.HasPrefix(a, ":") {
		a = "localhost" + a
	}
	return "tcp", a, nil
}

func adminDo(ctx context.Context, config []byte, method, path string, body []byte) ([]byte, error) {
	network, addr, err := adminAddr(config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}}
	host := addr
	if network == "unix" {
		host = "127.0.0.1"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+host+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Caddy antwortet mit Status %d", resp.StatusCode)
	}
	return b, nil
}

// Drift vergleicht das Caddyfile auf der Platte mit dem, womit Caddy läuft.
type Drift struct {
	Same bool
	// Where nennt den ersten Teil, der abweicht.
	Where string
	// Added und Gone sind Domains, die nach dem Neuladen dazukommen oder
	// wegfallen; Kept gibt es vorher und nachher.
	Added, Gone, Kept []string

	running []byte
	disk    []byte
}

// Fingerprint ändert sich, wenn sich einer der beiden Stände ändert.
func (d *Drift) Fingerprint() string {
	h := sha256.New()
	h.Write(d.running)
	h.Write([]byte{0})
	h.Write(d.disk)
	return hex.EncodeToString(h.Sum(nil))
}

// Drift liest beide Stände. Es ändert nichts: caddy adapt übersetzt nur,
// die Admin-Schnittstelle wird nur gelesen.
func (c *Caddy) Drift(ctx context.Context) (*Drift, error) {
	disk, err := c.Adapt(ctx, c.Config)
	if err != nil {
		return nil, err
	}
	running, err := adminDo(ctx, disk, http.MethodGet, "/config/", nil)
	if err != nil {
		return nil, fmt.Errorf("womit Caddy gerade läuft, ist nicht zu lesen: %w", err)
	}
	if bytes.Equal(bytes.TrimSpace(running), []byte("null")) {
		running = []byte("{}")
	}
	d := &Drift{running: running, disk: disk}
	if d.Same, d.Where, err = SameConfig(running, disk); err != nil {
		return nil, err
	}
	if d.Same {
		return d, nil
	}
	now, err := HostsFromJSON(running)
	if err != nil {
		return nil, err
	}
	then, err := HostsFromJSON(disk)
	if err != nil {
		return nil, err
	}
	for _, h := range then {
		if slices.Contains(now, h) {
			d.Kept = append(d.Kept, h)
		} else {
			d.Added = append(d.Added, h)
		}
	}
	for _, h := range now {
		if !slices.Contains(then, h) {
			d.Gone = append(d.Gone, h)
		}
	}
	return d, nil
}

// LoadDisk lädt das Caddyfile von der Platte. Antwortet danach eine der
// bleibenden Seiten schlechter als vorher, bekommt Caddy die alte
// Konfiguration zurück; die Dateien bleiben, wie sie sind. Der Fehler ist
// dann *ErrUndone.
func (a *Applier) LoadDisk(ctx context.Context, d *Drift) error {
	before := a.probeAll(ctx, d.Kept)
	if err := a.Caddy.Reload(ctx); err != nil {
		// Caddy läuft dann mit der alten Konfiguration weiter. systemd nennt
		// den Grund nicht; validate schon.
		if why := a.Caddy.Startable(ctx); why != nil && !errors.Is(why, ErrNoCheck) && ctx.Err() == nil {
			err = why
		}
		return &ErrUndone{Step: StepReload, Err: err}
	}
	bad := a.compare(ctx, d.Kept, before)
	if len(bad) == 0 {
		return nil
	}
	cause := errors.New("Abweichung bei " + strings.Join(bad, ", "))
	// Auch wenn der Auftrag abgebrochen wurde: Caddy muss zurück.
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if _, err := adminDo(uctx, d.disk, http.MethodPost, "/load", d.running); err != nil {
		return fmt.Errorf("%s: %v. Die alte Konfiguration ließ sich nicht zurücklegen: %v", StepCompare, cause, err)
	}
	return &ErrUndone{Step: StepCompare, Err: cause}
}
