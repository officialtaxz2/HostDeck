package aktualisieren

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/caddy"
)

// Eigener Befehl beim Aktualisieren: Statt Images zu holen, neu zu bauen
// und neu zu starten, führt HostDeck den Befehl aus der Befehlsdatei des
// Projekts aus (befehl.Store). Git holt HostDeck weiter selbst und nur bis
// zu dem Commit, den die Vorschau gezeigt hat; die Images aller laufenden
// Dienste und den Git-Stand sichert es vorher als Rückfall.

// ErrTimeout: Der Befehl hat sein Zeitlimit überschritten.
var ErrTimeout = errors.New("Zeitlimit überschritten")

// killDelay: so lange nach SIGTERM, bis die Gruppe SIGKILL bekommt.
var killDelay = 10 * time.Second

// CommandJobTimeout begrenzt einen Lauf mit eigenem Befehl samt Prüfen
// und Zurückstellen (der Befehl selbst hat sein eigenes Zeitlimit).
const CommandJobTimeout = befehl.MaxTimeout + 30*time.Minute

// fetchTimeout begrenzt das Holen der Commits in der Vorschau.
var fetchTimeout = 30 * time.Second

// Grenzen der Listen in der Vorschau.
const (
	maxPlanCommits = 20
	maxPlanFiles   = 30
	keepOutputs    = 5
)

// CommandSpec beschreibt einen Lauf des eigenen Befehls.
type CommandSpec struct {
	Dir     string
	Script  string        // für bash -c
	Owner   *Owner        // nil: wie HostDeck (root)
	Groups  []uint32      // Zusatzgruppen des Besitzers
	Timeout time.Duration // Zeitlimit des Befehls
}

// CommandRunner führt einen eigenen Befehl aus. Code ist der Exit-Code;
// ErrTimeout, wenn das Zeitlimit zuschlug.
type CommandRunner interface {
	RunCommand(ctx context.Context, spec CommandSpec, out io.Writer) (int, error)
}

// Account ist der Benutzer, unter dem ein Befehl läuft.
type Account struct {
	Owner      *Owner // nil: wie HostDeck
	Name       string
	Groups     []uint32
	GroupNames []string
	Docker     bool // darf Docker benutzen (root oder Gruppe docker)
}

// localFS sind die Zugriffe auf das Dateisystem des Servers (Tests setzen
// eine Attrappe).
type localFS interface {
	Stat(p string) (os.FileInfo, error)
	Resolve(p string) (string, error)
	Account(dir string) (Account, error)
}

type osFS struct{}

func (osFS) Stat(p string) (os.FileInfo, error)  { return os.Stat(p) }
func (osFS) Resolve(p string) (string, error)    { return filepath.EvalSymlinks(p) }
func (osFS) Account(dir string) (Account, error) { return lookupAccount(dir) }

func (u *Updater) fs() localFS {
	if u.local != nil {
		return u.local
	}
	return osFS{}
}

// CommandPlan ist der eigene Befehl in der Vorschau.
type CommandPlan struct {
	Command   string   `json:"befehl"`
	Dir       string   `json:"ordner"`
	User      string   `json:"benutzer"`
	Groups    []string `json:"gruppen,omitempty"`
	Docker    bool     `json:"docker"`
	Timeout   string   `json:"zeitlimit"`
	Origin    string   `json:"herkunft"`
	FromHere  bool     `json:"am_server"`
	GitDir    string   `json:"git,omitempty"`
	Head      string   `json:"stand,omitempty"`
	Commits   []string `json:"commits,omitempty"` // „abc1234 Betreff“, neueste zuerst
	More      int      `json:"weitere_commits,omitempty"`
	Files     []string `json:"dateien,omitempty"` // von den Commits geändert
	MoreFiles int      `json:"weitere_dateien,omitempty"`
	Called    []string `json:"aufgerufen,omitempty"` // Dateien aus dem Befehl
	Touched   []string `json:"betroffen,omitempty"`  // davon geändert
	Unknown   bool     `json:"commits_unbekannt,omitempty"`
	// Target ist der Commit, bis zu dem der Lauf vorspult; leer: ohne Git.
	Target string `json:"ziel"`
	// Sum ist die Prüfsumme der Befehlsdatei. Der Start schickt Target und
	// Sum mit; passt eins nicht mehr, läuft nichts.
	Sum string `json:"pruefsumme"`
}

// Binding bindet den Start an die Vorschau.
type Binding struct {
	Target string `json:"ziel"`
	Sum    string `json:"pruefsumme"`
}

// HasCommand sagt, ob ein Projekt einen eigenen Befehl hat. Eine kaputte
// Befehlsdatei ist ein Fehler.
func (u *Updater) HasCommand(project string) (bool, error) {
	_, _, err := u.Befehle.Get(project)
	if errors.Is(err, befehl.ErrNone) {
		return false, nil
	}
	return err == nil, err
}

// commandEnv: Ordner des Befehls, Projektordner und Benutzer.
type commandEnv struct {
	dir, root string
	acc       Account
}

