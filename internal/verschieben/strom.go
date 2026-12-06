// Package verschieben bringt ein Projekt von einem Server auf einen
// anderen (Etappe 3 im Plan „Mehrere Server“, Entscheidungen 5 und 6).
//
// Die Daten gehen als ein Strom über den Hauptserver: Auf der Quelle sichert
// ein Lauf von hostdeck backup nur dieses Projekt in ein Wegwerf-Repository
// mit eigenem Zufallspasswort. Das Repository liegt dabei nicht auf der
// Quelle: Ein kleiner Empfänger (Relay) behält nur die kleinen
// Verwaltungsdateien von restic und gibt jede Datei als Rahmen in den Strom.
// Der Hauptserver reicht die Rahmen an das Ziel weiter; das Ziel schreibt
// sie als gewöhnliches restic-Repository auf die Platte (Ingest) und spielt
// daraus mit hostdeck restore zurück. So braucht die Quelle keinen
// zusätzlichen Platz, kein Server sieht das Backup-Passwort eines anderen,
// und zwischen zwei Nebenservern gibt es keine Verbindung.
package verschieben

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/restic/rest-server/repo"
)

// Arten von Rahmen im Strom.
const (
	KindConfig    = "config"
	KindKeys      = "keys"
	KindIndex     = "index"
	KindSnapshots = "snapshots"
	KindData      = "data"
	KindLine      = "zeile"  // eine Zeile der Ausgabe der Quelle
	KindEnd       = "ende"   // der Lauf ist fertig; Inhalt: Ergebnis als JSON
	KindFail      = "fehler" // der Lauf ist gescheitert; Inhalt: Grund
)

const magic = "HDV1"

// MaxObject begrenzt eine Datei von restic im Strom. restic packt höchstens
// 128 MiB in eine Datei (Standard 16 MiB).
const MaxObject = 160 << 20

// maxText begrenzt Zeilen, Ende und Fehler.
const maxText = 1 << 20

var (
	idRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	objectRE = regexp.MustCompile(`^/(data|index|keys|snapshots)/([0-9a-f]{64})$`)
)

// Frame ist ein Rahmen im Strom.
type Frame struct {
	Kind string
	Name string
	Body []byte
}

func objectKind(k string) bool {
	switch k {
	case KindConfig, KindKeys, KindIndex, KindSnapshots, KindData:
		return true
	}
	return false
}

func textKind(k string) bool { return k == KindLine || k == KindEnd || k == KindFail }

// WriteFrame schreibt einen Rahmen: eine Kopfzeile, dann den Inhalt.
func WriteFrame(w io.Writer, f Frame) error {
	if err := f.check(); err != nil {
		return err
	}
	name := f.Name
	if name == "" {
		name = "-"
	}
	if _, err := fmt.Fprintf(w, "%s %s %s %d\n", magic, f.Kind, name, len(f.Body)); err != nil {
		return err
	}
	_, err := w.Write(f.Body)
	return err
}

func (f Frame) check() error {
	switch {
	case f.Kind == KindConfig:
		if f.Name != "" && f.Name != KindConfig {
			return fmt.Errorf("Rahmen config: falscher Name %q", f.Name)
		}
	case objectKind(f.Kind):
		if !idRE.MatchString(f.Name) {
			return fmt.Errorf("Rahmen %s: ungültiger Name", f.Kind)
		}
		sum := sha256.Sum256(f.Body)
		if hex.EncodeToString(sum[:]) != f.Name {
			return fmt.Errorf("Rahmen %s/%s: Inhalt passt nicht zum Namen", f.Kind, f.Name[:12])
		}
	case textKind(f.Kind):
		if f.Name != "" && f.Name != "-" {
			return fmt.Errorf("Rahmen %s: unerwarteter Name", f.Kind)
		}
		if len(f.Body) > maxText {
			return fmt.Errorf("Rahmen %s: zu lang", f.Kind)
		}
		return nil
	default:
		return fmt.Errorf("unbekannte Rahmenart %q", f.Kind)
	}
	if len(f.Body) > MaxObject {
		return fmt.Errorf("Rahmen %s: zu groß (%d Byte)", f.Kind, len(f.Body))
	}
	return nil
}

