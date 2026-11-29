// Package leistungstest führt benchmark.sh als Lauf von HostDeck aus:
// auf Wunsch PassMark PerformanceTest und Geekbench 7, dann Sysbench, alles
// mit mpstat und vmstat, danach Messübersicht und Support-ZIP.
//
// Das Skript steckt im Programm (benchmark.sh, eingebettet). Es lädt
// PassMark und Geekbench nur in der geprüften Fassung (feste SHA-256) und
// startet sie als Benutzer nobody, PassMark zusätzlich ohne Netz. Die
// Programme liegen deshalb nicht im Datenordner (nur root), sondern in Tools
// (/var/cache/hostdeck/leistungstest).
// HostDeck setzt nur die Umgebung: HOME zeigt auf den Arbeitsordner, weil ein
// systemd-Dienst ohne Benutzer kein $HOME hat und das Skript mit set -u
// sonst abbricht. Was das Skript ablegt, räumt HostDeck danach in den
// Ergebnisordner: je Test eine ZIP, eine Kurzfassung (JSON) und, falls
// Geekbench einen geliefert hat, den privaten Claim-Link.
package leistungstest

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/ort"
)

// Script ist benchmark.sh, wie HostDeck es ausführt.
//
//go:embed benchmark.sh
var Script []byte

// ScriptSHA256 ist der Fingerabdruck von benchmark.sh. Ändert sich das
// Skript, muss er bewusst mitgeändert werden (Test).
const ScriptSHA256 = "025731a976379d399d7b2d0fb58493d71c7950f1d2f8f52c01b0b56bbf1d3298"

// Die Fassungen der Testprogramme, die das Skript festpinnt (mit Prüfsumme).
// Eine neue Fassung kommt mit einem Update von HostDeck.
const (
	GeekbenchVersion = "7.1.0"
	PassMarkVersion  = "11.0 Build 1004"
	// LegacyGeekbench lief in allen Tests vor HostDeck 1.1; deren
	// Kurzfassung nennt keine Version.
	LegacyGeekbench = "6.7.1"
)

// Ordner, Größen und Grenzen, wie benchmark.sh sie verwendet (Test).
const (
	geekbenchDirName = "Geekbench-" + GeekbenchVersion + "-Linux"
	geekbenchBinName = "geekbench7"
	passmarkDirName  = "PassMark-PerformanceTest-11.0.1004"

	GeekbenchDownload  = 484515924  // Archiv
	GeekbenchUnpacked  = 1009518416 // entpackt
	geekbenchMinRAMKiB = 3500000    // Primate Labs nennt 4 GB
	passmarkNeed       = 30000000   // Platz für ZIP, Pakete und Ordner
	reserveBytes       = 512000000  // bleibt nach dem Einrichten mindestens frei
)

// passmarkFiles sind Programmname und Download (ZIP und die zwei Pakete
// libncurses5 und libtinfo5 aus Debian 12) je Architektur.
var passmarkFiles = map[string]struct {
	bin      string
	download int64
}{
	"amd64": {"PerformanceTest_Linux_x86-64", 5646190 + 97504 + 328276},
	"arm64": {"PerformanceTest_Linux_ARM64", 2588994 + 88288 + 321512},
}

// Dauer je Sysbench-Test in Sekunden.
const (
	DefaultSeconds = 120 // wie im Skript
	MinSeconds     = 10
	MaxSeconds     = 1800
)

// Path ist der Suchpfad für das Skript und die Prüfung der Pakete.
const Path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// WorkDir ist der Arbeitsordner im Ergebnisordner: HOME des Skripts. Bis
// HostDeck 1.0 lag dort unter benchmarks/ auch Geekbench 6 (legacyDir).
const WorkDir = "arbeit"

const legacyDir = "benchmarks"

// Fehler.
var (
	ErrNotFound = errors.New("diesen Test kennt HostDeck nicht")
	ErrBadID    = errors.New("ungültige Kennung eines Tests")
	ErrOptions  = errors.New("ungültige Einstellung")
)

// Stände eines Tests.
const (
	StateDone       = "fertig"         // alle Phasen ohne Fehler
	StateIncomplete = "unvollstaendig" // mindestens eine Phase ging schief
	StateCancelled  = "abgebrochen"
	StateFailed     = "gescheitert" // keine Messung entstanden
)

