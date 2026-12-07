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

// Eigene Befehle beim Aktualisieren: setzen, ansehen und entfernen als root
// am Server (sudo hostdeck befehl, über /intern/) oder im Leitstand (/api/,
// Setzen nur mit frisch eingegebenem Passwort). Jede Änderung steht im
// Protokoll und geht als Mitteilung hinaus.

// CommandRequest setzt oder entfernt den eigenen Befehl eines Projekts.
type CommandRequest struct {
	Project string `json:"projekt"`
	Command string `json:"befehl,omitempty"`
	Dir     string `json:"ordner,omitempty"`
	Timeout string `json:"zeitlimit,omitempty"`
	// WithoutGit erlaubt den Befehl auch, wenn der Projektordner nicht in
	// Git liegt (--ohne-git).
	WithoutGit bool `json:"ohne_git,omitempty"`
}

// CommandReply ist die Antwort auf das Setzen.
type CommandReply struct {
	File *befehl.Datei `json:"datei"`
	Sum  string        `json:"pruefsumme"`
	// RunAs: wo und als wer er läuft; nil, wenn der Dienst nicht prüft.
	RunAs *aktualisieren.RunAs `json:"laeuft,omitempty"`
	// Warnings braucht Vorsicht (Rechte, Start verhindert); Notes ist zur
	// Kenntnis.
	Warnings []string `json:"warnungen"`
	Notes    []string `json:"hinweise"`
	// Before ist der Befehl, der vorher galt; nil: keiner.
	Before *befehl.Datei `json:"vorher,omitempty"`
	// Unchanged: So ist er schon gesetzt; Setzen ändert nichts und meldet
	// nichts.
	Unchanged bool `json:"unveraendert,omitempty"`
}

// CommandRemoved ist die Antwort auf das Entfernen.
type CommandRemoved struct {
	Removed bool `json:"entfernt"`
}

// commandChecker prüft einen Befehl gegen das Projekt (Updater).
type commandChecker interface {
	CheckFile(ctx context.Context, d *befehl.Datei) (aktualisieren.FileCheck, error)
}

// Der Updater prüft; ändert sich seine Signatur, fällt es hier auf und
// nicht erst still beim Setzen.
var _ commandChecker = (*aktualisieren.Updater)(nil)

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
	// Größer als decode erlaubt: JSON schreibt & als \u0026.
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	d.setCommand(w, r, req, commandSource{addr: AdminAddr}, false)
}

func (d *Dienst) handleRemoveCommand(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	if !decode(w, r, &req) {
		return
	}
	d.removeCommand(w, req, commandSource{addr: AdminAddr})
}

// Im Leitstand: Vorschau ohne Bestätigung, Setzen nur mit frisch
// eingegebenem Passwort, Entfernen mit Bestätigung (siehe dienst.go).

func (d *Dienst) handleCommandPreview(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	d.setCommand(w, r, req, webSource(r), true)
}

func (d *Dienst) handleCommandSave(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	if err := decodeShift(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "Anfrage nicht lesbar."})
		return
	}
	d.setCommand(w, r, req, webSource(r), false)
}

func (d *Dienst) handleCommandRemove(w http.ResponseWriter, r *http.Request) {
	var req CommandRequest
	if !decode(w, r, &req) {
		return
	}
	d.removeCommand(w, req, webSource(r))
}

// commandSource sagt, wo ein Befehl gesetzt oder entfernt wird: am Server
// (sudo hostdeck befehl) oder im Leitstand, dann mit Adresse und Eingang.
type commandSource struct {
	web        bool
	addr, gate string
}

func webSource(r *http.Request) commandSource {
	gate, addr := visitor(r)
	return commandSource{web: true, addr: addr, gate: gate}
}

func (s commandSource) where() string {
	if s.web {
		return "im Leitstand"
	}
	return "am Server"
}

