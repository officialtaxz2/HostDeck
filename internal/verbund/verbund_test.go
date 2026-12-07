package verbund

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/web"
)

func TestForwardableUndAllowed(t *testing.T) {
	cases := []struct {
		path      string
		forward   bool
		allowed   bool
		anyProtoP bool // als POST
	}{
		{"/api/ueberwachung", true, true, false},
		{"/api/backup/starten", true, true, false},
		{"/api/update", true, true, true},
		{"/api/sitzung", false, false, false},
		{"/api/bestaetigen", false, false, false},
		{"/api/zugang/freischalten", false, false, false},
		{"/api/umzug/starten", false, false, false},
		{"/api/server", false, false, false},
		{"/api/server/koppeln", false, false, false},
		{"/api/serverx", true, true, false}, // nur ganze Abschnitte zählen
		{"/api/ueberwachung/nachrichten/ntfy", false, false, false},
		{"/api/ueberwachung/nachrichten/geraet/entfernen", false, false, false},
		{"/api/ueberwachung/nachrichten/herzschlag", true, true, false},
		{"/api/gespraech/mitteilungen", false, true, false},
		{"/api/gespraech/entkoppeln", false, true, true},
		{"/api/gespraech/../sitzung", false, false, false},
		{"/intern/link", false, false, false},
		{"/api/../intern/link", false, false, false},
	}
	for _, c := range cases {
		if ok, _ := Forwardable(c.path); ok != c.forward {
			t.Errorf("Forwardable(%s) = %v, erwartet %v", c.path, ok, c.forward)
		}
		if ok := Allowed(c.path); ok != c.allowed {
			t.Errorf("Allowed(%s) = %v, erwartet %v", c.path, ok, c.allowed)
		}
		if ok := AnyProtocol(http.MethodPost, c.path); ok != c.anyProtoP {
			t.Errorf("AnyProtocol(POST %s) = %v, erwartet %v", c.path, ok, c.anyProtoP)
		}
	}
	if AnyProtocol(http.MethodGet, "/api/update") {
		t.Error("GET /api/update darf nicht an der Protokollversion vorbei")
	}
}

func TestNamen(t *testing.T) {
	for _, n := range []string{"power", "mini", "a", "server-2", strings.Repeat("a", 32)} {
		if !ValidName(n) {
			t.Errorf("%q sollte gültig sein", n)
		}
	}
	for _, n := range []string{"", "-a", "a-", "Power", "a_b", "a.b", strings.Repeat("a", 33), "a b", "../x"} {
		if ValidName(n) {
			t.Errorf("%q sollte ungültig sein", n)
		}
	}
	if got := CleanName("Power.example.de"); got != "power" {
		t.Errorf("CleanName: %q", got)
	}
	if got := CleanName("my_server 1"); got != "my-server-1" {
		t.Errorf("CleanName: %q", got)
	}
}

func testKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuthorizedKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".ssh", "authorized_keys")
	other := testKey(t)
	foreign := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(other.PublicKey()))) + " matze@laptop"
	// Eine fremde Zeile mit demselben Kommentar, aber ohne festen Befehl,
	// gehört nicht HostDeck und bleibt.
	look := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(other.PublicKey()))) + " " + LineMark + "falsch"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(foreign+"\r\n"+look), 0o600); err != nil {
		t.Fatal(err)
	}
	k1, k2 := testKey(t), testKey(t)
	if err := AddKey(path, AuthorizedLine(k1.PublicKey(), "haupt")); err != nil {
		t.Fatal(err)
	}
	if err := AddKey(path, AuthorizedLine(k2.PublicKey(), "haupt$neu")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	if !strings.HasPrefix(s, foreign+"\r\n"+look+"\n") {
		t.Fatalf("fremde Zeilen verändert:\n%s", s)
	}
	if strings.Count(s, `command="`+GespraechCommand+`"`) != 1 || !strings.Contains(s, "restrict,") || !strings.Contains(s, LineMark+"hauptneu\n") {
		t.Fatalf("Zeile des Hauptservers falsch:\n%s", s)
	}
	if HasKey(path, k1.PublicKey()) || !HasKey(path, k2.PublicKey()) || HasKey(path, other.PublicKey()) {
		t.Fatal("HasKey falsch")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("Rechte %v", fi.Mode())
	}
	if err := AddKey(path, "a\nb"); err == nil {
		t.Fatal("Zeile mit Umbruch angenommen")
	}
	n, err := RemoveKeys(path)
	if err != nil || n != 1 {
		t.Fatalf("RemoveKeys: %d %v", n, err)
	}
	b, _ = os.ReadFile(path)
	if string(b) != foreign+"\r\n"+look+"\n" {
		t.Fatalf("nach dem Entfernen:\n%q", b)
	}
	if n, err := RemoveKeys(filepath.Join(dir, "fehlt")); n != 0 || err != nil {
		t.Fatalf("fehlende Datei: %d %v", n, err)
	}
}

