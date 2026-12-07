package caddy

import (
	"reflect"
	"strings"
	"testing"
)

const beispiel = `{
	email admin@example.org
}

(logging) {
	log {
		output file /var/log/caddy/{args[0]}.log
	}
}

# Arbeitszeit, alt
pensum.example.org {
	reverse_proxy 127.0.0.1:3004
}

work.example.org, www.work.example.org {
	import logging work
	reverse_proxy 127.0.0.1:3005 {
		header_up X-Real-IP {remote_host}
	}
}

a.example.org,
b.example.org {
	respond "Hallo { du }" 200
}

import /opt/docker/cloudgamingvpn/deploy/caddy/cloudgamingvpn.caddy
import hostdeck.caddy

text.example.org {
	respond <<TXT
		{ nicht zählen
		TXT 200
}
# Ende
`

func TestSegmente(t *testing.T) {
	segs, err := Segments([]byte(beispiel))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var all strings.Builder
	for _, s := range segs {
		kinds = append(kinds, s.Kind)
		all.WriteString(s.Text)
	}
	if all.String() != beispiel {
		t.Fatalf("Segmente ergeben nicht die Datei:\n%s", all.String())
	}
	want := []string{SegGlobal, SegSnippet, SegSite, SegSite, SegSite, SegImport, SegImport, SegSite, SegTrail}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("Arten %v, erwartet %v", kinds, want)
	}
	if !strings.HasPrefix(segs[2].Text, "\n# Arbeitszeit, alt\npensum") {
		t.Errorf("Kommentar gehört zum Block danach: %q", segs[2].Text)
	}
	if !reflect.DeepEqual(segs[3].Addrs, []string{"work.example.org", "www.work.example.org"}) {
		t.Errorf("Adressen: %v", segs[3].Addrs)
	}
	if !reflect.DeepEqual(segs[4].Addrs, []string{"a.example.org", "b.example.org"}) {
		t.Errorf("Adressen über zwei Zeilen: %v", segs[4].Addrs)
	}
	if segs[5].Args[1] != "/opt/docker/cloudgamingvpn/deploy/caddy/cloudgamingvpn.caddy" {
		t.Errorf("Import: %v", segs[5].Args)
	}
	ds := Directives(segs[3].Text)
	var top []string
	for _, d := range ds {
		if d.Depth == 1 {
			top = append(top, d.Words[0])
		}
	}
	if !reflect.DeepEqual(top, []string{"import", "reverse_proxy"}) {
		t.Errorf("Zeilen im Block: %+v", ds)
	}
}

func TestSegmenteFehler(t *testing.T) {
	for _, bad := range []string{"a.example {\n", "}\n", "a.example {\n respond <<X\n"} {
		if _, err := Segments([]byte(bad)); err == nil {
			t.Errorf("%q: kein Fehler", bad)
		}
	}
	segs, err := Segments([]byte("example.org\nreverse_proxy :8080\n"))
	if err != nil || segs[0].Kind != SegOther {
		t.Errorf("Caddyfile ohne Blöcke: %v %+v", err, segs)
	}
}

func TestHostOf(t *testing.T) {
	for in, want := range map[string]string{
		"Example.org":              "example.org",
		"https://a.example:8443/x": "a.example",
		"http://b.example":         "b.example",
		":8080":                    "",
		"{$DOMAIN}":                "",
		"*.example.org":            "*.example.org",
		"[::1]:443":                "::1",
		"panel.example.net:443":    "panel.example.net",
	} {
		if got := HostOf(in); got != want {
			t.Errorf("HostOf(%q) = %q, erwartet %q", in, got, want)
		}
	}
}