// envFor prüft den Ordner des Befehls: Er muss im Projektordner liegen
// (Git-Wurzel des Compose-Ordners, sonst der Compose-Ordner).
func (u *Updater) envFor(ctx context.Context, p *Project, d *befehl.Datei) (commandEnv, error) {
	root := p.Dir
	if g, err := u.gitState(ctx, p.Dir, false); err == nil && g.Dir != "" {
		root = g.Dir
	}
	dir := d.Aktualisieren.Ordner
	if dir == "" {
		dir = p.Dir
	}
	fsys := u.fs()
	rroot, err := fsys.Resolve(root)
	if err != nil {
		return commandEnv{}, fmt.Errorf("Projektordner %s: %v", root, err)
	}
	outside := &befehl.DirError{Err: fmt.Errorf("Ordner des Befehls %s liegt nicht im Projektordner %s", dir, root)}
	// Erst nach dem Wortlaut prüfen, dann im Dateisystem: Die Vorschau soll
	// nicht verraten, ob es einen Pfad außerhalb des Projekts gibt.
	if !within(dir, root) && !within(dir, rroot) && !within(dir, p.Dir) {
		return commandEnv{}, outside
	}
	rdir, err := fsys.Resolve(dir)
	if err != nil {
		return commandEnv{}, &befehl.DirError{Err: fmt.Errorf("Ordner des Befehls %s gibt es nicht", dir)}
	}
	if !within(rdir, rroot) {
		return commandEnv{}, outside
	}
	if fi, err := fsys.Stat(rdir); err != nil || !fi.IsDir() {
		return commandEnv{}, &befehl.DirError{Err: fmt.Errorf("Ordner des Befehls %s ist kein Ordner", dir)}
	}
	acc, err := fsys.Account(rdir)
	if err != nil {
		return commandEnv{}, &befehl.DirError{Err: fmt.Errorf("Besitzer von %s: %v", dir, err)}
	}
	return commandEnv{dir: rdir, root: rroot, acc: acc}, nil
}

