package leistungstest

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Diese Tests prüfen einzelne Funktionen aus benchmark.sh, ohne PassMark
// oder Geekbench zu laden oder zu starten (Geekbench lädt öffentlich hoch).

// scriptFuncs holt Funktionen aus benchmark.sh.
func scriptFuncs(t *testing.T, names ...string) string {
	t.Helper()
	src := string(Script)
	var b strings.Builder
	for _, n := range names {
		i := strings.Index(src, "\n"+n+"() {")
		if i < 0 {
			t.Fatalf("%s fehlt in benchmark.sh", n)
		}
		j := strings.Index(src[i:], "\n}\n")
		b.WriteString(src[i : i+j+3])
	}
	return b.String()
}

func needBash(t *testing.T, more ...string) {
	t.Helper()
	for _, p := range append([]string{"bash"}, more...) {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("ohne " + p)
		}
	}
}

func bash(t *testing.T, prog string, env ...string) string {
	t.Helper()
	cmd := exec.Command("bash", "-c", "set -Eeuo pipefail\n"+prog)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash: %v\n%s", err, out)
	}
	return string(out)
}

// fetch_verified behält eine Datei nur mit passender Prüfsumme, versucht
// die nächste Adresse nur bei einem Fehler, und meldet eine andere Fassung
// (andere Prüfsumme oder größer als erwartet) als FETCH_CHANGED.
func TestDownloadMitPruefsumme(t *testing.T) {
	needBash(t, "sha256sum", "awk")
	bin := t.TempDir()
	// curl nur zum Schein: Die Adresse sagt, was passiert.
	write(t, filepath.Join(bin, "curl"), `#!/bin/bash
printf '%s\n' "$*" >> "$CURL_LOG"
while [[ $# -gt 1 ]]; do [[ $1 == -o ]] && out=$2; shift; done
case $1 in
  https://gut.test/*) printf hallo > "$out" ;;
  https://anders.test/*) printf anders > "$out" ;;
  https://gross.test/*) exit 63 ;;
  https://weg.test/*) printf 404; exit 22 ;;
  https://zu.test/*) printf 403; exit 22 ;;
  *) printf 000; exit 7 ;;
esac
`)
	os.Chmod(filepath.Join(bin, "curl"), 0o755)
	sum := sha256.Sum256([]byte("hallo"))
	sha := hex.EncodeToString(sum[:])
	dir := t.TempDir()
	log := filepath.Join(dir, "curl.log")
	prog := "BENCH_USER_AGENT='HostDeck/test'\n" + scriptFuncs(t, "fetch_verified", "fetch_reason") + `
run() { local rc=0; fetch_verified "$D/f" 5 ` + sha + ` "$@" 2>/dev/null || rc=$?; printf 'rc=%s changed=%s datei=%s\n' "$rc" "$FETCH_CHANGED" "$(cat "$D/f" 2>/dev/null || echo -)"; }
run https://gut.test/a
run https://kaputt.test/a https://gut.test/b
run https://anders.test/a
run https://gross.test/a
run https://kaputt.test/a
run https://anders.test/a https://gut.test/b
fetch_verified "$D/f" 5 ` + sha + ` https://anders.test/a 2>/dev/null || { fetch_reason passmark.com; echo "$SETUP_REASON"; }
fetch_verified "$D/f" 5 ` + sha + ` https://kaputt.test/a 2>/dev/null || { fetch_reason passmark.com; echo "$SETUP_REASON"; }
fetch_verified "$D/f" 5 ` + sha + ` https://weg.test/a https://kaputt.test/b 2>/dev/null || { fetch_reason passmark.com; echo "$SETUP_REASON"; }
fetch_verified "$D/f" 5 ` + sha + ` https://zu.test/a 2>/dev/null || { fetch_reason passmark.com; echo "$SETUP_REASON"; }
`
	out := bash(t, prog, "PATH="+bin+":"+os.Getenv("PATH"), "D="+dir, "CURL_LOG="+log)
	want := []string{
		"rc=0 changed=0 datei=hallo",
		"rc=0 changed=0 datei=hallo",
		"rc=1 changed=1 datei=-",
		"rc=1 changed=1 datei=-",
		"rc=1 changed=0 datei=-",
		// Eine geänderte Datei bei der ersten Adresse hält die zweite nicht
		// auf; FETCH_CHANGED zählt nur, wenn am Ende keine passte.
		"rc=0 changed=1 datei=hallo",
		"passmark.com liefert nicht mehr die gepruefte Fassung (Pruefsumme passt nicht, vermutlich eine neue Version). Ungepruefte Programme startet das Skript nicht; die neue Fassung kommt mit dem naechsten Update",
		"Download von passmark.com fehlgeschlagen; Netzwerk und TLS-Zertifikate pruefen",
		// HTTP-Fehler zählen nur mit curl-Code 22 (--fail), dann mit Status.
		"passmark.com hat die gepruefte Fassung nicht mehr (HTTP 404), vermutlich gibt es eine neue Version. Die neue Fassung kommt mit dem naechsten Update",
		"passmark.com lehnt den Download ab (HTTP 403); spaeter noch einmal versuchen",
	}
	if got := strings.Split(strings.TrimSpace(out), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Ausgabe:\n%s\nerwartet:\n%s", out, strings.Join(want, "\n"))
	}
	b, _ := os.ReadFile(log)
	first := strings.SplitN(string(b), "\n", 2)[0]
	for _, w := range []string{"--fail", "--proto =https", "--proto-redir =https", "--tlsv1.2", "--max-filesize 5", "--speed-limit 1024 --speed-time 60", "--user-agent HostDeck/test"} {
		if !strings.Contains(first, w) {
			t.Errorf("curl ohne %q: %s", w, first)
		}
	}
}

