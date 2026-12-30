# HostDeck: Handbuch

Wie HostDeck auf dem Server arbeitet, Seite für Seite und Befehl für Befehl. Installieren,
Aktualisieren und Entfernen stehen im [README](../README.md).

## Die Dienste

`sudo hostdeck einrichten` (das Installationsskript ruft es auf) legt das Programm nach
`/usr/local/lib/hostdeck/hostdeck` (danach heißt der Befehl überall einfach `hostdeck`), die Daten
nach `/var/lib/hostdeck`, einen eigenen Benutzer `hostdeck-web` und zwei systemd-Dienste an:

- `hostdeck-dienst` läuft als root und macht die eigentliche Arbeit. Er hat keinen Netzwerk-Port, nur
  einen Unix-Socket. Er erfasst den Server jede Nacht um 03:30 neu und auf Knopfdruck im Leitstand.
- `hostdeck-web` läuft als `hostdeck-web` in einer systemd-Sandbox, liefert die Seite aus und reicht Anfragen
  an den Dienst weiter. Er darf keine Netzwerkverbindungen aufbauen, nicht in Docker, Caddy,
  `/root`, `/home` oder `/var/lib/hostdeck` schauen und nichts schreiben außer seinem Socket.

Erneut aufgerufen bringt `einrichten` eine neue Version an ihren Platz und lässt Daten, Passwörter und
Freischaltung, wie sie sind. Gibt es noch keine Bestandsaufnahme, macht `einrichten` die erste.
Entfernen geht mit `sudo hostdeck deinstallieren` (siehe README).

Von außen ist der Leitstand erst erreichbar, wenn du ihn über Caddy freischaltest (siehe unten).
Bis dahin, und später als Notfallzugang, öffnest du ihn über den **Notausgang**:

```bash
sudo hostdeck notausgang
```

Es erscheinen ein `ssh`-Befehl für den PC und eine Adresse für den Browser. Der
Link gilt zwei Minuten und nur einmal. Danach bleibt die Seite angemeldet, solange du sie nutzt:
nach 30 Minuten ohne Aktivität oder spätestens nach 12 Stunden ist Schluss. Beenden mit Strg+C.

## Leitstand-Passwort

`einrichten` fragt beim ersten Mal nach einem Passwort für den Leitstand: Es schlägt eines vor
(vier Gruppen aus je fünf Zeichen, ohne leicht verwechselbare wie l und 1), oder du gibst ein
eigenes ein (mindestens 12 Zeichen). Ändern oder neu festlegen, auch wenn du es vergessen hast:

```bash
sudo hostdeck passwort
```

Das meldet alle ab. Mit dem Passwort meldest du dich im Browser an, über den Notausgang ohne Link
und später auch von außen. Nach fünf falschen Passwörtern in 15 Minuten ist Anmelden von dieser
Adresse aus 15 Minuten gesperrt; bei sehr vielen Fehlversuchen insgesamt nimmt der Leitstand nur
noch alle zehn Sekunden einen Versuch an (der Notausgang ist davon ausgenommen). Bevor du die
Auswahl speicherst oder ein Update einspielst, fragt der Leitstand das Passwort noch einmal ab;
das gilt dann fünf Minuten. Wer mit dem Link vom Notausgang hereinkommt, hat root schon bewiesen
und wird nicht gefragt. Oben rechts siehst du, wie du angemeldet bist, und kannst dich abmelden,
auch überall auf einmal.

Das **Protokoll** im Leitstand zeigt jede Anmeldung, jeden Fehlversuch, jede Sperre
und jede Änderung mit Zeit und Adresse. Es liegt in `/var/lib/hostdeck/protokoll.jsonl` und hält etwa
die letzten 2 MB. Passwörter stehen nie darin, auch keine falschen.

## Leistungstest

Unter Überwachung > Leistungstest misst HostDeck, was der Prozessor des Servers leistet: Sysbench mit
einem und mit allen Threads, dazu Steal-Time mit mpstat und vmstat. Zwei Testprogramme kannst du
dazunehmen; beide sind aus, bis du sie anhakst:

- **PassMark CPU Mark** (PassMark PerformanceTest 11.0 Build 1004) liefert dieselbe Kennzahl wie
  cpubenchmark.net, dazu den Wert für einen Kern. Der CPU-Test dauert gut eine Minute und lädt nichts
  hoch. cpubenchmark.net zeigt den ganzen Prozessor; ein VPS hat nur einen Teil davon, der Wert hier
  ist deshalb meist kleiner. Beim ersten Mal lädt das Skript PassMark von passmark.com und die zwei
  Bibliotheken libncurses5 und libtinfo5 aus Debian 12 von debian.org (zusammen rund 6 MB). Die
  Bibliotheken liegen nur im Ordner von PassMark, am System ändert sich nichts. Läuft auf x86_64 und
  ARM64; ARM64 ist bisher nur unter Emulation geprüft, nicht auf echter Hardware.
- **Geekbench 7** (7.1.0) lädt das Ergebnis öffentlich auf browser.geekbench.com hoch. Kostenlos ist
  es nur für private Nutzung; für einen Server einer Firma verlangt Primate Labs eine Lizenz für
  Geekbench Pro. Geekbench 7 braucht x86_64 und 4 GB Arbeitsspeicher und belegt heruntergeladen gut
  1 GB (Download 485 MB). Punkte von Geekbench 6 und 7 lassen sich nicht vergleichen; ältere
  Ergebnisse stehen deshalb mit „GB 6“ in der Liste.

HostDeck lädt beide nur in der geprüften Fassung: Die Prüfsummen stehen im Programm. Hat PassMark oder
Primate Labs inzwischen eine neue Fassung veröffentlicht, passt die Prüfsumme nicht mehr. Dann startet
HostDeck das Programm nicht, sagt das beim Ergebnis, und der Test läuft ohne es weiter; die neue Fassung
kommt mit einem Update von HostDeck. Beide laufen als Benutzer `nobody`, PassMark zusätzlich ohne Netz, wo
der Server das erlaubt. Die Programme liegen in `/var/cache/hostdeck/leistungstest/`; unter Leistungstest kannst du sie mit
„Entfernen …“ wieder löschen, der nächste Test lädt sie dann neu. Geekbench 6 aus HostDeck 1.0 räumt
HostDeck nach dem Update selbst weg (rund 480 MB).

Dahinter steckt ein eingebettetes `benchmark.sh`; fehlende Pakete (sysbench, sysstat, …) installiert
es mit apt-get. Ergebnisse und ZIP mit allen Rohdaten liegen in `/var/lib/hostdeck/leistungstest/`, bis
du sie löschst. Im Terminal:

```bash
sudo hostdeck leistungstest [--mit-passmark] [--mit-geekbench] [--sekunden 120]
```

**PassMark-Ergebnis selbst hochladen (freiwillig).** HostDeck lädt bei PassMark nie etwas hoch. Wer
seinen Server bei PassMark eintragen möchte, startet das heruntergeladene PassMark nach einem Test mit
PassMark von Hand (auf ARM64 heißt die Datei `PerformanceTest_Linux_ARM64`):

```bash
cd /tmp
PM=/var/cache/hostdeck/leistungstest/PassMark-PerformanceTest-11.0.1004
sudo -u nobody env LD_LIBRARY_PATH=$PM/lib $PM/PerformanceTest_Linux_x86-64
```

Hochladen geht dort erst, wenn alle Tests gelaufen sind: erst `A` (alle Tests, auch Speicher, einige
Minuten), dann `U`. PassMark nimmt hochgeladene Ergebnisse in seine Sammlung auf, aus der
cpubenchmark.net seine Werte bildet. Strg+C beendet das Programm.

## Tuning

Unter Überwachung > Tuning steuert HostDeck das eingebettete `tune.sh` (vps-tune 2.3.0-lean): den
Ist-Zustand lesen, ein Preset (mixed, throughput, safe) mit Schaltern in der Vorschau ansehen und
anwenden, den CPU-Vorrang einzelner Dienste setzen und alles zurücknehmen. Vor jeder Änderung
sichert das Skript den Originalwert. Bootparameter wie `mitigations=off` wirken erst nach einem
Neustart; dann bietet die Seite ihn an. Anwenden, Zurücknehmen, CPU-Vorrang und Neustart fragen
dein Passwort. Im Terminal:

```bash
sudo hostdeck tuning status
sudo hostdeck tuning vorschau mixed
sudo hostdeck tuning anwenden mixed
sudo hostdeck tuning zuruecknehmen
```