// within: p ist root oder liegt darunter (nur nach dem Wortlaut).
func within(p, root string) bool {
	p = filepath.Clean(p)
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// calledFiles sind die Dateien im Projektordner, die im Befehl vorkommen.
func (u *Updater) calledFiles(env commandEnv, command string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range befehl.Words(command) {
		if strings.HasPrefix(w, "-") || strings.Contains(w, "=") {
			continue
		}
		p := w
		if !filepath.IsAbs(p) {
			p = filepath.Join(env.dir, p)
		}
		p = filepath.Clean(p)
		if p != env.root && !strings.HasPrefix(p, env.root+"/") {
			continue
		}
		fi, err := u.fs().Stat(p)
		if err != nil || !fi.Mode().IsRegular() || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// checkCalled: Dateien aus dem Befehl liegen in Git und sind unverändert.
// Ein Problem ist ein Grund, nicht zu starten.
func (u *Updater) checkCalled(ctx context.Context, g *GitState, files []string) string {
	if g == nil {
		return ""
	}
	for _, f := range files {
		rel, err := filepath.Rel(g.Dir, f)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		tracked, err := u.git(ctx, g.Dir, nil, "ls-files", "--", rel)
		if err != nil {
			return "Git-Stand von " + rel + " nicht lesbar: " + firstLine(err.Error())
		}
		if tracked == "" {
			return rel + " liegt nicht in Git. HostDeck führt einen Befehl, der sie aufruft, nur aus, wenn sie in Git liegt und unverändert ist; sonst könnte jeder, der in den Ordner schreibt, bestimmen, was hier läuft."
		}
		st, err := u.git(ctx, g.Dir, nil, "status", "--porcelain", "--untracked-files=all", "--", rel)
		if err != nil {
			return "Git-Stand von " + rel + " nicht lesbar: " + firstLine(err.Error())
		}
		if st != "" {
			return rel + " ist lokal geändert (nicht committet). HostDeck führt den Befehl so nicht aus; committe oder verwirf die Änderung."
		}
	}
	return ""
}

// checkNoGit: Ohne prüfbares Git kann HostDeck nicht sehen, ob Dateien, die
// der Befehl aufruft, verändert sind. Dann startet er nicht, außer der Ordner
// liegt gar nicht in Git und root hat das beim Setzen erlaubt (--ohne-git).
// Ein Git-Ordner, den der Gitschutz ablehnt, zählt nie als „ohne Git“: Ein
// geändertes .git/config kann selbst schon eine Manipulation sein.
func checkNoGit(gerr error, called []string, d *befehl.Datei) string {
	if gerr == nil || len(called) == 0 {
		return ""
	}
	files := strings.Join(called, ", ")
	var refused *GitRefused
	switch {
	case errors.As(gerr, &refused):
		return refused.Error() + ". HostDeck kann so nicht prüfen, ob " + files + " verändert ist, und führt den Befehl nicht aus. Sieh dir den Git-Ordner an."
	case errors.Is(gerr, errNoGit) && d.Aktualisieren.OhneGit:
		return ""
	case errors.Is(gerr, errNoGit):
		return "Der Projektordner liegt nicht in Git. HostDeck kann nicht prüfen, ob " + files + " verändert ist, und führt den Befehl so nicht aus. Soll er ohne Git laufen, erlaube das beim Befehl: im Leitstand „Auch ausführen, wenn der Projektordner nicht in Git liegt“, am Server --ohne-git."
	}
	return "Git-Stand nicht lesbar (" + firstLine(gerr.Error()) + "). HostDeck kann nicht prüfen, ob " + files + " verändert ist, und führt den Befehl nicht aus."
}

// running sind die Dienste, die gerade laufen.
func running(p *Project) []string {
	var out []string
	for _, s := range p.Services {
		if s.Running {
			out = append(out, s.Name)
		}
	}
	return out
}

func (u *Updater) planCommand(ctx context.Context, p *Project, d *befehl.Datei, sum string) (Plan, error) {
	pl := Plan{Project: p.Name, Options: []PlanService{}, Services: []string{}, Steps: []string{}}
	cp := &CommandPlan{Command: d.Aktualisieren.Befehl, Timeout: d.TimeoutText(), Origin: d.Herkunft.Text(),
		FromHere: d.Herkunft.Art == befehl.AmServer, Sum: sum}
	pl.Command = cp
	run := running(p)
	for _, s := range p.Services {
		if !s.Running {
			why := "läuft nicht; HostDeck prüft nach dem Befehl nur Dienste, die vorher liefen"
			if s.Job {
				why = "einmaliger Job, läuft gerade nicht"
			}
			pl.Skipped = append(pl.Skipped, Skip{s.Name, why})
		}
	}
	if len(run) == 0 {
		pl.Problem = "Hier läuft kein Dienst des Projekts. Starte es, dann geht Aktualisieren mit dem eigenen Befehl."
		return pl, nil
	}
	env, err := u.envFor(ctx, p, d)
	if err != nil {
		pl.Problem = err.Error() + ". Ändern unter Version › Eigener Befehl › Ändern oder am Server: sudo hostdeck befehl " + p.Name
		return pl, nil
	}
	cp.Dir, cp.User, cp.Groups, cp.Docker = env.dir, env.acc.Name, env.acc.GroupNames, env.acc.Docker
	called := u.calledFiles(env, d.Aktualisieren.Befehl)
	for _, f := range called {
		cp.Called = append(cp.Called, relTo(env.root, f))
	}
	g, gerr := u.gitState(ctx, p.Dir, false)
	if why := checkNoGit(gerr, cp.Called, d); why != "" {
		pl.Problem = why
		return pl, nil
	}
	var refused *GitRefused
	switch {
	case errors.As(gerr, &refused):
		// Nur ohne aufgerufene Dateien im Projekt, sonst oben ein Problem.
		pl.Notes = append(pl.Notes, refused.Error()+". Der Befehl läuft auf dem jetzigen Stand, ohne Git vorzuspulen.")
		g = nil
	case gerr != nil:
		g = nil
		if len(called) > 0 {
			pl.Notes = append(pl.Notes, "Der Projektordner liegt nicht in Git; am Server ist erlaubt, dass der Befehl trotzdem läuft (--ohne-git). HostDeck kann nicht prüfen, ob "+strings.Join(cp.Called, ", ")+" verändert ist; wer in den Ordner schreiben kann, bestimmt mit, was hier läuft.")
		}
	default:
		cp.GitDir, cp.Head, cp.Target = g.Dir, ShortID(g.Head), g.Head
		u.planGit(ctx, g, cp, &pl)
	}
	if why := u.checkCalled(ctx, g, called); why != "" {
		pl.Problem = why
		return pl, nil
	}
	for _, f := range cp.Called {
		for _, c := range cp.Files {
			if c == f || (g != nil && filepath.Join(g.Dir, c) == filepath.Join(env.root, f)) {
				cp.Touched = append(cp.Touched, f)
			}
		}
	}
	back := "Rückfall sichern: die Images von " + strings.Join(run, ", ")
	if g != nil {
		back += " und den Git-Stand"
	}
	pl.Steps = append(pl.Steps, back+".")
	if cp.Target != "" && cp.Target != g.Head {
		n := len(cp.Commits) + cp.More
		commits := fmt.Sprintf("%d neue Commits", n)
		if n == 1 {
			commits = "1 neuer Commit"
		}
		pl.Steps = append(pl.Steps, fmt.Sprintf("Git in %s auf %s vorspulen (%s), nur ohne Zusammenführen. Neuere Commits bleiben für das nächste Mal.", g.Dir, ShortID(cp.Target), commits))
	}
	pl.Steps = append(pl.Steps, fmt.Sprintf("Eigenen Befehl ausführen in %s als %s, höchstens %s: %s", cp.Dir, cp.User, cp.Timeout, cp.Command))
	pl.Steps = append(pl.Steps, "Dienste, die danach nicht mit ihrem neuen Image laufen oder stehen, neu anlegen.")
	verb := " laufen und bleiben ruhig"
	if len(run) == 1 {
		verb = " läuft und bleibt ruhig"
	}
	check := "Prüfen: " + strings.Join(run, ", ") + verb + ", Healthchecks sind grün"
	if u.Domains != nil {
		pl.Domains = u.Domains(p.Name)
	}
	if len(pl.Domains) > 0 {
		check += ", " + strings.Join(pl.Domains, ", ") + " antwortet wie vorher"
	}
	pl.Steps = append(pl.Steps, check+".")
	what := "die Images und der Git-Stand"
	if g == nil {
		what = "die Images"
	}
	pl.Back = "Geht etwas schief, kommen " + what + " von selbst zurück. Was der Befehl sonst ändert (Dateien außerhalb von Git, Volumes, Datenbanken, Pakete), bleibt."
	pl.Services = run
	if !cp.FromHere {
		pl.Notes = append(pl.Notes, "Der Befehl "+cp.Origin+". Sieh ihn dir an, bevor du ihn ausführst.")
	}
	switch {
	case !cp.Docker:
		pl.Notes = append(pl.Notes, "Der Befehl läuft als "+cp.User+" ohne Zugriff auf Docker; docker-Aufrufe darin scheitern.")
	case env.acc.Owner != nil:
		pl.Notes = append(pl.Notes, "Der Befehl läuft als "+cp.User+". Mit der Gruppe docker hat dieser Benutzer so viel Macht wie root.")
	}
	if len(cp.Called) > 0 {
		n := "Der Befehl ruft " + strings.Join(cp.Called, ", ") + " auf."
		if len(cp.Touched) > 0 {
			n += " Die neuen Commits ändern " + strings.Join(cp.Touched, ", ") + "; sieh dir die Änderung an."
		}
		pl.Notes = append(pl.Notes, n+" Was diese Dateien ihrerseits aufrufen, prüft HostDeck nicht.")
	}
	for _, w := range befehl.Words(cp.Command) {
		if w == "git" {
			pl.Notes = append(pl.Notes, "Der Befehl ruft selbst git auf. Ein git pull darin holt auch Commits, die nach dieser Vorschau kamen, ohne den Schutz von HostDeck.")
			break
		}
	}
	for _, name := range run {
		if s := p.service(name); s != nil && IsDatabase(s.Ref) {
			pl.Notes = append(pl.Notes, name+" ist eine Datenbank. Stellt der Befehl ihre Dateien um, hilft nur ein Backup. Mach vorher eins.")
		}
	}
	return pl, nil
}

// planGit holt die Commits der Gegenstelle (nur .git ändert sich) und legt
// das Ziel fest.
func (u *Updater) planGit(ctx context.Context, g *GitState, cp *CommandPlan, pl *Plan) {
	switch {
	case g.Dirty:
		pl.Notes = append(pl.Notes, "Im Git-Ordner "+g.Dir+" gibt es nicht committete Änderungen. HostDeck holt dort keine Commits; der Befehl läuft auf dem jetzigen Stand.")
		return
	case g.Remote == "" || g.merge == "" || g.Remote == ".":
		pl.Notes = append(pl.Notes, "Der Git-Ordner "+g.Dir+" hat keine Gegenstelle; der Befehl läuft auf dem jetzigen Stand.")
		return
	}
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	if _, err := u.git(fctx, g.Dir, nil, "fetch", "--quiet", "--no-tags", "--", g.Remote, g.merge); err != nil {
		cp.Unknown = true
		pl.Notes = append(pl.Notes, "Neue Commits unbekannt: "+g.Remote+" antwortet nicht ("+firstLine(err.Error())+"). Der Befehl läuft auf dem jetzigen Stand.")
		return
	}
	target, err := u.git(ctx, g.Dir, nil, "rev-parse", "--verify", "--quiet", "FETCH_HEAD^{commit}")
	if err != nil || len(target) != 40 {
		cp.Unknown = true
		pl.Notes = append(pl.Notes, "Neue Commits unbekannt: Das Geholte ist nicht lesbar. Der Befehl läuft auf dem jetzigen Stand.")
		return
	}
	if target == g.Head {
		return
	}
	if _, err := u.git(ctx, g.Dir, nil, "merge-base", "--is-ancestor", g.Head, target); err != nil {
		if _, err := u.git(ctx, g.Dir, nil, "merge-base", "--is-ancestor", target, g.Head); err != nil {
			pl.Notes = append(pl.Notes, "Der Zweig in "+g.Dir+" ist von "+g.Remote+" abgewichen. HostDeck führt nicht zusammen; der Befehl läuft auf dem jetzigen Stand.")
		}
		return
	}
	cp.Target = target
	if log, err := u.git(ctx, g.Dir, nil, "log", "--format=%h %s", "--max-count="+fmt.Sprint(maxPlanCommits+1), g.Head+".."+target); err == nil {
		lines := splitLines(log)
		if len(lines) > maxPlanCommits {
			n, _ := u.git(ctx, g.Dir, nil, "rev-list", "--count", g.Head+".."+target)
			var total int
			fmt.Sscan(n, &total)
			lines = lines[:maxPlanCommits]
			cp.More = max(total-maxPlanCommits, 1)
		}
		cp.Commits = lines
	}
	if names, err := u.git(ctx, g.Dir, nil, "diff", "--name-only", g.Head, target); err == nil {
		files := splitLines(names)
		if len(files) > maxPlanFiles {
			cp.MoreFiles = len(files) - maxPlanFiles
			files = files[:maxPlanFiles]
		}
		cp.Files = files
	}
}

func splitLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, clip(l, 200))
		}
	}
	return out
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + " …"
	}
	return s
}

