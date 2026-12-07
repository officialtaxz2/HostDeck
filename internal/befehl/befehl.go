// Package befehl hält die eigenen Befehle der Projekte: Statt Images zu
// holen, neu zu bauen und neu zu starten, führt Aktualisieren für ein
// Projekt mit eigenem Befehl diesen aus (etwa „bash setup.sh --no-cache“).
//
// Ein Befehl läuft als root oder als Besitzer des Projektordners. Darum
// liegt er nicht im Projektordner, wo ein Container oder ein „git pull“ ihn
// ändern könnte, sondern in einer Datei von HostDeck, die nur root lesen und
// schreiben darf. Setzen geht am Server (sudo hostdeck befehl) oder im
// Leitstand mit frisch eingegebenem Passwort, beides über den Dienst.
package befehl

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Herkunft eines Befehls.
const (
	AmServer    = "am-server"   // hier gesetzt: mit sudo hostdeck befehl oder im Leitstand (Von)
	Verschieben = "verschieben" // per Verschieben von einem anderen Server
	Backup      = "backup"      // beim Wiederherstellen aus einem Backup
)

// Grenzen.
const (
	MaxLen          = 2000
	DefaultTimeout  = 45 * time.Minute
	MinTimeout      = time.Minute
	MaxTimeout      = 3 * time.Hour
	maxFile         = 16 << 10
	currentVersion  = 1
	fileSuffix      = ".json"
	tmpSuffix       = ".neu"
	dirMode         = 0o700
	fileMode        = 0o600
	maxOriginFromLn = 200
)

// Datei ist der eigene Befehl eines Projekts.
type Datei struct {
	Version       int           `json:"version"`
	Projekt       string        `json:"projekt"`
	Aktualisieren Aktualisieren `json:"aktualisieren"`
	Herkunft      Herkunft      `json:"herkunft"`
}

// Aktualisieren ist, was beim Aktualisieren läuft.
type Aktualisieren struct {
	Befehl string `json:"befehl"`
	// Ordner, in dem der Befehl läuft; leer: der Compose-Ordner. Er muss im
	// Projektordner liegen; das prüft das Aktualisieren.
	Ordner string `json:"ordner,omitempty"`
	// Zeitlimit wie „90m“; leer: DefaultTimeout.
	Zeitlimit string `json:"zeitlimit,omitempty"`
	// OhneGit: Liegt der Projektordner nicht in Git, läuft ein Befehl, der
	// Dateien im Projekt aufruft, nur damit. Nur am Server setzbar.
	OhneGit bool `json:"ohne_git,omitempty"`
}

// ImLeitstand steht bei einem hier gesetzten Befehl (AmServer) in Von, wenn
// er im Leitstand gesetzt wurde. Ältere Versionen lesen ihn als „am Server
// gesetzt“.
const ImLeitstand = "Leitstand"

// Herkunft sagt, woher der Befehl kam.
type Herkunft struct {
	Art  string    `json:"art"`
	Von  string    `json:"von,omitempty"` // Server oder Lauf, bei Verschieben und Backup
	Zeit time.Time `json:"zeit"`
}

// Timeout ist das Zeitlimit des Befehls.
func (d *Datei) Timeout() time.Duration {
	if d.Aktualisieren.Zeitlimit == "" {
		return DefaultTimeout
	}
	t, err := ParseTimeout(d.Aktualisieren.Zeitlimit)
	if err != nil {
		return DefaultTimeout
	}
	return t
}

// TimeoutText ist das Zeitlimit zum Lesen, etwa „45 min“ oder „1 h 30 min“.
func (d *Datei) TimeoutText() string {
	t := d.Timeout().Round(time.Second)
	h, m, s := int(t/time.Hour), int(t%time.Hour/time.Minute), int(t%time.Minute/time.Second)
	var parts []string
	if h > 0 {
		parts = append(parts, strconv.Itoa(h)+" h")
	}
	if m > 0 {
		parts = append(parts, strconv.Itoa(m)+" min")
	}
	if s > 0 || len(parts) == 0 {
		parts = append(parts, strconv.Itoa(s)+" s")
	}
	return strings.Join(parts, " ")
}

// Text beschreibt die Herkunft für Vorschau und Protokoll.
func (h Herkunft) Text() string {
	when := h.Zeit.Local().Format("02.01.2006 15:04")
	switch h.Art {
	case Verschieben:
		return "kam am " + when + " per Verschieben von " + h.Von
	case Backup:
		return "kam am " + when + " beim Wiederherstellen aus dem Backup von " + h.Von
	}
	if h.Von == ImLeitstand {
		return "im Leitstand gesetzt am " + when
	}
	return "am Server gesetzt am " + when
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ValidProject sagt, ob s als Name eines Compose-Projekts taugt (wie
// aktualisieren.ValidName).
func ValidProject(s string) bool { return nameRE.MatchString(s) }

// ParseTimeout liest ein Zeitlimit wie „90m“ oder „2h“.
func ParseTimeout(s string) (time.Duration, error) {
	t, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("Zeitlimit %q ist keine Dauer wie 90m oder 2h", s)
	}
	if t < MinTimeout || t > MaxTimeout {
		return 0, fmt.Errorf("Zeitlimit %s liegt nicht zwischen %s und %s", s, MinTimeout, MaxTimeout)
	}
	return t, nil
}

// CheckCommand prüft den Wortlaut eines Befehls.
func CheckCommand(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return errors.New("der Befehl ist leer")
	case len(s) > MaxLen:
		return fmt.Errorf("der Befehl ist länger als %d Zeichen", MaxLen)
	case !utf8.ValidString(s):
		return errors.New("der Befehl ist kein gültiger Text (UTF-8)")
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("der Befehl enthält Steuerzeichen (etwa einen Zeilenumbruch); er muss eine Zeile sein")
		}
	}
	return nil
}