Beim Umzug ziehen die Dateien von vps-tune nicht einzeln mit. Der neue Leitstand kennt aber das
Tuning des alten Servers und bietet es unter Überwachung > Tuning mit Vorschau an, ebenso den
CPU-Vorrang je Dienst.

## Updates im Leitstand

Unter **Einstellungen > Updates** lädst du eine neue Version hoch: eine Datei, die auf `.hdu` endet, mit `amd64`
oder `arm64` im Namen, je nach Server. HostDeck prüft die Signatur (nur Dateien, die mit dem Schlüssel
der Releases unterschrieben sind), ob die Datei zum Server passt und dass es eine andere Version ist.
Dann legt es die laufende Version als `hostdeck.alt` beiseite, spielt die neue ein und startet beide
Dienste neu. Antwortet die neue Version nicht innerhalb einer Minute, kommt die alte zurück. Die
Seite zeigt den Fortschritt und meldet sich danach von selbst; angemeldet bleibst du dabei.
Während eines Backups oder einer Bestandsaufnahme geht kein Update.

Alles, was etwas tut (Backup, Probelauf, Zurückspielen, Dienste starten, Bestandsaufnahme,
Einrichten), nimmt dieselbe Sperre: Es läuft immer nur eins davon, und der Leitstand zeigt, was
gerade läuft. Bricht ein Backup durch einen Absturz oder Neustart ab, startet der Dienst die
gestoppten Container wieder (außer nach dem „letzten Lauf“ für den Umzug). `hostdeck serve` ist auf
einem eingerichteten Server nicht mehr nötig und verweist auf den Notausgang.

Auf derselben Seite schaltest du den Hinweis auf neue Versionen an oder aus. Ist er an, fragt
HostDeck einmal am Tag bei GitHub nach dem neuesten Release; GitHub sieht dabei nur die Adresse des
Servers und die Version. Eingespielt wird nie von selbst.

## Eigener Befehl beim Aktualisieren

Manche Projekte bringen ihr eigenes Setup-Skript mit, das mehr tut als Images holen und neu starten.
Für so ein Projekt legst du einen eigenen Befehl fest; beim **Aktualisieren** im Leitstand läuft dann
dieser Befehl statt Compose.

**Im Leitstand:** Auf der Seite des Projekts in der Karte **Version** auf **Eigener Befehl …** (oder bei
einem schon gesetzten Befehl auf **Ändern …**). Dort trägst du Befehl, Ordner (leer: der
Compose-Ordner) und Zeitlimit ein; **Prüfen** zeigt, als wer und wo er laufen wird, und warnt, wenn
das root ist oder der Benutzer Docker benutzen darf. **Speichern** verlangt dein Leitstand-Passwort
frisch (nicht älter als eine Minute; am Notausgang genügt der Link), denn der Befehl läuft mit den
Rechten des Projektordners. Jede Änderung steht im Protokoll und kommt als eigene Mitteilung.
**Entfernen …** stellt das Projekt wieder auf Compose.

**Am Server** geht dasselbe mit:

```bash
sudo hostdeck befehl neko --setzen 'bash setup.sh --no-cache'
sudo hostdeck befehl neko --setzen 'bash setup.sh' --ordner /opt/neko/docker --zeitlimit 90m
sudo hostdeck befehl neko               # zeigen
sudo hostdeck befehl                    # alle zeigen
sudo hostdeck befehl neko --entfernen   # wieder Compose
```

Der Befehl liegt in `/var/lib/hostdeck/befehle/<projekt>.json` (nur root). Jedes Setzen, Ändern und
Entfernen steht mit Wortlaut im Protokoll und geht als Mitteilung hinaus, mit Ort und Adresse. Er läuft
nur beim Aktualisieren, nie beim Starten oder nach einem Neustart.

**Git holt HostDeck selbst.** Liegt der Projektordner in Git, holt die Vorschau die neuen Commits und
zeigt sie mit den geänderten Dateien. Beim Start spult HostDeck Git genau auf diesen Stand vor (nur
ohne Zusammenführen) und führt dann den Befehl aus. Ein `git pull` im Befehl ist deshalb unnötig; es
holte auch Commits, die nach der Vorschau kamen. Hat der Ordner nicht committete Änderungen, bleibt Git,
wie es ist, und der Befehl läuft auf dem jetzigen Stand. Ruft der Befehl eine Datei im Projekt auf (etwa
`setup.sh`), muss sie in Git liegen und unverändert sein, sonst startet nichts. Das gilt auch, wenn
HostDeck Git dort nicht prüfen kann: Lehnt es den Git-Ordner ab (etwa wegen eines Eintrags in
`.git/config`, der beim Aufruf von Git ein Programm starten würde), startet nichts. Liegt der Ordner gar
nicht in Git, startet so ein Befehl nur, wenn du das beim Befehl erlaubt hast (im Leitstand „Auch
ausführen, wenn der Projektordner nicht in Git liegt“, am Server `--ohne-git`); dann prüft HostDeck
die Datei nicht, und die Vorschau sagt das.

**Wie er läuft.** Im Ordner des Befehls (Standard: der Compose-Ordner; er muss im Projektordner liegen)
als Besitzer dieses Ordners mit dessen Gruppen, mit `/bin/bash -c`, ohne Eingabe und mit knapper Umgebung
(`PATH`, `HOME`, `LANG`, `LC_ALL`), höchstens 45 Minuten (einstellbar bis 3 Stunden). Ist der Besitzer in der
Gruppe `docker`, darf der Befehl Docker nutzen; die Vorschau sagt es. Die ganze Ausgabe liegt zusätzlich
in `/var/lib/hostdeck/aktualisieren/ausgabe-<projekt>-<zeit>.log` (die letzten fünf).

**Vorher und nachher.** Vorher legt HostDeck die laufenden Images und den Git-Stand als Rückfall
beiseite. Danach legt es Dienste neu an, die noch mit dem alten Image laufen oder stehen, und prüft alle
Dienste, die vorher liefen (laufen, bleiben ruhig, Healthcheck grün, Domains antworten wie vorher).
Scheitert der Befehl oder die Prüfung, kommen Images und Git von selbst zurück; geht das nicht ganz,
sagt HostDeck genau, was offen ist. **Zurück auf vorher** geht danach wie sonst. Was der Befehl sonst
ändert (Dateien außerhalb von Git, Volumes, Datenbanken, Pakete), bleibt; mach vor heiklen Änderungen ein
Backup.

**Backup und Verschieben.** Der Befehl eines Projekts kommt im Backup mit. Beim Zurückspielen und beim
Verschieben legt HostDeck ihn drüben wieder an, und er gilt dort sofort. Herkunft und Wortlaut stehen in
der Vorschau des Aktualisierens, im Protokoll und als Mitteilung (nach dem Zurückspielen, sobald der
Dienst dort läuft). Einen dort am Server gesetzten Befehl ersetzt er nicht. Ein Ziel mit älterem HostDeck nimmt ihn nicht an; die Vorschau
des Verschiebens sagt das.

## Prüfung

**Prüfung** sucht nach Problemen, die schon länger da sind und erst später wehtun. Die Überwachung meldet, was
jetzt nicht geht; die Prüfung meldet, was beim nächsten Neustart, beim nächsten Aktualisieren oder beim nächsten
Zertifikat schiefgeht. HostDeck prüft nach jeder Bestandsaufnahme (also jede Nacht), nach Änderungen an Domains,
nach dem Aktualisieren von Projekten, kurz nach dem Einspielen einer neuen Version und mit **Jetzt prüfen**.
Prüfen liest nur.

| Was | Was HostDeck findet | Knopf |
|---|---|---|
| Caddy kann mit dem Caddyfile starten | Tippfehler, eine fehlende Datei oder eine, die Caddy nicht lesen darf: Nach einem Neustart startet es nicht mehr | |
| Caddy läuft mit dem Caddyfile von der Platte | Die Datei wurde geändert, aber nie geladen | **Neu laden …** |
| Domains zeigen auf diesen Server | Der DNS-Eintrag fehlt oder zeigt woanders hin | |
| Domains führen zu festen Adressen | Caddy leitet zur internen Adresse eines Containers, die sich beim Neuanlegen ändert | |
| Caddy und Docker starten mit dem Server | Der Dienst läuft, ist aber nicht eingeschaltet | **Einschalten …** |
| Container starten nach einem Server-Neustart | Einem laufenden Container fehlt die Neustart-Regel | **Neustart-Regel setzen …** |
| Compose-Dateien sind da und lesbar | Ordner oder Datei fehlt, oder Compose versteht sie nicht (das nur bei laufenden Projekten) | |
| Datenbanken speichern an einem festen Ort | Daten liegen im Container oder in einem Volume ohne Namen | |
| HostDeck kommt an den Quelltext | Git erreicht die Gegenstelle nicht oder darf nicht | |
| Container dürfen die Projektdateien lesen | Dateien aus Git, die nur ihr Besitzer lesen darf (Fehler 403) | **Rechte richten …** |
| Paketquellen gibt es noch | Eine Quelle von apt bietet nichts mehr an, `apt update` scheitert; oder die Ausgabe von Debian oder Ubuntu ist ausgelaufen | **Quelle abschalten …** (nie für die Quellen des Systems) |

