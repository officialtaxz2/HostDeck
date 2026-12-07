package domains

import (
	"os"
	"testing"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
)

// Das Caddyfile aus dem Paket von Caddy (Paketquelle von Caddy, 2.10) gilt
// als unberührt; jede eigene Zeile nicht.
func TestPackageDefault(t *testing.T) {
	b, err := os.ReadFile("testdata/Caddyfile.paket")
	if err != nil {
		t.Fatal(err)
	}
	if !PackageDefault(b) {
		t.Fatal("Caddyfile aus dem Paket nicht erkannt")
	}
	for name, s := range map[string]string{
		"eigene Domain":  "shop.example.org {\n\troot * /usr/share/caddy\n\tfile_server\n}\n",
		"Proxy":          ":80 {\n\troot * /usr/share/caddy\n\tfile_server\n\treverse_proxy localhost:8080\n}\n",
		"globaler Block": "{\n\temail a@example.org\n}\n:80 {\n\troot * /usr/share/caddy\n\tfile_server\n}\n",
		"anderer Ordner": ":80 {\n\troot * /var/www\n\tfile_server\n}\n",
		"leer":           "",
		"schon geordnet": Skeleton,
	} {
		if PackageDefault([]byte(s)) {
			t.Errorf("%s: als Paket-Caddyfile erkannt", name)
		}
	}
}

// Das Skeleton ist geordnet: nur der Import von sites/*.caddy.
func TestSkeletonGeordnet(t *testing.T) {
	segs, err := caddy.Segments([]byte(Skeleton))
	if err != nil {
		t.Fatal(err)
	}
	if !ordered(&layout{segs: segs}) {
		t.Fatalf("Skeleton nicht geordnet: %+v", segs)
	}
}
