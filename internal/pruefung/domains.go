package pruefung

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/officialtaxz2/hostdeck/internal/caddy"
	"github.com/officialtaxz2/hostdeck/internal/dnscheck"
	"github.com/officialtaxz2/hostdeck/internal/dockerapi"
	"github.com/officialtaxz2/hostdeck/internal/domains"
	"github.com/officialtaxz2/hostdeck/internal/hinweise"
)

const noCaddy = "hier läuft kein Caddy als Dienst"

// envNote: {$NAME} im Caddyfile. Den Wert kennt nur der Caddy-Dienst; ohne
// ihn sähe das Caddyfile für HostDeck anders aus, als Caddy es liest.
const envNote = "das Caddyfile setzt Variablen der Umgebung ein ({$…}), die nur der Caddy-Dienst kennt"

func (s *Service) caddyHere(ctx context.Context) (c *caddy.Caddy, env bool, skip string, err error) {
	if s.Caddy == nil {
		return nil, false, noCaddy, nil
	}
	c, err = s.Caddy(ctx)
	if errors.Is(err, caddy.ErrNotFound) {
		return nil, false, noCaddy, nil
	}
	if err != nil {
		return nil, false, "", err
	}
	if s.Sites != nil {
		_, env, _ = s.Sites(ctx)
	}
	if b, err := os.ReadFile(c.Config); err == nil && bytes.Contains(b, []byte("{$")) {
		env = true
	}
	return c, env, "", nil
}

// sure glaubt eine Abweichung bei Caddy erst beim zweiten Mal: Dazwischen
// kann ein anderer Lauf gerade die Dateien ändern und Caddy neu laden.
func (s *Service) sure(ctx context.Context, bad func() (bool, error)) (bool, error) {
	wait := s.Settle
	if wait == 0 {
		wait = 3 * time.Second
	}
	for range 40 {
		if s.busy() == "" {
			first, err := bad()
			if err != nil || !first {
				return false, err
			}
			if !sleep(ctx, wait) {
				return false, ctx.Err()
			}
			if s.busy() == "" {
				return bad()
			}
		}
		if !sleep(ctx, wait) {
			return false, ctx.Err()
		}
	}
	return false, errors.New("am Server arbeitet gerade etwas anderes")
}

func (s *Service) checkCaddyfile(ctx context.Context) ([]Finding, string, error) {
	c, env, skip, err := s.caddyHere(ctx)
	if c == nil {
		return nil, skip, err
	}
	why := ""
	bad, err := s.sure(ctx, func() (bool, error) {
		_, err := c.Adapt(ctx, c.Config)
		if err != nil {
			why = strings.TrimPrefix(err.Error(), "caddy adapt: ")
		}
		return err != nil, ctx.Err()
	})
	if err != nil || !bad {
		return nil, "", err
	}
	if env {
		return nil, envNote, nil
	}
	return []Finding{{
		Key: RuleCaddyfile, Level: hinweise.Err, Subject: c.Config,
		Title: "Das Caddyfile hat einen Fehler",
		Text:  "Noch läuft Caddy mit dem alten Stand. Nach dem nächsten Neustart des Servers startet es so nicht, und alle Domains sind weg. Caddy meldet: " + clip(why, 300),
		Steps: []Step{
			{Text: "Die genannte Stelle berichtigen", Cmd: "sudo nano " + quote(c.Config)},
			{Text: "Nachsehen, ob Caddy die Datei jetzt versteht", Cmd: "sudo caddy adapt --config " + quote(c.Config) + " > /dev/null"},
		},
	}}, "", nil
}

