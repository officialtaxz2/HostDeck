package domains

import (
	"strings"
)

// Caddy einrichten: Ein frisch aus dem Paket installiertes Caddy hat nur
// eine Begrüßungsseite auf :80. HostDeck ersetzt dieses Caddyfile durch ein
// geordnetes (Skeleton); ein Caddyfile mit eigenen Einträgen bleibt, wie es
// ist, und lässt sich auf der Seite Domains ordnen.

// Skeleton ist das Caddyfile, das ein frisch eingerichtetes Caddy bekommt:
// nur die Dateien in sites/, eine je Domain.
const Skeleton = "# Von HostDeck eingerichtet: Jede Domain hat ihre eigene Datei in " + SitesDir + "/.\n" +
	"# Domains anlegen und ändern im Leitstand auf der Seite Domains.\n" +
	"import " + SitesGlob + "\n"

// PackageDefault sagt, ob b noch das Caddyfile aus dem Paket von Caddy ist:
// ohne Kommentare und Leerzeilen genau die Begrüßungsseite
//
//	:80 {
//		root * /usr/share/caddy
//		file_server
//	}
func PackageDefault(b []byte) bool {
	want := []string{":80 {", "root * /usr/share/caddy", "file_server", "}"}
	var got []string
	for _, l := range strings.Split(string(b), "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			got = append(got, l)
		}
	}
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
