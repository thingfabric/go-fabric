# Konzept v14 — Diagnoseberichte: Koppeln, Erreichbarkeit, Zusammensetzung, OTA, Kamera, Start

Stand 2026-12-14, nach v0.39.0 (43355a07). Ziel-Release: v0.40.0. Owner-Auftrag (2026-12-14):
Jeder Kopplungsversuch wird aufgezeichnet, ausführlicher als das normale
Log; schlägt er fehl, steht alles, was die Analyse braucht, als Download
bereit — als Futter für eine KI-Analyse und für ein sauberes Issue. Liegt
es am Nutzer oder an der Umgebung, führt die UI ihn mit konkreten Schritten
(zurücksetzen, neu starten, Kopplungsfenster öffnen, …) zur Lösung.

Faktenbasis: der Baum am Stand oben; jede Aussage über matter.js, chip und
matterjs-server aus der Fable-Fakten-Notiz `notes/reads/2026-12-14-fact-pairing-report.md`
(matter.js db91886c, chip 6170af84, matterjs-server HEAD 0bd06f22).

## A. Ausgangslage

Was es schon gibt, auf dem der Bericht aufsetzt:

| Baustein | Ort | Was er heute liefert | Was fehlt |
| --- | --- | --- | --- |
| Schritt-Meldungen 2.1 … 21.1 | `controller/commissioner/progress.go` | jeder Schritt Started/Succeeded/Failed/Skipped mit `Err` | Zeitstempel, Dauer, Daten des Schritts |
| Typisierte Fehler | `controller/commissioner/errors.go` | `GeneralCommissioningError` (Befehl, ErrorCode, DebugText), `TermsRequiredError`, `PairRetransmissionLimitReachedError`, Attestierung, `PeerCommunicationError` | eine stabile Einordnung „wessen Problem, was tun“ |
| Controller-Trace | `controller/diagnostics.go`, `diagevent.Ring` | Ereignisse aller Art, `pairTrace` merkt nur den letzten fehlgeschlagenen Schritt | Zuordnung zu *einem* Versuch; der Ring überschreibt ältere Versuche |
| Log-Ring | `logring` | die neuesten Log-Sätze des Prozesses, auf Host-Level | Debug-Ebene nur für die Dauer des Versuchs; Zuordnung zum Versuch |
| mDNS-Diagnose | `Controller.DiagnoseMDNS` | Befunde zum eigenen Advertisement und Browse | Teil des Berichts bei „Gerät nicht gefunden“ |
| Geräteseite (Node) | `bridge/`, `cluster/core` GeneralCommissioning/OperationalCredentials | Befehle werden beantwortet und geloggt | keinerlei Versuchsaufzeichnung: wann PASE, welche Befehle, warum der Fail-Safe ablief |

Die UI (`go-fabric-ui`) hat weder einen Download noch eine geführte
Fehlerbehebung; `Pair.svelte` zeigt den Fehlertext.

## B. Ziel

1. **Ein Versuch, ein Bericht.** Jeder Kopplungsversuch — Controller koppelt
   ein Gerät *und* ein Ökosystem koppelt unseren Node — erzeugt einen
   `PairingReport`: Zeitlinie, jeder Schritt mit Dauer und Daten, die
   Nachrichten auf Header-Ebene, die Debug-Logs genau dieses Versuchs,
   Umgebung, Ergebnis.
2. **Eine Diagnose mit Handlungsanweisung.** Ein Klassifikator ordnet das
   Ergebnis einer stabilen Diagnose zu (`code`, `responsibility`,
   `steps[]`) — Nutzer, Umgebung, Gerät oder dieses Modul.
3. **Download und Issue.** Der Bericht ist ein versioniertes JSON
   (maschinenlesbar, für die KI) plus eine Markdown-Zusammenfassung
   (issue-fertig). Geheimnisse sind nie enthalten; die öffentliche Fassung
   ist zusätzlich bereinigt (§D.3).

