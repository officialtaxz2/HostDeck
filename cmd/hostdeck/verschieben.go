package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/backup"
	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/betrieb"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/discover"
	"github.com/officialtaxz2/hostdeck/internal/dockerapi"
	"github.com/officialtaxz2/hostdeck/internal/domains"
	"github.com/officialtaxz2/hostdeck/internal/hostfs"
	"github.com/officialtaxz2/hostdeck/internal/inventory"
	"github.com/officialtaxz2/hostdeck/internal/manifest"
	"github.com/officialtaxz2/hostdeck/internal/ort"
	"github.com/officialtaxz2/hostdeck/internal/outdir"
	"github.com/officialtaxz2/hostdeck/internal/restic"
	"github.com/officialtaxz2/hostdeck/internal/restore"
	"github.com/officialtaxz2/hostdeck/internal/sicherheit"
	"github.com/officialtaxz2/hostdeck/internal/verschieben"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

// Projekt verschieben: was dieser Server als Quelle oder Ziel tut
// (dienst.Shifter). Jeder Umzug hat hier ein Arbeitsverzeichnis
// <Daten>/verschieben/<Kennung> mit dem Stand (quelle.json oder
// ziel.json), dem Wegwerf-Passwort, dem Repository (nur auf dem Ziel) und
// den Berichten. Abschließen löscht es.

// shiftDirName ist der Ordner der Umzüge unter dem Datenordner.
const shiftDirName = "verschieben"

// Stände der Quelle.
const (
	srcPacking  = "packt"       // Daten gehen gerade in den Strom
	srcHeld     = "angehalten"  // Projekte aus, noch unterbrochen vermerkt
	srcReleased = "losgelassen" // Ziel läuft; alte Fassung bleibt aus
	srcResumed  = "weiter"      // wieder gestartet (Abbruch oder Zurück)
)

// Stände des Ziels.
const (
	dstReceiving = "empfaengt"
	dstReceived  = "empfangen"
	dstUnpacked  = "ausgepackt"
	dstConfirmed = "bestaetigt"
	dstHalted    = "angehalten"
	dstDiscarded = "verworfen"
)

// shiftState ist der Stand eines Umzugs auf diesem Server.
type shiftState struct {
	ID       string   `json:"id"`
	Role     string   `json:"rolle"` // quelle, ziel
	Projects []string `json:"projekte"`
	Stage    string   `json:"stand"`
	Changed  time.Time
	// Quelle
	Run        string             `json:"lauf,omitempty"`
	Containers []string           `json:"container,omitempty"` // Namen
	Held       []backup.StopEntry `json:"gestoppt,omitempty"`  // nach Loslassen: was wieder an muss
	Restart    map[string]string  `json:"neustart,omitempty"`  // Container-ID → Regel vorher
	Marked     []string           `json:"vermerkt,omitempty"`  // als „von dir gestoppt“ vermerkt
	Forward    bool               `json:"weiterleitung,omitempty"`
	Dirs       []string           `json:"ordner,omitempty"`
	Volumes    []string           `json:"volumes,omitempty"`
	Images     []string           `json:"images,omitempty"`
	// Beide: Quelle die Seiten wie vor dem Umzug, Ziel die angelegten.
	Sites []verschieben.SiteFile `json:"seiten,omitempty"`
	// Ziel
	Certs  []string `json:"zertifikate,omitempty"` // angelegte Dateien
	Opened []string `json:"geoeffnet,omitempty"`   // geöffnete Ports
	Merged []string `json:"auswahl,omitempty"`     // in die Auswahl übernommen
	// Ziel, angehalten: Halted sind die Container, die liefen; Lapsed: weil
	// sich der Hauptserver nicht mehr meldete (Confirm startet sie wieder).
	Halted []string `json:"angehaltene,omitempty"`
	Lapsed bool     `json:"abgelaufen,omitempty"`
	// Beide: Spielserver der Panels (Namen ihrer Container). Ihre Container
	// gehören zur Fassung: Abschließen und Verwerfen entfernen sie mit.
	Managed []string `json:"spielserver,omitempty"`
}

// projectShifter setzt dienst.Shifter mit Docker, restic und Caddy um.
type projectShifter struct {
	Data, Result, Socket string
	Domains              *domains.Service
	Security             *sicherheit.Service
	Containers           *betrieb.Service
	// Discover erfasst den Server frisch, ohne Größen; nil: hostdeck
	// discover hier (Tests setzen ein festes Inventar).
	Discover func(context.Context) (*inventory.Inventory, error)

	mu sync.Mutex
}

// discover erfasst den Server frisch, ohne Größen: Messen dauert Minuten.
func (s *projectShifter) discover(ctx context.Context) (*inventory.Inventory, error) {
	if s.Discover != nil {
		return s.Discover(ctx)
	}
	deps := discover.Deps{Docker: dockerapi.New(s.Socket), FS: hostfs.New("/"), Git: discover.ExecGit{}, Caddy: discover.ExecCaddy{}}
	return discover.Run(ctx, deps, discover.Options{ToolVersion: "HostDeck " + version, NoSizes: true, Euid: os.Geteuid(), Log: io.Discard})
}

func (s *projectShifter) dir(id string) string { return filepath.Join(s.Data, shiftDirName, id) }

func (s *projectShifter) stateFile(id, role string) string {
	return filepath.Join(s.dir(id), role+".json")
}

// load liest den Stand; nil ohne Fehler: Den Umzug kennt dieser Server
// (in dieser Rolle) nicht.
func (s *projectShifter) load(id, role string) (*shiftState, error) {
	b, err := os.ReadFile(s.stateFile(id, role))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st shiftState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s: %v", s.stateFile(id, role), err)
	}
	return &st, nil
}

func (s *projectShifter) save(st *shiftState) error {
	st.Changed = time.Now().UTC()
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir(st.ID), 0o700); err != nil {
		return err
	}
	return outdir.WritePrivate(s.stateFile(st.ID, st.Role), append(b, '\n'))
}

func (s *projectShifter) stoppedFile() string { return filepath.Join(s.Data, ort.StoppedFile) }

func ipStrings(ips []net.IP) []string {
	var v4, v6 []string
	for _, ip := range ips {
		if ip.To4() != nil {
			v4 = append(v4, ip.String())
		} else {
			v6 = append(v6, ip.String())
		}
	}
	return append(v4, v6...)
}

