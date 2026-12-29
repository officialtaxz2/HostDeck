# Sicherheit

## Eine Lücke melden

Bitte melde Sicherheitslücken **nicht** als öffentliches Issue, sondern vertraulich über GitHub:
im Repository unter **Security > Report a vulnerability**. Beschreibe, was du gefunden hast, wie
es sich auslösen lässt und welche Version betroffen ist. Du bekommst eine Antwort, sobald die Meldung
gelesen ist; ein Fix kommt als neues Release mit einem Hinweis im [CHANGELOG](CHANGELOG.md).

Unterstützt wird die jeweils neueste Version. Ältere Versionen bekommen keine Fixes; aktualisiere
im Leitstand oder mit dem Installationsskript.

## Wie HostDeck aufgebaut ist

HostDeck verwaltet einen Server als root. Damit das nicht von außen angreifbar wird, ist es in zwei
Teile getrennt:

- **`hostdeck-dienst`** läuft als root und tut die eigentliche Arbeit. Er hat **keinen
  Netzwerk-Port**, nur einen Unix-Socket. Bei jeder Verbindung prüft er über den Kernel
  (`SO_PEERCRED`), wer anruft: die Website oder root. Er nimmt nur eine feste Liste von Aufträgen an.
- **`hostdeck-web`** liefert die Seite aus. Es läuft als eigener Benutzer ohne Rechte in einer
  systemd-Sandbox: kein Netzwerk außer Unix-Sockets, kein Schreiben außer seinem Socket, kein Blick
  in Docker, Caddy, `/root`, `/home` oder die Daten von HostDeck. Jede Anfrage reicht es an den Dienst
  weiter, der Sitzung und Rechte selbst prüft.

**Anmeldung.** Von außen gilt nur das Leitstand-Passwort (mindestens 12 Zeichen). Fehlversuche
bremsen je Adresse (bei IPv6 je /64-Netz) und insgesamt. Alles, was etwas ändert, zeigt vorher eine
Vorschau und verlangt das Passwort noch einmal. Jede Anmeldung, jeder Fehlversuch und jede Änderung
steht mit Zeit und Adresse im Protokoll; Passwörter stehen nie darin.

**Notausgang.** `sudo hostdeck notausgang` öffnet den Leitstand über einen SSH-Tunnel mit einem
Einmal-Link. Wer ihn nutzt, hat root auf dem Server schon bewiesen. Der Link gilt nie von außen.

**Zugang von außen.** Nur über Caddy und nur, wenn du ihn freischaltest. Caddy spricht mit
`hostdeck-web` über einen Unix-Socket, der nur der Gruppe von Caddy offen steht.

**Backups.** restic verschlüsselt sie mit dem Backup-Passwort; es liegt nur für root lesbar in
`/root/.hostdeck/passwort`. Der Leitstand zeigt es nur auf Wunsch: nach erneuter Eingabe des
Leitstand-Passworts (nicht älter als eine Minute; am Notausgang genügt der Link), verdeckt bis zum
Klick, nach einer Minute wieder weg, mit `Cache-Control: no-store`. Jedes Anzeigen steht im Protokoll
und geht als Mitteilung hinaus. Getragenes Restrisiko: Wer das Leitstand-Passwort erbeutet, kann damit
auch heruntergeladene und ältere Backups öffnen, auch Daten, die auf dem Server längst gelöscht sind.

