package verbund

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/outdir"
	"github.com/officialtaxz2/hostdeck/internal/web"
)

// Zustände einer Verbindung.
const (
	StateConnecting = "verbindet"
	StateUp         = "verbunden"
	StateDown       = "nicht-erreichbar"
	StateUpdate     = "update-noetig" // Protokoll passt nicht
	StateRefused    = "abgelehnt"     // Schlüssel abgelehnt oder Server gibt sich anders aus
	StateQuiet      = "ruht"          // dieser Leitstand verbindet sich nicht (Probe-Kopie, abgelöst)
)

// Takte.
var (
	HelloEvery  = 15 * time.Second
	StandEvery  = 30 * time.Second
	DownAlarm   = 5 * time.Minute // so lange still, dann eine Mitteilung
	retryAfter  = []time.Duration{5 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute}
	dialTimeout = 20 * time.Second
	callTimeout = 20 * time.Second
)

// Status ist der Stand einer Verbindung für den Leitstand.
type Status struct {
	Server
	State string     `json:"zustand"`
	Error string     `json:"fehler,omitempty"`
	Since *time.Time `json:"zustand_seit,omitempty"`
	Hello *Hello     `json:"hallo,omitempty"`
	// Stand ist der letzte Kurzstand des Servers (auch wenn er gerade
	// nicht antwortet), At seine Zeit.
	Stand json.RawMessage `json:"stand,omitempty"`
	At    *time.Time      `json:"stand_von,omitempty"`
	// Latency: Dauer des letzten Hallos in Millisekunden.
	Latency int `json:"antwortzeit_ms,omitempty"`
}

// Verbund hält auf dem Hauptserver die Verbindungen zu den Nebenservern.
type Verbund struct {
	Store   *Store
	Version string
	// Self ist der Name dieses Servers (Hauptserver).
	Self string
	// Quiet: Dieser Leitstand verbindet sich nicht (Probe-Kopie, abgelöster
	// Server). nil: nie still.
	Quiet func() bool
	// Dial baut die TCP-Verbindung; nil: net.Dialer. Für Tests.
	Dial func(ctx context.Context, addr string) (net.Conn, error)
	// Event meldet Kopplung, Ausfall und Rückkehr (Protokoll und
	// Mitteilung). up: wieder erreichbar.
	Event func(name, text string, up bool)
	// Connected läuft nach jeder neuen Verbindung, etwa um die
	// Mitteilungs-Einstellungen weiterzugeben. renewed: Die Verbindung davor
	// endete, weil HostDeck dort erneuert wurde (Programm ausgetauscht, etwa
	// durch ein Update oder dessen Rückweg).
	Connected func(ctx context.Context, name string, renewed bool)
	Log       func(format string, args ...any)
	Now       func() time.Time

	mu    sync.Mutex
	ctx   context.Context
	conns map[string]*conn
	wg    sync.WaitGroup
}

type conn struct {
	srv     Server
	cancel  context.CancelFunc
	client  *ssh.Client
	tr      *http.Transport
	state   string
	err     string
	since   time.Time
	hello   *Hello
	latency time.Duration
	alarmed bool // Ausfall gemeldet
	renewed bool // zuletzt getrennt, weil HostDeck dort erneuert wurde
	wake    chan struct{}
}

func (v *Verbund) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Verbund) logf(format string, args ...any) {
	if v.Log != nil {
		v.Log(format, args...)
	}
}

// Run hält die Verbindungen, bis ctx endet.
func (v *Verbund) Run(ctx context.Context) {
	v.mu.Lock()
	v.ctx = ctx
	if v.conns == nil {
		v.conns = map[string]*conn{}
	}
	v.mu.Unlock()
	v.Sync()
	<-ctx.Done()
	v.wg.Wait()
}