func (s *projectShifter) userManifest() *manifest.Manifest {
	b, err := os.ReadFile(filepath.Join(s.Result, web.ManifestFile))
	if err != nil {
		return nil
	}
	m, err := manifest.Parse(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	return m
}

// ---------- Vorschau ----------

func (s *projectShifter) SourceCheck(ctx context.Context, projects []string) (dienst.ShiftSource, error) {
	inv := loadInventory(s.Result)
	if inv == nil {
		return dienst.ShiftSource{}, errors.New("hier fehlt eine Bestandsaufnahme; bitte auf diesem Server einmal „Jetzt neu erfassen“")
	}
	host, _ := os.Hostname()
	res := dienst.ShiftSource{Host: host, Arch: runtime.GOARCH, IPs: ipStrings(hostIPs())}
	var snap *betrieb.Snapshot
	if s.Containers != nil {
		if x, err := s.Containers.States(ctx); err == nil {
			snap = &x
			liveManaged(inv, x)
		}
	}
	// Die Domains kommen aus einer frischen Erfassung, wie beim Packen: Kam
	// eine Domain nach der letzten Bestandsaufnahme dazu, sähe die Vorschau
	// sie sonst nicht und prüfte Caddy auf dem Ziel gar nicht; der Umzug
	// bräche dann erst beim Zurückspielen ab.
	fresh, err := s.discover(ctx)
	if err != nil {
		return dienst.ShiftSource{}, fmt.Errorf("Erfassen: %v", err)
	}
	var names, hosts []string
	for _, p := range projects {
		pr := verschieben.Describe(inv, p)
		pr.Domains = verschieben.Describe(fresh, p).Domains
		res.Projects = append(res.Projects, pr)
		names = append(names, pr.Containers...)
		hosts = append(hosts, pr.Domains...)
	}
	res.Related = verschieben.Related(inv, projects)
	for _, p := range projects {
		if f, _, err := commandStore(s.Data).Get(p); err == nil {
			if res.Commands == nil {
				res.Commands = map[string]string{}
			}
			res.Commands[p] = f.Aktualisieren.Befehl
		}
	}
	if _, problems := verschieben.Manifest(inv, s.userManifest(), projects); len(problems) > 0 {
		res.Problems = append(res.Problems, problems...)
	}
	if len(hosts) > 0 {
		res.Sites = map[string]string{}
		data := caddyDataDir()
		// Nach dem Umzug leitet Caddy hier die Domains weiter (Release,
		// PutSite). Das geht nur in einem geordneten Caddy, auch wenn die
		// Domain selbst schon eine eigene Datei hat; sonst bräche der Umzug
		// erst nach Kopieren und Starten ab und nähme alles zurück.
		unordered := s.Domains != nil && s.Domains.CaddyState(ctx) == "ungeordnet"
		if unordered {
			// Einmal für alle Domains, nicht je Domain derselbe Satz.
			res.Problems = append(res.Problems, "Caddy auf dem Server, von dem die Projekte kommen, ist noch nicht geordnet (andere Domains stehen noch im Caddyfile). Nach dem Umzug leitet Caddy dort "+strings.Join(hosts, ", ")+" weiter, und das geht erst in einem geordneten Caddy. Wähle diesen Server, öffne Domains und ordne Caddy einmal (mit Vorschau, keine Domain geht verloren); dann klappt der Umzug.")
		}
		for _, h := range hosts {
			why := ""
			if s.Domains == nil {
				why = "Caddy läuft hier nicht als Dienst."
			} else if _, _, _, w, err := s.Domains.SiteOf(ctx, h); err != nil {
				why = "Caddy: " + err.Error()
			} else {
				why = w
			}
			res.Sites[h] = why
			if why == "" && !unordered && len(certFiles(data, h)) == 0 {
				res.Notes = append(res.Notes, h+": Ein Zertifikat von Caddy fand HostDeck hier nicht. Drüben holt Caddy eins, sobald der DNS-Eintrag umgestellt ist; bis dahin geht die Weiterleitung für diese Domain nicht.")
			}
		}
	}
	if snap != nil {
		for _, c := range snap.Containers {
			if slices.Contains(names, c.Name) {
				res.RAM += c.Mem
			}
		}
	}
	return res, nil
}

// liveManaged trägt in die gespeicherte Bestandsaufnahme ein, welche
// Spielserver gerade laufen: Ob sie aus sind, entscheidet über den Umzug.
// Die Ports aus der Bestandsaufnahme bleiben, auch wenn das Panel den
// Container eines gestoppten Servers inzwischen gelöscht hat.
func liveManaged(inv *inventory.Inventory, snap betrieb.Snapshot) {
	live := map[string]betrieb.Container{}
	for _, c := range snap.Containers {
		live[c.Name] = c
	}
	for i := range inv.Managed {
		m := &inv.Managed[i]
		c, ok := live[m.Name]
		m.Container, m.Running = ok, ok && c.Running
	}
}

func (s *projectShifter) TargetCheck(ctx context.Context, need dienst.ShiftNeed) (dienst.ShiftTarget, error) {
	host, _ := os.Hostname()
	res := dienst.ShiftTarget{Host: host, Arch: runtime.GOARCH, IPs: ipStrings(hostIPs()), Commands: true}
	cli := &restore.CLI{}
	if eng, _, err := cli.Version(ctx); err == nil {
		res.Docker = eng
	} else {
		res.Problems = append(res.Problems, "Docker mit Compose fehlt hier ("+err.Error()+"). Erst einrichten (Übersicht, Spalte dieses Servers: „Docker einrichten“), dann verschieben.")
	}
	if need.Arch != "" && need.Arch != runtime.GOARCH {
		res.Problems = append(res.Problems, fmt.Sprintf("Andere Prozessorart (%s hier, %s auf der Quelle): Die Images der Projekte laufen hier nicht.", runtime.GOARCH, need.Arch))
	}
	lh := restore.LocalHost{}
	res.Free = -1
	for _, p := range append([]string{s.Data, "/var/lib/docker"}, need.Dirs...) {
		if _, free, _, err := lh.Free(p); err == nil && (res.Free < 0 || free < res.Free) {
			res.Free = free
		}
	}
	if res.Free < 0 {
		res.Free = 0
	}
	res.RAMFree = memAvailable()
	for _, d := range need.Dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		if fi, err := os.Lstat(d); err == nil {
			if !fi.IsDir() {
				res.Problems = append(res.Problems, "Hier gibt es schon "+d+" (kein Ordner).")
			} else if f, err := os.Open(d); err == nil {
				_, rerr := f.Readdirnames(1)
				f.Close()
				if !errors.Is(rerr, io.EOF) {
					res.Problems = append(res.Problems, "Den Ordner "+d+" gibt es hier schon mit Inhalt.")
				}
			}
		}
	}
	if res.Docker != "" {
		for _, v := range need.Volumes {
			if _, ok, err := cli.VolumeMountpoint(ctx, v); err == nil && ok {
				res.Problems = append(res.Problems, "Ein Volume "+v+" gibt es hier schon.")
			}
		}
		for _, p := range need.Projects {
			if cs, err := cli.ProjectContainers(ctx, p); err == nil && len(cs) > 0 {
				res.Problems = append(res.Problems, "Ein Projekt "+p+" gibt es hier schon.")
			}
		}
		for _, n := range need.Networks {
			if cli.NetworkExists(ctx, n) {
				res.Notes = append(res.Notes, "Das Netz "+n+" gibt es hier schon; die Projekte kommen mit hinein.")
			}
		}
	}
	if s.Containers != nil && len(need.Containers) > 0 {
		if snap, err := s.Containers.States(ctx); err == nil {
			for _, c := range snap.Containers {
				if slices.Contains(need.Containers, c.Name) {
					res.Problems = append(res.Problems, "Einen Container "+c.Name+" gibt es hier schon.")
				}
			}
		}
	}
	var ports []sicherheit.Port
	if s.Security != nil && len(need.Ports) > 0 {
		ports = s.Security.Overview(ctx).Ports
	}
	for _, p := range need.Ports {
		if owner, busy := portBusy(ports, p); busy {
			res.Problems = append(res.Problems, fmt.Sprintf("Port %s ist hier schon belegt (%s).", p.Key(), owner))
		}
		for _, x := range ports {
			if x.Closed && covers(x, p) && !slices.Contains(res.Closed, x.Key) {
				res.Closed = append(res.Closed, x.Key)
			}
		}
	}
	if len(need.Domains) > 0 {
		if s.Domains == nil {
			res.Caddy = "fehlt"
		} else {
			res.Caddy = s.Domains.CaddyState(ctx)
			for _, h := range s.Domains.Taken(ctx, need.Domains) {
				res.Problems = append(res.Problems, "Die Domain "+h+" steht hier schon in Caddy.")
			}
		}
	}
	return res, nil
}

func covers(x sicherheit.Port, p verschieben.Port) bool {
	return x.Proto == p.Proto && x.From <= p.Port && x.To >= p.Port
}