Unter jedem Befund steht, was er bedeutet, und bei denen ohne Knopf unter **So behebst du es** die Handgriffe
mit Befehl zum Kopieren. Ein Knopf zeigt immer erst eine Vorschau und verlangt das Leitstand-Passwort. Nach
**Neu laden …** fragt HostDeck alle Seiten ab; antwortet eine schlechter als vorher, bekommt Caddy den alten Stand
zurück. Alles andere steht danach unter **Zuletzt behoben** und lässt sich dort mit **Zurücknehmen …** wieder
umstellen; was sich seitdem geändert hat, bleibt dabei, wie es ist. HostDeck schreibt dabei weder in dein Caddyfile noch in Compose-Dateien und löscht nichts. Eine
Neustart-Regel, die nur am Container steht, fehlt nach dem nächsten Neuanlegen wieder; trag sie deshalb auch in
der Compose-Datei ein (die Vorschau sagt das).

Befunde zählen in der Seitenleiste bei ihrem Thema und stehen unter „Braucht dich“. Ist etwas gewollt, nimmt es
**Bewusst so lassen** heraus. War es zwischendurch in Ordnung und tritt neu auf, meldet es sich wieder. Punkte, die
HostDeck auf einem Server nicht prüfen kann, stehen mit Grund als „nicht geprüft“ da, etwa ein Caddyfile mit
Variablen aus der Umgebung (`{$NAME}`), deren Werte nur der Caddy-Dienst kennt. „Nur zum Teil“ heißt: Eine
Gegenstelle antwortete gerade nicht; was HostDeck dort zuletzt fand, bleibt stehen. Welche Container Datenbanken
sind und was der Server beim Start selbst startet, weiß HostDeck aus der letzten Bestandsaufnahme. Dateien, deren
Name nach einem Geheimnis klingt (`.env`, `token.js`), bleiben gesperrt und stehen nicht als Problem da. Domains hinter Cloudflare und
solche, die auf eine private Adresse zeigen (VPN), gelten als gewollt. Einmal-Jobs, gerade erst gestartete
Container und Spielserver eines Panels meldet HostDeck nicht. Bei Nebenservern
wählst du erst oben in der Seitenleiste den Server.

## Zugang von außen (Freischalten über Caddy)

Läuft auf dem Server Caddy als systemd-Dienst mit einem Caddyfile, kann `hostdeck` den Leitstand unter
einer eigenen Adresse freischalten, etwa `hostdeck.example.de`. Danach öffnest du ihn dort mit dem
Leitstand-Passwort, auch am Handy und ohne SSH. Vorher braucht die Adresse beim DNS-Anbieter einen
A-Eintrag auf den Server, wie deine anderen Subdomains; gibt es auch einen AAAA-Eintrag, muss er
ebenfalls auf den Server zeigen.

Im Leitstand unter **Einstellungen > Zugang von außen**: Adresse eingeben, „Prüfen“ zeigt, ob sie auf diesen
Server zeigt und was sich an Caddy ändert, „Freischalten“ macht es nach einer Bestätigung mit dem
Passwort. Oder am Server:

```bash
sudo hostdeck freischalten hostdeck.example.de      # zeigt den Plan und fragt nach
sudo hostdeck freischalten                     # zeigt den Stand
sudo hostdeck freischalten --zuruecknehmen     # wieder nur Notausgang
```

Was dabei geschieht:

- `hostdeck` legt neben dem Caddyfile eine Datei `hostdeck.caddy` an (nur der Eintrag für den Leitstand) und
  hängt ans Ende des Caddyfiles zwei Zeilen an: einen Kommentar und `import hostdeck.caddy`. Sonst ändert
  es am Caddyfile nichts. Bindet das Caddyfile die Datei schon ein (etwa mit `import *.caddy`),
  bleibt es ganz unverändert.
- Caddy reicht die Anfragen an einen Unix-Socket weiter (`/run/hostdeck-caddy/web.sock`), den systemd
  für `hostdeck-web` anlegt und nur der Gruppe von Caddy öffnet. `hostdeck-web` bekommt dafür weiterhin
  keinen Netzwerk-Port.
- Vorher **probt** `hostdeck`, ob die Prüfung taugt: Deine jetzige Konfiguration muss `caddy validate`
  bestehen, und eine Kopie des Caddyfiles mit einem absichtlich kaputten Eintrag muss abgelehnt
  werden. Die Kopie liegt kurz neben dem Caddyfile und wird gleich gelöscht; deine Dateien rührt
  die Probe nicht an. Geht das nicht, schaltet `hostdeck` nicht frei.
- Dann fragt es alle deine Seiten über Caddy ab, legt die alten Fassungen der Dateien in
  `/var/lib/hostdeck/caddy-rueckweg.json` (falls der Server mittendrin ausfällt: der nächste Start des
  Dienstes legt sie zurück), schreibt die Dateien, lässt `caddy validate`
  prüfen, lädt Caddy neu, wartet bis zu zwei Minuten auf das Zertifikat und vergleicht die Seiten
  mit vorher. Lehnt Caddy die Dateien ab, antwortet die neue Seite nicht oder antwortet eine
  andere Seite schlechter als vorher, legt `hostdeck` beide Dateien byte-gleich zurück und lädt Caddy
  wieder; deine Seiten laufen dann wie vorher.
- Wird der Vorgang abgebrochen (Strg+C, Dienst hält an), räumt `hostdeck` trotzdem vollständig auf.
  Läuft Caddy beim Zurücknehmen gerade nicht, nimmt `hostdeck` die Dateien trotzdem heraus.
- Von außen gilt nur das Passwort. Einmal-Links vom Notausgang gelten dort nie, und eine Anmeldung
  gilt nur an dem Eingang, an dem sie entstand. Die Bremsen zählen je Besucher (bei IPv6 je
  /64-Netz), damit Fremde den Besitzer nicht aussperren können; von einer Adresse, von der zuletzt
  das richtige Passwort kam, gilt die Bremse für alle nicht. Nach fünf falschen Bestätigungen ist
  die Anmeldung beendet. Der Notausgang bleibt immer, und durch ihn kommt nur root oder wer
  `sudo hostdeck notausgang` aufgerufen hat.

Zurücknehmen geht im Leitstand auf derselben Seite oder mit `--zuruecknehmen`, mit derselben
Prüfung. `einrichten` (auch bei einem Update) behält die Freischaltung; `deinstallieren`
nimmt sie vorher zurück. Alles steht im Protokoll.

`sudo hostdeck einrichten` fragt beim ersten Einrichten gleich nach der Adresse und schaltet frei; mit
`n` geht das auch später.

## Backup im Leitstand

Als Dienst sichert `hostdeck` auf dem Server selbst, in `/var/lib/hostdeck/backup` (ein restic-Repository,
verschlüsselt mit dem Backup-Passwort). Im Leitstand unter **Backup**:

- **Probelauf** zeigt, was ein Backup tun würde; er stoppt nichts und sichert nichts.
- **Backup erstellen** (mit dem Leitstand-Passwort bestätigen) prüft erst den Platz: Es muss
  reichen, und 2 GB bleiben frei. Dann stoppt `hostdeck` jedes Projekt kurz, sichert es und startet es
  wieder. Die Ausgabe erscheint live; Fragen des Laufs, etwa „Spielserver im Panel
  stoppen“, kommen als Knöpfe. **Abbrechen** startet gestoppte Container gleich wieder. Schließt du
  den Browser, läuft der Lauf weiter.
- Auf dem Server bleiben die letzten **zwei gültigen** Backups; ältere gibt `hostdeck` nach jedem
  gültigen Lauf frei.
- **Herunterladen** (mit Bestätigung) liefert den ganzen Backup-Ordner als **eine Datei**
  (`hostdeck-backup-<server>-<datum>.tar`). Sie entsteht beim Lesen, braucht also keinen zusätzlichen
  Platz. Bricht der Download ab, setzt der Browser ihn fort, solange sich das Backup nicht geändert
  hat. Während des Downloads startet kein anderer Lauf. Jeder Download steht im Protokoll.

