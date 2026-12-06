package verbund

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/outdir"
)

// Dateien im Ordner des Verbunds (/var/lib/hostdeck/verbund) auf dem
// Hauptserver. Liste und Schlüssel ziehen beim Umzug mit dem Lotsen mit.
const (
	Dir      = "verbund"
	ListFile = "liste.json"
	KeyFile  = "schluessel" // privater Schlüssel des Hauptservers, nur root
	StandDir = "stand"      // letzter Stand je Server, für „nicht erreichbar“
)

// Server ist ein gekoppelter Nebenserver.
type Server struct {
	Name string `json:"name"`
	Host string `json:"adresse"`
	Port int    `json:"port"`
	// HostKey und HostKeyType: Fingerabdruck (SHA256:…) und Art des
	// SSH-Schlüssels des Servers, beim Koppeln geprüft.
	HostKey     string    `json:"server_schluessel"`
	HostKeyType string    `json:"server_schluessel_art,omitempty"`
	MachineID   string    `json:"rechner_kennung,omitempty"`
	Arch        string    `json:"arch,omitempty"`
	Since       time.Time `json:"seit"`
	// Way: wie gekoppelt (passwort oder befehl).
	Way string `json:"weg,omitempty"`
}

// Addr ist host:port.
func (s Server) Addr() string {
	h := s.Host
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return fmt.Sprintf("%s:%d", h, s.Port)
}

// Offer ist eine Kopplung mit Befehl, die noch nicht verbunden ist.
type Offer struct {
	Name  string    `json:"name"`
	Host  string    `json:"adresse"`
	Port  int       `json:"port"`
	Code  string    `json:"code_hash"` // SHA-256 des Einmal-Codes
	Until time.Time `json:"gilt_bis"`
}

type listFile struct {
	// Self ist der Name des Hauptservers, wie ihn die Nebenserver kennen.
	// Er zieht mit dem Lotsen mit.
	Self    string   `json:"selbst,omitempty"`
	Servers []Server `json:"server"`
	Offers  []Offer  `json:"offen,omitempty"`
}

// Store ist die Liste der Nebenserver und der Schlüssel des Hauptservers.
type Store struct {
	Dir string // /var/lib/hostdeck/verbund
	Now func() time.Time

	mu sync.Mutex
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) load() (listFile, error) {
	var l listFile
	b, err := os.ReadFile(filepath.Join(s.Dir, ListFile))
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("%s unlesbar: %v", ListFile, err)
	}
	return l, nil
}

func (s *Store) save(l listFile) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	sort.Slice(l.Servers, func(i, j int) bool { return l.Servers[i].Name < l.Servers[j].Name })
	b, _ := json.MarshalIndent(l, "", "  ")
	return outdir.WritePrivate(filepath.Join(s.Dir, ListFile), append(b, '\n'))
}

// Servers liefert die gekoppelten Server, nach Namen sortiert.
func (s *Store) Servers() ([]Server, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	return l.Servers, err
}

// Self liefert den Namen des Hauptservers; leer: noch keiner festgelegt.
func (s *Store) Self() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, _ := s.load()
	return l.Self
}

// SetSelf legt den Namen des Hauptservers einmal fest (beim ersten
// Koppeln); danach bleibt er.
func (s *Store) SetSelf(name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return "", err
	}
	if l.Self != "" {
		return l.Self, nil
	}
	if !ValidName(name) {
		return "", fmt.Errorf("„%s“ ist kein gültiger Name", name)
	}
	l.Self = name
	return name, s.save(l)
}

// Get liefert einen Server.
func (s *Store) Get(name string) (Server, bool) {
	list, _ := s.Servers()
	for _, x := range list {
		if x.Name == name {
			return x, true
		}
	}
	return Server{}, false
}

// Add trägt einen Server ein oder ersetzt den Eintrag gleichen Namens.
// Ein anderer Name mit derselben Rechner-Kennung fällt dabei weg: Derselbe
// Server steht nie zweimal in der Liste.
func (s *Store) Add(srv Server) error {
	if !ValidName(srv.Name) {
		return fmt.Errorf("„%s“ ist kein gültiger Name", srv.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return err
	}
	var keep []Server
	for _, x := range l.Servers {
		if x.Name == srv.Name || (srv.MachineID != "" && x.MachineID == srv.MachineID) {
			continue
		}
		keep = append(keep, x)
	}
	l.Servers = append(keep, srv)
	var offers []Offer
	for _, o := range l.Offers {
		if o.Name != srv.Name {
			offers = append(offers, o)
		}
	}
	l.Offers = offers
	return s.save(l)
}

// Remove nimmt einen Server aus der Liste; false: Es gab ihn nicht.
func (s *Store) Remove(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return false, err
	}
	found := false
	var keep []Server
	for _, x := range l.Servers {
		if x.Name == name {
			found = true
			continue
		}
		keep = append(keep, x)
	}
	if !found {
		return false, nil
	}
	l.Servers = keep
	_ = os.Remove(filepath.Join(s.Dir, StandDir, name+".json"))
	return true, s.save(l)
}

