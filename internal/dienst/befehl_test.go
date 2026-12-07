package dienst

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/aktualisieren"
	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/melden"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

// checkingUpdates prüft Befehle wie der Updater: neko gibt es, andere nicht.
type checkingUpdates struct {
	fakeUpdates
	recovered []string
}

func (c *checkingUpdates) CheckFile(_ context.Context, f *befehl.Datei) (aktualisieren.FileCheck, error) {
	if f.Projekt != "neko" {
		return aktualisieren.FileCheck{}, errors.New("Docker kennt hier kein Compose-Projekt " + f.Projekt)
	}
	if strings.HasPrefix(f.Aktualisieren.Ordner, "/etc") {
		return aktualisieren.FileCheck{}, &befehl.DirError{Err: errors.New("Ordner des Befehls /etc liegt nicht im Projektordner /opt/neko")}
	}
	return aktualisieren.FileCheck{
		RunAs:    aktualisieren.RunAs{Dir: "/srv/neko", User: "deploy", Docker: true, Timeout: f.TimeoutText()},
		Warnings: []string{"deploy darf Docker benutzen und kommt darüber an alles auf dem Server."},
		Notes:    []string{"Der Projektordner liegt nicht in Git."},
	}, nil
}

func (c *checkingUpdates) Recover(context.Context) []string { return c.recovered }

