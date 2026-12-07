package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/anmeldung"
	"github.com/officialtaxz2/hostdeck/internal/befehl"
	"github.com/officialtaxz2/hostdeck/internal/dienst"
	"github.com/officialtaxz2/hostdeck/internal/protokoll"
)

func TestBefehlUnterbefehl(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("nur Linux")
	}
	dir, err := os.MkdirTemp("", "hostdeckb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	ln, err := listenUnix(sock, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	store := &befehl.Store{Dir: filepath.Join(dir, "befehle")}
	d := &dienst.Dienst{RunDir: filepath.Join(dir, "run"), Version: "test", WebUID: os.Getuid(), AdminUID: os.Getuid(),
		Password: &anmeldung.Passwort{File: filepath.Join(dir, "anmeldung.json")},
		Journal:  &protokoll.Log{File: filepath.Join(dir, "protokoll.jsonl")},
		Befehle:  store}
	wg.Add(1)
	go func() { defer wg.Done(); _ = d.Serve(ctx, ln) }()

	run := func(root bool, args ...string) (int, string, string) {
		var so, se bytes.Buffer
		code := befehlRun(ctx, append(args, "--dienst", sock), &so, &se, root)
		return code, so.String(), se.String()
	}
	// Projekt vorn, Optionen danach, & und Leerzeichen im Befehl.
	if code, so, se := run(true, "neko", "--setzen", "git pull && bash setup.sh --no-cache", "--zeitlimit", "90m"); code != 0 || !strings.Contains(so, "Eigener Befehl für neko gesetzt") || !strings.Contains(so, "1 h 30 min") {
		t.Fatalf("setzen: %d %s %s", code, so, se)
	}
	f, _, err := store.Get("neko")
	if err != nil || f.Aktualisieren.Befehl != "git pull && bash setup.sh --no-cache" {
		t.Fatalf("Datei: %+v %v", f, err)
	}
	if code, so, _ := run(true, "neko"); code != 0 || !strings.Contains(so, "Befehl:    git pull && bash setup.sh --no-cache") || !strings.Contains(so, "am Server gesetzt am") {
		t.Errorf("zeigen: %d %s", code, so)
	}
	if code, so, _ := run(true); code != 0 || !strings.Contains(so, "neko: eigener Befehl") {
		t.Errorf("alle: %d %s", code, so)
	}
	// --ohne-git landet in der Datei und in der Anzeige, nur mit --setzen.
	if code, so, se := run(true, "neko", "--setzen", "bash setup.sh", "--ohne-git"); code != 0 || !strings.Contains(so, "Ohne Git:  erlaubt") {
		t.Fatalf("ohne Git: %d %s %s", code, so, se)
	}
	if f, _, _ := store.Get("neko"); f == nil || !f.Aktualisieren.OhneGit {
		t.Errorf("Datei ohne Git: %+v", f)
	}
	if code, _, se := run(true, "neko", "--ohne-git"); code != 2 || !strings.Contains(se, "--ohne-git") {
		t.Errorf("--ohne-git allein: %d %s", code, se)
	}
	if code, _, se := run(true, "neko", "--setzen", "x", "--zeitlimit", "9h"); code != 1 || !strings.Contains(se, "Fehler") {
		t.Errorf("zu langes Zeitlimit: %d %s", code, se)
	}
	if code, _, se := run(false, "neko", "--entfernen"); code != 2 || !strings.Contains(se, "sudo hostdeck befehl") {
		t.Errorf("ohne root: %d %s", code, se)
	}
	if code, _, se := run(true, "neko", "--setzen", "x", "--entfernen"); code != 2 || se == "" {
		t.Errorf("beides: %d %s", code, se)
	}
	if code, _, _ := run(true, "../x"); code != 2 {
		t.Errorf("Unsinn als Projekt: %d", code)
	}
	if code, so, _ := run(true, "neko", "--entfernen"); code != 0 || !strings.Contains(so, "entfernt") {
		t.Errorf("entfernen: %d %s", code, so)
	}
	if code, so, _ := run(true, "neko"); code != 0 || !strings.Contains(so, "keinen eigenen Befehl") {
		t.Errorf("nach dem Entfernen: %d %s", code, so)
	}
}
