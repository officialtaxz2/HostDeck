package pruefung

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/dockerapi"
)

// Jeder Knopf liest den Stand neu, bevor er etwas zeigt oder tut. Passt er
// nicht mehr zur Vorschau, lehnt Apply ab (ErrChanged).

func (s *Service) planFix(ctx context.Context, f Finding) (Plan, doFunc, error) {
	_, what, _ := strings.Cut(f.Key, ":")
	switch f.Rule {
	case RuleLoaded:
		return s.planLoad(ctx)
	case RuleBoot:
		return s.planBoot(ctx, what)
	case RuleRestart:
		return s.planRestart(ctx, what)
	case RuleRights:
		return s.planRights(ctx, what)
	case RuleApt:
		return s.planApt(ctx, what)
	}
	return Plan{}, nil, ErrNoFix
}

func (s *Service) planUndo(ctx context.Context, d Done) (Plan, doFunc, error) {
	switch d.Rule {
	case RuleBoot:
		return s.undoBoot(d)
	case RuleRestart:
		return s.undoRestart(ctx, d)
	case RuleRights:
		return s.undoRights(d)
	case RuleApt:
		return s.undoApt(d)
	}
	return Plan{}, nil, ErrNotFound
}

func undoOf(rule, title string, data any) *Done {
	b, _ := json.Marshal(data)
	return &Done{Rule: rule, Title: title, Data: b}
}

const backButton = "Unter Prüfung bei „Zuletzt behoben“ nimmst du es mit einem Knopf zurück."

// ---------- Caddy neu laden ----------

func (s *Service) planLoad(ctx context.Context) (Plan, doFunc, error) {
	if s.Caddy == nil {
		return Plan{}, nil, ErrNotFound
	}
	c, err := s.Caddy(ctx)
	if err != nil {
		return Plan{}, nil, err
	}
	d, err := c.Drift(ctx)
	if err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Caddy neu laden", OK: "Neu laden"}
	if d.Same {
		p.Problem = "Caddy läuft inzwischen mit dem Caddyfile von der Platte. Es gibt nichts zu tun."
		return p, nil, nil
	}
	if why, _, env, err := s.wontStart(ctx, c); err != nil && !errors.Is(err, caddy.ErrNoCheck) {
		return Plan{}, nil, err
	} else if why != "" && !env {
		p.Problem = "Mit diesem Caddyfile startet Caddy nicht: " + clipFront(why, 300)
		return p, nil, nil
	}
	p.Steps = []string{
		"HostDeck fragt alle bleibenden Seiten ab.",
		"Caddy lädt " + c.Config + " ohne Unterbrechung neu. Versteht es die Datei nicht, läuft es weiter wie jetzt.",
		"HostDeck fragt die Seiten noch einmal ab.",
	}
	p.Effect = driftText(d)
	p.Back = "Antwortet eine Seite danach schlechter, bekommt Caddy von selbst den Stand von jetzt zurück. Die Dateien ändert HostDeck nicht."
	if len(d.Gone) > 0 {
		p.Notes = append(p.Notes, "Diese Domains stehen nicht mehr im Caddyfile und gehen danach nicht mehr: "+strings.Join(d.Gone, ", ")+".")
	}
	p.seed = d.Fingerprint()
	return p, func(ctx context.Context) (string, *Done, error) {
		a := &caddy.Applier{Caddy: c, Probe: s.Probe, Retries: 3, RetryDelay: 3 * time.Second}
		if err := a.LoadDisk(ctx, d); err != nil {
			var undone *caddy.ErrUndone
			if errors.As(err, &undone) {
				err = fmt.Errorf("%w Das Caddyfile auf der Platte ist unverändert; berichtige es dort, bevor du neu lädst.", err)
			}
			return "", nil, err
		}
		msg := "Caddy läuft jetzt mit dem Caddyfile von der Platte."
		if n := len(d.Kept); n > 0 {
			msg += " Die übrigen Seiten antworten wie vorher."
		}
		return msg, nil, nil
	}, nil
}

// ---------- Start mit dem Server ----------