// Reader liest Rahmen aus einem Strom.
type Reader struct {
	br *bufio.Reader
	// Bytes zählt die gelesenen Byte.
	Bytes int64
}

// NewReader liest Rahmen aus r.
func NewReader(r io.Reader) *Reader { return &Reader{br: bufio.NewReaderSize(r, 64<<10)} }

// ErrCut heißt: Der Strom endete mitten im Lauf.
var ErrCut = errors.New("der Datenstrom brach ab, bevor er fertig war")

// Next liest den nächsten Rahmen und prüft ihn.
func (r *Reader) Next() (Frame, error) {
	line, err := r.br.ReadString('\n')
	if err != nil {
		if errors.Is(err, io.EOF) {
			return Frame{}, ErrCut
		}
		return Frame{}, err
	}
	if len(line) > 200 {
		return Frame{}, errors.New("Datenstrom: Kopfzeile zu lang")
	}
	r.Bytes += int64(len(line))
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != magic {
		return Frame{}, errors.New("Datenstrom: unbekanntes Format")
	}
	n, err := strconv.ParseInt(f[3], 10, 64)
	if err != nil || n < 0 || n > MaxObject {
		return Frame{}, errors.New("Datenstrom: ungültige Länge")
	}
	if textKind(f[1]) && n > maxText {
		return Frame{}, errors.New("Datenstrom: Text zu lang")
	}
	fr := Frame{Kind: f[1], Name: f[2]}
	if fr.Name == "-" {
		fr.Name = ""
	}
	fr.Body = make([]byte, n)
	if _, err := io.ReadFull(r.br, fr.Body); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Frame{}, ErrCut
		}
		return Frame{}, err
	}
	r.Bytes += n
	if err := fr.check(); err != nil {
		return Frame{}, err
	}
	return fr, nil
}

// Sink schreibt Rahmen in den Strom, einen nach dem anderen. Flush schiebt
// sie sofort weiter (HTTP-Antwort).
type Sink struct {
	mu    sync.Mutex
	w     io.Writer
	flush func()
	err   error
	sent  atomic.Int64
}

// NewSink schreibt nach w; flush darf nil sein.
func NewSink(w io.Writer, flush func()) *Sink { return &Sink{w: w, flush: flush} }

// Put schreibt einen Rahmen. Nach dem ersten Fehler schreibt Put nichts mehr.
func (s *Sink) Put(f Frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if err := WriteFrame(s.w, f); err != nil {
		s.err = err
		return err
	}
	if s.flush != nil {
		s.flush()
	}
	s.sent.Add(int64(len(f.Body)))
	return nil
}

// Sent sind die Byte, die schon im Strom sind.
func (s *Sink) Sent() int64 { return s.sent.Load() }

// Err ist der erste Schreibfehler.
func (s *Sink) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Line schreibt eine Zeile der Ausgabe.
func (s *Sink) Line(text string) error {
	return s.Put(Frame{Kind: KindLine, Body: []byte(strings.TrimRight(text, "\n"))})
}

// LineWriter macht aus Schreibvorgängen Zeilen im Strom.
type LineWriter struct {
	S    *Sink
	part []byte
	mu   sync.Mutex
}

func (l *LineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.part = append(l.part, p...)
	for {
		i := bytes.IndexByte(l.part, '\n')
		if i < 0 {
			break
		}
		_ = l.S.Line(string(l.part[:i]))
		l.part = l.part[i+1:]
	}
	if len(l.part) > 4096 {
		_ = l.S.Line(string(l.part))
		l.part = nil
	}
	return len(p), nil
}

// Relay ist der Empfänger für restic auf der Quelle (REST-Protokoll von
// restic). Kleine Verwaltungsdateien (config, keys, index, snapshots,
// locks) legt er in Dir ab, damit restic sie wieder lesen kann, und gibt
// alle außer den Sperren in den Strom. Daten-Dateien gehen nur in den
// Strom; restic liest sie beim Sichern nicht zurück (darum sichert der
// Lauf ohne Vorgänger-Snapshot, siehe backup.Runner.NoParent).
type Relay struct {
	user, key string
	meta      http.Handler
	sink      *Sink
}