// Sync gleicht die laufenden Verbindungen mit der Liste ab: neue Server
// verbinden, entfernte trennen.
func (v *Verbund) Sync() {
	list, err := v.Store.Servers()
	if err != nil {
		v.logf("Verbund: Liste nicht lesbar: %v", err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.ctx == nil {
		return
	}
	want := map[string]Server{}
	for _, s := range list {
		want[s.Name] = s
	}
	for name, c := range v.conns {
		if s, ok := want[name]; !ok || s != c.srv {
			c.cancel()
			delete(v.conns, name)
		}
	}
	for name, s := range want {
		if _, ok := v.conns[name]; ok {
			continue
		}
		ctx, cancel := context.WithCancel(v.ctx)
		c := &conn{srv: s, cancel: cancel, state: StateConnecting, since: v.now(), wake: make(chan struct{}, 1)}
		v.conns[name] = c
		v.wg.Add(1)
		go func() { defer v.wg.Done(); v.keep(ctx, c) }()
	}
}

// Recheck verbindet einen Server sofort neu (Knopf „Verbindung prüfen“).
func (v *Verbund) Recheck(name string) bool {
	v.mu.Lock()
	c := v.conns[name]
	v.mu.Unlock()
	if c == nil {
		return false
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
}

func (v *Verbund) set(c *conn, state, msg string) {
	v.mu.Lock()
	old := c.state
	if old != state {
		c.since = v.now()
	}
	c.state, c.err = state, msg
	v.mu.Unlock()
}

// keep hält eine Verbindung: verbinden, regelmäßig Hallo und Kurzstand,
// bei Ausfall mit wachsenden Pausen neu.
func (v *Verbund) keep(ctx context.Context, c *conn) {
	defer v.drop(c)
	fail := 0
	for ctx.Err() == nil {
		if v.Quiet != nil && v.Quiet() {
			v.set(c, StateQuiet, "")
			if !v.sleep(ctx, c, time.Minute) {
				return
			}
			continue
		}
		state, err := v.connect(ctx, c)
		if err != nil {
			v.drop(c)
			v.set(c, state, err.Error())
			v.alarm(c)
			wait := retryAfter[min(fail, len(retryAfter)-1)]
			fail++
			if !v.sleep(ctx, c, wait) {
				return
			}
			continue
		}
		fail = 0
		v.back(c)
		v.mu.Lock()
		renewed := c.renewed
		c.renewed = false
		v.mu.Unlock()
		if v.Connected != nil {
			v.Connected(ctx, c.srv.Name, renewed)
		}
		v.watch(ctx, c)
	}
}

// sleep wartet d oder bis „Verbindung prüfen“; false: ctx ist zu Ende.
func (v *Verbund) sleep(ctx context.Context, c *conn, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-c.wake:
	}
	return true
}

// watch fragt Hallo und Kurzstand, bis die Verbindung nicht mehr antwortet.
func (v *Verbund) watch(ctx context.Context, c *conn) {
	v.fetchStand(ctx, c)
	hello := time.NewTicker(HelloEvery)
	defer hello.Stop()
	stand := time.NewTicker(StandEvery)
	defer stand.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
			if _, err := v.ping(ctx, c, ""); err != nil {
				v.lostOrRenew(c, err)
				return
			}
			v.fetchStand(ctx, c)
		case <-hello.C:
			h, err := v.ping(ctx, c, "")
			if err != nil {
				v.lostOrRenew(c, err)
				return
			}
			if h.Protocol != Protocol {
				v.set(c, StateUpdate, "")
			} else if h.Pending {
				v.set(c, StateRefused, "Die Kopplung ist dort noch offen.")
			} else {
				v.set(c, StateUp, "")
			}
		case <-stand.C:
			v.fetchStand(ctx, c)
		}
	}
}

// lostOrRenew: Nach einem Update dort verbindet der Hauptserver sofort neu
// (kein Ausfall); sonst gilt der Server als nicht erreichbar.
func (v *Verbund) lostOrRenew(c *conn, err error) {
	if reconnect(err) {
		v.drop(c)
		v.mu.Lock()
		c.renewed = true
		v.mu.Unlock()
		v.logf("%s: HostDeck dort erneuert, verbinde neu", c.srv.Name)
		return
	}
	v.lost(c, err)
}