func (s *Service) planBoot(ctx context.Context, unit string) (Plan, doFunc, error) {
	for _, u := range bootUnits {
		if u.unit != unit {
			continue
		}
		p := Plan{Title: u.name + " mit dem Server starten", OK: "Einschalten"}
		if !s.startsNot(ctx, unit) {
			p.Problem = u.name + " startet inzwischen mit dem Server. Es gibt nichts zu tun."
			return p, nil, nil
		}
		p.Steps = []string{"HostDeck ruft „systemctl enable " + unit + "“ auf."}
		p.Effect = u.name + " startet nach jedem Neustart des Servers von selbst. Jetzt ändert sich nichts."
		p.Back = backButton
		return p, func(ctx context.Context) (string, *Done, error) {
			if out, err := s.Run(ctx, "systemctl", "enable", unit); err != nil {
				return "", nil, fmt.Errorf("systemctl enable %s: %s", unit, clip(orErr(string(out), err), 300))
			}
			return u.name + " startet jetzt mit dem Server.", undoOf(RuleBoot, u.name+" startet mit dem Server", unit), nil
		}, nil
	}
	return Plan{}, nil, ErrNotFound
}

func (s *Service) undoBoot(d Done) (Plan, doFunc, error) {
	var unit string
	if err := json.Unmarshal(d.Data, &unit); err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Zurücknehmen: " + d.Title, OK: "Zurücknehmen",
		Steps:  []string{"HostDeck ruft „systemctl disable " + unit + "“ auf."},
		Effect: "Nach einem Neustart des Servers musst du " + unit + " selbst starten. Jetzt läuft es weiter."}
	return p, func(ctx context.Context) (string, *Done, error) {
		if out, err := s.Run(ctx, "systemctl", "disable", unit); err != nil {
			return "", nil, fmt.Errorf("systemctl disable %s: %s", unit, clip(orErr(string(out), err), 300))
		}
		return "Zurückgenommen: " + d.Title + ".", nil, nil
	}, nil
}

// ---------- Neustart-Regel ----------

const goodPolicy = "unless-stopped"

func (s *Service) planRestart(ctx context.Context, key string) (Plan, doFunc, error) {
	m, fresh, _, err := s.looseContainers(ctx)
	if err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Neustart-Regel für " + key + " setzen", OK: "Setzen"}
	cs := m[key]
	if len(cs) == 0 && slices.Contains(fresh, key) {
		p.Problem = "Die Container von " + key + " laufen noch keine Stunde. So lange wartet HostDeck, um Einmal-Aufträge nicht für dauerhaft zu halten. Versuch es danach noch einmal."
		return p, nil, nil
	}
	if len(cs) == 0 {
		p.Problem = "Alle Container von " + key + " haben inzwischen eine Neustart-Regel oder laufen nicht mehr. Es gibt nichts zu tun."
		return p, nil, nil
	}
	compose := false
	for _, c := range cs {
		p.What = append(p.What, c.Name+" ("+c.Policy+")")
		p.seed += c.ID + " "
		compose = compose || c.Service != ""
		if c.Policy == "on-failure" && len(p.Notes) == 0 {
			p.Notes = append(p.Notes, "Bei „on-failure“ startet Docker nur nach einem Fehler neu, nicht nach einem Neustart des Servers. Eine Höchstzahl an Versuchen kommt beim Zurücknehmen nicht wieder.")
		}
	}
	p.Steps = []string{"HostDeck setzt bei diesen Containern die Regel „" + goodPolicy + "“. Sie laufen dabei weiter."}
	p.Effect = "Nach einem Neustart des Servers oder einem Absturz startet Docker sie wieder. Was du selbst stoppst, bleibt aus."
	p.Back = backButton
	if compose {
		p.Notes = append(p.Notes, "Trag die Regel auch in der Compose-Datei bei diesen Diensten ein (restart: "+goodPolicy+"). Sonst fehlt sie wieder, sobald das Projekt neu angelegt wird.")
	}
	return p, func(ctx context.Context) (string, *Done, error) {
		old := map[string]policyUndo{}
		var fail error
		for _, c := range cs {
			if err := s.Docker.SetRestartPolicy(ctx, c.ID, goodPolicy); err != nil {
				fail = errors.Join(fail, fmt.Errorf("%s: %w", c.Name, err))
				continue
			}
			old[c.Name] = policyUndo{c.ID, c.Policy}
		}
		var d *Done
		if len(old) > 0 {
			d = undoOf(RuleRestart, "Neustart-Regel für "+key, old)
		}
		if fail != nil {
			return "", d, fail
		}
		return key + " startet jetzt auch nach einem Neustart des Servers wieder.", d, nil
	}, nil
}

// policyUndo ist die Regel von vorher an genau diesem Container.
type policyUndo struct {
	ID     string `json:"id"`
	Policy string `json:"regel"`
}

