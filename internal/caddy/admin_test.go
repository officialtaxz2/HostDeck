package caddy

import "testing"

func TestAdminAddr(t *testing.T) {
	for _, c := range []struct{ config, network, addr string }{
		{`{}`, "tcp", "localhost:2019"},
		{`{"admin":{"listen":":2020"}}`, "tcp", "localhost:2020"},
		{`{"admin":{"listen":"tcp/127.0.0.1:2019"}}`, "tcp", "127.0.0.1:2019"},
		{`{"admin":{"listen":"unix//run/caddy/admin.sock|0200"}}`, "unix", "/run/caddy/admin.sock"},
	} {
		network, addr, err := adminAddr([]byte(c.config))
		if err != nil || network != c.network || addr != c.addr {
			t.Errorf("%s: %q %q %v", c.config, network, addr, err)
		}
	}
	if _, _, err := adminAddr([]byte(`{"admin":{"disabled":true}}`)); err != ErrNoAdmin {
		t.Errorf("abgeschaltet: %v", err)
	}
	if _, _, err := adminAddr([]byte(`kaputt`)); err == nil {
		t.Error("kaputte Konfiguration ohne Fehler")
	}
}
