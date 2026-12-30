package aktualisieren

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Für die Prüfung (internal/pruefung): was an bestehenden Projekten nicht
// stimmt. Alles hier liest nur.

// ProjectProblem ist ein Problem an einem Projekt.
type ProjectProblem struct {
	Project string
	Dir     string
	// Missing: dieser Ordner oder diese Compose-Datei fehlt.
	Missing string
	Why     string
}

// portainerDir: Dort legt Portainer seine Compose-Dateien ab, in seinem
// eigenen Container. Auf dem Server gibt es den Pfad nicht.
const portainerDir = "/data/compose/"

// ComposeProblems sieht für jedes laufende Projekt nach, ob seine
// Compose-Dateien da sind und Compose sie versteht. Ein Projekt mit eigenem
// Befehl bringt seine Variablen oft erst dort mit; bei ihm zählt nur, ob die
// Dateien da sind.
func (u *Updater) ComposeProblems(ctx context.Context) ([]ProjectProblem, error) {
	all, err := projects(ctx, u.Docker)
	if err != nil {
		return nil, err
	}
	var out []ProjectProblem
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for _, p := range all {
		running := false
		for _, s := range p.Services {
			running = running || s.Running
		}
		if !running || p.Dir == "" || len(p.Files) == 0 || strings.HasPrefix(p.Files[0], portainerDir) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if x := u.composeProblem(ctx, p); x != nil {
				mu.Lock()
				out = append(out, *x)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Project < out[j].Project })
	return out, nil
}

func (u *Updater) composeProblem(ctx context.Context, p *Project) *ProjectProblem {
	x := &ProjectProblem{Project: p.Name, Dir: p.Dir}
	for _, f := range append([]string{p.Dir}, p.Files...) {
		if !filepath.IsAbs(f) {
			f = filepath.Join(p.Dir, f)
		}
		if _, err := os.Stat(f); errors.Is(err, os.ErrNotExist) {
			x.Missing = f
			return x
		}
	}
	if u.Befehle != nil {
		if _, _, err := u.Befehle.Get(p.Name); err == nil {
			return nil
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := u.CLI.Run(cctx, p.Dir, nil, "docker", composeArgs(p, "config", "--quiet")...)
	var re *RunError
	if err == nil || !errors.As(err, &re) || re.Code <= 0 {
		return nil // auch: abgebrochen oder kein docker; das ist kein Fehler der Datei
	}
	x.Why = composeWhy(re.Msg)
	return x
}

var composeReasons = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`required variable ([A-Za-z_][A-Za-z0-9_]*) is missing`), "Die Variable $1 hat keinen Wert. Steht sie in der .env?"},
	{regexp.MustCompile(`env file (/[^\s:]+) not found`), "Die Datei $1 fehlt."},
	{regexp.MustCompile(`yaml: (?:unmarshal errors:\s*)?line (\d+)`), "Der Fehler steht in Zeile $1."},
}

// composeWhy nennt den Grund aus der Meldung von Compose. Die Meldung selbst
// gibt HostDeck nicht weiter: Sie zitiert oft die Zeile, und darin kann ein
// Passwort stehen.
func composeWhy(msg string) string {
	for _, r := range composeReasons {
		if m := r.re.FindStringSubmatchIndex(msg); m != nil {
			return string(r.re.ExpandString(nil, r.text, msg, m))
		}
	}
	return ""
}

// GitProblem: HostDeck kommt per Git nicht an den Quelltext eines Projekts.
type GitProblem struct{ Project, Why string }

// noNet erkennt Fehler des Netzes: Die gehen von selbst vorbei und sagen
// nichts über den Zugang.
var noNet = regexp.MustCompile(`(?i)could not resolve|name resolution|timed out|timeout|connection (refused|reset)|network is unreachable|no route to host|early eof|HTTP 5\d\d|error: 5\d\d|context (canceled|deadline)|signal: killed`)

// GitProblems liest aus dem letzten Nachsehen (nachts), wo Git nicht ging.
func (u *Updater) GitProblems() []GitProblem {
	var out []GitProblem
	for _, p := range u.LastReport().Projects {
		why := ""
		if p.Own != nil {
			why = p.Own.GitErr
		}
		for _, s := range p.Services {
			if why == "" {
				why = s.GitErr
			}
		}
		if why != "" && !noNet.MatchString(why) {
			out = append(out, GitProblem{p.Project, why})
		}
	}
	return out
}

// TrackedFile ist eine Datei, die Git verwaltet.
type TrackedFile struct {
	Path string // im Git-Ordner
	Exec bool
}

// Tracked nennt den Git-Ordner, in dem dir liegt, und seine verwalteten
// Dateien (ohne Verknüpfungen und Submodule). Ohne Git-Ordner, oder wenn
// HostDeck dort kein Git aufruft: "".
func (u *Updater) Tracked(ctx context.Context, dir string) (string, []TrackedFile, error) {
	top, err := u.git(ctx, dir, nil, "rev-parse", "--show-toplevel")
	var refused *GitRefused
	if errors.As(err, &refused) || errors.Is(err, errNoGit) {
		return "", nil, nil
	}
	if err != nil || top == "" {
		return "", nil, err
	}
	out, err := u.git(ctx, top, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return "", nil, err
	}
	var files []TrackedFile
	for _, l := range strings.Split(out, "\x00") {
		meta, path, ok := strings.Cut(l, "\t")
		if !ok {
			continue
		}
		mode, _ := strconv.ParseUint(strings.Fields(meta + " x")[0], 8, 32)
		switch mode {
		case 0o100644:
			files = append(files, TrackedFile{Path: path})
		case 0o100755:
			files = append(files, TrackedFile{Path: path, Exec: true})
		}
	}
	return top, files, nil
}

// Dirs nennt die Compose-Ordner aller laufenden Projekte.
func (u *Updater) Dirs(ctx context.Context) (map[string]string, error) {
	all, err := projects(ctx, u.Docker)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for n, p := range all {
		for _, s := range p.Services {
			if s.Running && p.Dir != "" {
				out[n] = p.Dir
			}
		}
	}
	return out, nil
}