func TestListeUndAngebot(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	s := &Store{Dir: t.TempDir(), Now: func() time.Time { return now }}
	if s.PublicKey() != nil {
		t.Fatal("Schlüssel ohne Anlegen")
	}
	sg, err := s.Signer()
	if err != nil {
		t.Fatal(err)
	}
	if s.PublicKey() == nil || ssh.FingerprintSHA256(s.PublicKey()) != ssh.FingerprintSHA256(sg.PublicKey()) {
		t.Fatal("PublicKey passt nicht zum Signer")
	}
	if fi, _ := os.Stat(filepath.Join(s.Dir, KeyFile)); fi.Mode().Perm() != 0o600 {
		t.Fatalf("Schlüssel lesbar: %v", fi.Mode())
	}
	code, until, err := s.NewOffer("power", "203.0.113.5", 22)
	if err != nil || len(code) != 14 || !until.Equal(now.Add(OfferTTL)) {
		t.Fatalf("Angebot: %q %v %v", code, until, err)
	}
	b, _ := os.ReadFile(filepath.Join(s.Dir, ListFile))
	if strings.Contains(string(b), code) {
		t.Fatal("Einmal-Code steht im Klartext in der Liste")
	}
	o, ok := s.Offer("power")
	if !ok || o.Code != HashCode(strings.ToLower(code)) || o.Code != HashCode(strings.ReplaceAll(code, "-", "")) {
		t.Fatalf("Angebot: %+v", o)
	}
	if err := s.Add(Server{Name: "power", Host: "203.0.113.5", Port: 22, MachineID: "m1"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Offer("power"); ok {
		t.Fatal("Angebot bleibt nach dem Koppeln")
	}
	// Derselbe Rechner unter neuem Namen ersetzt den alten Eintrag.
	if err := s.Add(Server{Name: "stark", Host: "203.0.113.5", Port: 22, MachineID: "m1"}); err != nil {
		t.Fatal(err)
	}
	if l, _ := s.Servers(); len(l) != 1 || l[0].Name != "stark" {
		t.Fatalf("Liste: %+v", l)
	}
	if err := s.Add(Server{Name: "Kaputt"}); err == nil {
		t.Fatal("ungültiger Name angenommen")
	}
	_, _, _ = s.NewOffer("mini", "h", 22)
	now = now.Add(OfferTTL + time.Second)
	if len(s.Offers()) != 0 {
		t.Fatal("abgelaufenes Angebot gilt noch")
	}
	if name, err := s.SetSelf("haupt"); err != nil || name != "haupt" {
		t.Fatal(name, err)
	}
	if name, _ := s.SetSelf("anders"); name != "haupt" || s.Self() != "haupt" {
		t.Fatal("eigener Name änderte sich")
	}
}

// fakeDienst ist der Dienst des Nebenservers: Er zeigt, was ankommt.
type fakeDienst struct {
	mu   sync.Mutex
	last *http.Request
	body []byte
}

func (f *fakeDienst) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.last, f.body = r.Clone(context.Background()), b
	f.mu.Unlock()
	switch r.URL.Path {
	case "/intern/lauf":
		w.WriteHeader(http.StatusOK)
	case "/api/kurzstand":
		writeJSON(w, http.StatusOK, map[string]any{"version": "t", "cpu": 12.5})
	case "/api/boese":
		// Ein übernommener Nebenserver versucht es mit Seite, Cookie und
		// Umleitung.
		w.Header().Set("Content-Type", r.URL.Query().Get("art"))
		w.Header().Set("Set-Cookie", "hostdeck=angreifer; Path=/")
		w.Header().Set("Refresh", "0; url=https://evil.example")
		w.Header().Set("Content-Security-Policy", "script-src *")
		w.Header().Set("Content-Disposition", r.URL.Query().Get("dispo"))
		_, _ = io.WriteString(w, "<script>alert(1)</script>")
	default:
		writeJSON(w, http.StatusOK, map[string]any{
			"pfad": r.URL.Path, "query": r.URL.RawQuery, "leitstand": r.Header.Get(HeaderLeitstand),
			"eingang": r.Header.Get(web.GateHeader), "adresse": r.Header.Get(web.AddrHeader),
			"sitzung": r.Header.Get(web.SessionHeader), "cookie": r.Header.Get("Cookie"), "laenge": len(b),
		})
	}
}

func (f *fakeDienst) dial(h http.Handler) func(ctx context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() { _ = ServeConn(context.Background(), h, a) }()
		return b, nil
	}
}