func relTo(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}

func relAll(root string, files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = relTo(root, f)
	}
	return out
}

// lauf-<projekt>.json hält den Rückfall, solange ein eigener Befehl läuft.
func runFile(project string) string { return "lauf-" + project + ".json" }

// runTag ist der Zwischenname des Rückfalls während des Laufs.
func runTag(project, service string) string {
	return "hostdeck-rueckfall/" + project + "-" + service + ":lauf"
}

// DoCommand aktualisiert ein Projekt mit seinem eigenen Befehl. bind muss
// zur Vorschau passen: derselbe Befehl, derselbe Ziel-Commit.
func (u *Updater) DoCommand(ctx context.Context, project string, bind Binding, out io.Writer) (Result, error) {
	res := Result{Project: project, Changed: []Change{}}
	if !ValidName(project) {
		return res, fmt.Errorf("%w: Projektname", ErrBadChoice)
	}
	runner, ok := u.CLI.(CommandRunner)
	if !ok {
		return res, errors.New("eigene Befehle gehen hier nicht")
	}
	d, sum, err := u.Befehle.Get(project)
	if errors.Is(err, befehl.ErrNone) {
		return res, fmt.Errorf("%w: %s hat keinen eigenen Befehl", ErrBadChoice, project)
	}
	if err != nil {
		return res, err
	}
	if bind.Sum == "" || bind.Sum != sum {
		return res, fmt.Errorf("%w: Der eigene Befehl wurde seit der Vorschau geändert. Öffne die Vorschau neu.", ErrBadChoice)
	}
	p, err := u.load(ctx, project)
	if err != nil {
		return res, err
	}
	env, err := u.envFor(ctx, p, d)
	if err != nil {
		return res, err
	}
	run := running(p)
	if len(run) == 0 {
		return res, errors.New("hier läuft kein Dienst des Projekts")
	}
	stale := fmt.Errorf("%w: Der Git-Stand hat sich seit der Vorschau geändert. Öffne die Vorschau neu.", ErrBadChoice)
	called := u.calledFiles(env, d.Aktualisieren.Befehl)
	g, gerr := u.gitState(ctx, p.Dir, false)
	if why := checkNoGit(gerr, relAll(env.root, called), d); why != "" {
		return res, errors.New(why)
	}
	if gerr != nil {
		g = nil
	}
	switch {
	case bind.Target == "" && g != nil:
		return res, stale
	case bind.Target != "" && g == nil:
		return res, stale
	case g != nil && bind.Target != g.Head:
		if g.Dirty || u.ancestorOf(ctx, g, g.Head, bind.Target) != nil {
			return res, stale
		}
	}
	say := func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	if why := u.checkCalled(ctx, g, called); why != "" {
		return res, errors.New(why)
	}

	// Ausgabe auch in eine Datei: Die Anzeige im Leitstand kappt.
	logf, logName := u.outputFile(project)
	if logf != nil {
		defer logf.Close()
		out = io.MultiWriter(out, logf)
		say = func(f string, a ...any) { fmt.Fprintf(out, f+"\n", a...) }
	}

	// 1. Rückfall unter dem Zwischennamen, bevor sich etwas ändert.
	lr := Fallback{Project: project, Time: time.Now().UTC()}
	if g != nil {
		lr.Git = []FallbackGit{{Dir: g.Dir, Head: g.Head}}
	}
	say("Rückfall sichern: %s", strings.Join(run, ", "))
	for _, name := range run {
		s := p.service(name)
		tag := runTag(project, name)
		if _, err := u.CLI.Run(ctx, p.Dir, nil, "docker", "tag", s.ImageID, tag); err != nil {
			u.dropTags(ctx, p.Dir, lr)
			res.Problem = "Rückfall nicht gesichert: " + short(err) + ". Nichts geändert."
			return res, nil
		}
		lr.Services = append(lr.Services, FallbackService{Service: name, Ref: s.Ref, ImageID: s.ImageID, Tag: tag})
	}
	if err := u.saveJSON(runFile(project), lr); err != nil {
		u.dropTags(ctx, p.Dir, lr)
		res.Problem = "Rückfall nicht gespeichert: " + short(err) + ". Nichts geändert."
		return res, nil
	}
	abort := func(problem string) (Result, error) {
		u.resetGit(ctx, lr.Git, out)
		u.dropTags(ctx, p.Dir, lr)
		_ = os.Remove(filepath.Join(u.StateDir, runFile(project)))
		res.Problem = problem + " Nichts geändert."
		return res, nil
	}

	// 2. Git genau auf den Commit der Vorschau.
	if g != nil && bind.Target != g.Head {
		say("Git: %s auf %s vorspulen", g.Dir, ShortID(bind.Target))
		if _, err := u.git(ctx, g.Dir, out, "merge", "--ff-only", "--quiet", bind.Target); err != nil {
			return abort("Git ließ sich nicht vorspulen (" + firstLine(err.Error()) + ").")
		}
		lr.Git[0].New = bind.Target
		if err := u.saveJSON(runFile(project), lr); err != nil {
			return abort("Rückfall nicht gespeichert: " + short(err) + ".")
		}
		if why := u.checkCalled(ctx, g, u.calledFiles(env, d.Aktualisieren.Befehl)); why != "" {
			return abort(why)
		}
	}

	// 3. Der Befehl.
	domains := u.domainsOf(project)
	before := u.probe(ctx, domains)
	say("Eigener Befehl in %s als %s (höchstens %s): %s", env.dir, env.acc.Name, d.TimeoutText(), d.Aktualisieren.Befehl)
	if logName != "" {
		say("Die ganze Ausgabe steht auch in %s.", logName)
	}
	start := time.Now()
	code, rerr := runner.RunCommand(ctx, CommandSpec{Dir: env.dir, Script: d.Aktualisieren.Befehl, Owner: env.acc.Owner, Groups: env.acc.Groups, Timeout: d.Timeout()}, out)
	took := time.Since(start).Round(time.Second)
	res.Exit = &code
	var failed string
	switch {
	case errors.Is(rerr, ErrTimeout):
		failed = "Der Befehl lief länger als " + d.TimeoutText() + " und wurde beendet"
	case rerr != nil:
		failed = "Der Befehl ließ sich nicht ausführen: " + short(rerr)
	case code != 0:
		failed = fmt.Sprintf("Der Befehl endete nach %s mit Code %d", took, code)
	default:
		say("Befehl fertig nach %s (Code 0).", took)
	}
	if failed != "" {
		return u.rollbackCommand(ctx, p, lr, run, before, domains, out, res, failed), nil
	}

	// 4. Abgleichen: Was nicht mit seinem neuen Image läuft, neu anlegen.
	now, err := u.load(ctx, project)
	if err != nil {
		return u.rollbackCommand(ctx, p, lr, run, before, domains, out, res, "Projekt nach dem Befehl nicht lesbar: "+short(err)), nil
	}
	var up []string
	for _, name := range run {
		s := now.service(name)
		if s == nil || !s.Running {
			up = append(up, name)
			continue
		}
		if id, err := u.imageID(ctx, p.Dir, s.Ref); err == nil && id != s.ImageID {
			up = append(up, name)
		}
	}
	if len(up) > 0 {
		say("Neu anlegen: %s", strings.Join(up, ", "))
		if _, err := u.CLI.Run(ctx, p.Dir, out, "docker", composeArgs(p, append([]string{"up", "--detach", "--no-deps", "--no-build", "--pull", "never"}, up...)...)...); err != nil {
			return u.rollbackCommand(ctx, p, lr, run, before, domains, out, res, "Neu anlegen ging nicht: "+firstLine(short(err))), nil
		}
	}

	// 5. Prüfen.
	if err := u.verify(ctx, p, run, before, domains, out); err != nil {
		return u.rollbackCommand(ctx, p, lr, run, before, domains, out, res, err.Error()), nil
	}

	// 6. Rückfall festhalten, wenn sich etwas geändert hat.
	now, err = u.load(ctx, project)
	if err != nil {
		return u.rollbackCommand(ctx, p, lr, run, before, domains, out, res, "Projekt nach dem Befehl nicht lesbar: "+short(err)), nil
	}
	fb := Fallback{Project: project, Time: lr.Time}
	var missing []string
	for _, fs := range lr.Services {
		s := now.service(fs.Service)
		if s == nil || s.ImageID == fs.ImageID {
			res.Same = append(res.Same, fs.Service)
			continue
		}
		res.Changed = append(res.Changed, Change{Service: fs.Service, Old: ShortID(fs.ImageID), New: ShortID(s.ImageID)})
		keep := FallbackService{Service: fs.Service, Ref: fs.Ref, ImageID: fs.ImageID, Tag: FallbackTag(project, fs.Service), New: s.ImageID}
		if _, err := u.CLI.Run(ctx, p.Dir, nil, "docker", "tag", fs.ImageID, keep.Tag); err != nil {
			missing = append(missing, fs.Service)
			continue
		}
		fb.Services = append(fb.Services, keep)
	}
	if len(lr.Git) > 0 {
		if head, err := u.git(ctx, lr.Git[0].Dir, nil, "rev-parse", "HEAD"); err == nil && head != lr.Git[0].Head {
			fg := lr.Git[0]
			fg.New = head
			fb.Git = []FallbackGit{fg}
			res.GitChanged = true
		}
	}
	u.dropTags(ctx, p.Dir, lr)
	if len(fb.Services) > 0 || len(fb.Git) > 0 {
		if err := u.saveJSON(fallbackFile(project), fb); err != nil {
			say("Rückfall nicht gespeichert: %v", err)
		}
	}
	_ = os.Remove(filepath.Join(u.StateDir, runFile(project)))
	switch {
	case len(missing) > 0:
		say("Alles läuft. Für %s fehlt der Rückfall: Das alte Image gibt es nicht mehr (hat der Befehl es gelöscht?).", strings.Join(missing, ", "))
	case len(fb.Services) > 0 || len(fb.Git) > 0:
		say("Alles läuft. Der Stand von vorher bleibt als Rückfall.")
	default:
		say("Alles läuft. Der Befehl hat weder ein Image noch Git geändert; der bisherige Rückfall bleibt.")
	}
	res.OK = true
	return res, nil
}

