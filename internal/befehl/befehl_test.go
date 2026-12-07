package befehl

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	s := &Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	if _, _, err := s.Get("neko"); err != ErrNone {
		t.Fatalf("leer: %v", err)
	}
	d, err := New("neko", "bash setup.sh --no-cache", "/opt/docker/neko", "90m", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sum, err := s.Put(d)
	if err != nil {
		t.Fatal(err)
	}
	got, sum2, err := s.Get("neko")
	if err != nil || sum2 != sum || got.Aktualisieren != d.Aktualisieren || got.Timeout() != 90*time.Minute {
		t.Fatalf("%+v %s %v", got, sum2, err)
	}
	for p, mode := range map[string]os.FileMode{s.Dir: 0o700, filepath.Join(s.Dir, "neko.json"): 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	list, _ := s.List()
	if len(list) != 1 || list[0].Name != "neko" || list[0].Err != "" {
		t.Errorf("Liste: %+v", list)
	}
	// Für andere schreibbar: kein Befehl, sondern ein Fehler.
	os.Chmod(filepath.Join(s.Dir, "neko.json"), 0o666)
	if _, _, err := s.Get("neko"); err == nil || err == ErrNone {
		t.Errorf("schreibbare Datei: %v", err)
	}
	os.Chmod(filepath.Join(s.Dir, "neko.json"), 0o600)
	// Unbekannte Felder, anderes Projekt.
	os.WriteFile(filepath.Join(s.Dir, "neko.json"), []byte(`{"version":1,"projekt":"neko","aktualisieren":{"befehl":"x"},"herkunft":{"art":"am-server","zeit":"2026-12-07T18:00:00Z"},"mehr":1}`), 0o600)
	if _, _, err := s.Get("neko"); err == nil || !strings.Contains(err.Error(), "nicht lesbar") {
		t.Errorf("unbekanntes Feld: %v", err)
	}
	os.WriteFile(filepath.Join(s.Dir, "neko.json"), []byte(`{"version":1,"projekt":"shop","aktualisieren":{"befehl":"x"},"herkunft":{"art":"am-server","zeit":"2026-12-07T18:00:00Z"}}`), 0o600)
	if _, _, err := s.Get("neko"); err == nil || !strings.Contains(err.Error(), "anderes Projekt") {
		t.Errorf("anderes Projekt: %v", err)
	}
	if ok, err := s.Remove("neko"); !ok || err != nil {
		t.Errorf("entfernen: %v %v", ok, err)
	}
	if ok, err := s.Remove("neko"); ok || err != nil {
		t.Errorf("zweimal entfernen: %v %v", ok, err)
	}
	var none *Store
	if _, _, err := none.Get("neko"); err != ErrNone {
		t.Errorf("nil-Store: %v", err)
	}
}

func TestCheck(t *testing.T) {
	now := time.Now()
	for _, bad := range []struct{ project, cmd, dir, timeout string }{
		{"Neko", "x", "", ""},
		{"../x", "x", "", ""},
		{"neko", "", "", ""},
		{"neko", "   ", "", ""},
		{"neko", "a\nb", "", ""},
		{"neko", "a\x00b", "", ""},
		{"neko", strings.Repeat("a", MaxLen+1), "", ""},
		{"neko", "x", "relativ", ""},
		{"neko", "x", "/opt/../etc", ""},
		{"neko", "x", "/opt/x/", ""},
		{"neko", "x", "", "10s"},
		{"neko", "x", "", "4h"},
		{"neko", "x", "", "bald"},
	} {
		if _, err := New(bad.project, bad.cmd, bad.dir, bad.timeout, now); err == nil {
			t.Errorf("angenommen: %+v", bad)
		}
	}
	d, _ := New("neko", "x", "", "", now)
	d.Herkunft = Herkunft{Art: Verschieben, Zeit: now}
	if Check(d) == nil {
		t.Error("Verschieben ohne Herkunft angenommen")
	}
	d.Herkunft.Von = "neu"
	if Check(d) != nil || !strings.Contains(d.Herkunft.Text(), "per Verschieben von neu") {
		t.Errorf("%v %s", Check(d), d.Herkunft.Text())
	}
}

func TestWords(t *testing.T) {
	got := Words(`git pull && bash "./setup.sh" --no-cache; ./b.sh|tee 'log datei'`)
	want := []string{"git", "pull", "bash", "./setup.sh", "--no-cache", "./b.sh", "tee", "log", "datei"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q", got)
	}
}
