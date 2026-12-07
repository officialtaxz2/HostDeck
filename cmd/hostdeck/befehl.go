package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/ort"
)

// befehlCmd zeigt, setzt und entfernt den eigenen Befehl, der beim
// Aktualisieren eines Projekts statt Compose läuft, als root auf dem Server.
// Im Leitstand geht dasselbe unter Version, mit frisch eingegebenem Passwort.
func befehlCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return befehlRun(ctx, args, stdout, stderr, os.Geteuid() == 0 && runtime.GOOS == "linux")
}

func befehlRun(ctx context.Context, args []string, stdout, stderr io.Writer, root bool) int {
	project := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		project, args = args[0], args[1:]
	}
	fl := flag.NewFlagSet("befehl", flag.ContinueOnError)
	fl.SetOutput(stderr)
	fl.Usage = func() { fmt.Fprint(stderr, befehlUsage) }
	socket := fl.String("dienst", ort.DienstSocket, "")
	set := fl.String("setzen", "", "")
	dir := fl.String("ordner", "", "")
	timeout := fl.String("zeitlimit", "", "")
	remove := fl.Bool("entfernen", false, "")
	noGit := fl.Bool("ohne-git", false, "")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	given := map[string]bool{}
	fl.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case fl.NArg() > 0:
		fmt.Fprintf(stderr, "Unerwartete Angabe %q. Den Befehl in Anführungszeichen setzen:\n  sudo hostdeck befehl neko --setzen 'git pull && bash setup.sh --no-cache'\n", fl.Arg(0))
		return 2
	case project == "" && (given["setzen"] || given["entfernen"] || given["ordner"] || given["zeitlimit"] || given["ohne-git"]):
		fmt.Fprint(stderr, "Welches Projekt? Etwa: sudo hostdeck befehl neko --setzen '…'\n")
		return 2
	case project != "" && !befehl.ValidProject(project):
		fmt.Fprintf(stderr, "Ungültiger Projektname %q (Name des Compose-Projekts, wie im Leitstand).\n", project)
		return 2
	case given["setzen"] && *remove:
		fmt.Fprintln(stderr, "--setzen und --entfernen gehen nicht zusammen.")
		return 2
	case (given["ordner"] || given["zeitlimit"] || given["ohne-git"]) && !given["setzen"]:
		fmt.Fprintln(stderr, "--ordner, --zeitlimit und --ohne-git gehen nur zusammen mit --setzen.")
		return 2
	}
	if !root {
		fmt.Fprintln(stderr, "hostdeck befehl läuft auf dem Server als root: sudo hostdeck befehl")
		return 2
	}
	c := dienst.NewClient(*socket)
	if _, err := c.PasswordState(ctx); err != nil {
		fmt.Fprintf(stderr, "Der HostDeck-Dienst antwortet nicht (%v).\nIst HostDeck eingerichtet? sudo ./hostdeck einrichten\n", err)
		return 1
	}
	fail := func(err error) int {
		if se, ok := err.(*dienst.StatusError); ok && se.Code == 404 {
			fmt.Fprintln(stderr, "Der HostDeck-Dienst kennt keine eigenen Befehle. Läuft eine ältere Version? sudo ./hostdeck einrichten")
			return 1
		}
		fmt.Fprintf(stderr, "Fehler: %v\n", err)
		return 1
	}
	switch {
	case given["setzen"]:
		rep, err := c.SetCommand(ctx, dienst.CommandRequest{Project: project, Command: *set, Dir: *dir, Timeout: *timeout, WithoutGit: *noGit})
		if err != nil {
			return fail(err)
		}
		if rep.Unchanged {
			fmt.Fprintf(stdout, "Eigener Befehl für %s ist schon so gesetzt; nichts geändert.\n\n", project)
		} else if rep.Before != nil {
			fmt.Fprintf(stdout, "Eigener Befehl für %s geändert. Vorher: %s\n\n", project, rep.Before.Aktualisieren.Befehl)
		} else {
			fmt.Fprintf(stdout, "Eigener Befehl für %s gesetzt.\n\n", project)
		}
		showCommand(stdout, befehl.Entry{Name: project, Datei: rep.File, Sum: rep.Sum})
		if a := rep.RunAs; a != nil {
			docker := "ohne Zugriff auf Docker"
			if a.Docker {
				docker = "mit Zugriff auf Docker"
			}
			fmt.Fprintf(stdout, "Läuft in %s als %s, %s, höchstens %s.\n", a.Dir, a.User, docker, a.Timeout)
		}
		for _, w := range rep.Warnings {
			fmt.Fprintln(stdout, "Achtung:", w)
		}
		for _, n := range rep.Notes {
			fmt.Fprintln(stdout, "Hinweis:", n)
		}
		fmt.Fprintln(stdout, "\nAb jetzt läuft beim Aktualisieren im Leitstand dieser Befehl statt Compose. Die Vorschau zeigt ihn vorher.")
		return 0
	case *remove:
		gone, err := c.RemoveCommand(ctx, project)
		if err != nil {
			return fail(err)
		}
		if gone {
			fmt.Fprintf(stdout, "Eigener Befehl für %s entfernt. Aktualisieren läuft wieder wie üblich mit Compose.\n", project)
		} else {
			fmt.Fprintf(stdout, "%s hatte keinen eigenen Befehl.\n", project)
		}
		return 0
	}
	list, err := c.Commands(ctx)
	if err != nil {
		return fail(err)
	}
	shown := 0
	for _, e := range list {
		if project != "" && e.Name != project {
			continue
		}
		if shown > 0 {
			fmt.Fprintln(stdout)
		}
		showCommand(stdout, e)
		shown++
	}
	switch {
	case shown == 0 && project != "":
		fmt.Fprintf(stdout, "%s hat keinen eigenen Befehl; Aktualisieren läuft mit Compose.\nSetzen: sudo hostdeck befehl %s --setzen 'BEFEHL'\n", project, project)
	case shown == 0:
		fmt.Fprint(stdout, "Kein Projekt hat einen eigenen Befehl; Aktualisieren läuft mit Compose.\nSetzen: sudo hostdeck befehl PROJEKT --setzen 'BEFEHL'\n")
	}
	return 0
}