// portBusy: Lauscht hier schon etwas auf dem Port? Ohne Übersicht der
// Sicherheit nur TCP.
func portBusy(ports []sicherheit.Port, p verschieben.Port) (string, bool) {
	if ports == nil {
		if p.Proto == "tcp" && (restore.LocalHost{}).PortBusy(p.Port) {
			return "ein Programm", true
		}
		return "", false
	}
	for _, x := range ports {
		if x.Listening && covers(x, p) {
			return x.Owner, true
		}
	}
	return "", false
}

// memAvailable ist der verfügbare Arbeitsspeicher laut /proc/meminfo.
func memAvailable() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) >= 2 && fs[0] == "MemAvailable:" {
			n, _ := strconv.ParseInt(fs[1], 10, 64)
			return n << 10
		}
	}
	return 0
}

// ---------- Caddy: Zertifikate ----------

// caddyDataDir ist der Datenordner von Caddy (Benutzer caddy aus dem
// Paket); leer, wenn es ihn nicht gibt.
func caddyDataDir() string {
	u, err := user.Lookup("caddy")
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		return ""
	}
	d := filepath.Join(u.HomeDir, ".local", "share", "caddy")
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
		return ""
	}
	return d
}

// makeOwnedDirs legt unter base die Ordner parts an, die fehlen (0700,
// Besitzer uid:gid), und liefert den letzten. Ein vorhandener Teil muss
// ein Ordner sein (kein Verweis).
func makeOwnedDirs(base string, parts []string, uid, gid int) (string, error) {
	cur := base
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if err == nil {
			if !fi.IsDir() {
				return "", fmt.Errorf("%s ist kein Ordner", cur)
			}
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := os.Mkdir(cur, 0o700); err != nil {
			return "", err
		}
		if err := os.Chown(cur, uid, gid); err != nil {
			return "", err
		}
	}
	return cur, nil
}

// certKey ist der Name einer Domain im Speicher von Caddy.
func certKey(host string) string { return strings.ReplaceAll(host, "*", "wildcard_") }

// certFiles sind die Dateien eines Zertifikats, relativ zum Datenordner.
func certFiles(data, host string) []string {
	if data == "" {
		return nil
	}
	k := certKey(host)
	var out []string
	for _, ext := range []string{".crt", ".key", ".json"} {
		m, _ := filepath.Glob(filepath.Join(data, "certificates", "*", k, k+ext))
		for _, p := range m {
			if rel, err := filepath.Rel(data, p); err == nil && verschieben.CertRel(filepath.ToSlash(rel), k) {
				out = append(out, filepath.ToSlash(rel))
			}
		}
	}
	sort.Strings(out)
	return out
}

// ---------- Quelle: packen ----------

// refuseInput beantwortet keine Frage: Beim Verschieben steht alles vorher
// in der Vorschau.
type refuseInput struct{}

func (refuseInput) Ask(context.Context, backup.Question) (string, error) {
	return "", errors.New("beim Verschieben fragt HostDeck nicht nach")
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *projectShifter) Pack(ctx context.Context, id, password string, projects []string, sink *verschieben.Sink) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &verschieben.LineWriter{S: sink}
	if st, err := s.load(id, "quelle"); err != nil {
		return err
	} else if st != nil {
		return errors.New("diesen Umzug hat dieser Server schon gepackt")
	}
	dir := s.dir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	st := &shiftState{ID: id, Role: "quelle", Projects: projects, Stage: srcPacking}
	if err := s.save(st); err != nil {
		return err
	}
	state, err := stateDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Server wird erfasst …\n")
	disc := s.discover
	inv, err := disc(ctx)
	if err != nil {
		return fmt.Errorf("Erfassen: %v", err)
	}
	mine := s.userManifest()
	m, problems := verschieben.Manifest(inv, mine, projects)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	var hosts []string
	var ports []verschieben.Port
	for _, p := range projects {
		pr := verschieben.Describe(inv, p)
		if len(pr.Problems) > 0 {
			return errors.New(strings.Join(pr.Problems, "; "))
		}
		st.Containers = append(st.Containers, pr.Containers...)
		if pr.Dir != "" {
			st.Dirs = append(st.Dirs, pr.Dir)
		}
		st.Dirs = append(st.Dirs, pr.Outside...)
		st.Volumes = append(st.Volumes, pr.Volumes...)
		for _, h := range pr.Domains {
			if !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		for _, x := range pr.Ports {
			if !slices.ContainsFunc(ports, func(y verschieben.Port) bool { return y.Key() == x.Key() }) {
				ports = append(ports, x)
			}
		}
		if pr.Panel != nil {
			// Ports von Spielservern, deren Container das Panel beim Stoppen
			// gelöscht hat, kennt nur die letzte Bestandsaufnahme.
			if old := loadInventory(s.Result); old != nil {
				for _, x := range verschieben.Describe(old, p).Ports {
					if x.Game && !slices.ContainsFunc(ports, func(y verschieben.Port) bool { return y.Key() == x.Key() }) {
						ports = append(ports, x)
					}
				}
			}
			for _, g := range pr.Panel.Servers {
				st.Managed = append(st.Managed, g.Name)
			}
		}
		if ip := inv.Project("project:" + p); ip != nil {
			for _, ck := range ip.Containers {
				if c := inv.Container(ck); c != nil && c.Image != "" && !slices.Contains(st.Images, c.Image) {
					st.Images = append(st.Images, c.Image)
				}
			}
		}
	}
	// Domains: eigene Dateien je Domain, mit Zertifikat.
	end := verschieben.Ende{Projects: projects, Ports: ports, Arch: runtime.GOARCH, Managed: st.Managed}
	end.Host, _ = os.Hostname()
	if len(hosts) > 0 {
		if s.Domains == nil {
			return errors.New("die Projekte haben Domains, aber Caddy läuft hier nicht als Dienst")
		}
		data := caddyDataDir()
		seen := map[string]bool{}
		for _, h := range hosts {
			name, text, sh, why, err := s.Domains.SiteOf(ctx, h)
			if err != nil {
				return fmt.Errorf("Caddy: %v", err)
			}
			if why != "" {
				return fmt.Errorf("%s: %s", h, why)
			}
			if !seen[name] {
				seen[name] = true
				end.Sites = append(end.Sites, verschieben.SiteFile{Hosts: sh, Name: name, Text: text})
			}
			for _, rel := range certFiles(data, h) {
				b, err := os.ReadFile(filepath.Join(data, filepath.FromSlash(rel)))
				if err != nil {
					return fmt.Errorf("Zertifikat %s: %v", rel, err)
				}
				end.Certs = append(end.Certs, verschieben.CertFile{Rel: rel, Data: b})
			}
		}
		st.Sites = end.Sites
	}
	if mine != nil {
		part := &manifest.Manifest{Version: mine.Version, Source: mine.Source, Projects: map[string]*manifest.Project{}}
		for _, p := range projects {
			if x := mine.Projects[p]; x != nil {
				part.Projects[p] = x
			}
		}
		if len(part.Projects) > 0 {
			b, err := part.Marshal()
			if err != nil {
				return err
			}
			end.Auswahl = string(b)
		}
	}
	if err := s.save(st); err != nil {
		return err
	}

	bin, err := resticBinary(ctx, "", state, out)
	if err != nil {
		return err
	}
	pwFile := filepath.Join(dir, "passwort")
	if err := outdir.WritePrivate(pwFile, []byte(password+"\n")); err != nil {
		return err
	}
	ruser, rkey := "hostdeck", randomHex(24)
	relayDir := filepath.Join(dir, "relay")
	defer os.RemoveAll(relayDir)
	rl, err := verschieben.NewRelay(relayDir, ruser, rkey, sink)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: rl, ReadHeaderTimeout: time.Minute}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	os.Setenv("HOSTDECK_DOCKER_SOCKET", s.Socket)
	host, _ := os.Hostname()
	names := st.Containers
	job := &backup.Job{
		Version: version, ResultDir: s.Result, StateDir: state, Discover: disc,
		Docker: dockerapi.NewControl(s.Socket), PasswordFile: pwFile, Input: refuseInput{}, Out: out,
		Self: []string{exe}, Platform: fmt.Sprintf(`{"os":"linux","architecture":"%s"}`, runtime.GOARCH),
		Final: true, Leitstand: true, Target: "verschieben",
		Move: &backup.MoveRun{Manifest: m, Dir: dir},
		UserStopped: func() map[string]time.Time {
			all := betrieb.LoadStopped(s.stoppedFile())
			mine := map[string]time.Time{}
			for n, t := range all {
				if slices.Contains(names, n) {
					mine[n] = t
				}
			}
			return mine
		},
		Commands: savedCommands(s.Data),
		Repo: &restic.Repo{Bin: bin, URL: "rest:http://" + ln.Addr().String() + "/", PasswordFile: pwFile,
			RestUser: ruser, RestPass: rkey, CacheDir: filepath.Join(dir, "cache"), Host: host,
			Log: &prefixWriter{w: out, prefix: "      restic: "}},
	}
	code := job.Run(ctx)
	_ = os.RemoveAll(filepath.Join(dir, "cache"))
	if job.LastRun != "" {
		st.Run = job.LastRun
		st.Stage = srcHeld
		if err := s.save(st); err != nil {
			return err
		}
	}
	if code != backup.ExitOK {
		return errors.New("die Daten ließen sich nicht vollständig packen (siehe oben)")
	}
	if err := sink.Err(); err != nil {
		return err
	}
	end.Run = job.LastRun
	b, err := json.Marshal(end)
	if err != nil {
		return err
	}
	return sink.Put(verschieben.Frame{Kind: verschieben.KindEnd, Body: b})
}

