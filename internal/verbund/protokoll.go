// Package verbund verbindet ein HostDeck auf dem Hauptserver mit den
// HostDecks auf seinen Nebenservern (Entscheidungen 1 bis 3 im Plan „Mehrere
// Server“).
//
// Bedient wird alles nur im Leitstand des Hauptservers. Auf einem
// Nebenserver läuft der Dienst wie auf jedem Server; seine Weboberfläche ist
// nur für den Notausgang da und wird nie über Caddy veröffentlicht. Der
// Hauptserver hält zu jedem Nebenserver eine SSH-Verbindung mit einem
// eigenen Schlüssel. Der Nebenserver hat diesen Schlüssel mit „restrict“ und
// einem festen Befehl eingetragen: Wer den Schlüssel hat, bekommt keine
// Shell, keine Weiterleitung und keinen Agenten, sondern nur „hostdeck
// gespraech“. Das Gespräch ist HTTP/1.1 über die Ein- und Ausgabe dieses
// Befehls; jede SSH-Sitzung ist eine Verbindung. Es nimmt nur Aufträge aus
// einer festen Liste an und reicht sie an den Dienst des Nebenservers
// weiter, mit dem Namen des Hauptservers für das Protokoll.
package verbund

import (
	"net/http"
	"regexp"
	"strings"
)

// Protocol ist die Version des Gesprächs. Sie steigt, wenn sich Aufträge
// so ändern, dass ein älteres HostDeck sie falsch verstünde. Passt sie
// nicht, zeigt der Leitstand für diesen Server nur „Update nötig“.
const Protocol = 1

// Kopfzeilen des Gesprächs.
const (
	// HeaderProtocol schickt der Hauptserver mit jedem Auftrag.
	HeaderProtocol = "X-Hostdeck-Protokoll"
	// HeaderLeitstand setzt „hostdeck gespraech“ auf dem Nebenserver: der
	// Name des Hauptservers. Der Dienst glaubt sie nur von root.
	HeaderLeitstand = "X-Hostdeck-Leitstand"
	// HeaderFrom ist die Adresse, von der aus jemand den Auftrag im
	// Leitstand ausgelöst hat (fürs Protokoll des Nebenservers).
	HeaderFrom = "X-Hostdeck-Leitstand-Von"
	// HeaderCode trägt beim Koppeln mit Befehl den Einmal-Code.
	HeaderCode = "X-Hostdeck-Code"
	// HeaderServer nennt in einer Antwort, von welchem Server sie kommt.
	HeaderServer = "X-Hostdeck-Server"
)

// HelloPath fragt „hostdeck gespraech“ selbst, ohne den Dienst: So sieht
// der Hauptserver auch dann Version und Protokoll, wenn der Dienst
// drüben gerade nicht läuft.
const HelloPath = "/gespraech/hallo"

// Hello ist die Antwort auf HelloPath.
type Hello struct {
	Protocol  int    `json:"protokoll"`
	Version   string `json:"version"`
	Arch      string `json:"arch"`
	Host      string `json:"rechner"`
	MachineID string `json:"rechner_kennung,omitempty"`
	System    string `json:"system,omitempty"`
	// Haupt ist der Hauptserver, mit dem dieser Server gekoppelt ist.
	Haupt string `json:"hauptserver,omitempty"`
	// Name ist der Name, unter dem der Hauptserver diesen Server führt.
	Name string `json:"name,omitempty"`
	// Pending: Gekoppelt mit Befehl, aber der Einmal-Code ist noch nicht
	// bestätigt. Bis dahin nimmt das Gespräch keine Aufträge an.
	Pending bool `json:"offen,omitempty"`
	// CodeOK: Der mitgeschickte Einmal-Code stimmte; die Kopplung ist
	// damit bestätigt.
	CodeOK bool `json:"code_ok,omitempty"`
	// Dienst: Der Dienst antwortet.
	Dienst bool `json:"dienst"`
}

// Aufträge, die nur der Leitstand eines Hauptservers schickt, nie ein
// Browser über die Server-Wahl.
const InternalPrefix = "/api/gespraech/"

// localOnly sind Bereiche, die nur den Leitstand selbst betreffen
// (Seitentabelle in Entscheidung 4: „nur Hauptserver“) oder die das
// Gespräch selbst regelt.
var localOnly = []string{
	"/api/einmal",
	"/api/anmelden",
	"/api/abmelden",
	"/api/sitzung",
	"/api/bestaetigen",
	"/api/darstellung",
	"/api/zugang",
	"/api/versionshinweis",
	"/api/umzug",
	"/api/server",
	// Projekte verschieben führt der Hauptserver; er spricht selbst mit
	// Quelle und Ziel.
	"/api/verschieben",
	InternalPrefix,
	// Geräte und ntfy gibt der Hauptserver an alle weiter; einzeln je
	// Server eingerichtet liefen sie auseinander. Der Herzschlag gilt je
	// Server.
	"/api/ueberwachung/nachrichten/geraet",
	"/api/ueberwachung/nachrichten/ntfy",
}

// LocalOnly nennt diese Bereiche; die Website führt dieselbe Liste
// (app.js, LOCAL_ONLY), damit sie die Server-Wahl nur an Aufträge hängt,
// die weitergehen dürfen.
func LocalOnly() []string { return append([]string(nil), localOnly...) }

// Forwardable sagt, ob ein Auftrag aus dem Browser mit Server-Wahl an
// einen Nebenserver gehen darf. why nennt sonst den Grund.
func Forwardable(path string) (ok bool, why string) {
	if !strings.HasPrefix(path, "/api/") || strings.Contains(path, "..") {
		return false, "Diesen Auftrag gibt es nicht."
	}
	for _, p := range localOnly {
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") || (strings.HasSuffix(p, "/") && strings.HasPrefix(path, p)) {
			return false, "Das gilt nur für den Hauptserver und geht nicht für einen anderen Server."
		}
	}
	return true, ""
}

// Allowed sagt, ob „hostdeck gespraech“ einen Auftrag an den Dienst
// weiterreicht: alles, was ein Browser über die Server-Wahl schicken
// darf, dazu die internen Aufträge des Hauptservers.
func Allowed(path string) bool {
	if strings.HasPrefix(path, InternalPrefix) && !strings.Contains(path, "..") {
		return true
	}
	ok, _ := Forwardable(path)
	return ok
}

// AnyProtocol sind Aufträge, die auch bei verschiedener Protokollversion
// gehen: Nur so kommt ein Update auf einen Server mit älterem HostDeck.
func AnyProtocol(method, path string) bool {
	return path == HelloPath || (method == http.MethodPost && (path == "/api/update" || path == InternalPrefix+"entkoppeln"))
}

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// ValidName prüft den Namen eines Servers: Kleinbuchstaben, Ziffern und
// Bindestriche, höchstens 32 Zeichen. Er steht in Adressen der Seite und im
// Protokoll.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// CleanName macht aus einem Rechnernamen einen Vorschlag für den Namen.
func CleanName(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	var b strings.Builder
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 32 {
		s = strings.Trim(s[:32], "-")
	}
	return s
}