func showCommand(w io.Writer, e befehl.Entry) {
	if e.Datei == nil {
		fmt.Fprintf(w, "%s: Befehlsdatei nicht lesbar (%s). Neu setzen oder entfernen:\n  sudo hostdeck befehl %s --entfernen\n", e.Name, e.Err, e.Name)
		return
	}
	a := e.Datei.Aktualisieren
	dir := a.Ordner
	if dir == "" {
		dir = "Compose-Ordner des Projekts"
	}
	sum := e.Sum
	if len(sum) > 12 {
		sum = sum[:12]
	}
	fmt.Fprintf(w, "%s: eigener Befehl beim Aktualisieren\n", e.Name)
	fmt.Fprintf(w, "  Befehl:    %s\n", a.Befehl)
	fmt.Fprintf(w, "  Ordner:    %s\n", dir)
	fmt.Fprintf(w, "  Zeitlimit: %s\n", e.Datei.TimeoutText())
	if a.OhneGit {
		fmt.Fprintln(w, "  Ohne Git:  erlaubt (läuft auch, wenn der Ordner nicht in Git liegt)")
	}
	fmt.Fprintf(w, "  Herkunft:  %s\n", e.Datei.Herkunft.Text())
	fmt.Fprintf(w, "  Prüfsumme: %s\n", sum)
}

const befehlUsage = `sudo hostdeck befehl                      eigene Befehle aller Projekte zeigen
sudo hostdeck befehl PROJEKT              eigenen Befehl eines Projekts zeigen
sudo hostdeck befehl PROJEKT --setzen 'BEFEHL' [--ordner ORDNER] [--zeitlimit 90m] [--ohne-git]
                                          Befehl setzen: Er läuft beim Aktualisieren
                                          statt Compose, in ORDNER (Standard: der
                                          Compose-Ordner) als dessen Besitzer.
                                          Ruft er Dateien im Projekt auf, müssen sie
                                          in Git liegen und unverändert sein; liegt
                                          der Ordner gar nicht in Git, erlaubt
                                          --ohne-git den Befehl trotzdem
sudo hostdeck befehl PROJEKT --entfernen  wieder Compose
`

// commandStore ist der Ordner der eigenen Befehle unter data.
func commandStore(data string) *befehl.Store {
	return &befehl.Store{Dir: filepath.Join(data, ort.CommandsDir)}
}

// savedCommands liefert für Backup und Verschieben die lesbaren eigenen
// Befehle; welche davon mitkommen, entscheidet der Lauf nach Projekten.
func savedCommands(data string) func() []*befehl.Datei {
	return func() []*befehl.Datei {
		list, err := commandStore(data).List()
		if err != nil {
			return nil
		}
		var out []*befehl.Datei
		for _, e := range list {
			if e.Datei != nil {
				out = append(out, e.Datei)
			}
		}
		return out
	}
}