## C. Der Schnitt

| Schicht | Was | Warum dort |
| --- | --- | --- |
| **go-fabric** `pairreport/` (neu, öffentlich) | Typen `Report`, `Step`, `Message`, `Diagnosis`; Recorder; Klassifikator; JSON + Markdown; Bereinigung | Matter-Wissen: welcher Fehler was bedeutet, ist Wire- und Ablaufwissen. Jeder Einbetter (nicht nur unsere UI) bekommt es. |
| go-fabric `controller/` | Recorder am Pair-Pfad; `Controller.PairingReports()`, `PairingReport(id)`, `OnPairingReport` | der Pfad, der die Daten hat |
| go-fabric `node/` + `bridge/` | Recorder am Kommissionierungs-Pfad des Nodes (Fenster, PASE, Fail-Safe, Befehle, CASE) | dito, Geräteseite |
| go-fabric `contract/` | nichts | der Bericht ist kein Host-Port |
| go-fabric-server | WS-Befehle `pairing_reports`, `pairing_report`; HTTP-Download; Ereignis bei neuem Bericht | Transport, kein Matter-Wissen |
| go-fabric-ui | Fehlerpanel im Kopplungsdialog: Diagnose, Schritte, „Bericht herunterladen“, „Issue-Text kopieren“, optional „Issue öffnen“ (URL vom Host) | Darstellung, Übersetzung der Diagnose-Codes |
| Hosts (ha2fabric, loom) | Issue-URL konfigurieren | Host entscheidet, wohin Issues gehen |

Diagnosetexte: das Modul liefert Codes und englische Standardtexte; die UI
übersetzt per Code. So bleibt die Einordnung an einer Stelle und die
Sprache bei der Oberfläche.

## D. Inhalt

### D.1 Bericht (Schema `go-fabric.pairing-report/v1`)

- **Kopf:** Versuchs-ID, Rolle (`commissioner` | `commissionee`), Start, Ende,
  Ergebnis, Modulversion, Go-Version, OS/Arch.
- **Eingang:** Code-Art (QR/manuell), Diskriminator, VID/PID aus dem Code,
  Transportwunsch, Netzwerkwahl (Wi-Fi/Thread/keins) — Passcode nie.
- **Umgebung:** Schnittstellen mit IPv6-Status (link-local, ULA, global),
  Multicast-Fähigkeit, mDNS-Stack, BLE-Adapter, Uhrzeitquelle.
- **Discovery:** jeder Kandidat (Transport, Instanz, TXT, Adressen), Rennen
  und Sieger, Dauer.
- **Schritte:** Nummer, Name, Start, Dauer, Ergebnis, Fehler typisiert
  (IM-Status, Cluster-Status, ErrorCode, DebugText), Schrittdaten (z. B.
  BasicInformation des Geräts, Attestierungsurteil mit DAC/PAI-Subjekten,
  PAA-Quelle, DCL-Ergebnis; Netzwerk-Scan, NetworkingStatus, LastConnectErrorValue;
  Operational-Discovery: Antworten, versuchte Adressen, Ergebnis je Adresse).
- **Nachrichten:** jede Nachricht des Versuchs auf Header-Ebene: Zeit,
  Richtung, Session-Art, Exchange, Protokoll/Opcode, MRP-Flags,
  Retransmits, Größe. Nutzlast dekodiert nur für unverschlüsselte
  PASE-Fehler und IM-Statusantworten.
- **Log:** alle Log-Sätze des Versuchs auf Debug-Ebene, unabhängig vom
  Host-Level (versuchsgebundener Mitschnitt).
- **Diagnose:** §D.2.

Größe gedeckelt (Ziel ≤ 2 MiB je Bericht, Kürzung markiert).

### D.2 Diagnose-Katalog