func (s *Service) checkLoaded(ctx context.Context) ([]Finding, string, error) {
	c, env, skip, err := s.caddyHere(ctx)
	if c == nil {
		return nil, skip, err
	}
	if _, err := c.Adapt(ctx, c.Config); err != nil {
		return nil, "das Caddyfile ist nicht lesbar", ctx.Err()
	}
	var d *caddy.Drift
	bad, err := s.sure(ctx, func() (bool, error) {
		var err error
		d, err = c.Drift(ctx)
		return err == nil && !d.Same, err
	})
	if errors.Is(err, caddy.ErrNoAdmin) {
		return nil, caddy.ErrNoAdmin.Error(), nil
	}
	if err != nil || !bad {
		return nil, "", err
	}
	if env {
		return nil, envNote, nil
	}
	return []Finding{{
		Key: RuleLoaded, Subject: "Caddy",
		Title: "Caddy läuft mit einem alten Stand",
		Text:  "Das Caddyfile wurde geändert, aber nie geladen. " + driftText(d) + " Spätestens beim nächsten Neustart gilt die Datei.",
		Fix:   "Neu laden …",
	}}, "", nil
}

func driftText(d *caddy.Drift) string {
	var parts []string
	if len(d.Added) > 0 {
		parts = append(parts, "Neu dazu kämen: "+list(d.Added, 6)+".")
	}
	if len(d.Gone) > 0 {
		parts = append(parts, "Wegfallen würden: "+list(d.Gone, 6)+".")
	}
	if len(parts) == 0 {
		return "Die Domains bleiben gleich, nur Einstellungen sind anders."
	}
	return strings.Join(parts, " ")
}

// ---------- DNS ----------

// localNames enden auf etwas, das es im öffentlichen DNS nicht gibt.
var localNames = []string{".local", ".localhost", ".internal", ".intern", ".lan", ".home", ".corp", ".home.arpa", ".invalid", ".example", ".onion"}

func publicName(h string) bool {
	h = strings.ToLower(h)
	if !strings.Contains(h, ".") || strings.ContainsAny(h, "*{:") || net.ParseIP(h) != nil {
		return false
	}
	return !slices.ContainsFunc(localNames, func(s string) bool { return strings.HasSuffix(h, s) })
}