**Mehrere Server.** Der Hauptserver steuert jeden Nebenserver über SSH mit einem eigenen Ed25519-Schlüssel
(`/var/lib/hostdeck/verbund/schluessel`, nur root). Auf dem Nebenserver steht er in
`/root/.ssh/authorized_keys` mit `restrict,command="/usr/local/bin/hostdeck gespraech"`: keine Shell,
keine Weiterleitung, kein Terminal. `hostdeck gespraech` nimmt nur die Aufträge an, die der Leitstand auch
im Browser hat, setzt Namen und Adresse des Auslösers selbst und lehnt alles ab, was nur den Leitstand
des Hauptservers betrifft (Anmeldung, Zugang von außen, Umzug, Server-Liste). Der Dienst erkennt einen
Auftrag des Hauptservers nur, wenn er von root über den Socket kommt und die Markierung des
Nebenservers genau diesen Hauptserver nennt; Anmeldung und Bestätigung prüft der Hauptserver. Den
Schlüssel des Nebenservers prüft der Hauptserver bei jeder Verbindung gegen den beim Koppeln
bestätigten Fingerabdruck, dazu die Rechner-Kennung. Beim Koppeln mit Befehl gilt die Kopplung erst,
wenn der Hauptserver den Einmal-Code vorweist (beide Seiten heben nur seine SHA-256 auf). Eine zweite
Hürde nach dem Leitstand-Passwort gibt es nicht; jede Kopplung steht im Protokoll und geht als
Mitteilung hinaus (Entscheidung E22). Die Weboberfläche eines Nebenservers lässt sich nicht freischalten.
Meldet sich HostDeck beim Koppeln oder beim Umzug als Benutzer mit sudo an und verlangt sudo ein Passwort,
bekommt sudo das der Anmeldung über die Eingabe, nie über eine Befehlszeile; es steht in keiner Ausgabe und
keinem Protokoll. HostDeck ändert die Einstellungen von sshd nicht; sperrt der Server root ganz, sagt es, wie
du nur Schlüssel mit festem Befehl zulässt (`PermitRootLogin forced-commands-only`).
Bedient der Leitstand einen Nebenserver (Server-Wahl), hängt die Website die Wahl nur an Aufträge, die
weitergehen dürfen; ihre Liste ist dieselbe wie im Dienst (ein Test vergleicht beide). Lädst du ein Backup
eines Nebenservers herunter, fließt es durch den Hauptserver, ohne dort auf der Platte zu landen.

**Projekt verschieben.** Nebenserver reden nie direkt miteinander; der Datenstrom geht von der Quelle
über den Hauptserver zum Ziel, durch dieselben SSH-Verbindungen (der Schlüssel bleibt `restrict`, ohne
Weiterleitung). Verschlüsselt wird mit einem Zufallspasswort, das der Hauptserver nur für diesen Umzug
erzeugt; das Backup-Passwort und die Backups der Quelle braucht und berührt der Umzug nicht. restic
schreibt auf der Quelle an einen Empfänger nur auf 127.0.0.1 mit eigenem Zugang; Datenpakete landen
dort nicht auf der Platte. Jedes Paket trägt seine SHA-256 als Namen, das Ziel prüft sie und die
Zeilen der Datenbanken. Was die Quelle zusätzlich schickt (Caddy-Dateien, Zertifikate), prüft das Ziel
auf Dateinamen und Domains und legt Zertifikate nur an, wo noch keine liegen. Die Aufträge des Umzugs
nimmt ein Server nur vom Hauptserver an und nur, solange dessen Sperre steht (zehn Minuten, jede
Minute erneuert); läuft sie ab oder startet HostDeck dort mitten im Umzug neu, startet die Quelle die
Projekte wieder, und das Ziel entfernt eine halb empfangene Kopie oder hält eine ausgepackte an. Hat die
Quelle losgelassen, ist die Kopie auf dem Ziel die einzige Fassung: Der Hauptserver verwirft sie dann nie
mehr von selbst, sondern lässt sie bestätigen, bis es klappt (Bestätigen startet eine angehaltene Kopie
wieder).
Spielserver eines Panels stoppt und startet HostDeck auch beim Verschieben nie; laufen sie, geht der
Umzug nicht, und Zurück und Abschließen brechen ab, bevor sie etwas ändern. Container fasst ein Umzug nur
an, wenn sie zum Projekt gehören oder als Spielserver des umgezogenen Panels genannt sind; die Namen, die
die Quelle dafür schickt, prüft das Ziel, und es entfernt nur Container, die Ordner der Kopie nutzen.
Systemordner (`/etc`, `/usr`, `/var/lib/docker`, `/var/lib/hostdeck` und andere) löscht es nie.