Quelle jeder Signalzeile: Fakten-Notiz `notes/reads/2026-12-14-fact-pairing-report.md`
§2 (matter.js db91886c, chip 6170af84). Der Klassifikator liest die
aufgezeichneten Draht-Signale, nicht nur den Fehlertyp: matter.js fasst jeden
StatusReport während PASE zu „unreachable“ zusammen (`ControllerCommissioner.ts:504-510`),
und ein Fehlertyp, der dem folgt, verliert die Unterscheidung.

**Controller-Seite**

| Code | Verantwortung | Signal | Schritte (Kurzform) |
| --- | --- | --- | --- |
| `device-not-found` | Umgebung/Nutzer | Discovery ohne Kandidaten | Kopplungsmodus, Zurücksetzen, gleiches Netz/VLAN, IPv6/Multicast, BLE-Reichweite |
| `pase-refused` | Nutzer | StatusReport InvalidParam auf PBKDFParamRequest | Kopplungsfenster neu öffnen; ein anderer Versuch lief gerade |
| `pase-no-response` | Umgebung/Nutzer | Kandidat, keine PBKDFParamResponse; quittiert vs. unquittiert getrennt | Fenster offen? anderer Commissioner aktiv? Erreichbarkeit |
| `window-closed` | Nutzer | wie oben, plus Discovery-Beleg (CM=0 oder nur operational record) | Fenster öffnen (Gerät oder bisheriges Ökosystem) |
| `passcode-mismatch` | Nutzer | Pake2 empfangen, `cB` verifiziert nicht | Code neu scannen/eingeben; richtiges Gerät? |
| `device-busy` | Nutzer/Gerät | ArmFailSafe → BusyWithOtherAdmin (oder ein wörtlicher Busy-StatusReport) | anderes Ökosystem schließen, warten |
| `attestation-test-device` | Nutzer | Test-PAA / Test-CD-Signer / CD Typ test oder provisional | „nicht zertifizierte Geräte zulassen“ |
| `attestation-untrusted` | Nutzer/Hersteller | PAA unbekannt, CD-Signer unbekannt | Trust-Store/DCL, Hersteller |
| `attestation-revoked` | Gerät/Hersteller | DAC/PAI widerrufen | Hersteller; **kein** Umgehungsschritt |
| `attestation-invalid` | Gerät | Signatur, Nonce, Kette, VID/PID-Mismatch | Hersteller, ggf. Fälschung; **kein** Umgehungsschritt |
| `attestation-unverifiable` | Umgebung | DCL nicht erreichbar, Uhrzeit passt nicht zum Trust-Store | Internet, Host-Uhr |
| `network-auth-failed` | Nutzer | NetworkingStatus AuthFailure | Passwort / Thread-Dataset |
| `network-not-found` | Nutzer/Umgebung | NetworkNotFound | SSID, 2,4 GHz, Reichweite |
| `network-unsupported` | Umgebung | UnsupportedSecurity, RegulatoryError | Sicherheitsmodus, Regulatorik |
| `network-ip-failed` | Umgebung | IpBindFailed | DHCP/SLAAC im Netz |
| `network-connect-failed` | offen | OtherConnectionFailure, UnknownError; `errorValue` mitführen | Neustart Gerät/AP |
| `operational-not-discovered` | Umgebung | nach AddNOC keine operationale DNS-SD-Antwort | mDNS, Thread-Border-Router |
| `operational-no-response` | Umgebung | Antwort, Sigma1 unbeantwortet | IPv6-Routing |
| `failsafe-expired` | Gerät/Umgebung | NoFailSafe, FAILSAFE_REQUIRED, CASE NoSharedRoot; welches der drei, wird mitgeführt | Gerät neu starten, Abstand, erneut |
| `commissioning-timeout` | Umgebung | eigenes Gesamtbudget abgelaufen (Gerät evtl. noch armiert) | erneut, ggf. Gerät neu starten |
| `fabric-table-full` | Nutzer | AddNOC TableFull, oder vorab CommissionedFabrics ≥ SupportedFabrics | Gerät aus einem Ökosystem entfernen |
| `already-on-this-fabric` | Nutzer | AddNOC FabricConflict | ist bereits gekoppelt |
| `terms-required` | Nutzer | ErrorCode 5/6/7 oder `TermsRequiredError` | Bedingungen bestätigen |
| `host-no-ipv6` / `host-no-ble` | Umgebung | Umgebungsprüfung | Host konfigurieren |
| `cancelled` | — | Abbruch durch Aufrufer | keine |
| `internal` | dieses Modul | alles andere | Bericht herunterladen, Issue anlegen |

