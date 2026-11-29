package leistungstest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Das eingebettete Skript ist benchmark.sh. Jede Änderung muss den
// Fingerabdruck bewusst mitändern; Fassungen, Ordner und Grenzen müssen zu
// denen passen, mit denen HostDeck vor dem Test prüft.
func TestSkriptUnveraendert(t *testing.T) {
	sum := sha256.Sum256(Script)
	if got := hex.EncodeToString(sum[:]); got != ScriptSHA256 {
		t.Fatalf("benchmark.sh hat sich geändert: %s, erwartet %s", got, ScriptSHA256)
	}
	pm := passmarkFiles["amd64"]
	arm := passmarkFiles["arm64"]
	for _, want := range []string{
		`GEEKBENCH="${GEEKBENCH:-1}"`, `PASSMARK="${PASSMARK:-0}"`, `SYSBENCH_SECONDS="${SYSBENCH_SECONDS:-120}"`,
		"GEEKBENCH_VERSION='" + GeekbenchVersion + "'", "PASSMARK_VERSION='" + PassMarkVersion + "'",
		`GEEKBENCH_DIR_NAME="Geekbench-${GEEKBENCH_VERSION}-Linux"`, "PASSMARK_DIR_NAME='" + passmarkDirName + "'",
		"GEEKBENCH_ARCHIVE_BYTES=" + strconv.Itoa(GeekbenchDownload), "GEEKBENCH_UNPACKED_BYTES=" + strconv.Itoa(GeekbenchUnpacked),
		"GEEKBENCH_MIN_RAM_KB=" + strconv.Itoa(geekbenchMinRAMKiB), "PASSMARK_NEED_BYTES=" + strconv.Itoa(passmarkNeed),
		"RESERVE_BYTES=" + strconv.Itoa(reserveBytes), `"$GEEKBENCH_INSTALL_DIR/geekbench$GEEKBENCH_MAJOR"`,
		"PM_BIN='" + pm.bin + "'", "PM_BIN='" + arm.bin + "'",
		"PM_ZIP_BYTES=5646190", "NCURSES_BYTES=97504", "TINFO_BYTES=328276",
		"PM_ZIP_BYTES=2588994", "NCURSES_BYTES=88288", "TINFO_BYTES=321512",
	} {
		if !bytes.Contains(Script, []byte(want)) {
			t.Errorf("Skript ohne %q", want)
		}
	}
	if _, err := exec.LookPath("bash"); err == nil {
		if out, err := exec.Command("bash", "-n", "benchmark.sh").CombinedOutput(); err != nil {
			t.Fatalf("bash -n: %v\n%s", err, out)
		}
	}
}

func TestMessuebersichtLesen(t *testing.T) {
	dir := t.TempDir()
	copyDir(t, "testdata/messung", dir)
	write(t, filepath.Join(dir, "02-geekbench", "geekbench.log"), "Geekbench 7.1.0\n\n  Single-Core Score          1234\n  Multi-Core Score           4567\n")
	var r Result
	parseInto(&r, dir)
	if r.SysbenchSingle != 1065.44 || r.SysbenchMulti != 4333.51 || r.Threads != 4 {
		t.Fatalf("Sysbench: %+v", r)
	}
	if r.GeekSingle != 1234 || r.GeekMulti != 4567 || r.GeekURL != "" || r.GeekVersion != "" || r.GeekWhy != "zu wenig Platz unter /var/cache/hostdeck/leistungstest: frei 1,2 GB, nötig 2,0 GB (davon 0,5 GB Reserve)" {
		t.Fatalf("Geekbench: %+v", r)
	}
	if r.PassMarkVersion != "11.0 Build 1004" || r.PassMarkCPU != 11193.702026289639 || r.PassMarkSingle != 3337.7266162045203 || r.PassMarkWhy != "" {
		t.Fatalf("PassMark: %q %v %v %q", r.PassMarkVersion, r.PassMarkCPU, r.PassMarkSingle, r.PassMarkWhy)
	}
	if r.CPU != "Intel(R) Xeon(R) Processor @ 2.10GHz" || r.VCPUs != 4 {
		t.Fatalf("System: %q %d", r.CPU, r.VCPUs)
	}
	if len(r.Steal) != 3 || r.Steal[0].Phase != "PassMark" || r.Steal[0].Intervals != 67 {
		t.Fatalf("Steal-Phasen: %+v", r.Steal)
	}
	m := r.Steal[2]
	if m.Phase != "Sysbench 4 Threads" || m.Intervals != 5 || m.Mean != 0.85 || m.Max != 2 || m.MaxVCPU != 4 || m.LoadMean == nil || *m.LoadMean != 1.25 || *m.LoadMax != 2 {
		t.Fatalf("Steal Multi: %+v", m)
	}
	if !strings.Contains(r.Summary, "CPU-PERFORMANCEMESSUNG") {
		t.Fatal("Übersicht fehlt")
	}
}

