#!/usr/bin/env bash
# AIO CPU-Messung: PassMark PerformanceTest + Geekbench 7 + Sysbench (1 Thread / alle vCPUs) + mpstat.
# Zusaetzlich: vmstat 1 30 waehrend der Multi-Core-Last, ZIP mit Supportdaten.
# Standard: 120 Sekunden pro Sysbench-Test, 5 Sekunden Vor-/Nachlauf.
# Debian/Ubuntu: installiert fehlende Pakete. Geekbench 7.1.0 und PassMark PerformanceTest
# laedt das Skript nur in der jeweils geprueften Fassung (feste SHA-256). Als root startet
# es sie als Benutzer nobody, PassMark zusaetzlich ohne Netz.
# GEEKBENCH=0 laesst Geekbench weg (kein Download, kein Upload).
# PASSMARK=1 nimmt PassMark PerformanceTest dazu (CPU-Test, laedt nichts hoch).
set -Eeuo pipefail
umask 077
export LC_ALL=C

SYSBENCH_SECONDS="${SYSBENCH_SECONDS:-120}"
SYSBENCH_THREADS="${SYSBENCH_THREADS:-}"
SYSBENCH_PRIME="${SYSBENCH_PRIME:-20000}"
BASELINE_SECONDS="${BASELINE_SECONDS:-5}"
AFTER_SECONDS="${AFTER_SECONDS:-5}"
PAUSE_SECONDS="${PAUSE_SECONDS:-10}"
GEEKBENCH="${GEEKBENCH:-1}"
PASSMARK="${PASSMARK:-0}"
# Ablage der Testprogramme. Sie muss fuer nobody erreichbar sein (also nicht unter
# /root oder einem anderen Ordner nur fuer root); HostDeck setzt sie selbst.
if (( EUID == 0 )); then
    BENCH_TOOLS_DIR="${BENCH_TOOLS_DIR:-/var/cache/vps-benchmark}"
else
    BENCH_TOOLS_DIR="${BENCH_TOOLS_DIR:-$HOME/benchmarks}"
fi
# passmark.com weist curl mit seiner Standardkennung ab (403).
BENCH_USER_AGENT="${BENCH_USER_AGENT:-vps-benchmark.sh}"

for v in SYSBENCH_SECONDS SYSBENCH_PRIME; do
    if ! [[ ${!v} =~ ^[1-9][0-9]*$ ]]; then
        printf 'Fehler: %s muss eine positive ganze Zahl sein.\n' "$v" >&2
        exit 2
    fi
done
for v in BASELINE_SECONDS AFTER_SECONDS PAUSE_SECONDS; do
    if ! [[ ${!v} =~ ^[0-9]+$ ]]; then
        printf 'Fehler: %s muss eine nichtnegative ganze Zahl sein.\n' "$v" >&2
        exit 2
    fi
done
for v in GEEKBENCH PASSMARK; do
    if ! [[ ${!v} =~ ^[01]$ ]]; then
        printf 'Fehler: %s muss 0 oder 1 sein.\n' "$v" >&2
        exit 2
    fi