NetworkingStatus OutOfRange, BoundsExceeded, NetworkIdNotFound, DuplicateNetworkId
sind `internal`. Ein fehlendes SSID im ScanNetworks-Ergebnis ist ein Hinweis
im Bericht, kein Urteil (matter.js läuft danach weiter, `ControllerCommissioningFlow.ts:1757-1773`).

**Geräteseite** — Primärschlüssel ist *(letzter empfangener Kommissionierungsbefehl,
wie der Fail-Safe endete: Timer | ArmFailSafe(0) | PASE-Session geschlossen)*.
Beide Referenzen verwerfen die Ursache des Fail-Safe-Endes (chip
`FailSafeContext.cpp:88`, matter.js `DeviceCommissioner.ts:160-174`); der
Recorder hält sie fest.

| Code | Signal | Schritte (Kurzform) |
| --- | --- | --- |
| `controller-never-connected` | Fenster abgelaufen, kein PBKDFParamRequest; ob der commissionable record angefragt wurde, wird mitgeführt | Netz/VLAN, IPv6/Multicast, mDNS |
| `passcode-attempts` | Pake3 `cA`-Mismatch | richtigen Code verwenden |
| `pase-abandoned` | PASE begonnen, 60-s-Timer oder InvalidParam vom Peer | erneut, Verbindung prüfen |
| `window-closed-after-failures` | 20-Versuche-Grenze schloss das Fenster | Fenster neu öffnen |
| `controller-stopped-after-attestation` | nach AttestationRequest kein CSRRequest; Unterfall `disarmed-after-extension` (Re-Arm auf Delegate-Timeout, dann Disarm) > `disarmed` > `session-closed` > `timer-expired` (= Kontaktverlust) | „trotzdem hinzufügen / nicht zertifizierte zulassen“ **nur** bei den ersten beiden |
| `controller-never-operational` | AddNOC Ok, kein Sigma1 vor Fail-Safe-Ende (getrennt: Sigma1 kam, CASE scheiterte → `internal`) | mDNS, IPv6 zum Controller |
| `commissioning-complete-missing` | CASE auf neuer Fabric, kein CommissioningComplete; abgelehntes CommissioningComplete (InvalidAuthentication) eigener Fall | Controller neu starten, erneut |

Die UI gruppiert nach Verantwortung; die Feinheit der Codes ist für Bericht,
KI und Issue.

### D.3 Geheimnisse und Privatsphäre

**Nie im Bericht, in keiner Fassung** (Fakten-Notiz §3): Passcode und die
rohe Onboarding-Nutzlast (QR-String, manueller Code — sie *sind* der Passcode;
der Bericht führt nur abgeleitete Felder), PASE-Verifier, SPAKE2+-Interna
(w0/w1/L, Ke, Bestätigungsschlüssel), Attestierungs-Challenge, Wi-Fi-Passwort,
Thread-Dataset außer Kanal und Active Timestamp (Allow-List, nicht Deny-List:
Netzwerkschlüssel und PSKc fallen so sicher heraus), IPK, ICD-Registrierungsschlüssel,
CASE-Resumption-Secret, private Schlüssel, Session-Schlüssel, PDC-Identitäten.
Invoke-**Request**-Nutzlasten werden nie dekodiert (AddNOC trägt den IPK,
AddOrUpdateWiFiNetwork die Credentials, OpenCommissioningWindow Verifier und
Salt); von PASE nur der StatusReport (General Code, Protocol ID, Protocol Code).