// DirError ist ein Fehler an der Angabe des Ordners; der Leitstand
// markiert dann dieses Feld.
type DirError struct{ Err error }

func (e *DirError) Error() string { return e.Err.Error() }
func (e *DirError) Unwrap() error { return e.Err }

// CheckDir prüft die Angabe des Ordners (ohne Dateisystem).
func CheckDir(s string) error {
	if s == "" {
		return nil
	}
	if !filepath.IsAbs(s) || filepath.Clean(s) != s || strings.Contains(s, "..") {
		return &DirError{fmt.Errorf("Ordner %q muss ein absoluter Pfad ohne .. sein", s)}
	}
	if err := CheckCommand(s); err != nil {
		return &DirError{fmt.Errorf("Ordner: %v", err)}
	}
	return nil
}

// Check prüft eine Befehlsdatei vollständig.
func Check(d *Datei) error {
	if d.Version != currentVersion {
		return fmt.Errorf("unbekannte Version %d", d.Version)
	}
	if !ValidProject(d.Projekt) {
		return fmt.Errorf("ungültiger Projektname %q", d.Projekt)
	}
	if err := CheckCommand(d.Aktualisieren.Befehl); err != nil {
		return err
	}
	if err := CheckDir(d.Aktualisieren.Ordner); err != nil {
		return err
	}
	if d.Aktualisieren.Zeitlimit != "" {
		if _, err := ParseTimeout(d.Aktualisieren.Zeitlimit); err != nil {
			return err
		}
	}
	switch d.Herkunft.Art {
	case AmServer:
		if d.Herkunft.Von != "" && d.Herkunft.Von != ImLeitstand {
			return errors.New("Herkunft mit unbekannter Angabe, wo gesetzt")
		}
	case Verschieben, Backup:
		if d.Herkunft.Von == "" || len(d.Herkunft.Von) > maxOriginFromLn || CheckCommand(d.Herkunft.Von) != nil {
			return errors.New("Herkunft ohne gültige Angabe, woher")
		}
	default:
		return fmt.Errorf("unbekannte Herkunft %q", d.Herkunft.Art)
	}
	if d.Herkunft.Zeit.IsZero() {
		return errors.New("Herkunft ohne Zeit")
	}
	return nil
}

// New legt einen am Server gesetzten Befehl an und prüft ihn.
func New(project, command, dir, timeout string, now time.Time) (*Datei, error) {
	d := &Datei{Version: currentVersion, Projekt: project,
		Aktualisieren: Aktualisieren{Befehl: command, Ordner: dir, Zeitlimit: timeout},
		Herkunft:      Herkunft{Art: AmServer, Zeit: now.UTC().Truncate(time.Second)}}
	return d, Check(d)
}

