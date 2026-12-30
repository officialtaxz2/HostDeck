package hinweise

import (
	"context"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/inventory"
)

// Regel der Warnungen: Das Thema hängt am Schlüssel, nicht am Knopf.
func TestTopicOf(t *testing.T) {
	for _, c := range []struct{ key, link, want string }{
		{"aus:shop-db", "#/projekte", TopicProjects},
		{"gesundheit:web", "#/projekte", TopicProjects},
		{"docker", "#/projekte", TopicProjects},
		{"seite:a.example", "#/domains", TopicDomains},
		{"zertifikat", "#/domains", TopicDomains},
		{"speicher", "#/leistung", TopicMonitor},
		{"prozessor", "#/ueberwachung", TopicMonitor},
		{"platz:/srv", "#/platz", TopicDisk},
		{"backup", "#/backup", TopicBackup},
		{"bestandsaufnahme", "#/auswahl/bereich/warnungen", TopicBackup},
		{"ports", "#/sicherheit", TopicSecurity},
		{"neue-version", "#/updates", TopicSettings},
		// Ein Schlüssel ohne festes Thema: nach der Seite des Links.
		{"etwas-neues", "#/leistungstest", TopicMonitor},
		{"etwas-neues", "#/platz?x=1", TopicDisk},
		{"etwas-neues", "", ""},
	} {
		if got := TopicOf(c.key, c.link); got != c.want {
			t.Errorf("TopicOf(%q, %q) = %q, erwartet %q", c.key, c.link, got, c.want)
		}
	}
}

func TestInventoryHint(t *testing.T) {
	if h := Inventory(nil); h != nil {
		t.Fatalf("ohne Bestandsaufnahme: %+v", h)
	}
	inv := &inventory.Inventory{Findings: []inventory.Finding{
		{Level: "info", Code: "x", Message: "Nur ein Hinweis."},
		{Level: inventory.LevelWarn, Code: "caddy-tote-route", Message: "Tote Route: a.example zeigt auf Port 1, dort lauscht nichts."},
		// Meldet die Prüfung unter dem Projekt oder der Domain.
		{Level: inventory.LevelWarn, Code: "caddy-import-fehlt", Message: "Import fehlt."},
		{Level: inventory.LevelWarn, Code: "projektordner-fehlt", Message: "Projektordner fehlt."},
		{Level: inventory.LevelWarn, Code: "db-ohne-volume", Message: "Datenbank ohne Volume."},
	}}
	if h := Inventory(inv); h != nil {
		t.Fatalf("nur Hinweis und was woanders zählt: %+v", h)
	}
	inv.Findings = append(inv.Findings, inventory.Finding{Level: inventory.LevelWarn, Code: "git-aenderungen", Message: "neko hat 3 nicht committete Änderung(en) in /opt/docker/neko. Sie werden mitgesichert; besser vorher committen und pushen."})
	h := Inventory(inv)
	if len(h) != 1 || h[0].Title != "1 Warnung aus der Bestandsaufnahme" || h[0].Level != Warn || h[0].Topic != TopicBackup ||
		h[0].Text != "neko hat 3 nicht committete Änderung(en) in /opt/docker/neko." || h[0].Link != "#/auswahl/bereich/warnungen" {
		t.Fatalf("eine Warnung: %+v", h)
	}
	for _, m := range []string{"Zwei. Rest.", "Drei."} {
		inv.Findings = append(inv.Findings, inventory.Finding{Level: inventory.LevelWarn, Code: "y", Message: m})
	}
	h = Inventory(inv)
	if h[0].Title != "3 Warnungen aus der Bestandsaufnahme" || h[0].Text != "neko hat 3 nicht committete Änderung(en) in /opt/docker/neko. Zwei und weitere." {
		t.Fatalf("drei Warnungen: %+v", h[0])
	}
}

// collect gibt jedem Hinweis sein Thema mit, auch denen aus Extra.
func TestCollectSetsTopic(t *testing.T) {
	s := &Service{
		Alerts: func() []Hint { return []Hint{{Key: "backup", Level: Warn, Link: "#/backup"}} },
		Extra:  func() []Hint { return []Hint{{Key: "neue-version", Level: Warn, Link: "#/updates"}} },
	}
	r := s.Hints(context.Background())
	got := map[string]string{}
	for _, h := range r.Hints {
		got[h.Key] = h.Topic
	}
	if got["backup"] != TopicBackup || got["neue-version"] != TopicSettings {
		t.Fatalf("Themen: %v", got)
	}
}

func TestTuningReboot(t *testing.T) {
	if h := TuningReboot(" \n"); h != nil {
		t.Fatalf("ohne Grund kein Hinweis: %+v", h)
	}
	h := TuningReboot("NEUSTART: mitigations=off")
	if len(h) != 1 || h[0].Key != "tuning-neustart" || h[0].Level != Warn || h[0].Topic != TopicMonitor || h[0].Link != "#/tuning" {
		t.Fatalf("Hinweis: %+v", h)
	}
	if TopicOf(h[0].Key, h[0].Link) != TopicMonitor {
		t.Fatalf("Thema aus Schlüssel und Link: %q", TopicOf(h[0].Key, h[0].Link))
	}
}