Das **Backup-Passwort** legt `sudo hostdeck einrichten` beim ersten Mal an und zeigt es einmal; du
bestätigst mit „ja“, dass du es notiert hast. Vorher startet kein Backup.

```bash
sudo hostdeck backup-passwort             # anlegen oder bestätigen, falls noch offen
sudo hostdeck backup-passwort --zeigen    # noch einmal anzeigen
```

Im Leitstand steht es unter **Backup › Backup-Passwort** (für einen Nebenserver unter **Server ›
Name**). Anzeigen verlangt dein Leitstand-Passwort jedes Mal neu, wenn die letzte Eingabe älter als
eine Minute ist; am Notausgang genügt die Anmeldung per Link. Das Passwort bleibt verdeckt, bis du
„Backup-Passwort anzeigen“ wählst, und verschwindet nach einer Minute wieder; die Antwort landet nicht
im Browser-Cache. Jedes Anzeigen steht im Protokoll des Servers und geht als Mitteilung hinaus. Gibt es
noch keins, legt „Anlegen und anzeigen“ eins an (nur solange im Backup-Ordner nichts liegt); „Ich habe
es notiert“ ersetzt dann das „ja“ am Server.

Wer das Leitstand-Passwort kennt, kann damit also auch jedes heruntergeladene oder ältere Backup öffnen.
Das ist bewusst so (Entscheidung E22): Ein Passwort, das man nur am Server wiederfindet, war für mehrere
Server zu umständlich.

Zum Öffnen der heruntergeladenen Datei: entpacken, dann `restic -r hostdeck-backup snapshots` mit dem
Backup-Passwort. Die Ausgabe jedes Laufs liegt zusätzlich in `/var/lib/hostdeck/laeufe/` (die letzten 30).

**Server neu aufsetzen und das heruntergeladene Backup zurückspielen** (etwa nach einer
Neuinstallation desselben Servers; der Probe-Umzug geht dann nicht, weil der alte Server als Quelle
fehlt). Im Leitstand gibt es dafür noch keinen Knopf; auf der Kommandozeile geht es so:

```bash
sudo apt install curl                       # auf einem frischen Debian fehlt es oft
curl -fsSL https://get.docker.com | sudo sh # Docker, falls es fehlt
# Programm aus dem Release (hostdeck-VERSION-linux-ARCH, als ./hostdeck) und die
# heruntergeladene Backup-Datei auf den Server kopieren, dann:
chmod +x hostdeck
tar xf hostdeck-backup-<server>-<datum>.tar           # ergibt den Ordner hostdeck-backup
sudo ./hostdeck restore --repo "$PWD/hostdeck-backup" # fragt nach dem Backup-Passwort, zeigt den Plan, dann „ja“
sudo ./hostdeck einrichten                            # Leitstand als Dienst
sudo hostdeck passwort                                # Leitstand-Passwort
sudo hostdeck freischalten <leitstand-adresse>        # übernimmt die zurückgespielte Leitstand-Datei von Caddy
```

`hostdeck restore` legt die Projekte an, spielt Dateien und Datenbanken ein, installiert Caddy samt
Konfiguration und Zertifikaten und startet, was beim Backup lief. Bricht ein Schritt ab (etwa ein
Image ließ sich nicht laden), startest du `hostdeck restore` einfach noch einmal: Es frischt dann nur auf.
Was im Archiv liegt (`/etc`, `/root` und Ähnliches), kommt nicht von selbst zurück. Der Leitstand
steht danach wieder auf „Umzug geplant“; im Alltag schaltest du das unter Umzug mit „Umzug absagen“
um.

## Mehrere Server

Ein Leitstand kann weitere Server mitführen. Der Server, auf dem du ihn öffnest, ist der
**Hauptserver**; jeder gekoppelte heißt **Nebenserver**. Unter **Server** stehen alle mit Verbindung,
Prozessor, Arbeitsspeicher, Platte, Zahl der Projekte und Version, neben dem Namen die Zahl seiner
Warnungen; ein Klick zeigt einen im Einzelnen, samt seiner Warnungen (mit Weg zu ihrer Seite) und
seinem Backup-Passwort. Antwortet ein Nebenserver nicht, steht
das oben und unter „Braucht dich“, mit den Werten seines letzten Stands.

**Einen Server bedienen:** Ganz oben in der Seitenleiste steht der Server, den der Leitstand gerade
bedient, mit Name und Rolle. Ein Klick darauf (oder Pfeil nach unten) öffnet die Liste aller Server;
dort wechselst du, und **Server verwalten** führt zu Server. Bedienst du einen Nebenserver, ist der Kopf
farbig abgesetzt. Haben die anderen Server Warnungen, trägt der Kopf ihre Zahl, und die Liste nennt sie
je Server. Gewählt ist ein Server für alle Seiten dieses Tabs: Projekte starten,
stoppen und ihre Logs lesen, Backup und Auswahl (jeder Server sichert für sich, mit eigenem
Backup-Passwort), Überwachung, Leistungstest, Tuning, Sicherheit, Prüfung, Speicherplatz und Grenzen gelten
dann für ihn, und ein Band oben auf jeder Seite sagt es. Jeder Auftrag geht über den Hauptserver an den
Nebenserver; auf dem Hauptserver steht im Protokoll, wer ihn ausgelöst hat, auf dem Nebenserver, was
geschah. Nicht erreichbare Server lassen sich nicht wählen. Was nur den Leitstand betrifft
(Darstellung, Zugang von außen, Umzug mit dem Lotsen, Server koppeln, Geräte und ntfy für
Mitteilungen), gilt immer für den Hauptserver. Ein Backup eines Nebenservers lädst du genauso herunter;
es fließt durch die Verbindung über den Hauptserver.

**Mitteilungen und Herzschlag:** Geräte und ntfy richtest du einmal am Hauptserver ein; jeder
Nebenserver schickt seine Mitteilungen an dieselben Geräte. Den Herzschlag dagegen richtet jeder Server
für sich ein, weil jeder eine eigene Adresse beim Dienst braucht: Wähle oben in der Seitenleiste den
Nebenserver und richte unter **Überwachung › Mitteilungen** (Weitere Wege) seinen Herzschlag ein. Sonst merkt niemand, wenn ein
Nebenserver ganz ausfällt, während auch der Hauptserver weg ist.

**Alle Server zusammen:** Die Übersicht zeigt unter „Server und ihre Projekte“ eine Spalte je Server
mit Zustand, Auslastung und Projekten; **Projekte auf …** wechselt dorthin. Unter Projekte und Domains
stehen nach dem gewählten Server die anderen, je Server eine Gruppe mit Zustand. Unter Projekte hat
jede Zeile dort **Starten**, **Stoppen**, **Neu starten** und **Logs**, ohne dass du den Server wechselst:
Es kommt dieselbe Vorschau wie bei diesem Server, ausgeführt wird auf dem anderen. Die Spielserver eines
Panels bedienst du weiter im Panel; mehr, etwa die Einstellungen eines Projekts, geht, sobald du den
Server bedienst. Das Protokoll zeigt die Einträge aller erreichbaren Server mit
dem Namen des Servers und lässt sich nach Server filtern.

**Warnungen:** Die Abzeichen der Seitenleiste zählen nur den bedienten Server, jede Warnung bei ihrem
Thema: Projekte (Container aus, Neustarts, „unhealthy“, Docker), Domains (Erreichbarkeit,
Zertifikate), beide auch mit dem, was die **Prüfung** findet, Überwachung (Arbeitsspeicher, Prozessor, Steal, Neustart nach dem Tuning),
Speicherplatz, Backup (Alter des Backups, Warnungen der Bestandsaufnahme, Auswahl), Sicherheit,
Einstellungen (neue Version) und Server (Verbindung und Version der Nebenserver; die gehören zum
Hauptserver und zählen dort, auch wenn du einen Nebenserver bedienst). Die Warnungen der
anderen Server zählen oben an der Server-Wahl und in der Serverliste. Die Glocke und „Braucht dich“
sammeln die Warnungen aller Server, die Glocke je Server als Gruppe; ihre Zahl ist die Summe der
Abzeichen plus die der anderen Server. Ein Klick auf eine Warnung eines anderen Servers wechselt dorthin
und öffnet ihre Seite. Speicherplatz vergleicht oben die Platten, unter Updates steht die Version je
Server.