**Der Log-Mitschnitt ist der Hauptpfad für ein Leck.** Bereinigung geschieht an
der Quelle über typisierte slog-Attribute (Schlüssel-Liste der sensiblen
Attribute, Werte ersetzt), nicht per Regex über Text; der eigene Code loggt
SSID, Adressen und IDs nur als Attribute. Ein Test hält das fest: ein
vollständiger Kopplungsversuch mit bekanntem Passcode, SSID-Passwort und Dataset
darf keinen dieser Werte in einer der beiden Fassungen enthalten.

**Zusätzlich in der öffentlichen Fassung ersetzt:** IP-Adressen (Klasse bleibt:
link-local/ULA/global), MAC, BLE-Adapteradresse, Extended Address, SSID und
NetworkID/LastNetworkID, Thread-Netzname/Extended PAN ID/Mesh-Local-Prefix/PAN ID,
Instanznamen, TXT `RI` und `DN` (entfernt), Seriennummer, DAC/PAI-Seriennummern
und Key-IDs (VID/PID und PAA-Subjekt bleiben), Fabric-/Node-IDs, Resumption-IDs,
ICD-Check-in-Node-ID, Hostname und Pfade; Scan-Ergebnisse nur als Anzahl plus
der Treffer. Ersetzte Identifikatoren sind je Bericht stabil gehasht, damit
Bezüge lesbar bleiben.

### D.4 Aufbewahrung

Die letzten N Berichte (Standard 20) im Speicher; persistiert über `store`,
damit der Bericht einen Neustart überlebt — nach einem Fehlschlag wird oft
neu gestartet. Erfolgreiche Berichte ohne Log/Nachrichten (kompakt),
fehlgeschlagene vollständig.

## E. Wellen

1. **PR-A go-fabric:** `pairreport/` + Controller-Recorder + Klassifikator +
   Parity-/Golden-Tests (je Diagnose ein Fall aus einem chip-tool- bzw.
   Fabric-Test-Szenario) + Doku-Seite. Register-Zeile *Ahead of matter.js*.
2. **PR-B go-fabric:** Node-Recorder (Geräteseite) + Codes.
3. Release go-fabric **v0.40.0** mit PR-A und PR-B.
4. **go-fabric-server:** WS + Download; **go-fabric-ui:** Fehlerpanel —
   mit dem Bump der Konsumenten auf v0.40.0.

## F. Besser als andere, besser als vorher, der richtige Schnitt

- **Besser als andere** (Fakten-Notiz §1): matter.js hat typisierte Fehler
  und strukturierte Attestierungsbefunde (`DeviceAttestationValidator.ts:33-107`),
  aber kein Versuchsbündel, keine Verantwortung, keine Schritte. matterjs-server
  hat einen Fehlergrund mit sechs Werten und Nutzertext samt Hinweis auf
  Testzertifikate (`ws-client/src/models/model.ts:1756-1763`,
  `ControllerCommandHandler.ts:305-347`) — eine Einordnung, aber grob, ohne
  Bericht und nur für den Controller. chip hat `CompletionStatus` mit
  fehlgeschlagener Stufe und typisiertem Unterstatus (`CommissioningDelegate.h:179-200`)
  — das Vorbild für unsere Schrittfehler; chip-tool selbst liefert nur sein Log.
  HA bietet einen allgemeinen Diagnose-Dump (`diagnostics.py:41-70`).
  Neu ist die Kombination: ein versionierter, zweistufig bereinigter Bericht
  je Versuch, eine feine Diagnose aus Draht-Signalen statt aus Fehlertypen,
  geführte Schritte — und das für **beide** Rollen; die Geräteseite hält dabei
  fest, wie der Fail-Safe endete, was beide Referenzen verwerfen.