// OfferTTL ist die Gültigkeit eines Einmal-Codes beim Koppeln mit Befehl.
const OfferTTL = 30 * time.Minute

// NewOffer legt eine Kopplung mit Befehl an und liefert den Einmal-Code.
// Er steht nur als Prüfsumme in der Datei.
func (s *Store) NewOffer(name, host string, port int) (code string, until time.Time, err error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	code = strings.ToUpper(hex.EncodeToString(b))
	code = code[:4] + "-" + code[4:8] + "-" + code[8:]
	until = s.now().Add(OfferTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return "", time.Time{}, err
	}
	var offers []Offer
	for _, o := range l.Offers {
		if o.Name != name && s.now().Before(o.Until) {
			offers = append(offers, o)
		}
	}
	l.Offers = append(offers, Offer{Name: name, Host: host, Port: port, Code: HashCode(code), Until: until})
	return code, until, s.save(l)
}

// Offer liefert die offene Kopplung mit Befehl für name, wenn sie noch gilt.
func (s *Store) Offer(name string) (Offer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, _ := s.load()
	for _, o := range l.Offers {
		if o.Name == name && s.now().Before(o.Until) {
			return o, true
		}
	}
	return Offer{}, false
}

// Offers liefert die offenen Kopplungen mit Befehl, die noch gelten.
func (s *Store) Offers() []Offer {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, _ := s.load()
	var out []Offer
	for _, o := range l.Offers {
		if s.now().Before(o.Until) {
			out = append(out, o)
		}
	}
	return out
}

// DropOffer verwirft eine offene Kopplung.
func (s *Store) DropOffer(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.load()
	if err != nil {
		return err
	}
	var keep []Offer
	for _, o := range l.Offers {
		if o.Name != name {
			keep = append(keep, o)
		}
	}
	l.Offers = keep
	return s.save(l)
}

// HashCode ist die Prüfsumme eines Einmal-Codes; Groß- und Kleinschreibung
// und Bindestriche zählen nicht.
func HashCode(code string) string {
	c := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	h := sha256.Sum256([]byte("hostdeck-koppeln " + c))
	return hex.EncodeToString(h[:])
}

// PublicKey liefert den öffentlichen Schlüssel des Hauptservers, ohne ihn
// anzulegen; nil: noch keiner.
func (s *Store) PublicKey() ssh.PublicKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(filepath.Join(s.Dir, KeyFile))
	if err != nil {
		return nil
	}
	k, err := ssh.ParsePrivateKey(b)
	if err != nil {
		return nil
	}
	return k.PublicKey()
}

// Signer liefert den Schlüssel des Hauptservers und legt ihn beim ersten
// Mal an (Ed25519, nur für root lesbar).
func (s *Store) Signer() (ssh.Signer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.Dir, KeyFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		_, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		blk, merr := ssh.MarshalPrivateKey(priv, "hostdeck-leitstand")
		if merr != nil {
			return nil, merr
		}
		if err := os.MkdirAll(s.Dir, 0o700); err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(blk)
		if err := outdir.WritePrivate(path, b); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}

// AuthorizedLine ist die Zeile für authorized_keys auf dem Nebenserver:
// ohne Shell, Weiterleitungen und Agent, nur „hostdeck gespraech“.
func AuthorizedLine(pub ssh.PublicKey, haupt string) string {
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	return `restrict,command="` + GespraechCommand + `" ` + key + " " + LineMark + safeComment(haupt)
}

// GespraechCommand ist der feste Befehl hinter dem Schlüssel.
const GespraechCommand = "/usr/local/bin/hostdeck gespraech"

// LineMark leitet den Kommentar der Zeile ein; daran erkennt HostDeck seine
// Zeilen beim Entkoppeln.
const LineMark = "hostdeck-leitstand@"

var commentRE = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func safeComment(s string) string {
	s = commentRE.ReplaceAllString(s, "")
	if s == "" {
		return "hauptserver"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}