// domainsOf nennt die Domains eines Projekts.
func (u *Updater) domainsOf(project string) []string {
	if u.Domains == nil {
		return nil
	}
	return u.Domains(project)
}

// ancestorOf: a ist Vorfahr von b (oder gleich). Fehlt b lokal, holt Git
// es vorher von der Gegenstelle.
func (u *Updater) ancestorOf(ctx context.Context, g *GitState, a, b string) error {
	if _, err := u.git(ctx, g.Dir, nil, "cat-file", "-e", b+"^{commit}"); err != nil {
		if g.Remote == "" || g.merge == "" {
			return err
		}
		fctx, cancel := context.WithTimeout(ctx, 2*fetchTimeout)
		defer cancel()
		if _, err := u.git(fctx, g.Dir, nil, "fetch", "--quiet", "--no-tags", "--", g.Remote, g.merge); err != nil {
			return err
		}
	}
	_, err := u.git(ctx, g.Dir, nil, "merge-base", "--is-ancestor", a, b)
	return err
}

// dropTags nimmt die Zwischennamen des Rückfalls weg. Das Image selbst
// bleibt, solange ein anderer Name oder Container es hält.
func (u *Updater) dropTags(ctx context.Context, dir string, lr Fallback) {
	for _, fs := range lr.Services {
		_, _ = u.CLI.Run(ctx, dir, nil, "docker", "image", "rm", "--no-prune", fs.Tag)
	}
}