**Docker einrichten:** Antwortet auf einem Server Docker nicht (etwa weil es beim Koppeln keinen Weg ins
Internet gab oder jemand den Dienst gestoppt hat), steht in seiner Spalte der Übersicht „Docker antwortet
dort nicht.“ (oder „Dort fehlt Compose.“) mit dem Knopf **Docker einrichten**; für den bedienten Server steht er auch unter
Projekte. Nach einer Vorschau und dem Leitstand-Passwort richtet HostDeck es dort ein wie beim Koppeln;
die Ausgabe läuft im Dialog mit, das Ergebnis steht im Protokoll, und für den bedienten Server erfasst
HostDeck danach neu. Projekte, Dateien und Einstellungen bleiben, wie sie sind. Startet Docker, kommen
Projekte mit Neustart-Regel (`restart: always` oder `unless-stopped`) von selbst wieder, die anderen
bleiben aus. Scheitert das Skript von get.docker.com, nimmt HostDeck die Paketquelle wieder heraus,
die es angelegt hatte, damit `apt update` weiter geht.
Ohne Docker mit Compose lassen sich keine Projekte auf den Server verschieben.

**Caddy einrichten:** Läuft auf einem Server kein Caddy als Dienst, zeigt seine Seite **Domains** den
Knopf **Caddy einrichten** (für einen Nebenserver erst den Server oben wählen). Nach einer Vorschau und dem
Leitstand-Passwort installiert HostDeck Caddy aus der offiziellen Paketquelle von Caddy (der Schlüssel
der Quelle wird am Fingerabdruck geprüft), gibt dem Caddyfile die geordnete Form (`import sites/*.caddy`,
eine Datei je Domain) und startet den Dienst, auch für jeden Neustart. Ersetzt wird nur die
Begrüßungsseite, die das Paket mitbringt; ein Caddyfile mit eigenen Einträgen bleibt, wie es ist, und
lässt sich auf derselben Seite ordnen. Ist Caddy installiert, aber aus, prüft HostDeck seine
Konfiguration und startet es. Lauscht auf Port 80 oder 443 schon etwas anderes (etwa nginx oder
Traefik), richtet HostDeck Caddy nicht ein, damit die Seiten dort weiterlaufen. Ohne Caddy ziehen keine
Domains mit Projekten auf den Server; die Vorschau beim Verschieben sagt das vorher.

**Projekte verschieben:** Jedes Compose-Projekt lässt sich von einem Server auf einen anderen
verschieben, nur wenn du es anstößt: unter **Projekte** im Menü „…“ einer Zeile mit **Auf anderen Server
verschieben …**, für mehrere auf einmal über die Auswahl (**Verschieben …**) oder in der Übersicht, indem
du ein Projekt auf die Spalte eines anderen Servers ziehst. Zuerst kommt immer die Vorschau. Sie prüft
Platz (Daten und für die Dauer des Umzugs ihre Kopie), Arbeitsspeicher, Prozessorart, Docker, freie
Ports, Namen von Ordnern, Volumes und Containern auf dem Ziel und Caddy für die Domains (die Domains
erfasst sie dafür auf der Quelle frisch). Caddy muss auf beiden Servern geordnet sein, auf der Quelle
für die Weiterleitung nach dem Umzug. Sie nennt
Projekte, die mit den gewählten zusammenhängen (gemeinsames Netz, Volume oder Ordner) und bietet an,
sie mitzunehmen. Sie schätzt die Pause, zeigt für jede Domain, wohin der DNS-Eintrag zeigt und wie lange
er gilt (TTL; am besten am Tag vorher auf 300 Sekunden stellen), und sagt, was sich nach außen ändert:
Wer direkt über einen Port verbindet (etwa Spieler), erreicht das Projekt unter der neuen Adresse, und
Verbindungen nach außen kommen von dort (Allowlists, SPF).

**Jetzt verschieben** sperrt beide Server (kein Backup, kein Aktualisieren währenddessen), hält die
Projekte auf der Quelle an, sichert Datenbanken zusätzlich als Dump und schickt Ordner, Volumes, Dumps
und Images als einen Strom über den Hauptserver zum Ziel, verschlüsselt mit einem Passwort nur für
diesen Umzug. Auf dem Ziel spielt HostDeck alles zurück, prüft die Zeilen der Datenbanken, startet die
Projekte, legt die Domains in Caddy samt ihren Zertifikaten an und öffnet Ports, die HostDeck dort
geschlossen hielt. Danach bleibt die alte Fassung auf der Quelle angehalten liegen (sie startet auch
nach einem Neustart nicht von selbst), und Caddy dort leitet die Domains zum Ziel weiter. Du stellst nur
noch den DNS-Eintrag um. HostDeck prüft ihn beim zuständigen Nameserver und schaltet die Weiterleitung
ab, wenn die alte Adresse abgelaufen ist (TTL ab der Umstellung). Geht unterwegs etwas schief, entfernt
HostDeck die halbe Kopie und startet die Projekte auf der Quelle sofort wieder. Meldet sich der
Hauptserver zehn Minuten lang nicht oder startet HostDeck auf Quelle oder Ziel mitten im Umzug neu, tun
Quelle und Ziel das von selbst. Hat die Quelle schon losgelassen, ist die Kopie auf dem Ziel die einzige
Fassung, und HostDeck verwirft sie nicht mehr. Bestätigt das Ziel sie dann nicht gleich (etwa weil es
gerade nicht erreichbar ist), steht der Umzug auf „wartet auf Bestätigung“: HostDeck versucht es im
Hintergrund weiter (erst nach fünf Minuten, dann seltener, höchstens stündlich), startet eine Kopie, die
das Ziel inzwischen angehalten hat, dabei wieder und meldet sich einmal per Mitteilung. Willst du lieber
zurück, geht **Zurück …** auch dann, sobald das Ziel erreichbar ist.

Die Übersicht zeigt unter „Umzüge zwischen Servern“ jeden Umzug mit Ablauf und DNS-Stand. **Zurück …**
hält die neue Fassung an und startet die alte wieder; was die Projekte seit dem Umzug geschrieben haben,
ist dann nicht dabei. **Abschließen …** löscht nach einer Vorschau die Fassung, die nicht mehr läuft,
und die Arbeitsdateien des Umzugs (unter `/var/lib/hostdeck/verschieben/`); nach sieben Tagen erinnert
HostDeck daran. Dein Backup-Passwort braucht ein Umzug nicht, und Backups bleiben, wie sie sind.

**Panel mit Spielservern verschieben:** Ein Panel wie Calagopus mit Wings zieht wie jedes andere
Projekt um, nur auf deinen Klick und immer als Ganzes: Panel, Wings und alle Spielserver mit ihren
Daten. Einzelne Spielserver lassen sich nicht verschieben. Stoppe die Spielserver vorher im Panel;
HostDeck stoppt und startet sie nie selbst, und solange einer läuft, geht der Umzug nicht (**Neu
prüfen** in der Vorschau, sobald sie aus sind). Die Vorschau listet die Spielserver mit ihren Ports,
prüft diese Ports auf dem Ziel und öffnet sie dort, falls HostDeck sie geschlossen hält. Sie sagt, was im
Panel umzustellen ist: Unter Admin › Nodes steht beim Knoten eine Adresse (URL, Public URL, SFTP Host);
ein Name zieht mit seinem DNS-Eintrag mit, eine IP trägst du neu ein. Spielserver, die im Panel an eine
bestimmte Adresse gebunden sind, die es auf dem Ziel nicht gibt, nennt sie mit der Bitte, die Allocation
auf die neue Adresse oder `0.0.0.0` zu stellen. Was das Panel einträgt, liest HostDeck nicht; es sagt,
wo du nachsiehst. Für Spieler ändert sich die Adresse (neue IP, gleicher Port); eine Domain dafür,
auch mit SRV-Eintrag, stellst du auf die neue Adresse um. Nach dem Umzug läuft das Panel auf dem Ziel;
die Spielserver startest du im Panel, Wings legt ihre Container dort neu an und lädt ihre Images. Für
**Zurück …** stoppst du laufende Spielserver auf dem Ziel zuerst im Panel; **Abschließen …** entfernt
die Container der alten Spielserver mit.

