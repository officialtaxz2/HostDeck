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
