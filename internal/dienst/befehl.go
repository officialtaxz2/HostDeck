package dienst

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/melden"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
)

// Eigene Befehle beim Aktualisieren: setzen, ansehen und entfernen nur als
// root am Server (sudo hostdeck befehl), über /intern/. Unter /api/ gibt es
// keinen Weg, einen Befehl zu schreiben.

// CommandRequest setzt oder entfernt den eigenen Befehl eines Projekts.
type CommandRequest struct {
	Project string `json:"projekt"`
	Command string `json:"befehl,omitempty"`
	Dir     string `json:"ordner,omitempty"`
	Timeout string `json:"zeitlimit,omitempty"`
}

// CommandReply ist die Antwort auf das Setzen.
type CommandReply struct {
	File  *befehl.Datei `json:"datei"`
	Sum   string        `json:"pruefsumme"`
	Notes []string      `json:"hinweise"`
	// Before ist der Befehl, der vorher galt; nil: keiner.
	Before *befehl.Datei `json:"vorher,omitempty"`
}

// CommandRemoved ist die Antwort auf das Entfernen.
type CommandRemoved struct {
	Removed bool `json:"entfernt"`
}

// commandChecker prüft einen Befehl gegen das Projekt (Updater).
type commandChecker interface {
	CheckFile(ctx context.Context, d *befehl.Datei) ([]string, error)
}

func (d *Dienst) handleCommands(w http.ResponseWriter, r *http.Request) {
	list, err := d.Befehle.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	if list == nil {
		list = []befehl.Entry{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (d *Dienst) handleSetCommand(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	// Größer als decode erlaubt: JSON schreibt & als &.
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	f, err := befehl.New(req.Project, req.Command, req.Dir, req.Timeout, d.now())
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, apiError{Error: err.Error()})
		return
	}
	var notes []string
	if c, ok := d.Updates.(commandChecker); ok && c != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		notes, err = c.CheckFile(ctx, f)
		cancel()
		if err != nil {
			code := http.StatusUnprocessableEntity
			if !errors.Is(err, aktualisieren.ErrBadChoice) && !errors.Is(err, aktualisieren.ErrNotFound) {
				code = http.StatusBadGateway
			}
			writeJSON(w, code, apiError{Error: err.Error()})
			return
		}
	}
	before, _, err := d.Befehle.Get(req.Project)
	if err != nil && !errors.Is(err, befehl.ErrNone) {
		// Eine kaputte Datei wird ersetzt; das Protokoll sagt es.
		notes = append(notes, "Die bisherige Befehlsdatei war nicht lesbar ("+err.Error()+") und ist jetzt ersetzt.")
	}
	sum, err := d.Befehle.Put(f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	what := "gesetzt"
	if before != nil {
		what = "geändert"
	}
	d.note(protokoll.Entry{Kind: protokoll.Projekt, Addr: AdminAddr,
		Text:    clip("Eigener Befehl für " + f.Projekt + " " + what + " (am Server): " + f.Aktualisieren.Befehl),
		Details: commandDetails(f, before)})
	d.logf("Eigener Befehl für %s %s", f.Projekt, what)
	if notes == nil {
		notes = []string{}
	}
	writeJSON(w, http.StatusOK, CommandReply{File: f, Sum: sum, Notes: notes, Before: before})
}

func (d *Dienst) handleRemoveCommand(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	if !decode(w, r, &req) {
		return
	}
	if !befehl.ValidProject(req.Project) || req.Command != "" || req.Dir != "" || req.Timeout != "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Ungültiger Projektname."})
		return
	}
	before, _, _ := d.Befehle.Get(req.Project)
	removed, err := d.Befehle.Remove(req.Project)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiError{Error: err.Error()})
		return
	}
	if removed {
		text := "Eigener Befehl für " + req.Project + " entfernt (am Server); Aktualisieren läuft wieder wie üblich"
		var details []string
		if before != nil {
			details = []string{clipLong("Bisher: " + before.Aktualisieren.Befehl)}
		}
		d.note(protokoll.Entry{Kind: protokoll.Projekt, Addr: AdminAddr, Text: clip(text), Details: details})
		d.logf("Eigener Befehl für %s entfernt", req.Project)
	}
	writeJSON(w, http.StatusOK, CommandRemoved{Removed: removed})
}

// commandDetails sind die Einzelheiten im Protokoll: der ganze Wortlaut,
// Ordner, Zeitlimit und was vorher galt.
func commandDetails(f, before *befehl.Datei) []string {
	out := []string{clipLong("Befehl: " + f.Aktualisieren.Befehl)}
	if f.Aktualisieren.Ordner != "" {
		out = append(out, clipLong("Ordner: "+f.Aktualisieren.Ordner))
	}
	out = append(out, "Zeitlimit: "+f.Timeout().String())
	if f.Herkunft.Art != befehl.AmServer {
		out = append(out, clipLong("Herkunft: "+f.Herkunft.Text()))
	}
	if before != nil {
		out = append(out, clipLong("Vorher: "+before.Aktualisieren.Befehl))
	}
	return out
}

// commandWording ist der Wortlaut des Befehls für das Protokoll eines
// Laufs, wenn die Datei noch die der Vorschau ist.
func (d *Dienst) commandWording(project, sum string) string {
	if d.Befehle == nil {
		return ""
	}
	f, now, err := d.Befehle.Get(project)
	if err != nil || now != sum {
		return ""
	}
	return strings.TrimSpace(f.Aktualisieren.Befehl)
}

// noteArrivedCommands: Per Verschieben kamen eigene Befehle an. Sie gelten
// sofort; Protokoll und Mitteilung sagen es, mit Wortlaut.
func (d *Dienst) noteArrivedCommands(projects []string) {
	for _, p := range projects {
		text := "Eigener Befehl für " + p + " kam per Verschieben an und gilt hier beim Aktualisieren"
		var details []string
		wording := ""
		if d.Befehle != nil {
			if f, _, err := d.Befehle.Get(p); err == nil {
				wording = f.Aktualisieren.Befehl
				text += ": " + wording
				details = commandDetails(f, nil)
			}
		}
		d.note(protokoll.Entry{Kind: protokoll.Projekt, Text: clip(text), Details: details, Addr: "Hauptserver"})
		msg := "Beim Aktualisieren von " + p + " läuft hier statt Compose der mitgebrachte Befehl"
		if wording != "" {
			msg += ":\n" + clipLong(wording)
		}
		msg += "\nAnsehen, ändern oder entfernen am Server: sudo hostdeck befehl " + p
		d.sendNotice(melden.Message{Title: p + ": eigener Befehl mitgebracht", Text: msg, Priority: 3, Tags: []string{"wrench"}, Tag: "befehl-" + p})
	}
}
