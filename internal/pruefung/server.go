package pruefung

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/hinweise"
)

// ---------- Start mit dem Server ----------

// bootUnit ist ein Dienst, der mit dem Server starten muss.
type bootUnit struct{ unit, name, text string }

var bootUnits = []bootUnit{
	{caddy.Unit, "Caddy", "Nach einem Neustart des Servers wäre keine Domain mehr erreichbar."},
	{"docker.service", "Docker", "Nach einem Neustart des Servers blieben alle Container aus."},
}

func (s *Service) enabled(ctx context.Context, unit string) string {
	// Bei „disabled“ endet is-enabled mit Code 1; die Antwort steht trotzdem da.
	out, _ := s.Run(ctx, "systemctl", "is-enabled", unit)
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(first)
}

// startsNot sagt, ob ein laufender Dienst nicht mit dem Server startet.
func (s *Service) startsNot(ctx context.Context, unit string) bool {
	if s.enabled(ctx, unit) != "disabled" {
		return false
	}
	if unit == "docker.service" && s.enabled(ctx, "docker.socket") == "enabled" {
		return false // startet beim ersten Zugriff
	}
	out, _ := s.Run(ctx, "systemctl", "is-active", unit)
	return strings.TrimSpace(string(out)) == "active"
}

func (s *Service) checkBoot(ctx context.Context) (verdict, error) {
	if s.Run == nil {
		return skipped("hier gibt es kein systemd")
	}
	var v verdict
	for _, u := range bootUnits {
		if s.enabled(ctx, u.unit) != "enabled" {
			v.idle = append(v.idle, RuleBoot+":"+u.unit) // etwa gerade gestoppt
		}
		if s.startsNot(ctx, u.unit) {
			v.out = append(v.out, Finding{Key: RuleBoot + ":" + u.unit, Subject: u.name,
				Title: u.name + " startet nicht mit dem Server",
				Text:  u.name + " läuft, ist aber nicht für den Start des Servers eingeschaltet. " + u.text,
				Fix:   "Einschalten …"})
		}
	}
	return v, ctx.Err()
}

// ---------- Paketquellen ----------

func (s *Service) aptDir() string {
	if s.AptDir != "" {
		return s.AptDir
	}
	return "/etc/apt/sources.list.d"
}

// aptSource ist eine eingeschaltete Quelle: Adresse und Ausgabe (suite).
type aptSource struct {
	uri, suite string
	system     bool // gehört zu Debian oder Ubuntu selbst
	maybe      bool // sieht so aus, ist aber nicht sicher: dann auch kein Knopf
}

var (
	systemHost = regexp.MustCompile(`(?i)(^|\.)(ubuntu\.com|debian\.org)$`)
	systemKey  = regexp.MustCompile(`(ubuntu|debian)-archive-`)
	systemComp = regexp.MustCompile(`(^|\s)main\s(.*\s)?(universe|multiverse|restricted|contrib|non-free|non-free-firmware)(\s|$)`)
	systemPath = regexp.MustCompile(`(^|/)(ubuntu|ubuntu-ports|debian|debian-security)(/|$)`)
)

// ofSystem erkennt die Quellen von Debian und Ubuntu selbst, auch auf dem
// Spiegel eines Hosters. Sie abzuschalten nähme dem Server alle Updates.
func (a *aptSource) ofSystem(file, key, comps string) {
	u, err := url.Parse(a.uri)
	if err != nil {
		return
	}
	base := filepath.Base(file)
	path, comp := systemPath.MatchString(u.Path), systemComp.MatchString(comps)
	a.system = base == "ubuntu.sources" || base == "debian.sources" || systemHost.MatchString(u.Hostname()) || systemKey.MatchString(key) || path && comp
	a.maybe = !a.system && (base == "sources.list" || comp || path && key == "")
}

// release sind die Dateien, von denen es eine geben muss.
func (a aptSource) release() []string {
	base := strings.TrimSuffix(a.uri, "/") + "/dists/" + strings.Trim(a.suite, "/") + "/"
	if strings.HasSuffix(a.suite, "/") {
		// Flache Quelle: „./“ oder ein Pfad statt einer Ausgabe.
		base = strings.TrimSuffix(a.uri, "/") + "/" + strings.TrimPrefix(strings.TrimPrefix(a.suite, "/"), "./")
	}
	return []string{base + "InRelease", base + "Release", base + "Release.gpg"}
}

