package restore

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/betrieb"
)

func TestWipeOhneRueckfrage(t *testing.T) {
	rec := &Record{Images: []string{"shop:1", "geteilt:2"}, Groups: []GroupRecord{
		{Name: "shop", Compose: true, Paths: []string{"/opt/shop", "/srv/shop-daten"}, Volumes: []string{"shop_db"}, KeptOff: []string{"shop-worker-1"}}}}
	p, d, out, removed := probeRig(t, nil) // keine Antworten: Wipe fragt nicht
	d.volumes["shop"] = []string{"shop_db"}
	d.inUse["geteilt:2"] = true
	_ = betrieb.SaveStopped(p.UserStoppedFile, map[string]time.Time{"shop-worker-1": time.Now(), "anderes": time.Now()})
	remove, keep := p.WipePlan(context.Background(), rec)
	if len(keep) != 0 || !strings.Contains(strings.Join(remove, "|"), "Ordner /opt/shop") {
		t.Fatalf("Plan: %v / %v", remove, keep)
	}
	if err := p.Wipe(context.Background(), rec); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Join(d.down, " ") != "shop" {
		t.Errorf("compose down: %v", d.down)
	}
	sort.Strings(*removed)
	if strings.Join(*removed, " ") != "/opt/shop /srv/shop-daten" {
		t.Errorf("Ordner: %v", *removed)
	}
	if strings.Join(d.removedI, " ") != "shop:1" {
		t.Errorf("Images: %v", d.removedI)
	}
	if m := betrieb.LoadStopped(p.UserStoppedFile); len(m) != 1 {
		t.Errorf("gestoppt.json: %v", m)
	}
}

// Nutzt ein anderer Container einen Ordner, bleiben die Ordner liegen und
// der Container läuft weiter: Wipe entfernt nie fremde Container.
func TestWipeLaesstFremdeContainer(t *testing.T) {
	rec := &Record{Groups: []GroupRecord{{Name: "shop", Compose: true, Paths: []string{"/opt/shop"}}}}
	p, d, out, removed := probeRig(t, nil)
	d.mounts = map[string][]string{"fremd": {"/opt/shop/geteilt"}}
	remove, keep := p.WipePlan(context.Background(), rec)
	if len(keep) != 1 || strings.Contains(strings.Join(remove, "|"), "Ordner") {
		t.Fatalf("Plan: %v / %v", remove, keep)
	}
	if err := p.Wipe(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if len(*removed) != 0 || len(d.rmConts) != 0 {
		t.Fatalf("gelöscht: %v, Container %v", *removed, d.rmConts)
	}
	if !strings.Contains(out.String(), "genutzt von fremd") {
		t.Errorf("Ausgabe:\n%s", out)
	}
}

// Ein Panel zieht um: Die Container seiner Spielserver gehören zur Fassung
// und gehen mit weg; andere Container bleiben, und mit ihnen die Ordner.
func TestWipeNimmtSpielserverDesPanelsMit(t *testing.T) {
	rec := &Record{Managed: []string{"0f3a-1", "0f3a-2"}, Groups: []GroupRecord{{Name: "panel", Compose: true, Paths: []string{"/opt/panel", "/srv/panel"}}}}
	p, d, out, removed := probeRig(t, nil)
	d.mounts = map[string][]string{"0f3a-1": {"/srv/panel/volumes/0f3a-1"}, "0f3a-2": {"/srv/panel/volumes/0f3a-2"}, "anderes": {"/srv/woanders"}}
	remove, keep := p.WipePlan(context.Background(), rec)
	if len(keep) != 0 || !strings.Contains(strings.Join(remove, "|"), "Container von 2 Spielservern") || !strings.Contains(strings.Join(remove, "|"), "Ordner /srv/panel") {
		t.Fatalf("Plan: %v / %v", remove, keep)
	}
	if err := p.Wipe(context.Background(), rec); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Join(d.rmConts, " ") != "0f3a-1 0f3a-2" {
		t.Errorf("Container: %v", d.rmConts)
	}
	sort.Strings(*removed)
	if strings.Join(*removed, " ") != "/opt/panel /srv/panel" {
		t.Errorf("Ordner: %v", *removed)
	}

	// Ein fremder Container im Ordner des Panels: Ordner bleiben liegen,
	// die Spielserver gehen trotzdem.
	p, d, _, removed = probeRig(t, nil)
	d.mounts = map[string][]string{"0f3a-1": {"/srv/panel/volumes/0f3a-1"}, "fremd": {"/srv/panel/geteilt"}}
	if err := p.Wipe(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.rmConts, " ") != "0f3a-1" || len(*removed) != 0 {
		t.Errorf("Container %v, Ordner %v", d.rmConts, *removed)
	}
}