// tgz baut ein Archiv wie das von Primate Labs.
func tgz(t *testing.T, path string, entries []tar.Header) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		h := h
		body := ""
		if h.Typeflag == tar.TypeReg {
			body = "#!/bin/sh\necho nie starten\n"
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	zw.Close()
	f.Close()
}

// setup_geekbench prüft das Archiv, bevor es etwas entpackt, und legt
// Geekbench lesbar für nobody ab. Das Archiv ist nachgebaut; Geekbench
// selbst lädt und startet der Test nie.
func TestGeekbenchEinrichtenPrueftArchiv(t *testing.T) {
	needBash(t, "tar", "awk", "df")
	if runtime.GOARCH != "amd64" {
		t.Skip("setup_geekbench braucht x86_64")
	}
	if mem := (&Service{}).memKiB(); mem > 0 && mem < geekbenchMinRAMKiB {
		t.Skip("zu wenig Arbeitsspeicher für die Prüfung in setup_geekbench")
	}
	d := "Geekbench-7.1.0-Linux"
	reg := func(name string, mode int64) tar.Header {
		return tar.Header{Name: name, Mode: mode, Typeflag: tar.TypeReg}
	}
	dir := func(name string) tar.Header { return tar.Header{Name: name, Mode: 0o700, Typeflag: tar.TypeDir} }
	cases := []struct {
		name    string
		entries []tar.Header
		want    string
	}{
		{"gut", []tar.Header{dir(d + "/"), reg(d+"/geekbench7", 0o700), reg(d+"/geekbench.plxr", 0o600)}, "ok downloaded"},
		{"traversal", []tar.Header{dir(d + "/"), reg(d+"/geekbench7", 0o755), reg(d+"/../boese", 0o644)}, "unerwartete Eintraege im Geekbench-Archiv"},
		{"anderer-ordner", []tar.Header{dir(d + "/"), reg(d+"/geekbench7", 0o755), reg("anders/datei", 0o644)}, "unerwartete Eintraege im Geekbench-Archiv"},
		{"absolut", []tar.Header{dir(d + "/"), reg("/"+d+"/geekbench7", 0o755)}, "unerwartete Eintraege im Geekbench-Archiv"},
		{"verweis", []tar.Header{dir(d + "/"), reg(d+"/geekbench7", 0o755), {Name: d + "/lib", Linkname: "/etc", Typeflag: tar.TypeSymlink}}, "unerwartete Eintraege im Geekbench-Archiv"},
		{"ohne-programm", []tar.Header{dir(d + "/"), reg(d+"/geekbench.plxr", 0o644)}, "Geekbench-Archiv enthaelt keine ausfuehrbare geekbench7-Datei"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tools := filepath.Join(t.TempDir(), "programme")
			archive := filepath.Join(t.TempDir(), "gb.tar.gz")
			tgz(t, archive, c.entries)
			prog := `GEEKBENCH_VERSION='7.1.0'; GEEKBENCH_MAJOR=7; GEEKBENCH_DIR_NAME=Geekbench-7.1.0-Linux
GEEKBENCH_ARCHIVE_URLS=(https://cdn.geekbench.test/x); GEEKBENCH_ARCHIVE_SHA256=egal
GEEKBENCH_ARCHIVE_BYTES=1000; GEEKBENCH_UNPACKED_BYTES=1000; GEEKBENCH_MIN_RAM_KB=` + "3500000" + `; RESERVE_BYTES=1000
BENCH_TOOLS_DIR="$TOOLS"; GEEKBENCH_INSTALL_DIR="$BENCH_TOOLS_DIR/$GEEKBENCH_DIR_NAME"
SETUP_REASON=''; FETCH_CHANGED=0; GEEKBENCH_SETUP=''; GB_BIN=''; STAGING=''
` + scriptFuncs(t, "gb_text", "mb_text", "free_bytes", "need_space", "tools_dir", "setup_failed", "new_staging", "setup_geekbench") + `
fetch_verified() { cp -- "$ARCHIVE" "$1"; }
if setup_geekbench > /dev/null 2>&1; then echo "ok $GEEKBENCH_SETUP"; else echo "$SETUP_REASON"; fi
ls -A "$BENCH_TOOLS_DIR"
`
			out := bash(t, prog, "TOOLS="+tools, "ARCHIVE="+archive)
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if !strings.HasPrefix(lines[0], c.want) {
				t.Fatalf("Ergebnis: %s", out)
			}
			// Kein halbfertiger Arbeitsordner bleibt liegen.
			for _, l := range lines[1:] {
				if strings.HasPrefix(l, ".einrichten-") {
					t.Fatalf("Arbeitsordner bleibt: %s", out)
				}
			}
			if c.name != "gut" {
				if _, err := os.Stat(filepath.Join(tools, d)); !os.IsNotExist(err) {
					t.Fatal("unsicheres Archiv wurde abgelegt")
				}
				return
			}
			bin := filepath.Join(tools, d, "geekbench7")
			if fi, err := os.Stat(bin); err != nil || fi.Mode().Perm() != 0o755 {
				t.Fatalf("geekbench7: %v %v", fi, err)
			}
			if fi, err := os.Stat(filepath.Join(tools, d, "geekbench.plxr")); err != nil || fi.Mode().Perm() != 0o644 {
				t.Fatalf("geekbench.plxr: %v %v", fi, err)
			}
			if fi, err := os.Stat(tools); err != nil || fi.Mode().Perm() != 0o755 {
				t.Fatalf("Ordner der Testprogramme: %v %v", fi, err)
			}
			// Beim nächsten Mal ist es da, und ein halber Ordner löscht das
			// Skript nicht von selbst.
			out = bash(t, prog, "TOOLS="+tools, "ARCHIVE=/gibt-es-nicht")
			if !strings.HasPrefix(out, "ok existing") {
				t.Fatalf("zweites Mal: %s", out)
			}
			os.Remove(bin)
			out = bash(t, prog, "TOOLS="+tools, "ARCHIVE="+archive)
			if !strings.Contains(out, "ist unvollstaendig (geekbench7 fehlt)") {
				t.Fatalf("halber Ordner: %s", out)
			}
		})
	}
}

