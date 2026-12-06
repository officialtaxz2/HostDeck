package verschieben

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/officialtaxz2/hostdeck/internal/inventory"
	"github.com/officialtaxz2/hostdeck/internal/manifest"
)

// Ende ist der Inhalt des Ende-Rahmens: was das Ziel außer den Daten
// braucht.
type Ende struct {
	Run      string   `json:"lauf"`
	Host     string   `json:"rechner"`
	Arch     string   `json:"arch"`
	Projects []string `json:"projekte"`
	// Auswahl ist der Teil von manifest.yaml mit den umziehenden Projekten
	// (deine Entscheidungen); das Ziel übernimmt ihn in seine Auswahl.
	Auswahl string `json:"auswahl,omitempty"`
	// Sites sind die Caddy-Dateien der Domains der Projekte.
	Sites []SiteFile `json:"seiten,omitempty"`
	// Certs sind Zertifikat, Schlüssel und Angaben von Caddy je Domain.
	Certs []CertFile `json:"zertifikate,omitempty"`
	// Ports öffnen die Projekte nach außen; das Ziel öffnet sie, falls
	// HostDeck sie dort geschlossen hält, und prüft, ob sie lauschen.
	Ports []Port `json:"ports,omitempty"`
}

// SiteFile ist die Datei einer Domain in sites/.
type SiteFile struct {
	Hosts []string `json:"domains"`
	Name  string   `json:"datei"` // nur der Dateiname
	Text  string   `json:"text"`
}

// CertFile ist eine Datei aus dem Datenordner von Caddy, relativ dazu
// (certificates/<Aussteller>/<Domain>/<Domain>.crt|.key|.json).
type CertFile struct {
	Rel  string `json:"pfad"`
	Data []byte `json:"daten"`
}

// CertRel prüft den Pfad einer Zertifikatsdatei für host.
func CertRel(rel, host string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) != 4 || parts[0] != "certificates" || parts[2] != host || strings.Contains(rel, "..") {
		return false
	}
	if parts[1] == "" || strings.ContainsAny(parts[1], "\\\x00") || strings.HasPrefix(parts[1], ".") {
		return false
	}
	switch parts[3] {
	case host + ".crt", host + ".key", host + ".json":
		return true
	}
	return false
}

// SiteName prüft den Dateinamen einer Seite: nur name.caddy ohne Ordner.
func SiteName(n string) bool {
	return strings.HasSuffix(n, ".caddy") && n == path.Base(n) && !strings.HasPrefix(n, ".") && !strings.ContainsAny(n, "/\\\x00") && len(n) <= 255
}

// Manifest baut die Auswahl für die umziehenden Projekte. Alles kommt mit
// und wird bei gestopptem Projekt kopiert; Datenbanken zusätzlich als Dump
// (der Zähler der Zeilen prüft sie auf dem Ziel), alle Images per docker
// save, damit das Ziel nichts aus einer Registry laden muss. Was du in
// deiner Auswahl bewusst auslässt (skip, rebuild), bleibt draußen.
// problems nennt, was nicht geht.
func Manifest(inv *inventory.Inventory, user *manifest.Manifest, names []string) (*manifest.Manifest, []string) {
	prop := manifest.Propose(inv)
	m := &manifest.Manifest{Version: manifest.Version, Source: manifest.Source{Hostname: inv.Host.Hostname, OS: inv.Host.OS},
		Projects: map[string]*manifest.Project{}}
	var problems []string
	for _, name := range names {
		pr := prop.Projects[name]
		if pr == nil {
			problems = append(problems, name+": Dieses Projekt gibt es hier nicht (nur Compose-Projekte lassen sich verschieben).")
			continue
		}
		var mine *manifest.Project
		if user != nil {
			mine = user.Projects[name]
		}
		out := &manifest.Project{Decision: "take", Path: pr.Path, Domains: pr.Domains, Managed: pr.Managed,
			Services: map[string]*manifest.Service{}, Data: map[string]*manifest.Data{}}
		for svc := range pr.Services {
			out.Services[svc] = &manifest.Service{Image: "image-save"}
		}
		for key, d := range pr.Data {
			strat, engine, reason := d.Strategy, d.Engine, d.Reason
			if mine != nil && mine.Data[key] != nil {
				if u := mine.Data[key]; u.Strategy != "" && u.Strategy != "open" {
					strat, reason = u.Strategy, u.Reason
					if u.Engine != "" {
						engine = u.Engine
					}
				}
			}
			switch strat {
			case "skip", "rebuild":
				if strings.TrimSpace(reason) == "" {
					reason = "wie in deiner Auswahl"
				}
				out.Data[key] = &manifest.Data{Strategy: "skip", Reason: reason + " (beim Verschieben ausgelassen)"}
				continue
			case "dump":
				if !dumpEngine(engine) {
					strat, engine = "stop-copy", ""
				}
			default:
				strat, engine = "stop-copy", ""
			}
			out.Data[key] = &manifest.Data{Strategy: strat, Engine: engine}
		}
		if len(out.Services) == 0 {
			out.Services = nil
		}
		if len(out.Data) == 0 {
			out.Data = nil
		}
		m.Projects[name] = out
	}
	if err := m.Validate(); err != nil {
		problems = append(problems, err.Error())
	}
	return m, problems
}