// sshServer ist der Nebenserver: sshd mit genau einem erlaubten Schlüssel,
// jede Sitzung ist ein Gespräch.
type sshServer struct {
	addr    string
	hostKey ssh.Signer
	ln      net.Listener
	g       *Gespraech
}

func startSSH(t *testing.T, allowed ssh.PublicKey, g *Gespraech) *sshServer {
	t.Helper()
	s := &sshServer{hostKey: testKey(t), g: g}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if string(k.Marshal()) == string(allowed.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("nein")
		},
	}
	cfg.AddHostKey(s.hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.ln, s.addr = ln, ln.Addr().String()
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg)
		}
	}()
	return s
}

func (s *sshServer) serve(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "nein")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				ok := r.Type == "exec"
				if r.WantReply {
					r.Reply(ok, nil)
				}
				if ok {
					go func() {
						_ = ServeConn(context.Background(), s.g.Handler(), PipeConn(ch, ch, nil))
						ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{0}))
						ch.Close()
					}()
				}
			}
		}()
	}
}

type rig struct {
	store *Store
	v     *Verbund
	ssh   *sshServer
	dien  *fakeDienst
	neben string // Datenordner des Nebenservers
	srv   Server
}

func newRig(t *testing.T, machine string) *rig {
	t.Helper()
	r := &rig{store: &Store{Dir: t.TempDir()}, dien: &fakeDienst{}, neben: t.TempDir()}
	signer, err := r.store.Signer()
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveNeben(r.neben, &Neben{Haupt: "haupt", Name: "power", Key: ssh.FingerprintSHA256(signer.PublicKey()), Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	g := &Gespraech{DataDir: r.neben, Version: "t", Base: func() Hello { return Hello{Arch: "amd64", Host: "power", MachineID: machine} }}
	g.Dial = r.dien.dial(r.dien)
	r.ssh = startSSH(t, signer.PublicKey(), g)
	host, port, _ := net.SplitHostPort(r.ssh.addr)
	p, _ := strconv.Atoi(port)
	r.srv = Server{Name: "power", Host: host, Port: p, HostKey: ssh.FingerprintSHA256(r.ssh.hostKey.PublicKey()), HostKeyType: r.ssh.hostKey.PublicKey().Type(), MachineID: "m-power"}
	if err := r.store.Add(r.srv); err != nil {
		t.Fatal(err)
	}
	r.v = &Verbund{Store: r.store, Version: "t", Self: "haupt"}
	return r
}

func (r *rig) run(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.v.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Verbund endet nicht")
		}
	})
}