// undoRestart fasst nur Container an, die noch so sind, wie HostDeck sie
// hinterließ. Ist einer neu angelegt, gilt, was in der Compose-Datei steht.
func (s *Service) undoRestart(ctx context.Context, d Done) (Plan, doFunc, error) {
	old := map[string]policyUndo{}
	if err := json.Unmarshal(d.Data, &old); err != nil {
		return Plan{}, nil, err
	}
	if s.Docker == nil {
		return Plan{}, nil, ErrNotFound
	}
	p := Plan{Title: "Zurücknehmen: " + d.Title, OK: "Zurücknehmen",
		Steps:  []string{"HostDeck setzt bei diesen Containern die Regel von vorher. Sie laufen dabei weiter."},
		Effect: "Nach einem Neustart des Servers bleiben sie wieder aus."}
	var names []string
	for _, n := range sortedKeys(old) {
		c, err := s.Docker.Inspect(ctx, old[n].ID)
		if errors.Is(err, dockerapi.ErrNoSuchContainer) {
			continue
		}
		if err != nil {
			return Plan{}, nil, err
		}
		if c.HostConfig.RestartPolicy.Name != goodPolicy {
			continue
		}
		names = append(names, n)
		p.What = append(p.What, n+" ("+old[n].Policy+")")
		p.seed += old[n].ID + " "
	}
	if len(names) == 0 {
		p.Problem = "Diese Container sind inzwischen neu angelegt oder haben eine andere Regel. Es gibt nichts zurückzunehmen."
		return p, nil, nil
	}
	if n := len(old) - len(names); n > 0 {
		p.Notes = []string{many(n, "Ein Container ist inzwischen neu angelegt oder hat eine andere Regel. Er bleibt, wie er ist.", "%d Container sind inzwischen neu angelegt oder haben eine andere Regel. Sie bleiben, wie sie sind.")}
	}
	return p, func(ctx context.Context) (string, *Done, error) {
		var fail error
		for _, n := range names {
			if err := s.Docker.SetRestartPolicy(ctx, old[n].ID, old[n].Policy); err != nil {
				fail = errors.Join(fail, fmt.Errorf("%s: %w", n, err))
			}
		}
		return "Zurückgenommen: " + d.Title + ".", nil, fail
	}, nil
}

// ---------- Rechte ----------

type rightsUndo struct {
	Top   string   `json:"ordner"`
	Files []locked `json:"dateien"`
}

func (s *Service) planRights(ctx context.Context, project string) (Plan, doFunc, error) {
	if s.Projects == nil {
		return Plan{}, nil, ErrNotFound
	}
	dirs, err := s.Projects.Dirs(ctx)
	if err != nil {
		return Plan{}, nil, err
	}
	dir, ok := dirs[project]
	if !ok {
		return Plan{}, nil, ErrNotFound
	}
	top, files, secrets, err := s.lockedFiles(ctx, dir.Dir)
	if err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Rechte bei " + project + " richten", OK: "Richten"}
	if len(files) == 0 {
		p.Problem = "Alle Projektdateien sind inzwischen lesbar. Es gibt nichts zu tun."
		return p, nil, nil
	}
	p.What = shownFiles(files)
	p.seed = seedOf(top, files)
	p.Steps = []string{"HostDeck erlaubt bei diesen Dateien und Ordnern in " + top + " auch anderen das Lesen, so wie Git sie sonst anlegt. Am Inhalt ändert es nichts."}
	p.Effect = "Container dürfen die Dateien wieder lesen. Steckt eine davon in einem selbst gebauten Image, gilt das dort erst nach dem nächsten Aktualisieren des Projekts."
	p.Back = backButton
	if secrets > 0 {
		p.Notes = []string{fmt.Sprintf("%s nach einem Geheimnis aus und %s gesperrt.", many(secrets, "Eine Datei sieht", "%d Dateien sehen"), many(secrets, "bleibt", "bleiben"))}
	}
	return p, func(context.Context) (string, *Done, error) {
		done, err := setModes(top, files, false)
		var d *Done
		if len(done) > 0 {
			d = undoOf(RuleRights, "Rechte bei "+project, rightsUndo{top, done})
		}
		if err != nil {
			return "", d, fmt.Errorf("nicht alles ging: %s", clip(err.Error(), 300))
		}
		return "Die Projektdateien von " + project + " sind wieder lesbar.", d, nil
	}, nil
}