**Koppeln mit Passwort** (der Normalfall): **Server › Server hinzufügen**, Name (Kleinbuchstaben,
Ziffern, Bindestriche), Adresse, SSH-Port, Benutzer und Passwort des neuen Servers, dann **Koppeln**
und mit dem Leitstand-Passwort bestätigen. HostDeck meldet sich einmal per SSH an, zeigt den
Fingerabdruck des Servers zum Vergleich, bringt sich selbst dorthin (als Dienst, die Weboberfläche nur
für den Notausgang), legt dort ein eigenes Backup-Passwort an und trägt einen eigenen Schlüssel des
Hauptservers in `/root/.ssh/authorized_keys` ein. Fehlt dort Docker (oder antwortet es nicht), richtet
HostDeck es gleich mit ein: Einen gestoppten Docker-Dienst startet es, fehlt nur Compose, installiert es
nur dieses Plugin nach, sonst installiert es Docker samt Compose mit dem offiziellen Skript von
get.docker.com (ein bis drei Minuten, braucht Internet). Auf Debian testing oder unstable (etwa
„forky/sid“) nimmt es Debians eigene Pakete `docker.io` und `docker-compose`, weil Docker für diese
Fassungen keine Pakete anbietet. Ebenso richtet es Caddy ein, wenn es fehlt (wie bei **Caddy
einrichten**, also nicht, wenn Port 80 oder 443 schon belegt ist); ein schon laufendes Caddy bleibt, wie es
ist. Klappt eins davon nicht, ist der Server trotzdem gekoppelt, und die Ausgabe sagt, wo du es nachholst.
Die Vorschau vor dem Koppeln nennt das. Das Passwort speichert es nirgends.

**Server ohne root-Anmeldung:** Manche Anbieter geben statt root einen Benutzer mit sudo heraus, etwa
`debian` oder `ubuntu`. Trag ihn beim Koppeln als Benutzer ein. Verlangt sudo ein Passwort, nimmt HostDeck
das der Anmeldung; darf der Benutzer kein sudo, sagt es das. Eingerichtet ist danach alles wie auf jedem
anderen Server: HostDeck läuft dort als root, und der Hauptserver meldet sich mit seinem eingeschränkten
Schlüssel bei root an. Das erlaubt sshd meist auch dann, wenn root kein Passwort hat (`PermitRootLogin
prohibit-password`). Sperrt der Server root ganz (`PermitRootLogin no`), bricht das Koppeln ab, bevor sich
etwas ändert. HostDeck stellt SSH nicht selbst um; erlaube auf dem Server nur Schlüssel mit festem Befehl
und kopple noch einmal:

```bash
echo 'PermitRootLogin forced-commands-only' | sudo tee /etc/ssh/sshd_config.d/00-hostdeck.conf
sudo systemctl reload ssh
```

Lässt `AllowUsers` oder `AllowGroups` root nicht zu, nennt HostDeck die Zeile. Am Server selbst stellst du
allen Befehlen `sudo` voran. Private Images holt HostDeck mit der Anmeldung von root: `sudo docker login`,
nicht `docker login`.

**Git-Zugang:** Holt git auf dem Nebenserver Code per SSH, etwa `git pull` von
`git@github.com:…`, braucht root dort dieselben Schlüssel wie hier. Beim Koppeln (mit Passwort
oder mit Befehl) gibt der Haken **Git-Zugang von root mitgeben** dem Nebenserver nach dem Koppeln
die Dateien von root mit: die SSH-Schlüssel samt `.pub` (auch solche, die `~/.ssh/config` mit
`IdentityFile` nennt, wenn sie direkt in `~/.ssh` liegen), `~/.ssh/config`, `~/.ssh/known_hosts` und
`~/.gitconfig`. `authorized_keys` geht nie mit. Der Haken ist gesetzt, sobald root auf diesem Server
solche Dateien hat; meldet sich einer der Schlüssel auch an diesem Server als root an, ist er nicht
gesetzt, und HostDeck sagt, welcher es ist: Wer auf dem Nebenserver root ist oder dort als Benutzer mit
sudo arbeitet, käme damit auch auf diesen Server, auch ohne sudo-Passwort. Was dort schon liegt, bleibt (git nutzt dann weiter die Datei des Nebenservers);
`known_hosts` bekommt nur fehlende Zeilen, eine andere Datei gleichen Namens nennt die Ausgabe.
Dieselben Dateien bekommen auf dem Nebenserver auch die Benutzer unter `/home`, die in der Gruppe `sudo`
(oder `wheel`, `admin`) sind, etwa `debian`: Gehört ihnen ein Projektordner, läuft git dort als sie, von
Hand wie beim Aktualisieren im Leitstand. Pfade zu `/root/.ssh` in `~/.ssh/config` und `~/.gitconfig`
stellt HostDeck dabei auf ihren eigenen Ordner um. Für
einen schon gekoppelten Server geht dasselbe unter **Server › Name › Git-Zugang geben …**: Die
Vorschau zeigt, was drüben dazukäme, dann bestätigst du jedes Mal mit dem Leitstand-Passwort. Jede
Übergabe steht auf beiden Servern im Protokoll und geht als Mitteilung hinaus. Klappt sie beim
Koppeln nicht, ist der Server trotzdem gekoppelt. Entkoppeln nimmt den Git-Zugang nicht wieder weg.

**Koppeln mit Befehl**, wenn der Server keine Anmeldung per Passwort zulässt: **Mit Befehl** wählen,
Name und Adresse eingeben, **Befehl erzeugen**. Den Befehl führst du auf dem neuen
Server als root oder mit einem Benutzer aus, der sudo darf;
er installiert HostDeck mit Einmal-Code (gilt 30 Minuten) und zeigt am Ende die Fingerabdrücke des
Servers; Docker richtet er wie beim Koppeln mit Passwort mit ein. Danach **Verbinden**: Der Leitstand
zeigt den Fingerabdruck, den er sieht, und du bestätigst, dass er unter den gezeigten ist. Erst dann gilt die Kopplung; bis dahin nimmt der Nebenserver keine
Aufträge an.

Der Schlüssel darf auf dem Nebenserver nur einen Befehl starten (`restrict,command="/usr/local/bin/hostdeck
gespraech"`), ohne Shell und ohne Weiterleitung. Darüber hält der Hauptserver eine Verbindung, fragt
alle 15 Sekunden ein Hallo und alle 30 Sekunden einen Kurzstand (im Prüflabor rund 6,5 KB je Minute).
Jeder Server misst und warnt weiter selbst, auch wenn der Hauptserver ausfällt; die Einstellungen für
Mitteilungen gibt der Hauptserver an alle weiter. Kopplung, Ausfall (nach fünf Minuten), Rückkehr,
Entkoppeln und Updates stehen im Protokoll und gehen als Mitteilung hinaus; auf dem Nebenserver steht
jeder Auftrag mit dem Namen des Hauptservers im Protokoll.

**Updates:** Alle Server laufen mit derselben Version. Spielst du auf dem Hauptserver ein Update unter
**Einstellungen › Updates** ein, hebt er die Datei auf. Sobald die neue Version bei ihm läuft, bringt
er jeden Nebenserver gleicher Bauart von selbst auf dieselbe Version, einen nach dem anderen; die
Vorschau beim Hochladen nennt sie. Jeder Nebenserver prüft die Signatur selbst und hat denselben
Rückweg wie jedes Update. Ist er gerade beschäftigt (etwa mit einem Backup) oder nicht erreichbar, holt
der Hauptserver es nach (nach 1, 5, 15, dann alle 30 Minuten, oder sobald er wieder antwortet). Von
selbst bekommt jeder Server eine Version einmal: Übernimmt er sie nicht, steht das im Protokoll, unter
„Braucht dich“ und als Mitteilung, und **Alle auf Version X bringen** unter „Version je Server“
versucht es noch einmal. Einzeln geht es unter **Server › Name** mit **Update auf …**. Für einen
Nebenserver anderer Bauart, und wenn du den Hauptserver von Hand (`hostdeck einrichten`) aktualisiert
hast, lädst du dort die passende `.hdu`-Datei hoch. Passen die Versionen nicht zusammen, zeigt der Leitstand für diesen Server „Update nötig“; bis
dahin gehen nur Update und Entkoppeln.

**Entkoppeln:** unter **Server › Name** oder im Zeilenmenü. Das nimmt den Schlüssel vom Nebenserver;
seine Projekte laufen weiter. Einen übergebenen Git-Zugang (Schlüssel von root in `~/.ssh`,
`~/.gitconfig`) lässt es dort; den löschst du auf dem Nebenserver selbst, wenn er ihn nicht mehr haben
soll, auch bei den Benutzern mit sudo. Auf Wunsch entfernt sich HostDeck dort ganz (Daten unter
`/var/lib/hostdeck` bleiben). Antwortet der Nebenserver nicht, entkoppelst du ihn am Server selbst:

```bash
sudo hostdeck entkoppeln                    # auf dem Nebenserver
```

