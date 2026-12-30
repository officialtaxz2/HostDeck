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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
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

func (s *Service) checkBoot(ctx context.Context) ([]Finding, string, error) {
	if s.Run == nil {
		return nil, "hier gibt es kein systemd", nil
	}
	var out []Finding
	for _, u := range bootUnits {
		if s.startsNot(ctx, u.unit) {
			out = append(out, Finding{Key: RuleBoot + ":" + u.unit, Subject: u.name,
				Title: u.name + " startet nicht mit dem Server",
				Text:  u.name + " läuft, ist aber nicht für den Start des Servers eingeschaltet. " + u.text,
				Fix:   "Einschalten …"})
		}
	}
	return out, "", ctx.Err()
}

// ---------- Paketquellen ----------

func (s *Service) aptDir() string {
	if s.AptDir != "" {
		return s.AptDir
	}
	return "/etc/apt/sources.list.d"
}

// aptSource ist eine eingeschaltete Quelle: Adresse und Ausgabe (suite).
type aptSource struct{ uri, suite string }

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
	add := func(uri, suite string) {
		u, err := url.Parse(uri)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || suite == "" || strings.Contains(uri+suite, "$(") {
			out = append(out, aptSource{})
			return
		}
		out = append(out, aptSource{uri, suite})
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
			if strings.HasPrefix(rest, "[") {
				_, rest, _ = strings.Cut(rest, "]")
			}
			f := strings.Fields(rest)
			if len(f) < 2 {
				out = append(out, aptSource{})
				continue
			}
			add(f[0], f[1])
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
					add(u, x)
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

func (s *Service) deadApt(ctx context.Context) ([]aptFile, error) {
	ents, err := os.ReadDir(s.aptDir())
	if err != nil {
		return nil, err
	}
	var files []aptFile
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
	var out []aptFile
	any := false
	for i, f := range files {
		any = any || asked[i]
		if len(f.dead) > 0 {
			out = append(out, f)
		}
	}
	if err := errors.Join(errs...); err != nil && !any {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, ctx.Err()
}

func (s *Service) checkApt(ctx context.Context) ([]Finding, string, error) {
	if _, err := os.Stat(s.aptDir()); err != nil {
		return nil, "dieser Server nutzt kein apt", nil
	}
	files, err := s.deadApt(ctx)
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, f := range files {
		base := filepath.Base(f.path)
		x := Finding{Key: RuleApt + ":" + base, Subject: base,
			Title: "Die Paketquelle " + base + " gibt es nicht",
			Text: fmt.Sprintf("%s bietet nichts für „%s“ an. Jedes „apt update“ endet deshalb mit einem Fehler, und Updates für den Server können ausbleiben.",
				host(f.dead[0].uri), strings.Trim(f.dead[0].suite, "/"))}
		if f.all {
			x.Fix = "Quelle abschalten …"
		} else {
			x.Steps = []Step{{Text: "In der Datei stehen auch Quellen, die gehen. Setz vor die Zeile mit „" + f.dead[0].suite + "“ ein #.", Cmd: "sudo nano " + quote(f.path)}}
		}
		out = append(out, x)
	}
	return out, "", nil
}

func host(uri string) string {
	if u, err := url.Parse(uri); err == nil {
		return u.Host
	}
	return uri
}