func TestStealMitGeekbenchUndLink(t *testing.T) {
	sum := "1. Benchmark-Konfiguration\nPassMark PerformanceTest: nicht gelaufen: passmark.com liefert nicht mehr die gepruefte Fassung (Pruefsumme passt nicht, vermutlich eine neue Version). Ungepruefte Programme startet das Skript nicht; die neue Fassung kommt mit dem naechsten Update\nGeekbench: 7.1.0 (Single-Core und Multi-Core)\n\n3. Benchmark-Ergebnisse\nGeekbench-Ergebnis (oeffentliche URL, sofern vorhanden):\nhttps://browser.geekbench.com/v7/cpu/123456\n\n4. CPU-Steal-Time (mpstat)\n\n[Geekbench 7]\nSekundenintervalle: 200\nSteal, Mittel aller Intervalle: 3.10 %\nSteal, Maximum (CPU all): 12.50 %\nIntervalle mit >=10 % / >=20 % Steal: 4 / 0\nKeine Intervalle mit CPU-Arbeit >=20 % beobachtet\n\n5. Messprotokolle\n"
	dir := t.TempDir()
	write(t, filepath.Join(dir, "00-Messuebersicht.txt"), sum)
	var r Result
	parseInto(&r, dir)
	if r.GeekURL != "https://browser.geekbench.com/v7/cpu/123456" || r.GeekVersion != "7.1.0" || r.GeekWhy != "" {
		t.Fatalf("Geekbench: %q %q %q", r.GeekURL, r.GeekVersion, r.GeekWhy)
	}
	if r.PassMarkWhy != "passmark.com liefert nicht mehr die geprüfte Fassung (Prüfsumme passt nicht, vermutlich eine neue Version). Ungeprüfte Programme startet das Skript nicht; die neue Fassung kommt mit dem nächsten Update" || r.PassMarkVersion != "" || r.PassMarkCPU != 0 {
		t.Fatalf("PassMark: %+v", r)
	}
	if len(r.Steal) != 1 || r.Steal[0].Over10 != 4 || r.Steal[0].Max != 12.5 || r.Steal[0].LoadMean != nil {
		t.Fatalf("Steal: %+v", r.Steal)
	}
}

// fakeScript tut, was benchmark.sh am Ende hinterlässt.
const fakeScript = `#!/bin/bash
set -eu
[[ "$HOME" == "$PWD" ]] || { echo "HOME falsch: $HOME" >&2; exit 9; }
echo "GEEKBENCH=$GEEKBENCH PASSMARK=$PASSMARK SYSBENCH_SECONDS=$SYSBENCH_SECONDS BENCH_TOOLS_DIR=$BENCH_TOOLS_DIR BENCH_USER_AGENT=${BENCH_USER_AGENT:-}"
S=20261109-120000
D="$HOME/vps-cpu-evidence-$S"
mkdir -p "$D/03-sysbench"
cp -r "$FIXTURE/." "$D/"
printf 'https://browser.geekbench.com/v6/cpu/1/claim?key=abc\n' > "$HOME/geekbench-private-claim-$S.txt"
if [[ "${OHNE_ZIP:-}" != 1 ]]; then (cd "$HOME" && zip -q -r "vps-cpu-evidence-$S.zip" "vps-cpu-evidence-$S"); fi
exit "${CODE:-0}"
`

