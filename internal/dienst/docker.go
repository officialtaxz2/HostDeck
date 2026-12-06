package dienst

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/ueberwachung"
)

// Docker einrichten: Auf einem frischen Server, etwa einem gerade
// gekoppelten Nebenserver, fehlt Docker oft. Der Leitstand richtet es auf
// Wunsch ein; der Hauptserver reicht den Auftrag über die Server-Wahl
// weiter (?server=NAME), ausgeführt wird auf dem Server selbst.

// DockerSetup prüft und richtet Docker samt Compose ein.
type DockerSetup interface {
	// Ready sagt, ob Docker mit Compose antwortet, und nennt die Version.
	Ready(ctx context.Context) (version string, err error)
	// Setup startet einen gestoppten Docker-Dienst oder installiert Docker
	// mit dem offiziellen Skript; es nimmt die Laufsperre selbst.
	Setup(ctx context.Context, w io.Writer) error
}

// DockerState ist die Antwort auf GET und POST /api/docker/einrichten.
type DockerState struct {
	Ready   bool       `json:"bereit"`
	Version string     `json:"version,omitempty"`
	Missing string     `json:"fehlt,omitempty"` // warum Docker nicht antwortet
	Job     *BackupJob `json:"lauf,omitempty"`
}

// dockerMissing fragt Docker für den Kurzstand, höchstens jede Minute
// (Ready startet zwei Programme); nach „Docker einrichten“ gleich neu.
func (d *Dienst) dockerMissing() string {
	if d.Docker == nil {
		return ""
	}
	d.mu.Lock()
	at, miss := d.dkAt, d.dkMiss
	d.mu.Unlock()
	now := d.now()
	if !at.IsZero() && now.Sub(at) < time.Minute {
		return miss
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	miss = ""
	if _, err := d.Docker.Ready(ctx); err != nil {
		miss = err.Error()
	}
	d.mu.Lock()
	d.dkAt, d.dkMiss = now, miss
	d.mu.Unlock()
	return miss
}

func (d *Dienst) dockerState(ctx context.Context, from int) DockerState {
	var s DockerState
	if v, err := d.Docker.Ready(ctx); err == nil {
		s.Ready, s.Version = true, v
	} else {
		s.Missing = err.Error()
	}
	d.mu.Lock()
	s.Job = runSnapshot(d.drun, from)
	d.mu.Unlock()
	return s
}

// handleDocker: GET /api/docker/einrichten?ab=N
func (d *Dienst) handleDocker(w http.ResponseWriter, r *http.Request) {
	if d.Docker == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Docker einrichten geht hier nicht."})
		return
	}
	from, _ := strconv.Atoi(r.URL.Query().Get("ab"))
	writeJSON(w, http.StatusOK, d.dockerState(r.Context(), from))
}

// handleDockerSetup: POST /api/docker/einrichten
func (d *Dienst) handleDockerSetup(w http.ResponseWriter, r *http.Request) {
	if d.Docker == nil {
		writeJSON(w, http.StatusNotFound, apiError{Error: "Docker einrichten geht hier nicht."})
		return
	}
	if _, err := d.Docker.Ready(r.Context()); err == nil {
		writeJSON(w, http.StatusConflict, apiError{Error: "Docker mit Compose läuft hier schon."})
		return
	}
	gate, addr := visitor(r)
	d.mu.Lock()
	if d.drun != nil && d.drun.job.Running {
		d.mu.Unlock()
		writeJSON(w, http.StatusConflict, apiError{Error: "Docker wird hier gerade eingerichtet."})
		return
	}
	run := &backupRun{job: &BackupJob{Running: true, Kind: "docker", Started: d.now(), Lines: []string{}}, addr: addr, gate: gate}
	d.drun = run
	d.mu.Unlock()
	base := d.ctx
	if base == nil {
		base = context.Background()
	}
	d.note(protokoll.Entry{Kind: protokoll.Lauf, Text: "Docker einrichten gestartet", Addr: addr, Gate: gate})
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		err := d.Docker.Setup(base, jobOutput{d: d, run: run})
		code, text := 0, "Docker eingerichtet"
		if err != nil {
			code, text = 1, "Docker einrichten ging nicht: "+clip(err.Error())
			_, _ = jobOutput{d: d, run: run}.Write([]byte("  ✗ " + err.Error() + "\n"))
		}
		now := d.now()
		d.mu.Lock()
		run.closing = true
		run.job.Running, run.job.Done, run.job.Code = false, &now, code
		d.dkAt = time.Time{} // der Kurzstand fragt gleich neu
		d.mu.Unlock()
		d.note(protokoll.Entry{Kind: protokoll.Lauf, Text: text, Addr: addr, Gate: gate})
		level := ueberwachung.LevelOK
		if err != nil {
			level = ueberwachung.LevelWarn
		}
		_ = d.Events.Add(ueberwachung.Happening{Kind: ueberwachung.HapSystem, Level: level, Title: text, Link: "#/projekte"})
	}()
	writeJSON(w, http.StatusAccepted, d.dockerState(r.Context(), 0))
}
