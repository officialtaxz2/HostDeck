#!/usr/bin/env bash
# Macht neu oder dritt zu einem Server, wie ihn manche Anbieter ausliefern:
# kein Passwort für root, dafür der Benutzer debian mit sudo. Mehrfach
# aufrufbar. Koppeln danach mit BENUTZER=debian labor/browser/koppeln.js.
#   labor/ohne-root.sh <neu|dritt> [passwort|frei]
# passwort: sudo verlangt das Passwort (Standard); frei: sudo ohne Passwort,
# wie in den Cloud-Images von Debian.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
LAUF=$HERE/lauf
n=$1 art=${2:-passwort}
c=hostdecklab-$n
[[ -f "$LAUF/debian-$n" ]] || openssl rand -base64 18 | tr -d '/+=' > "$LAUF/debian-$n"
docker exec "$c" bash -c '
set -e
command -v sudo >/dev/null || { apt-get update -qq; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq sudo >/dev/null; }
id debian >/dev/null 2>&1 || useradd -m -s /bin/bash -G sudo debian
rm -f /etc/sudoers.d/90-cloud-init-users
if [[ "$1" == frei ]]; then
  echo "debian ALL=(ALL) NOPASSWD:ALL" > /etc/sudoers.d/90-cloud-init-users
  chmod 440 /etc/sudoers.d/90-cloud-init-users
fi
passwd -l root >/dev/null
sed -i "s/^PermitRootLogin.*/PermitRootLogin prohibit-password/" /etc/ssh/sshd_config
systemctl reload ssh
' _ "$art"
docker exec -i "$c" chpasswd <<<"debian:$(cat "$LAUF/debian-$n")"
echo "$n: Benutzer debian (sudo: $art), Passwort in labor/lauf/debian-$n; root nur mit Schlüssel"