var idRe = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}$`)

// ValidID prüft eine Kennung wie 20261109-151738.
func ValidID(id string) bool { return idRe.MatchString(id) }

// Options sind die Einstellungen eines Tests.
type Options struct {
	Geekbench bool `json:"geekbench"`
	PassMark  bool `json:"passmark"`
	// Seconds je Sysbench-Test; 0 heißt DefaultSeconds.
	Seconds int `json:"sekunden"`
}

func (o Options) seconds() int {
	if o.Seconds == 0 {
		return DefaultSeconds
	}
	return o.Seconds
}

// Check prüft die Einstellungen.
func (o Options) Check() error {
	if s := o.seconds(); s < MinSeconds || s > MaxSeconds {
		return fmt.Errorf("%w: die Dauer je Sysbench-Test muss zwischen %d und %d Sekunden liegen", ErrOptions, MinSeconds, MaxSeconds)
	}
	return nil
}

// Steal ist die Auswertung von mpstat für eine Phase, so wie das Skript
// sie in die Messübersicht schreibt.
type Steal struct {
	Phase     string   `json:"phase"`
	Intervals int      `json:"sekunden"`
	Mean      float64  `json:"mittel"`
	Max       float64  `json:"spitze"`
	MaxVCPU   float64  `json:"spitze_vcpu"`
	Over10    int      `json:"ueber10"`
	Over20    int      `json:"ueber20"`
	LoadMean  *float64 `json:"last_mittel,omitempty"`
	LoadMax   *float64 `json:"last_spitze,omitempty"`
}

// Result ist die Kurzfassung eines Tests.
type Result struct {
	ID        string    `json:"id"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"ende"`
	State     string    `json:"stand"`
	Code      int       `json:"code"` // Rückgabewert des Skripts; -1: abgebrochen
	Host      string    `json:"server,omitempty"`
	CPU       string    `json:"prozessor,omitempty"` // Model name aus lscpu
	VCPUs     int       `json:"vcpus,omitempty"`
	Geekbench bool      `json:"geekbench"`
	PassMark  bool      `json:"passmark,omitempty"`
	Seconds   int       `json:"sekunden"`
	Threads   int       `json:"threads,omitempty"`

	SysbenchSingle float64 `json:"sysbench_1,omitempty"` // events per second
	SysbenchMulti  float64 `json:"sysbench_n,omitempty"`
	// GeekVersion ist die Fassung von Geekbench. Punkte von Geekbench 6 und 7
	// lassen sich nicht vergleichen.
	GeekVersion string `json:"geekbench_version,omitempty"`
	GeekSingle  int    `json:"geekbench_1,omitempty"`
	GeekMulti   int    `json:"geekbench_n,omitempty"`
	GeekURL     string `json:"geekbench_link,omitempty"`
	// GeekWhy: Geekbench war gewählt, lief aber nicht (etwa zu wenig Platz).
	GeekWhy string `json:"geekbench_grund,omitempty"`
	// PassMark: CPU Mark (SUMM_CPU) und Einzelkern (CPU_SINGLETHREAD) aus
	// results_cpu.yml, wie auf cpubenchmark.net.
	PassMarkVersion string  `json:"passmark_version,omitempty"`
	PassMarkCPU     float64 `json:"passmark_cpu,omitempty"`
	PassMarkSingle  float64 `json:"passmark_1,omitempty"`
	PassMarkWhy     string  `json:"passmark_grund,omitempty"`
	Steal           []Steal `json:"steal,omitempty"`

	Claim   bool  `json:"claim_link,omitempty"` // privater Claim-Link liegt vor
	ZipSize int64 `json:"zip,omitempty"`        // Größe der ZIP; 0: keine
	// Summary ist 00-Messuebersicht.txt; die Liste lässt sie weg.
	Summary string `json:"uebersicht,omitempty"`
	// Tail sind die letzten Zeilen der Ausgabe, wenn keine Messübersicht
	// entstand (etwa weil Pakete fehlten).
	Tail []string `json:"ausgabe,omitempty"`
	// Packed: Das Skript konnte keine ZIP bauen; HostDeck hat den Ordner selbst
	// gepackt.
	Packed bool `json:"von_sbm_gepackt,omitempty"` // Kennung im Datenformat
}

// Info sagt dem Leitstand, was vor einem Test gilt.
type Info struct {
	Arch             string `json:"arch"`
	Threads          int    `json:"threads"`
	Seconds          int    `json:"sekunden"`
	GeekbenchVersion string `json:"geekbench_version"`
	GeekbenchOK      bool   `json:"geekbench_moeglich"`
	GeekbenchReady   bool   `json:"geekbench_da"` // schon heruntergeladen
	GeekbenchWhy     string `json:"geekbench_grund,omitempty"`
	// Download und entpackte Größe von Geekbench.
	GeekbenchDownload int64 `json:"geekbench_download"`
	GeekbenchUnpacked int64 `json:"geekbench_entpackt"`

	PassMarkVersion  string `json:"passmark_version"`
	PassMarkOK       bool   `json:"passmark_moeglich"`
	PassMarkReady    bool   `json:"passmark_da"`
	PassMarkWhy      string `json:"passmark_grund,omitempty"`
	PassMarkDownload int64  `json:"passmark_download"` // ZIP und Debian-Pakete

	Missing []string `json:"pakete_fehlen"`
	NoApt   bool     `json:"ohne_apt,omitempty"` // fehlende Pakete, aber kein apt-get
	// ProgramsBytes ist, was die heruntergeladenen Testprogramme belegen,
	// auch alte Fassungen; 0: nichts da.
	ProgramsBytes int64 `json:"testprogramme_belegt,omitempty"`
}

// Service führt Tests aus und verwaltet die Ergebnisse.
type Service struct {
	Dir    string           // Ergebnisordner, etwa /var/lib/hostdeck/leistungstest
	Script []byte           // nil: das eingebettete benchmark.sh
	Arch   string           // leer: runtime.GOARCH
	Host   string           // Name des Servers für die Liste
	Now    func() time.Time // nil: time.Now
	// Root ist die Wurzel für die Prüfung der Pakete (Tests); leer: /.
	Root string
	// Bash ist die Shell; leer: /bin/bash.
	Bash string
	// Grace ist die Zeit zwischen SIGTERM und SIGKILL beim Abbrechen;
	// 0: 90 Sekunden.
	Grace time.Duration
	// Tools ist der Ordner der Testprogramme; leer: ort.BenchToolsDir. Er
	// muss für nobody erreichbar sein, liegt also nicht im Datenordner.
	Tools string
	// Agent ist die Kennung bei Downloads (User-Agent); leer: die des Skripts.
	Agent string
	// Free liefert den freien Platz am Ordner (Tests); nil: statfs.
	Free func(dir string) (int64, error)

	mu sync.Mutex // ein Test zur Zeit; die Laufsperre hält der Aufrufer
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) arch() string {
	if s.Arch != "" {
		return s.Arch
	}
	return runtime.GOARCH
}

func (s *Service) script() []byte {
	if s.Script != nil {
		return s.Script
	}
	return Script
}

func (s *Service) work() string { return filepath.Join(s.Dir, WorkDir) }

func (s *Service) rooted(p string) string {
	if s.Root == "" {
		return p
	}
	return filepath.Join(s.Root, p)
}

// packages ist die Liste aus benchmark.sh: Programm und Paket dazu.
var packages = [][2]string{
	{"sysbench", "sysbench"}, {"mpstat", "sysstat"}, {"vmstat", "procps"}, {"zip", "zip"}, {"unzip", "unzip"},
	{"curl", "curl"}, {"tar", "tar"}, {"lscpu", "util-linux"}, {"nproc", "coreutils"}, {"stdbuf", "coreutils"},
	{"tee", "coreutils"}, {"mktemp", "coreutils"}, {"sha256sum", "coreutils"}, {"awk", "mawk"}, {"sed", "sed"}, {"grep", "grep"},
}

func (s *Service) have(cmd string) bool {
	for _, d := range filepath.SplitList(Path) {
		fi, err := os.Stat(s.rooted(filepath.Join(d, cmd)))
		if err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return true
		}
	}
	return false
}

// Missing sind die Pakete, die das Skript vor dem Test installieren würde.
func (s *Service) Missing() []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range packages {
		if s.have(p[0]) || seen[p[1]] {
			continue
		}
		seen[p[1]] = true
		out = append(out, p[1])
	}
	if fi, err := os.Stat(s.rooted("/etc/ssl/certs/ca-certificates.crt")); err != nil || fi.Size() == 0 {
		out = append(out, "ca-certificates")
	}
	return out
}

func (s *Service) tools() string {
	if s.Tools != "" {
		return s.Tools
	}
	return ort.BenchToolsDir
}

func (s *Service) legacy() string { return filepath.Join(s.work(), legacyDir) }

func (s *Service) free(dir string) (int64, error) {
	if s.Free != nil {
		return s.Free(dir)
	}
	return freeBytes(dir)
}

// executable sagt, ob path eine ausführbare Datei ist.
func executable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

func readable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

func (s *Service) geekbenchReady() bool {
	return executable(filepath.Join(s.tools(), geekbenchDirName, geekbenchBinName))
}

func (s *Service) passmarkReady() bool {
	pm, ok := passmarkFiles[s.arch()]
	dir := filepath.Join(s.tools(), passmarkDirName)
	return ok && executable(filepath.Join(dir, pm.bin)) &&
		readable(filepath.Join(dir, "lib", "libncurses.so.5")) && readable(filepath.Join(dir, "lib", "libtinfo.so.5"))
}

// memKiB ist MemTotal aus /proc/meminfo; 0: unbekannt.
func (s *Service) memKiB() int64 {
	for _, l := range strings.Split(readSmall(s.rooted("/proc/meminfo")), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "MemTotal:" {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n
		}
	}
	return 0
}

// spaceWhy prüft wie das Skript, ob need Bytes samt Reserve frei sind.
// Leer: genug Platz oder nicht lesbar (dann prüft das Skript).
func (s *Service) spaceWhy(what string, need int64) string {
	dir := s.tools()
	for dir != filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		dir = filepath.Dir(dir)
	}
	free, err := s.free(dir)
	if err != nil || free >= need+reserveBytes {
		return ""
	}
	return fmt.Sprintf("Für %s ist zu wenig Platz unter %s: frei %s, nötig %s (davon %s Reserve).", what, s.tools(), gbText(free), gbText(need+reserveBytes), gbText(reserveBytes))
}

// gbText schreibt Bytes als GB mit einer Stelle und deutschem Komma.
func gbText(n int64) string {
	return strings.Replace(strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64), ".", ",", 1) + " GB"
}

// SizeText schreibt Bytes wie der Leitstand: unter 1 GB in MB, sonst in GB.
func SizeText(n int64) string {
	if n >= 1e9 {
		return gbText(n)
	}
	return strconv.FormatInt((n+5e5)/1e6, 10) + " MB"
}

func dirBytes(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// ProgramsSize zählt, was die Testprogramme belegen, auch Geekbench 6 im
// alten Arbeitsordner.
func (s *Service) ProgramsSize() int64 { return dirBytes(s.tools()) + dirBytes(s.legacy()) }

// stale sagt, ob ein Eintrag im Ordner der Testprogramme weg kann: alte
// Fassungen und Reste von Einrichtung oder Lauf. all: auch die aktuellen
// Fassungen. Unbekanntes bleibt. Gibt den Namen für Protokoll und Ausgabe.
func stale(name string, all bool) (string, bool) {
	switch {
	case strings.HasPrefix(name, ".einrichten-"), strings.HasPrefix(name, ".lauf-"):
		return "Reste eines abgebrochenen Tests", true
	case strings.HasPrefix(name, "Geekbench-") && strings.HasSuffix(name, "-Linux"):
		return "Geekbench " + strings.TrimSuffix(strings.TrimPrefix(name, "Geekbench-"), "-Linux"), all || name != geekbenchDirName
	case strings.HasPrefix(name, "PassMark-PerformanceTest-"):
		v := strings.TrimPrefix(name, "PassMark-PerformanceTest-")
		if name == passmarkDirName {
			v = PassMarkVersion
		}
		return "PassMark " + v, all || name != passmarkDirName
	}
	return "", false
}

// sweep entfernt Geekbench 6 aus dem alten Arbeitsordner und im Ordner der
// Testprogramme, was stale nennt. Der Aufrufer hält die Laufsperre.
func (s *Service) sweep(all bool) (gone []string, freed int64, err error) {
	seen := map[string]bool{}
	drop := func(path, what string) {
		n := dirBytes(path)
		if e := os.RemoveAll(path); e != nil {
			if err == nil {
				err = e
			}
			return
		}
		freed += n
		if !seen[what] {
			seen[what] = true
			gone = append(gone, what)
		}
	}
	if _, e := os.Lstat(s.legacy()); e == nil {
		what := "Geekbench 6"
		if _, e := os.Stat(filepath.Join(s.legacy(), "Geekbench-"+LegacyGeekbench+"-Linux")); e == nil {
			what = "Geekbench " + LegacyGeekbench
		}
		drop(s.legacy(), what)
	}
	es, e := os.ReadDir(s.tools())
	if e != nil && !errors.Is(e, fs.ErrNotExist) && err == nil {
		err = e
	}
	for _, en := range es {
		if what, ok := stale(en.Name(), all); ok {
			drop(filepath.Join(s.tools(), en.Name()), what)
		}
	}
	if all {
		// Nur leer: Unbekanntes bleibt liegen.
		_ = os.Remove(s.tools())
	}
	return gone, freed, err
}

// Tidy räumt auf, was ein älteres HostDeck oder ein abgebrochener Test
// liegen ließ: Geekbench 6 im Arbeitsordner, ältere Fassungen von Geekbench
// und PassMark und halbfertige Ordner. Der Aufrufer hält die Laufsperre.
// Gibt zurück, was weg ist und wie viel frei wurde.
func (s *Service) Tidy() ([]string, int64, error) { return s.sweep(false) }

// RemovePrograms löscht alle heruntergeladenen Testprogramme. Der nächste
// Test mit PassMark oder Geekbench lädt sie neu. Der Aufrufer hält die
// Laufsperre. Gibt zurück, wie viel frei wurde.
func (s *Service) RemovePrograms() (int64, error) {
	_, n, err := s.sweep(true)
	return n, err
}

// Info beschreibt, was ein Test jetzt bräuchte.
func (s *Service) Info() Info {
	in := Info{Arch: s.arch(), Threads: runtime.NumCPU(), Seconds: DefaultSeconds, Missing: s.Missing(),
		GeekbenchVersion: GeekbenchVersion, GeekbenchDownload: GeekbenchDownload, GeekbenchUnpacked: GeekbenchUnpacked,
		PassMarkVersion: PassMarkVersion}
	in.GeekbenchReady = s.geekbenchReady()
	in.PassMarkReady = s.passmarkReady()
	in.ProgramsBytes = s.ProgramsSize()
	mem := s.memKiB()
	switch {
	case in.Arch != "amd64":
		in.GeekbenchWhy = "Geekbench " + GeekbenchVersion + " für Linux gibt es nur für x86_64 (ARM nur als Vorschau ohne Support); dieser Server hat " + in.Arch + "."
	case mem > 0 && mem < geekbenchMinRAMKiB:
		in.GeekbenchWhy = "Geekbench 7 braucht laut Primate Labs 4 GB Arbeitsspeicher; dieser Server hat " + gbText(mem*1024) + "."
	case !in.GeekbenchReady:
		in.GeekbenchWhy = s.spaceWhy("Geekbench", GeekbenchDownload+GeekbenchUnpacked)
	}
	in.GeekbenchOK = in.GeekbenchWhy == ""
	pm, ok := passmarkFiles[in.Arch]
	switch {
	case !ok:
		in.PassMarkWhy = "PassMark PerformanceTest gibt es für x86_64 und ARM64; dieser Server hat " + in.Arch + "."
	case !in.PassMarkReady && !s.have("dpkg-deb"):
		in.PassMarkWhy = "dpkg-deb fehlt; damit holt das Skript die Bibliotheken für PassMark aus den Debian-Paketen."
	case !in.PassMarkReady:
		in.PassMarkWhy = s.spaceWhy("PassMark", passmarkNeed)
	}
	in.PassMarkOK = in.PassMarkWhy == ""
	in.PassMarkDownload = pm.download
	if len(in.Missing) > 0 && !s.have("apt-get") {
		in.NoApt = true
	}
	if in.Missing == nil {
		in.Missing = []string{}
	}
	return in
}

// tail behält die letzten Zeilen der Ausgabe.
type tail struct {
	out   io.Writer
	lines []string
	part  []byte
}

const tailLines = 40

func (t *tail) Write(p []byte) (int, error) {
	n, err := t.out.Write(p)
	t.part = append(t.part, p[:n]...)
	for {
		i := bytes.IndexAny(t.part, "\r\n")
		if i < 0 {
			break
		}
		if l := strings.TrimRight(string(t.part[:i]), " "); l != "" {
			t.lines = append(t.lines, l)
			if len(t.lines) > tailLines {
				t.lines = t.lines[len(t.lines)-tailLines:]
			}
		}
		t.part = t.part[i+1:]
	}
	if len(t.part) > 4096 {
		t.part = nil
	}
	return n, err
}

const evidencePrefix = "vps-cpu-evidence-"

// evidence liefert die Messordner im Arbeitsordner.
func (s *Service) evidence() map[string]bool {
	out := map[string]bool{}
	es, _ := os.ReadDir(s.work())
	for _, e := range es {
		if e.IsDir() && strings.HasPrefix(e.Name(), evidencePrefix) && ValidID(strings.TrimPrefix(e.Name(), evidencePrefix)) {
			out[e.Name()] = true
		}
	}
	return out
}

// Run führt einen Test aus. Die Ausgabe des Skripts geht an out. Endet
// ctx, bekommt das Skript SIGTERM, schreibt seine Messübersicht und packt
// die ZIP wie bei Strg+C.
func (s *Service) Run(ctx context.Context, opt Options, out io.Writer) (Result, error) {
	if err := opt.Check(); err != nil {
		return Result{}, err
	}
	if !s.mu.TryLock() {
		return Result{}, errors.New("es läuft schon ein Leistungstest")
	}
	defer s.mu.Unlock()
	if sum := sha256.Sum256(s.script()); s.Script == nil && hex.EncodeToString(sum[:]) != ScriptSHA256 {
		return Result{}, errors.New("benchmark.sh im Programm ist beschädigt")
	}
	if err := os.MkdirAll(s.work(), 0o700); err != nil {
		return Result{}, err
	}
	script := filepath.Join(s.work(), "benchmark.sh")
	if err := writeFile(script, s.script(), 0o700); err != nil {
		return Result{}, err
	}
	// Geekbench 6 und alte Fassungen weg, bevor das Skript Platz prüft.
	if gone, n, err := s.Tidy(); len(gone) > 0 || err != nil {
		if err != nil {
			fmt.Fprintf(out, "Aufräumen der alten Testprogramme ging nicht ganz: %v\n", err)
		}
		if len(gone) > 0 {
			fmt.Fprintf(out, "Alte Testprogramme entfernt: %s (%s frei)\n", strings.Join(gone, ", "), SizeText(n))
		}
	}
	before := s.evidence()
	bash := s.Bash
	if bash == "" {
		bash = "/bin/bash"
	}
	start := s.now()
	t := &tail{out: out}
	cmd := exec.Command(bash, script)
	cmd.Dir = s.work()
	cmd.Env = []string{"PATH=" + Path, "HOME=" + s.work(), "LANG=C.UTF-8", "GEEKBENCH=" + onOff(opt.Geekbench), "PASSMARK=" + onOff(opt.PassMark),
		"SYSBENCH_SECONDS=" + strconv.Itoa(opt.seconds()), "BENCH_TOOLS_DIR=" + s.tools()}
	if s.Agent != "" {
		cmd.Env = append(cmd.Env, "BENCH_USER_AGENT="+s.Agent)
	}
	// Ein Proxy, den der Dienst kennt, gilt auch für die Downloads.
	for _, k := range []string{"https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.Stdout, cmd.Stderr = t, t
	grace := s.Grace
	if grace == 0 {
		grace = 90 * time.Second
	}
	err := runGroup(ctx, cmd, grace)
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		return Result{}, err
	}
	res := Result{Start: start, End: s.now(), Code: code, Host: s.Host, Geekbench: opt.Geekbench, PassMark: opt.PassMark, Seconds: opt.seconds()}
	if ctx.Err() != nil {
		res.State = StateCancelled
	}
	// Den neuen Messordner suchen.
	var dir string
	for name := range s.evidence() {
		if !before[name] && name > dir {
			dir = name
		}
	}
	if dir == "" {
		res.ID = start.Local().Format("20060102-150405")
		if res.State == "" {
			res.State = StateFailed
		}
		res.Tail = t.lines
		return res, s.save(res)
	}
	res.ID = strings.TrimPrefix(dir, evidencePrefix)
	full := filepath.Join(s.work(), dir)
	parseInto(&res, full)
	if res.State == "" {
		res.State = StateDone
		if code != 0 || strings.Contains(res.Summary, "Status: Unvollstaendig") {
			res.State = StateIncomplete
		}
	}
	if res.Summary == "" {
		res.Tail = t.lines
	}
	if err := s.collect(&res, dir); err != nil {
		return res, err
	}
	return res, s.save(res)
}

// collect legt ZIP und Claim-Link in den Ergebnisordner und entfernt den
// Messordner; die ZIP enthält ihn ganz.
func (s *Service) collect(res *Result, dir string) error {
	full := filepath.Join(s.work(), dir)
	zipDst := filepath.Join(s.Dir, res.ID+".zip")
	if err := os.Rename(full+".zip", zipDst); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := packDir(full, zipDst); err != nil {
			return fmt.Errorf("Messordner packen: %w", err)
		}
		res.Packed = true
	}
	if fi, err := os.Stat(zipDst); err == nil {
		res.ZipSize = fi.Size()
	}
	claim := filepath.Join(s.work(), "geekbench-private-claim-"+res.ID+".txt")
	if b, err := os.ReadFile(claim); err == nil {
		if err := writeFile(filepath.Join(s.Dir, res.ID+".claim"), b, 0o600); err != nil {
			return err
		}
		os.Remove(claim)
		res.Claim = true
	}
	return os.RemoveAll(full)
}

func onOff(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

func (s *Service) save(res Result) error {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(s.Dir, res.ID+".json"), append(b, '\n'), 0o600)
}

func writeFile(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".hostdeck-neu"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// packDir packt einen Messordner so, wie zip -r es täte: mit dem Ordner
// als oberster Ebene.
func packDir(dir, dst string) error {
	f, err := os.OpenFile(dst+".hostdeck-neu", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	base := filepath.Dir(dir)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		w, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		r, err := os.Open(p)
		if err != nil {
			return err
		}
		defer r.Close()
		_, err = io.Copy(w, r)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst + ".hostdeck-neu")
		return err
	}
	return os.Rename(dst+".hostdeck-neu", dst)
}

// ---------- Messübersicht lesen ----------

var (
	sysbenchRe = regexp.MustCompile(`(?m)^Sysbench (single|multi)-core:.*events per second:\s*([0-9.]+)`)
	threadsRe  = regexp.MustCompile(`(?m)^Sysbench: 1 Thread und ([0-9]+) Threads`)
	gbURLRe    = regexp.MustCompile(`https://browser\.geekbench\.com/v[0-9]+/cpu/[0-9]+`)
	gbScoreRe  = regexp.MustCompile(`(?m)^\s*(Single|Multi)-Core Score:?\s+([0-9]+)\s*$`)
	gbVerRe    = regexp.MustCompile(`(?m)^Geekbench: ([0-9]+\.[0-9]+\.[0-9]+) \(`)
	gbWhyRe    = regexp.MustCompile(`(?m)^Geekbench [0-9.]+: nicht gelaufen: (.+?)\s*$`)
	pmVerRe    = regexp.MustCompile(`(?m)^PassMark PerformanceTest: ([0-9][0-9.]* Build [0-9]+) \(`)
	pmWhyRe    = regexp.MustCompile(`(?m)^PassMark PerformanceTest: nicht gelaufen: (.+?)\s*$`)
	pmDoneRe   = regexp.MustCompile(`(?m)^\s*Results Complete: true\s*$`)
	modelRe    = regexp.MustCompile(`(?m)^Model name:\s+(.+?)\s*$`)
	vcpuRe     = regexp.MustCompile(`(?m)^Verfuegbare vCPUs:\n([0-9]+)`)
	stealHead  = regexp.MustCompile(`^\[(.+)\]$`)
	pctRe      = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?) %`)
)

func readSmall(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	return string(b)
}

func parseInto(res *Result, dir string) {
	sum := readSmall(filepath.Join(dir, "00-Messuebersicht.txt"))
	res.Summary = sum
	for _, m := range sysbenchRe.FindAllStringSubmatch(sum, -1) {
		v, _ := strconv.ParseFloat(m[2], 64)
		if m[1] == "single" {
			res.SysbenchSingle = v
		} else {
			res.SysbenchMulti = v
		}
	}
	if m := threadsRe.FindStringSubmatch(sum); m != nil {
		res.Threads, _ = strconv.Atoi(m[1])
	}
	res.GeekURL = gbURLRe.FindString(sum)
	res.Steal = parseSteal(sum)
	if m := gbVerRe.FindStringSubmatch(sum); m != nil {
		res.GeekVersion = m[1]
	}
	if m := gbWhyRe.FindStringSubmatch(sum); m != nil {
		res.GeekWhy = germanText(m[1])
	}
	if m := pmVerRe.FindStringSubmatch(sum); m != nil {
		res.PassMarkVersion = m[1]
	}
	if m := pmWhyRe.FindStringSubmatch(sum); m != nil {
		res.PassMarkWhy = germanText(m[1])
	}
	if pm := readSmall(filepath.Join(dir, "01-passmark", "results_cpu.yml")); pmDoneRe.MatchString(pm) {
		res.PassMarkCPU = yamlNum(pm, "SUMM_CPU")
		res.PassMarkSingle = yamlNum(pm, "CPU_SINGLETHREAD")
	}
	gb := readSmall(filepath.Join(dir, "02-geekbench", "geekbench.log"))
	for _, m := range gbScoreRe.FindAllStringSubmatch(gb, -1) {
		v, _ := strconv.Atoi(m[2])
		if m[1] == "Single" && res.GeekSingle == 0 {
			res.GeekSingle = v
		} else if m[1] == "Multi" && res.GeekMulti == 0 {
			res.GeekMulti = v
		}
	}
	sys := readSmall(filepath.Join(dir, "system.txt"))
	if m := modelRe.FindStringSubmatch(sys); m != nil {
		res.CPU = m[1]
	}
	if m := vcpuRe.FindStringSubmatch(sys); m != nil {
		res.VCPUs, _ = strconv.Atoi(m[1])
	}
}

// Das Skript schreibt nur ASCII (LC_ALL=C). Für den Leitstand bekommen
// seine Gründe Umlaute und ein deutsches Komma zurück (Test: jedes Wort aus
// den Gründen im Skript steht hier).
var (
	umlauts = strings.NewReplacer(
		"Eintraege", "Einträge", "Fuer", "Für", "fuer", "für", "Loeschung", "Löschung",
		"Pruefsumme", "Prüfsumme", "Ungepruefte", "Ungeprüfte", "gepruefte", "geprüfte",
		"ausfuehrbare", "ausführbare", "enthaelt", "enthält", "laesst", "lässt", "liess", "ließ",
		"naechsten", "nächsten", "pruefen", "prüfen", "unvollstaendig", "unvollständig",
		"noetig", "nötig", "moeglich", "möglich", "faellt", "fällt", "spaeter", "später",
	)
	decimalRe = regexp.MustCompile(`([0-9])\.([0-9]) GB`)
)

func germanText(s string) string { return decimalRe.ReplaceAllString(umlauts.Replace(s), "$1,$2 GB") }

// yamlNum liest eine Zahl wie „  SUMM_CPU: 11193.70“ aus results_cpu.yml.
func yamlNum(text, key string) float64 {
	for _, l := range strings.Split(text, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
		if !ok || k != key {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || f < 0 {
			return 0
		}
		return f
	}
	return 0
}

// parseSteal liest Abschnitt 4 der Messübersicht.
func parseSteal(sum string) []Steal {
	var out []Steal
	var cur *Steal
	sc := bufio.NewScanner(strings.NewReader(sum))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := stealHead.FindStringSubmatch(line); m != nil {
			out = append(out, Steal{Phase: m[1]})
			cur = &out[len(out)-1]
			continue
		}
		if cur == nil {
			continue
		}
		if line == "" || strings.HasPrefix(line, "5. ") {
			cur = nil
			continue
		}
		pcts := pctRe.FindAllStringSubmatch(line, -1)
		num := func(i int) float64 {
			if i >= len(pcts) {
				return 0
			}
			v, _ := strconv.ParseFloat(pcts[i][1], 64)
			return v
		}
		switch {
		case strings.HasPrefix(line, "Sekundenintervalle:"):
			cur.Intervals, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Sekundenintervalle:")))
		case strings.HasPrefix(line, "Steal, Mittel aller Intervalle:"):
			cur.Mean = num(0)
		case strings.HasPrefix(line, "Steal, Maximum (CPU all):"):
			cur.Max = num(0)
		case strings.HasPrefix(line, "Maximaler Steal einer einzelnen vCPU:"):
			cur.MaxVCPU = num(0)
		case strings.HasPrefix(line, "Intervalle mit >=10 % / >=20 % Steal:"):
			f := strings.Fields(strings.TrimPrefix(line, "Intervalle mit >=10 % / >=20 % Steal:"))
			if len(f) == 3 {
				cur.Over10, _ = strconv.Atoi(f[0])
				cur.Over20, _ = strconv.Atoi(f[2])
			}
		case strings.HasPrefix(line, "Steal bei CPU-Arbeit"):
			if i := strings.Index(line, "Mittel"); i >= 0 {
				p := pctRe.FindAllStringSubmatch(line[i:], -1)
				if len(p) == 2 {
					a, _ := strconv.ParseFloat(p[0][1], 64)
					b, _ := strconv.ParseFloat(p[1][1], 64)
					cur.LoadMean, cur.LoadMax = &a, &b
				}
			}
		}
	}
	// Phasen ohne Messung (etwa Geekbench ausgelassen) zählen nicht.
	keep := out[:0]
	for _, x := range out {
		if x.Intervals > 0 {
			keep = append(keep, x)
		}
	}
	return keep
}

// ---------- Ergebnisse ----------

// List liefert alle Tests, die neuesten zuerst, ohne Messübersicht.
func (s *Service) List() ([]Result, error) {
	es, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Result{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Result{}
	for _, e := range es {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !ValidID(id) || !e.Type().IsRegular() {
			continue
		}
		r, err := s.Report(id)
		if err != nil {
			continue
		}
		r.Summary = ""
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// Report liefert einen Test samt Messübersicht.
func (s *Service) Report(id string) (Result, error) {
	if !ValidID(id) {
		return Result{}, ErrBadID
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, id+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Result{}, ErrNotFound
	}
	if err != nil {
		return Result{}, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return Result{}, fmt.Errorf("%s: %w", id, err)
	}
	if r.Geekbench && r.GeekVersion == "" && (r.GeekSingle > 0 || r.GeekMulti > 0 || r.GeekURL != "") {
		r.GeekVersion = LegacyGeekbench
	}
	if r.ZipSize > 0 {
		if _, err := os.Stat(filepath.Join(s.Dir, id+".zip")); err != nil {
			r.ZipSize = 0
		}
	}
	return r, nil
}

// ZipPath ist die ZIP eines Tests.
func (s *Service) ZipPath(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrBadID
	}
	p := filepath.Join(s.Dir, id+".zip")
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return "", ErrNotFound
	}
	return p, nil
}

// ZipName ist der Dateiname beim Herunterladen, wie ihn das Skript
// vergibt.
func ZipName(id string) string { return evidencePrefix + id + ".zip" }

// Claim liefert den privaten Claim-Link von Geekbench.
func (s *Service) Claim(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrBadID
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, id+".claim"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	link := strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])
	if !strings.HasPrefix(link, "https://browser.geekbench.com/") {
		return "", ErrNotFound
	}
	return link, nil
}

// Delete entfernt einen Test.
func (s *Service) Delete(id string) error {
	if !ValidID(id) {
		return ErrBadID
	}
	if _, err := os.Stat(filepath.Join(s.Dir, id+".json")); errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	for _, ext := range []string{".zip", ".claim", ".json"} {
		if err := os.Remove(filepath.Join(s.Dir, id+ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
