package verschieben

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func obj(body string) Frame {
	s := sha256.Sum256([]byte(body))
	return Frame{Kind: KindData, Name: hex.EncodeToString(s[:]), Body: []byte(body)}
}

func TestRahmenHinUndZurueck(t *testing.T) {
	var buf bytes.Buffer
	in := []Frame{{Kind: KindLine, Body: []byte("hallo")}, obj("daten"), {Kind: KindEnd, Body: []byte(`{}`)}}
	for _, f := range in {
		if err := WriteFrame(&buf, f); err != nil {
			t.Fatal(err)
		}
	}
	r := NewReader(&buf)
	for _, want := range in {
		f, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if f.Kind != want.Kind || f.Name != want.Name || !bytes.Equal(f.Body, want.Body) {
			t.Fatalf("%+v, erwartet %+v", f, want)
		}
	}
	if _, err := r.Next(); err == nil {
		t.Fatal("nach dem Ende noch ein Rahmen")
	}
}

func TestRahmenMitFalscherPruefsumme(t *testing.T) {
	f := obj("daten")
	f.Body = []byte("anders")
	if err := WriteFrame(io.Discard, f); err == nil {
		t.Fatal("falsche Prüfsumme geschrieben")
	}
	var buf bytes.Buffer
	buf.WriteString("HDV1 data " + obj("x").Name + " 6\nanders")
	if _, err := NewReader(&buf).Next(); err == nil {
		t.Fatal("falsche Prüfsumme gelesen")
	}
}

func TestAbgeschnittenerStrom(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, obj("daten"))
	cut := buf.Bytes()[:buf.Len()-2]
	if _, err := Ingest(bytes.NewReader(cut), t.TempDir(), nil); err == nil {
		t.Fatal("abgeschnittener Strom ohne Fehler")
	}
	// Ohne Ende-Rahmen ist der Strom nicht fertig.
	buf.Reset()
	_ = WriteFrame(&buf, obj("daten"))
	if _, err := Ingest(&buf, t.TempDir(), nil); err == nil {
		t.Fatal("Strom ohne Ende angenommen")
	}
}

func TestFehlerDerQuelle(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, Frame{Kind: KindFail, Body: []byte("Platte voll")})
	_, err := Ingest(&buf, t.TempDir(), nil)
	var fe *FailError
	if !errors.As(err, &fe) || fe.Msg != "Platte voll" {
		t.Fatalf("%v", err)
	}
}

func TestIngestLegtDatenAb(t *testing.T) {
	var buf bytes.Buffer
	o := obj("daten")
	_ = WriteFrame(&buf, Frame{Kind: KindConfig, Body: []byte("cfg")})
	_ = WriteFrame(&buf, o)
	_ = WriteFrame(&buf, Frame{Kind: KindLine, Body: []byte("zeile")})
	_ = WriteFrame(&buf, Frame{Kind: KindEnd, Body: []byte(`{"lauf":"x"}`)})
	dir := t.TempDir()
	var lines []string
	rec, err := Ingest(&buf, dir, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if rec.Objects != 2 || string(rec.End) != `{"lauf":"x"}` || len(lines) != 1 {
		t.Fatalf("%+v %v", rec, lines)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "data", o.Name[:2], o.Name)); string(b) != "daten" {
		t.Fatalf("Datei: %q", b)
	}
}

func TestRelayVerlangtAnmeldungUndBehaeltKeineDaten(t *testing.T) {
	var buf bytes.Buffer
	sink := NewSink(&buf, nil)
	dir := t.TempDir()
	rl, err := NewRelay(dir, "hd", "geheim", sink)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rl)
	defer srv.Close()
	o := obj("paket")
	post := func(user, pw, path string, body []byte) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(body))
		req.SetBasicAuth(user, pw)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post("hd", "falsch", "/data/"+o.Name, o.Body); c != http.StatusUnauthorized {
		t.Fatalf("falsches Passwort: %d", c)
	}
	if c := post("hd", "geheim", "/data/"+o.Name, o.Body); c != http.StatusOK {
		t.Fatalf("Daten: %d", c)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "data", "*", "*")); len(m) > 0 {
		t.Fatalf("Daten liegen auf der Quelle: %v", m)
	}
	f, err := NewReader(&buf).Next()
	if err != nil || f.Kind != KindData || f.Name != o.Name {
		t.Fatalf("im Strom: %+v %v", f, err)
	}
	// Daten mit falschem Namen lehnt das Relay ab.
	if c := post("hd", "geheim", "/data/"+strings.Repeat("0", 64), o.Body); c < 400 {
		t.Fatalf("falsche Prüfsumme angenommen: %d", c)
	}
}

func TestRouteZaehltUndReichtWeiter(t *testing.T) {
	var src, dst bytes.Buffer
	_ = WriteFrame(&src, Frame{Kind: KindLine, Body: []byte("auf der Quelle")})
	_ = WriteFrame(&src, obj("daten"))
	_ = WriteFrame(&src, Frame{Kind: KindEnd, Body: []byte(`{}`)})
	var lines []string
	var n atomic.Int64
	if err := Route(&src, &dst, func(l string) { lines = append(lines, l) }, &n); err != nil {
		t.Fatal(err)
	}
	if n.Load() == 0 || len(lines) != 1 {
		t.Fatalf("gezählt %d, Zeilen %v", n.Load(), lines)
	}
	rec, err := Ingest(&dst, t.TempDir(), nil)
	if err != nil || rec.Objects != 1 {
		t.Fatalf("%+v %v", rec, err)
	}
}
