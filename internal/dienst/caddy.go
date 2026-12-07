package dienst

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
)

// Caddy einrichten: Ohne Caddy als Dienst lassen sich auf einem Server
// keine Domains anlegen, und keine ziehen mit Projekten dorthin um. Der
// Leitstand richtet es auf Wunsch ein (Seite Domains); der Hauptserver
// reicht den Auftrag über die Server-Wahl weiter (?server=NAME), ausgeführt
// wird auf dem Server selbst.

// CaddySetup prüft und richtet Caddy als systemd-Dienst ein.
type CaddySetup interface {
	// Missing sagt, was fehlt; leer: Caddy läuft als Dienst.
	Missing(ctx context.Context) string
	// Blocked sagt, warum HostDeck Caddy hier nicht einrichtet (etwa ein
	// anderer Webserver auf Port 80 oder 443); leer: nichts im Weg.
	Blocked(ctx context.Context) string
	// Setup installiert Caddy, wenn es fehlt, ordnet ein unberührtes
	// Caddyfile und startet den Dienst; es nimmt die Laufsperre selbst.
	Setup(ctx context.Context, w io.Writer) error
}

// CaddyState ist die Antwort auf GET und POST /api/caddy/einrichten.
type CaddyState struct {
	Ready   bool       `json:"bereit"`
	Missing string     `json:"fehlt,omitempty"`
	Blocked string     `json:"belegt,omitempty"`
	Job     *BackupJob `json:"lauf,omitempty"`
}

func (d *Dienst) caddyState(ctx context.Context, from int) CaddyState {
	var s CaddyState
	if s.Missing = d.Caddy.Missing(ctx); s.Missing == "" {
		s.Ready = true
	} else {
		s.Blocked = d.Caddy.Blocked(ctx)
	}
	d.mu.Lock()
	s.Job = runSnapshot(d.crun, from)
	d.mu.Unlock()
	return s
}

// handleCaddy: GET /api/caddy/einrichten?ab=N
func (d *Dienst) handleCaddy(w http.ResponseWriter, r *http.Request) {
	if d.Caddy == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Caddy einrichten geht hier nicht."})
		return
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("ab"))
	writeJSON(w, http.StatusOK, d.caddyState(r.Context(), from))
}

// handleCaddySetup: POST /api/caddy/einrichten
func (d *Dienst) handleCaddySetup(w http.ResponseWriter, r *http.Request) {
	if d.Caddy == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Caddy einrichten geht hier nicht."})
		return
	}
	if d.Caddy.Missing(r.Context()) == "" {
		writeJSON(w, http.StatusConflict, apiError{Error: "Caddy läuft hier schon als Dienst."})
		return
	}
	if why := d.Caddy.Blocked(r.Context()); why != "" {
		writeJSON(w, http.StatusConflict, apiError{Error: why + "."})
		return
	}
	gate, addr := visitor(r)
	d.mu.Lock()
	if d.crun != nil && d.crun.job.Running {
		d.mu.Unlock()
		writeJSON(w, http.StatusConflict, apiError{Error: "Caddy wird hier gerade eingerichtet."})
		return
	}
	run := &backupRun{job: &BackupJob{Running: true, Kind: "caddy", Started: d.now(), Lines: []string{}}, addr: addr, gate: gate}
	d.crun = run
	d.mu.Unlock()
	base := d.ctx
	if base == nil {
		base = context.Background()
	}
	d.note(protokoll.Entry{Kind: protokoll.Lauf, Text: "Caddy einrichten gestartet", Addr: addr, Gate: gate})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := d.Caddy.Setup(base, jobOutput{d: d, run: run})
		code, text := 0, "Caddy eingerichtet"
		if err != nil {
			code, text = 1, "Caddy einrichten ging nicht: "+clip(err.Error())
			_, _ = jobOutput{d: d, run: run}.Write([]byte("  ✗ " + err.Error() + "\n"))
		}
		// Die Seite Domains liest Caddy gleich neu.
		if rf, ok := d.Domains.(interface{ Refresh() }); ok {
			rf.Refresh()
		}
		now := d.now()
		d.mu.Lock()
		run.closing = true
		run.job.Running, run.job.Done, run.job.Code = false, &now, code
		d.mu.Unlock()
		d.note(protokoll.Entry{Kind: protokoll.Lauf, Text: text, Addr: addr, Gate: gate})
		level := ueberwachung.LevelOK
		if err != nil {
			level = ueberwachung.LevelWarn
		}
		_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapSystem, Level: level, Title: text, Link: "#/domains"})
	}()
	writeJSON(w, http.StatusAccepted, d.caddyState(r.Context(), 0))
}