func (r *rig) wait(t *testing.T, state string) Status {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, ok := r.v.Get("power")
		if ok && st.State == state {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("Zustand %q erwartet, ist %+v", state, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestVerbundGespraech(t *testing.T) {
	r := newRig(t, "m-power")
	r.run(t)
	st := r.wait(t, StateUp)
	if st.Hello == nil || st.Hello.Haupt != "haupt" || st.Hello.Name != "power" || !st.Hello.Dienst || st.Hello.Protocol != Protocol {
		t.Fatalf("Hallo: %+v", st.Hello)
	}
	// Kurzstand ist aufgehoben.
	deadline := time.Now().Add(5 * time.Second)
	for len(st.Stand) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		st, _ = r.v.Get("power")
	}
	if !strings.Contains(string(st.Stand), `"cpu":12.5`) || st.At == nil {
		t.Fatalf("Kurzstand: %s", st.Stand)
	}

	// Weiterreichen aus dem Browser: Was der Browser an Anmeldung und
	// Eingang mitschickt, kommt drüben nicht an; dort steht der Name des
	// Hauptservers aus der Markierung.
	req := httptest.NewRequest(http.MethodPost, "/api/backup/starten?server=power&ab=3", strings.NewReader(`{"x":1}`))
	req.Header.Set(web.SessionHeader, "geheim")
	req.Header.Set("Cookie", "hostdeck=geheim")
	req.Header.Set(HeaderLeitstand, "boese")
	req.Header.Set(web.GateHeader, "Notausgang")
	rec := httptest.NewRecorder()
	r.v.Forward(rec, req, "power", "198.51.100.7")
	if rec.Code != http.StatusOK || rec.Header().Get(HeaderServer) != "power" {
		t.Fatalf("Weiterreichen: %d %s", rec.Code, rec.Body)
	}
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	want := map[string]any{"pfad": "/api/backup/starten", "query": "ab=3", "leitstand": "haupt", "eingang": "Leitstand haupt",
		"adresse": "Hauptserver haupt (198.51.100.7)", "sitzung": "", "cookie": "", "laenge": float64(7)}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %v, erwartet %v", k, got[k], v)
		}
	}

	// Nur für den Hauptserver: nie weitergereicht.
	rec = httptest.NewRecorder()
	r.v.Forward(rec, httptest.NewRequest(http.MethodPost, "/api/zugang/freischalten?server=power", nil), "power", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Zugang weitergereicht: %d", rec.Code)
	}
	// Interne Aufträge gehen nur über Call.
	var out map[string]any
	if err := r.v.Call(context.Background(), "power", http.MethodPost, InternalPrefix+"mitteilungen", map[string]any{"a": 1}, &out); err != nil || out["pfad"] != InternalPrefix+"mitteilungen" {
		t.Fatalf("Call: %v %v", out, err)
	}
	rec = httptest.NewRecorder()
	r.v.Forward(rec, httptest.NewRequest(http.MethodPost, InternalPrefix+"entkoppeln", nil), "power", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("interner Auftrag aus dem Browser weitergereicht: %d", rec.Code)
	}
	// Update-Datei hochladen.
	if _, err := r.v.Upload(context.Background(), "power", strings.NewReader("HDU"), 3); err != nil {
		t.Fatal(err)
	}
	r.dien.mu.Lock()
	if r.dien.last.URL.Path != "/api/update" || string(r.dien.body) != "HDU" {
		t.Fatalf("Upload: %s %q", r.dien.last.URL.Path, r.dien.body)
	}
	r.dien.mu.Unlock()
	// Unbekannter Server.
	if err := r.v.Call(context.Background(), "mini", http.MethodGet, "/api/kurzstand", nil, nil); err == nil {
		t.Fatal("unbekannter Server")
	}

	// Entkoppelt drüben: Das Gespräch nimmt nichts mehr an.
	if err := RemoveNeben(r.neben); err != nil {
		t.Fatal(err)
	}
	err := r.v.Call(context.Background(), "power", http.MethodGet, "/api/kurzstand", nil, nil)
	var ce *CallError
	if !errors.As(err, &ce) || ce.Code != http.StatusForbidden {
		t.Fatalf("nach dem Entkoppeln drüben: %v", err)
	}
}

func TestVerbundAndererSchluessel(t *testing.T) {
	r := newRig(t, "m-power")
	other := testKey(t)
	srv := r.srv
	srv.HostKey = ssh.FingerprintSHA256(other.PublicKey())
	if err := r.store.Add(srv); err != nil {
		t.Fatal(err)
	}
	r.run(t)
	st := r.wait(t, StateRefused)
	if !strings.Contains(st.Error, "anderen Schlüssel") {
		t.Fatalf("Fehler: %q", st.Error)
	}
	rec := httptest.NewRecorder()
	r.v.Forward(rec, httptest.NewRequest(http.MethodGet, "/api/ueberwachung", nil), "power", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("Weiterreichen trotz abgelehnter Verbindung: %d", rec.Code)
	}
}

func TestVerbundAndererRechner(t *testing.T) {
	r := newRig(t, "m-fremd")
	r.run(t)
	st := r.wait(t, StateRefused)
	if !strings.Contains(st.Error, "anderer Rechner") {
		t.Fatalf("Fehler: %q", st.Error)
	}
}