// NewRelay legt den Empfänger an. dir ist leer oder gibt es noch nicht.
func NewRelay(dir, user, key string, sink *Sink) (*Relay, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	h, err := repo.New(dir, repo.Options{})
	if err != nil {
		return nil, err
	}
	return &Relay{user: user, key: key, meta: h, sink: sink}, nil
}

func (rl *Relay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u, p, ok := r.BasicAuth()
	if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(rl.user)) != 1 ||
		subtle.ConstantTimeCompare([]byte(p), []byte(rl.key)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="hostdeck"`)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	kind, name := "", ""
	if r.URL.Path == "/config" {
		kind, name = KindConfig, ""
	} else if m := objectRE.FindStringSubmatch(r.URL.Path); m != nil {
		kind, name = m[1], m[2]
	}
	if kind == KindData && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		// Daten liegen nur auf dem Ziel.
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	if kind == "" || r.Method != http.MethodPost {
		rl.meta.ServeHTTP(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxObject+1))
	if err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if len(body) > MaxObject {
		http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
		return
	}
	f := Frame{Kind: kind, Name: name, Body: body}
	if err := f.check(); err != nil {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	if kind != KindData {
		rec := &statusWriter{ResponseWriter: w}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		rl.meta.ServeHTTP(rec, r)
		if rec.code >= 300 {
			return
		}
		if err := rl.sink.Put(f); err != nil {
			// restic sieht den Fehler erst bei der nächsten Datei; der Lauf
			// endet ohnehin, weil der Strom weg ist.
			return
		}
		return
	}
	if err := rl.sink.Put(f); err != nil {
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Received ist, was Ingest geschrieben hat.
type Received struct {
	Objects int
	Bytes   int64
	// End ist der Inhalt des Ende-Rahmens (Ergebnis der Quelle als JSON).
	End []byte
}

// FailError ist ein Fehler, den die Quelle selbst gemeldet hat.
type FailError struct{ Msg string }

func (e *FailError) Error() string { return e.Msg }

// Ingest schreibt die Dateien aus dem Strom als restic-Repository nach dir,
// bis der Ende-Rahmen kommt. line bekommt die Zeilen der Ausgabe; nil:
// verwerfen. Ein Fehler-Rahmen der Quelle endet mit *FailError.
func Ingest(r io.Reader, dir string, line func(string)) (Received, error) {
	var res Received
	for _, d := range []string{"data", "index", "keys", "locks", "snapshots"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return res, err
		}
	}
	fr := NewReader(r)
	for {
		f, err := fr.Next()
		if err != nil {
			return res, err
		}
		switch f.Kind {
		case KindLine:
			if line != nil {
				line(string(f.Body))
			}
			continue
		case KindEnd:
			res.End = f.Body
			return res, nil
		case KindFail:
			return res, &FailError{Msg: string(f.Body)}
		}
		var p string
		switch f.Kind {
		case KindConfig:
			p = filepath.Join(dir, "config")
		case KindData:
			p = filepath.Join(dir, "data", f.Name[:2], f.Name)
		default:
			p = filepath.Join(dir, f.Kind, f.Name)
		}
		if err := writeObject(p, f.Body); err != nil {
			return res, err
		}
		res.Objects++
		res.Bytes += int64(len(f.Body))
	}
}

func writeObject(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".neu"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// Route liest Rahmen der Quelle und gibt Dateien und Ende an dst weiter;
// Zeilen gehen an line. Ein Fehler-Rahmen endet mit *FailError und gibt ihn
// an dst weiter, damit das Ziel aufhört. sent zählt die weitergegebenen Byte.
func Route(src io.Reader, dst io.Writer, line func(string), sent *atomic.Int64) error {
	fr := NewReader(src)
	for {
		f, err := fr.Next()
		if err != nil {
			return err
		}
		switch f.Kind {
		case KindLine:
			if line != nil {
				line(string(f.Body))
			}
			continue
		case KindFail:
			_ = WriteFrame(dst, f)
			return &FailError{Msg: string(f.Body)}
		}
		if err := WriteFrame(dst, f); err != nil {
			return err
		}
		if sent != nil {
			sent.Add(int64(len(f.Body)))
		}
		if f.Kind == KindEnd {
			return nil
		}
	}
}