func TestGleicheKonfiguration(t *testing.T) {
	a := `{"level":"info"}
{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[{"match":[{"host":["a.example"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:1"}]}]},{"match":[{"host":["b.example"]}],"handle":[{"handler":"a"},{"handler":"b"}]}]}}},"tls":{"automation":{"policies":[{"subjects":["b.example","a.example"]}]}}}}`
	// Andere Reihenfolge der Seiten, anderer Servername: gleich.
	b := `{"apps":{"http":{"servers":{"srv1":{"listen":[":443"],"routes":[{"match":[{"host":["b.example"]}],"handle":[{"handler":"a"},{"handler":"b"}]},{"match":[{"host":["a.example"]}],"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":"127.0.0.1:1"}]}]}]}}},"tls":{"automation":{"policies":[{"subjects":["a.example","b.example"]}]}}}}`
	ja, err := configJSON([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	if same, where, err := SameConfig(ja, []byte(b)); err != nil || !same {
		t.Fatalf("gleich erwartet: %v %s", err, where)
	}
	// Reihenfolge der Handler innerhalb einer Seite zählt.
	c := strings.Replace(b, `{"handler":"a"},{"handler":"b"}`, `{"handler":"b"},{"handler":"a"}`, 1)
	if same, where, _ := SameConfig(ja, []byte(c)); same || !strings.Contains(where, "routes") {
		t.Errorf("Handler-Reihenfolge: %v %s", same, where)
	}
	// Anderes Ziel.
	d := strings.Replace(b, "127.0.0.1:1", "127.0.0.1:2", 1)
	if same, where, _ := SameConfig(ja, []byte(d)); same {
		t.Errorf("anderes Ziel nicht erkannt (%s)", where)
	}
	// HTTP/3 aus ist eine Abweichung.
	e := strings.Replace(b, `"listen":[":443"]`, `"listen":[":443"],"protocols":["h1","h2"]`, 1)
	if same, _, _ := SameConfig(ja, []byte(e)); same {
		t.Error("protocols nicht erkannt")
	}
	// Überschneiden sich Seiten (Platzhalter und feste Domain), zählt die
	// Reihenfolge: Die erste passende gewinnt.
	w1 := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[{"match":[{"host":["*.a.example"]}],"handle":[{"handler":"x"}]},{"match":[{"host":["b.a.example"]}],"handle":[{"handler":"y"}]}]}}}}}`
	w2 := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[{"match":[{"host":["b.a.example"]}],"handle":[{"handler":"y"}]},{"match":[{"host":["*.a.example"]}],"handle":[{"handler":"x"}]}]}}}}}`
	if same, _, _ := SameConfig([]byte(w1), []byte(w2)); same {
		t.Error("Reihenfolge bei Platzhalter nicht beachtet")
	}
	// Gleiche Domain mit Pfad: ebenso.
	p1 := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[{"match":[{"host":["a.example"],"path":["/api/*"]}],"handle":[{"handler":"x"}]},{"match":[{"host":["a.example"]}],"handle":[{"handler":"y"}]}]}}}}}`
	p2 := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"routes":[{"match":[{"host":["a.example"]}],"handle":[{"handler":"y"}]},{"match":[{"host":["a.example"],"path":["/api/*"]}],"handle":[{"handler":"x"}]}]}}}}}`
	if same, _, _ := SameConfig([]byte(p1), []byte(p2)); same {
		t.Error("Reihenfolge bei Pfad nicht beachtet")
	}
	// TLS-Regel ohne Subjekte (für alle) und eine feste: Reihenfolge zählt.
	t1 := `{"apps":{"tls":{"automation":{"policies":[{"subjects":["a.example"],"issuers":[{"module":"acme"}]},{"issuers":[{"module":"internal"}]}]}}}}`
	t2 := `{"apps":{"tls":{"automation":{"policies":[{"issuers":[{"module":"internal"}]},{"subjects":["a.example"],"issuers":[{"module":"acme"}]}]}}}}`
	if same, _, _ := SameConfig([]byte(t1), []byte(t2)); same {
		t.Error("Reihenfolge der TLS-Regeln nicht beachtet")
	}
}

func TestGleicheKonfigurationMitLogs(t *testing.T) {
	a := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"logs":{"logger_names":{"a.example":["log0"],"b.example":["log1"]}},"routes":[]}}}},"logging":{"logs":{"default":{"exclude":["http.log.access.log0","http.log.access.log1"]},"log0":{"writer":{"output":"file","filename":"/var/log/a.log"},"include":["http.log.access.log0"]},"log1":{"writer":{"output":"file","filename":"/var/log/b.log"},"include":["http.log.access.log1"]}}}}`
	// Nach dem Umordnen kommt b.example zuerst und heißt log0.
	b := `{"apps":{"http":{"servers":{"srv0":{"listen":[":443"],"logs":{"logger_names":{"b.example":["log0"],"a.example":["log1"]}},"routes":[]}}}},"logging":{"logs":{"default":{"exclude":["http.log.access.log0","http.log.access.log1"]},"log1":{"writer":{"output":"file","filename":"/var/log/a.log"},"include":["http.log.access.log1"]},"log0":{"writer":{"output":"file","filename":"/var/log/b.log"},"include":["http.log.access.log0"]}}}}`
	if same, where, err := SameConfig([]byte(a), []byte(b)); err != nil || !same {
		t.Fatalf("gleich erwartet: %v %s", err, where)
	}
	// Vertauschte Dateien: nicht gleich.
	c := strings.Replace(b, `"b.example":["log0"],"a.example":["log1"]`, `"b.example":["log1"],"a.example":["log0"]`, 1)
	if same, _, _ := SameConfig([]byte(a), []byte(c)); same {
		t.Error("vertauschte Logs nicht erkannt")
	}
}

// Ein Caddyfile ohne Seiten (nur import sites/*.caddy, der Ordner noch leer)
// ergibt bei caddy adapt {} und danach eine Warnung: leere Konfiguration,
// keine Hosts. Nur Log-Zeilen sind keine Konfiguration.
func TestAdaptOhneSeiten(t *testing.T) {
	out := []byte("{}\n" + `{"level":"warn","ts":1796659764.2,"msg":"No files matching import glob pattern","pattern":"sites/*.caddy"}` + "\n")
	raw, err := configJSON(out)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("configJSON: %q %v", raw, err)
	}
	hosts, err := HostsFromJSON(out)
	if err != nil || len(hosts) != 0 {
		t.Fatalf("Hosts: %v %v", hosts, err)
	}
	if same, _, err := SameConfig(raw, []byte("{}")); err != nil || !same {
		t.Fatalf("SameConfig: %v %v", same, err)
	}
	logs := []byte(`{"level":"warn","msg":"x"}` + "\n" + `{"level":"info","msg":"y"}` + "\n")
	if _, err := configJSON(logs); err == nil {
		t.Fatal("nur Log-Zeilen als Konfiguration genommen")
	}
	if _, err := HostsFromJSON(logs); err == nil {
		t.Fatal("Hosts aus Log-Zeilen")
	}
	// Mit Seiten zählt das Objekt mit apps, auch nach einem leeren.
	withApps := []byte(`{"level":"info","msg":"z"}` + "\n" + `{"apps":{"http":{"servers":{"srv0":{"routes":[{"match":[{"host":["a.example"]}]}]}}}}}`)
	if hosts, err := HostsFromJSON(withApps); err != nil || len(hosts) != 1 || hosts[0] != "a.example" {
		t.Fatalf("mit Seiten: %v %v", hosts, err)
	}
}
