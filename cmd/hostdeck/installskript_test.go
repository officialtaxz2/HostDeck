package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/officialtaxz2/hostdeck/internal/neueversion"
	"github.com/officialtaxz2/hostdeck/internal/update"
	"github.com/officialtaxz2/hostdeck/internal/verbund"
)

// Das Installationsskript prüft Releases mit demselben Schlüssel und lädt
// aus demselben Repository wie das Programm selbst.
func TestInstallskriptPasstZumProgramm(t *testing.T) {
	b, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	repo := regexp.MustCompile(`(?m)^\s*local REPO="([^"]+)"`).FindStringSubmatch(s)
	if repo == nil || repo[1] != neueversion.Repo {
		t.Errorf("REPO im Skript %v, im Programm %s", repo, neueversion.Repo)
	}
	pub, err := update.ParsePublicKey(update.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	signers := regexp.MustCompile(`(?m)^\s*local SIGNERS='([^']+)'`).FindStringSubmatch(s)
	if signers == nil || signers[1] != update.AllowedSigners(pub) {
		t.Errorf("SIGNERS im Skript %v,\nerwartet %s", signers, update.AllowedSigners(pub))
	}
	for _, want := range []string{update.SigNamespace, "-I " + update.SignerName} {
		if !regexp.MustCompile(regexp.QuoteMeta(want)).MatchString(s) {
			t.Errorf("Skript ohne %q", want)
		}
	}
}

// Der Befehl zum Koppeln aus dem Leitstand passt zum Installationsskript:
// Das Skript nimmt alle Angaben an, die der Leitstand hineinschreibt, und
// weist kaputte ab, bevor es etwas lädt.
func TestInstallskriptKoppelnMitBefehl(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("ohne bash")
	}
	signer, _ := (&verbund.Store{Dir: t.TempDir()}).Signer()
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	line := pairCommandLine("haupt", "power", key, "ABCD-EF01-2345", "https://hostdeck.example.de")
	if !strings.Contains(line, "github.com/"+neueversion.Repo+"/releases/download/v") {
		t.Fatalf("Befehl lädt nicht aus dem Repository: %s", line)
	}
	_, args, ok := strings.Cut(line, "| sudo bash -s -- ")
	if !ok {
		t.Fatalf("Befehl: %s", line)
	}
	run := func(args string) string {
		cmd := exec.Command("bash", "-c", "bash ../../install.sh "+args)
		// Nichts laden: Eine Basis, die es nicht gibt.
		cmd.Env = append(os.Environ(), "HOSTDECK_BASIS=http://127.0.0.1:9")
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := run(args); strings.Contains(out, "ungültig") || strings.Contains(out, "Unbekannte Angabe") || strings.Contains(out, "fehlt der Wert") {
		t.Fatalf("gültiger Befehl abgewiesen:\n%s", out)
	}
	for bad, want := range map[string]string{
		strings.Replace(args, "ABCD-EF01-2345", "ZZZZ-ZZZZ-ZZZZ", 1):           "Einmal-Code ist ungültig",
		strings.Replace(args, "--nebenserver power", "--nebenserver Power", 1): "Name",
		strings.Replace(args, "'"+key+"'", "'ssh-rsa AAAA'", 1):                "Schlüssel des Hauptservers ist ungültig",
		"--nebenserver power --code ABCD-EF01-2345":                            "gehören --nebenserver",
	} {
		if out := run(bad); !strings.Contains(out, want) {
			t.Errorf("%s:\n%s", bad, out)
		}
	}
}