**Eigene Befehle beim Aktualisieren.** Einen Befehl, der beim Aktualisieren eines Projekts statt
Compose läuft, setzt root am Server (`sudo hostdeck befehl`, über den Socket des Dienstes) oder wer im
Leitstand angemeldet ist, dann nur mit frisch eingegebenem Passwort (nicht älter als eine Minute; am
Notausgang genügt der Link; auch über den Hauptserver für einen Nebenserver). Jedes Setzen, Ändern und
Entfernen steht im Protokoll und geht als eigene Mitteilung hinaus, mit Ort und Adresse; eine spätere
ersetzt keine frühere. Die Datei liegt nur für root lesbar in `/var/lib/hostdeck/befehle/`; HostDeck liest sie
nur, wenn sie root gehört und für niemanden sonst beschreibbar ist. Ausgelöst wird ein Befehl nur mit
Vorschau und Passwort, gebunden an den Stand der Vorschau (Prüfsumme der Datei und Git-Commit). Der
Befehl läuft als Besitzer seines Ordners mit dessen Gruppen, nie als root (außer der Ordner gehört root),
ohne Eingabe, mit knapper Umgebung ohne Zugangsdaten von HostDeck und mit Zeitlimit; danach endet seine
ganze Prozessgruppe. Getragenes Restrisiko: Wer in den Projektordner schreiben kann, bestimmt mit, was
der Befehl tut. Dateien, die er aufruft, müssen deshalb in Git liegen und unverändert sein; kann HostDeck
das nicht prüfen (Git-Ordner abgelehnt, Git nicht lesbar), startet er nicht. Nur für einen Ordner ganz
ohne Git lässt sich beim Setzen ausdrücklich erlauben, dass er trotzdem läuft (`--ohne-git`, im Leitstand
„Auch ausführen, wenn …“). Was diese
Dateien ihrerseits aufrufen, prüft HostDeck nicht; ist der Besitzer in der Gruppe `docker`, hat der Befehl so viel
Macht wie root. Wer das Leitstand-Passwort hat, kann deshalb Befehle mit diesen Rechten ausführen;
das ist bewusst so entschieden, und die Mitteilung bei jeder Änderung macht es sichtbar. Beim Verschieben und Zurückspielen kommt der Befehl mit und gilt sofort (wie die
Compose-Datei, siehe „Verschieben vertraut der Quelle“); Protokoll und Mitteilung nennen die Ankunft.

**Wenn ein Nebenserver übernommen ist.** Wer root auf einem Nebenserver hat, erreicht den Hauptserver über
HostDeck nur über die Antworten auf dessen Aufträge (zum Git-Zugang siehe unten). Was der Leitstand davon an den Browser weiterreicht, ist auf Daten
und Dateien beschränkt: nur JSON, NDJSON, Event-Stream oder eine Datei zum Herunterladen, nie eine Seite
oder ein Skript, kein Cookie und keine Umleitung, immer mit `Content-Security-Policy: sandbox`. Links aus
Hinweisen und Ereignissen führen nur auf Seiten des Leitstands. Drei Dinge bleiben als getragenes
Restrisiko (Entscheidungen E24 und E25; den Git-Zugang bewusst so gewählt):

- **Mitteilungen.** Nach dem Koppeln liegen auf jedem Nebenserver die Einstellungen der Mitteilungen des
  Hauptservers: der private VAPID-Schlüssel und die Liste der Geräte für Web Push sowie das ntfy-Thema.
  Wer einen Nebenserver übernimmt, kann Mitteilungen im Namen von HostDeck auf deine Geräte schicken. Ein
  Klick darauf öffnet nur Seiten des Leitstands.
- **Git-Zugang.** Gibst du einem Nebenserver den Git-Zugang (Haken beim Koppeln oder **Git-Zugang
  geben**), liegen die SSH-Schlüssel von root samt config, known_hosts und `~/.gitconfig` auch dort.
  Wer den Nebenserver übernimmt, kommt damit überall hin, wohin diese Schlüssel führen: an deine
  Repos etwa bei GitHub und auf jeden Server und Speicher, der sie in `authorized_keys` hat. Steht einer
  davon in `authorized_keys` von root auf dem Hauptserver selbst, öffnet er auch den Hauptserver; das
  erkennt HostDeck, setzt den Haken dann nicht von sich aus und warnt beim Haken, in der Vorschau und
  in der Ausgabe. Der Nebenserver nimmt nur Dateien von root direkt in `~/.ssh` (nie
  `authorized_keys`, `rc` oder `environment`) und `~/.gitconfig` an, überschreibt nichts und nimmt
  Schreibrechte für andere weg. Dieselben Dateien bekommen dort auch die Benutzer unter `/home` mit sudo
  (Gruppe `sudo`, `wheel` oder `admin`), jeder als seine eigenen: Als root könnten sie sie ohnehin lesen, nur
  liegen die Schlüssel damit auch ohne sudo-Passwort offen, wenn jemand ihr Konto übernimmt.
  Die Übergabe unter **Server › Name** verlangt jedes Mal das
  Leitstand-Passwort. Jede Übergabe steht auf beiden Servern im Protokoll und geht als Mitteilung
  hinaus. Entkoppeln nimmt die Schlüssel nicht wieder weg. Wer das alles vermeiden will, lässt den
  Haken weg und legt auf dem Nebenserver einen eigenen Schlüssel an (etwa einen Deploy-Key je Repo).