func (v *Verbund) lost(c *conn, err error) {
	v.drop(c)
	v.set(c, StateDown, plainErr(err))
	v.alarm(c)
}

// alarm meldet einen Ausfall, wenn er DownAlarm lang anhält (einmal).
func (v *Verbund) alarm(c *conn) {
	v.mu.Lock()
	since, state, done := c.since, c.state, c.alarmed
	if state != StateDown || done || v.now().Sub(since) < DownAlarm {
		v.mu.Unlock()
		return
	}
	c.alarmed = true
	v.mu.Unlock()
	if v.Event != nil {
		v.Event(c.srv.Name, c.srv.Name+" antwortet seit "+since.Local().Format("15:04")+" nicht", false)
	}
}

// back meldet die Rückkehr nach einem gemeldeten Ausfall.
func (v *Verbund) back(c *conn) {
	v.mu.Lock()
	was := c.alarmed
	c.alarmed = false
	v.mu.Unlock()
	if was && v.Event != nil {
		v.Event(c.srv.Name, c.srv.Name+" ist wieder erreichbar", true)
	}
}

// connect baut die SSH-Verbindung mit dem Schlüssel des Hauptservers auf und
// prüft Hallo und Protokoll.
func (v *Verbund) connect(ctx context.Context, c *conn) (string, error) {
	client, err := v.Client(ctx, c.srv)
	if err != nil {
		var ke *keyError
		if errors.As(err, &ke) {
			return StateRefused, err
		}
		return StateDown, err
	}
	tr := Transport(client)
	v.mu.Lock()
	c.client, c.tr = client, tr
	v.mu.Unlock()
	go keepAlive(ctx, client)
	h, err := v.ping(ctx, c, "")
	if err != nil {
		return StateDown, err
	}
	switch {
	case h.Protocol != Protocol:
		v.set(c, StateUpdate, "")
	case h.Pending:
		v.set(c, StateRefused, "Die Kopplung ist dort noch offen.")
	case c.srv.MachineID != "" && h.MachineID != "" && h.MachineID != c.srv.MachineID:
		return StateRefused, fmt.Errorf("an %s antwortet ein anderer Rechner als beim Koppeln (Rechner-Kennung %s statt %s)", c.srv.Addr(), short(h.MachineID), short(c.srv.MachineID))
	default:
		v.set(c, StateUp, "")
	}
	return "", nil
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8] + "…"
	}
	return s
}

type keyError struct{ msg string }

func (e *keyError) Error() string { return e.msg }

// Client baut eine SSH-Verbindung zu srv mit dem Schlüssel des
// Hauptservers. Der Schlüssel des Servers muss der beim Koppeln geprüfte
// sein.
func (v *Verbund) Client(ctx context.Context, srv Server) (*ssh.Client, error) {
	signer, err := v.Store.Signer()
	if err != nil {
		return nil, fmt.Errorf("Schlüssel des Hauptservers: %v", err)
	}
	cfg := &ssh.ClientConfig{
		User:              "root",
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyAlgorithms: HostKeyAlgos(srv.HostKeyType),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if fp := ssh.FingerprintSHA256(k); fp != srv.HostKey {
				return &keyError{fmt.Sprintf("%s meldet sich mit einem anderen Schlüssel als beim Koppeln (jetzt %s, gekoppelt mit %s). Ist der Server neu installiert, entkoppeln und neu koppeln; sonst gibt sich ein anderer Rechner als dein Server aus", srv.Addr(), fp, srv.HostKey)}
			}
			return nil
		},
		Timeout: dialTimeout,
	}
	return v.dialSSH(ctx, srv.Addr(), cfg)
}