func TestEigenerBefehlSetzen(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	cu := &checkingUpdates{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Updates = cu; d.Befehle = store })
	ctx := context.Background()

	list, err := r.c.Commands(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("leer: %v %v", list, err)
	}
	// & wird in JSON zu \u0026: Auch ein langer Befehl voller & passt.
	long := strings.Repeat("&", 1500)
	if _, err := r.c.SetCommand(ctx, CommandRequest{Project: "neko", Command: "true " + long}); err != nil {
		t.Errorf("langer Befehl: %v", err)
	}
	rep, err := r.c.SetCommand(ctx, CommandRequest{Project: "neko", Command: "git pull && bash setup.sh --no-cache", Timeout: "90m", WithoutGit: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sum == "" || rep.File.Herkunft.Art != befehl.AmServer || rep.Before == nil || len(rep.Notes) != 1 || len(rep.Warnings) != 1 || rep.RunAs == nil || rep.RunAs.User != "deploy" || rep.RunAs.Timeout != "1 h 30 min" {
		t.Errorf("Antwort: %+v", rep)
	}
	f, sum, err := store.Get("neko")
	if err != nil || sum != rep.Sum || f.Aktualisieren.Zeitlimit != "90m" || !f.Aktualisieren.OhneGit {
		t.Fatalf("gespeichert: %+v %s %v", f, sum, err)
	}
	if fi, err := os.Stat(filepath.Join(store.Dir, "neko.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("Rechte: %v %v", fi, err)
	}
	for _, bad := range []CommandRequest{
		{Project: "gibtsnicht", Command: "true"},
		{Project: "neko", Command: "true", Dir: "/etc"},
		{Project: "neko", Command: "echo\x00hallo"},
		{Project: "neko", Command: ""},
		{Project: "../x", Command: "true"},
		{Project: "neko", Command: "true", Timeout: "5h"},
	} {
		if _, err := r.c.SetCommand(ctx, bad); err == nil {
			t.Errorf("angenommen: %+v", bad)
		}
	}
	if _, sum2, _ := store.Get("neko"); sum2 != rep.Sum {
		t.Error("abgelehnter Befehl hat den gültigen überschrieben")
	}
	list, _ = r.c.Commands(ctx)
	if len(list) != 1 || list[0].Name != "neko" || list[0].Datei.Aktualisieren.Befehl != "git pull && bash setup.sh --no-cache" {
		t.Errorf("Liste: %+v", list)
	}
	gone, err := r.c.RemoveCommand(ctx, "neko")
	if err != nil || !gone {
		t.Fatalf("entfernen: %v %v", gone, err)
	}
	if gone, _ = r.c.RemoveCommand(ctx, "neko"); gone {
		t.Error("zweimal entfernt")
	}
	jr := journal(t, r)
	for _, want := range []string{
		"projekt|Eigener Befehl für neko gesetzt (am Server): true &",
		"projekt|Eigener Befehl für neko geändert (am Server): git pull && bash setup.sh --no-cache|Server (root)|Befehl: git pull",
		"Zeitlimit: 1 h 30 min;Ohne Git erlaubt",
		"projekt|Eigener Befehl für neko entfernt (am Server)",
	} {
		if !strings.Contains(jr, want) {
			t.Errorf("Protokoll ohne %q:\n%s", want, jr)
		}
	}
}

func TestEigenerBefehlNurRoot(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	r := start(t, &Dienst{WebUID: me(), AdminUID: me() + 4711, Befehle: store, Updates: &checkingUpdates{}})
	ctx := context.Background()
	if _, err := r.c.SetCommand(ctx, CommandRequest{Project: "neko", Command: "true"}); err == nil || !strings.Contains(err.Error(), "Nur root") {
		t.Errorf("Website setzt Befehl: %v", err)
	}
	if _, err := r.c.Commands(ctx); err == nil {
		t.Error("Website liest Befehle")
	}
	if _, _, err := store.Get("neko"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("Datei: %v", err)
	}
	// Der Hauptserver reicht /intern/ nicht weiter, und unter /api/ gibt es
	// keinen Weg zum Setzen.
	for _, p := range []string{"/intern/befehl", "/intern/befehl/entfernen"} {
		if verbund.Allowed(p) {
			t.Errorf("verbund.Allowed(%s)", p)
		}
	}
}

// Im Leitstand: Vorschau mit Anmeldung, Setzen nur mit frisch
// eingegebenem Passwort, Entfernen mit Bestätigung; jede Änderung steht im
// Protokoll und geht als Mitteilung hinaus.
func TestEigenerBefehlImLeitstand(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	cu := &checkingUpdates{}
	sent := &sentNotices{}
	r, clk := doorRigWith(t, nil, func(d *Dienst) { d.Updates = cu; d.Befehle = store; d.Notify = sent })
	ctx := context.Background()
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	body := `{"projekt":"neko","befehl":"bash setup.sh --no-cache","zeitlimit":"90m","ohne_git":true}`
	if code, _ := r.api(t, "POST", "/api/befehl/setzen", "", body); code != http.StatusUnauthorized {
		t.Errorf("ohne Anmeldung: %d", code)
	}
	sid, err := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	// Vorschau: geprüft, nichts gespeichert.
	code, b := r.api(t, "POST", "/api/befehl/vorschau", sid, body)
	if code != 200 || !strings.Contains(b, `"laeuft":{"ordner":"/srv/neko","benutzer":"deploy","docker":true,"zeitlimit":"1 h 30 min"}`) || !strings.Contains(b, `"warnungen":["deploy darf Docker`) || !strings.Contains(b, `"art":"am-server","von":"Leitstand"`) {
		t.Fatalf("Vorschau: %d %s", code, b)
	}
	if code, b := r.api(t, "POST", "/api/befehl/vorschau", sid, `{"projekt":"gibtsnicht","befehl":"true"}`); code != http.StatusUnprocessableEntity || !strings.Contains(b, "kein Compose-Projekt") {
		t.Errorf("unbekanntes Projekt: %d %s", code, b)
	}
	// Fehler am Ordner nennen das Feld, auch schon beim Wortlaut.
	for _, dir := range []string{"/etc", "etc/../x"} {
		if code, b := r.api(t, "POST", "/api/befehl/vorschau", sid, `{"projekt":"neko","befehl":"true","ordner":"`+dir+`"}`); code != http.StatusUnprocessableEntity || !strings.Contains(b, `"feld":"ordner"`) {
			t.Errorf("Ordner %s: %d %s", dir, code, b)
		}
	}
	if _, _, err := store.Get("neko"); !errors.Is(err, befehl.ErrNone) {
		t.Fatalf("Vorschau hat gespeichert: %v", err)
	}
	// Setzen: nur mit frisch eingegebenem Passwort.
	if code, b := r.api(t, "POST", "/api/befehl/setzen", sid, body); code != http.StatusForbidden || !strings.Contains(b, `"bestaetigen":true`) || !strings.Contains(b, `"frisch":true`) {
		t.Fatalf("ohne Bestätigung: %d %s", code, b)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	clk.add(2 * FreshConfirm)
	if code, b := r.api(t, "POST", "/api/befehl/setzen", sid, body); code != http.StatusForbidden || !strings.Contains(b, `"frisch":true`) {
		t.Fatalf("nicht mehr frisch: %d %s", code, b)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, b := r.api(t, "POST", "/api/befehl/setzen", sid, body); code != 200 {
		t.Fatalf("setzen: %d %s", code, b)
	}
	f, _, err := store.Get("neko")
	if err != nil || f.Aktualisieren.Befehl != "bash setup.sh --no-cache" || f.Aktualisieren.Zeitlimit != "90m" || !f.Aktualisieren.OhneGit ||
		f.Herkunft.Art != befehl.AmServer || f.Herkunft.Von != befehl.ImLeitstand || !strings.HasPrefix(f.Herkunft.Text(), "im Leitstand gesetzt am") {
		t.Fatalf("gespeichert: %+v %v", f, err)
	}
	if code, b := r.api(t, "GET", "/api/befehl", sid, ""); code != 200 || !strings.Contains(b, `"projekt":"neko"`) {
		t.Errorf("Liste: %d %s", code, b)
	}
	// Derselbe Befehl noch einmal: Vorschau und Setzen sagen „unverändert“,
	// nichts wird geschrieben, gemeldet oder protokolliert.
	if code, b := r.api(t, "POST", "/api/befehl/vorschau", sid, body); code != 200 || !strings.Contains(b, `"unveraendert":true`) {
		t.Errorf("Vorschau unverändert: %d %s", code, b)
	}
	clk.add(2 * time.Second)
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	if code, b := r.api(t, "POST", "/api/befehl/setzen", sid, body); code != 200 || !strings.Contains(b, `"unveraendert":true`) {
		t.Errorf("Setzen unverändert: %d %s", code, b)
	}
	if g, _, _ := store.Get("neko"); g == nil || !g.Herkunft.Zeit.Equal(f.Herkunft.Zeit) {
		t.Errorf("unverändert neu geschrieben: %+v", g)
	}
	if code, _ := r.api(t, "POST", "/api/befehl/setzen", sid, `{"projekt":"neko","befehl":"x","mehr":1}`); code != http.StatusBadRequest {
		t.Errorf("unbekanntes Feld: %d", code)
	}
	// Entfernen.
	if code, b := r.api(t, "POST", "/api/befehl/entfernen", sid, `{"projekt":"neko"}`); code != 200 || !strings.Contains(b, `"entfernt":true`) {
		t.Fatalf("entfernen: %d %s", code, b)
	}
	if _, _, err := store.Get("neko"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("nach dem Entfernen: %v", err)
	}
	jr := journal(t, r)
	for _, want := range []string{
		"projekt|Eigener Befehl für neko gesetzt (im Leitstand): bash setup.sh --no-cache|203.0.113.9|Befehl: bash setup.sh --no-cache;Zeitlimit: 1 h 30 min;Ohne Git erlaubt",
		"projekt|Eigener Befehl für neko entfernt (im Leitstand); Aktualisieren läuft wieder wie üblich|203.0.113.9|Bisher: bash setup.sh",
	} {
		if !strings.Contains(jr, want) {
			t.Errorf("Protokoll ohne %q:\n%s", want, jr)
		}
	}
	if got := sent.titles(); got != "neko: eigener Befehl gesetzt|neko: eigener Befehl entfernt" {
		t.Errorf("Mitteilungen: %q", got)
	}
	sent.mu.Lock()
	if len(sent.got) > 0 && !strings.Contains(sent.got[0].Text, "im Leitstand von 203.0.113.9") {
		t.Errorf("Mitteilung: %q", sent.got[0].Text)
	}
	sent.mu.Unlock()
	// Die Wege des Dienstes für root bleiben unter /api/ unerreichbar.
	for _, p := range []string{"/api/intern/befehl", "/api/gespraech/befehl", "/api/aktualisieren/befehl"} {
		r.api(t, "POST", p, sid, `{"projekt":"neko","befehl":"touch /tmp/x"}`)
	}
	if _, _, err := store.Get("neko"); !errors.Is(err, befehl.ErrNone) {
		t.Errorf("ein anderer /api/-Pfad hat einen Befehl geschrieben: %v", err)
	}
}

func TestAktualisierenMitEigenemBefehl(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	cu := &checkingUpdates{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Updates = cu; d.Befehle = store })
	ctx := context.Background()
	rep, err := r.c.SetCommand(ctx, CommandRequest{Project: "neko", Command: "bash setup.sh --no-cache"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	sid, err := r.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	r.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	target := strings.Repeat("ab", 20)
	for _, bad := range []string{
		`{"projekt":"neko","ziel":"` + target + `"}`,
		`{"projekt":"neko","ziel":"HEAD","pruefsumme":"` + rep.Sum + `"}`,
		`{"projekt":"neko","pruefsumme":"abc"}`,
		`{"projekt":"neko","dienste":["app"],"pruefsumme":"` + rep.Sum + `"}`,
	} {
		if code, b := r.api(t, "POST", "/api/aktualisieren/starten", sid, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, code, b)
		}
	}
	if code, _ := r.api(t, "POST", "/api/aktualisieren/zurueck", sid, `{"projekt":"neko","pruefsumme":"`+rep.Sum+`"}`); code != http.StatusBadRequest {
		t.Errorf("zurück mit Prüfsumme: %d", code)
	}
	code, b := r.api(t, "POST", "/api/aktualisieren/starten", sid, `{"projekt":"neko","ziel":"`+target+`","pruefsumme":"`+rep.Sum+`"}`)
	if code != http.StatusAccepted {
		t.Fatalf("Start: %d %s", code, b)
	}
	r.d.wg.Wait()
	cu.mu.Lock()
	done := strings.Join(cu.done, ";")
	cu.mu.Unlock()
	if done != "befehl neko "+target+" "+rep.Sum {
		t.Errorf("Aufträge: %s", done)
	}
	jr := journal(t, r)
	for _, want := range []string{
		"projekt|Projekt neko aktualisieren mit eigenem Befehl gestartet: bash setup.sh --no-cache|203.0.113.9|Befehl: bash setup.sh --no-cache;Git bis abababababab",
		"projekt|Projekt neko aktualisiert: neuer Git-Stand, Images unverändert|203.0.113.9|Befehl: bash setup.sh --no-cache;Git bis abababababab;Exit-Code 0;Dauer ",
	} {
		if !strings.Contains(jr, want) {
			t.Errorf("Protokoll ohne %q:\n%s", want, jr)
		}
	}
}

func TestAktualisierenRettungNachNeustart(t *testing.T) {
	cu := &checkingUpdates{recovered: []string{"Aktualisieren von neko mit eigenem Befehl wurde vom Neustart des Dienstes unterbrochen; geändert hatte sich noch nichts"}}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Updates = cu })
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(journal(t, r), "vom Neustart des Dienstes unterbrochen") {
		if time.Now().After(deadline) {
			t.Fatalf("Protokoll: %s", journal(t, r))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Verschieben: Die Vorschau nennt den mitziehenden Befehl, oder dass ein
// älteres Ziel ihn nicht annimmt; die Ankunft steht im Protokoll.
func TestVerschiebenNimmtBefehlMit(t *testing.T) {
	r := newShiftRig(t)
	r.hs.src.Commands = map[string]string{"shop": "git pull && bash setup.sh --no-cache"}
	checks := func() string {
		p, err := r.haupt.shiftPreview(context.Background(), ShiftRequest{Projects: []string{"shop"}, From: "haupt", To: "power"})
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, c := range p.Checks {
			text += c.Level + ": " + c.Text + "\n"
		}
		return text
	}
	if got := checks(); !strings.Contains(got, "warn: power kennt keine eigenen Befehle (älteres HostDeck): shop kommt ohne seinen Befehl an") {
		t.Errorf("älteres Ziel:\n%s", got)
	}
	r.ps.tgt.Commands = true
	if got := checks(); !strings.Contains(got, "warn: shop bringt einen eigenen Befehl beim Aktualisieren mit: git pull && bash setup.sh --no-cache. Er gilt auf power sofort") {
		t.Errorf("neues Ziel:\n%s", got)
	}

	dir := t.TempDir()
	r.power.Befehle = &befehl.Store{Dir: filepath.Join(dir, "befehle")}
	r.power.Journal = &protokoll.Log{File: filepath.Join(dir, "protokoll.jsonl"), Now: r.clock}
	f, _ := befehl.New("shop", "git pull && bash setup.sh --no-cache", "", "", r.clock())
	f.Herkunft = befehl.Herkunft{Art: befehl.Verschieben, Von: "haupt", Zeit: r.clock()}
	if _, err := r.power.Befehle.Put(f); err != nil {
		t.Fatal(err)
	}
	r.ps.cmds = []string{"shop"}
	ctx := context.Background()
	id := "20261206-120000-abcd"
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opLock, ID: id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := r.power.shiftOp(ctx, shiftReq{Op: opUnpack, ID: id}, io.Discard); err != nil {
		t.Fatal(err)
	}
	es, _ := r.power.Journal.Last(10)
	var b strings.Builder
	for _, e := range es {
		b.WriteString(e.Kind + "|" + e.Text + "|" + e.Addr + "|" + strings.Join(e.Details, ";") + "\n")
	}
	if !strings.Contains(b.String(), "projekt|Eigener Befehl für shop kam per Verschieben an und gilt hier beim Aktualisieren: git pull") ||
		!strings.Contains(b.String(), "|Hauptserver|Befehl: git pull && bash setup.sh --no-cache;") || !strings.Contains(b.String(), "Herkunft: kam am") {
		t.Errorf("Protokoll:\n%s", b.String())
	}
	_, _ = r.power.shiftOp(ctx, shiftReq{Op: opUnlock, ID: id}, io.Discard)
}

// sentNotices sammelt Mitteilungen.
type sentNotices struct {
	Notifier
	mu  sync.Mutex
	got []melden.Message
}

func (s *sentNotices) Send(m melden.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, m)
}

func (s *sentNotices) titles() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.got {
		out = append(out, m.Title)
		if m.Tag != "" { // ein Tag ließe eine Änderung die vorige verdrängen
			out = append(out, "Tag="+m.Tag)
		}
	}
	return strings.Join(out, "|")
}

// Aus dem Backup angekommene Befehle meldet der Dienst beim Start und auf
// Zuruf von hostdeck restore, je einmal.
func TestBefehlAusBackupGemeldet(t *testing.T) {
	store := &befehl.Store{Dir: filepath.Join(t.TempDir(), "befehle")}
	f, _ := befehl.New("neko", "bash setup.sh --no-cache", "", "", time.Now())
	f.Herkunft = befehl.Herkunft{Art: befehl.Backup, Von: "vps1", Zeit: time.Now().UTC().Truncate(time.Second)}
	if _, err := store.Put(f); err != nil {
		t.Fatal(err)
	}
	store.MarkArrived("neko")
	sent := &sentNotices{}
	r, _ := doorRigWith(t, nil, func(d *Dienst) { d.Befehle = store; d.Notify = sent })
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(journal(t, r), "|Zurückspielen|Befehl: bash setup.sh --no-cache;") {
		if time.Now().After(deadline) {
			t.Fatalf("Protokoll: %s", journal(t, r))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if jr := journal(t, r); !strings.Contains(jr, "projekt|Eigener Befehl für neko kam aus dem Backup an und gilt hier beim Aktualisieren") || !strings.Contains(jr, "aus dem Backup von vps1") {
		t.Errorf("Protokoll: %s", jr)
	}
	if got := sent.titles(); got != "neko: eigener Befehl mitgebracht" {
		t.Errorf("Mitteilungen: %q", got)
	}
	// Auf Zuruf: Was nachkommt, meldet er sofort; Leeres meldet er nicht.
	store.MarkArrived("neko")
	ctx := context.Background()
	if n, err := r.c.CommandsArrived(ctx); err != nil || n != 1 {
		t.Errorf("Zuruf: %d %v", n, err)
	}
	if n, err := r.c.CommandsArrived(ctx); err != nil || n != 0 {
		t.Errorf("zweiter Zuruf: %d %v", n, err)
	}
	if got := sent.titles(); strings.Count(got, "mitgebracht") != 2 {
		t.Errorf("Mitteilungen: %q", got)
	}
}
