package verbund

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Die Website hängt die Server-Wahl nur an Aufträge, die weitergehen
// dürfen. Ihre Liste muss dieselbe sein wie hier, sonst ginge ein Auftrag
// an den falschen Server oder bekäme einen Fehler.
func TestLocalOnlyWieInDerWebsite(t *testing.T) {
	b, err := os.ReadFile("../web/static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "const LOCAL_ONLY = [")
	if i < 0 {
		t.Fatal("LOCAL_ONLY fehlt in app.js")
	}
	j := strings.Index(src[i:], "];")
	var js []string
	for _, m := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(src[i:i+j], -1) {
		js = append(js, m[1])
	}
	if !slices.Equal(js, LocalOnly()) {
		t.Errorf("app.js: %q\nverbund: %q", js, LocalOnly())
	}
}