// setCommand prüft einen Befehl gegen das Projekt und speichert ihn; mit
// dryRun nur die Prüfung (Vorschau im Leitstand).
func (d *Dienst) setCommand(w http.ResponseWriter, r *http.Request, req CommandRequest, src commandSource, dryRun bool) {
	f, err := befehl.New(req.Project, req.Command, req.Dir, req.Timeout, d.now())
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, commandError(err))
		return
	}
	f.Aktualisieren.OhneGit = req.WithoutGit
	if src.web {
		f.Herkunft.Von = befehl.ImLeitstand
	}
	var fc aktualisieren.FileCheck
	var runAs *aktualisieren.RunAs
	if c, ok := d.Updates.(commandChecker); ok && c != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		fc, err = c.CheckFile(ctx, f)
		cancel()
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, commandError(err))
			return
		}
		runAs = &fc.RunAs
	}
	notes, warnings := fc.Notes, fc.Warnings
	before, beforeSum, err := d.Befehle.Get(req.Project)
	if err != nil && !errors.Is(err, befehl.ErrNone) {
		// Eine kaputte Datei wird ersetzt; das Protokoll sagt es.
		notes = append(notes, "Die bisherige Befehlsdatei war nicht lesbar ("+err.Error()+") und wird ersetzt.")
	}
	if notes == nil {
		notes = []string{}
	}
	if warnings == nil {
		warnings = []string{}
	}
	same := before != nil && before.Aktualisieren == f.Aktualisieren && before.Herkunft.Art == f.Herkunft.Art && before.Herkunft.Von == f.Herkunft.Von
	if dryRun || same {
		rep := CommandReply{File: f, RunAs: runAs, Warnings: warnings, Notes: notes, Before: before, Unchanged: same}
		if same && !dryRun {
			rep.File, rep.Sum = before, beforeSum
		}
		writeJSON(w, http.StatusOK, rep)
		return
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
	d.note(protokoll.Entry{Kind: protokoll.Projekt, Addr: src.addr, Gate: src.gate,
		Text:    clip("Eigener Befehl für " + f.Projekt + " " + what + " (" + src.where() + "): " + f.Aktualisieren.Befehl),
		Details: commandDetails(f, before)})
	d.logf("Eigener Befehl für %s %s (%s)", f.Projekt, what, src.where())
	msg := "Beim Aktualisieren von " + f.Projekt + " läuft jetzt statt Compose:\n" + clipLong(f.Aktualisieren.Befehl)
	d.commandNotice(f.Projekt, "eigener Befehl "+what, msg, src)
	writeJSON(w, http.StatusOK, CommandReply{File: f, Sum: sum, RunAs: runAs, Warnings: warnings, Notes: notes, Before: before})
}

func (d *Dienst) removeCommand(w http.ResponseWriter, req CommandRequest, src commandSource) {
	if !befehl.ValidProject(req.Project) || req.Command != "" || req.Dir != "" || req.Timeout != "" || req.WithoutGit {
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
		text := "Eigener Befehl für " + req.Project + " entfernt (" + src.where() + "); Aktualisieren läuft wieder wie üblich"
		var details []string
		msg := "Aktualisieren läuft für " + req.Project + " wieder wie üblich mit Compose."
		if before != nil {
			details = []string{clipLong("Bisher: " + before.Aktualisieren.Befehl)}
			msg += "\nBisher: " + clipLong(before.Aktualisieren.Befehl)
		}
		d.note(protokoll.Entry{Kind: protokoll.Projekt, Addr: src.addr, Gate: src.gate, Text: clip(text), Details: details})
		d.logf("Eigener Befehl für %s entfernt (%s)", req.Project, src.where())
		d.commandNotice(req.Project, "eigener Befehl entfernt", msg, src)
	}
	writeJSON(w, http.StatusOK, CommandRemoved{Removed: removed})
}

// fieldError ist ein Fehler mit dem Feld, an dem er liegt (Leitstand).
type fieldError struct {
	Error string `json:"error"`
	Field string `json:"feld,omitempty"`
}

func commandError(err error) fieldError {
	var de *befehl.DirError
	if errors.As(err, &de) {
		return fieldError{Error: err.Error(), Field: "ordner"}
	}
	return fieldError{Error: err.Error()}
}