**Notausgang eines Nebenservers:** `sudo hostdeck notausgang` öffnet auch dort den Leitstand, aber nur
für diesen Server; die Seite **Server** sagt, wem er gehört. Freischalten über Caddy geht auf einem
Nebenserver nicht, der Lotse auch nicht: Projekte eines Nebenservers ziehst du mit **Projekte
verschieben** um, oder du entkoppelst ihn vorher. Zieht der Hauptserver mit dem Lotsen um, nimmt er die
Kopplung mit (Schlüssel, Fingerabdrücke, Liste). Den Umzugstag startet er erst, wenn keine Verschiebung
mehr offen ist; schließ sie vorher ab oder nimm sie zurück.

## Umzug mit dem Lotsen

Unter **Umzug** auf „Umzug planen“, dann führt der Leitstand Schritt für Schritt: Auswahl, Backup,
Probelauf, DNS vorbereiten (nur die Testadresse `hostdeck-neu.<deine Leitstand-Domain>` anlegen), Generalprobe,
Umzugstag vorbereiten, Umzugstag, Domains umstellen (erst alle anderen, die Leitstand-Adresse zum Schluss)
und der Abschluss auf dem neuen Server. Oben steht immer nur, was jetzt dran ist, mit einem Knopf. Die
Einzelheiten der Schritte stehen in den folgenden Abschnitten.

Bleibt der Umzugstag stehen (Fehler drüben, Dienst neu gestartet), steht das Formular für einen neuen
Start direkt im Kasten; der neue Start nimmt den letzten Lauf von vorhin, die Seiten bleiben so lange
aus. Nach einem **Rückweg** sagt der Lotse, was zurückgegangen ist und dass drüben noch Projekte laufen;
„Probe-Umzug wiederholen“ steht daneben. Hat der neue Server schon übernommen (eigener Leitstand dort),
hält ein neuer Umzugstag vor dem letzten Lauf an: Dann den neuen Server beim Anbieter neu aufsetzen und
wieder mit dem Probe-Umzug beginnen.

Nach der Ablösung bleiben die umgezogenen Projekte auf dem alten Server aus und warnen nicht; die
Domains prüft der neue Server. Was auf dem alten Server trotzdem läuft, neu startet oder volläuft,
meldet die Überwachung dort weiter.

## Probe-Umzug im Leitstand

Mit einem gültigen Backup auf dem Server spielt `hostdeck` es unter **Umzug** direkt auf einen neuen
Server, zur Probe. Der alte Server läuft dabei weiter; Caddy, Domains und DNS bleiben, wie sie sind.

1. Neuen Server bestellen (Ubuntu oder Debian, frisch installiert), Anmeldung mit Passwort als
   root oder als Benutzer mit sudo (etwa debian).
2. Im Leitstand Adresse, Port (meist 22), Benutzer (root, wenn leer) und Passwort eintragen. Das Passwort
   geht nur für diesen Lauf an den neuen Server und wird nirgends gespeichert, auch nicht im
   Protokoll.
3. Dazu dein **Backup-Passwort** eintippen. Es geht an den neuen Server, damit er das Backup öffnen
   kann; der Leitstand vergleicht es nur und speichert es nicht. So reicht das Leitstand-Passwort
   allein nicht, um die Daten im Klartext auf einen fremden Server zu holen. Nach fünf falschen
   Versuchen ist der Probe-Umzug 15 Minuten gesperrt; jeder Fehlversuch steht im Protokoll.
4. **Probelauf** (mit dem Leitstand-Passwort bestätigen): `hostdeck` meldet sich an, zeigt den
   Fingerabdruck des neuen Servers zum Bestätigen, bringt sich selbst nach `~/.hostdeck/bin/hostdeck` und
   prüft dort, was ein Zurückspielen täte. Eingespielt wird nichts; fehlt Docker noch, sagt der
   Probelauf das nur und prüft den Rest trotzdem.
5. **Probe-Umzug starten**: Fehlt Docker, bietet `hostdeck` an, es mit dem Skript von get.docker.com zu
   installieren. Dann spielt es das letzte gültige Backup ein, startet die Projekte und prüft
   Dienste, Ports und Datenbank-Zeilen. Fragen kommen als Knöpfe, **Abbrechen** geht jederzeit
   (eine laufende Docker-Installation läuft noch zu Ende).

Eingespielt wird immer der neueste gültige Lauf, den die Seite Umzug nennt. Ein zweiter Lauf auf
denselben Server spielt Dateien neu ein; einen Datenbank-Dump spielt `hostdeck` aber nur in eine leere
Datenbank. Hat der letzte Lauf genau diesen Dump schon eingespielt und stimmen die Zeilen je
Tabelle, lässt `hostdeck` die Datenbank, wie sie ist (was die Projekte dort seitdem geändert haben,
bleibt). Liegt dort etwas anderes, meldet es einen Fehler: dann die Datenbank leeren oder den
Server neu aufsetzen. Ist das Ziel dieser Server selbst (gleiche `/etc/machine-id`), bricht `hostdeck`
ab.

Das Backup verlässt den alten Server nur durch die SSH-Verbindung: Der neue Server liest es über
einen Port, den nur er selbst unter 127.0.0.1 sieht, nur zum Lesen und mit einem Schlüssel nur für
diesen Lauf. Das Backup-Passwort reist ebenfalls über SSH und liegt danach in `~/.hostdeck/passwort` auf dem neuen
Server (nur für root lesbar), damit `hostdeck verify` dort später prüfen kann. Den Fingerabdruck merkt sich `hostdeck` in
`/var/lib/hostdeck/umzug/bekannte-server`; meldet sich der Server später mit einem anderen, fragt es
deutlich nach. Die Ausgabe jedes Laufs liegt in `/var/lib/hostdeck/umzug/laeufe/` (die letzten 30).

Danach laufen die Projekte auf beiden Servern. Was nur einmal laufen darf (etwa ein Bot mit
demselben Zugangsschlüssel), stoppst du auf dem neuen Server nach der Probe.

## Bestandsaufnahme starten

Als Dienst erfasst HostDeck den Server jede Nacht und auf Knopfdruck. Von Hand, ohne Dienst:

```bash
sudo hostdeck discover
```

`sudo` ist nötig, damit `hostdeck` Docker abfragen und in Volumes hineinschauen kann. Der Lauf dauert
meist ein bis wenige Minuten, weil Ordnergrößen mit niedriger Priorität berechnet werden. Wer es
eilig hat, nimmt `--no-sizes`.

`discover` schaut an diesen Orten:

- alles, was Docker nutzt: Compose-Projekte, Volumes, eingebundene Ordner, Images, auch
  Spielserver, die ein Panel wie Calagopus/Wings anlegt (auch wenn sie gerade aus sind; bei
  Minecraft nennt `hostdeck` MOTD und Welt aus der `server.properties`, damit man sie auseinanderhält)
- Caddy und die Ordner in `/opt` und `/srv`, die zu keinem Projekt gehören
- am Server selbst: Home-Ordner (`/root`, `/home/*`), Webseiten in `/var/www`, eigene Programme in
  `/usr/local/bin`, Cronjobs, selbst angelegte systemd-Dienste und -Timer, und in `/etc` die
  Dateien, die du geändert oder angelegt hast (erkannt über die Paketdatenbank; Dateien, die
  zur Maschine gehören wie `grub` oder `crypttab`, und solche, die Pakete selbst anlegen, zählen nicht)
- die ganze Platte, um zu zeigen, wo der Platz hingeht; größere Ordner an ungewöhnlichen Orten
  (ab 100 MB, direkt unter `/` jede Größe) landen als „offen“ in der Auswahl

Caches wie `.cache`, `.npm` oder `.vscode-server` in Home-Ordnern schlägt `hostdeck` ab 1 MB zum
Weglassen vor. Ein Timer und der Dienst, den er startet, erscheinen als eine Aufgabe; Zeitpläne
stehen lesbar da, etwa „täglich 03:30“.
Inhalte von Dateien landen nie im Ergebnis: Von SSH-Schlüsseln und `docker login` nennt der
Bericht nur Namen, in Befehlen von Cronjobs und Diensten blendet er Passwörter und Tokens aus.
Was nicht als Datei mitkommt (Benutzer, SSH-Zugang, Firewall, Swap, Kernel-Einstellungen aus
`sysctl`, Paketquellen und Pakete ohne Kernel und Bootloader, Zeitzone), steht im Bericht als
Checkliste für den neuen Server.

Danach liegen im Ordner `hostdeck-ergebnis/` drei Dateien. Sie gehören dem Benutzer, der `sudo`
aufgerufen hat, und sind nur für ihn lesbar:

| Datei | Was drinsteht |
|---|---|
| `bericht.txt` | lesbarer Bericht: Projekte, Datenbanken, Daten, Caddy-Routen, Warnungen |
| `manifest.yaml` | Vorschlag, was wie gesichert wird; hier triffst du deine Entscheidungen |
| `inventory.json` | alles Gefundene als Daten, bei jedem Lauf neu |