// run_foreign startet Fremdprogramme als root nie als root: nobody, ohne
// Gruppen und Capabilities, mit leerer Umgebung, ohne-netz ohne Netz.
func TestFremdprogrammAlsNobody(t *testing.T) {
	needBash(t, "setpriv", "unshare", "id")
	if os.Geteuid() != 0 {
		t.Skip("nur als root")
	}
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	run := filepath.Join(dir, "lauf")
	os.Mkdir(run, 0o755)
	os.Chown(run, 65534, 65534)
	probe := `id -u; id -G; grep '^CapEff' /proc/self/status; grep '^NoNewPrivs' /proc/self/status; tail -n +3 /proc/net/dev | wc -l; env | sort | tr '\n' ' '; echo; pwd`
	prog := "FOREIGN_UID=65534; NETNS_NOTE=''\n" + scriptFuncs(t, "run_foreign") + `
run_foreign ohne-netz "$RUN" sh -c "$PROBE"
echo "---"
run_foreign netz "$RUN" sh -c "$PROBE"
echo "---"
echo "note=$NETNS_NOTE"
`
	out := bash(t, prog, "RUN="+run, "PROBE="+probe, "GEHEIM=nicht-weitergeben", "https_proxy=http://proxy.test:3128", "PATH=/usr/sbin:/usr/bin:/sbin:/bin")
	parts := strings.Split(out, "---\n")
	if len(parts) != 3 {
		t.Fatalf("Ausgabe: %s", out)
	}
	for i, p := range parts[:2] {
		l := strings.Split(strings.TrimSpace(p), "\n")
		if len(l) != 7 || l[0] != "65534" || l[1] != "65534" || l[2] != "CapEff:\t0000000000000000" || l[3] != "NoNewPrivs:\t1" || l[6] != run {
			t.Fatalf("Lauf %d: %q", i, l)
		}
		if strings.Contains(l[5], "GEHEIM") || !strings.Contains(l[5], "HOME="+run+" ") || !strings.Contains(l[5], "TMPDIR="+run+" ") {
			t.Fatalf("Umgebung %d: %s", i, l[5])
		}
		proxy := strings.Contains(l[5], "https_proxy=http://proxy.test:3128")
		if proxy != (i == 1) {
			t.Fatalf("Proxy in Lauf %d: %s", i, l[5])
		}
	}
	ohne := strings.Split(strings.TrimSpace(parts[0]), "\n")
	if strings.TrimSpace(parts[2]) == "note=" && ohne[4] != "1" {
		t.Fatalf("ohne Netz sieht %s Schnittstellen statt nur lo", ohne[4])
	}
	// Ohne setpriv startet das Skript nichts als root.
	prog = "FOREIGN_UID=65534; NETNS_NOTE=''\n" + scriptFuncs(t, "run_foreign") + `
rc=0; PATH=/gibt-es-nicht; run_foreign netz "$RUN" /bin/true 2>/dev/null || rc=$?; echo "rc=$rc"
`
	if out := bash(t, prog, "RUN="+run); strings.TrimSpace(out) != "rc=126" {
		t.Fatalf("ohne setpriv: %s", out)
	}
}

// Jeder Grund, den das Skript für ein ausgefallenes Testprogramm nennt,
// kommt im Leitstand mit Umlauten an.
func TestGruendeMitUmlauten(t *testing.T) {
	lit := regexp.MustCompile(`(?:setup_failed|SETUP_REASON=)\s*"([^"]*)"|(?:setup_failed|SETUP_REASON=)\s*'([^']*)'`)
	word := regexp.MustCompile(`[A-Za-z]*(?:ae|oe|ue)[A-Za-z]*|\bliess\b`)
	ok := map[string]bool{"neue": true}
	n := 0
	for _, m := range lit.FindAllStringSubmatch(string(Script), -1) {
		n++
		for _, w := range word.FindAllString(germanText(m[1]+m[2]), -1) {
			if !ok[w] {
				t.Errorf("%q in %q", w, m[0])
			}
		}
	}
	if n < 15 {
		t.Fatalf("nur %d Gründe gefunden", n)
	}
	if got := germanText("zu wenig Platz: frei 1.2 GB, noetig 2.0 GB (davon 0.5 GB Reserve)"); got != "zu wenig Platz: frei 1,2 GB, nötig 2,0 GB (davon 0,5 GB Reserve)" {
		t.Fatal(got)
	}
}