func (v *Verbund) dialSSH(ctx context.Context, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	var nc net.Conn
	var err error
	if v.Dial != nil {
		nc, err = v.Dial(ctx, addr)
	} else {
		dctx, cancel := context.WithTimeout(ctx, dialTimeout)
		var d net.Dialer
		nc, err = d.DialContext(dctx, "tcp", addr)
		cancel()
	}
	if err != nil {
		return nil, fmt.Errorf("%s ist nicht erreichbar (%v)", addr, plainErr(err))
	}
	_ = nc.SetDeadline(time.Now().Add(dialTimeout))
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	stop()
	if err != nil {
		nc.Close()
		var ke *keyError
		if errors.As(err, &ke) {
			return nil, ke
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, &keyError{"der Server nimmt den Schlüssel des Hauptservers nicht an (Zeile in /root/.ssh/authorized_keys entfernt, oder sshd erlaubt root keine Anmeldung mit Schlüssel)"}
		}
		return nil, fmt.Errorf("Anmeldung an %s: %v", addr, plainErr(err))
	}
	_ = nc.SetDeadline(time.Time{})
	return ssh.NewClient(sc, chans, reqs), nil
}

// HostKeyAlgos sind die Signaturverfahren zu einer Schlüsselart; nil: alle.
func HostKeyAlgos(typ string) []string {
	switch typ {
	case "":
		return nil
	case ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	default:
		return []string{typ}
	}
}

func plainErr(err error) string {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

// Transport spricht HTTP über SSH-Sitzungen: Jede Verbindung ist eine
// Sitzung mit „hostdeck gespraech“ (der Server setzt den Befehl ohnehin fest).
func Transport(client *ssh.Client) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			type res struct {
				c   net.Conn
				err error
			}
			ch := make(chan res, 1)
			go func() {
				s, err := client.NewSession()
				if err != nil {
					ch <- res{nil, err}
					return
				}
				in, err := s.StdinPipe()
				if err != nil {
					s.Close()
					ch <- res{nil, err}
					return
				}
				out, err := s.StdoutPipe()
				if err != nil {
					s.Close()
					ch <- res{nil, err}
					return
				}
				if err := s.Start("hostdeck gespraech"); err != nil {
					s.Close()
					ch <- res{nil, err}
					return
				}
				ch <- res{PipeConn(out, noHalfClose{in}, s.Close), nil}
			}()
			select {
			case r := <-ch:
				return r.c, r.err
			case <-ctx.Done():
				go func() {
					if r := <-ch; r.c != nil {
						r.c.Close()
					}
				}()
				return nil, ctx.Err()
			}
		},
		MaxIdleConnsPerHost: 4,
		MaxConnsPerHost:     8, // sshd erlaubt meist 10 Sitzungen je Verbindung
		IdleConnTimeout:     5 * time.Minute,
		DisableCompression:  true,
	}
}

// keepAlive fragt regelmäßig über SSH, ob der Server noch antwortet; sonst
// trennt es die Verbindung, und alle Aufträge enden mit einem Fehler statt
// zu hängen.
func keepAlive(ctx context.Context, client *ssh.Client) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			client.Close()
			return
		case <-t.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		select {
		case <-ctx.Done():
			client.Close()
			return
		case err := <-reply:
			if err != nil {
				return
			}
		case <-time.After(45 * time.Second):
			client.Close()
			return
		}
	}
}

// drop schließt die SSH-Verbindung.
func (v *Verbund) drop(c *conn) {
	v.mu.Lock()
	cl, tr := c.client, c.tr
	c.client, c.tr = nil, nil
	v.mu.Unlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
	if cl != nil {
		cl.Close()
	}
}

// ping fragt das Hallo; code: Einmal-Code beim Koppeln mit Befehl.
func (v *Verbund) ping(ctx context.Context, c *conn, code string) (Hello, error) {
	var h Hello
	start := time.Now()
	hdr := http.Header{}
	if code != "" {
		hdr.Set(HeaderCode, code)
	}
	if err := v.call(ctx, c, http.MethodGet, HelloPath, hdr, nil, &h); err != nil {
		return h, err
	}
	v.mu.Lock()
	c.hello = &h
	c.latency = time.Since(start)
	v.mu.Unlock()
	return h, nil
}

