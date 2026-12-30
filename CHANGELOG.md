# Änderungen

Versionen nach [SemVer](https://semver.org/lang/de/). Neueste oben.

## 1.12.0

- **Neue Seite „Prüfung“:** HostDeck sucht jetzt auch nach Problemen, die schon lange da sind und erst später
  wehtun, etwa nach dem nächsten Neustart des Servers. Es prüft elf Punkte: ob Caddy mit dem Caddyfile starten
  kann und es auch geladen hat, ob Domains auf diesen Server und zu festen Adressen zeigen, ob Caddy, Docker und
  alle Container mit dem Server starten, ob Compose-Dateien da und lesbar sind, ob Datenbanken an einem festen
  Ort speichern, ob Git und die Projektdateien erreichbar sind und ob es alle Paketquellen noch gibt (auch, ob
  Debian oder Ubuntu hier noch Updates bekommt). Jede Nacht, nach jeder Bestandsaufnahme, nach Änderungen an
  Domains und auf Knopfdruck; Prüfen ändert nichts.
- **Beheben per Knopf** geht bei fünf davon: Caddy neu laden, Dienst beim Serverstart einschalten, Neustart-Regel
  setzen, Rechte von Projektdateien richten, tote Paketquelle abschalten. Immer mit Vorschau und
  Leitstand-Passwort; antwortet nach dem Neuladen eine Seite schlechter, bekommt Caddy den alten Stand zurück, alles
  andere nimmst du unter „Zuletzt behoben“ zurück. Bei den übrigen stehen die Handgriffe samt Befehl dabei.
- Was die Prüfung findet, steht auch unter „Braucht dich“ und zählt bei seinem Thema (Domains, Projekte oder
  Sicherheit), auch für Nebenserver. **Bewusst so lassen** nimmt es heraus.
- Fehlende Import-Dateien von Caddy, fehlende Projektordner und Datenbanken ohne Volume standen bisher unter den
  Warnungen der Bestandsaufnahme (Backup). Sie zählen jetzt nur noch bei der Prüfung.

## 1.11.0

- **Server ohne root-Anmeldung:** Koppeln und Umzug gehen jetzt auch mit einem Benutzer wie `debian`, bei dem
  sudo ein Passwort verlangt; HostDeck nimmt dafür das der Anmeldung. Bisher brach es ab („richte sudo ohne
  Passwort ein“). Sperrt sshd root ganz (`PermitRootLogin no`, `AllowUsers`, `AllowGroups`, `DenyUsers`),
  sagt HostDeck das vor dem Koppeln und nennt die passende Einstellung.
- **Git-Zugang** bekommen auf dem Nebenserver auch die Benutzer mit sudo, nicht nur root. Gehört ein
  Projektordner etwa `debian`, holt git dort jetzt Code, von Hand wie beim Aktualisieren im Leitstand. Für
  schon gekoppelte Server: **Server › Name › Git-Zugang geben …** noch einmal ausführen.
- **Behoben:** War der neue Server schon übernommen, bemerkte der Umzugstag das bei einer Anmeldung ohne root
  erst nach dem letzten Lauf, also mit schon abgeschalteten Seiten. Er hält jetzt vorher an. Ebenso fehlte
  dann die Warnung vor „GatewayPorts yes“.
- **Behoben:** `sudo hostdeck notausgang` zeigte im `ssh`-Befehl `<server>` statt der Adresse, weil sudo sie
  nicht weiterreicht.
- **Behoben:** Beim Koppeln war das Feld für die Adresse am großen Bildschirm zu schmal und schnitt sie ab.
- Verlangt eine Registry eine Anmeldung, sagt HostDeck, dass es die von root nimmt (`sudo docker login`).

## 1.10.0

- **Eine Regel für Warnungen:** Eine Warnung zählt in der Seitenleiste bei ihrem Thema und nur auf
  ihrem Server, egal wohin ihr Knopf führt; vorher stand dieselbe Warnung je nach bedientem Server
  unter Backup oder unter Server. Warnungen anderer Server zählen jetzt oben an der Server-Wahl, im
  Menü der Server-Wahl und in der Serverliste je Server, und die Glocke zeigt sie je Server als eigene
  Gruppe. Ein Klick auf eine Warnung eines anderen Servers wechselt dorthin und öffnet ihre Seite. Die
  Zahl an der Glocke ist die Summe der Abzeichen plus die Warnungen der anderen Server.
- Der Hauptserver zählt für jeden Nebenserver dieselben Warnungen wie dieser selbst (bisher nur die der
  Überwachung); dazu gehören Sicherheit, neue Version und die Bestandsaufnahme.
- Die Warnungen der Bestandsaufnahme zählen jetzt in jedem Modus gelb unter Backup, auch im Alltag.
- Projekte und Domains zählen ihre Abzeichen aus den Warnungen der Überwachung; der Filter
  „Braucht dich“ unter Projekte zeigt die Projekte und Container dieser Warnungen (antwortet Docker
  nicht, zählt das am Abzeichen, betrifft aber kein einzelnes Projekt). „Neustart nach dem Tuning
  nötig“ meldet jetzt der Dienst: Er steht in der Glocke, auf jeder Seite und beim Hauptserver für
  jeden Nebenserver. Eine neue Version von HostDeck zählt an Einstellungen.
- Verbindung und Version eines Nebenservers sind Warnungen des Hauptservers: Bedienst du einen
  Nebenserver, zählen sie an der Server-Wahl beim Hauptserver, nicht in der Leiste. Eine wartende Änderung an
  den Ports ist überall blau und zählt nicht als Warnung. Ist Backup oder Überwachung aufgeklappt,
  trägt nur der Unterpunkt die Zahl; Warnungen gehen vor „läuft“ und „geändert“.

## 1.9.0

- **Git-Zugang für Nebenserver:** Beim Koppeln gibt der Haken **Git-Zugang von root mitgeben** dem
  neuen Server die SSH-Schlüssel von root samt config und known_hosts und `~/.gitconfig` mit, damit
  git dort wie auf dem Hauptserver Code holt (etwa `git pull` von GitHub; vorher: „Host key verification
  failed“). Für schon gekoppelte Server geht es unter **Server › Name › Git-Zugang geben …** mit
  Vorschau von drüben und jedes Mal mit dem Leitstand-Passwort. Schlüssel, die `~/.ssh/config` mit
  `IdentityFile` nennt, gehen mit. Meldet sich ein Schlüssel auch am Hauptserver als root an, ist der
  Haken nicht gesetzt, und HostDeck warnt. Vorhandene Dateien bleiben, `authorized_keys` geht nie mit;
  jede Übergabe steht auf beiden Servern im Protokoll und geht als Mitteilung hinaus. Entkoppeln nimmt
  den Git-Zugang nicht wieder weg.

## 1.8.0

- **Eigener Befehl im Leitstand:** Den eigenen Befehl beim Aktualisieren legst du jetzt auch im Leitstand
  fest, änderst oder entfernst ihn: auf der Seite des Projekts in der Karte **Version** unter
  **Eigener Befehl …** bzw. **Ändern …**, auch bevor HostDeck für das Projekt nachgesehen hat. **Prüfen**
  zeigt vorher, als wer und wo er läuft, und warnt bei root oder Zugriff auf Docker; Speichern fragt das
  Leitstand-Passwort frisch ab. Jede Änderung, auch am Server mit `sudo hostdeck befehl`, steht im
  Protokoll und geht als eigene Mitteilung hinaus; eine spätere ersetzt keine frühere. Ein unveränderter
  Befehl wird nicht neu gespeichert.
- Die Passwortabfrage vor Schritten, die eine frische Eingabe verlangen, sagt nicht mehr „gilt fünf
  Minuten“. Die Fokusfalle in Dialogen schließt jetzt auch mehrzeilige Textfelder ein. Warnhinweise in
  Vorschauen und Karten erscheinen wieder gelb statt blau wie ein Hinweis.

## 1.7.0

- **Eigener Befehl beim Aktualisieren:** Für ein Projekt mit eigenem Setup-Skript legst du am Server mit
  `sudo hostdeck befehl neko --setzen 'bash setup.sh --no-cache'` fest, was beim Aktualisieren statt
  Compose läuft. Die Vorschau im Leitstand zeigt Befehl, Ordner, Benutzer, Zeitlimit, Herkunft, die neuen
  Commits und die geänderten Dateien. HostDeck spult Git selbst auf genau diesen Stand vor, führt den
  Befehl als Besitzer des Projektordners aus, prüft danach alle Dienste, die vorher liefen, und stellt
  Images und Git bei Problemen von selbst zurück; „Zurück auf vorher“ geht wie sonst. Ruft der Befehl
  Dateien im Projekt auf, müssen sie in Git liegen und unverändert sein; liegt der Ordner gar nicht in
  Git, erlaubt `--ohne-git` den Befehl trotzdem. Im Leitstand setzen lässt sich der Befehl bewusst
  nicht. Backup und Verschieben nehmen ihn mit; Protokoll und Mitteilung nennen die Ankunft. Siehe
  Handbuch, „Eigener Befehl beim Aktualisieren“.
- **Behoben:** Dateien, die HostDeck beim Aktualisieren per Git ins Projekt holt, waren nur für ihren
  Besitzer lesbar (der Dienst läuft mit strenger umask). Ein Image, das sie kopiert, konnte daran
  scheitern, etwa nginx mit 403. Git und der eigene Befehl laufen jetzt mit der üblichen umask 022.
- Nach dem Aktualisieren und nach „Zurück auf vorher“ sieht HostDeck für das Projekt gleich neu nach;
  „Neues da“ verschwindet damit sofort statt erst beim nächsten Prüflauf.

## 1.6.0

- **Updates für alle Server synchron:** Spielst du auf dem Hauptserver ein Update über den Leitstand ein,
  bringt er danach jeden Nebenserver gleicher Bauart von selbst auf dieselbe Version, einen nach dem
  anderen, sobald die neue Version bei ihm läuft. Jeder Nebenserver prüft die Signatur selbst und hat
  seinen eigenen Rückweg. Die Vorschau beim Hochladen nennt, wer folgt. Ist ein Server gerade
  beschäftigt oder nicht erreichbar, holt der Hauptserver es später nach. Unter **Einstellungen ›
  Updates** zeigt „Version je Server“ den Stand; hat ein Nebenserver das Update nicht übernommen, holt
  **Alle auf Version X bringen** es nach. Ein Server anderer Bauart braucht weiter seine eigene Datei;
  HostDeck sagt das einmal und zeigt es unter „Braucht dich“. Erfolg und Fehlschlag stehen im Protokoll
  und unter den Ereignissen, ein Fehlschlag geht auch als Mitteilung hinaus.
- **Behoben:** Stand auf dem Server, von dem ein Projekt kommt, noch eine andere Domain im Caddyfile
  (Caddy nicht geordnet), sah die Vorschau beim Verschieben das nicht, solange die Domain des Projekts
  selbst schon eine eigene Datei hatte. Der Umzug kopierte und startete dann alles und brach erst beim
  Weiterleiten auf dem alten Server ab („Caddy ist hier noch nicht geordnet“) und nahm alles zurück. Die
  Vorschau nennt das jetzt vorher und zeigt, wo man Caddy ordnet.
- **Behoben:** In der Übersicht stand bei einem Nebenserver, der gerade nicht antwortet, „Stand [object
  HTMLTimeElement]“ statt der Zeit seiner letzten Werte (auch auf der Seite Speicherplatz).

## 1.5.0

- **Caddy kommt beim Koppeln mit:** Fehlt auf einem neuen Nebenserver Caddy, richtet HostDeck es beim
  Koppeln gleich ein, wie Docker: aus der offiziellen Paketquelle von Caddy, geordnet (eine Datei je
  Domain) und als Dienst. Lauscht dort schon ein anderer Webserver auf Port 80 oder 443, lässt HostDeck
  Caddy weg und sagt es; ein schon laufendes Caddy bleibt, wie es ist.
- **Caddy einrichten im Leitstand:** Hat ein Server kein Caddy, zeigt seine Seite Domains den Knopf
  **Caddy einrichten** (Vorschau, Bestätigung, Ausgabe des Laufs), auch für schon gekoppelte
  Nebenserver. Die Meldung beim Verschieben auf einen Server ohne Caddy zeigt dorthin.
- **Behoben:** Ein geordnetes Caddy ohne eine einzige Domain (etwa frisch eingerichtet) nahm die erste
  Domain nicht an, weder auf der Seite Domains noch beim Verschieben („keine Konfiguration in der Ausgabe
  von caddy adapt“).
- **Behoben:** Kam zu einem Projekt eine Domain dazu, nachdem HostDeck den Server zuletzt erfasst hatte,
  sah die Vorschau beim Verschieben sie nicht und prüfte Caddy auf dem Ziel nicht. Fehlte dort Caddy,
  brach der Umzug erst nach dem Kopieren und Starten ab und nahm alles zurück. Die Vorschau erfasst die
  Domains jetzt frisch, so wie der Umzug selbst, und nennt den fehlenden Caddy vorher. Außerdem prüft
  das Ziel Caddy, bevor es etwas zurückspielt.

## 1.4.0

- **Docker kommt beim Koppeln mit:** Fehlt auf einem neuen Nebenserver Docker, richtet HostDeck es beim
  Koppeln gleich ein (mit Passwort und mit Befehl): einen gestoppten Docker-Dienst startet es, fehlt nur
  Compose, installiert es nur das Plugin nach (Docker läuft weiter), sonst installiert es Docker samt
  Compose mit dem offiziellen Skript von get.docker.com. Auf Debian testing oder unstable (etwa
  „forky/sid“), für die Docker keine Pakete hat, nimmt es Debians Pakete `docker.io` und
  `docker-compose`. Die Vorschau nennt das; klappt es nicht, ist der Server trotzdem gekoppelt, und
  HostDeck sagt, wo du es nachholst.
- **Docker einrichten im Leitstand:** Antwortet auf einem Server Docker nicht oder fehlt dort Compose,
  zeigt die Übersicht in seiner Spalte den Knopf **Docker einrichten** (für den bedienten Server auch unter Projekte): Vorschau,
  Bestätigung, dann die Ausgabe des Laufs; danach erfasst HostDeck den Server neu. Die Meldung beim
  Verschieben auf einen Server ohne Docker zeigt dorthin.
- **Behoben:** Scheiterte das Skript von get.docker.com (auch beim Probe-Umzug), blieb seine Paketquelle
  liegen, und jedes weitere `apt update` scheiterte, auf Debian testing und unstable immer. HostDeck nimmt
  sie jetzt wieder heraus, wenn das Skript sie angelegt hatte.
- **Seitenleiste aufgeräumt:** Ganz oben steht jetzt der bediente Server mit Name und Rolle; ein Klick
  öffnet die Liste aller Server zum Wechseln, und ein Nebenserver ist dort farbig abgesetzt. Die Liste
  bleibt im Fenster, auch bei schmaler Leiste und auf dem Handy. Die Suche ist als Lupe nach oben
  rechts neben Darstellung und Glocke gezogen (weiter auch mit Strg+K).
- **Behoben:** Antwortete auf dem bedienten Server Docker nicht, fragten Übersicht, Überwachung und
  Leistung den Server in einer Schleife ab (im Prüflabor rund 85 Anfragen pro Sekunde), und Knöpfe
  ließen sich kaum treffen. Jetzt fragen sie wie sonst alle 30 Sekunden.
- **Behoben:** Ein Nebenserver mit Docker, aber ohne Projekte, stand in der Übersicht als „Docker
  antwortet dort nicht.“; jetzt steht dort „Keine Projekte.“.

## 1.3.0

- **Projekte anderer Server direkt bedienen:** Unter Projekte haben die Zeilen der anderen Server jetzt
  Starten, Stoppen, Neu starten und Logs, ohne dass du den Server wechselst. Vorschau und Bestätigung
  sind dieselben wie bei diesem Server; ausgeführt wird auf dem Server, dem das Projekt gehört. Die
  Spielserver eines Panels bleiben Sache des Panels.
- **Behoben:** Ein seltener Wettlauf beim Schließen einer Verbindung zum Nebenserver. Er fiel nur in
  den Tests mit Wettlauf-Prüfung auf; HostDeck schließt die Verbindung jetzt ohne halbes Schließen.

## 1.2.0

- **Mehrere Server, Etappe 1 (Koppeln und Sehen):** Der Leitstand hat den neuen Menüpunkt „Server“.
  Dort koppelst du einen Nebenserver mit dessen root-Passwort oder, ohne Passwort, mit einem Befehl
  zum Einfügen. HostDeck legt dafür einen eigenen SSH-Schlüssel an, der auf dem Nebenserver nur
  `hostdeck gespraech` starten darf. Die Liste zeigt Verbindung, Werte, Projekte und Version jedes
  Servers, „nicht erreichbar“ mit dem letzten Stand und meldet das nach fünf Minuten als Mitteilung.
  Updates reicht der Hauptserver signiert weiter, Mitteilungs-Einstellungen gelten für alle;
  Entkoppeln entfernt den Schlüssel und auf Wunsch HostDeck dort. Die feste Verbindung kostet im
  Prüflabor rund 6,5 KB pro Minute.
- **Mehrere Server, Etappe 2 (Verwalten wie auf dem Hauptserver):** In der Seitenleiste wählst du,
  welchen Server der Leitstand bedient; Projekte, Logs, Backup samt Auswahl, Überwachung,
  Leistungstest, Tuning, Sicherheit, Speicherplatz und Grenzen gelten dann für ihn, auch das
  Herunterladen seiner Backups. Die Übersicht zeigt eine Spalte je Server, Projekte und Domains die
  anderen Server als eigene Gruppen, das Protokoll alle Server mit Filter, die Glocke die Warnungen
  aller Server; dazu der Platten-Vergleich unter Speicherplatz und die Version je Server unter Updates.
- **Mehrere Server, Etappe 3 (Projekt verschieben):** Ein Compose-Projekt zieht auf Knopfdruck auf einen
  anderen Server, über das Zeilenmenü unter Projekte, die Auswahl mehrerer Projekte oder durch Ziehen in
  der Übersicht. Die Vorschau prüft Platz, Arbeitsspeicher, Prozessorart, Ports, Namen und Caddy auf dem
  Ziel, nennt zusammenhängende Projekte, schätzt die Pause und zeigt DNS samt TTL. Die Daten gehen als
  ein Strom über den Hauptserver, mit einem Wegwerf-Passwort statt des Backup-Passworts; das Ziel spielt
  zurück, übernimmt Domains samt Zertifikat und öffnet geschlossene Ports, die Quelle leitet per Caddy
  weiter, bis der DNS-Eintrag umgestellt und abgelaufen ist. Zurück und Abschließen (Erinnerung nach
  sieben Tagen) mit Vorschau; scheitert ein Schritt, läuft das Projekt sofort wieder auf der Quelle.
- **Mehrere Server, Etappe 4 (Panel verschieben):** Ein Panel wie Calagopus zieht samt Wings und allen
  Spielservern auf einen anderen Server, nur auf deinen Klick und als Ganzes. Die Vorschau listet die
  Spielserver mit Ports, verlangt, dass sie im Panel gestoppt sind (**Neu prüfen**), prüft und öffnet
  ihre Ports auf dem Ziel und sagt, was im Panel umzustellen ist (Adresse des Knotens, an eine Adresse
  gebundene Allocations) und was sich für Spieler ändert. Gestartet werden die Spielserver danach im
  Panel; Zurück und Abschließen kennen ihre Container. In der Oberfläche heißen alle Server eines
  Panels jetzt „Spielserver“ statt „verwaltete Server“.
- **Mehrere Server, nach dem Review:** Bestätigt das Ziel einen Umzug nicht gleich, meldet HostDeck
  nicht mehr „umgezogen“, sondern „wartet auf Bestätigung“ und versucht es im Hintergrund weiter; eine
  Kopie, die das Ziel inzwischen angehalten hat, startet es dabei wieder, verworfen wird sie nach dem
  Loslassen der Quelle nie. Antworten eines Nebenservers reicht der Leitstand nur noch als Daten oder
  Datei an den Browser weiter (keine Seite, kein Skript, kein Cookie). Der Lotse geht auf einem
  Nebenserver nicht und startet den Umzugstag erst, wenn keine Verschiebung mehr offen ist. Das Koppeln
  prüft, ob sshd die Schlüssel von root aus `/root/.ssh/authorized_keys` liest.
- **Behoben (Zurückspielen, auch beim Umzug):** Dumps neuerer MariaDB-Fassungen (eine Zeile der Tabelle je
  Zeile im Dump) zählte HostDeck als leer und meldete danach „Tabellen weichen ab“. Ein Image, das ein
  Server mit containerd-Speicher (Docker 29) gesichert hat, bekam auf einem Server mit älterem Docker
  seine weiteren Namen nicht („No such image: sha256:…“).
- **Backup-Passwort im Leitstand:** Unter Backup › Backup-Passwort zeigt der Leitstand das
  Passwort, nachdem du dein Leitstand-Passwort noch einmal eingegeben hast. Es bleibt eine Minute
  sichtbar, jedes Anzeigen steht im Protokoll und geht als Mitteilung hinaus. Anlegen und „notiert“
  bestätigen geht dort ebenfalls. Für Nebenserver auf deren Seite unter „Server“.
- **Nebenserver einrichten:** `hostdeck einrichten` fragt auf einem Nebenserver nicht mehr nach
  einem Leitstand-Passwort und verweist auf den Hauptserver. Beim Koppeln startet die erste
  Bestandsaufnahme von selbst, damit sich der Server gleich bedienen lässt.

## 1.1.0

- **Leistungstest mit PassMark:** Auf Wunsch misst der Test auch den PassMark CPU Mark (PassMark
  PerformanceTest 11.0 Build 1004), dieselbe Zahl wie auf cpubenchmark.net, samt Einzelkern-Wert.
  Lädt nichts hoch; im Terminal `--mit-passmark`.
- **Geekbench 7 statt 6:** Geekbench 7.1.0 ersetzt 6.7.1. Ältere Ergebnisse stehen als „GB 6“ in der
  Liste, weil sich die Punkte nicht vergleichen lassen. Geekbench 6 räumt HostDeck nach dem Update
  selbst weg (rund 480 MB). Hinweis: Geekbench ist kostenlos nur für private Nutzung.
- **Testprogramme geprüft und ohne root:** PassMark und Geekbench lädt das Skript nur mit passender
  SHA-256; eine neue Fassung startet es nicht, sondern sagt das beim Ergebnis. Beide laufen als
  `nobody`, PassMark ohne Netz, wo der Server das erlaubt. Vorab prüft HostDeck Prozessor,
  Arbeitsspeicher und Platz.
- **Testprogramme entfernen:** Ein Knopf unter Leistungstest löscht alle heruntergeladenen
  Testprogramme, auch ältere Fassungen; `hostdeck deinstallieren` entfernt sie mit.
- **Ubuntu 22.04:** Der Leistungstest endete dort immer „unvollständig“, weil vmstat die Option `-y`
  nicht kennt; jetzt misst er ohne sie.
- **Installationsskript:** prüft vor dem Plan, ob genug Platz frei ist (100 MB unter
  `/usr/local/lib`, 200 MB unter `/var/lib`), und `--help` funktioniert auch über
  `curl … | bash -s -- --help`.
- **Texte:** Backup, Wiederherstellen und Umzug verweisen ohne Dienst auf den Leitstand
  (`sudo hostdeck einrichten`) statt auf `hostdeck.exe`, das es im Release nicht gibt.
- **Nachbaubar:** Releases entstehen nur noch aus dem öffentlichen `main` und lassen sich mit der
  genannten Go-Version bitgleich nachbauen (siehe README).
- Test-Domains durchgehend auf `*.example` umgestellt.

## 1.0.0

Erste öffentliche Fassung.

- **Installieren mit einem Befehl:** `install.sh` prüft den Server, zeigt den Plan, fragt nach,
  prüft Signatur und Prüfsumme und richtet HostDeck ein. Über eine laufende Installation spielt es
  die neue Version wie ein Update ein, mit Rückweg; eine ältere nur nach Rückfrage. Geprüft auf
  Debian 12 und 13 sowie Ubuntu 22.04 und 24.04, mit curl oder wget, mit Docker und Caddy, ohne
  Docker, neben nginx und mit `/tmp` ohne Ausführrecht.
- **Entfernen:** `sudo hostdeck deinstallieren` zeigt vorher, was passiert und was bleibt, nimmt
  Freischaltung, Port-Schutz und auf Wunsch das Tuning zurück und löscht Daten nur nach
  ausdrücklichem „löschen“. Ersetzt `einrichten --entfernen`.
- **Signierte Releases:** `SHA256SUMS` mit Signatur, prüfbar mit `ssh-keygen -Y verify`; dieselbe
  Signatur wie für die Update-Dateien (`.hdu`).
- **Hinweis auf neue Versionen:** auf Wunsch einmal am Tag bei GitHub nachsehen; beim Einrichten
  gefragt, im Leitstand unter Updates änderbar.
- **Server ohne Docker:** Bestandsaufnahme und Leitstand funktionieren, ohne Container; keine
  falschen Warnungen.
- **Geekbench** läuft im Leistungstest nur noch auf ausdrücklichen Wunsch, weil es Ergebnisse
  öffentlich hochlädt.
- **Neuer Name:** Die frühere interne Fassung hieß `sbm`. Ein Update im Leitstand stellt eine
  laufende Installation samt Daten, Anmeldung, Freischaltung und Port-Schutz um.
- MIT-Lizenz.
