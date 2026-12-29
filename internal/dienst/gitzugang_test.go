package dienst

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/serverebene"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

// gitServers reicht interne Aufträge an den Dienst eines Nebenservers
// weiter, wie das Gespräch.
type gitServers struct {
	fakeServers
	neben *rig
	t     *testing.T
}

func (g *gitServers) Offers() []verbund.Offer {
	return []verbund.Offer{{Name: "klein", Host: "203.0.113.30", Port: 22, Until: time.Now().Add(time.Hour)}}
}

func (g *gitServers) Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error) {
	req, _ := http.NewRequestWithContext(ctx, method, "http://hostdeck-dienst"+path, body)
	for k, v := range hdr {
		req.Header[k] = v
	}
	req.Header.Set(verbund.HeaderLeitstand, "haupt")
	req.Header.Set(web.GateHeader, "Leitstand haupt")
	req.Header.Set(web.AddrHeader, "Hauptserver haupt (198.51.100.7)")
	resp, err := g.neben.c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e apiError
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return nil, &verbund.CallError{Code: resp.StatusCode, Msg: e.Error}
	}
	return resp, nil
}

func writeAt(t *testing.T, root, p, s string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func readAt(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		return "(fehlt)"
	}
	return string(b)
}

func TestGitZugangFuerNebenserver(t *testing.T) {
	ids := func(root string) {
		writeAt(t, root, "/etc/passwd", fmt.Sprintf("root:x:%d:%d::/root:/bin/bash\n", os.Getuid(), os.Getgid()), 0o644)
		writeAt(t, root, "/etc/group", fmt.Sprintf("root:x:%d:\n", os.Getgid()), 0o644)
	}
	src := t.TempDir()
	ids(src)
	writeAt(t, src, "/root/.ssh/id_ed25519", "PRIVAT\n", 0o600)
	writeAt(t, src, "/root/.ssh/id_ed25519.pub", "ssh-ed25519 AAAA root@haupt\n", 0o644)
	writeAt(t, src, "/root/.ssh/known_hosts", "github.com ssh-ed25519 AAAAgh\n", 0o644)
	writeAt(t, src, "/root/.ssh/authorized_keys", "ssh-ed25519 AAAAlogin\n", 0o600)
	writeAt(t, src, "/root/.gitconfig", "[user]\n\tname = Haupt\n", 0o644)
	dst := t.TempDir()
	ids(dst)

	neben, _ := doorRigWith(t, nil, func(d *Dienst) {
		d.Neben = func() *verbund.Neben { return &verbund.Neben{Haupt: "haupt", Name: "power"} }
		d.NebenSide = &fakeNeben{}
		d.GitRoot = dst
	})
	gs := &gitServers{neben: neben, t: t}
	sent := &sentNotices{}
	haupt, _ := doorRigWith(t, nil, func(d *Dienst) {
		d.Verbund = gs
		d.Notify = sent
		d.GitSource = serverebene.Source{Root: src}
	})
	ctx := context.Background()
	if err := haupt.c.SetPassword(ctx, testPW); err != nil {
		t.Fatal(err)
	}
	sid, _ := haupt.c.Door().Login(ctx, testPW, web.Visitor{Gate: "Test", Addr: "203.0.113.9"})

	// Die Seite Server nennt, was mitginge: Namen, keine Inhalte.
	code, b := haupt.api(t, "GET", "/api/server", sid, "")
	if code != 200 || !strings.Contains(b, `"git_zugang":{"titel":"Git-Zugang von root (~/.ssh/id_ed25519, ~/.ssh/id_ed25519.pub, ~/.ssh/known_hosts, ~/.gitconfig)"`) || strings.Contains(b, "PRIVAT") || strings.Contains(b, "authorized_keys") {
		t.Fatalf("Seite Server: %d %s", code, b)
	}
	// Vorschau: drüben ändert sich nichts.
	code, b = haupt.api(t, "POST", "/api/server/git-zugang/vorschau", sid, `{"name":"power"}`)
	if code != 200 || !strings.Contains(b, "käme beim Übernehmen dazu") || !strings.Contains(b, `"uebernommen":false`) {
		t.Fatalf("Vorschau: %d %s", code, b)
	}
	if got := readAt(t, dst, "/root/.ssh/id_ed25519"); got != "(fehlt)" {
		t.Fatalf("Vorschau hat geschrieben: %q", got)
	}
	if code, _ := haupt.api(t, "POST", "/api/server/git-zugang/vorschau", sid, `{"name":"mini"}`); code != http.StatusNotFound {
		t.Errorf("unbekannter Server: %d", code)
	}
	// Übergeben: nur mit Bestätigung.
	if code, _ := haupt.api(t, "POST", "/api/server/git-zugang", sid, `{"name":"power"}`); code != http.StatusForbidden {
		t.Fatalf("ohne Bestätigung: %d", code)
	}
	haupt.api(t, "POST", "/api/bestaetigen", sid, `{"passwort":"`+testPW+`"}`)
	code, b = haupt.api(t, "POST", "/api/server/git-zugang", sid, `{"name":"power"}`)
	if code != 200 || !strings.Contains(b, `"uebernommen":true`) || !strings.Contains(b, "übernommen") {
		t.Fatalf("übergeben: %d %s", code, b)
	}
	if readAt(t, dst, "/root/.ssh/id_ed25519") != "PRIVAT\n" || readAt(t, dst, "/root/.gitconfig") != "[user]\n\tname = Haupt\n" ||
		readAt(t, dst, "/root/.ssh/known_hosts") != "github.com ssh-ed25519 AAAAgh\n" || readAt(t, dst, "/root/.ssh/authorized_keys") != "(fehlt)" {
		t.Fatal("drüben nicht wie erwartet")
	}
	if j := journal(t, haupt); !strings.Contains(j, "verbund|Git-Zugang von root an power gegeben|203.0.113.9|✓ Git-Zugang von root (~/.ssh/id_ed25519, ~/.ssh/id_ed25519.pub, ~/.ssh/known_hosts, ~/.gitconfig): übernommen") {
		t.Errorf("Protokoll Hauptserver:\n%s", j)
	}
	if j := journal(t, neben); !strings.Contains(j, "verbund|Git-Zugang von root vom Hauptserver übernommen|Hauptserver haupt (198.51.100.7)|✓") {
		t.Errorf("Protokoll Nebenserver:\n%s", j)
	}
	if got := sent.titles(); got != "power: Git-Zugang von root übernommen" {
		t.Errorf("Mitteilungen: %q", got)
	}

	// Beim Koppeln mit Haken: nach dem Koppeln, im Lauf zu sehen. Was schon
	// da ist, bleibt.
	writeAt(t, dst, "/root/.gitconfig", "[user]\n\tname = Neben\n", 0o644)
	code, b = haupt.api(t, "POST", "/api/server/koppeln", sid, `{"name":"mini","adresse":"203.0.113.20","passwort":"x","git_zugang":true}`)
	if code != http.StatusAccepted {
		t.Fatalf("koppeln: %d %s", code, b)
	}
	lines := serverJobLines(haupt)
	if !strings.Contains(lines, "Git-Zugang von root an mini") || !strings.Contains(lines, "/root/.gitconfig liegt hier schon anders") {
		t.Errorf("Lauf:\n%s", lines)
	}
	if readAt(t, dst, "/root/.gitconfig") != "[user]\n\tname = Neben\n" {
		t.Error("vorhandene .gitconfig überschrieben")
	}

	// Koppeln mit Befehl (Verbinden), und ein Schlüssel, der sich auch am
	// Hauptserver als root anmeldet: Der Lauf warnt davor.
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "deploy")
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := ssh.NewPublicKey(priv.Public())
	writeAt(t, src, "/root/.ssh/deploy", string(pem.EncodeToMemory(blk)), 0o600)
	writeAt(t, src, "/root/.ssh/config", "Host github.com\n  IdentityFile ~/.ssh/deploy\n", 0o600)
	writeAt(t, src, "/root/.ssh/authorized_keys", string(ssh.MarshalAuthorizedKey(pk)), 0o600)
	code, b = haupt.api(t, "GET", "/api/server", sid, "")
	if code != 200 || !strings.Contains(b, `"meldet_an":["~/.ssh/deploy"]`) {
		t.Fatalf("Seite Server mit Anmelde-Schlüssel: %d %s", code, b)
	}
	code, b = haupt.api(t, "POST", "/api/server/verbinden", sid, `{"name":"klein","git_zugang":true}`)
	if code != http.StatusAccepted {
		t.Fatalf("verbinden: %d %s", code, b)
	}
	lines = serverJobLines(haupt)
	if !strings.Contains(lines, "Git-Zugang von root an klein") || !strings.Contains(lines, "! ~/.ssh/deploy meldet sich auch an diesem Server als root an: Wer auf klein root ist oder dort als Benutzer mit sudo arbeitet") {
		t.Errorf("Lauf Verbinden:\n%s", lines)
	}
	if readAt(t, dst, "/root/.ssh/deploy") == "(fehlt)" || readAt(t, dst, "/root/.ssh/config") == "(fehlt)" || readAt(t, dst, "/root/.ssh/authorized_keys") != "(fehlt)" {
		t.Error("Verbinden: drüben nicht wie erwartet")
	}

	// Direkt, ohne Hauptserver, nimmt der Nebenserver nichts an; vom
	// Hauptserver nur Git-Zugang.
	req, _ := http.NewRequest("POST", "http://hostdeck-dienst"+gitAccessPath, strings.NewReader(`{"uebernehmen":true,"punkte":[]}`))
	if code, _ := neben.do(t, req); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Errorf("ohne Hauptserver: %d", code)
	}
	it, _ := serverebene.Source{Root: src}.GitAccess()
	it.Files[0].Path = "/root/.ssh/authorized_keys"
	bad, _ := json.Marshal(serverebene.Level{Apply: true, Items: []serverebene.Item{it}})
	if _, err := gs.Open(ctx, "power", "POST", gitAccessPath, nil, strings.NewReader(string(bad))); err == nil || !strings.Contains(err.Error(), "nimmt dieser Server nicht an") {
		t.Errorf("authorized_keys: %v", err)
	}
	if readAt(t, dst, "/root/.ssh/authorized_keys") != "(fehlt)" {
		t.Error("authorized_keys geschrieben")
	}
}

// serverJobLines wartet, bis der Server-Lauf (Koppeln, Verbinden) fertig
// ist, und gibt seine Ausgabe.
func serverJobLines(r *rig) string {
	for i := 0; i < 200; i++ {
		r.d.mu.Lock()
		run := r.d.srun
		done := run != nil && !run.job.Running
		var lines string
		if done {
			lines = strings.Join(run.job.Lines, "\n")
		}
		r.d.mu.Unlock()
		if done {
			return lines
		}
		time.Sleep(20 * time.Millisecond)
	}
	return "(läuft noch)"
}