// rollbackCommand stellt den Stand vor dem Befehl wieder her: Git, alte
// Images, Dienste neu anlegen, prüfen. Was davon nicht geht, steht im
// Ergebnis als „teilweise zurückgestellt“.
func (u *Updater) rollbackCommand(ctx context.Context, p *Project, lr Fallback, run []string, before map[string]caddy.Answer, domains []string, out io.Writer, res Result, reason string) Result {
	fmt.Fprintf(out, "%s. HostDeck stellt zurück.\n", reason)
	res.Problem = reason
	res.Changed = []Change{}
	var open []string
	open = append(open, u.resetGit(ctx, lr.Git, out)...)
	var recreate []string
	for _, fs := range lr.Services {
		id, err := u.imageID(ctx, p.Dir, fs.Tag)
		if err != nil || id != fs.ImageID {
			open = append(open, fs.Service+": das alte Image fehlt (hat der Befehl es gelöscht?)")
			continue
		}
		fmt.Fprintf(out, "Altes Image zurück: %s → %s\n", fs.Tag, fs.Ref)
		if _, err := u.CLI.Run(ctx, p.Dir, nil, "docker", "tag", fs.Tag, fs.Ref); err != nil {
			open = append(open, fs.Service+": "+short(err))
			continue
		}
		recreate = append(recreate, fs.Service)
	}
	if len(recreate) > 0 {
		if _, err := u.CLI.Run(ctx, p.Dir, out, "docker", composeArgs(p, append([]string{"up", "--detach", "--no-deps", "--no-build", "--pull", "never", "--force-recreate"}, recreate...)...)...); err != nil {
			open = append(open, "neu anlegen: "+firstLine(short(err)))
		}
	}
	if err := u.verify(ctx, p, run, before, domains, out); err != nil {
		open = append(open, "nach dem Zurückstellen: "+err.Error())
	}
	u.dropTags(ctx, p.Dir, lr)
	_ = os.Remove(filepath.Join(u.StateDir, runFile(p.Name)))
	if len(open) > 0 {
		res.Partial = true
		res.Problem += "; offen: " + strings.Join(open, "; ")
		fmt.Fprintln(out, "Nur teilweise zurückgestellt:", strings.Join(open, "; "))
		return res
	}
	res.RolledBack = true
	fmt.Fprintln(out, "Zurückgestellt: Es läuft wieder der Stand von vorher.")
	return res
}