// aptSources liest eine .list- oder .sources-Datei. Was HostDeck nicht
// sicher lesen oder nicht per HTTP fragen kann, steht als leere Quelle darin.
func aptSources(name string, b []byte) []aptSource {
	var out []aptSource
	add := func(uri, suite, key, comps string) {
		u, err := url.Parse(uri)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || suite == "" || strings.Contains(uri+suite, "$(") {
			out = append(out, aptSource{})
			return
		}
		a := aptSource{uri: uri, suite: suite}
		a.ofSystem(name, key, comps)
		out = append(out, a)
	}
	if strings.HasSuffix(name, ".list") {
		for _, l := range strings.Split(string(b), "\n") {
			l, _, _ = strings.Cut(l, "#")
			l = strings.TrimSpace(l)
			typ, rest, _ := strings.Cut(l, " ")
			if typ != "deb" && typ != "deb-src" {
				continue
			}
			rest = strings.TrimSpace(rest)
			key := ""
			if strings.HasPrefix(rest, "[") {
				opts, after, _ := strings.Cut(rest[1:], "]")
				rest = after
				for _, o := range strings.Fields(opts) {
					if v, ok := strings.CutPrefix(strings.ToLower(o), "signed-by="); ok {
						key = v
					}
				}
			}
			f := strings.Fields(rest)
			if len(f) < 2 {
				out = append(out, aptSource{})
				continue
			}
			add(f[0], f[1], key, strings.Join(f[2:], " "))
		}
		return out
	}
	// deb822: Absätze aus „Feld: Wert“, Folgezeilen eingerückt.
	stanza := map[string]string{}
	field := ""
	flush := func() {
		if stanza["uris"] != "" && !strings.EqualFold(stanza["enabled"], "no") && !strings.EqualFold(stanza["enabled"], "false") {
			suites := strings.Fields(stanza["suites"])
			for _, u := range strings.Fields(stanza["uris"]) {
				if len(suites) == 0 {
					out = append(out, aptSource{})
				}
				for _, x := range suites {
					add(u, x, stanza["signed-by"], stanza["components"])
				}
			}
		}
		stanza, field = map[string]string{}, ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "#"):
		case strings.TrimSpace(l) == "":
			flush()
		case l[0] == ' ' || l[0] == '\t':
			if field != "" {
				stanza[field] += " " + strings.TrimSpace(l)
			}
		default:
			k, v, ok := strings.Cut(l, ":")
			if !ok {
				continue
			}
			field = strings.ToLower(strings.TrimSpace(k))
			stanza[field] = strings.TrimSpace(v)
		}
	}
	flush()
	return out
}

// gone fragt, ob es die Quelle nicht mehr gibt: Alle ihre Dateien antworten
// mit 404. Ein anderer Fehler heißt: unbekannt, also nein.
func (s *Service) gone(ctx context.Context, a aptSource) (bool, error) {
	if a.uri == "" {
		return false, nil
	}
	cl := s.HTTP
	if cl == nil {
		cl = &http.Client{Timeout: 15 * time.Second}
	}
	for _, u := range a.release() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return false, err
		}
		resp, err := cl.Do(req)
		if err != nil {
			return false, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		resp.Body.Close()
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return false, fmt.Errorf("%s antwortet mit Status %d", req.URL.Host, resp.StatusCode)
		}
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusGone {
			return false, nil
		}
	}
	return true, nil
}

// aptFile ist eine Datei mit Quellen, die es nicht mehr gibt.
type aptFile struct {
	path string
	dead []aptSource
	all  bool // jede Quelle der Datei ist weg
}

// system: Eine der toten Quellen gehört zu Debian oder Ubuntu selbst, oder
// es sieht so aus. Dafür gibt es nie einen Knopf.
func (f aptFile) system() bool {
	return slices.ContainsFunc(f.dead, func(a aptSource) bool { return a.system || a.maybe })
}

// deadApt sucht Dateien mit Quellen, die es nicht mehr gibt. unsure sind
// die, für die eine Antwort ausblieb.
func (s *Service) deadApt(ctx context.Context) (out []aptFile, unsure []string, err error) {
	ents, err := os.ReadDir(s.aptDir())
	if err != nil {
		return nil, nil, err
	}
	files := []aptFile{}
	if main := filepath.Join(filepath.Dir(s.aptDir()), "sources.list"); isFile(main) {
		files = append(files, aptFile{path: main})
	}
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || (!strings.HasSuffix(n, ".list") && !strings.HasSuffix(n, ".sources")) {
			continue
		}
		files = append(files, aptFile{path: filepath.Join(s.aptDir(), n)})
	}
	errs := make([]error, len(files))
	asked := make([]bool, len(files))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			f := &files[i]
			b, err := os.ReadFile(f.path)
			if err != nil {
				errs[i] = err
				return
			}
			src := aptSources(f.path, b)
			for _, a := range src {
				dead, err := s.gone(ctx, a)
				if err != nil {
					errs[i] = err
				} else if a.uri != "" {
					asked[i] = true
				}
				if dead {
					f.dead = append(f.dead, a)
				}
			}
			f.all = len(f.dead) == len(src)
		}()
	}
	wg.Wait()
	any := false
	for i, f := range files {
		any = any || asked[i]
		if errs[i] != nil {
			unsure = append(unsure, filepath.Base(f.path))
		} else if len(f.dead) > 0 {
			out = append(out, f)
		}
	}
	if err := errors.Join(errs...); err != nil && !any {
		return nil, nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, unsure, ctx.Err()
}

