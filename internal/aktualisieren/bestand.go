package aktualisieren

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	Running bool // sonst ist das Projekt ganz aus
	// Missing: dieser Ordner oder diese Compose-Datei fehlt.
	Missing string
	Why     string
	// Unclear: kein Problem gefunden, aber auch nicht alles nachgesehen.
	Unclear bool
}

// portainerDir: Dort legt Portainer seine Compose-Dateien ab, in seinem
// eigenen Container. Auf dem Server gibt es den Pfad nicht.
const portainerDir = "/data/compose/"

// ErrNoCompose: Ohne das Compose-Plugin sagt Docker nichts über die Dateien.
var ErrNoCompose = errors.New("„docker compose“ geht hier nicht, HostDeck sieht nur nach, ob die Dateien da sind")

// ComposeProblems sieht für jedes Projekt nach, ob seine Compose-Dateien da
// sind, und für jedes laufende, ob Compose sie versteht. Ein Projekt mit
// eigenem Befehl bringt seine Variablen oft erst dort mit; bei ihm zählt nur,
// ob die Dateien da sind. Bei ErrNoCompose gilt die Liste trotzdem.
func (u *Updater) ComposeProblems(ctx context.Context) ([]ProjectProblem, error) {
	all, err := projects(ctx, u.Docker)
	if err != nil {
		return nil, err
	}
	var noCompose error
	if len(all) > 0 {
		if _, err := u.CLI.Run(ctx, "", nil, "docker", "compose", "version"); err != nil {
			noCompose = ErrNoCompose
		}
	}
	var out []ProjectProblem
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for _, p := range all {
		if p.Dir == "" || len(p.Files) == 0 || strings.HasPrefix(p.Files[0], portainerDir) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if x := u.composeProblem(ctx, p, noCompose == nil); x != nil {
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
	return out, noCompose
}

func (p *Project) running() bool {
	return slices.ContainsFunc(p.Services, func(s Service) bool { return s.Running })
}

func (u *Updater) composeProblem(ctx context.Context, p *Project, compose bool) *ProjectProblem {
	x := &ProjectProblem{Project: p.Name, Dir: p.Dir, Running: p.running()}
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
	if !x.Running || !compose {
		x.Unclear = true
		return x
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := u.CLI.Run(cctx, p.Dir, nil, "docker", composeArgs(p, "config", "--quiet")...)
	if err == nil {
		return nil
	}
	var re *RunError
	if !errors.As(err, &re) || re.Code <= 0 {
		x.Unclear = true // abgebrochen; das ist kein Fehler der Datei
		return x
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
type GitProblem struct {
	Project, Dir, Why string
	Unclear           bool // das Netz ging nicht; über den Zugang sagt das nichts
}

// noNet erkennt Fehler des Netzes: Die gehen von selbst vorbei und sagen
// nichts über den Zugang.
var noNet = regexp.MustCompile(`(?i)could not resolve|name resolution|timed out|timeout|connection (refused|reset)|network is unreachable|no route to host|early eof|HTTP 5\d\d|error: 5\d\d|context (canceled|deadline)|signal: killed`)

// GitProblems fragt dort noch einmal, wo Git beim letzten Nachsehen (nachts)
// nicht ging, und nennt, was immer noch nicht geht.
func (u *Updater) GitProblems(ctx context.Context) []GitProblem {
	var out []GitProblem
	for _, p := range u.LastReport().Projects {
		var dirs []string
		if p.Own != nil && p.Own.GitErr != "" {
			dirs = append(dirs, p.Own.GitDir)
		}
		for _, s := range p.Services {
			if s.GitErr != "" && !slices.Contains(dirs, s.GitDir) {
				dirs = append(dirs, s.GitDir)
			}
		}
		var found *GitProblem
		for _, d := range dirs {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := u.gitState(cctx, d, true)
			cancel()
			if err == nil || errors.Is(err, errNoGit) {
				continue
			}
			x := &GitProblem{Project: p.Project, Dir: d, Why: short(err), Unclear: noNet.MatchString(err.Error())}
			if found == nil || found.Unclear {
				found = x
			}
		}
		if found != nil {
			out = append(out, *found)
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

// ProjectDir ist der Compose-Ordner eines Projekts.
type ProjectDir struct {
	Dir     string
	Running bool
}

// Dirs nennt die Compose-Ordner aller Projekte.
func (u *Updater) Dirs(ctx context.Context) (map[string]ProjectDir, error) {
	all, err := projects(ctx, u.Docker)
	if err != nil {
		return nil, err
	}
	out := map[string]ProjectDir{}
	for n, p := range all {
		if p.Dir != "" {
			out[n] = ProjectDir{p.Dir, p.running()}
		}
	}
	return out, nil
}
