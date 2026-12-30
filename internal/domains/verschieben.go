package domains

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
)

// Für Projekt verschieben: die Datei einer Domain lesen, schreiben und
// entfernen. Jede Änderung läuft wie alle anderen über den Applier
// (prüfen, neu laden, alle Seiten vergleichen, sonst zurück).

// ErrNotOrdered heißt: Caddy ist noch nicht geordnet (keine eigenen Dateien
// je Domain).
var ErrNotOrdered = errors.New("Caddy ist hier noch nicht geordnet (eine Datei je Domain); bitte einmal auf der Seite Domains ordnen")

// SiteOf ist die eigene Datei einer Domain: Dateiname und Inhalt, dazu
// alle Domains darin. why sagt, warum es keine eigene Datei gibt.
func (s *Service) SiteOf(ctx context.Context, host string) (name, text string, hosts []string, why string, err error) {
	l, err := s.read(ctx)
	if err != nil {
		return "", "", nil, "", err
	}
	st := s.findSite(l, host)
	if st == nil {
		return "", "", nil, "Caddy hat für diese Domain keinen Eintrag.", nil
	}
	switch st.Kind {
	case KindOwn:
	case KindOff:
		return "", "", nil, "Die Domain ist abgeschaltet.", nil
	case KindLeitstand:
		return "", "", nil, "Das ist die Adresse des Leitstands; sie zieht nicht mit um.", nil
	default:
		return "", "", nil, "Die Domain steht nicht in einer eigenen Datei (" + kindText(st) + "). Ordne Caddy einmal auf der Seite Domains; dann zieht sie mit um.", nil
	}
	b, err := os.ReadFile(st.File)
	if err != nil {
		return "", "", nil, "", err
	}
	return filepath.Base(st.File), string(b), append([]string(nil), st.Hosts...), "", nil
}

// CaddyState sagt, ob sich hier Domains einzeln anlegen lassen: "da", "fehlt"
// (kein Caddy als Dienst) oder "ungeordnet".
func (s *Service) CaddyState(ctx context.Context) string {
	l, err := s.read(ctx)
	if err != nil {
		return "fehlt"
	}
	if !ordered(l) {
		return "ungeordnet"
	}
	return "da"
}

// Taken nennt die Domains, die Caddy hier schon bedient (an oder aus).
func (s *Service) Taken(ctx context.Context, hosts []string) []string {
	l, err := s.read(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, h := range hosts {
		if s.findSite(l, h) != nil {
			out = append(out, h)
		}
	}
	return out
}

// PutSite schreibt sites/<name> mit data, neu oder anstelle der bisherigen
// Datei; fresh: Die Datei darf es noch nicht geben. wait wartet danach, bis
// jede Domain mit gültigem Zertifikat antwortet. Es liefert den Pfad und den
// Inhalt vorher (nil: neu).
func (s *Service) PutSite(ctx context.Context, name string, data []byte, hosts []string, fresh, wait bool) (string, []byte, error) {
	if !strings.HasSuffix(name, ".caddy") || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return "", nil, fmt.Errorf("%w: Dateiname %q", ErrBadChoice, name)
	}
	l, err := s.read(ctx)
	if err != nil {
		return "", nil, err
	}
	if !ordered(l) {
		return "", nil, ErrNotOrdered
	}
	sitesDir := filepath.Join(l.dir, SitesDir)
	path := filepath.Join(sitesDir, name)
	for _, h := range hosts {
		if st := s.findSite(l, h); st != nil && st.File != path {
			return "", nil, fmt.Errorf("%s gibt es hier schon (%s)", h, kindText(st))
		}
	}
	was, err := os.ReadFile(path)
	var before []byte
	switch {
	case err == nil && fresh:
		return "", nil, fmt.Errorf("die Datei %s gibt es hier schon (für andere Domains)", filepath.Join(SitesDir, name))
	case err == nil:
		before = was
	case errors.Is(err, os.ErrNotExist):
		was = []byte{}
	default:
		return "", nil, err
	}
	reopen, err := openForCaddy(closedDirs(sitesDir))
	if err != nil {
		return "", nil, fmt.Errorf("Rechte für Caddy setzen: %v", err)
	}
	ch := caddy.Change{Files: []caddy.File{{Path: path, Data: data, Was: was}}, Skip: hosts}
	if wait && s.Ready != nil {
		ch.Check = func(ctx context.Context) error {
			for _, h := range hosts {
				if err := s.Ready(ctx, h); err != nil {
					return err
				}
			}
			return nil
		}
	}
	undo, err := s.noteSums(map[string]string{path: sum(data)})
	if err != nil {
		reopen()
		return "", nil, err
	}
	if err := s.apply(ctx, l.c, ch, "verschieben", nil); err != nil {
		undo()
		reopen()
		return "", nil, err
	}
	s.changed()
	return path, before, nil
}

// DropSite entfernt die eigene Datei mit diesen Domains; gibt es sie
// nicht, ist das kein Fehler.
func (s *Service) DropSite(ctx context.Context, name string) error {
	if !strings.HasSuffix(name, ".caddy") || name != filepath.Base(name) {
		return fmt.Errorf("%w: Dateiname %q", ErrBadChoice, name)
	}
	l, err := s.read(ctx)
	if err != nil {
		return err
	}
	path := filepath.Join(l.dir, SitesDir, name)
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var hosts []string
	for _, st := range l.sites {
		if st.File == path {
			hosts = append(hosts, st.Hosts...)
		}
	}
	ch := caddy.Change{Files: []caddy.File{{Path: path, Data: nil, Was: old}}, Skip: hosts}
	if err := s.apply(ctx, l.c, ch, "verschieben", nil); err != nil {
		return err
	}
	s.changed()
	return nil
}

// forwardNote steht in jeder Datei von ForwardSite.
const forwardNote = "umgezogen; HostDeck leitet zu "

// ForwardSite ist die Datei, mit der Caddy die Domains zum neuen Server
// weiterleitet, bis der DNS-Eintrag umgestellt ist. Caddy spricht dort
// HTTPS mit dem Namen der Domain; der neue Server hat ihr Zertifikat.
func ForwardSite(hosts []string, ip string) []byte {
	addr := ip
	if strings.Contains(ip, ":") {
		addr = "[" + ip + "]"
	}
	var b strings.Builder
	b.WriteString("# " + strings.Join(hosts, ", ") + ": " + forwardNote + ip + " weiter, bis der DNS-Eintrag umgestellt ist.\n")
	b.WriteString(strings.Join(hosts, ", ") + " {\n")
	b.WriteString("\treverse_proxy https://" + addr + " {\n")
	b.WriteString("\t\theader_up Host {host}\n")
	b.WriteString("\t\ttransport http {\n")
	b.WriteString("\t\t\ttls_server_name {host}\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n}\n")
	return []byte(b.String())
}