func isFile(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// release liest den Namen der Ausgabe, mit der dieser Server läuft, etwa
// trixie; leer: unbekannt.
func (s *Service) release() string {
	p := s.OSRelease
	if p == "" {
		p = "/etc/os-release"
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "VERSION_CODENAME="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

func (s *Service) checkApt(ctx context.Context) (verdict, error) {
	if _, err := os.Stat(s.aptDir()); err != nil {
		return skipped("dieser Server nutzt kein apt")
	}
	files, unsure, err := s.deadApt(ctx)
	if err != nil {
		return verdict{}, err
	}
	v := verdict{unsure: keysOf(RuleApt, unsure)}
	if len(unsure) > 0 {
		v.part = "keine Antwort für " + list(unsure, 4)
	}
	own := s.release()
	for _, f := range files {
		base := filepath.Base(f.path)
		x := Finding{Key: RuleApt + ":" + base, Subject: base}
		if a := endOfLife(f.dead, own); a != nil {
			x.Level = hinweise.Err
			x.Title = "Dieser Server bekommt keine Updates mehr"
			x.Text = fmt.Sprintf("%s bietet die Ausgabe „%s“, mit der dieser Server läuft, nicht mehr an (Quelle in %s). ", host(a.uri), own, base)
			if u, err := url.Parse(a.uri); err == nil && systemHost.MatchString(u.Hostname()) {
				x.Text += "Sie ist ausgelaufen: Sicherheitslücken im System bleiben offen."
			} else {
				x.Text += "Meist ist sie ausgelaufen, und Sicherheitslücken im System bleiben offen."
			}
			x.Steps = []Step{
				{Text: "Nicht die Quelle abschalten: Das nimmt nur die Fehlermeldung weg."},
				{Text: "Das System auf eine neuere Ausgabe von Debian oder Ubuntu bringen, oder mit HostDeck auf einen neuen Server umziehen. Vorher ein Backup machen."},
			}
			x.Link, x.Go = "#/umzug", "Zum Umzug"
			v.out = append(v.out, x)
			continue
		}
		x.Title = "Die Paketquelle " + base + " gibt es nicht"
		if !f.all || f.system() {
			x.Title = "Eine Paketquelle in " + base + " gibt es nicht"
		}
		x.Text = fmt.Sprintf("%s bietet nichts für „%s“ an. Jedes „apt update“ endet deshalb mit einem Fehler, und Updates für den Server können ausbleiben.",
			host(f.dead[0].uri), strings.Trim(f.dead[0].suite, "/"))
		if f.all && !f.system() {
			x.Fix = "Quelle abschalten …"
		} else {
			if f.dead[0].maybe && ownSuite(f.dead[0].suite, own) {
				x.Steps = append(x.Steps, Step{Text: "Ist das der Spiegel, von dem Debian oder Ubuntu selbst kommt? Dann ist diese Ausgabe ausgelaufen, und der Server braucht eine neuere. Die Quelle dann nicht abschalten."})
			}
			what := "Setz in der Datei vor die Zeile mit „" + f.dead[0].suite + "“ ein #."
			if strings.HasSuffix(base, ".sources") {
				what = "Nimm in der Datei bei „Suites:“ das Wort „" + f.dead[0].suite + "“ weg."
			}
			x.Steps = append(x.Steps, Step{Text: what + " Die übrigen Quellen darin lass stehen.", Cmd: "sudo nano " + quote(f.path)})
		}
		v.out = append(v.out, x)
	}
	return v, nil
}

// endOfLife sucht unter den toten Quellen eine von Debian oder Ubuntu, ohne
// die der Server keine Updates mehr bekommt: die Ausgabe selbst oder ihre
// Sicherheitsupdates.
func endOfLife(dead []aptSource, own string) *aptSource {
	for i, a := range dead {
		if a.system && ownSuite(a.suite, own) {
			return &dead[i]
		}
	}
	return nil
}

func ownSuite(suite, own string) bool {
	return own != "" && slices.Contains([]string{own, own + "-security", own + "-updates", own + "/updates"}, suite)
}

func host(uri string) string {
	if u, err := url.Parse(uri); err == nil {
		return u.Host
	}
	return uri
}