// ---------- Ziel: empfangen, auspacken ----------

func (s *projectShifter) Receive(ctx context.Context, id, password string, r io.Reader, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, err := s.load(id, "ziel"); err != nil {
		return err
	} else if st != nil {
		return errors.New("diesen Umzug hat dieser Server schon empfangen")
	}
	dir := s.dir(id)
	st := &shiftState{ID: id, Role: "ziel", Stage: dstReceiving}
	if err := s.save(st); err != nil {
		return err
	}
	if err := outdir.WritePrivate(filepath.Join(dir, "passwort"), []byte(password+"\n")); err != nil {
		return err
	}
	rec, err := verschieben.Ingest(r, filepath.Join(dir, "repo"), func(l string) { fmt.Fprintln(out, l) })
	if err != nil {
		return err
	}
	var end verschieben.Ende
	if err := json.Unmarshal(rec.End, &end); err != nil {
		return fmt.Errorf("Ende des Stroms: %v", err)
	}
	if err := checkEnde(&end); err != nil {
		return err
	}
	if err := outdir.WritePrivate(filepath.Join(dir, "ende.json"), rec.End); err != nil {
		return err
	}
	st.Projects, st.Managed = end.Projects, end.Managed
	st.Stage = dstReceived
	return s.save(st)
}

// containerNameRE: Namen, wie Docker sie für Container erlaubt.
var containerNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// namedContainers sind die Container mit diesen Namen, die es hier gibt
// (auch gestoppte).
func namedContainers(ctx context.Context, names []string) ([]restore.ContainerState, error) {
	if len(names) == 0 {
		return nil, nil
	}
	b, err := exec.CommandContext(ctx, "docker", "ps", "--all", "--no-trunc", "--format", "{{.ID}}|{{.Names}}|{{.State}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %v", err)
	}
	var out []restore.ContainerState
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Split(l, "|")
		if len(f) == 3 && slices.Contains(names, f[1]) {
			out = append(out, restore.ContainerState{ID: f[0], Name: f[1], State: f[2], Running: f[2] == "running" || f[2] == "restarting"})
		}
	}
	return out, nil
}

// gamesRunning: Laufen hier Spielserver des Umzugs? Dann hält HostDeck
// nichts an; stoppen geht nur im Panel.
func gamesRunning(ctx context.Context, names []string) error {
	cs, err := namedContainers(ctx, names)
	if err != nil {
		return err
	}
	var run []string
	for _, c := range cs {
		if c.Running {
			run = append(run, c.Name)
		}
	}
	if len(run) == 0 {
		return nil
	}
	return fmt.Errorf("hier laufen noch Spielserver (%s); stoppe sie im Panel, dann geht es (HostDeck stoppt Spielserver nie selbst)", strings.Join(run, ", "))
}

// checkEnde prüft, was die Quelle mitschickt; es landet in Caddy und im
// Datenordner von Caddy.
func checkEnde(e *verschieben.Ende) error {
	if !backupRunRE(e.Run) || len(e.Projects) == 0 {
		return errors.New("Ende des Stroms: Lauf oder Projekte fehlen")
	}
	for _, p := range e.Projects {
		if p == "" || strings.ContainsAny(p, "/\\ \x00") || len(p) > 100 {
			return errors.New("Ende des Stroms: ungültiger Projektname")
		}
	}
	for _, n := range e.Managed {
		if !containerNameRE.MatchString(n) {
			return errors.New("Ende des Stroms: ungültiger Name eines Spielservers")
		}
	}
	hosts := map[string]bool{}
	for _, sf := range e.Sites {
		if !verschieben.SiteName(sf.Name) || len(sf.Hosts) == 0 {
			return fmt.Errorf("Ende des Stroms: ungültige Seite %q", sf.Name)
		}
		for _, h := range sf.Hosts {
			hosts[certKey(h)] = true
		}
	}
	for _, c := range e.Certs {
		parts := strings.Split(c.Rel, "/")
		if len(parts) != 4 || !hosts[parts[2]] || !verschieben.CertRel(c.Rel, parts[2]) {
			return fmt.Errorf("Ende des Stroms: ungültige Zertifikatsdatei %q", c.Rel)
		}
	}
	return nil
}