done
if [[ $BENCH_TOOLS_DIR != /* ]]; then
    echo 'Fehler: BENCH_TOOLS_DIR muss ein absoluter Pfad sein.' >&2
    exit 2
fi

# Einrichtung: nur fehlende Programme aus den DISTRIBUTIONS-Paketquellen.
# Keine Repository-Skripte Dritter und kein ungefragtes Upgrade vorhandener Pakete.
NEEDED_PACKAGES=()
add_package_if_missing() {
    local command_name="$1" package_name="$2" existing
    if command -v "$command_name" >/dev/null 2>&1; then return; fi
    for existing in "${NEEDED_PACKAGES[@]}"; do
        [[ "$existing" == "$package_name" ]] && return
    done
    NEEDED_PACKAGES+=("$package_name")
}
add_package_if_missing sysbench sysbench
add_package_if_missing mpstat sysstat
add_package_if_missing vmstat procps
add_package_if_missing zip zip
add_package_if_missing unzip unzip
add_package_if_missing curl curl
add_package_if_missing tar tar
add_package_if_missing lscpu util-linux
add_package_if_missing nproc coreutils
add_package_if_missing stdbuf coreutils
add_package_if_missing tee coreutils
add_package_if_missing mktemp coreutils
add_package_if_missing sha256sum coreutils
add_package_if_missing awk mawk
add_package_if_missing sed sed
add_package_if_missing grep grep
# Fuer den verifizierten HTTPS-Download auf sehr schlanken Server-Images.
if [[ ! -s /etc/ssl/certs/ca-certificates.crt ]]; then
    NEEDED_PACKAGES+=(ca-certificates)
fi

if (( ${#NEEDED_PACKAGES[@]} > 0 )); then
    if ! command -v apt-get >/dev/null 2>&1; then
        printf 'Fehler: Zur automatischen Installation wird apt-get (Debian/Ubuntu) benoetigt. Fehlende Pakete: %s\n' "${NEEDED_PACKAGES[*]}" >&2
        exit 1
    fi
    if (( EUID != 0 )) && ! command -v sudo >/dev/null 2>&1; then
        printf 'Fehler: Fuer die fehlenden Pakete wird root oder sudo benoetigt: %s\n' "${NEEDED_PACKAGES[*]}" >&2
        exit 1
    fi
    printf 'Installiere fehlende Systempakete: %s\n' "${NEEDED_PACKAGES[*]}"
    if (( EUID == 0 )); then
        apt-get update
        if ! DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${NEEDED_PACKAGES[@]}"; then
            echo 'APT-Installation fehlgeschlagen. Bitte Paketquellen pruefen (unter Ubuntu ggf. universe fuer sysbench).' >&2
            exit 1
        fi
    else
        sudo apt-get update
        if ! sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "${NEEDED_PACKAGES[@]}"; then
            echo 'APT-Installation fehlgeschlagen. Bitte Paketquellen pruefen (unter Ubuntu ggf. universe fuer sysbench).' >&2
            exit 1
        fi
    fi
fi

# Acht Threads auf dem bisherigen VPS; auf anderen VPS automatisch die dort
# verfuegbare Anzahl logischer CPUs nutzen.
SYSBENCH_THREADS="${SYSBENCH_THREADS:-$(nproc)}"
if ! [[ "$SYSBENCH_THREADS" =~ ^[1-9][0-9]*$ ]]; then
    printf 'Fehler: SYSBENCH_THREADS muss eine positive ganze Zahl sein.\n' >&2
    exit 2
fi

# ---------- Testprogramme: gepruefte Fassungen ----------
# Geekbench 7.1.0 vom 18.09.2026 (Primate Labs veroeffentlicht keine Pruefsummen;
# SHA-256 selbst berechnet, auf beiden CDNs gleich). Punkte von Geekbench 6 und 7
# sind laut Primate Labs nicht vergleichbar.
GEEKBENCH_VERSION='7.1.0'
GEEKBENCH_MAJOR="${GEEKBENCH_VERSION%%.*}"
GEEKBENCH_ARCHIVE_URLS=(
    'https://cdn.geekbench.com/Geekbench-7.1.0-Linux.tar.gz'
    'https://geekbench-cdn.b-cdn.net/Geekbench-7.1.0-Linux.tar.gz'
)
GEEKBENCH_ARCHIVE_SHA256='411b72a9c851b69e6f91d390649d419e2e625f475e3983880169651ca27a8672'
GEEKBENCH_ARCHIVE_BYTES=484515924
GEEKBENCH_UNPACKED_BYTES=1009518416
# Primate Labs nennt 4 GB Arbeitsspeicher; ein 4-GB-VPS zeigt etwas weniger an.
GEEKBENCH_MIN_RAM_KB=3500000
GEEKBENCH_DIR_NAME="Geekbench-${GEEKBENCH_VERSION}-Linux"
GEEKBENCH_INSTALL_DIR="$BENCH_TOOLS_DIR/$GEEKBENCH_DIR_NAME"

# PassMark PerformanceTest Linux 11.0 Build 1004 vom 12.11.2025. Das ZIP traegt keine
# Version im Namen: Veroeffentlicht PassMark eine neue Fassung, passt die Pruefsumme
# nicht mehr, und PassMark faellt bis zum naechsten Update dieses Skripts aus.
# Es braucht libncurses.so.5 und libtinfo.so.5; die kommen aus Debian 12 (6.4-4,
# SHA-256 aus dem signierten Paketindex) und liegen nur in PassMarks Ordner.
PASSMARK_VERSION='11.0 Build 1004'
PASSMARK_DIR_NAME='PassMark-PerformanceTest-11.0.1004'
PASSMARK_INSTALL_DIR="$BENCH_TOOLS_DIR/$PASSMARK_DIR_NAME"
PASSMARK_NEED_BYTES=30000000
NCURSES_DEB_URLS=(
    'https://deb.debian.org/debian/pool/main/n/ncurses'
    'https://snapshot.debian.org/archive/debian/20230507T205304Z/pool/main/n/ncurses'
)
PM_ZIP='' PM_ZIP_SHA256='' PM_ZIP_BYTES=0 PM_BIN='' PM_DEB_ARCH='' PM_LIB_ARCH=''
NCURSES_SHA256='' NCURSES_BYTES=0 TINFO_SHA256='' TINFO_BYTES=0
case "$(uname -m)" in
    x86_64)
        PM_ZIP='PerformanceTest_Linux_x86-64.zip'
        PM_ZIP_SHA256='dab991f957373a5cfaa1e1b212a882bbb4d0fb85abaa22fc7694e8bd9dc070ad'
        PM_ZIP_BYTES=5646190
        PM_BIN='PerformanceTest_Linux_x86-64'
        PM_DEB_ARCH='amd64' PM_LIB_ARCH='x86_64-linux-gnu'
        NCURSES_SHA256='02f4f7f52c4ce2fc4021793a931bfd85f7870554b8e4d56576d73a4ed0bdb390' NCURSES_BYTES=97504
        TINFO_SHA256='dd347f794e651039e7b4c391f86c674fed7f415b3dca6b0937beb0d470f09c1a' TINFO_BYTES=328276
        ;;
    aarch64)
        PM_ZIP='PerformanceTest_Linux_ARM64.zip'
        PM_ZIP_SHA256='968d247170df1a060e798ce0e9c033c83c8e018fafbd2930d4db666c7d435021'
        PM_ZIP_BYTES=2588994
        PM_BIN='PerformanceTest_Linux_ARM64'
        PM_DEB_ARCH='arm64' PM_LIB_ARCH='aarch64-linux-gnu'
        NCURSES_SHA256='ae865f34559a578ad01d39ac96843c7ec6d4265804b7f2dfccea7d7233f813a6' NCURSES_BYTES=88288
        TINFO_SHA256='81f30fd9b111ad70c237066580a312fdef9ebb7cb26162ba26b54d1edca766d1' TINFO_BYTES=321512
        ;;
esac
PASSMARK_URL="https://www.passmark.com/downloads/$PM_ZIP"

# Platz, der nach dem Einrichten mindestens frei bleiben soll.
RESERVE_BYTES=512000000
# Fremdprogramme laufen als dieser Benutzer (nobody), wenn das Skript root ist.
FOREIGN_UID=65534
if (( EUID == 0 )); then
    FOREIGN_AS='als Benutzer nobody' FOREIGN_NET=' ohne Netz'
else
    FOREIGN_AS='als aufrufender Benutzer' FOREIGN_NET=''
fi

SETUP_REASON=''
FETCH_CHANGED=0
NETNS_NOTE=''

# Wie PassMark lief: als nobody ohne Netz, oder mit Hinweis, warum mit Netz.
passmark_mode() {
    if [[ -n $NETNS_NOTE ]]; then
        printf '%s; %s' "$FOREIGN_AS" "$NETNS_NOTE"
    else
        printf '%s%s' "$FOREIGN_AS" "$FOREIGN_NET"
    fi
}

gb_text() { awk -v b="$1" 'BEGIN { printf "%.1f GB", b / 1e9 }'; }
mb_text() { awk -v b="$1" 'BEGIN { printf "%.0f MB", b / 1e6 }'; }

# Freier Platz in Bytes am naechsten vorhandenen Ordner von $1.
free_bytes() {
    local dir="$1"
    while [[ ! -d $dir ]]; do dir="$(dirname "$dir")"; done
    df -Pk -- "$dir" 2>/dev/null | awk 'NR == 2 { printf "%.0f", $4 * 1024 }'
}

need_space() {
    local bytes="$1" free
    free="$(free_bytes "$BENCH_TOOLS_DIR")"
    if ! [[ $free =~ ^[0-9]+$ ]]; then
        SETUP_REASON="freier Platz unter $BENCH_TOOLS_DIR nicht lesbar"
        return 1
    fi
    if (( free < bytes + RESERVE_BYTES )); then
        SETUP_REASON="zu wenig Platz unter $BENCH_TOOLS_DIR: frei $(gb_text "$free"), noetig $(gb_text $(( bytes + RESERVE_BYTES ))) (davon $(gb_text "$RESERVE_BYTES") Reserve)"
        return 1
    fi
}

tools_dir() {
    # Ohne umask 022 waeren neue Ordner nur fuer root lesbar und nobody kaeme nicht an
    # die Programme.
    ( umask 022 && mkdir -p -- "$BENCH_TOOLS_DIR" )
}

# fetch_verified ZIEL BYTES SHA-256 URL [URL ...]: laedt die Datei von der ersten
# Adresse, die sie liefert, und behaelt sie nur mit passender Pruefsumme.
# FETCH_CHANGED=1: Die Quelle liefert eine andere Datei als die gepruefte.
# FETCH_HTTP: HTTP-Fehler (4xx/5xx) der letzten Adresse, die einen meldete.
# Ein stehender Download (unter 1 kB/s fuer 60 s) bricht ab, statt den Test
# stundenlang aufzuhalten.
fetch_verified() {
    local dest="$1" bytes="$2" sha="$3" url got code status
    local -a show=(--silent --show-error)
    shift 3
    if (( bytes > 50000000 )); then show=(--progress-bar); fi
    FETCH_CHANGED=0
    FETCH_HTTP=''
    for url in "$@"; do
        rm -f -- "$dest"
        code=0
        status="$(curl --fail --location "${show[@]}" --retry 3 --connect-timeout 30 \
            --speed-limit 1024 --speed-time 60 \
            --proto '=https' --proto-redir '=https' --tlsv1.2 --max-filesize "$bytes" \
            --write-out '%{http_code}' --user-agent "$BENCH_USER_AGENT" -o "$dest" "$url")" || code=$?
        if (( code == 0 )); then
            got="$(sha256sum -- "$dest" | awk '{ print $1 }')"
            if [[ $got == "$sha" ]]; then return 0; fi
            printf 'Pruefsumme passt nicht (%s): erwartet %s, erhalten %s\n' "$url" "$sha" "$got" >&2
            FETCH_CHANGED=1
        elif (( code == 63 )); then
            printf 'Datei groesser als die gepruefte Fassung (%s)\n' "$url" >&2
            FETCH_CHANGED=1
        else
            if (( code == 22 )) && [[ $status =~ ^[45][0-9][0-9]$ ]]; then FETCH_HTTP="$status"; fi
            printf 'Download fehlgeschlagen (%s), curl-Code %s\n' "$url" "$code" >&2
        fi
    done
    rm -f -- "$dest"
    return 1
}

fetch_reason() {
    if (( FETCH_CHANGED )); then
        SETUP_REASON="$1 liefert nicht mehr die gepruefte Fassung (Pruefsumme passt nicht, vermutlich eine neue Version). Ungepruefte Programme startet das Skript nicht; die neue Fassung kommt mit dem naechsten Update"
    elif [[ $FETCH_HTTP == 404 || $FETCH_HTTP == 410 ]]; then
        SETUP_REASON="$1 hat die gepruefte Fassung nicht mehr (HTTP $FETCH_HTTP), vermutlich gibt es eine neue Version. Die neue Fassung kommt mit dem naechsten Update"
    elif [[ -n $FETCH_HTTP ]]; then
        SETUP_REASON="$1 lehnt den Download ab (HTTP $FETCH_HTTP); spaeter noch einmal versuchen"
    else
        SETUP_REASON="Download von $1 fehlgeschlagen; Netzwerk und TLS-Zertifikate pruefen"
    fi
}

# Die Einrichtung laeuft in einer if-Bedingung, also ohne set -e: Jeder Schritt
# prueft sich selbst, und ein Fehler laesst nur dieses Programm ausfallen.
STAGING=''
setup_failed() {
    if [[ -n $STAGING ]]; then rm -rf -- "$STAGING"; STAGING=''; fi
    SETUP_REASON="$1"
    return 1
}
new_staging() {
    tools_dir || { SETUP_REASON="$BENCH_TOOLS_DIR laesst sich nicht anlegen"; return 1; }
    STAGING="$(mktemp -d "$BENCH_TOOLS_DIR/.einrichten-XXXXXXXX")" || { STAGING=''; SETUP_REASON="kein Arbeitsordner unter $BENCH_TOOLS_DIR"; return 1; }
}

GB_BIN=''
GB_DIR=''
GEEKBENCH_SETUP='skipped'
GEEKBENCH_REASON=''
setup_geekbench() {
    local mem
    if [[ -n ${GEEKBENCH_BIN:-} ]]; then
        GB_BIN="$GEEKBENCH_BIN"
        GEEKBENCH_SETUP='existing'
        return 0
    fi
    if [[ "$(uname -m)" != 'x86_64' ]]; then
        setup_failed "Geekbench $GEEKBENCH_VERSION fuer Linux gibt es nur fuer x86_64 (ARM nur als Vorschau ohne Support); dieser Server: $(uname -m). Fuer andere Fassungen GEEKBENCH_BIN setzen"
        return 1
    fi
    # Mit zu wenig Arbeitsspeicher koennte der Kernel fuer Geekbench Projekte beenden.
    mem="$(awk '/^MemTotal:/ { print $2; exit }' /proc/meminfo)"
    if [[ $mem =~ ^[0-9]+$ ]] && (( mem < GEEKBENCH_MIN_RAM_KB )); then
        setup_failed "Geekbench $GEEKBENCH_MAJOR braucht laut Primate Labs 4 GB Arbeitsspeicher; dieser Server hat $(gb_text $(( mem * 1024 )))"
        return 1
    fi
    if [[ -x "$GEEKBENCH_INSTALL_DIR/geekbench$GEEKBENCH_MAJOR" ]]; then
        GB_BIN="$GEEKBENCH_INSTALL_DIR/geekbench$GEEKBENCH_MAJOR"
        GEEKBENCH_SETUP='existing'
        return 0
    fi
    if [[ -e "$GEEKBENCH_INSTALL_DIR" ]]; then
        setup_failed "$GEEKBENCH_INSTALL_DIR ist unvollstaendig (geekbench$GEEKBENCH_MAJOR fehlt); bitte pruefen oder die Testprogramme entfernen (keine automatische Loeschung)"
        return 1
    fi
    need_space $(( GEEKBENCH_ARCHIVE_BYTES + GEEKBENCH_UNPACKED_BYTES )) || return 1
    new_staging || return 1
    printf 'Lade Geekbench %s von Primate Labs herunter (%s, entpackt %s) ...\n' "$GEEKBENCH_VERSION" \
        "$(mb_text "$GEEKBENCH_ARCHIVE_BYTES")" "$(gb_text "$GEEKBENCH_UNPACKED_BYTES")"
    if ! fetch_verified "$STAGING/geekbench.tar.gz" "$GEEKBENCH_ARCHIVE_BYTES" "$GEEKBENCH_ARCHIVE_SHA256" "${GEEKBENCH_ARCHIVE_URLS[@]}"; then
        fetch_reason 'Primate Labs'
        setup_failed "$SETUP_REASON"
        return 1
    fi
    echo 'Pruefsumme stimmt (SHA-256 der geprueften Fassung).'
    # Nur Ordner und normale Dateien, keine absoluten Pfade/Traversal-Eintraege und
    # nichts ausserhalb des Geekbench-Ordners.
    if ! tar -tvzf "$STAGING/geekbench.tar.gz" | awk '{ t = substr($1, 1, 1) } t != "-" && t != "d" { bad = 1 } END { exit bad }' \
        || ! tar -tzf "$STAGING/geekbench.tar.gz" | awk -v d="$GEEKBENCH_DIR_NAME" '
            { name = $0; sub(/^\.\//, "", name) }
            name ~ /^\// || name ~ /(^|\/)\.\.(\/|$)/ || (name != d && index(name, d "/") != 1) { bad = 1 }
            END { exit bad }
        '; then
        setup_failed 'unerwartete Eintraege im Geekbench-Archiv; Installation abgebrochen'
        return 1
    fi
    tar --no-same-owner -xzf "$STAGING/geekbench.tar.gz" -C "$STAGING" \
        || { setup_failed 'Geekbench-Archiv konnte nicht entpackt werden'; return 1; }
    rm -f -- "$STAGING/geekbench.tar.gz"
    [[ -x "$STAGING/$GEEKBENCH_DIR_NAME/geekbench$GEEKBENCH_MAJOR" ]] \
        || { setup_failed "Geekbench-Archiv enthaelt keine ausfuehrbare geekbench$GEEKBENCH_MAJOR-Datei"; return 1; }
    if ! { chmod -R u=rwX,go=rX -- "$STAGING/$GEEKBENCH_DIR_NAME" \
        && mv -- "$STAGING/$GEEKBENCH_DIR_NAME" "$GEEKBENCH_INSTALL_DIR"; }; then
        setup_failed "Geekbench liess sich nicht nach $GEEKBENCH_INSTALL_DIR legen"
        return 1
    fi
    rm -rf -- "$STAGING"; STAGING=''
    GEEKBENCH_SETUP='downloaded'
    GB_BIN="$GEEKBENCH_INSTALL_DIR/geekbench$GEEKBENCH_MAJOR"
}

PASSMARK_SETUP='skipped'
PASSMARK_REASON=''
setup_passmark() {
    local p sha bytes url
    local -a urls
    if [[ -z $PM_BIN ]]; then
        setup_failed "PassMark PerformanceTest gibt es fuer x86_64 und ARM64; dieser Server: $(uname -m)"
        return 1
    fi
    if [[ -x "$PASSMARK_INSTALL_DIR/$PM_BIN" && -r "$PASSMARK_INSTALL_DIR/lib/libncurses.so.5" && -r "$PASSMARK_INSTALL_DIR/lib/libtinfo.so.5" ]]; then
        PASSMARK_SETUP='existing'
        return 0
    fi
    if [[ -e "$PASSMARK_INSTALL_DIR" ]]; then
        setup_failed "$PASSMARK_INSTALL_DIR ist unvollstaendig; bitte pruefen oder die Testprogramme entfernen (keine automatische Loeschung)"
        return 1
    fi
    if ! command -v dpkg-deb >/dev/null 2>&1; then
        setup_failed 'dpkg-deb fehlt; damit holt das Skript die ncurses-5-Bibliotheken fuer PassMark aus den Debian-Paketen'
        return 1
    fi
    need_space "$PASSMARK_NEED_BYTES" || return 1
    new_staging || return 1
    printf 'Lade PassMark PerformanceTest %s von passmark.com herunter (%s) ...\n' "$PASSMARK_VERSION" "$(mb_text "$PM_ZIP_BYTES")"
    if ! fetch_verified "$STAGING/pt.zip" "$PM_ZIP_BYTES" "$PM_ZIP_SHA256" "$PASSMARK_URL"; then
        fetch_reason 'passmark.com'
        setup_failed "$SETUP_REASON"
        return 1
    fi
    if [[ "$(unzip -Z1 "$STAGING/pt.zip" | sort | tr '\n' ' ')" != "PerformanceTest/ PerformanceTest/$PM_BIN PerformanceTest/readme.txt " ]] \
        || ! unzip -q "$STAGING/pt.zip" -d "$STAGING/zip"; then
        setup_failed 'unerwarteter Inhalt im PassMark-ZIP; Installation abgebrochen'
        return 1
    fi
    echo 'Lade libncurses5 und libtinfo5 (6.4-4) aus Debian 12 fuer PassMark ...'
    for p in libncurses5 libtinfo5; do
        if [[ $p == libncurses5 ]]; then sha="$NCURSES_SHA256" bytes="$NCURSES_BYTES"; else sha="$TINFO_SHA256" bytes="$TINFO_BYTES"; fi
        urls=()
        for url in "${NCURSES_DEB_URLS[@]}"; do urls+=("$url/${p}_6.4-4_${PM_DEB_ARCH}.deb"); done
        if ! fetch_verified "$STAGING/$p.deb" "$bytes" "$sha" "${urls[@]}"; then
            fetch_reason 'Debian (deb.debian.org, snapshot.debian.org)'
            setup_failed "$SETUP_REASON"
            return 1
        fi
        dpkg-deb -x "$STAGING/$p.deb" "$STAGING/deb" || { setup_failed "$p konnte nicht entpackt werden"; return 1; }
    done
    if ! { mkdir -p -- "$STAGING/$PASSMARK_DIR_NAME/lib" \
        && cp -- "$STAGING/zip/PerformanceTest/$PM_BIN" "$STAGING/zip/PerformanceTest/readme.txt" "$STAGING/$PASSMARK_DIR_NAME/" \
        && cp -- "$STAGING/deb/lib/$PM_LIB_ARCH/libncurses.so.5.9" "$STAGING/$PASSMARK_DIR_NAME/lib/libncurses.so.5" \
        && cp -- "$STAGING/deb/lib/$PM_LIB_ARCH/libtinfo.so.5.9" "$STAGING/$PASSMARK_DIR_NAME/lib/libtinfo.so.5" \
        && chmod -R u=rwX,go=rX -- "$STAGING/$PASSMARK_DIR_NAME" \
        && chmod 755 -- "$STAGING/$PASSMARK_DIR_NAME/$PM_BIN" \
        && mv -- "$STAGING/$PASSMARK_DIR_NAME" "$PASSMARK_INSTALL_DIR"; }; then
        setup_failed "PassMark liess sich nicht nach $PASSMARK_INSTALL_DIR legen"
        return 1
    fi
    rm -rf -- "$STAGING"; STAGING=''
    PASSMARK_SETUP='downloaded'
}

# Arbeitsordner fuer ein Fremdprogramm: gehoert nobody, liegt bei den Testprogrammen.
make_run_dir() {
    local dir
    tools_dir || return 1
    dir="$(mktemp -d "$BENCH_TOOLS_DIR/.lauf-XXXXXXXX")" || return 1
    if (( EUID == 0 )) && ! chown "$FOREIGN_UID:$FOREIGN_UID" -- "$dir"; then
        rm -rf -- "$dir"
        return 1
    fi
    printf '%s' "$dir"
}

# run_foreign netz|ohne-netz ORDNER [NAME=WERT ...] PROGRAMM [ARGUMENTE]: startet ein
# Fremdprogramm im Ordner mit leerer Umgebung. Als root nie als root, sondern als
# nobody ohne Gruppen, Capabilities und neue Rechte; ohne-netz in einem eigenen
# Netz-Namensraum (kein Netz). Geht der nicht (manche Container-Server), steht das
# in NETNS_NOTE.
run_foreign() {
    local net="$1" dir="$2" v
    shift 2
    local -a cmd=(env -i "PATH=$PATH" "HOME=$dir" "TMPDIR=$dir" "XDG_CONFIG_HOME=$dir/.config" "XDG_CACHE_HOME=$dir/.cache" 'LANG=C.UTF-8')
    if [[ $net == netz ]]; then
        for v in https_proxy HTTPS_PROXY http_proxy HTTP_PROXY no_proxy NO_PROXY; do
            if [[ -n ${!v:-} ]]; then cmd+=("$v=${!v}"); fi
        done
    fi
    cmd+=("$@")
    if (( EUID == 0 )); then
        if ! command -v setpriv >/dev/null 2>&1; then
            echo 'Fehler: setpriv fehlt (util-linux); Fremdprogramme startet das Skript nicht als root.' >&2
            return 126
        fi
        cmd=(setpriv "--reuid=$FOREIGN_UID" "--regid=$FOREIGN_UID" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all -- "${cmd[@]}")
        if [[ $net == ohne-netz ]]; then
            if unshare --net -- true 2>/dev/null; then
                cmd=(unshare --net -- "${cmd[@]}")
            else
                NETNS_NOTE='mit Netz, weil dieser Server keinen eigenen Netz-Namensraum erlaubt'
            fi
        fi
    fi
    ( cd -- "$dir" && exec "${cmd[@]}" )
}

if (( GEEKBENCH )); then
    if setup_geekbench; then
        GB_DIR="$(cd "$(dirname "$GB_BIN")" && pwd -P)"
        GB_BIN="$GB_DIR/$(basename "$GB_BIN")"
    else
        GEEKBENCH_SETUP='failed'
        GEEKBENCH_REASON="$SETUP_REASON"
        printf 'Geekbench faellt aus: %s.\n' "$GEEKBENCH_REASON" >&2
    fi
fi
if (( PASSMARK )); then
    if ! setup_passmark; then
        PASSMARK_SETUP='failed'
        PASSMARK_REASON="$SETUP_REASON"
        printf 'PassMark faellt aus: %s.\n' "$PASSMARK_REASON" >&2
    fi
fi

STAMP="$(date +%Y%m%d-%H%M%S)"
LOGDIR="$HOME/vps-cpu-evidence-$STAMP"
ARCHIVE="$LOGDIR.zip"
if [[ -e "$LOGDIR" || -e "$ARCHIVE" ]]; then
    echo 'Fehler: Bereits eine Messung mit diesem Zeitstempel vorhanden; bitte erneut starten.' >&2
    exit 1
fi
mkdir -p "$LOGDIR/03-sysbench"
MONITOR_PID=''
VMSTAT_PID=''
RAW_GEEK=''
RUN_DIR=''
OVERALL_FAILED=0
PASSMARK_DONE=0
GEEKBENCH_DONE=0

stamp() { printf '%s | %s\n' "$(date -Is)" "$*" | tee -a "$LOGDIR/.timeline.tmp"; }

stop_monitor() {
    if [[ -n "$MONITOR_PID" ]]; then
        kill "$MONITOR_PID" 2>/dev/null || true
        wait "$MONITOR_PID" 2>/dev/null || true
        MONITOR_PID=''
    fi
}
start_monitor() {
    local output_file="$1"
    # Jede Sekunde: CPU all und alle einzelnen vCPUs, inklusive %steal.
    S_TIME_FORMAT=ISO stdbuf -oL mpstat -P ALL 1 > "$output_file" 2>&1 &
    MONITOR_PID=$!
}
# Zwei cgroup-Momentaufnahmen in EINER Systemdatei statt separater Zwischenlogs.
append_cgroup_snapshot() {
    local phase="$1"
    {
        printf '\nCgroup CPU (%s; %s):\n' "$phase" "$(date -Is)"
        if [[ -r /sys/fs/cgroup/cpu.max ]]; then
            echo 'cpu.max:'; cat /sys/fs/cgroup/cpu.max
        fi
        if [[ -r /sys/fs/cgroup/cpu.stat ]]; then
            echo 'cpu.stat:'; cat /sys/fs/cgroup/cpu.stat
        fi
    } >> "$LOGDIR/system.txt"
}

start_vmstat() {
    local samples=30 log="$LOGDIR/03-sysbench/multi-core-vmstat-1s.log"
    # Bei kuerzeren (optional eingestellten) Sysbench-Laeufen nicht laenger messen.
    if (( SYSBENCH_SECONDS < samples )); then samples="$SYSBENCH_SECONDS"; fi
    # -y entfernt den seit Boot aggregierten ersten Wert, -t gibt Uhrzeiten aus.
    # procps 3.3 (Ubuntu 22.04) kennt -y nicht: dann eine Stichprobe mehr.
    if vmstat -y -V >/dev/null 2>&1; then
        vmstat -n -t -y 1 "$samples" > "$log" 2>&1 &
    else
        echo '# vmstat ohne -y (procps 3.3): die erste Zeile ist der Durchschnitt seit dem Start des Servers' > "$log"
        vmstat -n -t 1 "$(( samples + 1 ))" >> "$log" 2>&1 &
    fi
    VMSTAT_PID=$!
}

wait_vmstat() {
    if [[ -n "$VMSTAT_PID" ]]; then
        if ! wait "$VMSTAT_PID"; then
            echo 'Warnung: vmstat-Messung fehlgeschlagen.' >&2
            OVERALL_FAILED=1
        fi
        VMSTAT_PID=''
    fi
}

stop_vmstat() {
    if [[ -n "$VMSTAT_PID" ]]; then
        kill "$VMSTAT_PID" 2>/dev/null || true
        wait "$VMSTAT_PID" 2>/dev/null || true
        VMSTAT_PID=''
    fi
}

# CPU-Steal: Auswertung ALLER Sekunden inkl. 5 Sekunden Vor-/Nachlauf.
# Zusaetzlich stark belastete Sekunden mit usr + sys >= 20 %.
analyze_mpstat() {
    local src="$1" label="$2" active_threshold="${3:-20}"
    echo "[$label]"
    if [[ ! -s "$src" ]]; then echo 'Keine mpstat-Daten'; return 0; fi
    awk -v threshold="$active_threshold" '
      $0 ~ /%steal/ && $0 ~ /CPU/ {
        cpuCol=0; stealCol=0; usrCol=0; sysCol=0;
        for(i=1;i<=NF;i++) {
          if($i=="CPU") cpuCol=i;
          if($i=="%steal") stealCol=i;
          if($i=="%usr") usrCol=i;
          if($i=="%sys") sysCol=i;
        }
        next
      }
      cpuCol>0 && stealCol>0 && $cpuCol ~ /^[0-9]+$/ && $stealCol ~ /^[0-9]+([.][0-9]+)?$/ {
        one=$stealCol+0;
        if(one>oneMax) { oneMax=one; oneCpu=$cpuCol }
      }
      cpuCol>0 && stealCol>0 && $cpuCol=="all" && $stealCol ~ /^[0-9]+([.][0-9]+)?$/ {
        s=$stealCol+0; n++; sum+=s;
        if(s>max) max=s;
        if(s>=10) n10++;
        if(s>=20) n20++;
        if(usrCol>0 && sysCol>0 && ($usrCol+$sysCol)>=threshold) {
          loadn++; loadsum+=s;
          if(s>loadmax) loadmax=s
        }
      }
      END {
        if(!n) { print "Keine lesbaren Messintervalle"; exit }
        printf "Sekundenintervalle: %d\n",n;
        printf "Steal, Mittel aller Intervalle: %.2f %%\n",sum/n;
        printf "Steal, Maximum (CPU all): %.2f %%\n",max;
        if(oneMax>0) printf "Maximaler Steal einer einzelnen vCPU: %.2f %% (vCPU %s)\n",oneMax,oneCpu;
        printf "Intervalle mit >=10 %% / >=20 %% Steal: %d / %d\n",n10,n20;
        if(loadn) printf "Steal bei CPU-Arbeit >=%.0f %% (n=%d): Mittel %.2f %%, Max %.2f %%\n",threshold,loadn,loadsum/loadn,loadmax;
        else printf "Keine Intervalle mit CPU-Arbeit >=%.0f %% beobachtet\n",threshold;
      }
    ' "$src"
}

# Ein Wert aus PassMarks results_cpu.yml (Abschnitt Results), sonst leer.
passmark_value() {
    awk -v key="$1" '$1 == key ":" { print $2; exit }' "$LOGDIR/01-passmark/results_cpu.yml" 2>/dev/null || true
}

finish() {
    local status="$1" archive_status=0 done_list='' skip_list=''
    trap - EXIT INT TERM
    stop_monitor
    stop_vmstat
    if [[ -n "$RAW_GEEK" ]]; then rm -f "$RAW_GEEK"; fi
    if [[ -n "$RUN_DIR" ]]; then rm -rf -- "$RUN_DIR"; fi
    if (( PASSMARK_DONE )); then done_list+='PassMark, '; elif (( ! PASSMARK )); then skip_list+='PassMark, '; fi
    if (( GEEKBENCH_DONE )); then done_list+='Geekbench, '; elif (( ! GEEKBENCH )); then skip_list+='Geekbench, '; fi
    done_list+='Sysbench'
    if (( status != 0 || OVERALL_FAILED != 0 )); then
        echo "$(date -Is) | Status: Unvollstaendig (mindestens eine Phase fehlgeschlagen)" >> "$LOGDIR/.timeline.tmp"
    elif [[ -n $skip_list ]]; then
        echo "$(date -Is) | Status: Alle gewaehlten Phasen abgeschlossen: $done_list (ausgelassen: ${skip_list%, })" >> "$LOGDIR/.timeline.tmp"
    else
        echo "$(date -Is) | Status: Alle gewaehlten Phasen abgeschlossen: $done_list" >> "$LOGDIR/.timeline.tmp"
    fi
    {
        echo 'CPU-PERFORMANCEMESSUNG - UEBERSICHT'
        echo "Messung erstellt: $(date -Is)"
        echo 'Zeitzone und UTC-Offset sind in den Zeitstempeln angegeben.'
        echo
        echo '1. Benchmark-Konfiguration'
        if (( ! PASSMARK )); then
            echo 'PassMark PerformanceTest: ausgelassen (PASSMARK=0)'
        elif [[ $PASSMARK_SETUP == failed ]]; then
            printf 'PassMark PerformanceTest: nicht gelaufen: %s\n' "$PASSMARK_REASON"
        else
            printf 'PassMark PerformanceTest: %s (CPU-Test, -r 1 -bg, %s)\n' "$PASSMARK_VERSION" "$(passmark_mode)"
        fi
        if (( ! GEEKBENCH )); then
            echo 'Geekbench: ausgelassen (GEEKBENCH=0)'
        elif [[ $GEEKBENCH_SETUP == failed ]]; then
            printf 'Geekbench %s: nicht gelaufen: %s\n' "$GEEKBENCH_VERSION" "$GEEKBENCH_REASON"
        else
            printf 'Geekbench: %s (Single-Core und Multi-Core)\n' "$GEEKBENCH_VERSION"
        fi
        printf 'Sysbench: CPU-Primzahltest, Maximalwert %s, je %s s\n' "$SYSBENCH_PRIME" "$SYSBENCH_SECONDS"
        printf 'Sysbench: 1 Thread und %s Threads\n' "$SYSBENCH_THREADS"
        printf 'mpstat: 1-s-Intervalle mit %s s Vor- und %s s Nachlauf\n' "$BASELINE_SECONDS" "$AFTER_SECONDS"
        echo 'vmstat: 1-s-Intervalle, 30 Stichproben waehrend des Multi-Core-Tests (sofern dieser >=30 s dauert)'
        echo
        echo '2. Exakte Zeitpunkte'
        cat "$LOGDIR/.timeline.tmp"
        echo
        echo '3. Benchmark-Ergebnisse'
        for name in single-core multi-core; do
            printf 'Sysbench %s: ' "$name"
            grep -m 1 -E 'events per second:' "$LOGDIR/03-sysbench/${name}-sysbench.log" 2>/dev/null || echo 'Keine Ergebniszeile vorhanden'
        done
        if (( PASSMARK )); then
            if [[ -n "$(passmark_value SUMM_CPU)" ]]; then
                awk -v cpu="$(passmark_value SUMM_CPU)" -v one="$(passmark_value CPU_SINGLETHREAD)" \
                    'BEGIN { printf "PassMark CPU Mark: %.0f (Einzelkern: %.0f)\n", cpu, one }'
            else
                echo 'PassMark CPU Mark: Keine Ergebniszeile vorhanden'
            fi
        fi
        if (( GEEKBENCH )); then
            echo 'Geekbench-Ergebnis (oeffentliche URL, sofern vorhanden):'
            grep -m 1 -Eo 'https://browser\.geekbench\.com/v[0-9]+/cpu/[0-9]+' "$LOGDIR/02-geekbench/geekbench.log" 2>/dev/null || true
        fi
        echo
        echo '4. CPU-Steal-Time (mpstat)'
        echo 'Mittelwerte ueber gesamte Monitorlaufzeit einschliesslich kurzer Vor-/Nachmessungen.'
        echo 'Die jeweils angegebenen Lastintervalle basieren auf usr+sys-Schwellenwerten.'
        echo
        if (( PASSMARK )); then analyze_mpstat "$LOGDIR/01-passmark/mpstat-1s.log" 'PassMark'; echo; fi
        if (( GEEKBENCH )); then analyze_mpstat "$LOGDIR/02-geekbench/mpstat-1s.log" "Geekbench $GEEKBENCH_MAJOR"; echo; fi
        analyze_mpstat "$LOGDIR/03-sysbench/single-core-mpstat-1s.log" 'Sysbench 1 Thread' 5
        echo
        analyze_mpstat "$LOGDIR/03-sysbench/multi-core-mpstat-1s.log" "Sysbench $SYSBENCH_THREADS Threads"
        echo
        echo '5. Messprotokolle'
        if [[ -d $LOGDIR/01-passmark ]]; then echo '01-passmark/: PassMark-Ergebnis (results_cpu.yml), Ausgabe und mpstat pro vCPU'; fi
        if [[ -d $LOGDIR/02-geekbench ]]; then echo '02-geekbench/: Geekbench-Ausgabe und mpstat pro vCPU'; fi
        echo '03-sysbench/: beide CPU-Tests mit Sysbench- und mpstat-Protokollen'
        echo '03-sysbench/multi-core-vmstat-1s.log: angeforderte vmstat-Messung unter Multi-Core-Last'
        echo 'system.txt: CPU-/Systeminformationen und cgroup-CPU-Status vor/nach der Messung'
        echo
        echo 'Interpretation: %steal zeigt Wartezeit auf Rechenzeit des Hypervisors.'
        echo 'Die Werte allein belegen keine bestimmte Ursache (z. B. kein Overselling-Nachweis).'
        if (( EUID == 0 && PASSMARK && GEEKBENCH )); then echo 'PassMark und Geekbench liefen als Benutzer nobody, nicht als root.'
        elif (( EUID == 0 && PASSMARK )); then echo 'PassMark lief als Benutzer nobody, nicht als root.'
        elif (( EUID == 0 && GEEKBENCH )); then echo 'Geekbench lief als Benutzer nobody, nicht als root.'
        fi
        if (( GEEKBENCH )); then echo 'Ein privater Geekbench-Claim-Link wird nicht mitgeliefert.'; fi
    } > "$LOGDIR/00-Messuebersicht.txt"
    rm -f -- "$LOGDIR/.timeline.tmp"
    if ! ( cd "$(dirname "$LOGDIR")" && zip -q -r "$ARCHIVE" "$(basename "$LOGDIR")" ); then
        archive_status=1
        echo 'Fehler: ZIP-Archiv konnte nicht erstellt werden; Messdateien bleiben erhalten.' >&2
    elif ! unzip -tqq "$ARCHIVE"; then
        archive_status=1
        echo 'Fehler: ZIP-Archiv konnte nicht erfolgreich geprueft werden.' >&2
    fi
    printf '\nErgebnisse: %s\n' "$LOGDIR"
    if (( archive_status == 0 )); then printf 'Support-ZIP: %s\n' "$ARCHIVE"; fi
    if (( status != 0 )); then exit "$status"; fi
    if (( OVERALL_FAILED != 0 || archive_status != 0 )); then exit 1; fi
    exit 0
}
trap 'finish $?' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

{
    echo 'SYSTEM- UND CPU-INFORMATIONEN'
    printf 'Start: %s\n' "$(date -Is)"
    echo 'Betriebssystem:'
    if [[ -r /etc/os-release ]]; then grep -m 1 '^PRETTY_NAME=' /etc/os-release; fi
    echo 'Kernel:'
    uname -sr
    echo 'CPU-Topologie:'
    lscpu
    echo 'Verfuegbare vCPUs:'
    nproc
    echo 'Benchmark-Versionen:'
    sysbench --version
    mpstat -V
    vmstat -V
    echo 'Benchmark-Einstellungen:'
    printf 'Sysbench time=%s seconds, threads=%s, prime=%s\n' "$SYSBENCH_SECONDS" "$SYSBENCH_THREADS" "$SYSBENCH_PRIME"
    printf 'mpstat pre/post=%s/%s seconds, between phases=%s seconds\n' "$BASELINE_SECONDS" "$AFTER_SECONDS" "$PAUSE_SECONDS"
} > "$LOGDIR/system.txt" 2>&1
append_cgroup_snapshot 'Vor Gesamtmessung'

# Fremdprogramm-Phasen: Laesst sich der Arbeitsordner fuer nobody nicht anlegen oder
# erreicht nobody das Programm nicht, faellt nur diese Phase aus.
foreign_ready() {
    local name="$1" bin="$2"
    if ! RUN_DIR="$(make_run_dir)"; then
        RUN_DIR=''
        stamp "$name ausgelassen: kein Arbeitsordner unter $BENCH_TOOLS_DIR"
        return 1
    fi
    if ! run_foreign ohne-netz "$RUN_DIR" test -x "$bin" < /dev/null; then
        stamp "$name ausgelassen: $bin ist fuer den Benutzer nobody nicht erreichbar (Rechte der Ordner darueber pruefen)"
        return 1
    fi
}

run_passmark_phase() {
    local dir="$LOGDIR/01-passmark"
    mkdir -p "$dir"
    stamp 'START Monitor PassMark'
    start_monitor "$dir/mpstat-1s.log"
    sleep "$BASELINE_SECONDS"
    if foreign_ready PassMark "$PASSMARK_INSTALL_DIR/$PM_BIN"; then
        stamp "START PassMark $PASSMARK_VERSION (CPU-Test, $(passmark_mode))"
        if run_foreign ohne-netz "$RUN_DIR" "LD_LIBRARY_PATH=$PASSMARK_INSTALL_DIR/lib" "$PASSMARK_INSTALL_DIR/$PM_BIN" -r 1 -bg < /dev/null 2>&1 \
              | tee "$dir/passmark.log"; then
            # Die Ergebnisdatei liest nobody: Ein Link darin zeigt so nie auf Dateien von root.
            if run_foreign ohne-netz "$RUN_DIR" head -c 1048576 -- results_cpu.yml < /dev/null > "$dir/results_cpu.yml" \
                  && grep -q '^ *Results Complete: true' "$dir/results_cpu.yml" \
                  && [[ -n "$(passmark_value SUMM_CPU)" ]]; then
                stamp 'END PassMark, exit=0'
                PASSMARK_DONE=1
            else
                stamp 'END PassMark, ERROR (keine vollstaendige results_cpu.yml)'
            fi
        else
            stamp 'END PassMark, ERROR'
        fi
    fi
    if (( ! PASSMARK_DONE )); then OVERALL_FAILED=1; fi
    if [[ -n $RUN_DIR ]]; then rm -rf -- "$RUN_DIR"; RUN_DIR=''; fi
    sleep "$AFTER_SECONDS"
    stop_monitor
    stamp 'STOP Monitor PassMark'
}

run_geekbench_phase() {
    local dir="$LOGDIR/02-geekbench" f
    mkdir -p "$dir"
    stamp 'START Monitor Geekbench'
    start_monitor "$dir/mpstat-1s.log"
    sleep "$BASELINE_SECONDS"
    if foreign_ready "Geekbench $GEEKBENCH_MAJOR" "$GB_BIN"; then
        # Verweise auf die Programmdateien im Arbeitsordner, falls Geekbench dort
        # etwas relativ sucht; schreiben kann es nur in den Arbeitsordner. -T: Ein
        # schon vorhandener Eintrag (der Ordner gehoert nobody) wird nie verfolgt.
        for f in "$GB_DIR"/*; do ln -sT -- "$f" "$RUN_DIR/$(basename "$f")" || true; done
        stamp "START Geekbench $GEEKBENCH_MAJOR (Single-Core + Multi-Core, unveraendert, $FOREIGN_AS)"
        # Raw-Ausgabe wird nur temporaer gespeichert, um die private Claim-URL zu sichern.
        # Im Support-Archiv steht ausschliesslich die bereinigte Geekbench-Ausgabe.
        RAW_GEEK="$(mktemp)"
        if run_foreign netz "$RUN_DIR" "$GB_BIN" < /dev/null 2>&1 | tee "$RAW_GEEK" \
              | sed -u -E 's@https://browser\.geekbench\.com/v[0-9]+/cpu/[0-9]+/claim\?key=[^[:space:]]+@[PRIVATE CLAIM LINK REDACTED]@g' \
              | tee "$dir/geekbench.log"; then
            stamp "END Geekbench $GEEKBENCH_MAJOR, exit=0"
            GEEKBENCH_DONE=1
        else
            stamp "END Geekbench $GEEKBENCH_MAJOR, ERROR"
        fi
        if grep -Eq 'https://browser\.geekbench\.com/v[0-9]+/cpu/[0-9]+/claim\?key=' "$RAW_GEEK"; then
            CLAIM_FILE="$HOME/geekbench-private-claim-$STAMP.txt"
            grep -Eo 'https://browser\.geekbench\.com/v[0-9]+/cpu/[0-9]+/claim\?key=[^[:space:]]+' "$RAW_GEEK" > "$CLAIM_FILE"
            chmod 600 "$CLAIM_FILE"
            echo "Privater Claim-Link (NICHT an Support schicken): $CLAIM_FILE"
        fi
        rm -f "$RAW_GEEK"; RAW_GEEK=''
    fi
    if (( ! GEEKBENCH_DONE )); then OVERALL_FAILED=1; fi
    if [[ -n $RUN_DIR ]]; then rm -rf -- "$RUN_DIR"; RUN_DIR=''; fi
    sleep "$AFTER_SECONDS"
    stop_monitor
    stamp 'STOP Monitor Geekbench'
}

stamp 'START Gesamtmessung'
if (( ! PASSMARK )); then
    stamp 'PassMark ausgelassen (PASSMARK=0)'
elif [[ $PASSMARK_SETUP == failed ]]; then
    stamp "PassMark ausgelassen: $PASSMARK_REASON"
    OVERALL_FAILED=1
else
    run_passmark_phase
    if (( GEEKBENCH )) && [[ $GEEKBENCH_SETUP != failed ]]; then
        stamp "Pause vor Geekbench: ${PAUSE_SECONDS}s"
        sleep "$PAUSE_SECONDS"
    fi
fi

if (( ! GEEKBENCH )); then
    stamp "Geekbench $GEEKBENCH_MAJOR ausgelassen (GEEKBENCH=0)"
elif [[ $GEEKBENCH_SETUP == failed ]]; then
    stamp "Geekbench $GEEKBENCH_MAJOR ausgelassen: $GEEKBENCH_REASON"
    OVERALL_FAILED=1
else
    run_geekbench_phase
fi

run_sysbench_phase() {
    local mode="$1" threads="$2" label="$3" phase_dir="$LOGDIR/03-sysbench"
    stamp "START Monitor $label"
    start_monitor "$phase_dir/${mode}-mpstat-1s.log"
    sleep "$BASELINE_SECONDS"
    stamp "START $label, threads=$threads, time=${SYSBENCH_SECONDS}s, prime=$SYSBENCH_PRIME"
    if [[ "$mode" == 'multi-core' ]]; then start_vmstat; fi
    if sysbench cpu --cpu-max-prime="$SYSBENCH_PRIME" --threads="$threads" \
          --time="$SYSBENCH_SECONDS" --events=0 --report-interval=1 run 2>&1 \
          | tee "$phase_dir/${mode}-sysbench.log"; then
        stamp "END $label, exit=0"
    else
        stamp "END $label, ERROR"
        OVERALL_FAILED=1
    fi
    if [[ "$mode" == 'multi-core' ]]; then wait_vmstat; fi
    sleep "$AFTER_SECONDS"
    stop_monitor
    stamp "STOP Monitor $label"
}

stamp "Pause vor Sysbench Single-Core: ${PAUSE_SECONDS}s"
sleep "$PAUSE_SECONDS"
run_sysbench_phase single-core 1 'Sysbench Single-Core'
stamp "Pause vor Sysbench Multi-Core: ${PAUSE_SECONDS}s"
sleep "$PAUSE_SECONDS"
run_sysbench_phase multi-core "$SYSBENCH_THREADS" 'Sysbench Multi-Core'
append_cgroup_snapshot 'Nach Gesamtmessung'
stamp 'ENDE Gesamtmessung'