// commandNotice: Jede Änderung an einem eigenen Befehl geht als Mitteilung
// hinaus, mit Ort und Adresse: Ein Befehl läuft mit den Rechten des
// Projektordners, oft mit Zugriff auf Docker. Ohne Tag: Eine Mitteilung mit
// Tag ersetzt die vorige zum selben Anlass (Ausgang, Web Push, Handy). Wer
// einen Befehl setzt und gleich wieder zurücksetzt, ließe so nur die letzte
// stehen; jede Änderung soll aber sichtbar bleiben.
func (d *Dienst) commandNotice(project, title, msg string, src commandSource) {
	who := src.where()
	if src.web && src.addr != "" {
		who += " von " + src.addr
	}
	msg += "\nGeändert " + who + ". Ansehen im Leitstand unter Projekte › " + project + " › Version oder am Server: sudo hostdeck befehl " + project
	d.sendNotice(melden.Message{Title: project + ": " + title, Text: msg, Priority: 3, Tags: []string{"wrench"}})
}

// commandDetails sind die Einzelheiten im Protokoll: der ganze Wortlaut,
// Ordner, Zeitlimit und was vorher galt.
func commandDetails(f, before *befehl.Datei) []string {
	out := []string{clipLong("Befehl: " + f.Aktualisieren.Befehl)}
	if f.Aktualisieren.Ordner != "" {
		out = append(out, clipLong("Ordner: "+f.Aktualisieren.Ordner))
	}
	out = append(out, "Zeitlimit: "+f.TimeoutText())
	if f.Aktualisieren.OhneGit {
		out = append(out, "Ohne Git erlaubt")
	}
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

// noteArrivedCommands: Per Verschieben oder aus einem Backup kamen eigene
// Befehle an. Sie gelten sofort; Protokoll und Mitteilung sagen es, mit
// Wortlaut.
func (d *Dienst) noteArrivedCommands(projects []string, fromBackup bool) {
	how, addr := "per Verschieben", "Hauptserver"
	if fromBackup {
		how, addr = "aus dem Backup", "Zurückspielen"
	}
	for _, p := range projects {
		text := "Eigener Befehl für " + p + " kam " + how + " an und gilt hier beim Aktualisieren"
		var details []string
		wording := ""
		if d.Befehle != nil {
			f, _, err := d.Befehle.Get(p)
			if err == nil {
				wording = f.Aktualisieren.Befehl
				text += ": " + wording
				details = commandDetails(f, nil)
			}
			// Inzwischen wieder entfernt (etwa mit der Probe-Kopie): nichts
			// mehr zu melden.
			if fromBackup && errors.Is(err, befehl.ErrNone) {
				continue
			}
		}
		d.note(protokoll.Entry{Kind: protokoll.Projekt, Text: clip(text), Details: details, Addr: addr})
		msg := "Beim Aktualisieren von " + p + " läuft hier statt Compose der mitgebrachte Befehl"
		if wording != "" {
			msg += ":\n" + clipLong(wording)
		}
		msg += "\nAnsehen, ändern oder entfernen im Leitstand unter Projekte › " + p + " › Version oder am Server: sudo hostdeck befehl " + p
		d.sendNotice(melden.Message{Title: p + ": eigener Befehl mitgebracht", Text: msg, Priority: 3, Tags: []string{"wrench"}}) // ohne Tag wie commandNotice
	}
}

// noteRestoredCommands meldet die Befehle, die das Zurückspielen aus einem
// Backup vorgemerkt hat: beim Start des Dienstes und auf Zuruf von
// hostdeck restore.
func (d *Dienst) noteRestoredCommands() int {
	projects, err := d.Befehle.TakeArrived()
	if err != nil {
		d.logf("Eigene Befehle aus dem Backup: %v", err)
	}
	d.noteArrivedCommands(projects, true)
	return len(projects)
}

// CommandsArrived ist die Antwort auf POST /intern/befehl/angekommen.
type CommandsArrived struct {
	Noted int `json:"gemeldet"`
}

func (d *Dienst) handleArrivedCommands(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, CommandsArrived{Noted: d.noteRestoredCommands()})
}
