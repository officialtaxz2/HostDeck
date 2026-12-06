package verbund

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/outdir"
)

// NebenFile markiert einen Nebenserver (im Datenordner). Fehlt sie, ist der
// Server ein eigenständiger Leitstand oder ein Hauptserver.
const NebenFile = "nebenserver.json"

// Neben beschreibt, mit welchem Hauptserver dieser Server gekoppelt ist.
type Neben struct {
	Haupt string `json:"hauptserver"`
	// Name ist der Name, unter dem der Hauptserver diesen Server führt.
	Name string `json:"name,omitempty"`
	// Key ist der Fingerabdruck des Schlüssels des Hauptservers.
	Key   string    `json:"schluessel"`
	Since time.Time `json:"seit"`
	// Code: Prüfsumme des Einmal-Codes beim Koppeln mit Befehl. Solange sie
	// steht, ist die Kopplung offen und das Gespräch nimmt nur das Hallo an.
	Code string `json:"code_hash,omitempty"`
	// Base ist die Adresse des Leitstands (https://…) für Links in
	// Mitteilungen; der Hauptserver gibt sie weiter.
	Base string `json:"leitstand,omitempty"`
}

// LoadNeben liest die Markierung; nil: kein Nebenserver.
func LoadNeben(dataDir string) *Neben {
	b, err := os.ReadFile(filepath.Join(dataDir, NebenFile))
	if err != nil {
		return nil
	}
	var n Neben
	if json.Unmarshal(b, &n) != nil {
		// Unlesbar heißt trotzdem Nebenserver: lieber keinen Zugang von
		// außen als einen ungewollten.
		return &Neben{Haupt: "?"}
	}
	return &n
}

// SaveNeben schreibt die Markierung, nur für root lesbar.
func SaveNeben(dataDir string, n *Neben) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(n, "", "  ")
	return outdir.WritePrivate(filepath.Join(dataDir, NebenFile), append(b, '\n'))
}

// RemoveNeben nimmt die Markierung weg.
func RemoveNeben(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, NebenFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// RootKeys ist authorized_keys von root.
const RootKeys = "/root/.ssh/authorized_keys"

// AddKey trägt die Zeile des Hauptservers ein. Frühere Zeilen von HostDeck
// fallen weg: Ein Nebenserver hat genau einen Hauptserver. Andere Zeilen
// bleiben byte-gleich.
func AddKey(path, line string) error {
	if strings.ContainsAny(line, "\r\n") {
		return errors.New("Zeile für authorized_keys enthält einen Umbruch")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	kept, _ := withoutOwn(old)
	if len(kept) > 0 && !bytes.HasSuffix(kept, []byte("\n")) {
		kept = append(kept, '\n')
	}
	kept = append(kept, []byte(line+"\n")...)
	return writeKeys(path, kept)
}

// RemoveKeys nimmt alle Zeilen von HostDeck heraus und sagt, wie viele es
// waren.
func RemoveKeys(path string) (int, error) {
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	kept, n := withoutOwn(old)
	if n == 0 {
		return 0, nil
	}
	return n, writeKeys(path, kept)
}

// HasKey sagt, ob eine Zeile von HostDeck mit diesem Schlüssel eingetragen ist.
func HasKey(path string, pub ssh.PublicKey) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	want := pub.Marshal()
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		if !ownLine(sc.Text()) {
			continue
		}
		k, _, _, _, err := ssh.ParseAuthorizedKey(sc.Bytes())
		if err == nil && bytes.Equal(k.Marshal(), want) {
			return true
		}
	}
	return false
}

func ownLine(l string) bool {
	f := strings.Fields(l)
	return len(f) > 0 && strings.HasPrefix(f[len(f)-1], LineMark) && strings.Contains(l, `command="`+GespraechCommand+`"`)
}

func withoutOwn(b []byte) ([]byte, int) {
	var out bytes.Buffer
	n := 0
	for _, l := range bytes.SplitAfter(b, []byte("\n")) {
		if len(l) == 0 {
			continue
		}
		if ownLine(strings.TrimRight(string(l), "\r\n")) {
			n++
			continue
		}
		out.Write(l)
	}
	return out.Bytes(), n
}

// writeKeys schreibt authorized_keys über eine neue Datei und Umbenennen,
// mit den Rechten 0600; sshd liest sonst eine halbe Datei.
func writeKeys(path string, b []byte) error {
	tmp := path + ".hostdeck-neu"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s: %v", path, err)
	}
	return nil
}