- **Besser als vorher:** heute bleibt vom Fehlschlag ein Satz im Trace und
  der letzte Schritt; der Rest ist im Ring überschrieben oder lag unter dem
  Log-Level.
- **Schnitt:** Einordnung im Modul (Matter-Wissen, für jeden Einbetter), Transport
  im Server, Sprache und Führung in der UI, Issue-Ziel beim Host. Kein
  `contract/`-Eintrag: der Host liefert nichts, er liest nur.

## G. Owner-Entscheidungen (2026-12-14)

| Frage | Wahl |
| --- | --- |
| Rollen | Beide, ein Format; Controller zuerst (PR-A), Geräteseite danach (PR-B) |
| Datenschutz | Zwei Fassungen: Vollbericht (lokal/KI, ohne Geheimnisse) + bereinigte Issue-Fassung (§D.3) |
| Zeitpunkt | Sofort (2026-12-14). Die Konsumenten-Migration auf v0.37.0 entfällt (Owner); die Konsumenten ziehen direkt auf v0.40.0 |
| Release | Das Feature erscheint als v0.40.0 (v0.39.0 ist seit 2026-12-13 veröffentlicht) |

Vom Konzept angenommen (Begründung jeweils in §C/§D): D.4 Aufbewahrung (20,
persistiert, Erfolge kompakt); versuchsgebundener Debug-Mitschnitt immer an;
Codes im Modul, Texte in der UI; Issue-URL beim Host; neues öffentliches Paket
`pairreport`; der feinere Katalog nach der Fakten-Notiz (rund 25 statt 12 Codes —
die UI gruppiert nach Verantwortung). Sie gehen beim Start der Welle in den Wellenplan unter
„Angenommene Entscheidungen“.

## H. Erweiterung: ein Rahmen für alle Vorgänge (Owner 2026-12-14)

Der Kopplungsbericht ist die erste Art eines allgemeinen **Diagnoseberichts**.
Paket `diagreport/` (statt `pairreport/`): Rahmen = Umschlag (Schema
`go-fabric.diagreport/v1`, `Kind`, Kopf, Umgebung, Zeitlinie, Nachrichten,
Log-Mitschnitt, Diagnose), Recorder mit versuchsgebundenem Debug-Mitschnitt,
Bereinigung an der Quelle, zwei Fassungen, Aufbewahrung je Art, Klassifikator
je Art hinter einer Schnittstelle. Jede Art bringt ihren Katalog.

| Art | Rolle | Auslöser | Inhalt über den Rahmen hinaus | Hilfe |
| --- | --- | --- | --- | --- |
| `pairing` | beide | jeder Kopplungsversuch | §D | §D.2 |
| `reachability` | beide | laufend (Ring auf `diagevent`), Bericht auf Abruf oder bei „offline“-Übergang | je Fabric/Node: Sessions, Subscriptions (Intervalle, letzte Meldung, Abbruchgrund), Adressen mit Ergebnis, mDNS-Verkehr, Resumption, CASE-Versuche, ICD | Controller/Hub neu starten, IPv6, mDNS-Reflektor, Border-Router, Gerät aufwecken |
| `composition` | Gerät | Reassemble; auf Abruf | Zusammensetzung vorher/nachher, PartsList/ConfigurationVersion, Lesezugriffe der Controller danach | Ökosystem-Verhalten bei neuen Bridged Devices |
| `command` | Gerät | auf Abruf, Ring je Endpoint | letzte Befehle/Schreibzugriffe mit IM-Status, Laufzeit, Host-Port-Antwort | Host-Mapping vs. Matter-Ablehnung (richtiges Repository) |
| `ota` | beide | jeder Update-Vorgang | Query/Apply, BDX-Blöcke, Zustimmung, Image-Prüfung | Neustart, Akku/ICD, Speicher |
| `camera` | Controller | jede Stream-Sitzung | Transport-/WebRTC-Aushandlung, Codec | Netz/NAT, Codec |
| `startup` | beide | jeder Start, Selbsttest | Schnittstellen, IPv6, Multicast-Beitritt, Port-Bindung, Store-Schema/Migration/Sperren | Host konfigurieren |