func rig(t *testing.T, script string, env ...string) *Service {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash fehlt")
	}
	fix, _ := filepath.Abs("testdata/messung")
	head := "#!/bin/bash\nexport FIXTURE=" + fix + "\n"
	for _, e := range env {
		head += "export " + e + "\n"
	}
	return &Service{Dir: filepath.Join(t.TempDir(), "leistungstest"), Tools: filepath.Join(t.TempDir(), "programme"), Script: []byte(head + script), Host: "testserver", Grace: 5 * time.Second}
}

func TestLaufLegtErgebnisAb(t *testing.T) {
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip fehlt")
	}
	s := rig(t, fakeScript)
	s.Agent = "HostDeck/test"
	// Geekbench 6 aus HostDeck 1.0 räumt der Test vorher weg.
	write(t, filepath.Join(s.legacy(), "Geekbench-6.7.1-Linux", "geekbench6"), "alt")
	var out bytes.Buffer
	r, err := s.Run(context.Background(), Options{Geekbench: true, PassMark: true, Seconds: 30}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "GEEKBENCH=1 PASSMARK=1 SYSBENCH_SECONDS=30 BENCH_TOOLS_DIR="+s.Tools+" BENCH_USER_AGENT=HostDeck/test") {
		t.Fatalf("Umgebung: %s", out.String())
	}
	if !strings.Contains(out.String(), "Alte Testprogramme entfernt: Geekbench 6.7.1") {
		t.Fatalf("Aufräumen fehlt: %s", out.String())
	}
	if _, err := os.Stat(s.legacy()); !os.IsNotExist(err) {
		t.Fatal("Geekbench 6 liegt noch da")
	}
	if r.ID != "20261109-120000" || r.State != StateIncomplete || r.Host != "testserver" || r.SysbenchMulti != 4333.51 || !r.Claim || r.ZipSize == 0 || r.Packed || !r.PassMark || r.PassMarkCPU == 0 {
		t.Fatalf("Ergebnis: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(s.work(), "vps-cpu-evidence-"+r.ID)); !os.IsNotExist(err) {
		t.Fatal("Messordner liegt noch im Arbeitsordner")
	}
	fi, err := os.Stat(filepath.Join(s.Dir, r.ID+".claim"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("Claim-Datei: %v %v", fi, err)
	}
	if l, err := s.Claim(r.ID); err != nil || !strings.HasSuffix(l, "claim?key=abc") {
		t.Fatalf("Claim: %q %v", l, err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 || list[0].Summary != "" || list[0].SysbenchSingle != 1065.44 {
		t.Fatalf("Liste: %+v %v", list, err)
	}
	rep, err := s.Report(r.ID)
	if err != nil || !strings.Contains(rep.Summary, "Sysbench multi-core") {
		t.Fatalf("Bericht: %v", err)
	}
	p, err := s.ZipPath(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range zr.File {
		found = found || f.Name == "vps-cpu-evidence-20261109-120000/00-Messuebersicht.txt"
	}
	zr.Close()
	if !found {
		t.Fatal("ZIP ohne Messübersicht")
	}
	if err := s.Delete(r.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatal("nach Löschen noch da")
	}
	if err := s.Delete(r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("zweites Löschen: %v", err)
	}
}

func TestOhneZipPacktHostdeckSelbst(t *testing.T) {
	s := rig(t, fakeScript, "OHNE_ZIP=1", "CODE=1")
	r, err := s.Run(context.Background(), Options{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateIncomplete || r.Code != 1 || !r.Packed || r.ZipSize == 0 || r.Seconds != DefaultSeconds || r.Geekbench || r.PassMark {
		t.Fatalf("Ergebnis: %+v", r)
	}
	zr, err := zip.OpenReader(filepath.Join(s.Dir, r.ID+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["vps-cpu-evidence-20261109-120000/03-sysbench/multi-core-sysbench.log"] {
		t.Fatalf("ZIP: %v", names)
	}
}

func TestOhneMessungBleibtAusgabe(t *testing.T) {
	s := rig(t, "echo 'APT-Installation fehlgeschlagen.' >&2\nexit 1\n")
	s.Now = func() time.Time { return time.Date(2026, 11, 9, 12, 0, 0, 0, time.Local) }
	r, err := s.Run(context.Background(), Options{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateFailed || r.ID != "20261109-120000" || len(r.Tail) != 1 || r.Tail[0] != "APT-Installation fehlgeschlagen." {
		t.Fatalf("Ergebnis: %+v", r)
	}
	if list, _ := s.List(); len(list) != 1 {
		t.Fatal("gescheiterter Test fehlt in der Liste")
	}
}

// Abbrechen schickt SIGTERM; das Skript schreibt wie bei Strg+C seine
// Übersicht (hier nachgestellt), HostDeck packt den Rest.
func TestAbbrechen(t *testing.T) {
	script := `S=20261109-130000
D="$HOME/vps-cpu-evidence-$S"
mkdir -p "$D"
finish() { echo "Status: Unvollstaendig" > "$D/00-Messuebersicht.txt"; exit 143; }
trap finish TERM
echo bereit
sleep 30 & wait
`
	s := rig(t, script)
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw, _ := os.Pipe()
	go func() {
		buf := make([]byte, 64)
		n, _ := pr.Read(buf)
		if strings.Contains(string(buf[:n]), "bereit") {
			cancel()
		}
	}()
	start := time.Now()
	r, err := s.Run(ctx, Options{}, pw)
	pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("Abbrechen dauerte zu lange")
	}
	if r.State != StateCancelled || r.ID != "20261109-130000" || !r.Packed {
		t.Fatalf("Ergebnis: %+v", r)
	}
}

func TestEinstellungen(t *testing.T) {
	for _, o := range []Options{{Seconds: 5}, {Seconds: 4000}, {Seconds: -1}} {
		if err := o.Check(); !errors.Is(err, ErrOptions) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	if err := (Options{}).Check(); err != nil {
		t.Fatal(err)
	}
	s := &Service{Dir: t.TempDir()}
	for _, id := range []string{"../x", "2026", "20261109-120000/../a", ""} {
		if _, err := s.ZipPath(id); !errors.Is(err, ErrBadID) {
			t.Errorf("%q: %v", id, err)
		}
	}
}

// fakeRoot baut einen Server mit allen Programmen außer sysbench und
// mpstat, 8 GB Arbeitsspeicher und reichlich Platz.
func fakeRoot(t *testing.T, arch string) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	for _, c := range []string{"zip", "unzip", "curl", "tar", "lscpu", "nproc", "stdbuf", "tee", "mktemp", "sha256sum", "awk", "sed", "grep", "vmstat", "apt-get", "dpkg-deb"} {
		write(t, filepath.Join(root, "usr/bin", c), "")
		os.Chmod(filepath.Join(root, "usr/bin", c), 0o755)
	}
	write(t, filepath.Join(root, "etc/ssl/certs/ca-certificates.crt"), "x")
	write(t, filepath.Join(root, "proc/meminfo"), "MemTotal:        8123456 kB\nMemFree:         1000 kB\n")
	s := &Service{Dir: filepath.Join(root, "lt"), Tools: filepath.Join(root, "var/cache/hostdeck/leistungstest"), Root: root, Arch: arch,
		Free: func(string) (int64, error) { return 50e9, nil }}
	return s, root
}

func TestPaketeUndTestprogramme(t *testing.T) {
	s, root := fakeRoot(t, "arm64")
	in := s.Info()
	if strings.Join(in.Missing, " ") != "sysbench sysstat" || in.NoApt {
		t.Fatalf("Pakete: %+v", in)
	}
	if in.GeekbenchOK || !strings.Contains(in.GeekbenchWhy, "nur für x86_64") || in.GeekbenchVersion != "7.1.0" {
		t.Fatalf("arm64 ohne Geekbench: %+v", in)
	}
	if !in.PassMarkOK || in.PassMarkReady || in.PassMarkDownload != 2998794 {
		t.Fatalf("arm64 mit PassMark: %+v", in)
	}
	// Auch heruntergeladen bleibt Geekbench auf arm64 aus; das Skript prüft
	// die Architektur zuerst.
	write(t, filepath.Join(s.Tools, geekbenchDirName, geekbenchBinName), "")
	os.Chmod(filepath.Join(s.Tools, geekbenchDirName, geekbenchBinName), 0o755)
	if in := s.Info(); in.GeekbenchOK || !in.GeekbenchReady {
		t.Fatalf("Geekbench da, aber arm64: %+v", in)
	}
	s.Arch = "amd64"
	if in := s.Info(); !in.GeekbenchOK || !in.GeekbenchReady || in.GeekbenchDownload != GeekbenchDownload || in.PassMarkDownload != 6071970 {
		t.Fatalf("amd64: %+v", in)
	}
	os.Remove(filepath.Join(root, "usr/bin/apt-get"))
	os.Remove(filepath.Join(root, "etc/ssl/certs/ca-certificates.crt"))
	in = s.Info()
	if !in.NoApt || in.Missing[len(in.Missing)-1] != "ca-certificates" {
		t.Fatalf("ohne apt: %+v", in)
	}
}

func TestTestprogrammeVorabPruefen(t *testing.T) {
	s, root := fakeRoot(t, "amd64")
	// Zu wenig Arbeitsspeicher für Geekbench 7.
	write(t, filepath.Join(root, "proc/meminfo"), "MemTotal:        2014000 kB\n")
	if in := s.Info(); in.GeekbenchOK || in.GeekbenchWhy != "Geekbench 7 braucht laut Primate Labs 4 GB Arbeitsspeicher; dieser Server hat 2,1 GB." || !in.PassMarkOK {
		t.Fatalf("2 GB: %+v", in)
	}
	// Ein 4-GB-VPS zeigt etwas weniger an und reicht.
	write(t, filepath.Join(root, "proc/meminfo"), "MemTotal:        3906000 kB\n")
	if in := s.Info(); !in.GeekbenchOK {
		t.Fatalf("4 GB: %+v", in)
	}
	// Zu wenig Platz: Geekbench braucht Archiv, entpackt und Reserve.
	var asked string
	s.Free = func(dir string) (int64, error) { asked = dir; return 1.2e9, nil }
	in := s.Info()
	if in.GeekbenchOK || in.GeekbenchWhy != "Für Geekbench ist zu wenig Platz unter "+s.Tools+": frei 1,2 GB, nötig 2,0 GB (davon 0,5 GB Reserve)." || !in.PassMarkOK {
		t.Fatalf("1,2 GB frei: %+v", in)
	}
	// Gefragt wird am nächsten vorhandenen Ordner, wie im Skript.
	if asked != root {
		t.Fatalf("Platz gefragt für %q", asked)
	}
	s.Free = func(string) (int64, error) { return 0.4e9, nil }
	if in := s.Info(); in.PassMarkOK || !strings.HasPrefix(in.PassMarkWhy, "Für PassMark ist zu wenig Platz") {
		t.Fatalf("0,4 GB frei: %+v", in)
	}
	// Schon heruntergeladen braucht es keinen Platz mehr.
	for _, f := range []string{passmarkFiles["amd64"].bin, "lib/libncurses.so.5", "lib/libtinfo.so.5"} {
		write(t, filepath.Join(s.Tools, passmarkDirName, f), "")
	}
	os.Chmod(filepath.Join(s.Tools, passmarkDirName, passmarkFiles["amd64"].bin), 0o755)
	if in := s.Info(); !in.PassMarkOK || !in.PassMarkReady {
		t.Fatalf("PassMark da: %+v", in)
	}
	// Ohne dpkg-deb holt das Skript die Bibliotheken nicht.
	os.RemoveAll(filepath.Join(s.Tools, passmarkDirName))
	s.Free = nil
	s.Free = func(string) (int64, error) { return 50e9, nil }
	os.Remove(filepath.Join(root, "usr/bin/dpkg-deb"))
	if in := s.Info(); in.PassMarkOK || !strings.HasPrefix(in.PassMarkWhy, "dpkg-deb fehlt") {
		t.Fatalf("ohne dpkg-deb: %+v", in)
	}
	// Unlesbarer Platz: Das Skript prüft selbst.
	s.Free = func(string) (int64, error) { return 0, errors.New("kaputt") }
	if in := s.Info(); !in.GeekbenchOK {
		t.Fatalf("Platz unbekannt: %+v", in)
	}
	// Architektur ohne PassMark.
	s.Arch = "riscv64"
	if in := s.Info(); in.PassMarkOK || in.GeekbenchOK {
		t.Fatalf("riscv64: %+v", in)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Im EXIT-Trap nach einem Signal gab ein nacktes `return` in
// analyze_mpstat den Signal-Status zurück, und `set -e` beendete finish()
// mitten in der Messübersicht. Mit `return 0` läuft finish() durch.
func TestAnalyseImTrapNachSignal(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("ohne bash")
	}
	src := string(Script)
	i := strings.Index(src, "\nanalyze_mpstat() {")
	if i < 0 {
		t.Fatal("analyze_mpstat fehlt")
	}
	j := strings.Index(src[i:], "\n}\n")
	fn := src[i : i+j+3]
	prog := "set -euo pipefail\n" + fn + `
finish() { analyze_mpstat /gibt-es-nicht 'Geekbench 7'; analyze_mpstat /gibt-es-nicht 'Sysbench 1 Thread'; echo ENDE; }
trap 'finish $?' EXIT
trap 'exit 143' TERM
kill -TERM $$
sleep 5
`
	out, _ := exec.Command("bash", "-c", prog).CombinedOutput()
	if !strings.Contains(string(out), "[Sysbench 1 Thread]") || !strings.Contains(string(out), "ENDE") {
		t.Fatalf("finish() bricht nach einem Signal ab:\n%s", out)
	}
}

// Echter Abbruch mit GEEKBENCH=0 nach der ersten Sysbench-Phase: Das Skript
// schreibt die ganze Messübersicht samt Steal und packt seine ZIP selbst.
// Braucht root, sysbench, mpstat und zip; dauert etwa eine halbe Minute.
func TestEchterAbbruchOhneGeekbench(t *testing.T) {
	if testing.Short() || os.Geteuid() != 0 {
		t.Skip("nur als root, nicht mit -short")
	}
	for _, p := range []string{"bash", "sysbench", "mpstat", "vmstat", "zip", "awk"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("ohne " + p)
		}
	}
	s := &Service{Dir: filepath.Join(t.TempDir(), "leistungstest"), Tools: filepath.Join(t.TempDir(), "programme"), Host: "testserver", Grace: 30 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw, _ := os.Pipe()
	go func() {
		var seen strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := pr.Read(buf)
			seen.Write(buf[:n])
			if strings.Contains(seen.String(), "START Sysbench Multi-Core") {
				time.Sleep(2 * time.Second)
				cancel()
				return
			}
			if err != nil {
				return
			}
		}
	}()
	r, err := s.Run(ctx, Options{Seconds: 10}, pw)
	pw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if r.State != StateCancelled || r.Packed || r.ZipSize == 0 {
		t.Fatalf("Ergebnis: Stand %s, von HostDeck gepackt %v, ZIP %d", r.State, r.Packed, r.ZipSize)
	}
	single := false
	for _, st := range r.Steal {
		if st.Phase == "Sysbench 1 Thread" && st.Intervals > 0 {
			single = true
		}
	}
	full, err := s.Report(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !single || !strings.Contains(full.Summary, "5. Messprotokolle") {
		t.Fatalf("Messübersicht unvollständig (Steal %+v):\n%s", r.Steal, full.Summary)
	}
}

func TestTestprogrammeAufraeumenUndEntfernen(t *testing.T) {
	s, _ := fakeRoot(t, "amd64")
	file := func(path string, n int) {
		t.Helper()
		write(t, path, strings.Repeat("x", n))
	}
	file(filepath.Join(s.legacy(), "Geekbench-6.7.1-Linux.tar.gz"), 500)
	file(filepath.Join(s.legacy(), "Geekbench-6.7.1-Linux", "geekbench6"), 1000)
	file(filepath.Join(s.Tools, geekbenchDirName, geekbenchBinName), 300)
	os.Chmod(filepath.Join(s.Tools, geekbenchDirName, geekbenchBinName), 0o755)
	file(filepath.Join(s.Tools, passmarkDirName, "readme.txt"), 20)
	file(filepath.Join(s.Tools, "Geekbench-7.0.2-Linux", "geekbench7"), 200)
	file(filepath.Join(s.Tools, "PassMark-PerformanceTest-10.2.1003", "readme.txt"), 10)
	file(filepath.Join(s.Tools, ".einrichten-AbCd1234", "geekbench.tar.gz"), 40)
	file(filepath.Join(s.Tools, ".lauf-Xy987654", "results_cpu.yml"), 5)
	file(filepath.Join(s.Tools, "fremd.txt"), 7)
	// Ein Verweis in einem Laufordner zeigt nach draußen; Aufräumen löscht
	// nur den Verweis.
	outside := filepath.Join(t.TempDir(), "draussen.txt")
	file(outside, 3)
	os.Symlink(outside, filepath.Join(s.Tools, ".lauf-Xy987654", "verweis"))
	if in := s.Info(); in.ProgramsBytes != 500+1000+300+20+200+10+40+5+7 {
		t.Fatalf("belegt: %d", in.ProgramsBytes)
	}
	gone, n, err := s.Tidy()
	if err != nil || n != 500+1000+200+10+40+5 {
		t.Fatalf("Aufräumen: %v %d %v", gone, n, err)
	}
	if strings.Join(gone, ", ") != "Geekbench 6.7.1, Reste eines abgebrochenen Tests, Geekbench 7.0.2, PassMark 10.2.1003" {
		t.Fatalf("weg: %q", gone)
	}
	if !s.geekbenchReady() {
		t.Fatal("aktuelles Geekbench ist weg")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("Aufräumen ist dem Verweis gefolgt")
	}
	if gone, n, err := s.Tidy(); len(gone) != 0 || n != 0 || err != nil {
		t.Fatalf("zweites Aufräumen: %v %d %v", gone, n, err)
	}
	n, err = s.RemovePrograms()
	if err != nil || n != 300+20 {
		t.Fatalf("Entfernen: %d %v", n, err)
	}
	// Unbekanntes bleibt, also auch der Ordner.
	if es, _ := os.ReadDir(s.Tools); len(es) != 1 || es[0].Name() != "fremd.txt" {
		t.Fatalf("übrig: %v", es)
	}
	if in := s.Info(); in.GeekbenchReady || in.ProgramsBytes != 7 || !in.GeekbenchOK {
		t.Fatalf("nachher: %+v", in)
	}
	os.Remove(filepath.Join(s.Tools, "fremd.txt"))
	if _, err := s.RemovePrograms(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Tools); !os.IsNotExist(err) {
		t.Fatal("leerer Ordner der Testprogramme bleibt")
	}
	// Ohne Ordner ist nichts zu tun.
	if gone, n, err := s.Tidy(); len(gone) != 0 || n != 0 || err != nil {
		t.Fatalf("ohne Ordner: %v %d %v", gone, n, err)
	}
}

// Tests aus HostDeck 1.0 nennen keine Geekbench-Version: Das war 6.7.1.
func TestAlteErgebnisseSindGeekbench6(t *testing.T) {
	s := &Service{Dir: t.TempDir()}
	write(t, filepath.Join(s.Dir, "20261109-120000.json"), `{"id":"20261109-120000","stand":"fertig","geekbench":true,"geekbench_1":1500,"geekbench_n":5200,"sekunden":120}`)
	write(t, filepath.Join(s.Dir, "20261109-130000.json"), `{"id":"20261109-130000","stand":"fertig","geekbench":true,"geekbench_version":"7.1.0","geekbench_1":2100,"sekunden":120}`)
	write(t, filepath.Join(s.Dir, "20261109-140000.json"), `{"id":"20261109-140000","stand":"unvollstaendig","geekbench":true,"geekbench_grund":"zu wenig Platz","sekunden":120}`)
	list, err := s.List()
	if err != nil || len(list) != 3 {
		t.Fatalf("Liste: %v %v", list, err)
	}
	if list[2].GeekVersion != LegacyGeekbench || list[1].GeekVersion != "7.1.0" || list[0].GeekVersion != "" {
		t.Fatalf("Versionen: %q %q %q", list[2].GeekVersion, list[1].GeekVersion, list[0].GeekVersion)
	}
}