// Parse liest eine Befehlsdatei streng: unbekannte Felder sind Fehler.
func Parse(b []byte) (*Datei, error) {
	if len(b) > maxFile {
		return nil, errors.New("Befehlsdatei ist zu groß")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var d Datei
	if err := dec.Decode(&d); err != nil {
		return nil, fmt.Errorf("Befehlsdatei nicht lesbar: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("Befehlsdatei nicht lesbar: Text nach dem Ende")
	}
	if err := Check(&d); err != nil {
		return nil, fmt.Errorf("Befehlsdatei: %v", err)
	}
	return &d, nil
}

// Marshal schreibt eine Befehlsdatei.
func Marshal(d *Datei) ([]byte, error) {
	if err := Check(d); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Sum ist die Prüfsumme einer Befehlsdatei, so wie sie auf der Platte liegt.
func Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ErrNone: Das Projekt hat keinen eigenen Befehl.
var ErrNone = errors.New("kein eigener Befehl")

// Store ist der Ordner mit den Befehlsdateien (/var/lib/hostdeck/befehle).
// Ein nil-Store kennt keine Befehle.
type Store struct {
	Dir string
}

func (s *Store) path(project string) string { return filepath.Join(s.Dir, project+fileSuffix) }

// Get liest den Befehl eines Projekts samt Prüfsumme der Datei. Ohne
// Befehl: ErrNone. Eine kaputte oder unsichere Datei ist ein Fehler, kein
// „kein Befehl“: Sonst liefe still der Standardweg.
func (s *Store) Get(project string) (*Datei, string, error) {
	if s == nil || s.Dir == "" {
		return nil, "", ErrNone
	}
	if !ValidProject(project) {
		return nil, "", fmt.Errorf("ungültiger Projektname %q", project)
	}
	p := s.path(project)
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", ErrNone
	}
	if err != nil {
		return nil, "", err
	}
	if !fi.Mode().IsRegular() {
		return nil, "", fmt.Errorf("%s ist keine gewöhnliche Datei", p)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return nil, "", fmt.Errorf("%s ist für andere schreibbar; HostDeck führt den Befehl so nicht aus", p)
	}
	if err := checkOwner(fi); err != nil {
		return nil, "", fmt.Errorf("%s: %v", p, err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	d, err := Parse(b)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %v", p, err)
	}
	if d.Projekt != project {
		return nil, "", fmt.Errorf("%s nennt ein anderes Projekt (%s)", p, d.Projekt)
	}
	return d, Sum(b), nil
}

// Put speichert einen Befehl (erst daneben, dann umbenannt) und gibt die
// Prüfsumme zurück.
func (s *Store) Put(d *Datei) (string, error) {
	if s == nil || s.Dir == "" {
		return "", errors.New("hier gibt es keinen Ordner für eigene Befehle")
	}
	b, err := Marshal(d)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.Dir, dirMode); err != nil {
		return "", err
	}
	if err := os.Chmod(s.Dir, dirMode); err != nil {
		return "", err
	}
	p := s.path(d.Projekt)
	tmp := p + tmpSuffix
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return Sum(b), nil
}

// Remove entfernt den Befehl eines Projekts. Gab es keinen, ist das kein
// Fehler; removed sagt, ob einer da war.
func (s *Store) Remove(project string) (removed bool, err error) {
	if s == nil || s.Dir == "" {
		return false, nil
	}
	if !ValidProject(project) {
		return false, fmt.Errorf("ungültiger Projektname %q", project)
	}
	err = os.Remove(s.path(project))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// arrivedFile merkt Projekte, deren Befehl beim Zurückspielen aus einem
// Backup ankam. Der Dienst meldet sie in Protokoll und Mitteilung und leert
// die Liste; das Zurückspielen läuft auch, wenn der Dienst gerade nicht
// läuft oder noch nicht eingerichtet ist. Kein .json: List übergeht sie.
const arrivedFile = ".angekommen"

// MarkArrived merkt project für die Meldung des Dienstes vor.
func (s *Store) MarkArrived(project string) error {
	if s == nil || s.Dir == "" {
		return nil
	}
	if !ValidProject(project) {
		return fmt.Errorf("ungültiger Projektname %q", project)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, arrivedFile), os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode)
	if err != nil {
		return err
	}
	_, err = f.WriteString(project + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ArrivedPending sagt, ob Projekte vorgemerkt sind.
func (s *Store) ArrivedPending() bool {
	if s == nil || s.Dir == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(s.Dir, arrivedFile))
	return err == nil
}

// TakeArrived liefert die vorgemerkten Projekte, je einmal, und leert die
// Liste. Erst umbenannt, dann gelesen: Was währenddessen dazukommt, landet
// in einer neuen Liste und geht nicht verloren.
func (s *Store) TakeArrived() ([]string, error) {
	if s == nil || s.Dir == "" {
		return nil, nil
	}
	p := filepath.Join(s.Dir, arrivedFile)
	taken := p + tmpSuffix
	if err := os.Rename(p, taken); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer os.Remove(taken)
	fi, err := os.Lstat(taken)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxFile {
		return nil, fmt.Errorf("%s ist keine gewöhnliche Merkliste", p)
	}
	b, err := os.ReadFile(taken)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if ValidProject(line) && !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	return out, nil
}

// Entry ist ein Befehl in der Liste; Err ist gesetzt, wenn die Datei nicht
// lesbar ist.
type Entry struct {
	Datei *Datei `json:"datei,omitempty"`
	Sum   string `json:"pruefsumme,omitempty"`
	Name  string `json:"projekt"`
	Err   string `json:"fehler,omitempty"`
}

// List nennt alle Befehle, nach Projekt geordnet.
func (s *Store) List() ([]Entry, error) {
	out := []Entry{}
	if s == nil || s.Dir == "" {
		return out, nil
	}
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), fileSuffix)
		if !ok || !ValidProject(name) {
			continue
		}
		d, sum, err := s.Get(name)
		en := Entry{Name: name, Datei: d, Sum: sum}
		if err != nil {
			en.Datei, en.Err = nil, err.Error()
		}
		out = append(out, en)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Words sind die Wörter eines Befehls, wie die Shell sie grob trennt:
// Leerzeichen und die Zeichen ; & | ( ) < > trennen, Anführungszeichen
// fallen weg. Es ist kein Shell-Parser; die Wörter dienen nur dazu, Dateien
// aus dem Projektordner zu erkennen, die der Befehl aufruft.
func Words(command string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range command {
		switch {
		case unicode.IsSpace(r) || strings.ContainsRune(";&|()<>`", r):
			flush()
		case r == '"' || r == '\'':
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}
