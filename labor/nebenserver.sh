#!/usr/bin/env bash
# Macht neu oder dritt bereit, als Nebenserver Projekte aufzunehmen: Docker,
# Caddy (geordnet: eine Datei je Domain unter /etc/caddy/sites, Zertifikate
# von der Labor-Zertifikatsstelle) und HostDeck. Koppeln danach im Leitstand
# von alt oder mit labor/browser/koppeln.js. Mehrfach aufrufbar.
#   labor/nebenserver.sh <neu|dritt> [hostdeck-datei]
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
n=$1 bin=${2:-$HERE/lauf/hostdeck}
c=hostdecklab-$n
docker exec "$c" bash -c '
set -e
export DEBIAN_FRONTEND=noninteractive
# Caddy aus der Paketquelle von Caddy (wie auf alt und wie HostDeck es beim
# Umzug einrichtet); Debian selbst hat eine ältere Fassung.
if [[ ! -f /etc/apt/sources.list.d/caddy-stable.list ]]; then
  apt-get update -qq && apt-get install -y -qq curl gpg >/dev/null
  curl -fsSL https://dl.cloudsmith.io/public/caddy/stable/gpg.key | gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  echo "deb [signed-by=/usr/share/keyrings/caddy-stable-archive-keyring.gpg] https://dl.cloudsmith.io/public/caddy/stable/deb/debian any-version main" > /etc/apt/sources.list.d/caddy-stable.list
fi
if ! command -v docker >/dev/null || ! dpkg --compare-versions "$(dpkg-query -W -f="\${Version}" caddy 2>/dev/null || echo 0)" ge 2.8; then
  apt-get update -qq
  apt-get install -y -qq docker.io docker-compose caddy >/dev/null
fi
mkdir -p /etc/caddy/sites
if ! grep -q "import sites/\*.caddy" /etc/caddy/Caddyfile 2>/dev/null; then
  cat > /etc/caddy/Caddyfile <<CF
{
	acme_ca https://pebble:14000/dir
	email labor@beispiel.test
}

import sites/*.caddy
CF
fi
systemctl enable --now docker caddy >/dev/null 2>&1
systemctl reload caddy || systemctl restart caddy
echo "$(hostname): Docker $(docker --version | cut -d" " -f3 | tr -d ,) Caddy $(caddy version | cut -d" " -f1)"
'
"$HERE/hostdeck-einspielen.sh" "$n" "$bin"