// outputFile legt die Datei für die ganze Ausgabe an und räumt alte weg.
func (u *Updater) outputFile(project string) (*os.File, string) {
	if u.StateDir == "" {
		return nil, ""
	}
	if err := os.MkdirAll(u.StateDir, 0o700); err != nil {
		return nil, ""
	}
	prefix := "ausgabe-" + project + "-"
	name := filepath.Join(u.StateDir, prefix+time.Now().UTC().Format("20060102-150405")+".log")
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, ""
	}
	if old, err := filepath.Glob(filepath.Join(u.StateDir, prefix+"*.log")); err == nil && len(old) > keepOutputs {
		sort.Strings(old)
		for _, o := range old[:len(old)-keepOutputs] {
			_ = os.Remove(o)
		}
	}
	return f, name
}

// Recover räumt nach einem Neustart des Dienstes auf, der mitten in einem
// eigenen Befehl kam: Der gesicherte Stand wird zum Rückfall, damit
// „Zurück auf vorher“ geht. Die Texte sind für das Protokoll.
func (u *Updater) Recover(ctx context.Context) []string {
	if u.StateDir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(u.StateDir, "lauf-*.json"))
	var out []string
	for _, f := range files {
		var lr Fallback
		b, err := os.ReadFile(f)
		if err != nil || jsonUnmarshal(b, &lr) != nil || !ValidName(lr.Project) || filepath.Base(f) != runFile(lr.Project) {
			continue
		}
		fb := Fallback{Project: lr.Project, Time: lr.Time}
		p, _ := u.load(ctx, lr.Project)
		dir := ""
		if p != nil {
			dir = p.Dir
		}
		for _, fs := range lr.Services {
			nowID := ""
			if p != nil {
				if s := p.service(fs.Service); s != nil {
					nowID = s.ImageID
				}
			}
			if nowID == "" || nowID == fs.ImageID {
				continue
			}
			keep := FallbackService{Service: fs.Service, Ref: fs.Ref, ImageID: fs.ImageID, Tag: FallbackTag(lr.Project, fs.Service), New: nowID}
			if _, err := u.CLI.Run(ctx, dir, nil, "docker", "tag", fs.ImageID, keep.Tag); err == nil {
				fb.Services = append(fb.Services, keep)
			}
		}
		for _, g := range lr.Git {
			if head, err := u.git(ctx, g.Dir, nil, "rev-parse", "HEAD"); err == nil && head != g.Head {
				g.New = head
				fb.Git = append(fb.Git, g)
			}
		}
		u.dropTags(ctx, dir, lr)
		text := "Aktualisieren von " + lr.Project + " mit eigenem Befehl wurde vom Neustart des Dienstes unterbrochen"
		if len(fb.Services) > 0 || len(fb.Git) > 0 {
			if err := u.saveJSON(fallbackFile(lr.Project), fb); err == nil {
				text += "; der Stand von vorher liegt als Rückfall bereit („Zurück auf vorher“)"
			}
		} else {
			text += "; geändert hatte sich noch nichts"
		}
		_ = os.Remove(f)
		out = append(out, text)
	}
	return out
}

