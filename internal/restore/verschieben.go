package restore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
)

// Für „Projekt verschieben“: eine Fassung von Projekten ohne Rückfrage
// entfernen, auf dem Ziel (die Kopie, die der Umzug zurückgespielt hat)
// wie auf der Quelle (die alte Fassung nach Abschließen). rec nennt, was
// dazugehört; StateDir ist das Arbeitsverzeichnis des Umzugs.

// WipePlan nennt, was Wipe löschen würde, und was liegen bleibt (mit Grund).
func (p *Probe) WipePlan(ctx context.Context, rec *Record) (remove, keep []string) {
	r := p.collect(ctx, rec)
	for _, n := range r.projects {
		remove = append(remove, "Projekt "+n+" mit Containern, Netzen und Volumes")
	}
	if n := len(r.games); n == 1 {
		remove = append(remove, "Container des Spielservers "+r.games[0])
	} else if n > 1 {
		remove = append(remove, fmt.Sprintf("Container von %d Spielservern (%s)", n, strings.Join(r.games, ", ")))
	}
	for _, v := range r.volumes {
		remove = append(remove, "Volume "+v)
	}
	dirs, kept := splitUsed(r)
	for _, d := range dirs {
		remove = append(remove, "Ordner "+d)
	}
	if len(r.images) > 0 {
		word := "Images"
		if len(r.images) == 1 {
			word = "Image"
		}
		remove = append(remove, fmt.Sprintf("%d %s (außer solchen, die noch ein anderer Container braucht)", len(r.images), word))
	}
	for _, n := range p.commands(rec) {
		remove = append(remove, "Eigener Befehl beim Aktualisieren von "+n)
	}
	keep = append(append(keep, r.kept...), kept...)
	return remove, keep
}

// splitUsed trennt die Ordner, die ein Container außerhalb der Projekte
// nutzt: Die bleiben liegen.
func splitUsed(r removal) (dirs, kept []string) {
	if len(r.users) == 0 {
		return r.dirs, nil
	}
	for _, d := range r.dirs {
		kept = append(kept, d+" (genutzt von "+strings.Join(r.users, ", ")+")")
	}
	return nil, kept
}

// Wipe entfernt, was rec nennt, ohne zu fragen. Container außerhalb der
// Projekte fasst es nie an, außer den Spielservern, die rec.Managed als Teil
// der Fassung nennt; nutzen andere Ordner der Fassung, bleiben die Ordner
// liegen. Laufen dürfen die Spielserver nicht: Das prüft der Aufrufer.
func (p *Probe) Wipe(ctx context.Context, rec *Record) error {
	r := p.collect(ctx, rec)
	var errs []string
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		errs = append(errs, msg)
		p.printf("  ✗ %s\n", msg)
	}
	rm := p.RemoveAll
	if rm == nil {
		rm = os.RemoveAll
	}
	for _, name := range r.projects {
		if err := p.Docker.ComposeDown(ctx, name); err != nil {
			fail("%s: %v", name, err)
			continue
		}
		vols, _ := p.Docker.ProjectVolumes(ctx, name)
		for _, v := range vols {
			if err := p.Docker.VolumeRemove(ctx, v); err != nil {
				fail("Volume %s: %v", v, err)
			}
		}
		p.printf("  ✓ %s entfernt\n", name)
	}
	if len(r.games) > 0 {
		if err := p.Docker.RemoveContainers(ctx, r.games); err != nil {
			fail("Spielserver %s: %v", strings.Join(r.games, ", "), err)
			// Ohne das bleiben ihre Ordner liegen.
			r.users = append(r.users, r.games...)
		} else {
			p.printf("  ✓ Container der Spielserver entfernt: %s\n", strings.Join(r.games, ", "))
		}
	}
	for _, v := range r.volumes {
		if err := p.Docker.VolumeRemove(ctx, v); err != nil {
			fail("Volume %s: %v", v, err)
		}
	}
	dirs, kept := splitUsed(r)
	for _, d := range dirs {
		if err := rm(d); err != nil {
			fail("Ordner %s: %v", d, err)
		}
	}
	if len(dirs) > 0 {
		p.printf("  ✓ %d Ordner gelöscht\n", len(dirs))
	}
	for _, k := range append(append([]string(nil), r.kept...), kept...) {
		p.printf("  Bleibt liegen: %s\n", k)
	}
	inUse := 0
	for _, im := range r.images {
		if p.Docker.ImageRemove(ctx, im) != nil {
			inUse++
		}
	}
	if len(r.images) > 0 {
		// Eine Zeile in einem Zug: Beim Verschieben setzt der Hauptserver
		// vor jedes Stück den Namen des Servers.
		line := "  ✓ Images gelöscht"
		if inUse > 0 {
			line += fmt.Sprintf(" (%d bleiben, ein anderer Container braucht sie)", inUse)
		}
		p.printf("%s\n", line)
	}
	if p.UserStoppedFile != "" && len(r.stopped) > 0 {
		m := betrieb.LoadStopped(p.UserStoppedFile)
		for _, n := range r.stopped {
			delete(m, n)
		}
		if err := betrieb.SaveStopped(p.UserStoppedFile, m); err != nil {
			fail("gestoppt.json: %v", err)
		}
	}
	for _, msg := range p.dropCommands(rec) {
		fail("%s", msg)
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// commands nennt die Projekte aus rec, die hier einen eigenen Befehl haben.
func (p *Probe) commands(rec *Record) []string {
	if p.Commands == nil {
		return nil
	}
	var out []string
	for _, n := range rec.Commands {
		if _, _, err := p.Commands.Get(n); !errors.Is(err, befehl.ErrNone) {
			out = append(out, n)
		}
	}
	return out
}

// dropCommands entfernt die eigenen Befehle der Projekte aus rec; ohne
// das Projekt ergeben sie keinen Sinn. Zurück kommen die Fehler.
func (p *Probe) dropCommands(rec *Record) []string {
	if p.Commands == nil {
		return nil
	}
	var errs, gone []string
	for _, n := range rec.Commands {
		ok, err := p.Commands.Remove(n)
		switch {
		case err != nil:
			errs = append(errs, "eigener Befehl von "+n+": "+err.Error())
		case ok:
			gone = append(gone, n)
		}
	}
	if len(gone) > 0 {
		p.printf("  ✓ Eigener Befehl entfernt: %s\n", strings.Join(gone, ", "))
	}
	return errs
}