- **Verschieben vertraut der Quelle.** Ein Projekt bringt seine Compose-Datei mit, samt Rechten wie
  `privileged` und Ordnern des Hosts, seinen eigenen Befehl beim Aktualisieren, dazu Ordner außerhalb des Projektordners und die Namen seiner
  Spielserver. Verschiebst du ein Projekt von einem übernommenen Server, nimmst du den Angreifer mit aufs
  Ziel. Verschiebe deshalb nur von Servern, denen du traust, und sieh dir bei fremden Projekten die
  Compose-Datei an.

**Releases und Updates.** Jede Update-Datei (`.hdu`) ist mit Ed25519 signiert; HostDeck spielt nur
Dateien ein, die zum eingebauten Schlüssel passen. Für das Installationsskript ist die Liste der
Prüfsummen (`SHA256SUMS`) mit demselben Schlüssel signiert und lässt sich mit `ssh-keygen` prüfen:

```
hostdeck namespaces="hostdeck-release" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKWjAPn14E+qo8aDeTH0gzaR/xekPR2T6/z+72464ZaP
```

```bash
ssh-keygen -Y verify -f allowed_signers -I hostdeck -n hostdeck-release -s SHA256SUMS.sig < SHA256SUMS
```

**Keine fremden Dienste.** HostDeck braucht kein Konto und schickt keine Daten an Dritte. Nach
außen spricht es nur, wenn du es auslöst: GitHub für den Hinweis auf neue Versionen (wenn
eingeschaltet) und für restic (mit geprüfter Prüfsumme), die Paketquellen deines Systems für
Leistungstest und Umzug, get.docker.com, wenn Docker fehlt (beim Probe-Umzug, beim Koppeln eines
Nebenservers und mit „Docker einrichten“; das offizielle Skript läuft dort als root und richtet die
Paketquelle von Docker ein, auf Debian testing und unstable nimmt HostDeck stattdessen Debians eigene
Pakete), die Paketquelle von Caddy (dl.cloudsmith.io), wenn Caddy fehlt (beim Umzug, beim Koppeln
eines Nebenservers und mit „Caddy einrichten“; ihr Schlüssel muss den festen Fingerabdruck haben, sonst
installiert HostDeck nichts), und für Mitteilungen aufs Handy den Push-Dienst deines Browsers (Web Push,
Inhalt verschlüsselt). Geekbench lädt Ergebnisse nur hoch, wenn du es ausdrücklich dazunimmst.

**Testprogramme im Leistungstest.** PassMark PerformanceTest und Geekbench lädt HostDeck nur auf
Wunsch und nur in der geprüften Fassung: Die SHA-256 jeder Datei (auch der zwei ncurses-Pakete aus
Debian 12 für PassMark) steht im Programm, Downloads gehen nur über HTTPS, und eine Datei mit anderer
Prüfsumme wird nicht gestartet. Archive prüft das Skript vor dem Entpacken auf Pfade außerhalb des
Programmordners und auf Verweise. Gestartet werden beide nie als root, sondern als `nobody` ohne
Gruppen, Capabilities und neue Rechte, mit leerer Umgebung; PassMark zusätzlich in einem eigenen
Netz-Namensraum ohne Netz (wo der Server das nicht erlaubt, steht das beim Ergebnis). Die
Programme liegen in `/var/cache/hostdeck/leistungstest/`, lesbar, aber nur für root beschreibbar.