// cloudflare sind die Adressen von Cloudflare (cloudflare.com/ips, Stand
// 30.12.2026). Eine Domain mit eingeschaltetem Proxy zeigt dorthin; ob
// dahinter dieser Server steht, sieht man von außen nicht.
var cloudflare = prefixes(
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32")

// notPublic: Adressbereiche ohne Weg aus dem Internet, die net.IP.IsPrivate
// nicht kennt (NAT beim Anbieter).
var notPublic = prefixes("100.64.0.0/10")

// private: Adressen, die aus dem Internet nicht erreichbar sind.
func private(ip net.IP) bool {
	return ip.IsPrivate() || !ip.IsGlobalUnicast() || inAny(notPublic, ip)
}

// onPurpose: Vor der Domain steht Cloudflare, oder sie zeigt absichtlich nur
// ins eigene Netz (VPN). Über die Adresse dieses Servers sagt sie nichts.
func onPurpose(a dnscheck.Answer) bool {
	return slices.ContainsFunc(a.Records, func(r dnscheck.Record) bool { return inAny(cloudflare, r.IP) || private(r.IP) })
}

func prefixes(ss ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func inAny(ps []netip.Prefix, ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && slices.ContainsFunc(ps, func(p netip.Prefix) bool { return p.Contains(a.Unmap()) })
}

func ipsOf(a dnscheck.Answer, typ string) []string {
	var out []string
	for _, r := range a.Records {
		if r.Type == typ {
			out = append(out, r.IP.String())
		}
	}
	return out
}

func (s *Service) checkDNS(ctx context.Context) ([]Finding, string, error) {
	if s.Lookup == nil || s.Sites == nil {
		return nil, noCaddy, nil
	}
	if s.away() {
		return nil, "die Domains dieses Servers zeigen absichtlich woanders hin", nil
	}
	sites, _, err := s.Sites(ctx)
	if errors.Is(err, caddy.ErrNotFound) {
		return nil, noCaddy, nil
	}
	if err != nil {
		return nil, "", err
	}
	var hosts []string
	for _, st := range sites {
		if st.Kind == domains.KindOff || st.Elsewhere {
			continue
		}
		for _, h := range st.Hosts {
			if publicName(h) && !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	if len(hosts) == 0 {
		return nil, "keine öffentliche Domain in Caddy", nil
	}
	ans := make([]dnscheck.Answer, len(hosts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, h := range hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			ans[i] = s.Lookup(lctx, h)
		}()
	}
	wg.Wait()

	mine4, mine6 := s.addresses(ans)
	var out []Finding
	unsure := 0
	for i, h := range hosts {
		a := ans[i]
		if len(a.Records) == 0 {
			if !a.Missing {
				unsure++
				continue
			}
			out = append(out, dnsFinding(h, h+" hat keinen DNS-Eintrag",
				"Unter der Domain erreicht niemand diesen Server, und Caddy kann ihr Zertifikat nicht erneuern.", mine4))
			continue
		}
		v4, v6 := ipsOf(a, "A"), ipsOf(a, "AAAA")
		if onPurpose(a) {
			continue
		}
		bad4 := len(v4) > 0 && len(mine4) > 0 && !overlap(v4, mine4)
		// Ohne eigene IPv6-Adresse kann ein AAAA-Eintrag nie hierher zeigen.
		bad6 := len(v6) > 0 && !overlap(v6, mine6)
		switch {
		case bad4:
			out = append(out, dnsFinding(h, h+" zeigt nicht auf diesen Server",
				"Im DNS steht "+strings.Join(v4, ", ")+", dieser Server hat "+strings.Join(mine4, ", ")+". Besucher landen woanders, und Caddy kann das Zertifikat nicht erneuern.", mine4))
		case bad6 && (len(v4) == 0 || len(mine4) > 0):
			here := "hat keine öffentliche IPv6-Adresse"
			if len(mine6) > 0 {
				here = "hat " + strings.Join(mine6, ", ")
			}
			f := dnsFinding(h, h+" zeigt mit IPv6 woanders hin",
				"Der AAAA-Eintrag ist "+strings.Join(v6, ", ")+", dieser Server "+here+". Wer mit IPv6 surft, landet woanders, und das Zertifikat kann daran scheitern.", nil)
			f.Steps = []Step{{Text: "Beim Domain-Anbieter den AAAA-Eintrag von " + h + " löschen oder auf diesen Server ändern."}}
			out = append(out, f)
		}
	}
	if unsure == len(hosts) {
		return nil, "", errors.New("das DNS antwortet nicht")
	}
	skip := ""
	if len(mine4) == 0 {
		skip = "nur zum Teil: HostDeck kennt die öffentliche Adresse dieses Servers nicht (NAT)"
	}
	return out, skip, nil
}

func dnsFinding(h, title, text string, mine []string) Finding {
	set := "Beim Domain-Anbieter den A-Eintrag von " + h + " auf diesen Server stellen."
	if len(mine) > 0 {
		set = "Beim Domain-Anbieter den A-Eintrag von " + h + " auf " + mine[0] + " stellen."
	}
	return Finding{Key: RuleDNS + ":" + h, Subject: h, Title: title, Text: text,
		Steps: []Step{{Text: set}, {Text: "Brauchst du die Domain hier nicht mehr: unter Domains abschalten."}},
		Link:  "#/domains", Go: "Zu den Domains"}
}

// addresses sind die öffentlichen Adressen dieses Servers. Hinter NAT kennt
// er seine IPv4 nicht; dann gilt die, auf die mehr als die Hälfte seiner
// Domains zeigt (mindestens zwei).
func (s *Service) addresses(ans []dnscheck.Answer) (v4, v6 []string) {
	if s.Local != nil {
		for _, ip := range s.Local() {
			if private(ip) {
				continue
			}
			if ip.To4() != nil {
				v4 = append(v4, ip.String())
			} else {
				v6 = append(v6, ip.String())
			}
		}
	}
	if len(v4) > 0 {
		return v4, v6
	}
	votes, voters := map[string]int{}, 0
	for _, a := range ans {
		ips := ipsOf(a, "A")
		if len(ips) == 0 || onPurpose(a) {
			continue
		}
		voters++
		for _, ip := range ips {
			votes[ip]++
		}
	}
	for ip, n := range votes {
		if n >= 2 && 2*n > voters {
			v4 = append(v4, ip)
		}
	}
	slices.Sort(v4)
	return v4, v6
}

func overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

// ---------- Ziele ----------

func (s *Service) checkTargets(ctx context.Context) ([]Finding, string, error) {
	if s.Sites == nil || s.Docker == nil {
		return nil, noCaddy, nil
	}
	sites, _, err := s.Sites(ctx)
	if errors.Is(err, caddy.ErrNotFound) {
		return nil, noCaddy, nil
	}
	if err != nil {
		return nil, "", err
	}
	list, err := s.Docker.List(ctx)
	if err != nil {
		return nil, "", err
	}
	var out []Finding
	for _, st := range sites {
		if st.Kind == domains.KindOff || len(st.Hosts) == 0 {
			continue
		}
		for _, up := range st.Upstreams {
			ip, port := splitTarget(up)
			if ip == "" {
				continue
			}
			for _, c := range list {
				loose := false
				for _, n := range c.NetworkSettings.Networks {
					loose = loose || n.IPAddress == ip && (n.IPAMConfig == nil || n.IPAMConfig.IPv4Address != ip)
				}
				if !loose {
					continue
				}
				h := st.Hosts[0]
				f := Finding{Key: RuleTarget + ":" + h, Subject: h, Title: h + " führt zu einer wechselnden Adresse",
					Text: "Caddy schickt sie an " + up + ". Das ist die interne Adresse des Containers " + c.Name() + ", und die vergibt Docker bei jedem Neuanlegen neu. Dann zeigt die Domain ins Leere oder auf einen anderen Container.",
					Link: "#/domains", Go: "Zu den Domains"}
				if pub := published(c.Ports, port); pub != "" {
					f.Steps = []Step{{Text: "Unter Domains das Ziel von " + h + " auf 127.0.0.1:" + pub + " ändern. Den Port veröffentlicht der Container schon."}}
				} else {
					f.Steps = []Step{
						{Text: "In der Compose-Datei beim Dienst einen Port auf dem Server veröffentlichen, etwa so, und das Projekt neu starten.", Cmd: "ports: [\"127.0.0.1:" + port + ":" + port + "\"]"},
						{Text: "Danach unter Domains das Ziel von " + h + " auf diesen Port ändern."},
					}
				}
				if !slices.ContainsFunc(out, func(x Finding) bool { return x.Key == f.Key }) {
					out = append(out, f)
				}
			}
		}
	}
	return out, "", nil
}

// published ist der Port auf dem Server, unter dem der Port port des
// Containers erreichbar ist; leer: keiner.
func published(ports []dockerapi.ContainerPort, port string) string {
	for _, p := range ports {
		if p.Type == "tcp" && p.PublicPort > 0 && strconv.Itoa(p.PrivatePort) == port {
			return strconv.Itoa(p.PublicPort)
		}
	}
	return ""
}

// splitTarget liest IPv4 und Port aus einem Ziel von reverse_proxy.
func splitTarget(up string) (ip, port string) {
	up = strings.TrimPrefix(up, "http://")
	if u, ok := strings.CutPrefix(up, "https://"); ok {
		up = u
		if !strings.Contains(up, ":") {
			up += ":443"
		}
	}
	h, p, err := net.SplitHostPort(up)
	if err != nil {
		h, p = up, "80"
	}
	if x := net.ParseIP(h); x == nil || x.To4() == nil || x.IsLoopback() {
		return "", ""
	}
	return h, p
}

func quote(p string) string { return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'" }
