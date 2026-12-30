package pruefung

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/discover"
	"github.com/officialtaxz2/hostdeck/internal/dockerapi"
	"github.com/officialtaxz2/hostdeck/internal/inventory"
)

const noDocker = "hier läuft kein Docker"

const (
	labelOneoff = "com.docker.compose.oneoff"
	labelSwarm  = "com.docker.swarm.service.id"
)

func (s *Service) inventory() *inventory.Inventory {
	if s.Inventory != nil {
		return s.Inventory()
	}
	return nil
}

// ---------- Neustart-Regel ----------

// settledFor: So lange muss ein Container schon laufen, bevor er als
// dauerhaft gilt (ein Job oder ein Aktualisieren ist dann vorbei).
const settledFor = time.Hour

// loose ist ein Container, der nach einem Server-Neustart aus bliebe.
type loose struct {
	ID, Name, Service, Policy string
}

func policyText(p string) string {
	if p == "" {
		return "no"
	}
	return p
}

// looseContainers sucht laufende Container, die Docker nach einem Neustart
// des Servers nicht wieder startet (Regel no oder on-failure), je Projekt;
// ein Container ohne Projekt steht für sich. Nicht dabei: was ein Panel
// verwaltet, Einmal-Aufträge, --rm, Swarm und was der Server beim Start
// selbst startet (eigener Dienst, @reboot). fresh sind die, die noch keine
// Stunde laufen, idle die gestoppten.
func (s *Service) looseContainers(ctx context.Context) (out map[string][]loose, fresh, idle []string, err error) {
	snap, err := s.States(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	all, err := s.Docker.List(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	byName := map[string]dockerapi.OpsContainer{}
	for _, c := range all {
		byName[c.Name()] = c
	}
	inv := s.inventory()
	out = map[string][]loose{}
	for _, c := range snap.Containers {
		if c.ManagedBy != "" || (c.RestartPolicy != "" && c.RestartPolicy != "no" && c.RestartPolicy != "on-failure") {
			continue
		}
		key := c.Project
		if key == "" {
			key = c.Name
		}
		if !c.Running {
			idle = append(idle, key)
			continue
		}
		o, ok := byName[c.Name]
		if !ok || o.Labels[labelSwarm] != "" || strings.EqualFold(o.Labels[labelOneoff], "true") || startedAtBoot(inv, c) {
			continue
		}
		v, err := s.Docker.Inspect(ctx, o.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		if v.HostConfig.AutoRemove {
			continue
		}
		if c.Since == nil || s.now().Sub(*c.Since) < settledFor {
			fresh = append(fresh, key)
			continue
		}
		out[key] = append(out[key], loose{o.ID, c.Name, c.Service, policyText(c.RestartPolicy)})
	}
	return out, fresh, idle, nil
}

// startedAtBoot: Ein eigener systemd-Dienst oder ein Cronjob mit @reboot
// startet das Projekt oder den Container.
func startedAtBoot(inv *inventory.Inventory, c betrieb.Container) bool {
	if inv == nil {
		return false
	}
	names := []string{c.Name}
	for _, p := range inv.Projects {
		if c.Project != "" && p.Name == c.Project {
			names = append(names, p.Name)
			if p.WorkingDir != "" {
				names = append(names, path.Clean(p.WorkingDir))
			}
		}
	}
	for _, t := range inv.Tasks {
		if !t.Enabled || (t.Kind != "dienst" && t.Schedule != "@reboot") {
			continue
		}
		// Üblich ist WorkingDirectory=/opt/shop mit „docker compose up -d“.
		if t.Dir != "" && strings.Contains(t.Command, "docker") && slices.Contains(names, path.Clean(t.Dir)) {
			return true
		}
		for _, w := range strings.FieldsFunc(t.Command, func(r rune) bool { return strings.ContainsRune(" \t;&|\"'=", r) }) {
			if slices.ContainsFunc(names, func(n string) bool { return w == n || strings.HasPrefix(w, n+"/") }) {
				return true
			}
		}
	}
	return false
}

func (s *Service) checkRestart(ctx context.Context) (verdict, error) {
	if s.Docker == nil || s.States == nil {
		return skipped(noDocker)
	}
	m, fresh, idle, err := s.looseContainers(ctx)
	if err != nil {
		return verdict{}, err
	}
	var out []Finding
	for _, key := range sortedKeys(m) {
		var names []string
		for _, c := range m[key] {
			names = append(names, c.Name)
		}
		one := "Der Container " + names[0] + " läuft, aber Docker startet ihn nach einem Neustart des Servers nicht wieder"
		if len(names) > 1 {
			one = fmt.Sprintf("%d Container laufen, aber Docker startet sie nach einem Neustart des Servers nicht wieder: %s", len(names), list(names, 6))
		}
		out = append(out, Finding{Key: RuleRestart + ":" + key, Subject: key,
			Title: key + " bleibt nach einem Server-Neustart aus",
			Text:  one + ". Es fehlt die Neustart-Regel.",
			Fix:   "Neustart-Regel setzen …"})
	}
	return verdict{out: out, unsure: keysOf(RuleRestart, fresh), idle: keysOf(RuleRestart, idle)}, nil
}

func keysOf(rule string, names []string) []string {
	var out []string
	for _, n := range names {
		out = append(out, rule+":"+n)
	}
	return out
}

func sortedKeys[T any](m map[string]T) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// ---------- Compose ----------

func (s *Service) checkCompose(ctx context.Context) (verdict, error) {
	if s.Projects == nil {
		return skipped(noDocker)
	}
	var v verdict
	list, err := s.Projects.ComposeProblems(ctx)
	if errors.Is(err, aktualisieren.ErrNoCompose) {
		v.part = err.Error()
	} else if err != nil {
		return verdict{}, err
	}
	for _, p := range list {
		if p.Unclear {
			// Ohne Compose oder bei einem Projekt, das aus ist, zeigt HostDeck
			// keinen alten Befund weiter.
			if p.Running && v.part == "" {
				v.unsure = append(v.unsure, RuleCompose+":"+p.Project)
			} else {
				v.idle = append(v.idle, RuleCompose+":"+p.Project)
			}
			continue
		}
		f := Finding{Key: RuleCompose + ":" + p.Project, Subject: p.Project}
		if p.Missing != "" {
			f.Title = "Bei " + p.Project + " fehlt die Compose-Datei"
			f.Text = p.Missing + " gibt es nicht mehr. Die Container laufen noch, lassen sich so aber weder aktualisieren noch neu anlegen."
			if !p.Running {
				f.Text = p.Missing + " gibt es nicht mehr. Das Projekt ist gerade aus und lässt sich so weder aktualisieren noch neu anlegen."
			}
			f.Steps = []Step{{Text: "Den Ordner zurückholen, aus Git oder aus einem Backup. Ist das Projekt umgezogen, dort einmal neu starten.", Cmd: "docker compose up -d"}}
		} else {
			f.Title = "Die Compose-Datei von " + p.Project + " hat einen Fehler"
			f.Text = "Die Container laufen noch, lassen sich so aber weder aktualisieren noch neu anlegen."
			if p.Why != "" {
				f.Text += " " + p.Why
			}
			f.Steps = []Step{{Text: "Am Server nachsehen, was Compose stört. Kommt keine Ausgabe, stimmt die Datei.", Cmd: "cd " + quote(p.Dir) + " && sudo docker compose config --quiet"}}
		}
		v.out = append(v.out, f)
	}
	return v, nil
}

// ---------- Datenbanken ----------

// copyData kopiert nur in ein leeres Volume: Wer die Handgriffe noch einmal
// ausführt, legt sonst den alten Stand über den neuen.
const copyData = `sh -c 'if [ -z "$(ls -A /nach)" ]; then cp -a /von/. /nach/; else echo "Das Ziel ist nicht leer, nichts kopiert."; exit 1; fi'`

// checkData nimmt aus der Bestandsaufnahme nur, welche Container Datenbanken
// sind. Wo sie speichern, fragt es Docker: Seit der letzten Nacht kann jemand
// das Volume schon eingetragen haben.
func (s *Service) checkData(ctx context.Context) (verdict, error) {
	if s.Docker == nil {
		return skipped(noDocker)
	}
	inv := s.inventory()
	if inv == nil {
		return skipped("es gibt noch keine Bestandsaufnahme")
	}
	all, err := s.Docker.List(ctx)
	if err != nil {
		return verdict{}, err
	}
	ids := map[string]string{}
	for _, c := range all {
		ids[c.Name()] = c.ID
	}
	var v verdict
	for _, c := range inv.Containers {
		if c.DB == nil || c.ManagedBy != "" || c.DB.Engine == "redis" || c.DB.Engine == "valkey" || ids[c.Name] == "" {
			continue
		}
		live, err := s.Docker.Inspect(ctx, ids[c.Name])
		if errors.Is(err, dockerapi.ErrNoSuchContainer) {
			continue
		}
		if err != nil {
			return verdict{}, err
		}
		m, anonymous, ok := discover.LiveDataMount(c.DB.Engine, live)
		if ok && !anonymous {
			continue
		}
		f := Finding{Key: RuleData + ":" + c.Name, Subject: c.Name, Link: "#/backup", Go: "Zum Backup"}
		if !ok {
			f.Title = "Die Datenbank " + c.Name + " speichert im Container"
			f.Text = "Legt jemand den Container neu an, etwa beim Aktualisieren, sind ihre Daten weg."
			if !live.State.Running {
				f.Text = "Löscht jemand den gestoppten Container, etwa beim Aufräumen, oder legt ihn neu an, sind ihre Daten weg."
			}
			f.Steps = []Step{
				{Text: "Erst ein Backup machen und das Projekt so lange nicht aktualisieren."},
				{Text: "Dann in der Compose-Datei ein Volume für den Datenordner eintragen und die Daten mit einem Dump hinüberholen."},
			}
			v.out = append(v.out, f)
			continue
		}
		f.Title = "Die Datenbank " + c.Name + " speichert in einem Volume ohne Namen"
		f.Text = "Nach „docker compose down“ findet Docker es nicht wieder: Die Datenbank startet leer, und beim Aufräumen sind die alten Daten weg."
		f.Steps = []Step{{Text: "Erst ein Backup machen."}}
		dir := ""
		if p := inv.Project(c.Project); p != nil {
			dir = p.WorkingDir
		}
		if c.Service != "" && dir != "" {
			name := path.Base(c.Service) + "-daten"
			vol := c.Name + "-daten"
			f.Steps = append(f.Steps,
				Step{Text: "Datenbank anhalten und die Daten in ein Volume mit Namen kopieren. Das alte bleibt dabei erhalten. Steht dort schon etwas, kopiert der Befehl nichts.",
					Cmd: "cd " + quote(dir) + " && sudo docker compose stop " + c.Service + " &&\nsudo docker volume create " + vol + " &&\nsudo docker run --rm -v " + m.Name + ":/von:ro -v " + vol + ":/nach alpine " + copyData},
				Step{Text: "In der Compose-Datei beim Dienst " + c.Service + " das Volume eintragen und unten bekannt machen.",
					Cmd: "services:\n  " + c.Service + ":\n    volumes:\n      - " + name + ":" + m.Destination + "\nvolumes:\n  " + name + ":\n    external: true\n    name: " + vol},
				Step{Text: "Wieder starten und nachsehen, ob alle Daten da sind.", Cmd: "cd " + quote(dir) + " && sudo docker compose up -d " + c.Service})
		}
		v.out = append(v.out, f)
	}
	return v, nil
}

// ---------- Git ----------

func (s *Service) checkGit(ctx context.Context) (verdict, error) {
	if s.Projects == nil {
		return skipped(noDocker)
	}
	dirs, err := s.Projects.Dirs(ctx)
	if err != nil {
		return verdict{}, err
	}
	v := verdict{idle: stopped(RuleGit, dirs)}
	var noNet []string
	for _, p := range s.Projects.GitProblems(ctx) {
		if !dirs[p.Project].Running {
			continue
		}
		if p.Unclear {
			noNet = append(noNet, p.Project)
			continue
		}
		v.out = append(v.out, Finding{Key: RuleGit + ":" + p.Project, Subject: p.Project,
			Title: "HostDeck kommt bei " + p.Project + " nicht an den Quelltext",
			Text:  "HostDeck sieht so nicht, ob es Neues gibt, und Aktualisieren holt keinen neuen Stand. Git meldet: " + clip(p.Why, 300),
			Steps: []Step{{Text: "Am Server als Besitzer des Ordners nachsehen, ob Git die Gegenstelle erreicht. Meist fehlt der SSH-Schlüssel oder er ist dort abgelaufen.", Cmd: "git -C " + quote(p.Dir) + " ls-remote --heads"}},
			Link:  "#/projekte", Go: "Zu den Projekten"})
	}
	v.unsure = keysOf(RuleGit, noNet)
	if len(noNet) > 0 {
		v.part = "die Gegenstelle antwortet gerade nicht bei " + list(noNet, 4)
	}
	return v, nil
}

// stopped sind die Schlüssel der Projekte, die gerade aus sind.
func stopped(rule string, dirs map[string]aktualisieren.ProjectDir) []string {
	var out []string
	for _, p := range sortedKeys(dirs) {
		if !dirs[p].Running {
			out = append(out, rule+":"+p)
		}
	}
	return out
}

// ---------- Rechte ----------

// secretName: Dateien, die absichtlich nur ihrem Besitzer offenstehen.
var secretName = regexp.MustCompile(`(?i)(^|/)(\.env[^/]*|[^/]*\.(env|key|pem|p12|pfx|kdbx|gpg|jks|ovpn)|id_[a-z0-9]+|\.htpasswd|\.netrc|\.pgpass|\.npmrc|acme\.json|[^/]*(secret|passw|credential|token|geheim)[^/]*)(/|$)`)

// locked ist eine Datei oder ein Ordner, den nur der Besitzer lesen darf.
type locked struct {
	Path string `json:"pfad"`
	Old  uint32 `json:"vorher"`
	New  uint32 `json:"nachher"`
}

// trackedDirs sind alle Ordner über den Dateien, ohne den Git-Ordner selbst.
func trackedDirs(files []aktualisieren.TrackedFile) []string {
	seen := map[string]bool{}
	for _, f := range files {
		for d := path.Dir(f.Path); d != "." && d != "/" && !seen[d]; d = path.Dir(d) {
			seen[d] = true
		}
	}
	return sortedKeys(seen)
}

// lockedFiles sucht im Git-Ordner top, was Git verwaltet und nur der
// Besitzer lesen darf. Bis Version 1.6 legte HostDeck beim Aktualisieren
// neue Dateien so an (Rechte 600 statt 644). secrets zählt, was nach einem
// Geheimnis aussieht; das bleibt, wie es ist.
//
// Wer einen Ordner absichtlich ganz für sich behält, hat ihn schon so
// geklont: Dann ist auch .git/config gesperrt, und HostDeck meldet nichts.
func (s *Service) lockedFiles(ctx context.Context, dir string) (top string, out []locked, secrets int, err error) {
	top, files, err := s.Projects.Tracked(ctx, dir)
	if err != nil || top == "" {
		return "", nil, 0, err
	}
	out, secrets, err = scanLocked(top, files)
	return top, out, secrets, err
}

func (s *Service) checkRights(ctx context.Context) (verdict, error) {
	if s.Projects == nil {
		return skipped(noDocker)
	}
	dirs, err := s.Projects.Dirs(ctx)
	if err != nil {
		return verdict{}, err
	}
	v := verdict{idle: stopped(RuleRights, dirs)}
	seen := map[string]bool{}
	var bad []string
	var last error
	for _, p := range sortedKeys(dirs) {
		if !dirs[p].Running {
			continue
		}
		top, files, _, err := s.lockedFiles(ctx, dirs[p].Dir)
		if err != nil {
			bad, last = append(bad, p), err
			continue
		}
		if len(files) == 0 || seen[top] {
			continue
		}
		seen[top] = true
		what := files[0].Path + " darf"
		if len(files) > 1 {
			var names []string
			for _, f := range files {
				names = append(names, f.Path)
			}
			what = list(names, 4) + ": Das darf"
		}
		v.out = append(v.out, Finding{Key: RuleRights + ":" + p, Subject: p,
			Title: "Bei " + p + " sind Projektdateien gesperrt",
			Text:  what + " nur der Besitzer lesen. Container, die nicht als root laufen, scheitern daran, zum Beispiel mit Fehler 403. Ältere HostDeck-Versionen legten Dateien beim Aktualisieren so an.",
			Fix:   "Rechte richten …"})
	}
	if last != nil && len(bad)+len(v.idle) == len(dirs) {
		return verdict{}, last
	}
	v.unsure = keysOf(RuleRights, bad)
	if last != nil {
		v.part = "ging gerade nicht bei " + list(bad, 4) + ": " + clip(last.Error(), 200)
	}
	return v, nil
}
