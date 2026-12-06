package verbund

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/web"
)

// Gespraech ist „hostdeck gespraech“ auf dem Nebenserver: der feste Befehl
// hinter dem Schlüssel des Hauptservers. Er reicht erlaubte Aufträge an den
// Dienst weiter und setzt dabei den Namen des Hauptservers, damit der
// Dienst ihn als Leitstand erkennt und ins Protokoll schreibt.
type Gespraech struct {
	Socket  string // Unix-Socket des Dienstes
	DataDir string // für die Markierung des Nebenservers
	Version string
	// Base liefert Rechnerart, Rechnername, Rechner-Kennung und System.
	Base func() Hello
	// Dial verbindet mit dem Dienst; nil: Socket.
	Dial func(ctx context.Context) (net.Conn, error)
	// Stale: Das Programm auf der Platte ist nicht mehr dieses (ein Update
	// kam an). Dann antwortet das Gespräch nur noch mit „neu verbinden“ und
	// endet, damit der Hauptserver das neue Programm bekommt.
	Stale func() bool
}

func (g *Gespraech) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	if g.Dial != nil {
		return g.Dial(ctx)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", g.Socket)
}

// Handler bedient das Gespräch.
func (g *Gespraech) Handler() http.Handler {
	tr := &http.Transport{DialContext: g.dial, MaxIdleConns: 2, IdleConnTimeout: time.Minute, DisableCompression: true}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: "hostdeck-dienst"})
			r.Out.Host = "hostdeck-dienst"
		},
		Transport:     tr,
		FlushInterval: -1,
		ErrorLog:      log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Der HostDeck-Dienst auf diesem Server antwortet nicht (" + err.Error() + ").", "dienst_weg": true})
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.Stale != nil && g.Stale() {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "HostDeck wurde auf diesem Server erneuert; bitte neu verbinden.", "neu_verbinden": true})
			return
		}
		n := LoadNeben(g.DataDir)
		if r.URL.Path == HelloPath && r.Method == http.MethodGet {
			g.hello(w, r, n, tr)
			return
		}
		if n == nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Dieser Server ist mit keinem Hauptserver gekoppelt."})
			return
		}
		if !ValidName(n.Haupt) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Die Markierung des Nebenservers ist unlesbar (" + NebenFile + "). Am Server entkoppeln und neu koppeln."})
			return
		}
		if n.Code != "" {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Die Kopplung ist noch nicht mit dem Einmal-Code bestätigt.", "offen": true})
			return
		}
		if !Allowed(r.URL.Path) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Diesen Auftrag nimmt ein Nebenserver nicht an."})
			return
		}
		if p, _ := strconv.Atoi(r.Header.Get(HeaderProtocol)); p != Protocol && !AnyProtocol(r.Method, r.URL.Path) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "Hauptserver und dieser Server haben verschiedene Versionen von HostDeck. Bring zuerst beide auf dieselbe Version.", "protokoll": Protocol, "update_noetig": true})
			return
		}
		// Was der Hauptserver mitschickt, zählt nur so weit, wie es hier
		// gesetzt wird: Name des Hauptservers aus der Markierung, Eingang
		// „Leitstand“, Adresse des Auslösers nur fürs Protokoll.
		from := r.Header.Get(HeaderFrom)
		for _, h := range []string{web.SessionHeader, web.GateHeader, web.AddrHeader, HeaderLeitstand, HeaderFrom, HeaderCode, "Cookie", "Authorization"} {
			r.Header.Del(h)
		}
		r.Header.Set(HeaderLeitstand, n.Haupt)
		r.Header.Set(web.GateHeader, "Leitstand "+n.Haupt)
		addr := "Hauptserver " + n.Haupt
		if from != "" {
			addr += " (" + from + ")"
		}
		r.Header.Set(web.AddrHeader, addr)
		proxy.ServeHTTP(w, r)
	})
}

// hello beantwortet das Hallo und bestätigt beim Koppeln mit Befehl den
// Einmal-Code.
func (g *Gespraech) hello(w http.ResponseWriter, r *http.Request, n *Neben, tr http.RoundTripper) {
	h := Hello{}
	if g.Base != nil {
		h = g.Base()
	}
	h.Protocol, h.Version = Protocol, g.Version
	if n != nil {
		h.Haupt, h.Name = n.Haupt, n.Name
		if n.Code != "" {
			// Der Hauptserver schickt die Prüfsumme des Einmal-Codes, die er
			// seit dem Anlegen des Befehls aufhebt.
			if code := r.Header.Get(HeaderCode); code != "" && subtle.ConstantTimeCompare([]byte(n.Code), []byte(code)) == 1 {
				n.Code = ""
				if err := SaveNeben(g.DataDir, n); err == nil {
					h.CodeOK = true
				}
			}
			h.Pending = n.Code != ""
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://hostdeck-dienst/intern/lauf", nil)
	if resp, err := tr.RoundTrip(req); err == nil {
		h.Dienst = resp.StatusCode < 500
		resp.Body.Close()
	}
	writeJSON(w, http.StatusOK, h)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeConn bedient genau eine Verbindung (die Ein- und Ausgabe einer
// SSH-Sitzung) und endet, wenn die Gegenseite sie schließt.
func ServeConn(ctx context.Context, h http.Handler, c net.Conn) error {
	ln := &oneListener{c: &notifyConn{Conn: c, done: make(chan struct{})}}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 2 * time.Minute, IdleTimeout: 24 * time.Hour, ErrorLog: log.New(io.Discard, "", 0)}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(ln)
	if errors.Is(err, net.ErrClosed) || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

type notifyConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *notifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

type oneListener struct {
	c    *notifyConn
	used bool
	mu   sync.Mutex
}

func (l *oneListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if !l.used {
		l.used = true
		l.mu.Unlock()
		return l.c, nil
	}
	l.mu.Unlock()
	<-l.c.done
	return nil, net.ErrClosed
}

func (l *oneListener) Close() error   { return l.c.Close() }
func (l *oneListener) Addr() net.Addr { return pipeAddr{} }

// PipeConn macht aus einer Ein- und einer Ausgabe eine Verbindung (ohne
// Fristen; die Gegenseite hält sie mit SSH am Leben).
func PipeConn(r io.Reader, w io.WriteCloser, closeR func() error) net.Conn {
	return &pipeConn{r: r, w: w, closeR: closeR}
}

type pipeConn struct {
	r      io.Reader
	w      io.WriteCloser
	closeR func() error
	once   sync.Once
}

func (p *pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeConn) Close() error {
	var err error
	p.once.Do(func() {
		err = p.w.Close()
		if p.closeR != nil {
			if e := p.closeR(); err == nil {
				err = e
			}
		}
	})
	return err
}
func (p *pipeConn) LocalAddr() net.Addr              { return pipeAddr{} }
func (p *pipeConn) RemoteAddr() net.Addr             { return pipeAddr{} }
func (p *pipeConn) SetDeadline(time.Time) error      { return nil }
func (p *pipeConn) SetReadDeadline(time.Time) error  { return nil }
func (p *pipeConn) SetWriteDeadline(time.Time) error { return nil }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "ssh" }
func (pipeAddr) String() string  { return "hauptserver" }
