package dienst

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/lauf"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/pruefung"
)

// Prüfung: sucht nach Problemen, die schon länger da sind (Paket pruefung).
// Prüfen liest nur und braucht keine Laufsperre. Beheben ist ein Eingriff
// wie jeder andere: Vorschau, Passwort, Laufsperre, Protokoll, Rückweg.

// Check ist die Prüfung.
type Check interface {
	Overview() pruefung.Overview
	CheckNow(ctx context.Context) error
	Plan(ctx context.Context, key string) (pruefung.Plan, error)
	Apply(ctx context.Context, key, stand string) (string, error)
	Keep(key string, on bool) (string, error)
	Kick()
	Loop(ctx context.Context)
}

// kickCheck stößt die Prüfung an, wenn es sie hier gibt.
func (d *Dienst) kickCheck() {
	if d.Check != nil {
		d.Check.Kick()
	}
}

func checkStatus(err error) int {
	switch {
	case errors.Is(err, pruefung.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, pruefung.ErrNoFix):
		return http.StatusBadRequest
	case errors.Is(err, pruefung.ErrChanged), errors.Is(err, pruefung.ErrRunning):
		return http.StatusConflict
	}
	return http.StatusUnprocessableEntity
}

func (d *Dienst) handleCheck(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.Check.Overview())
}

// handleCheckStart prüft im Hintergrund; die Website fragt den Stand ab.
func (d *Dienst) handleCheckStart(w http.ResponseWriter, _ *http.Request) {
	if i, err := lauf.CurrentIn(d.RunDir); err == nil && i != nil {
		writeJSON(w, http.StatusConflict, apiError{Error: (&lauf.BusyError{Info: i}).Error()})
		return
	}
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if !d.Check.Overview().Running {
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			if err := d.Check.CheckNow(ctx); err != nil && !errors.Is(err, pruefung.ErrRunning) {
				d.logf("Prüfung: %v", err)
			}
		}()
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

type checkRequest struct {
	Key   string `json:"schluessel"`
	Stand string `json:"stand"`
}

func (d *Dienst) handleCheckPlan(w http.ResponseWriter, r *http.Request) {
	var req checkRequest
	if !decode(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	p, err := d.Check.Plan(ctx, req.Key)
	if err != nil {
		writeJSON(w, checkStatus(err), apiError{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (d *Dienst) handleCheckFix(w http.ResponseWriter, r *http.Request) {
	var req checkRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Stand == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Erst die Vorschau öffnen."})
		return
	}
	gate, addr := visitor(r)
	d.withLock(w, "Befund der Prüfung beheben", func() {
		// Bricht der Browser ab, macht HostDeck den Schritt trotzdem fertig.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
		defer cancel()
		msg, err := d.Check.Apply(ctx, req.Key, req.Stand)
		if err != nil {
			d.noteLong(protokoll.Pruefung, "Beheben ging nicht: "+err.Error(), gate, addr)
			writeJSON(w, checkStatus(err), apiError{Error: err.Error()})
			return
		}
		d.noteLong(protokoll.Pruefung, msg, gate, addr)
		writeJSON(w, http.StatusOK, ChangeReply{Result: msg})
	})
}

// handleCheckKeep: ohne Passwort, es ändert nichts am Server.
func (d *Dienst) handleCheckKeep(w http.ResponseWriter, r *http.Request) {
	var req keepRequest
	if !decode(w, r, &req) {
		return
	}
	msg, err := d.Check.Keep(req.Key, !req.Back)
	if err != nil {
		writeJSON(w, checkStatus(err), apiError{Error: err.Error()})
		return
	}
	gate, addr := visitor(r)
	d.noteLong(protokoll.Pruefung, msg, gate, addr)
	d.forgetHints()
	writeJSON(w, http.StatusOK, ChangeReply{Result: msg})
}