func TestVerbundNichtErreichbarMitAlarm(t *testing.T) {
	r := newRig(t, "m-power")
	r.ssh.ln.Close()
	var mu sync.Mutex
	now := time.Now()
	r.v.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	events := make(chan string, 4)
	r.v.Event = func(name, text string, up bool) { events <- text }
	saved := retryAfter
	retryAfter = []time.Duration{20 * time.Millisecond}
	t.Cleanup(func() { retryAfter = saved })
	r.run(t)
	st := r.wait(t, StateDown)
	if st.Error == "" {
		t.Fatal("kein Grund")
	}
	select {
	case e := <-events:
		t.Fatalf("Mitteilung zu früh: %s", e)
	case <-time.After(100 * time.Millisecond):
	}
	mu.Lock()
	now = now.Add(DownAlarm + time.Second)
	mu.Unlock()
	select {
	case e := <-events:
		if !strings.Contains(e, "power antwortet seit") {
			t.Fatalf("Mitteilung: %s", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("keine Mitteilung nach DownAlarm")
	}
	rec := httptest.NewRecorder()
	r.v.Forward(rec, httptest.NewRequest(http.MethodGet, "/api/ueberwachung", nil), "power", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "nicht erreichbar") {
		t.Fatalf("Weiterreichen: %d %s", rec.Code, rec.Body)
	}
}

func TestGespraechRegeln(t *testing.T) {
	dir := t.TempDir()
	d := &fakeDienst{}
	g := &Gespraech{DataDir: dir, Version: "t"}
	g.Dial = d.dial(d)
	h := g.Handler()
	do := func(method, path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	proto := map[string]string{HeaderProtocol: strconv.Itoa(Protocol)}
	// Ohne Markierung: nur das Hallo.
	if rec := do(http.MethodGet, HelloPath, nil); rec.Code != http.StatusOK {
		t.Fatalf("Hallo: %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/api/kurzstand", proto); rec.Code != http.StatusForbidden {
		t.Fatalf("ohne Kopplung: %d", rec.Code)
	}
	// Offen mit Einmal-Code.
	code := HashCode("ABCD-EFGH-1234")
	if err := SaveNeben(dir, &Neben{Haupt: "haupt", Code: code}); err != nil {
		t.Fatal(err)
	}
	if rec := do(http.MethodGet, "/api/kurzstand", proto); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "offen") {
		t.Fatalf("offen: %d %s", rec.Code, rec.Body)
	}
	var hl Hello
	rec := do(http.MethodGet, HelloPath, map[string]string{HeaderCode: HashCode("falsch")})
	_ = json.Unmarshal(rec.Body.Bytes(), &hl)
	if !hl.Pending || hl.CodeOK {
		t.Fatalf("falscher Code: %+v", hl)
	}
	rec = do(http.MethodGet, HelloPath, map[string]string{HeaderCode: code})
	hl = Hello{}
	_ = json.Unmarshal(rec.Body.Bytes(), &hl)
	if hl.Pending || !hl.CodeOK || hl.Haupt != "haupt" {
		t.Fatalf("richtiger Code: %+v", hl)
	}
	if n := LoadNeben(dir); n == nil || n.Code != "" {
		t.Fatalf("Markierung: %+v", n)
	}
	// Andere Protokollversion: nur Hallo, Update und Entkoppeln.
	old := map[string]string{HeaderProtocol: "0"}
	if rec := do(http.MethodGet, "/api/kurzstand", old); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "update_noetig") {
		t.Fatalf("alte Version: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodPost, "/api/update", old); rec.Code != http.StatusOK {
		t.Fatalf("Update bei alter Version: %d", rec.Code)
	}
	if rec := do(http.MethodPost, InternalPrefix+"entkoppeln", old); rec.Code != http.StatusOK {
		t.Fatalf("Entkoppeln bei alter Version: %d", rec.Code)
	}
	// Nur für den Hauptserver selbst: nie.
	if rec := do(http.MethodGet, "/api/sitzung", proto); rec.Code != http.StatusForbidden {
		t.Fatalf("Sitzung: %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/api/zugang/freischalten", proto); rec.Code != http.StatusForbidden {
		t.Fatalf("Zugang: %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/intern/link", proto); rec.Code != http.StatusForbidden {
		t.Fatalf("intern: %d", rec.Code)
	}
	// Unlesbare Markierung: lieber kein Zugang.
	if err := os.WriteFile(filepath.Join(dir, NebenFile), []byte("{kaputt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := LoadNeben(dir); n == nil || n.Haupt != "?" {
		t.Fatalf("unlesbar: %+v", n)
	}
	if rec := do(http.MethodGet, "/api/ueberwachung", proto); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "unlesbar") {
		t.Fatalf("unlesbare Markierung: %d %s", rec.Code, rec.Body)
	}
}

// Nach einem Update auf dem Nebenserver läuft dort noch das alte
// „hostdeck gespraech“. Es bittet um eine neue Verbindung; der Hauptserver
// verbindet sofort neu, ohne „nicht erreichbar“.
func TestVerbundNeuVerbindenNachUpdate(t *testing.T) {
	r := newRig(t, "m-power")
	var stale atomic.Bool
	r.ssh.g.Stale = func() bool { return stale.CompareAndSwap(true, false) }
	logs := make(chan string, 8)
	r.v.Log = func(format string, args ...any) { logs <- fmt.Sprintf(format, args...) }
	conns := make(chan bool, 8)
	r.v.Connected = func(_ context.Context, _ string, renewed bool) { conns <- renewed }
	r.run(t)
	r.wait(t, StateUp)
	if renewed := <-conns; renewed {
		t.Fatal("erste Verbindung als erneuert gemeldet")
	}
	stale.Store(true)
	r.v.Recheck("power")
	deadline := time.Now().Add(3 * time.Second)
	renewed := false
	for time.Now().Before(deadline) {
		if st, _ := r.v.Get("power"); st.State == StateDown {
			t.Fatalf("nach dem Update als nicht erreichbar gemeldet: %+v", st)
		}
		select {
		case l := <-logs:
			renewed = renewed || strings.Contains(l, "erneuert")
		default:
		}
		if renewed && !stale.Load() {
			if st, _ := r.v.Get("power"); st.State == StateUp && st.Hello != nil {
				// Der Haken für neue Verbindungen erfährt, dass HostDeck dort
				// erneuert wurde (Nachziehen erkennt so einen Rückweg).
				select {
				case again := <-conns:
					if !again {
						t.Fatal("Verbindung nach dem Erneuern nicht als erneuert gemeldet")
					}
					return
				case <-time.After(time.Second):
					t.Fatal("Haken lief nach dem Erneuern nicht")
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nicht neu verbunden (erneuert %v)", renewed)
}

// Ein übernommener Nebenserver kann über das Weiterreichen keine Seite,
// kein Skript und kein Cookie auf den Leitstand bringen.
func TestWeiterreichenFiltertAntwort(t *testing.T) {
	r := newRig(t, "m-power")
	r.run(t)
	r.wait(t, StateUp)
	cases := []struct{ art, dispo, wantType, wantDispo string }{
		{"text/html; charset=utf-8", "", "application/octet-stream", "attachment"},
		{"text/javascript", "inline", "application/octet-stream", "attachment"},
		{"image/svg+xml", "", "application/octet-stream", "attachment"},
		{"", "", "application/octet-stream", "attachment"},
		{"application/json; charset=utf-8", "attachment", "application/json", ""},
		{"application/x-ndjson", "", "application/x-ndjson", ""},
		{"application/zip", `attachment; filename="../../lt.zip"`, "application/zip", `attachment; filename=lt.zip`},
		{"text/plain", "", "text/plain", "attachment"},
	}
	for _, c := range cases {
		q := url.Values{"server": {"power"}, "art": {c.art}, "dispo": {c.dispo}}
		rec := httptest.NewRecorder()
		r.v.Forward(rec, httptest.NewRequest(http.MethodGet, "/api/boese?"+q.Encode(), nil), "power", "")
		h := rec.Header()
		if rec.Code != http.StatusOK || h.Get("Content-Type") != c.wantType || h.Get("Content-Disposition") != c.wantDispo {
			t.Errorf("%q: %d, Art %q, Disposition %q", c.art, rec.Code, h.Get("Content-Type"), h.Get("Content-Disposition"))
		}
		if h.Get("Set-Cookie") != "" || h.Get("Refresh") != "" || len(h.Values("Content-Security-Policy")) != 1 ||
			h.Get("Content-Security-Policy") != "sandbox; default-src 'none'" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get(HeaderServer) != "power" {
			t.Errorf("%q: Kopfzeilen %v", c.art, h)
		}
	}
}