Das Terminal zeigt eine Kurzfassung mit allen Warnungen. Den ganzen Bericht liest du mit
`less hostdeck-ergebnis/bericht.txt` oder lädst ihn herunter.

`manifest.yaml` schreibt `hostdeck discover` nur beim ersten Lauf als Vorschlag. Deine Entscheidungen
triffst du am einfachsten im Leitstand unter Backup > Auswahl. Ein neuer `discover`-Lauf
überschreibt sie nie; er meldet nur, was auf dem Server neu dazugekommen oder weggefallen ist. Das
Format steht in [docs/manifest-v1.md](docs/manifest-v1.md), falls du die Datei lieber von Hand
bearbeitest.

**Wichtig:** `manifest.yaml` und `inventory.json` enthalten Domains und Pfade deines Servers. Lege
sie nicht in ein öffentliches Repo. Passwörter und andere Werte von Umgebungsvariablen speichert
`hostdeck` nie, nur deren Namen.

### Optionen

| Option | Bedeutung |
|---|---|
| `--out ORDNER` | Ergebnisordner (Standard `hostdeck-ergebnis`) |
| `--no-sizes` | keine Größen berechnen |
| `--scan-root ORDNER` | hier nach Ordnern ohne Projekt suchen, mehrfach angebbar (Standard `/opt` und `/srv`) |
| `--caddyfile DATEI` | Caddy-Konfiguration (Standard `/etc/caddy/Caddyfile`) |
| `--docker-socket DATEI` | Docker-Socket (Standard `/var/run/docker.sock`) |
| `--size-timeout DAUER` | Zeitlimit pro Ordner bei der Größenberechnung (Standard `3m`) |

## Leitstand ohne Dienst

Mit `sudo hostdeck einrichten` läuft der Leitstand als Dienst, und dieser Abschnitt ist nicht nötig. Ohne
Dienst geht es auch so:

```bash
./hostdeck serve
```

`hostdeck serve` braucht kein `sudo`. Es liest die Ergebnisse von `discover` und zeigt im Terminal zwei
Zeilen zum Kopieren:

1. Einen `ssh`-Befehl für deinen PC. Unter Windows öffnest du dafür eine PowerShell, fügst ihn ein
   und lässt das Fenster offen; es bleibt leer, das ist richtig. Der Befehl baut einen Tunnel vom
   PC zum Server.
2. Eine Adresse wie `http://127.0.0.1:7322/#…`, die du auf dem PC im Browser öffnest.

Die Seite ist ein Leitstand für deinen Server. Die **Übersicht** sagt in einem Satz, wie es steht,
zeigt Kennzahlen, was dich gerade braucht und was heute passiert ist. Die **Überwachung** zeigt
dazu eine Verbindungskarte: welche Domain zu welchem Projekt und welchen Daten führt. Dazu kommen **Projekte**, **Domains**,
**Backup** (letzter Lauf und Verlauf), **Umzug** (Ablauf und Checkliste für den neuen Server) und
**Speicherplatz**. Ohne Dienst stammen alle Zahlen aus der letzten Bestandsaufnahme und den
Backup-Läufen; die Seite zeigt, von wann sie sind. Als Dienst (`hostdeck einrichten`) ist vieles live:
Projekte mit Zustand und Last, eine eigene Seite je Projekt mit Logs, Verlauf, Prozessen und
Konfiguration, Überwachung mit Diagrammen, Starten und Stoppen mit Vorschau. Die Lupe oben rechts
(oder Strg+K) sucht nach
Projekten, Domains und Seiten und kennt Befehle wie „Logs von …“ oder „Backup starten“.

In der **Auswahl** (unter Backup) entscheidest du, was mitkommt. Beim ersten Öffnen stellt sie nur
die Fragen, bei denen es auf dich ankommt: was `hostdeck` nicht selbst einordnen konnte, ob die
vorgeschlagenen Projekte passen, die großen Brocken und Einträge mit Hinweisen; den Rest übernimmst
du auf einmal. Danach zeigt die Auswahl-Übersicht, was auf den neuen Server kommt, was ins Archiv
geht und was bewusst zurückbleibt.

In den Bereichen (Projekte, Daten ohne Projekt, Am Server selbst, …) liegt jeder Eintrag in einer
von drei Kisten: **Übernehmen** (sichern und auf dem neuen Server starten), **Archivieren**
(sichern, aber nicht starten) oder **Weglassen** (mit kurzem Grund). Ein Klick auf den Namen öffnet
die Details; dort stellst du einzelne Datenbanken, Ordner und Images ein und nimmst große
Unterordner aus, etwa die Spielserver-Backups in `/opt/calagopus/wings/backups`. **Speichern**
(oder Strg+S) schreibt `hostdeck-ergebnis/manifest.yaml`; sonst ändert die Seite nichts. Hell oder
dunkel folgt dem System und lässt sich oben umstellen.

Nach einem neuen `sudo hostdeck discover` genügt auf der Seite „Neu laden“. Neu gefundene Einträge sind
mit „neu“ markiert und kommen als Fragen; weggefallene fragt die Seite zum Schluss ab. Beenden mit
Strg+C im Terminal.

| Option | Bedeutung |
|---|---|
| `--out ORDNER` | Ergebnisordner von `discover` (Standard `hostdeck-ergebnis`) |
| `--port PORT` | Port auf 127.0.0.1 (Standard `7322`) |

**Sicherheit:** Die Seite lauscht nur auf `127.0.0.1` und ist aus dem Internet nicht erreichbar,
nur über deinen SSH-Tunnel. Jeder Start erzeugt einen neuen Schlüssel. Er steht im Link hinter dem
`#`, landet so in keinem Log, und die Seite tauscht ihn einmal gegen eine Anmeldung (ein Cookie,
das nur `hostdeck` lesen kann). Ohne Anmeldung liefert `hostdeck serve` keine Daten. Kommentare,
die du von Hand in `manifest.yaml` geschrieben hast, gehen beim Speichern über die Seite verloren.

## Warum `discover` nichts verändern kann

- Der Docker-Client lehnt alles außer lesenden Anfragen auf einer festen Liste von Endpunkten ab,
  bevor er Docker überhaupt anspricht.
- Dateien werden nur zum Lesen geöffnet; gelesen werden Ordnerinhalte, Größen und kleine
  Kennungen wie `PG_VERSION` oder der Kopf von SQLite-Dateien, keine Konfigurationsinhalte.
- `git` läuft mit `--no-optional-locks` und als Eigentümer des Repos statt als root; `caddy adapt`
  übersetzt nur die Konfiguration.
- Geschrieben wird nur in den Ergebnisordner.

## Aufbau

| Ordner | Inhalt |
|---|---|
| `cmd/hostdeck` | Kommandozeile |
| `internal/dockerapi` | kleiner Docker-Client: lesend, dazu ein zweiter mit wenigen erlaubten Aktionen fürs Backup |
| `internal/discover` | Bestandsaufnahme: Container, Pfade, Datenbanken, Git, Caddy, Ports, Größen |
| `internal/inventory` | Format von `inventory.json` |
| `internal/manifest` | Format, Prüfung und Vorschlag von `manifest.yaml` |
| `internal/report` | deutscher Textbericht |
| `internal/web` | Leitstand und Auswahl (HTML, CSS, JavaScript ohne Fremdbibliotheken) und ihre API |
| `internal/runlog` | Liste der Backup-Läufe (`backup-laeufe.json`) für den Leitstand |
| `internal/archiv` | Backup-Ordner als tar-Datei zum Herunterladen, ohne Kopie auf der Platte, fortsetzbar |
| `internal/backup` | Backup: Plan aus dem Manifest, Ablauf, Bericht |
| `internal/restore` | Zurückspielen und Prüfen auf dem neuen Server |
| `internal/restic` | restic holen, prüfen und aufrufen |
| `internal/pc` | früherer Weg am PC (Menü, ssh) und der Empfänger, den heute auch der Probe-Umzug nutzt |
| `internal/remote` | Absprache zwischen PC und Server über die ssh-Verbindung |
| `internal/outdir` | sicheres Schreiben in den Ergebnisordner |
| `internal/fixture` | nachgebauter Testserver |
| `labor` | Prüflabor mit nachgebauten Servern in Docker |
| `release` | Release bauen und signieren, Lizenzliste, Prüfung gegen eine Sperrliste vor dem Hochladen |
| `docs` | Handbuch und Manifest-Schema |