func dumpEngine(e string) bool {
	switch e {
	case "postgres", "mysql", "mariadb", "mongo":
		return true
	}
	return false
}

// Related nennt Projekte, die mit den gewählten zusammenhängen: gemeinsame
// Netze (nicht die eigenen von Compose), gemeinsam genutzte Volumes oder
// Ordner. Schlüssel: Projektname, Wert: Gründe.
func Related(inv *inventory.Inventory, names []string) map[string][]string {
	chosen := map[string]bool{}
	for _, n := range names {
		chosen["project:"+n] = true
	}
	out := map[string][]string{}
	add := func(proj, why string) {
		if proj == "" || chosen[proj] {
			return
		}
		n := strings.TrimPrefix(proj, "project:")
		for _, w := range out[n] {
			if w == why {
				return
			}
		}
		out[n] = append(out[n], why)
	}
	builtin := map[string]bool{}
	for _, n := range inv.Networks {
		if n.Builtin {
			builtin[n.Name] = true
		}
	}
	netsOf := map[string][]string{} // Netz → Projekte
	for _, c := range inv.Containers {
		if c.Project == "" {
			continue
		}
		for _, n := range c.Networks {
			if !builtin[n] {
				netsOf[n] = appendOnce(netsOf[n], c.Project)
			}
		}
	}
	for n, projs := range netsOf {
		if !anyChosen(projs, chosen) {
			continue
		}
		for _, p := range projs {
			add(p, "gemeinsames Netz "+n)
		}
	}
	for _, v := range inv.Volumes {
		var projs []string
		for _, ck := range v.UsedBy {
			if c := inv.Container(ck); c != nil && c.Project != "" {
				projs = appendOnce(projs, c.Project)
			}
		}
		if anyChosen(projs, chosen) {
			for _, p := range projs {
				add(p, "gemeinsames Volume "+v.Name)
			}
		}
	}
	for _, p := range inv.Paths {
		var projs []string
		for _, mr := range p.Mounts {
			if c := inv.Container(mr.Container); c != nil && c.Project != "" {
				projs = appendOnce(projs, c.Project)
			}
		}
		if anyChosen(projs, chosen) {
			for _, pr := range projs {
				add(pr, "gemeinsamer Ordner "+p.Path)
			}
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

func appendOnce(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}

func anyChosen(projs []string, chosen map[string]bool) bool {
	if len(projs) < 2 {
		return false
	}
	for _, p := range projs {
		if chosen[p] {
			return true
		}
	}
	return false
}

// Project ist, was die Quelle über ein Projekt zum Verschieben sagt.
type Project struct {
	Name       string   `json:"name"`
	Dir        string   `json:"ordner,omitempty"`
	Containers []string `json:"container"`
	Running    int      `json:"laufen"`
	Volumes    []string `json:"volumes,omitempty"`
	Networks   []string `json:"netze,omitempty"` // Netze außer denen von Compose
	Ports      []Port   `json:"ports,omitempty"`
	DBs        []string `json:"datenbanken,omitempty"`
	Domains    []string `json:"domains,omitempty"`
	Outside    []string `json:"ordner_aussen,omitempty"` // Ordner außerhalb des Projektordners
	Size       int64    `json:"groesse"`                 // Daten, Ordner und Images, -1 unbekannt
	Images     int64    `json:"images"`                  // Teil von Size
	Notes      []string `json:"hinweise,omitempty"`
	Problems   []string `json:"probleme,omitempty"`
}

// Port ist ein Port, den das Projekt nach außen öffnet.
type Port struct {
	Proto string `json:"proto"`
	Port  int    `json:"port"`
	IP    string `json:"ip,omitempty"`
}

// Key ist der Schlüssel wie auf der Seite Sicherheit, etwa tcp/25565.
func (p Port) Key() string { return fmt.Sprintf("%s/%d", p.Proto, p.Port) }

// Describe beschreibt ein Projekt aus dem Inventar.
func Describe(inv *inventory.Inventory, name string) Project {
	out := Project{Name: name, Size: 0}
	ip := inv.Project("project:" + name)
	if ip == nil {
		out.Problems = append(out.Problems, "Ein Compose-Projekt „"+name+"“ gibt es hier nicht. Verschieben geht nur mit Compose-Projekten.")
		return out
	}
	out.Dir = ip.Path
	out.Domains = append([]string(nil), ip.Domains...)
	if !ip.DirExists {
		out.Problems = append(out.Problems, "Der Projektordner "+ip.WorkingDir+" fehlt; ohne ihn lässt sich das Projekt drüben nicht starten.")
	}
	if len(ip.Managed) > 0 {
		out.Problems = append(out.Problems, name+" ist ein Panel mit verwalteten Spielservern. Ein Panel zieht als Ganzes mit Wings und allen Servern um (Panel umziehen); das geht hier nicht.")
	}
	known := func(size int64) {
		if size < 0 || out.Size < 0 {
			out.Size = -1
			return
		}
		out.Size += size
	}
	seenPort := map[string]bool{}
	seenImg := map[string]bool{}
	compose := map[string]bool{}
	for _, n := range inv.Networks {
		if n.Project == ip.Key {
			compose[n.Name] = true
		}
	}
	for _, ck := range ip.Containers {
		c := inv.Container(ck)
		if c == nil {
			continue
		}
		out.Containers = append(out.Containers, c.Name)
		if c.Running {
			out.Running++
		}
		if c.DB != nil {
			out.DBs = append(out.DBs, c.Name+" ("+c.DB.Engine+")")
		}
		if c.HostNetwork {
			out.Notes = append(out.Notes, c.Name+" nutzt das Netz des Servers direkt (network_mode: host); seine Ports kennt HostDeck nicht genau.")
		}
		if c.DockerSocket {
			out.Notes = append(out.Notes, c.Name+" hat Zugriff auf Docker; drüben sieht er die Container des neuen Servers.")
		}
		for _, p := range c.Ports {
			if p.HostPort == 0 {
				continue
			}
			pp := Port{Proto: strings.ToLower(p.Proto), Port: p.HostPort, IP: p.HostIP}
			if pp.Proto == "" {
				pp.Proto = "tcp"
			}
			if !seenPort[pp.Key()] {
				seenPort[pp.Key()] = true
				out.Ports = append(out.Ports, pp)
			}
		}
		for _, n := range c.Networks {
			if !compose[n] && n != "bridge" && n != "host" && n != "none" && n != "default" {
				out.Networks = appendOnce(out.Networks, n)
			}
		}
		if c.ImageID != "" && !seenImg[c.ImageID] {
			seenImg[c.ImageID] = true
			if img := inv.Image(c.ImageID); img != nil && img.Size > 0 {
				out.Images += img.Size
				known(img.Size)
			} else {
				known(-1)
			}
		}
	}
	for _, v := range inv.Volumes {
		if v.Project == ip.Key && !v.Orphan {
			out.Volumes = append(out.Volumes, v.Name)
			known(v.Size)
		}
	}
	if ip.Path != "" {
		if p := inv.Path("path:" + ip.Path); p != nil {
			known(p.Size)
		}
	}
	for _, p := range inv.Paths {
		if p.Owner != ip.Key || p.CoveredBy != "" || p.Kind == inventory.KindProject {
			continue
		}
		if ip.Path != "" && (p.Path == ip.Path || strings.HasPrefix(p.Path, strings.TrimSuffix(ip.Path, "/")+"/")) {
			continue
		}
		out.Outside = append(out.Outside, p.Path)
		known(p.Size)
	}
	sort.Slice(out.Ports, func(a, b int) bool { return out.Ports[a].Key() < out.Ports[b].Key() })
	sort.Strings(out.Volumes)
	sort.Strings(out.Outside)
	if len(out.Networks) > 0 {
		out.Notes = append(out.Notes, "Nutzt die Netze "+strings.Join(out.Networks, ", ")+"; HostDeck legt sie drüben an. Andere Projekte in diesen Netzen bleiben hier und sind von drüben nicht erreichbar.")
	}
	if len(out.Outside) > 0 {
		out.Notes = append(out.Notes, "Ordner außerhalb des Projektordners kommen mit und liegen drüben am selben Ort: "+strings.Join(out.Outside, ", ")+".")
	}
	return out
}