func backupRunRE(run string) bool {
	if len(run) != 15 || run[8] != '-' {
		return false
	}
	for i, c := range run {
		if i != 8 && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func (s *projectShifter) ende(id string) (*verschieben.Ende, error) {
	b, err := os.ReadFile(filepath.Join(s.dir(id), "ende.json"))
	if err != nil {
		return nil, err
	}
	var e verschieben.Ende
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, err
	}
	return &e, checkEnde(&e)
}

// moveInput bestätigt nur das Zurückspielen auf leeren Platz. Liegt dort
// schon etwas (Frage nach Überschreiben), lehnt es ab.
type moveInput struct{}

func (moveInput) Ask(_ context.Context, q backup.Question) (string, error) {
	if strings.HasPrefix(q.Text, "Jetzt zurückspielen?") {
		return "ja", nil
	}
	return "", errors.New("beim Verschieben fragt HostDeck nicht nach: " + q.Text)
}

func (s *projectShifter) Unpack(ctx context.Context, id string, out io.Writer) (dienst.ShiftUnpacked, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var res dienst.ShiftUnpacked
	st, err := s.load(id, "ziel")
	if err != nil {
		return res, err
	}
	if st == nil || st.Stage != dstReceived {
		return res, errors.New("hier liegen keine empfangenen Daten für diesen Umzug")
	}
	end, err := s.ende(id)
	if err != nil {
		return res, err
	}
	// Ohne Caddy hier gingen die Domains erst nach dem Zurückspielen schief;
	// dann lieber gar nicht erst anfangen.
	if len(end.Sites) > 0 {
		if why := s.caddyMissing(ctx); why != "" {
			var hosts []string
			for _, sf := range end.Sites {
				hosts = append(hosts, sf.Hosts...)
			}
			return res, fmt.Errorf("%s; die Domains %s brauchen ihn. Zurückgespielt wurde nichts", why, strings.Join(hosts, ", "))
		}
	}
	state, err := stateDir()
	if err != nil {
		return res, err
	}
	bin, err := resticBinary(ctx, "", state, out)
	if err != nil {
		return res, err
	}
	dir := s.dir(id)
	host, _ := os.Hostname()
	pwFile := filepath.Join(dir, "passwort")
	job := &restore.Job{
		Version: version, StateDir: dir, PasswordFile: pwFile, Input: moveInput{}, Out: out, Hostname: host,
		RunID: end.Run, UserStoppedFile: s.stoppedFile(), Host: restore.LocalHost{},
		Commands: commandStore(s.Data), CommandOrigin: befehl.Verschieben,
		Docker: &restore.CLI{Log: &prefixWriter{w: out, prefix: "      "}},
		Repo: &restic.Repo{Bin: bin, URL: filepath.Join(dir, "repo"), PasswordFile: pwFile,
			CacheDir: filepath.Join(dir, "cache"), Host: host, Log: &prefixWriter{w: out, prefix: "      restic: "}},
	}
	code := job.Run(ctx)
	_ = os.RemoveAll(filepath.Join(dir, "cache"))
	if _, err := os.Stat(restore.RecordPath(dir)); err == nil {
		st.Stage = dstUnpacked
		if err := s.save(st); err != nil {
			return res, err
		}
	}
	if code == restore.ExitBlocked {
		return res, errors.New("zurückspielen ging nicht (siehe oben); verändert wurde nichts")
	}
	if rec, err := restore.LoadRecord(dir); err == nil {
		for _, g := range rec.Groups {
			for _, e := range g.Errors {
				res.Problems = append(res.Problems, g.Name+": "+e)
			}
			res.NotRunning = append(res.NotRunning, g.NotRunning...)
		}
		res.Commands = rec.Commands
	}
	if code != restore.ExitOK && len(res.Problems) == 0 && len(res.NotRunning) == 0 {
		res.Problems = append(res.Problems, "Zurückspielen endete mit Fehler (siehe oben)")
	}
	if len(res.Problems) > 0 || len(res.NotRunning) > 0 {
		return res, nil
	}

	// Domains: Zertifikate, dann die Seiten.
	if len(end.Sites) > 0 {
		if s.Domains == nil {
			return res, errors.New("Caddy läuft hier nicht als Dienst")
		}
		have, err := s.putCerts(st, end.Certs, out)
		if serr := s.save(st); serr != nil && err == nil {
			err = serr
		}
		if err != nil {
			return res, fmt.Errorf("Zertifikate: %v", err)
		}
		for _, sf := range end.Sites {
			wait := true
			for _, h := range sf.Hosts {
				if !have[certKey(h)] {
					wait = false
				}
			}
			if _, _, err := s.Domains.PutSite(ctx, sf.Name, []byte(sf.Text), sf.Hosts, true, wait); err != nil {
				return res, fmt.Errorf("Caddy: %s: %v", strings.Join(sf.Hosts, ", "), err)
			}
			st.Sites = append(st.Sites, sf)
			if err := s.save(st); err != nil {
				return res, err
			}
			res.Domains = append(res.Domains, sf.Hosts...)
			if wait {
				fmt.Fprintf(out, "✓ Caddy: %s mit Zertifikat\n", strings.Join(sf.Hosts, ", "))
			} else {
				fmt.Fprintf(out, "! Caddy: %s ohne mitgebrachtes Zertifikat; Caddy holt eins, sobald der DNS-Eintrag hierher zeigt\n", strings.Join(sf.Hosts, ", "))
			}
		}
	}
	s.openPorts(ctx, st, end.Ports, out)
	if err := s.save(st); err != nil {
		return res, err
	}
	s.checkPorts(ctx, end.Ports, out)
	res.OK = true
	return res, nil
}

// caddyMissing sagt, warum Caddy hier keine Seiten aufnehmen kann; leer:
// Caddy läuft als Dienst und ist geordnet.
func (s *projectShifter) caddyMissing(ctx context.Context) string {
	if s.Domains == nil {
		return "Caddy läuft hier nicht als Dienst"
	}
	switch s.Domains.CaddyState(ctx) {
	case "da":
		return ""
	case "ungeordnet":
		return "Caddy ist hier noch nicht geordnet (Seite Domains)"
	default:
		return "Caddy läuft hier nicht als Dienst"
	}
}

// putCerts legt Zertifikate in den Datenordner von Caddy, die es dort noch
// nicht gibt. Es liefert die Domains (Speichername), für die ein
// Zertifikat da ist.
func (s *projectShifter) putCerts(st *shiftState, certs []verschieben.CertFile, out io.Writer) (map[string]bool, error) {
	have := map[string]bool{}
	if len(certs) == 0 {
		return have, nil
	}
	u, err := user.Lookup("caddy")
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		fmt.Fprintf(out, "! Den Datenordner von Caddy fand HostDeck hier nicht; die Zertifikate bleiben draußen.\n")
		return have, nil
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	// Ein frisch eingerichteter Caddy legt seinen Datenordner erst an, wenn
	// er etwas speichert.
	data, err := makeOwnedDirs(u.HomeDir, []string{".local", "share", "caddy"}, uid, gid)
	if err != nil {
		fmt.Fprintf(out, "! Datenordner von Caddy: %v; die Zertifikate bleiben draußen.\n", err)
		return have, nil
	}
	byHost := map[string]int{}
	for _, c := range certs {
		parts := strings.Split(c.Rel, "/")
		p := filepath.Join(data, filepath.FromSlash(c.Rel))
		if _, err := os.Lstat(p); err == nil {
			byHost[parts[2]]++
			continue
		}
		if _, err := makeOwnedDirs(data, parts[:3], uid, gid); err != nil {
			return have, err
		}
		if err := os.WriteFile(p, c.Data, 0o600); err != nil {
			return have, err
		}
		st.Certs = append(st.Certs, p)
		if err := os.Chown(p, uid, gid); err != nil {
			return have, err
		}
		byHost[parts[2]]++
	}
	for h, n := range byHost {
		have[h] = n >= 2 // mindestens Zertifikat und Schlüssel
	}
	return have, nil
}

// openPorts öffnet die Ports der Projekte, die HostDeck hier geschlossen
// hält; nur Öffnen braucht keine Bestätigung.
func (s *projectShifter) openPorts(ctx context.Context, st *shiftState, ports []verschieben.Port, out io.Writer) {
	if s.Security == nil || len(ports) == 0 {
		return
	}
	var keys []string
	for _, x := range s.Security.Overview(ctx).Ports {
		for _, p := range ports {
			if x.Closed && covers(x, p) && !slices.Contains(keys, x.Key) {
				keys = append(keys, x.Key)
			}
		}
	}
	if len(keys) == 0 {
		return
	}
	ch := sicherheit.Change{Open: keys}
	plan, err := s.Security.Plan(ctx, ch)
	if err == nil && plan.Problem != "" {
		err = errors.New(plan.Problem)
	}
	if err == nil {
		_, err = s.Security.Apply(ctx, ch, plan.Stand)
	}
	if err != nil {
		fmt.Fprintf(out, "! Ports %s bleiben geschlossen: %v. Öffne sie auf der Seite Sicherheit.\n", strings.Join(keys, ", "), err)
		return
	}
	st.Opened = append(st.Opened, keys...)
	fmt.Fprintf(out, "✓ Ports %s geöffnet (HostDeck hielt sie hier geschlossen)\n", strings.Join(keys, ", "))
}

// checkPorts prüft, ob auf den Ports der Projekte etwas lauscht, etwa ein
// Spielserver. Es wartet höchstens eine Minute.
func (s *projectShifter) checkPorts(ctx context.Context, ports []verschieben.Port, out io.Writer) {
	var todo []verschieben.Port
	for _, p := range ports {
		// Spielserver startest du im Panel; ihre Ports lauschen erst dann.
		if !p.Game {
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 {
		return
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var ov []sicherheit.Port
		if s.Security != nil {
			ov = s.Security.Overview(ctx).Ports
			if ov == nil {
				ov = []sicherheit.Port{}
			}
		}
		var left []verschieben.Port
		for _, p := range todo {
			if _, busy := portBusy(ov, p); busy {
				fmt.Fprintf(out, "✓ Port %s lauscht\n", p.Key())
			} else {
				left = append(left, p)
			}
		}
		todo = left
		if len(todo) == 0 || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	for _, p := range todo {
		fmt.Fprintf(out, "! Port %s lauscht nach einer Minute noch nicht; bitte im Projekt nachsehen\n", p.Key())
	}
}

// ---------- Quelle: loslassen, wieder starten ----------

func (s *projectShifter) Release(ctx context.Context, id string, fwd dienst.ShiftForward, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(id, "quelle")
	if err != nil {
		return err
	}
	if st != nil && st.Stage == srcReleased {
		// Ein zweites Mal, nach einem Neustart des Hauptservers.
		return nil
	}
	if st == nil || st.Stage != srcHeld {
		return errors.New("die Projekte sind hier nicht für diesen Umzug angehalten")
	}
	if len(fwd.Hosts) > 0 && net.ParseIP(fwd.IP) == nil {
		return errors.New("ungültige Adresse für die Weiterleitung")
	}
	cli := &restore.CLI{}
	var ids []string
	for _, p := range st.Projects {
		cs, err := cli.ProjectContainers(ctx, p)
		if err != nil {
			return err
		}
		for _, c := range cs {
			ids = append(ids, c.ID)
		}
	}
	// Spielserver: Ihre Container legt das Panel an; auch sie starten nach
	// einem Neustart nicht von selbst. Angehalten oder gestartet werden sie
	// nie.
	games, err := namedContainers(ctx, st.Managed)
	if err != nil {
		return err
	}
	for _, c := range games {
		if c.Running {
			return fmt.Errorf("der Spielserver %s läuft hier wieder; stoppe ihn im Panel", c.Name)
		}
		ids = append(ids, c.ID)
	}
	if st.Restart == nil {
		pol, err := restartPolicies(ctx, ids)
		if err != nil {
			return err
		}
		st.Restart = pol
		if err := s.save(st); err != nil {
			return err
		}
	}
	if err := cli.SetRestart(ctx, ids, "no"); err != nil {
		return fmt.Errorf("Neustart-Regel: %v", err)
	}
	fmt.Fprintf(out, "✓ Die alte Fassung startet auch nach einem Neustart nicht von selbst\n")
	// Ab hier sind die Container nicht mehr „unterbrochen“: Die Rettung
	// startet sie nicht. Resume weiß aus Held, was wieder an muss.
	state, err := stateDir()
	if err != nil {
		return err
	}
	ss, err := backup.LoadStopState(backup.StopStatePath(state))
	if err != nil {
		return err
	}
	for _, e := range ss.Entries() {
		if e.Run == st.Run && !slices.ContainsFunc(st.Held, func(x backup.StopEntry) bool { return x.ID == e.ID }) {
			st.Held = append(st.Held, e)
		}
	}
	if err := s.save(st); err != nil {
		return err
	}
	for _, e := range st.Held {
		if err := ss.Remove(e.ID); err != nil {
			return err
		}
	}
	marks := betrieb.LoadStopped(s.stoppedFile())
	now := time.Now().UTC()
	for _, n := range st.Containers {
		if _, ok := marks[n]; !ok {
			marks[n] = now
			st.Marked = append(st.Marked, n)
		}
	}
	if err := betrieb.SaveStopped(s.stoppedFile(), marks); err != nil {
		return err
	}
	if err := s.save(st); err != nil {
		return err
	}
	if len(fwd.Hosts) > 0 && len(st.Sites) > 0 {
		for _, sf := range st.Sites {
			if _, _, err := s.Domains.PutSite(ctx, sf.Name, domains.ForwardSite(sf.Hosts, fwd.IP), sf.Hosts, false, false); err != nil {
				return fmt.Errorf("Weiterleitung %s: %v", strings.Join(sf.Hosts, ", "), err)
			}
			st.Forward = true
			if err := s.save(st); err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ Caddy leitet %s zu %s weiter\n", strings.Join(sf.Hosts, ", "), fwd.IP)
		}
	}
	st.Stage = srcReleased
	return s.save(st)
}

// restartPolicies liest die Neustart-Regel je Container.
func restartPolicies(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	args := append([]string{"inspect", "--format", "{{.Id}} {{.HostConfig.RestartPolicy.Name}}"}, ids...)
	b, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker inspect: %v", err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			out[f[0]] = f[1]
		} else if len(f) == 1 {
			out[f[0]] = "no"
		}
	}
	return out, nil
}

func (s *projectShifter) Resume(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resume(ctx, id, out)
}

func (s *projectShifter) resume(ctx context.Context, id string, out io.Writer) error {
	st, err := s.load(id, "quelle")
	if err != nil {
		return err
	}
	if st == nil {
		// Das Packen hat hier nie angefangen: nichts angehalten.
		return nil
	}
	var errs []string
	if st.Forward {
		for _, sf := range st.Sites {
			if _, _, err := s.Domains.PutSite(ctx, sf.Name, []byte(sf.Text), sf.Hosts, false, false); err != nil {
				errs = append(errs, "Caddy "+strings.Join(sf.Hosts, ", ")+": "+err.Error())
			} else {
				fmt.Fprintf(out, "✓ Caddy: %s wie vor dem Umzug\n", strings.Join(sf.Hosts, ", "))
			}
		}
		if len(errs) == 0 {
			st.Forward = false
			if err := s.save(st); err != nil {
				return err
			}
		}
	} else if st.Stage == srcReleased || st.Stage == srcResumed {
		// Weiterleitung schon abgeschaltet: Seiten wieder anlegen.
		for _, sf := range st.Sites {
			if _, _, err := s.Domains.PutSite(ctx, sf.Name, []byte(sf.Text), sf.Hosts, false, false); err != nil {
				errs = append(errs, "Caddy "+strings.Join(sf.Hosts, ", ")+": "+err.Error())
			}
		}
	}
	cli := &restore.CLI{}
	for cid, pol := range st.Restart {
		if err := cli.SetRestart(ctx, []string{cid}, pol); err != nil {
			errs = append(errs, "Neustart-Regel: "+err.Error())
		}
	}
	if len(st.Marked) > 0 {
		marks := betrieb.LoadStopped(s.stoppedFile())
		for _, n := range st.Marked {
			delete(marks, n)
		}
		if err := betrieb.SaveStopped(s.stoppedFile(), marks); err != nil {
			errs = append(errs, "gestoppt.json: "+err.Error())
		} else {
			st.Marked = nil
		}
	}
	ctl := dockerapi.NewControl(s.Socket)
	var bad []string
	if len(st.Held) > 0 {
		tmp := &backup.StopState{}
		for _, e := range st.Held {
			_ = tmp.Add(e)
		}
		bad = backup.StartRecorded(ctx, ctl, tmp, out, 10*time.Second)
		st.Held = tmp.Entries()
	} else if st.Run != "" {
		state, err := stateDir()
		if err != nil {
			return err
		}
		ss, err := backup.LoadStopState(backup.StopStatePath(state))
		if err != nil {
			return err
		}
		bad = backup.StartRun(ctx, ctl, ss, st.Run, out, 10*time.Second)
	}
	if len(bad) > 0 {
		errs = append(errs, "läuft nicht wieder: "+strings.Join(bad, ", "))
	}
	if len(errs) > 0 {
		_ = s.save(st)
		return errors.New(strings.Join(errs, "; "))
	}
	st.Restart = nil
	st.Stage = srcResumed
	return s.save(st)
}

func (s *projectShifter) Unforward(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(id, "quelle")
	if err != nil {
		return err
	}
	if st == nil || !st.Forward {
		return nil
	}
	for _, sf := range st.Sites {
		if err := s.Domains.DropSite(ctx, sf.Name); err != nil {
			return fmt.Errorf("Caddy %s: %v", strings.Join(sf.Hosts, ", "), err)
		}
		fmt.Fprintf(out, "✓ Weiterleitung für %s abgeschaltet\n", strings.Join(sf.Hosts, ", "))
	}
	st.Forward = false
	return s.save(st)
}

// ---------- Ziel: bestätigen, anhalten, verwerfen ----------

func (s *projectShifter) Confirm(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(id, "ziel")
	if err != nil {
		return err
	}
	if st == nil {
		return errors.New("diesen Umzug kennt dieser Server nicht")
	}
	if st.Stage == dstConfirmed {
		return nil
	}
	switch {
	case st.Stage == dstHalted && st.Lapsed:
		if err := s.revive(ctx, st, out); err != nil {
			return err
		}
	case st.Stage != dstUnpacked:
		return fmt.Errorf("der Umzug steht hier bei „%s“, nicht fertig ausgepackt", st.Stage)
	}
	if end, err := s.ende(id); err == nil && end.Auswahl != "" {
		st.Merged = s.mergeSelection(end.Auswahl)
	}
	st.Stage, st.Lapsed, st.Halted = dstConfirmed, false, nil
	return s.save(st)
}

// revive startet eine Kopie wieder, die das Ziel angehalten hat, weil sich
// der Hauptserver nicht mehr meldete (Expired). Der Hauptserver bestätigt
// nur, wenn die Quelle losgelassen hat: Dann ist diese Kopie die einzige.
// Spielserver startet HostDeck auch hier nicht.
func (s *projectShifter) revive(ctx context.Context, st *shiftState, out io.Writer) error {
	cli := &restore.CLI{}
	for cid, pol := range st.Restart {
		if err := cli.SetRestart(ctx, []string{cid}, pol); err != nil {
			return fmt.Errorf("Neustart-Regel: %v", err)
		}
	}
	ctl := dockerapi.NewControl(s.Socket)
	for _, cid := range st.Halted {
		if err := ctl.Start(ctx, cid); err != nil {
			return fmt.Errorf("wieder starten: %v", err)
		}
	}
	if len(st.Halted) > 0 {
		fmt.Fprintf(out, "✓ %s wieder gestartet\n", strings.Join(st.Projects, ", "))
	}
	for _, sf := range st.Sites {
		if s.Domains == nil {
			return errors.New("Caddy läuft hier nicht als Dienst")
		}
		if _, _, err := s.Domains.PutSite(ctx, sf.Name, []byte(sf.Text), sf.Hosts, false, false); err != nil {
			return fmt.Errorf("Caddy %s: %v", strings.Join(sf.Hosts, ", "), err)
		}
		fmt.Fprintf(out, "✓ Caddy: %s wieder hier\n", strings.Join(sf.Hosts, ", "))
	}
	st.Restart = nil
	return nil
}

// mergeSelection übernimmt deine Entscheidungen zu den Projekten in die
// Auswahl dieses Servers, wo sie noch fehlen. Ohne Auswahl hier bleibt es
// bei der nächsten Bestandsaufnahme.
func (s *projectShifter) mergeSelection(text string) []string {
	part, err := manifest.Parse(strings.NewReader(text))
	if err != nil {
		return nil
	}
	path := filepath.Join(s.Result, web.ManifestFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	m, err := manifest.Parse(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	if m.Projects == nil {
		m.Projects = map[string]*manifest.Project{}
	}
	var added []string
	for name, p := range part.Projects {
		if _, ok := m.Projects[name]; !ok {
			m.Projects[name] = p
			added = append(added, name)
		}
	}
	if len(added) == 0 {
		return nil
	}
	nb, err := m.Marshal()
	if err != nil || outdir.WritePrivate(path, nb) != nil {
		return nil
	}
	outdir.GiveToSudoUser(s.Result, web.ManifestFile)
	sort.Strings(added)
	return added
}

func (s *projectShifter) Halt(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halt(ctx, id, out)
}

func (s *projectShifter) halt(ctx context.Context, id string, out io.Writer) error {
	st, err := s.load(id, "ziel")
	if err != nil {
		return err
	}
	if st == nil {
		return nil
	}
	if err := gamesRunning(ctx, st.Managed); err != nil {
		return err
	}
	var errs []string
	for _, sf := range st.Sites {
		if err := s.Domains.DropSite(ctx, sf.Name); err != nil {
			errs = append(errs, "Caddy "+strings.Join(sf.Hosts, ", ")+": "+err.Error())
		} else {
			fmt.Fprintf(out, "✓ Caddy: %s hier abgeschaltet\n", strings.Join(sf.Hosts, ", "))
		}
	}
	cli := &restore.CLI{}
	for _, p := range st.Projects {
		cs, err := cli.ProjectContainers(ctx, p)
		if err != nil {
			errs = append(errs, p+": "+err.Error())
			continue
		}
		var all, running []string
		for _, c := range cs {
			all = append(all, c.ID)
			if c.Running {
				running = append(running, c.ID)
			}
		}
		// Für den Fall, dass Bestätigen sie wieder startet (revive).
		if st.Stage == dstUnpacked {
			pols, err := restartPolicies(ctx, all)
			if err != nil {
				errs = append(errs, p+": "+err.Error())
				continue
			}
			if st.Restart == nil {
				st.Restart = map[string]string{}
			}
			for cid, pol := range pols {
				st.Restart[cid] = pol
			}
			for _, cid := range running {
				if !slices.Contains(st.Halted, cid) {
					st.Halted = append(st.Halted, cid)
				}
			}
			if err := s.save(st); err != nil {
				errs = append(errs, err.Error())
				continue
			}
		}
		if err := cli.SetRestart(ctx, all, "no"); err != nil {
			errs = append(errs, p+": Neustart-Regel: "+err.Error())
		}
		if err := cli.Stop(ctx, running); err != nil {
			errs = append(errs, p+": anhalten: "+err.Error())
			continue
		}
		if len(all) > 0 {
			fmt.Fprintf(out, "✓ %s angehalten\n", p)
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	if st.Stage != dstDiscarded {
		st.Stage = dstHalted
	}
	return s.save(st)
}

func (s *projectShifter) probe(dir string, out io.Writer) *restore.Probe {
	host, _ := os.Hostname()
	return &restore.Probe{StateDir: dir, Docker: &restore.CLI{}, Out: out, Hostname: host, UserStoppedFile: s.stoppedFile(), Commands: commandStore(s.Data)}
}

func (s *projectShifter) Discard(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.discard(ctx, id, out)
}

// discard entfernt die Kopie auf dem Ziel samt Seiten und Zertifikaten,
// die der Umzug angelegt hat.
func (s *projectShifter) discard(ctx context.Context, id string, out io.Writer) error {
	st, err := s.load(id, "ziel")
	if err != nil {
		return err
	}
	if st == nil || st.Stage == dstDiscarded {
		return nil
	}
	if err := s.halt(ctx, id, out); err != nil {
		return err
	}
	dir := s.dir(id)
	if rec, err := restore.LoadRecord(dir); err == nil {
		rec.Managed = st.Managed
		if err := s.probe(dir, out).Wipe(ctx, rec); err != nil {
			return err
		}
	}
	for _, p := range st.Certs {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	st.Certs = nil
	if len(st.Merged) > 0 {
		var keys []string
		for _, n := range st.Merged {
			keys = append(keys, "project:"+n)
		}
		if _, err := web.Unselect(s.Result, keys); err != nil {
			return err
		}
		st.Merged = nil
	}
	if len(st.Opened) > 0 {
		fmt.Fprintf(out, "Die Ports %s bleiben hier offen; schließen kannst du sie auf der Seite Sicherheit.\n", strings.Join(st.Opened, ", "))
	}
	for _, f := range []string{"repo", "passwort", "cache"} {
		if err := os.RemoveAll(filepath.Join(dir, f)); err != nil {
			return err
		}
	}
	st.Stage = dstDiscarded
	return s.save(st)
}

// ---------- Abschließen ----------

// sourceRecord beschreibt die alte Fassung auf der Quelle wie ein
// zurückgespielter Stand, damit Probe.Wipe sie genau entfernt.
func sourceRecord(st *shiftState) *restore.Record {
	// Die eigenen Befehle gehören zur alten Fassung und gehen mit ihr.
	rec := &restore.Record{Images: st.Images, Managed: st.Managed, Commands: st.Projects}
	for i, p := range st.Projects {
		g := restore.GroupRecord{Name: p, Compose: true}
		if i == 0 {
			// Ordner und Volumes gelten für alle Projekte zusammen.
			g.Paths, g.Volumes = st.Dirs, st.Volumes
			g.KeptOff = st.Marked
		}
		rec.Groups = append(rec.Groups, g)
	}
	return rec
}

func (s *projectShifter) FinishPlan(ctx context.Context, id string) (dienst.ShiftFinish, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var res dienst.ShiftFinish
	src, err := s.load(id, "quelle")
	if err != nil {
		return res, err
	}
	dst, err := s.load(id, "ziel")
	if err != nil {
		return res, err
	}
	dir := s.dir(id)
	switch {
	case src != nil && src.Stage == srcReleased:
		if err := gamesRunning(ctx, src.Managed); err != nil {
			res.Problems = append(res.Problems, err.Error())
		}
		res.Remove, res.Keep = s.probe(dir, io.Discard).WipePlan(ctx, sourceRecord(src))
		if src.Forward {
			res.Remove = append(res.Remove, "Weiterleitung von "+siteHosts(src.Sites))
		}
	case src != nil && (src.Stage == srcPacking || src.Stage == srcHeld):
		res.Problems = append(res.Problems, "Die Projekte sind hier noch für den Umzug angehalten.")
	case dst != nil && (dst.Stage == dstHalted):
		if err := gamesRunning(ctx, dst.Managed); err != nil {
			res.Problems = append(res.Problems, err.Error())
		}
		if rec, err := restore.LoadRecord(dir); err == nil {
			rec.Managed = dst.Managed
			res.Remove, res.Keep = s.probe(dir, io.Discard).WipePlan(ctx, rec)
		}
	case dst != nil && (dst.Stage == dstReceiving || dst.Stage == dstReceived || dst.Stage == dstUnpacked):
		res.Problems = append(res.Problems, "Der Umzug ist hier nicht fertig.")
	}
	if _, err := os.Stat(dir); err == nil {
		res.Remove = append(res.Remove, "Arbeitsdateien des Umzugs ("+dir+")")
	}
	return res, nil
}

func siteHosts(sites []verschieben.SiteFile) string {
	var hs []string
	for _, sf := range sites {
		hs = append(hs, sf.Hosts...)
	}
	return strings.Join(hs, ", ")
}

func (s *projectShifter) Finish(ctx context.Context, id string, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	src, err := s.load(id, "quelle")
	if err != nil {
		return err
	}
	dst, err := s.load(id, "ziel")
	if err != nil {
		return err
	}
	dir := s.dir(id)
	if src != nil {
		switch src.Stage {
		case srcPacking, srcHeld:
			return errors.New("die Projekte sind hier noch für den Umzug angehalten")
		case srcReleased:
			if err := gamesRunning(ctx, src.Managed); err != nil {
				return err
			}
			for _, sf := range src.Sites {
				if src.Forward {
					if err := s.Domains.DropSite(ctx, sf.Name); err != nil {
						return fmt.Errorf("Caddy %s: %v", strings.Join(sf.Hosts, ", "), err)
					}
				}
			}
			src.Forward = false
			if err := s.save(src); err != nil {
				return err
			}
			if err := s.probe(dir, out).Wipe(ctx, sourceRecord(src)); err != nil {
				return err
			}
			var keys []string
			for _, p := range src.Projects {
				keys = append(keys, "project:"+p)
			}
			if _, err := web.Unselect(s.Result, keys); err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ Alte Fassung von %s gelöscht\n", strings.Join(src.Projects, ", "))
		}
	}
	if dst != nil {
		switch dst.Stage {
		case dstReceiving, dstReceived, dstUnpacked:
			return errors.New("der Umzug ist hier nicht fertig")
		case dstHalted:
			if err := s.discard(ctx, id, out); err != nil {
				return err
			}
			fmt.Fprintf(out, "✓ Angehaltene Kopie von %s gelöscht\n", strings.Join(dst.Projects, ", "))
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	fmt.Fprintf(out, "✓ Arbeitsdateien des Umzugs gelöscht\n")
	return nil
}

// Expired: Der Hauptserver meldet sich nicht mehr. Die Quelle startet die
// Projekte wieder, solange sie nicht losgelassen hat; das Ziel hält eine
// unbestätigte Kopie an.
// Unfinished nennt die Umzüge, die hier mitten in einem Schritt stehen.
func (s *projectShifter) Unfinished() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ents, err := os.ReadDir(filepath.Join(s.Data, shiftDirName))
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range ents {
		id := e.Name()
		if !e.IsDir() || !dienst.ValidShiftID(id) {
			continue
		}
		open := false
		if st, err := s.load(id, "quelle"); err == nil && st != nil && (st.Stage == srcPacking || st.Stage == srcHeld) {
			open = true
		}
		if st, err := s.load(id, "ziel"); err == nil && st != nil {
			switch st.Stage {
			case dstReceiving, dstReceived, dstUnpacked:
				open = true
			}
		}
		if open {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *projectShifter) Expired(id string, out io.Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, err := s.load(id, "quelle"); err == nil && st != nil && (st.Stage == srcPacking || st.Stage == srcHeld) {
		if err := s.resume(ctx, id, out); err != nil {
			fmt.Fprintf(out, "✗ Wieder starten: %v\n", err)
		}
	}
	if st, err := s.load(id, "ziel"); err == nil && st != nil {
		switch st.Stage {
		case dstReceiving, dstReceived:
			// Noch nichts gestartet, und die Quelle hat nicht losgelassen
			// (das kommt erst nach dem Auspacken): Die halbe Kopie taugt
			// zu nichts mehr.
			if err := s.discard(ctx, id, out); err != nil {
				fmt.Fprintf(out, "✗ Kopie entfernen: %v\n", err)
			}
		case dstUnpacked:
			// Die Quelle kann schon losgelassen haben: Kopie nur anhalten,
			// damit nichts verloren geht.
			if err := s.halt(ctx, id, out); err != nil {
				fmt.Fprintf(out, "✗ Kopie anhalten: %v\n", err)
			} else if st, err := s.load(id, "ziel"); err == nil && st != nil && st.Stage == dstHalted {
				st.Lapsed = true
				if err := s.save(st); err != nil {
					fmt.Fprintf(out, "✗ %v\n", err)
				}
			}
		}
	}
}