Reihenfolge der Wellen, alle in **v0.40.0** (Owner): A Rahmen + Koppeln
(Controller) → B Koppeln (Gerät) → C Erreichbarkeit → D Zusammensetzung +
Befehle → E OTA + Kamera → F Start/Store. Jede Art beginnt mit einer
Fable-Fakten-Notiz zu ihren Signalen. Server und UI danach, generisch über `Kind`.

## I. So vollständig wie möglich (Owner 2026-12-14)

Ergänzungen zu §H, damit jede bekannte Stelle einen Bericht und eine Führung hat:

1. **Fabric-Lebenszyklus** gehört zu `reachability`: AddNOC/UpdateNOC/RemoveFabric
   mit Absender-Fabric und Zeit, Fabric-Tabelle vorher/nachher, Fail-Safe-Rollbacks.
   Hilfe: „von welchem Ökosystem entfernt“, erneut koppeln.
2. **Funk beim Koppeln (Geräteseite, M7)** gehört zu Welle B: BLE-Advertising,
   BTP-Handshake und -Fenster, Wi-Fi-Verbindungsversuche (wpa_supplicant-Zustände,
   Gründe), Übergang BLE → IP.
3. **Host-Abschnitte.** Der Rahmen nimmt Abschnitte vom Host auf: ein Host
   registriert am Facade einen Lieferanten je Art (z. B. go-hamapping: Mapping-Entscheidung
   je Entität; loom: CCU-Kanal). Kein `contract/`-Eintrag — ein Funktionswert am
   Facade, der strukturierte, bereits bereinigte Daten liefert; der Rahmen
   wendet trotzdem die öffentliche Bereinigung an. So zeigt `command` nicht nur
   „Host-Port lehnte ab“, sondern warum.
4. **Aktive Proben statt nur Beobachtung**, wo das Modul die Umgebung prüfen
   kann (`startup`, auf Abruf auch `reachability`): Multicast-Loopback, eigener
   DNS-SD-Record per Abfrage auflösbar, IPv6-Adressen und Routen je Schnittstelle,
   Port-Bindung, Uhrzeit-Plausibilität, DCL-Erreichbarkeit. Ergebnis als Befunde
   mit Schritten.
5. **Ökosystem-Kennung.** Jeder Bericht ordnet Fabrics dem Ökosystem zu
   (AdminVendorID / RCAC-VendorID), damit Schritte ökosystemspezifisch sein
   können („Apple Home: …“). Was ein Ökosystem intern entscheidet, bleibt
   unsichtbar; der Bericht sagt das ausdrücklich, statt zu raten.
6. **Server, UI, Hosts.** Welle G: go-fabric-server — WS/HTTP generisch über
   `Kind`, eigene Art `server` (Protokollversion, WS-Abbrüche, Konsumentenversionen);
   go-fabric-ui — Diagnoseseite für alle Arten, Fehlerpanel im Kopplungsdialog,
   „offline“-Hinweis am Node mit Bericht, Download beider Fassungen, Issue-Text,
   Issue-URL vom Host. Welle H: go-hamapping und go-ha2fabric liefern ihre
   Host-Abschnitte und binden die UI ein; loom folgt in seiner nächsten Welle.
7. **Katalogpflege.** Jedes Issue mit Diagnose `internal` endet, wenn die Ursache
   klar ist, in einem neuen Code mit Test (`docs/` beschreibt den Ablauf); der
   Issue-Text nennt Schema-Version und Code, damit die KI-Analyse das erkennt.

Grenzen, die bleiben und im Bericht benannt werden: interne Entscheidungen der
Ökosysteme, Netzinfrastruktur jenseits der Proben, Thread-Mesh (kein eigener
Funk), Host-Logik ohne gelieferten Abschnitt.