func (s *Service) undoRights(d Done) (Plan, doFunc, error) {
	var u rightsUndo
	if err := json.Unmarshal(d.Data, &u); err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Zurücknehmen: " + d.Title, OK: "Zurücknehmen", What: shownFiles(u.Files), seed: seedOf(u.Top, u.Files),
		Steps:  []string{"HostDeck gibt diesen Dateien und Ordnern in " + u.Top + " die Rechte von vorher. Was sich seitdem geändert hat, lässt es."},
		Effect: "Nur der Besitzer darf sie dann noch lesen."}
	return p, func(context.Context) (string, *Done, error) {
		done, err := setModes(u.Top, u.Files, true)
		if len(done) == 0 && err != nil {
			return "", nil, fmt.Errorf("das ging nicht: %s", clip(err.Error(), 300))
		}
		return fmt.Sprintf("Zurückgenommen: %s (%d von %d).", d.Title, len(done), len(u.Files)), nil, nil
	}, nil
}

func shownFiles(files []locked) []string {
	const max = 30
	var out []string
	for i, f := range files {
		if i == max {
			out = append(out, fmt.Sprintf("und %d weitere", len(files)-max))
			break
		}
		out = append(out, f.Path)
	}
	return out
}

func seedOf(top string, files []locked) string {
	b, _ := json.Marshal(files)
	return top + "\n" + string(b)
}

// ---------- Paketquelle ----------

const offSuffix = ".disabled" // diese Endung übergeht apt ohne Meldung

func (s *Service) planApt(ctx context.Context, base string) (Plan, doFunc, error) {
	p := Plan{Title: "Paketquelle " + base + " abschalten", OK: "Abschalten"}
	files, unsure, err := s.deadApt(ctx)
	if err != nil {
		return Plan{}, nil, err
	}
	path := ""
	for _, f := range files {
		if filepath.Base(f.path) == base && f.all && !f.system() {
			path = f.path
		}
	}
	if slices.Contains(unsure, base) {
		p.Problem = "Die Quelle antwortet gerade nicht. Ob es sie noch gibt, weiß HostDeck erst mit einer Antwort."
		return p, nil, nil
	}
	if path == "" {
		p.Problem = "Die Quelle geht inzwischen oder ist schon weg. Es gibt nichts zu tun."
		return p, nil, nil
	}
	off := path + offSuffix
	if _, err := os.Lstat(off); err == nil {
		p.Problem = off + " gibt es schon. HostDeck überschreibt nichts; räum die Datei erst weg."
		return p, nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Plan{}, nil, err
	}
	p.seed = string(b)
	p.Steps = []string{"HostDeck benennt " + path + " in " + filepath.Base(off) + " um. apt übergeht die Datei dann."}
	p.Effect = "„apt update“ läuft ohne diesen Fehler. Was aus der Quelle installiert ist, bleibt, bekommt von dort aber keine Updates; das ist auch jetzt schon so."
	p.Back = backButton
	return p, func(context.Context) (string, *Done, error) {
		if err := os.Rename(path, off); err != nil {
			return "", nil, err
		}
		return "Die Paketquelle " + base + " ist abgeschaltet.", undoOf(RuleApt, "Paketquelle "+base+" abgeschaltet", path), nil
	}, nil
}

func (s *Service) undoApt(d Done) (Plan, doFunc, error) {
	var path string
	if err := json.Unmarshal(d.Data, &path); err != nil {
		return Plan{}, nil, err
	}
	p := Plan{Title: "Zurücknehmen: " + d.Title, OK: "Zurücknehmen",
		Steps:  []string{"HostDeck benennt " + filepath.Base(path) + offSuffix + " wieder in " + filepath.Base(path) + " um."},
		Effect: "apt fragt die Quelle wieder ab."}
	if _, err := os.Lstat(path); err == nil {
		p.Problem = path + " gibt es inzwischen wieder. HostDeck überschreibt nichts."
		return p, nil, nil
	}
	if _, err := os.Lstat(path + offSuffix); err != nil {
		p.Problem = path + offSuffix + " gibt es nicht mehr. Es gibt nichts zurückzunehmen."
		return p, nil, nil
	}
	return p, func(context.Context) (string, *Done, error) {
		if err := os.Rename(path+offSuffix, path); err != nil {
			return "", nil, err
		}
		return "Zurückgenommen: " + d.Title + ".", nil, nil
	}, nil
}

func many(n int, one, more string) string {
	if n == 1 {
		return one
	}
	if strings.Contains(more, "%d") {
		return fmt.Sprintf(more, n)
	}
	return more
}

func orErr(s string, err error) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return err.Error()
}