// fetchStand holt den Kurzstand und hebt ihn auf.
func (v *Verbund) fetchStand(ctx context.Context, c *conn) {
	var raw json.RawMessage
	if err := v.call(ctx, c, http.MethodGet, "/api/kurzstand", nil, nil, &raw); err != nil {
		v.logf("Verbund: Kurzstand von %s: %v", c.srv.Name, err)
		return
	}
	v.saveStand(c.srv.Name, raw)
}

type standFile struct {
	At    time.Time       `json:"zeit"`
	Stand json.RawMessage `json:"stand"`
}

func (v *Verbund) saveStand(name string, raw json.RawMessage) {
	dir := filepath.Join(v.Store.Dir, StandDir)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	b, _ := json.Marshal(standFile{At: v.now(), Stand: raw})
	_ = outdir.WritePrivate(filepath.Join(dir, name+".json"), b)
}

func (v *Verbund) loadStand(name string) (json.RawMessage, *time.Time) {
	b, err := os.ReadFile(filepath.Join(v.Store.Dir, StandDir, name+".json"))
	if err != nil {
		return nil, nil
	}
	var f standFile
	if json.Unmarshal(b, &f) != nil || len(f.Stand) == 0 {
		return nil, nil
	}
	return f.Stand, &f.At
}

// call schickt einen Auftrag über das Gespräch.
func (v *Verbund) call(ctx context.Context, c *conn, method, path string, hdr http.Header, body io.Reader, out any) error {
	v.mu.Lock()
	tr := c.tr
	v.mu.Unlock()
	if tr == nil {
		return errors.New("keine Verbindung")
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.srv.Name+path, body)
	if err != nil {
		return err
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	req.Header.Set(HeaderProtocol, strconv.Itoa(Protocol))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error     string `json:"error"`
			Reconnect bool   `json:"neu_verbinden"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &CallError{Code: resp.StatusCode, Msg: e.Error, Reconnect: e.Reconnect}
		}
		return &CallError{Code: resp.StatusCode, Msg: resp.Status}
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// CallError ist eine Ablehnung durch den Nebenserver.
type CallError struct {
	Code int
	Msg  string
	// Reconnect: Das Gespräch dort läuft noch mit dem alten Programm
	// (nach einem Update) und will neu verbunden werden.
	Reconnect bool
}

// reconnect sagt, ob err nur „bitte neu verbinden“ heißt.
func reconnect(err error) bool {
	var ce *CallError
	return errors.As(err, &ce) && ce.Reconnect
}

func (e *CallError) Error() string { return e.Msg }

// Call schickt einen internen Auftrag an einen verbundenen Server.
func (v *Verbund) Call(ctx context.Context, name, method, path string, in, out any) error {
	c, err := v.ready(name)
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	return v.call(ctx, c, method, path, nil, body, out)
}

// Open schickt einen internen Auftrag ohne Zeitgrenze und gibt die Antwort
// zum Lesen zurück, etwa einen Datenstrom; ctx beendet ihn. Eine Ablehnung
// (Status ab 300) kommt als *CallError.
func (v *Verbund) Open(ctx context.Context, name, method, path string, hdr http.Header, body io.Reader) (*http.Response, error) {
	c, err := v.ready(name)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	tr := c.tr
	v.mu.Unlock()
	if tr == nil {
		return nil, errors.New("keine Verbindung")
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+c.srv.Name+path, body)
	if err != nil {
		return nil, err
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	req.Header.Set(HeaderProtocol, strconv.Itoa(Protocol))
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, &CallError{Code: resp.StatusCode, Msg: e.Error}
		}
		return nil, &CallError{Code: resp.StatusCode, Msg: resp.Status}
	}
	return resp, nil
}

// ready liefert eine stehende Verbindung oder sagt, warum es keine gibt.
func (v *Verbund) ready(name string) (*conn, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	c := v.conns[name]
	switch {
	case c == nil:
		return nil, &CallError{Code: http.StatusNotFound, Msg: "Einen Server „" + name + "“ gibt es hier nicht."}
	case c.state == StateUp && c.tr != nil:
		return c, nil
	case c.state == StateUpdate:
		return c, &CallError{Code: http.StatusConflict, Msg: name + " hat eine andere Version von HostDeck als dieser Server. Bring zuerst beide auf dieselbe Version (Seite Server)."}
	default:
		since := ""
		if !c.since.IsZero() {
			since = " seit " + c.since.Local().Format("15:04")
		}
		return nil, &CallError{Code: http.StatusServiceUnavailable, Msg: name + " ist" + since + " nicht erreichbar. Seine Werte zeigt der Leitstand, sobald er wieder antwortet."}
	}
}

// Has sagt, ob es einen Server dieses Namens gibt.
func (v *Verbund) Has(name string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.conns[name] != nil
}

// Forward reicht einen Auftrag aus dem Browser an einen Nebenserver weiter.
// Sitzung und Bestätigung hat der Dienst hier schon geprüft; from ist die
// Adresse des Besuchers fürs Protokoll drüben.
func (v *Verbund) Forward(w http.ResponseWriter, r *http.Request, name, from string) {
	if ok, why := Forwardable(r.URL.Path); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": why})
		return
	}
	c, err := v.ready(name)
	if err != nil && !(c != nil && r.Method == http.MethodPost && r.URL.Path == "/api/update") {
		var ce *CallError
		code := http.StatusServiceUnavailable
		if errors.As(err, &ce) {
			code = ce.Code
		}
		writeJSON(w, code, map[string]any{"error": err.Error(), "server": name, "server_weg": code == http.StatusServiceUnavailable})
		return
	}
	v.mu.Lock()
	tr := c.tr
	v.mu.Unlock()
	if tr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": name + " ist gerade nicht verbunden.", "server": name, "server_weg": true})
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "http", Host: name})
			p.Out.Host = name
			q := p.Out.URL.Query()
			q.Del("server")
			p.Out.URL.RawQuery = q.Encode()
			for _, h := range []string{web.SessionHeader, web.GateHeader, web.AddrHeader, HeaderLeitstand, HeaderFrom, HeaderCode, "Cookie", "Authorization"} {
				p.Out.Header.Del(h)
			}
			p.Out.Header.Set(HeaderProtocol, strconv.Itoa(Protocol))
			if from != "" {
				p.Out.Header.Set(HeaderFrom, from)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			cleanForwarded(resp.Header)
			resp.Header.Set(HeaderServer, name)
			return nil
		},
		Transport:     tr,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Keine Antwort von " + name + " (" + plainErr(err) + ").", "server": name, "server_weg": true})
		},
	}
	proxy.ServeHTTP(w, r)
}

// forwardKeep sind die Kopfzeilen, die eine weitergereichte Antwort
// behalten darf. Alles andere (Set-Cookie, Location, Refresh, eigene
// Sicherheitsregeln …) fällt weg: Ein übernommener Nebenserver soll im
// Browser des Leitstands nichts setzen und nichts ausführen können.
var forwardKeep = []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition", "Content-Range",
	"Accept-Ranges", "Etag", "Last-Modified", "Cache-Control", "Retry-After"}

// forwardInline: Inhaltsarten, die die Website als Daten liest.
// forwardFiles: Inhaltsarten, die als Datei herunterkommen. Alles andere
// wird application/octet-stream.
var (
	forwardInline = []string{"application/json", "application/x-ndjson", "text/event-stream"}
	forwardFiles  = []string{"application/octet-stream", "application/zip", "application/x-tar", "application/gzip", "text/plain"}
)

// cleanForwarded beschränkt die Antwort eines Nebenservers auf Daten und
// Dateien: keine Seite, kein Skript und kein Cookie auf dem Ursprung des
// Leitstands, auch wenn der Nebenserver übernommen ist.
func cleanForwarded(h http.Header) {
	for k := range h {
		if !slices.Contains(forwardKeep, k) {
			delete(h, k)
		}
	}
	mt, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		mt = ""
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	if slices.Contains(forwardInline, mt) {
		h.Set("Content-Type", mt)
		h.Del("Content-Disposition")
		return
	}
	if !slices.Contains(forwardFiles, mt) {
		mt = "application/octet-stream"
	}
	h.Set("Content-Type", mt)
	disp := "attachment"
	if d, p, err := mime.ParseMediaType(h.Get("Content-Disposition")); err == nil && d == "attachment" {
		if f := filepath.Base(p["filename"]); p["filename"] != "" && f != "." && f != "/" {
			if v := mime.FormatMediaType("attachment", map[string]string{"filename": f}); v != "" {
				disp = v
			}
		}
	}
	h.Set("Content-Disposition", disp)
}

// noHalfClose: Schließen der Verbindung schickt kein EOF (CloseWrite),
// s.Close schließt den Kanal ganz. In x/crypto/ssh läuft CloseWrite ohne
// Sperre und wettläuft mit einem Write, den der HTTP-Transport gerade
// schreibt; Close des Kanals ist dagegen gesperrt.
type noHalfClose struct{ io.Writer }

func (noHalfClose) Close() error { return nil }

// List liefert den Stand aller Server, nach Namen.
func (v *Verbund) List() []Status {
	list, _ := v.Store.Servers()
	v.mu.Lock()
	out := make([]Status, 0, len(list))
	for _, s := range list {
		st := Status{Server: s, State: StateConnecting}
		if c := v.conns[s.Name]; c != nil {
			st.State, st.Error = c.state, c.err
			if !c.since.IsZero() {
				t := c.since
				st.Since = &t
			}
			if c.hello != nil {
				h := *c.hello
				st.Hello = &h
			}
			st.Latency = int(c.latency / time.Millisecond)
		}
		out = append(out, st)
	}
	v.mu.Unlock()
	for i := range out {
		out[i].Stand, out[i].At = v.loadStand(out[i].Name)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get liefert den Stand eines Servers.
func (v *Verbund) Get(name string) (Status, bool) {
	for _, s := range v.List() {
		if s.Name == name {
			return s, true
		}
	}
	return Status{}, false
}

// Upload schickt eine Update-Datei an einen Server (auch bei anderer
// Protokollversion).
func (v *Verbund) Upload(ctx context.Context, name string, body io.Reader, size int64) (json.RawMessage, error) {
	v.mu.Lock()
	c := v.conns[name]
	var tr *http.Transport
	if c != nil {
		tr = c.tr
	}
	v.mu.Unlock()
	if tr == nil {
		_, err := v.ready(name)
		if err == nil {
			err = errors.New(name + " ist gerade nicht verbunden")
		}
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+name+"/api/update", body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	req.Header.Set(HeaderProtocol, strconv.Itoa(Protocol))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, &CallError{Code: resp.StatusCode, Msg: e.Error}
		}
		return nil, &CallError{Code: resp.StatusCode, Msg: resp.Status}
	}
	return b, nil
}

// Hello fragt einmal mit Einmal-Code (Koppeln mit Befehl): Die Verbindung
// steht nur für diesen Aufruf.
func HelloOnce(ctx context.Context, client *ssh.Client, code string) (Hello, error) {
	tr := Transport(client)
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://neben"+HelloPath, nil)
	req.Header.Set(HeaderProtocol, strconv.Itoa(Protocol))
	if code != "" {
		req.Header.Set(HeaderCode, code)
	}
	var h Hello
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return h, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return h, fmt.Errorf("Antwort %s", resp.Status)
	}
	return h, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&h)
}