// shellEnv ist die ganze Umgebung des Befehls: keine Variablen des
// Dienstes, kein Passwort, kein Token.
func shellEnv(home string) []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=" + home,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	}
}

// RunAs sagt, wo und als wer ein Befehl laufen wird.
type RunAs struct {
	Dir     string   `json:"ordner"`
	User    string   `json:"benutzer"`
	Groups  []string `json:"gruppen,omitempty"`
	Docker  bool     `json:"docker"`
	Timeout string   `json:"zeitlimit"`
}

// FileCheck ist die Prüfung eines Befehls vor dem Setzen. Warnings ist,
// was Vorsicht braucht oder beim Aktualisieren den Start verhindert;
// Notes ist zur Kenntnis.
type FileCheck struct {
	RunAs    RunAs
	Warnings []string
	Notes    []string
}

// CheckFile prüft einen Befehl, bevor er gesetzt wird: Das Projekt gibt es
// hier, der Ordner liegt im Projektordner. Dazu kommt, als wer er läuft und
// was HostDeck beim Aktualisieren verlangen wird.
func (u *Updater) CheckFile(ctx context.Context, d *befehl.Datei) (FileCheck, error) {
	var fc FileCheck
	if err := befehl.Check(d); err != nil {
		return fc, err
	}
	p, err := u.load(ctx, d.Projekt)
	if errors.Is(err, ErrNotFound) {
		return fc, fmt.Errorf("Docker kennt hier kein Compose-Projekt %s (Name wie im Leitstand)", d.Projekt)
	}
	if err != nil {
		return fc, err
	}
	env, err := u.envFor(ctx, p, d)
	if err != nil {
		return fc, err
	}
	fc.RunAs = RunAs{Dir: env.dir, User: env.acc.Name, Groups: env.acc.GroupNames, Docker: env.acc.Docker, Timeout: d.TimeoutText()}
	// Wer Docker benutzen darf, kommt darüber auch an alles andere.
	switch {
	case env.acc.Name == "root":
		fc.Warnings = append(fc.Warnings, "Läuft als root und darf damit alles auf dem Server.")
	case env.acc.Docker:
		fc.Warnings = append(fc.Warnings, env.acc.Name+" darf Docker benutzen und kommt darüber an alles auf dem Server.")
	}
	called := u.calledFiles(env, d.Aktualisieren.Befehl)
	g, gerr := u.gitState(ctx, p.Dir, false)
	if gerr != nil {
		g = nil
		if why := checkNoGit(gerr, relAll(env.root, called), d); why != "" {
			fc.Warnings = append(fc.Warnings, "Beim Aktualisieren startet so nichts: "+why)
		} else {
			fc.Notes = append(fc.Notes, "Der Projektordner liegt nicht in Git (oder HostDeck ruft dort kein Git auf). Der Befehl läuft dann auf dem jetzigen Stand.")
		}
	} else if why := u.checkCalled(ctx, g, called); why != "" {
		fc.Warnings = append(fc.Warnings, "Beim Aktualisieren startet so nichts: "+why)
	}
	for _, w := range befehl.Words(d.Aktualisieren.Befehl) {
		if w == "git" {
			fc.Warnings = append(fc.Warnings, "Der Befehl ruft selbst git auf. HostDeck spult Git schon vor dem Befehl auf den Stand der Vorschau vor; ein git pull darin holt auch Commits, die danach kamen.")
			break
		}
	}
	return fc, nil
}
