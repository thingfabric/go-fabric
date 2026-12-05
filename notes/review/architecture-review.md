# Architektur-Review — Urteil gegen die Ziele des Owners (Pass 1 + Pass 2 + Pass 3 + ADR-Abgleich)

Stand `cb0801c49` (Branch `typed-ids-and-seams`, ohne Commits über `main`), 2026-12-05.
Ersetzt die Fassung nach Pass 2 vom selben Tag. Mit Pass 3 ist dies das Urteil über den
handgeschriebenen Code des Moduls; was davon nur ein Pass gelesen hat, steht in
Abschnitt 4.

**Grundlage.**

- **Pass 1:** 13 Review-Berichte (je Paketgruppe ein Opus-Review, darüber die
  Fable-Verifikation jedes high/medium-Befunds). In vier Gruppen — `bridge`,
  `cluster/core`, `node`/`device`/`contract`/`surface`, `im`/`endpoint`/`store`/`schema`
  — waren nur 12–17 % zeilenweise gelesen.
- **Pass 2 (Abdeckungs-Pass, Kern):** dieselben vier Gruppen in 17 Chunks (k00–k16),
  nach Angabe der Reviewer 132 634 von 132 634 Zeilen gelesen, kein Chunk gescheitert,
  jede `missed`-Liste leer; wieder Fable-Verifikation jedes high/medium-Befunds.
- **Pass 3 (Abdeckungs-Pass, Rest):** die Pakete außerhalb des Kerns in 25 Chunks
  (r00–r24), nach Angabe der Reviewer 197 128 von 197 128 Zeilen gelesen; 49 Befunde
  von Fable als medium bestätigt, 0 high. Mir lag die verdichtete Fassung vor
  (`pass3-compact.json`): je Chunk die Urteile je Ziel, die Stärken, die bestätigten
  Befunde mit einer auf 700 Zeichen gekürzten Verifikationsnotiz und zwei Zähler
  („low oder herabgestuft", „widerlegt"). **Zwei Paketgruppen lagen nicht in Pass 3**
  (Zeilenzählung in Abschnitt 4): `examples/` und die Cluster-Gruppe `camera`,
  `jointfabric`, `tls`, `threadbr`, `netinfra`, `media`, `lock`, `closure`,
  `servicearea`. Für sie gilt weiter Pass 1.
- **ADRs:** alle 33 unter `docs/adr/` für das Urteil nach Pass 2 selbst gelesen,
  mindestens Entscheidung und Konsequenzen (0026 ganz); für Pass 3 die einschlägigen
  Stellen erneut (Abschnitt 5.4). Jede ADR-Aussage unten ist am Text geprüft; wo nur
  eine Verifikationsnotiz die Quelle ist, steht „unverifiziert".
- `CLAUDE.md`; `notes/review/seams-verdict.md` (Empfehlung und Migrationsskizze
  `:148-163` gelesen, die Tabelle nicht).

**Was gemessen ist und was nicht.**

- Verwendet sind nur Befunde mit Fable-Verdikt *confirmed* oder *downgraded*, mit der
  Schwere **nach** Verifikation. In Pass 1 und 2 blieb kein high/medium-Befund ohne
  Verdikt (`verified=null`: 0); für Pass 3 ist das nicht geliefert — geliefert sind
  die 49 bestätigten und die beiden Zähler.
- Low-Befunde der Reviewer sind **absichtlich unverifiziert**; sie stehen in keiner
  Tabelle und tragen kein Urteil. Wo unten ein low-Fund erwähnt ist, steht das dabei.
  Dasselbe gilt für die Urteile je Ziel und die Stärken der Pass-3-Chunks: Angaben der
  Reviewer, nicht von Fable gegengelesen.
- Für dieses Urteil selbst am Code nachgelesen sind nur vier Stellen:
  `bridge/fields_reader_groupkeys.go:74-91`, `clock/context.go:25-51`,
  `clock/nowalldeadline_test.go:22`, und per grep, dass `bridge/*.go` kein
  `ConnectPeer`/`ConnectOtaProvider` mehr deklariert. Für die Fassung nach Pass 3 kam
  kein Code-Nachlesen hinzu (kein Widerspruch zwischen den Pässen verlangte es),
  nur eine Zeilenzählung per Skript (Abschnitt 4) und die ADR-Stellen in 5.4. Alles
  andere stammt aus den Berichten und ihren Verifikationsnotizen.
- `make race`, `make ci` und Tests liefen in keinem Pass. Aussagen zu Races, Deadlocks
  und Lock-Reihenfolgen sind aus dem Code geschlossen, nicht reproduziert. Ausnahme:
  der Panic in `mattercert.NewVerifier` (#3), in Pass 1 und erneut in Pass 3 per
  Scratch-Lauf gemessen.
- **Nicht Gegenstand, ausdrücklich:** Verhaltensparität mit matter.js und
  Zertifizierbarkeit — von diesem Review nicht gemessen; wo ein Befund einen
  Paritätsaspekt hat (#117, #137, #177), ist nur der Architekturteil gewertet. Ebenfalls
  nicht neu gezählt, weil bekannt und entschieden: die typed-ID-Welle (bare `uint`-IDs →
  typisierte IDs) und die Seam-Entscheidungen aus `notes/review/seams-verdict.md`
  (76 Seam-Variablen, Tally a 6 · b 21 · c 49).
- **Nicht reviewt:** `script/`, `notes/`, `internal/chipdm`, `internal/chiptool`,
  generierter Code, Tests.

**Zahlen nach Verifikation.**

| Ergebnis | Pass 1 | Pass 2 | Pass 3 | Summe |
| --- | --- | --- | --- | --- |
| high/medium von den Reviewern gemeldet | 195 | 115 | nicht geliefert | — |
| high bestätigt | 1 | 0 | 0 | **1** |
| medium (bestätigt oder von high herabgestuft) | 105 | 42 — davon 37 neue Zeilen, 5 erweitern Zeilen aus Pass 1 | 49 — davon 34 neue Zeilen, 15 in 14 bestehenden Zeilen (5 Dubletten, 10 Erweiterungen) | **176 Zeilen** |
| auf low herabgestuft | 85 | 69 | 337 als ein Zähler „low oder herabgestuft" — enthält die low-Funde der Reviewer, nicht trennbar | — |
| widerlegt | 4 | 4 | 7 (Inhalt nicht geliefert) | 15 |

Pass 2 meldete drei Befunde als *high*; alle drei hielten als medium (#107, #108, #130).
Die Zahlen für Pass 2 sind meine Auszählung der Verdikte, nicht eine gelieferte Summe.
In Pass 3 nennen die Urteile der Chunks drei Befunde „high" (#144, #146, #147), zwei
Verifikationsnotizen sagen „downgraded" (#145, #165); alle fünf stehen als medium
„v. high". Ob weitere der 49 als high gemeldet waren, ist aus der verdichteten Fassung
nicht zu entnehmen. Kein Befund aus Pass 3 fiel am ADR-Abgleich (Abschnitt 5.4).

Widerlegt in Pass 1: die Fassaden-Aliase in `node` und in `controller` (ADR 0025
Prinzip 3), `icd.Sender.Send` (spiegelt matter.js `IcdCheckInSender.ts:45-69`), die
Kapazität in `RefreshNode` (`by_design.md:6792`). Widerlegt in Pass 2: `EmitEvent`
verwirft eine nicht kodierbare Payload (Owner-Entscheidung 701,
`notes/review/2026-11-13/decisions.md:1118`, `by_design.md:646-652`); der
CommissionerControl-Slot läuft nie ab (`by_design.md:4131`, Entscheidung 150); der
Store-Port sei generisch zu schneiden (`by_design.md:5321-5340`
BD-Matter-StorePort-TypedByArea, ADR 0029 `:39-41`, ADR 0026 Prinzip 7); ICD-Schlüssel
unter einem Schlüssel in derselben Datenbank (ADR 0029 `:45-49`, `by_design.md:5522-5529`,
`docs/security.md:71-76`). Widerlegt in Pass 3: sieben Befunde in den Chunks r01, r07,
r10, r12, r13, r18, r22 — welche, steht in der verdichteten Fassung nicht. Innerhalb
bestätigter Befunde hat die Verifikation Teilbehauptungen widerlegt; sie stehen in der
jeweiligen Zeile (#146, #151, #155 und in der Erweiterung von #6).

## 1. Urteil je Ziel

| # | Ziel | Urteil | Beleg | Geändert durch Pass 2 | Geändert durch Pass 3 |
| --- | --- | --- | --- | --- | --- |
| 1 | Herausragende Architektur, one shape, kein convenience seam, API für den unbekannten Embedder | **teilweise erfüllt** — Schichtung, Kompositionswurzeln und Fassade tragen; „one shape" ist **nicht erfüllt** | 80 medium-Zeilen (52 aus Pass 1, 14 aus Pass 2, 14 aus Pass 3). ADR 0025/0026 werden eingehalten, wo sie etwas festlegen; die Verstöße liegen in den Prinzipien, die laut ADR 0026 Prinzip 11 keinen Guard haben (2, 5, 6, 8, 9) | Urteil gleich, Befund schärfer: Doppelformen nicht nur an den Rändern, sondern im Kern — `contract.ClusterServer` (#130), `Node.Root()` (#108), Assertions auf konkrete `core`-Typen (#131). Zwei Formentscheidungen (E11, E12) | **Urteil gleich; aus Einzelfunden wird ein Muster über den ganzen Baum.** Drei Klassen wiederholen sich außerhalb des Kerns: (a) Beobachtung in vier Formen — Hook-Struct, Ein-Slot-Setter, `On*`-Abo, `Observer` (#166, #167, #168); (b) eine Fähigkeit eines öffentlichen Ports hängt an einer Type-Assertion, und eine Hülle verliert sie still (#160, #164, #171); (c) das Modul kann, was der Embedder nicht kann (#165, #169, #170, #175). Dazu die Kosten der zwei Stacks (#172, #173, #174). Zwei neue Formentscheidungen (E20, E21). Die Provenienz ist in allen 25 Chunks als dicht beurteilt; ein falsches „Mirrors" ist bestätigt (#177) |
| 2 | Zukunftsweisend | **teilweise erfüllt** — auf Entscheidungsebene erfüllt; von keinem Pass als eigene Kategorie gemessen | Dafür: ADR 0030 (Surface als Wert unter Policies), 0031, 0032 (benennt selbst „No claim of better" und die Richtung: eine Session-Schicht), 0033. Dagegen unverändert: DAC-Schlüssel nur `*ecdsa.PrivateKey` (#54), `MeasurementClass` (#30), Host-Secrets nicht versiegelbar (#50) | Unverändert; nur #50 erweitert | **Unverändert, ein Gegenbeleg mehr.** #54 ist nach vollständiger Lektüre von `secure/` bestätigt, und die Controller-Seite hat `crypto.Signer` schon (BD-Controller-KeysBehindSigner, `by_design.md:4459-4474`) — die Geräteseite ist die Ausnahme, nicht die Regel. Neu: der Client-Stack benennt jeden Träger über einen `*net.UDPAddr` (#159), obwohl ADR 0019 `:71-73` die transportneutrale Abstraktion als Ziel nennt; ein weiterer Träger kostet dort jedes Mal einen Sonderfall |
| 3 | Rich model, dumb bridge; `contract/` stdlib only; `bridge/` Kompositionswurzel | **erfüllt, mit Resten — die Reste liegen in der öffentlichen API** | `contract/` stdlib-only und `bridge` ohne Host-Typ sind nach vollständiger Lektüre nicht widersprochen. Reste: #49–#53 (Pass 1), #128, #129 (Pass 2); 7 Zeilen | Leicht schlechter: Host-Vokabular in `endpoint.Spec`, `DeviceAddress` geht als ProductName auf den Draht (#128); der Default-OTA-Applier ist der des Referenz-Daemons (#129) | **Unverändert, jetzt für den ganzen Baum belegt.** Kein neuer medium-Befund; die Chunks von Pass 3 melden den Schnitt als sauber. Was sie nennen, ist low und unverifiziert: Vokabular eines anderen Hosts — der WebSocket-Form von matterjs-server — in `controller/camera` und `controller/client` (r12–r14; dieselbe Klasse wie #37, #53), ein Host-Daemon und ein Home-Assistant-Name in `mdns` (r20), CCU-Vokabular in Kommentaren der Geräteserver (r07) |
| 4 | Konsistente Typisierung | **teilweise erfüllt** | 36 medium-Zeilen (23 + 7 + 6) | Unverändert, breiter belegt: Strings und bare Integer an Stellen, die die typed-ID-Welle nicht von selbst erreicht (#122, #125, #127, #121) | **Unverändert; drei neue Arten von Lücke.** Der Typ geht genau am Port verloren — Treiber und Cluster casten generierte Enums auf `uint8` und zurück (#41 für `contract.WiFiDriver`, #33 für Privileg und Event-Priorität); Identität per Zeiger statt per Typ (#159); eine exportierte API, die vom GOOS abhängt (#158). Dazu Positionsskalare neben einem vorhandenen Schlüsseltyp (#163), bare Strings für Eigentum (#161), ein geteiltes Struct mit exportierten veränderlichen Feldern (#162) |
| 5 | Idiomatisches Go | **teilweise erfüllt** | 10 medium-Zeilen (8 + 2 + 0) | Unverändert: neun private Status-Fehlertypen (#119), `device.New` mit `context.Background()` (#120) | **Unverändert; keine neue Zeile** (der eine Befund erweitert #21). Die Chunks nennen als wiederkehrende low-Funde, unverifiziert: Lebenszeit-Contexts in Structs, Test-Seams in Produktions-Structs und Paket-Globals, Setter nach der Konstruktion, veränderliche exportierte Globals. Gegenläufig, in fast jedem Chunk: `%w`, Sentinels und `errors.Is/As` sind durchgängig richtig benutzt |
| 6 | Robustheit: Fehlerbehandlung, Nebenläufigkeit, Sicherheit | **teilweise erfüllt** | 1 high (Pass 1), 42 medium-Zeilen (16 + 12 + 14). Unter den verifizierten Befunden ist kein nachgewiesenes Race und kein nachgewiesener Deadlock; nichts davon ist durch einen Lauf belegt | Urteil gleich, Grundlage anders: kein neuer high in den ganz gelesenen Sicherheitspfaden des Kerns. Neue Klasse: der Lebenszyklus meldet Erfolg nach unvollständiger Arbeit (#109, #110) | **Urteil gleich, Vorbehalt kleiner.** Kein high in 197 128 Zeilen, darunter `secure/*`, `client/handshake`, `client/exchange`, `transport/*`, `tlv`, `mdns` ganz — die Einschränkung „die Client-Seite der Sicherheitspfade ist eine Stichprobe" entfällt. Die Klasse aus Pass 2 ist kein Kernproblem, sondern modulweit: **Erfolg wird gemeldet, obwohl nichts oder nur ein Teil geschah** — Null-`Result` liest als Success (#144), `Close`/`Release` geben `nil` (#151), Mutatoren nach gescheitertem Speichern (#1, #6 erweitert), jeder Diagnosefehler wird Erfolg (#157), eine Schleife gibt still auf (#156). Zweite Klasse: `Close` wartet nicht oder unbegrenzt (#153, #154, #155; ADR 0026 Prinzip 5). Ein Fail-open in einem Sicherheitspfad, über keinen Pfad im Baum erreichbar (#145) |

Zählweise: jede Zeile einmal, nach dem zuerst genannten Ziel. Pass 3 ordnet seine
Befunde zehn Kategorien zu; hier sind sie auf die sechs Ziele gelegt: typing → 4,
idiomatic-go → 5, api-one-shape, two-class-api und provenance → 1, error-handling,
concurrency und security → 6 (module-host-cut → 3 und complexity → 1 kamen unter den
bestätigten nicht vor).

## 2. Bestätigte Befunde high/medium

Schwere nach Fable-Verifikation; sortiert nach Schwere (high, dann medium). Innerhalb
medium zuerst die Zeilen aus Pass 1 (#2–#106), dann die aus Pass 2 (#107–#143), dann die
aus Pass 3 (#144–#177), jeweils nach Ziel 6 → 5 → 4 → 3 → 2 → 1; die Nummern aus Pass 1
und 2 sind unverändert, damit Verweise halten. „v. high" = von high herabgestuft.
„Bruch" = bricht die öffentliche API. „Pass 1 + 2", „Pass 1 + 3" = Zeile aus Pass 1,
die ein späterer Pass erweitert oder erneut gefunden hat (Listen unter der Tabelle).
Die Vorschläge sind die der Reviewer, gekürzt; wo Verifikation oder ADR-Abgleich einen
Vorschlag einschränkt, steht das dabei oder in Abschnitt 5. Für die Zeilen aus Pass 3
sind die Zeilenangaben die der Verifikationsnotiz, wo sie die des Reviewers korrigiert.

| # | Ziel | Schwere | Titel | file:line | Vorschlag | Bruch | Quelle |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 6 | **high** | Persistenzfehler nach erfolgreichem Commissioning werden geloggt und verworfen; der Knoten geht beim Neustart verloren | `controller/client/fabricops.go:268-275`, `controller/client/record.go:770-805`, `controller/client/node.go:449-460` | `Commission` und die Record-Mutatoren geben den Save-Fehler zurück. (`Registry.Erase` ohne Fehler ist zitierter matter.js-Spiegel, Zitat nicht nachgelesen) | ja | Pass 1 + 3 |
| 2 | 6 | medium | `AnnounceFabric`/`WithdrawFabric` verschlucken Publish-Fehler (Debug-Log), `AnnounceCommissioning` gibt sie zurück | `bridge/bridge.go:3028-3110`, `:3205-3215` | Beide geben `error` zurück | ja | Pass 1 |
| 3 | 6 | medium (v. high) | `mattercert.NewVerifier` panikt bei leerem Root-Key (gemessen); kein Wire-Pfad gefunden | `secure/mattercert/verify.go:245-246` | Länge zuerst prüfen; Testfall nil/leer | nein | Pass 1 + 3 |
| 4 | 6 | medium (v. high) | `Verifier` nimmt eine `TimeSource`, die nie gelesen wird; die Doku verspricht eine Gültigkeitsprüfung, die (matter.js-konform) nicht stattfindet | `secure/mattercert/verify.go:31-62`, `:257`, `:681-691` | `TimeSource`/`FixedTime` entfernen, Verhalten mit Zitat dokumentieren | ja | Pass 1 |
| 5 | 6 | medium (v. high) | `Trust(None)` ist dokumentiert, wird von `controller.New` aber abgelehnt | `controller/open.go:95-97`, `controller/controller.go:445-446` | `None` liefert einen expliziten leeren Store | nein | Pass 1 + 3 |
| 6 | 6 | medium | Öffentliche Lookups loggen den Fehler und geben `bool` zurück; „nichts" und „fehlgeschlagen" sind nicht unterscheidbar | `controller/dcl/certstore.go:470-511`, `:817-833`; `dcl/ota.go:101-143`; `controller/softwareupdate/images.go:688-691` | `(T, error)` mit Sentinel `ErrNotFound` | ja | Pass 1 + 3 |
| 7 | 6 | medium | `ResumptionStore`/`peer.Store` ohne `ctx`; Store-Fehler liest sich als „kein Record" | `client/handshake/resumption.go:52-68`, `client/handshake/store_resumption.go:47-61`, `client/peer/store.go:18-25` | ctx-first, `(rec, found, err)` | ja | Pass 1 |
| 8 | 6 | medium (v. high) | AdministratorCommissioning überspringt die Fail-Safe-Vorbedingung, wenn die Probe nicht verdrahtet ist (fail-open-Default; nur `node` verdrahtet) | `cluster/wire/admincommissioning.go:321-330`, `:406-407` | Probe als Pflichtfeld der Config, bei Konstruktion abgelehnt; ein Konstruktor | ja | Pass 1 |
| 9 | 6 | medium | Thermostat-Host-Setter loggen Ablehnungen und geben nichts zurück; `sinkError` bricht die Fehlerkette (`%v`) | `cluster/thermo/thermostat_server.go:825-857`, `:958-963` | Setter geben `error` zurück, `%w` | ja | Pass 1 |
| 10 | 6 | medium | DeviceEnergyManagement stempelt den Command-Origin auf ein serverweites Atomic; paralleler Host-Set oder zweiter Invoke wird falsch gestempelt (geschlossen, nicht getestet) | `cluster/energy/devicemanagement.go:252-255`, `:479-483`, `:1284-1289` | Origin explizit durchreichen wie `EvseServer.setLockedFrom` | nein | Pass 1 |
| 11 | 6 | medium | `AttributeValueWriter` kodiert einen unbekannten Typ als TLV null, ohne Fehler und ohne Log | `cluster/wire/appcodec.go:31-40` | Fehler statt null; braucht eine Signaturänderung an `im.AttributeValueWriter` (siehe #33, E7) | ja | Pass 1 |
| 12 | 6 | medium (v. high) | TLS `publish()` kann eine ältere Liste nach einer neueren servieren (Snapshot unter `mu`, Store ohne Lock) | `cluster/tls/client.go:209-213`, `cluster/tls/certificates.go:285-289` | `pub`-Mutex über Snapshot und Store, wie `camera.Provider.change` | nein | Pass 1 |
| 13 | 6 | medium (v. high) | Schlüsselerzeugung des Locks hängt an einer Paket-globalen Map, keyed nach Wrapper-Wert; zwei Wrapper eines Stores erzeugen zwei Schlüssel (dokumentierter Vertrag, `by_design.md:5063`) | `cluster/lock/keylock.go:19-63`, `cluster/lock/auth.go:26-30` | Atomares create-if-absent auf dem `AuthStore`-Port | ja | Pass 1 |
| 14 | 6 | medium | Hintergrundarbeit ohne Besitzer: Goroutinen auf `WithoutCancel`, kein `MatterQuiesce`/`Close` in `threadbr` und `jointfabric`, `Wait()` ohne ctx | `cluster/threadbr/management.go:376-386`, `cluster/jointfabric/datastore.go:532-545`, `cluster/jointfabric/datastore_commands.go:95-107`, `cluster/camera/provider_cap.go:405-429` | Ein Lifecycle je Server: `Close/MatterQuiesce(ctx)` beendet einen servereigenen Context und wartet mit Frist | ja | Pass 1 |
| 15 | 6 | medium | Host-Setter verwerfen Eingaben still (No-op, Kürzen, `_ = change(...)`) | `cluster/closure/closurecontrol_server.go:828-843`, `:983`, `:1004-1013`; `cluster/camera/avsettings.go:397-404`, `:491-541` | Jeder Host-Setter gibt `error` zurück (`ErrNotServed`, `ErrInvalidValue`) | ja | Pass 1 |
| 16 | 6 | medium | bluez-Central startet `deliver`- und `Disconnect`-Goroutinen, auf die `Close` nicht wartet; ein Callback kann nach `Close` laufen | `ble/bluez/central_linux.go:886-902`, `:150-181` | WaitGroup auf Central-Ebene wie `ble/esphome/gatt.go:458-462` | nein | Pass 1 |
| 17 | 6 | medium | Messages-Presenter wird aufgerufen, bevor die Nachricht eingereiht ist; der Host pollt 100 × 10 ms | `cluster/core/messages.go:371`, `examples/reference-bridge/messages.go:85-90` | Presenter nach dem Einreihen rufen oder die Nachricht übergeben | ja | Pass 1 |
| 18 | 5 | medium | `cluster/core`: breite Set\*/Attach\*-Flächen nach der Konstruktion mit Reihenfolgeregeln; Logger mal Config-Feld, mal Setter; `core.Config` für BasicInformation | `cluster/core/diagnostic_logs.go:233-309`, `cluster/core/general_diagnostics.go:372-383`, `cluster/core/basic_information.go:209` | Ein `<Cluster>Config` je Server; Setter nur für echte Spätbindung | ja | Pass 1 |
| 19 | 5 | medium | Schema-Snapshot als exportierte, veränderliche Maps neben Accessor-Funktionen | `schema/clusters.go:13`, `:152`; `schema/devicetypes.go:20`, `:115`, `:220`, `:841`; `schema/lookup.go:13-56` | Generator gibt unexportierte Maps aus plus Iterator (Änderung in `script/generate_matter_schema.go`) | ja | Pass 1 |
| 20 | 5 | medium | Controller-Stores ohne `ctx`; `ca.SettingStore` setzt `context.Background()` ein | `controller/client/store.go:18-39`, `controller/ca/ca.go:132-137`, `controller/ca/persist.go:162`, `:182` | `ctx` auf Load/Save aller drei Interfaces | ja | Pass 1 |
| 21 | 5 | medium | Gespeicherter Context, ignoriertes `ctx`, `context.Background()` für Store-I/O | `cluster/lock/doorlock_server.go:328`, `:445`, `:484`; `cluster/closure/closurecontrol_server.go:411`; `cluster/servicearea/servicearea.go:611` | `ctx` als Parameter überall, wo I/O geschieht; `AttributeSetter.SetAttributes` braucht dafür eine Interface-Änderung | ja | Pass 1 + 3 |
| 22 | 5 | medium | `NewServer` panikt in `valve`, gibt in `fan`/`pump`/`opstate` einen Fehler zurück; panikende Zwillinge heißen nicht `Must…` | `cluster/valve/valve_server.go:293-299`, `cluster/light/colorcontrol_server.go:435-446`, `cluster/cover/windowcovering_server.go:453-459` | Nur der fehlerliefernde Konstruktor, modulweit `New` | ja | Pass 1 |
| 23 | 5 | medium | Exportiertes Embedding legt `specserver.Elements` und `DataVersionTracker.Bump()` in die öffentliche Methodenmenge | `cluster/onoff/server.go:169`, `cluster/measurement/measurement.go:290`, `cluster/filter/filter.go:153-156`, `cluster/sensing/occupancy.go:100-101` | Unexportierte Felder, nur Contract-Methoden weiterleiten | ja | Pass 1 |
| 24 | 5 | medium | BLE-Plattform-Konstruktoren blockieren ohne `ctx` (esphome bis 30 s, nicht abbrechbar); `wpasupplicant.New` nimmt eines | `ble/esphome/central.go:161-189`, `ble/bluez/central_linux.go:124`, `ble/bluez/peripheral_linux.go:236` | Führendes `ctx` in allen drei Konstruktoren | ja | Pass 1 |
| 25 | 5 | medium | `bootid`: Prozess-Globals statt `node.Config`, exportierter Test-Hook `SetForTest`, latentes Race, Host-Vokabular | `bootid/bootid.go:14`, `:21-22`, `:30-37`, `:66`, `:86-94` | Rotation als Option je Knoten; Globals und `SetForTest` entfernen | ja | Pass 1 |
| 26 | 4 | medium (v. high) | `defaultAttributeValueWriter`: 526-Zeilen-Typeswitch auf `any`; unbekannter Typ geht (nach Warn-Log) als null auf den Draht | `bridge/reply.go:726-1251` | `Encodable` verlangen, Fehlerstatus statt null | ja | Pass 1 + 2 |
| 27 | 4 | medium | `OperationalSessionLookup` implementiert jede Capability unbedingt; der Code braucht eine versteckte anonyme Interface-Probe | `bridge/handlers.go:1563-1573`, `:1676-1697`; `bridge/subscribe.go:3372` | Resolver-Struct im Konstruktor; Methodenmenge entspricht dem Verdrahteten | ja | Pass 1 |
| 28 | 4 | medium | Handgeschriebene `uint8`-Enum-Konstanten duplizieren generierte typisierte Enums (Werte per Test gehalten, Signaturen nicht) | `cluster/core/general_commissioning.go:207-215`, `cluster/core/general_diagnostics.go:226-234`, `:350`; `cluster/core/access_control.go:318-320`; `cluster/core/operational_credentials.go:427-438` | Generierte Enum-Typen in Signaturen und Feldern | ja | Pass 1 |
| 29 | 4 | medium | `Binding.TargetStruct`: Nullwerte und Sentinel für Abwesenheit plus `Present`-Flags; zweite öffentliche Form neben `bindingdef.TargetStruct` | `cluster/core/binding.go:76-120`, `:362` | Nur die generierte Form | ja | Pass 1 |
| 30 | 4 | medium (v. high) | Registrierte `MeasurementClass`-Werte sollen persistiert werden, hängen aber an Registrierreihenfolge und Modulversion (kein Aufrufer in Repo und vier Konsumenten) | `contract/matter.go:453-464`, `:497`, `:586-616` | Der Host liefert eine stabile ID oder einen String-Key | ja | Pass 1 |
| 31 | 4 | medium | IM-Statuscodes im Contract untypisiert und uneinheitlich; Tests casten `uint8(im.StatusBusy)` | `contract/status.go:23-58` | `type Status uint8` in `contract` (bleibt stdlib-only) | ja | Pass 1 |
| 32 | 4 | medium (v. high) | Subject-Deskriptor über 14 optionale Context-Stempel; ohne Stempel überspringen Timed- und Large-Message-Gate (alle Produktionsaufrufer stempeln) | `im/invoke.go:886`, `:1006`; `im/write.go:742`; `im/fabric_context.go:265-291` | Ein typisierter Request-Deskriptor als expliziter Parameter (chips `SubjectDescriptor`) | ja | Pass 1 + 2 |
| 33 | 4 | medium | `Privilege` als `uint8` mit Literalen in `im`; vier weitere Definitionen desselben Konzepts | `im/dispatcher.go:80-166`, `im/group.go:309`, `:354`; `store/acl.go:14`, `cluster/spec/model.go:17`, `schema/invoke_privilege.go:10`, `contract/matter.go:346` | Ein `Privilege`-Enum unterhalb von `im` | ja | Pass 1 + 2 + 3 |
| 34 | 4 | medium | `SessionType` 0 heißt `SessionUnsecured`, ist aber auch der Unicast-Typ gesicherter Sessions | `transport/message/message.go:56-59`, `:310-316` | Umbenennen in `SessionUnicast` | ja | Pass 1 |
| 35 | 4 | medium | `bdx`-Dekodierung gibt `any` zurück | `bdx/messages.go:437`, `bdx/messenger.go:112`, `:280`, `:307-324` | Versiegeltes `Message`-Interface | ja | Pass 1 |
| 36 | 4 | medium | Private Pseudo-Cluster-IDs (`0xFFFF_FFFC…FFFF`) teilen den Cluster-ID-Schlüsselraum; Kollisionsschutz auf dem Report-Pfad nicht bis zum Ende verfolgt | `controller/client/settings.go:22`, `record.go:28`, `icd.go:42`, `onboarding.go:29` | Eigener typisierter Schlüsselraum im Store; vorher den Report-Pfad prüfen | ja | Pass 1 |
| 37 | 4 | medium | Kamera-`StartRequest` erlaubt ungültige Zustände, Codecs und Policy als Strings, Fehlertexte nennen Websocket-Keys | `controller/camera/session.go:40-48`, `:74`, `:92`, `:584-627` | Track als ein Wert; generierte Codec-Enums | ja | Pass 1 |
| 38 | 4 | medium | Öffentliche Thermostat-API in `uint8/uint16/uint32`, obwohl generierte Typen existieren | `cluster/thermo/thermostat_server.go:80-86`, `:153`, `:328`, `:353`, `:825` | `tdef`-Typen in Sink, Settern und Config | ja | Pass 1 |
| 39 | 4 | medium | `MapFields`: globale String-Registry nach `reflect.Type`; `convertStruct` matcht nach Namen, fehlendes Feld bleibt Null | `cluster/specserver/written.go:28-52`, `cluster/spec/convert.go:195-227` | Feldkarte generieren, bei Konstruktion prüfen | ja | Pass 1 |
| 40 | 4 | medium | Spec-Modell kodiert Access, Response, Bounds als Strings; `HasFeature("TP")` — ein Tippfehler liest still „nicht gewählt" | `cluster/spec/model.go:32-42`, `:93-97`, `:180-181`; `cluster/specserver/instance.go:168-171` | Typisierte Enums; `HasFeature(Feature)` | ja | Pass 1 |
| 41 | 4 | medium | Untypisierte Enum-/Bitmap-Parameter in generierten Ports und Configs | `cluster/camera/provider_peer.go:164`, `cluster/spec/webrtctransportprovider/server_gen.go:271`, `cluster/lock/doorlock_server.go:112-118`, `cluster/closure/closurecontrol_server.go:140` | Enum-Typ in den generierten Port-Signaturen (`script/clustergen`) | ja | Pass 1 + 3 |
| 42 | 4 | medium | FeatureMap- und Enum-Config-Felder mal typisiert, mal `uint32`/`uint8` | `cluster/levelcontrol/levelcontrol_server.go:353`, `cluster/valve/valve_server.go:189`, `cluster/alarmbase/alarmbase.go:105-113`, `cluster/cover/windowcovering_server.go:183-191` | Generierte `Feature`-/Enum-Typen in jeder Config | ja | Pass 1 |
| 43 | 4 | medium | Host-Sets über `map[uint32]any` neben typisierten Settern auf denselben Servern | `cluster/opstate/typed.go:42`, `cluster/onoff/server.go:819-841`, `cluster/measurement/booleanstate_held.go:60` | Typisierte Setter oder generiertes `Patch` als Host-API | ja | Pass 1 + 3 |
| 44 | 4 | medium | `bluez.NewCentral` gibt `ble.Central` zurück; `Close` nur per Type-Assertion erreichbar | `ble/bluez/central_linux.go:61-66`, `examples/reference-controller/cli/pair.go:266` | Konkreten Typ zurückgeben | ja | Pass 1 |
| 45 | 4 | medium | Server-Verhalten des Moduls nur über Type-Assertions auf `Server()`/`Underlying()` erreichbar | `examples/reference-bridge/fleet_sensors.go:286-311`, `light_switch.go:144`, `camera.go:893`, `:966` | Typisierter Accessor je Device-Typ | nein | Pass 1 |
| 46 | 4 | medium | Nullbarkeit in vier Formen; `Null`/`Commands`-Listen nehmen jede `uint32` | `cluster/spec/fancontrol/server_gen.go:74`, `examples/reference-bridge/fleet_climate.go:100-131`, `fleet_energy.go:396-406` | Typisierte Nullable im `Patch`, ID-Listen entfernen | ja | Pass 1 |
| 47 | 4 | medium | Generierte Ports dispatchen auf rohen `uint32`-Kommando-IDs und geben `uint8`-Status zurück, obwohl das Kit darunter typisiert ist | `cluster/spec/operationalstate/server_gen.go:292`, `cluster/spec/doorlock/server_gen.go:903`, `cluster/spec/ovenmode/server_gen.go:210-212` | Eine Port-Methode je Kommando, generiertes Status-Enum | ja | Pass 1 |
| 48 | 4 | medium | Invoke ist durchgängig untypisiert: Request-Typ und Kommando-ID lassen sich verwechseln | `client/interaction/invoke.go:155`, `controller/client/interact.go:297`, `groups/request.go:54`, `examples/reference-controller/cli/group.go:133-136` | Generierte Requests tragen ihre Pfad-Identität | ja | Pass 1 |
| 49 | 3 | medium | `renderSourceKey(any)` mit Homematic-förmigem `Central()/Address()`-Zweig und reflektivem Fallback; für jeden Aufrufer unerreichbar | `endpoint/materialize.go:475-500`, `endpoint/surface.go:101` | Signatur `(key SourceKey)`, Zweige löschen (ändert keine persistierte Darstellung) | ja | Pass 1 |
| 50 | 3 | medium (v. high) | Host-Settings sind nicht versiegelbar; die Allow-List ist geschlossen und intern | `store/seal.go:293-324`, `examples/reference-bridge/tls.go:135`, `jointfabric.go:124` | Öffentliche Seal-API für Host-Keys | nein | Pass 1 + 2 |
| 51 | 3 | medium | Der Host persistiert Modul-Clusterzustand über JSON-Feldnamenlisten; das Modul nennt die Lücke selbst | `examples/reference-bridge/camera.go:241-260`, `:331-343`; `cluster/camera/doc.go:59-68` | Das Modul persistiert nicht-flüchtige Attribute seiner Server | nein | Pass 1 |
| 52 | 3 | medium | Ein einziger Test-Event-Trigger-Callback; CHIP-Trigger-Codes im Host handkodiert | `cluster/core/general_diagnostics.go:116-121`, `examples/reference-bridge/control.go:489-500`, `fleet_energy_market.go:44-61` | Jeder Cluster-Server registriert seine Trigger (ob matter.js auch nur einen Hook hat: unverifiziert) | ja | Pass 1 |
| 53 | 3 | medium | `Provider.Send`: String- und JSON-typisierte Route (matterjs-server-Websocket-Form) in einer Go-Bibliothek, Ergebnis `any` | `controller/camera/provider_route.go:37-71`, `controller/camera/provider_arguments.go:34-40` | Typisierte Methoden; die JSON-Grenze host-seitig | ja | Pass 1 |
| 54 | 2 | medium | Signierschlüssel in zwei Formen; DAC-Schlüssel konkret `*ecdsa.PrivateKey` auf jedem Pfad — ein Secure Element lässt sich für den DAC nicht anschließen | `secure/sigma/sigma.go:119-124`, `:851-859`; `secure/attestation/builder.go:93-97`; `cluster/core/operational_credentials.go:525-548`, `:1931` | `crypto.Signer` als einzige Form | ja | Pass 1 + 3 |
| 55 | 1 | medium (v. high) | ~15 unexportierte Capability-Interfaces auf `SessionRegistry`/`SessionLookup`; per Duck-Typing erfüllbar, aber in godoc unsichtbar und ohne Compiler-Prüfung; eines verlangt `*operational.Entry` | `bridge/securechannel.go:2765-2829`, `bridge/receive_dispatch.go:1454-1531`, `bridge/ota_provider_link.go:129-131` | Exportierte, benannte Capabilities; Commissioning-kritische Methoden ins Pflicht-Interface | ja | Pass 1 + 2 |
| 56 | 1 | medium | `EmitFabricRemoved` und `EmitFabricRemovedContext`: zwei Formen, verschiedene Semantik; die context-freie ohne Aufrufer | `bridge/bridge.go:1952-1975`, `:2094-2106` | Eine Methode mit `ctx` und Session-Abbau | ja | Pass 1 |
| 57 | 1 | medium | Exportiertes `RunAckPumpOnce` ist als Test-Einstieg dokumentiert, wird produktiv gerufen und von `bridgetest.AckPumpTick` dupliziert | `bridge/ackpump.go:774-786`, `bridge/bridgetest/bridgetest.go:43-56` | Unexportieren | ja | Pass 1 |
| 58 | 1 | medium | `AckHandler`/`AttachAckHandler`: Legacy-Port ohne Aufrufer (Repo und vier Konsumenten) | `bridge/securechannel.go:86-104`, `:367-376`; `bridge/receive.go:276-279` | Entfernen | ja | Pass 1 |
| 59 | 1 | medium | Der Eviction-Hook des CASE-Providers muss vom Host verdrahtet werden; die Doku sagt, die Bridge tue es; die Portliste nennt ihn nicht | `bridge/case_provider.go:46-52`, `:229-242`; `bridge/securechannel.go:2713-2745`; `node/security.go:716` | `AttachCaseHandlerProvider` verdrahtet selbst | ja | Pass 1 |
| 60 | 1 | medium | Zwei Adressierungen derselben Geräteoperation: `(scope, deviceAddress string)` und Endpoint-ID; drei Einstiege für die Configuration-Version | `bridge/receive.go:924-965`, `:1199-1306` | Ein Schlüssel, ein Einstieg | ja | Pass 1 |
| 61 | 1 | medium | `Bridge` als God Object: ~116 Felder, drei Dateien >3000 Zeilen, Funktionen bis 277 Zeilen; ADR 0005 vertagte die Zerlegung bei 46 Feldern | `bridge/bridge.go:414-998`, `:1422`; `bridge/subscribe.go` (3880 Z.), `bridge/securechannel.go` (3282 Z.) | Kohäsive Komponenten mit eigenem Zustand und Lock extrahieren | nein | Pass 1 |
| 62 | 1 | medium | GeneralCommissioning: jeder Hook als Config-Feld **und** Setter; zwei Expiry-Hooks | `cluster/core/general_commissioning.go:284-308`, `:371`, `:416`, `:499-511`, `:540`, `:551` | Ein Weg je Hook; den älteren Hook streichen | ja | Pass 1 |
| 63 | 1 | medium | OperationalCredentials wiederholt die Doppelform Config plus Setter | `cluster/core/operational_credentials.go:224`, `:233`, `:575-635`, `:779`, `:810` | Eine Verdrahtungsform im Paket | ja | Pass 1 |
| 64 | 1 | medium | Fail-Safe-Kopplung zweier Server über ~6 untypisierte Closures; zwei davon degradieren still | `cluster/core/operational_credentials.go:577-630`, `cluster/core/general_commissioning_rollback.go:303-308`, `node/root.go:225-228`, `:775-778` | Typisiertes `FailSafeContext`-Interface als Konstruktor-Parameter | ja | Pass 1 |
| 65 | 1 | medium | Fabric-Entfernung hat viele Namen; mehrere öffentliche Forwarder verwerfen den Fehler und haben keinen Aufrufer | `cluster/core/access_control.go:575-577`, `binding.go:626-628`, `messages.go:734-736`, `operational_credentials.go:879-881` | `MatterDropFabric` als einziger Einstieg | ja | Pass 1 |
| 66 | 1 | medium | Mehrere `cluster/core`-Server mit zwei oder drei Konstruktoren | `cluster/core/general_diagnostics.go:350-357`, `scenes_management.go:231-303`, `binding.go:173-239`, `time_synchronization.go:186` | Ein Konstruktor mit Config | ja | Pass 1 |
| 67 | 1 | medium | Zwei Sicherheitspfad-Funktionen von ~380 Zeilen mit unterdrückten Komplexitäts-Lints | `cluster/core/access_control.go:1006-1387`, `cluster/core/operational_credentials.go:2203-2578` | In Validierung, Staging, Commit, Notify teilen | nein | Pass 1 |
| 68 | 1 | medium | `im.Dispatcher`: 3 Methoden plus 13 optionale Capabilities per Type-Assertion; fehlt eine, wird eine Gruppen-Nachricht still zum No-op; fünf sind nicht compile-time-assertiert | `im/dispatcher.go:216-232`, `im/group.go:121-124`, `:262-265`; `endpoint/dispatcher.go:254-261` | Pflicht-Capabilities ins Interface; jede implementierte assertieren | ja | Pass 1 |
| 69 | 1 | medium | Convenience-Paare und Test-Flächen in der öffentlichen `im`-API, meist ohne Produktionsaufrufer | `im/group.go:85`, `:215`; `im/invoke.go:589`; `im/write.go:343`; `im/eventlog.go:195`; `im/subscription/engine.go:211-215` | Eine Funktion je Operation | ja | Pass 1 |
| 70 | 1 | medium | Forwarding-Namen: `endpointtest.FakeStore` um `memstore.Store`, `eligibility` re-exportiert Contract-Typen | `endpoint/endpointtest/endpointtest.go:66-111`, `eligibility/eligibility.go:33-46` | Löschen | ja | Pass 1 |
| 71 | 1 | medium | `endpoint.Store` ohne exportierte Contract-Suite; Allocator zwischen beiden Stores kopiert; zwei verschiedene Exhaustion-Sentinels | `endpoint/identity.go:98-114`, `endpoint/memstore/memstore.go:42-44`, `:113-124`; `endpoint/sqlitestore/sqlitestore.go:66-69` | `endpoint.ErrEndpointsExhausted` und `endpointtest.RunStore` | ja | Pass 1 |
| 72 | 1 | medium | Funktionen von 245–290 Zeilen auf dem Write-Pfad; `dispatcher.go` 2308 Zeilen | `im/write.go:366-656`, `endpoint/materialize.go:63-350`, `endpoint/dispatcher.go:510-755` | Benannte Gate-Funktionen in matter.js-Reihenfolge, wie `invokeGate` | nein | Pass 1 |
| 73 | 1 | medium | CASE-`Responder`: zwei Formen für Sigma1, zwei für Sigma3, Getter duplizieren das Ergebnis; `(nil, nil)` für die akzeptierte Retransmission | `secure/sigma/protocol.go:637`, `:955`, `:1196`, `:1232-1243`, `:1407-1432` | Je eine Form; Sentinel statt `(nil, nil)` | ja | Pass 1 |
| 74 | 1 | medium | Öffentliches `sigma.NewInitiator` bindet keinen Peer und hat keinen Produktionsaufrufer | `secure/sigma/initiator.go:86-96`, `:245-247` | Entfernen; nur `ProcessSigma2Bytes` | ja | Pass 1 |
| 75 | 1 | medium | `operational.Manager`: Open-/Persist-Formen nur für Tests, internes Zwei-Bool-API | `secure/operational/manager.go:1006`, `:1287`, `:1400`, `:2189` | Die Stake-Varianten unter den einfachen Namen | ja | Pass 1 |
| 76 | 1 | medium | Privacy-Keystream zweimal implementiert; tote Getter | `secure/channel/group.go:146-170`, `secure/channel/privacy.go:103-105`, `:125`, `:205`, `:226` | Eine Keystream-Funktion | ja | Pass 1 + 3 |
| 77 | 1 | medium (v. high) | `interaction.Provider`: Batching und Pre-Connect nur für die eigenen Provider (unexportierte Methoden); in matter.js sind beide öffentliche Member | `client/interaction/invoke_batcher.go:28-46`, `:149-153`; `client/interaction/provider.go:122-141` | `MaxPathsPerInvoke()` und `Connector` exportieren | ja | Pass 1 |
| 78 | 1 | medium | Forwarding-Aliase mit Kompatibilitätsbegründung; zwei Schreibweisen von `PeerAddress` | `client/exchange/clock.go:13-21`, `client/peer/store.go:89`, `:93`; `client/handshake/resumption.go:21` | Aliase entfernen | ja | Pass 1 + 3 |
| 79 | 1 | medium | `interaction`: drei Konstruktoren, zwei Read-Einstiege; `New` ohne Produktionsaufrufer | `client/interaction/interaction.go:177-182`, `client/interaction/provider.go:208`, `client/interaction/read.go:45-58` | `Bind` und ein `Read(ctx, ReadRequest)` | ja | Pass 1 |
| 80 | 1 | medium | `Subscriptions` ist zugleich Client-Registry und IM-Server-Host; matter.js komponiert umgekehrt | `client/interaction/server.go:34-100`, `client/interaction/handler.go:24-60` | IM-Server als eigener Typ | ja | Pass 1 |
| 81 | 1 | medium | Zwei Typen `ReadRequest`, einer bettet den anderen ein; jedes Literal greift in `client/interaction` | `controller/client/interact.go:35-40`, `controller/client/surface.go:40-48`, `controller/topology/service.go:118` | Ein `ReadRequest` | ja | Pass 1 |
| 82 | 1 | medium | `PairOptions.Edit` überschreibt dieselben Stellschrauben auf zweiter Ebene; dokumentierte Falle | `controller/controller.go:1089-1141`, `:1222-1225` | Ein Options-Struct je Aufruf, `Edit` entfernen | ja | Pass 1 + 3 |
| 83 | 1 | medium (v. high) | Kamera-Verdrahtung in drei Schritten; falsche Reihenfolge besteht die Prüfung (`ErrReportsNotInstalled` prüft weder welche Config noch wann) | `controller/camera/reports.go:49-75`, `controller/camera/service.go:234`, `controller/controller.go:464`, `:590-605` | Der Controller besitzt den Hook-Punkt | ja | Pass 1 |
| 84 | 1 | medium | `softwareupdate.Manager`: 2568 Zeilen, acht Test-Seams im Produktions-Struct | `controller/softwareupdate/manager.go:519-552` | Aufteilen; ein unexportiertes Dependency-Interface | nein | Pass 1 |
| 85 | 1 | medium | `softwareupdate`: zwei Beobachtungswege (`On*`-Callbacks und `Observe`) plus Test-Harness-Hooks in der öffentlichen Config | `controller/softwareupdate/manager.go:250-276`, `controller/softwareupdate/observe.go:154` | Nur `Observe`; Script-Hooks aus der Produktions-Config | ja | Pass 1 |
| 86 | 1 | medium | `softwareupdate.Manager` exportiert Controller-Plumbing und eine Set-Fläche | `controller/softwareupdate/manager.go:872-914`, `:2464`; `controller/softwareupdate/provider.go:50-74` | Schmale Host-Fassade; Provider/BDX bei Konstruktion | ja | Pass 1 |
| 87 | 1 | medium | Doppelte Typen, Listen und Parser über `dcl`, `controller/dcl`, `snapshot`, `attestation` (zwei Vendor-Typen, zwei DER-Decoder, einer ohne Tiefenbudget) | `dcl/vendorinfo.go:22-29`, `:72-85`; `controller/dcl/snapshot/vendors.go:26-69`; `controller/dcl/snapshot/fetch.go:35-41`; `controller/attestation/cd.go:63-99`; `controller/dcl/crl.go:86-170` | Ein Vendor-Typ, ein begrenzter DER-Decoder | ja | Pass 1 |
| 88 | 1 | medium (v. high) | `cluster/wire` dupliziert IDs, Enums und Codecs der generierten `cluster/spec`-Pakete; mehrere Duplikate ohne Nutzer im Modul (Rohdecoder: Owner-Entscheidung 168) | `cluster/wire/onoff.go:14-21`, `cluster/wire/levelcontrol.go:17-39`, `cluster/wire/doorlock.go:17-40` | Generierte Pakete als einzige Quelle | ja | Pass 1 |
| 89 | 1 | medium | Drei Nullable-Formen mit entgegengesetzter Nullwert-Bedeutung | `cluster/spec/codec.go:326-333`, `cluster/spec/value.go:31-50`, `cluster/wire/operationalstate.go:61-65`, `cluster/wire/closurecontrol.go:166-186` | Eine Nullable-Form | ja | Pass 1 |
| 90 | 1 | medium | Forwarding-Aliase und vierfach definierte globale Attribut-IDs | `cluster/dataversion.go:15`, `:55`; `cluster/wire/genericswitch.go:84-93`; `cluster/globals.go:9-25`; `cluster/spec/features.go:13-19` | Aliase löschen, IDs nur in `cluster/spec` | ja | Pass 1 |
| 91 | 1 | medium | Eingebettete exportierte Server lassen Aufrufer die Invarianten des Wrappers umgehen | `cluster/thermo/thermostatuserinterfaceconfiguration.go:108-111`, `cluster/thermo/temperaturecontrol.go:117-119` | Unexportiertes Feld wie `EvseServer.srv` | ja | Pass 1 |
| 92 | 1 | medium | Zwillings-Konstruktoren: fehlerlieferndes `New` plus panikendes `NewXxxServer` | `cluster/closure/closurecontrol_server.go:239`, `:303-309`; `cluster/lock/doorlock_server.go:405-422` | Nur `New` | ja | Pass 1 |
| 93 | 1 | medium | Bis zu drei Einstiege je Server für das Entfernen einer Fabric (`Administrator.OnFabricRemoved` ist kein reiner Forwarder) | `cluster/tls/client.go:459-490`, `cluster/tls/certificates.go:798-869`, `cluster/jointfabric/datastore.go:939-944` | `MatterDropFabric` als einziger Weg | ja | Pass 1 |
| 94 | 1 | medium | Config-Feld plus Attach/Set für denselben Kollaborator; `tls` verdrahtet per Assertion auf den konkreten Typ — eine Host-Implementierung bleibt still ohne Checker | `cluster/tls/certificates.go:73`, `:199`; `cluster/tls/client.go:162-168`; `cluster/threadbr/management.go:86-89`, `:199-203` | Ein Weg je Kollaborator; Interface statt Assertion | ja | Pass 1 |
| 95 | 1 | medium | Mehrere Setter-Formen für dieselben Attribute | `cluster/media/media.go:371`, `cluster/media/playback.go:195`, `cluster/camera/avsettings.go:448-460`, `:901-923`; `cluster/camera/requestor.go:385-392` | Eine Host-Setter-Form modulweit | ja | Pass 1 |
| 96 | 1 | medium | Kommando-Payloads in 4–7 Formen je Server; der Wire-Pfad liefert nur noch das generierte Struct; die Doku dazu ist veraltet | `cluster/levelcontrol/levelcontrol_server.go:86-88`, `:1075-1131`; `cluster/cover/windowcovering_server.go:1116-1160`; `cluster/light/colorcontrol_fields.go:15-40`; `bridge/fields_definition.go:25-52` | Nur der generierte Request über `specserver.RequestOf` | ja | Pass 1 |
| 97 | 1 | medium | Zwei LevelControl-Konstruktoren mit überlappenden Configs; Feature-Auswahl auf zwei Wegen mit Sentinel-Bool | `cluster/levelcontrol/levelcontrol_server.go:343-358`, `:454-460`; `cluster/levelcontrol/held.go:24-81` | Ein typisiertes `Feature`-Feld | ja | Pass 1 |
| 98 | 1 | medium | Auswahl optionaler Elemente in vier Formen | `cluster/pump/pump_server.go:163`, `:271`; `cluster/valve/valve_server.go:185-193`; `cluster/opstate/opstate_server.go:284-288`; `cluster/alarmbase/alarmbase.go:116` | Ein Auswahl-Vokabular | ja | Pass 1 |
| 99 | 1 | medium | Je zwei Server für OccupancySensing und BooleanState; für die zustandslosen Zwillinge emittiert die Bridge die Events | `cluster/measurement/measurement.go:682-685`, `:797-800`; `cluster/sensing/occupancy.go:99-103`; `bridge/subscribe.go:3458`, `:3533` | Ein Server je Cluster | ja | Pass 1 |
| 100 | 1 | medium | Server-Pakete re-exportieren generiertes Vokabular unter Zweitnamen (pump 75, alarm 62, fan 46 Zeilen) | `cluster/pump/pump_server.go:86-261`, `cluster/alarm/smokecoalarm_server.go:104-285`, `cluster/fan/fancontrol_server.go:91-261` | Eine Heimat festlegen | ja | Pass 1 + 3 |
| 101 | 1 | medium | `fabrictest` baut seinen Controller von Hand statt über `controller.New`; gegen ADR 0026 Prinzip 2, keine Ausnahme gefunden | `fabrictest/controller.go:233-328`, `fabrictest/controller_config.go:41-48` | `AddController` als dünne Hülle über `controller.New` (Aufwand unverifiziert) | nein | Pass 1 + 3 |
| 102 | 1 | medium | Drei Wege zu einem typisierten Server; `Wrap` prüft die Cluster-ID nicht | `cluster/spec/onoff/server_gen.go:125-135`, `cluster/specserver/wrapper.go:36-38`, `examples/reference-bridge/fleet_energy_market.go:172-174` | Accessor für jeden deklarierten Cluster; `Wrap` intern | ja | Pass 1 |
| 103 | 1 | medium | Abgeleitete Cluster (OperationalState-Familie) erzeugen disjunkte Typen; der Host radiert sie auf `uint8` | `examples/reference-bridge/fleet_kitchen.go:62-131` | Basistypen einmal generieren (was matter.js erzeugt: unverifiziert) | ja | Pass 1 |
| 104 | 1 | medium | Ein Pfad-Struct für Unicast und Gruppe mit `Has*`-Bools; Pfade auf drei Arten gebaut | `im/path.go:141-149`, `client/interaction/invoke.go:156`, `groups/request.go:55-61` | Getrennte Typen; `client.*At` als einziger Weg | ja | Pass 1 |
| 105 | 1 | medium | Fabric-scoped Listen-Writes ohne typisiertes Read-Modify-Write; das Beispiel streift Tag 254 von Hand | `examples/reference-controller/cli/bind.go:24-42`, `:219-228`; `cli/pair.go:291-299` | Typisierter Client-Helfer | nein | Pass 1 |
| 106 | 1 | medium | Zwei Binding-Target-Typen mit verschiedenen Optional-Konventionen (Host-Sicht auf #29) | `examples/reference-bridge/light_switch.go:190-212`, `cluster/core/binding.go:86-96` | wie #29 | ja | Pass 1 |
| 107 | 6 | medium (v. high) | CommandFields und Event-Data werden dekodiert, bevor der Pfad gelesen ist; bei umgestellter Member-Reihenfolge kennt der Reader seinen Pfad nicht | `im/invoke.go:331-397`, `:431`; `im/invoke_client.go:197`; `im/client.go:773` | Muster von R2-P6-wire-0505 (Element merken, nach dem Pfad dekodieren) plus Reihenfolge-Tests | nein | Pass 2 |
| 108 | 6/1 | medium (v. high) | `Node.Root()` gibt Hook-Setter heraus, die ersetzen statt ergänzen; ein Host kann den Fail-Safe-Rollback der Fassade austauschen (nur ein vertrauter Host; kein Konsument tut es) | `node/node.go:1784`; `node/root.go:61-95`, `:773-790`; `cluster/core/general_commissioning.go:386-390`, `:408-420` | Nur-Lese-Sicht oder ein nicht ersetzbarer Slot der Fassade (E12) | ja | Pass 2 |
| 109 | 6 | medium | `Bridge.Stop` gibt `nil` zurück, auch wenn Waits per Timeout endeten; `node` schließt danach den Store | `bridge/bridge.go:2466-2617`, `:2711-2735`; `bridge/ble.go:555-583`; `bridge/bdx_responder.go:147-168`; `node/node.go:1605-1641` | `errors.Join(ErrStopIncomplete, …)`; der Knoten entscheidet sichtbar | nein (Vertragsänderung) | Pass 2 |
| 110 | 6 | medium | `Node.Start` gibt `nil` zurück, nachdem Schritte fail-closed abgebrochen haben | `node/node.go:1490-1493`, `:1500`, `:1535-1546`; `node/icd.go:331-337`; `node/groupsend.go:30-34` | Fehler oder ein Start-Bericht | nein | Pass 2 |
| 111 | 6/1 | medium | Session-Aufräumen hängt daran, dass der Host `Bridge.SessionClosed` ruft | `bridge/conn.go:542-562`; `bridge/securechannel.go:2809-2831`; `node/security.go:678-682`; `bridge/bridge.go:108-117` | `AttachSessionRegistry` verdrahtet sich selbst (braucht einen Hook mit mehreren Beobachtern) | ja | Pass 2 |
| 112 | 6 | medium | `reconcileGroupMemberships` hält `groupNetMu` über einen Port-Aufruf und den Socket (ADR 0026 Prinzip 6) | `bridge/group_messaging.go:146-215` | Snapshot unter Lock, freigeben, dann rufen | nein | Pass 2 |
| 113 | 6 | medium | Die Deadline des Aufrufer-`ctx` in `PeerSession.Invoke` gilt als Peer-Verlust und schließt alle Sessions zum Peer | `bridge/ota_provider_link.go:231`, `:606-652`, `:853-900`; `cluster/camera/provider_peer.go:106-133`, `:255` | Eigene Ursache am eigenen Timeout, über `context.Cause` unterscheiden — in `bridge` mit `clock.WithTimeout` (ADR 0028, Abschnitt 5) | nein | Pass 2 |
| 114 | 6 | medium | Der Vertrag `ACLChecker` nennt keinen Group-Auth-Mode; das Gruppen-Subject kommt nur über den `ctx` | `im/group.go:334-345`; `im/dispatcher.go:38-82`; `endpoint/dispatcher.go:1768` | Typisierter Subject-Deskriptor (E10) | ja | Pass 2 |
| 115 | 6 | medium | `ScenesState` meldet Lade- und Speicherfehler nie; `MatterDropFabric` gibt `nil` zurück | `cluster/core/scenes_management.go:191`, `:319-322`, `:402-417`, `:784-787` | Fehler zurückgeben oder loggen, injizierter Logger | nein | Pass 2 |
| 116 | 6 | medium | `MatterRead` macht Store-I/O mit `context.Background()` gegen den eigenen Vertrag (`contract/matter.go:83-86`) | `cluster/core/scenes_management.go:795-797`, `:824`; `time_synchronization.go:228-233`; `time_synchronization_features.go:335`, `:366`, `:378`, `:422-430` | Beim Start laden; Buchführung vom Lesepfad nehmen | nein | Pass 2 |
| 117 | 6 | medium | `FailSafeMaxSeconds` unter 900 wird still angehoben (als Lücke registriert, `matter_behaviour_findings.md:240-248`; der Paritätsteil ist nicht Gegenstand) | `cluster/core/general_commissioning.go:275-279`, `:329-337` | 0 = Default, unter der Untergrenze ablehnen | nein | Pass 2 |
| 118 | 6 | medium | `NewThreadNetworkCommissioning` verwirft Fehler des Border Routers | `cluster/core/network_commissioning_thread.go:139-144` | Loggen; laden in einem `Start(ctx)` (ADR 0027, Abschnitt 5) | nein | Pass 2 |
| 119 | 5/6 | medium | Neun private Status-Fehlertypen je Server neben `spec.StatusError` (ADR 0026 Prinzip 8); zwei Stellen brechen die Fehlerkette mit `%v` | `cluster/core/access_control_auxiliary.go:20`; `binding.go:750`, `:760`; `access_control.go:1317` | `spec.Errorf` und `%w` | nein | Pass 2 |
| 120 | 5/6 | medium | `device.New` ruft Host-Ports und Store mit `context.Background()` | `device/defaults_netinfra.go:50`; `device/defaults_threadbr.go:40`, `:63`; `device/device.go:162-172` | `New(ctx, …)` | ja | Pass 2 |
| 121 | 4 | medium | Response-Kommando-IDs aus einem geschlossenen Typeswitch über 13 Typen, obwohl `spec.ResponsePayload` existiert | `bridge/fields_reader.go:683-723` | Alle `core`-Responses implementieren `ResponsePayload` | nein | Pass 2 |
| 122 | 4 | medium | `PaseHandler`/`CaseHandler` geben bare `(uint8, []byte, error)` zurück | `bridge/securechannel.go:55-84`, `:1317-1325`, `:1446-1454` | Typisierte `HandshakeReply` | ja | Pass 2 |
| 123 | 4 | medium | ProductAppearance: Null-Struct heißt „nicht gesetzt"; `{Other, Black}` kann nie serviert werden | `cluster/core/basic_information.go:133-141`, `:410`, `:718-721`; `bridged_device_basic_information.go:310`, `:479`; `endpoint/materialize.go:649-652` | Generiertes Struct, Pointer | ja | Pass 2 |
| 124 | 4 | medium | `configFrom` ordnet Config-Felder per Reflection und `EqualFold` zu, 34 Aufrufstellen | `device/defaults_declared.go:87-108` | Generierte typisierte Zuordnung | nein | Pass 2 |
| 125 | 4 | medium | Klassifikation, Konformitäts-Operatoren und Bedingungen als bare Strings | `device/type.go:35-43`; `device/device.go:1002`, `:1015`; `endpoint/devicetype_conformance.go:148…1196`; `schema/devicetype_requirements.go:67`, `:169` | Generierte typisierte Enums | ja | Pass 2 |
| 126 | 4 | medium | Sich ausschließende Alternativen in `node.Config` als flache Felder | `node/config.go:756-797`, `:1001-1006`, `:1035-1036`, `:1131-1136` | Versiegelte Varianten | ja | Pass 2 |
| 127 | 4 | medium | Surface-Diff-Werte, Entscheidungsgründe und Level-Herkunft als freie Strings; `go-fabric-ui` parst `"profile "` | `surface/surface.go:217-231`, `:275`, `:383-384`; `surface/level.go:153`, `:157`; `surface/policy.go:68-73`, `:255`; `surface/profile.go:204-215` | Typisierte Felder, Strings nur zur Anzeige | ja | Pass 2 |
| 128 | 3 | medium | `Spec.DeviceAddress`/`ChannelAddress` in der öffentlichen `endpoint.Spec`; `DeviceAddress` geht als ProductName auf den Draht; CCU-Kommentare | `endpoint/spec.go:47-52`, `:75-79`; `endpoint/materialize.go:149-153`, `:183-187`, `:202`; `device/options.go:45` | `ChannelAddress` entfernen; opaker Gruppierungsschlüssel; kein ProductName-Fallback | ja | Pass 2 |
| 129 | 3 | medium | Der Default-OTA-Applier ist das Beispiel des Referenz-Daemons und installiert nie | `node/ota.go:23-33`, `:117-132`; `node/config.go:849-851` | Applier Pflicht; Beispiel nach `examples/` | ja | Pass 2 |
| 130 | 1 | medium (v. high) | `contract.ClusterServer`: drei Write-Methoden und ~21 optionale Capabilities; dass ein Override den Changed-Pfad nicht umgeht, hält nur ein Test innerhalb von `cluster/` (`cluster/write_changed_guard_test.go:16-30`) | `contract/change_naming.go:26-35`; `contract/matter.go:113`, `:298-313`, `:1076-1078`; `endpoint/dispatcher.go:1467-1481` | Ein `MatterWrite`, das `changed` zurückgibt; ein `Describe()` statt Assertions (E11) | ja | Pass 2 |
| 131 | 1 | medium | Die Bridge erreicht Commissioning- und Session-Verhalten über Type-Assertions auf konkrete `core`-Server und -Responses | `bridge/pase_close.go:118-125`, `:184`; `bridge/receive.go:1318-1379`; `bridge/receive_dispatch.go:1449` | Capability oder Ereignis auf Contract-Ebene | nein | Pass 2 |
| 132 | 1 | medium | StatusReport: drei Encoder, drei Decoder, CloseSession zweimal, bare `uint16` | `bridge/securechannel.go:2751`, `:2888-2896`; `client/exchange/errors.go:139-168`; `client/exchange/manager.go:735`; `bdx/errors.go:125-133`; `transport/mrp/status_report.go:8-29` | Ein typisierter StatusReport in `transport/mrp` | ja | Pass 2 |
| 133 | 1 | medium | Zustand und `SetReachable` des BridgedDeviceBasicInformation-Servers werden von der Bridge umgangen; drei Hooks ersetzen einen langlebigen Server | `cluster/core/bridged_device_basic_information.go:134-145`, `:196-225`, `:611-640`; `bridge/receive.go:1024-1066`; `endpoint/materialize.go:236-256` | Ein langlebiger Server je Bridged Device | ja | Pass 2 |
| 134 | 1 | medium | Lokale ACL-Zeilen brauchen ein getrenntes Notify; keine Mutations-API (Schreibsperre nur über einen internen Seam) | `cluster/core/access_control.go:1586-1654`; `node/local_acl.go:31-83`; `node/webrtc_requestor_acl.go:113`; `node/ota_provider.go:294` | Eine Install-Methode mit `ctx` | ja | Pass 2 |
| 135 | 1 | medium | Fail-Safe-Operationen exportiert (`SetCurrentFabric`, `ExpireFailSafe*`, `FabricRemoved`, `ArmOnPaseSession`, `LastFabricRemoved`, `RestoreTermsAcceptance`) | `cluster/core/general_commissioning.go:1507`, `:1528`, `:1549`, `:1587-1595`, `:1662`; `general_commissioning_tc.go:271`, `:299`; `node/root.go:228` | Reviewer: interner Seam für `bridge` und `node`, ein öffentlicher Lesezugriff — **eingeschränkt:** ein neuer Seam widerspricht dem Seam-Urteil (`seams-verdict.md:152`); besser eine typisierte Rolle, zusammen mit #64 (E12) | ja | Pass 2 |
| 136 | 1/4 | medium | KeySetWrite nimmt zwei Request-Typen mit verschiedener Null-Semantik | `cluster/core/group_key_management.go:1113-1144`, `:1181-1185` (Wire-Hälfte: `bridge/fields_reader_groupkeys.go:74-91`) | Nur der generierte Typ | ja | Pass 2 |
| 137 | 1 | medium | Identify serviert immer IdentifyType None (matter.js konfigurierbar, `IdentifyServer.ts:37-40`; der Paritätsteil ist nicht Gegenstand) | `cluster/core/identify.go:163-184`, `:379-381` | `IdentifyConfig{Type, Handler, Clock}` | ja | Pass 2 |
| 138 | 1/5 | medium | Der Dispatcher baut die Cluster-Fläche eines Bridged Endpoint je Attribut neu; das Privileg wird an einer anderen Instanz beurteilt als der, die antwortet | `endpoint/dispatcher.go:371-377`, `:460`, `:1558-1575`; `endpoint/materialize.go:61-345` | Einmal je (Request, Endpoint) materialisieren | nein | Pass 2 |
| 139 | 1 | medium | Die Event-Read-Pipeline besteht aus fünf exportierten Bausteinen | `im/read.go:598-605`, `:650`, `:711`, `:744-746`, `:841`, `:1014`; `im/event_filter.go:18-42`; `bridge/receive_dispatch.go:305-317` | Ein `NewEventReports` | ja | Pass 2 |
| 140 | 1 | medium | Der Accessing-Fabric-Stempel hat drei öffentliche Namen; `FabricFilterFromContext` (51 Stellen) verwirft `ok` | `im/fabric_context.go:37-60`; `contract/accessing_fabric.go:24`, `:35` | Nur das Paar in `contract` | ja | Pass 2 |
| 141 | 1 | medium | `Subscription.Close` ist exportiert und umgeht den Manager | `im/subscription/subscription.go:278-287`; `im/subscription/manager.go:245-262`, `:549-565` | Nicht exportieren | ja | Pass 2 |
| 142 | 1 | medium | Test- und Harness-Schalter in der öffentlichen `Config`/`OTAConfig` (Seam-Urteil Klasse c) | `node/config.go:191-200`, `:845-848`; `node/ota.go:95-97`, `:133-151` | Harness-Applier nach `examples/` | nein laut Verifikation; das Entfernen der Felder selbst wäre ein Bruch | Pass 2 |
| 143 | 1 | medium | Fabrics-Port: drei Schreiber für Vendor/VID; `RemoveGroupKeysByFabric` dupliziert die Kaskade | `store/port.go:83-103`, `:184-186`; `store/fabric.go:383-407`; `cluster/core/operational_credentials_pending.go:144-192` | `UpdateFabricVendorVerification` behalten, die anderen entfernen (`RemoveResumptionsByFabric` bleibt) | ja | Pass 2 |
| 144 | 6 | medium (v. high) | `InvokeBatch` gibt bei gescheitertem Batch eine Ergebnisliste zurück, in der jedes unbeantwortete Kommando als Success liest (Nullwert = `StatusSuccess`); die Doku lädt dazu ein, die Liste nach einem Fehler zu lesen | `client/interaction/invoke_batch.go:64`, `:75-81`, `:91`; `client/interaction/invoke.go:103-113`; `controller/client/interact.go:321` | Jedes Ergebnis trägt seinen Ausgang (`Err`/`Answered`), oder `nil` neben dem Fehler; ein Null-`Result` heißt nie Success | ja | Pass 3 |
| 145 | 6 | medium (v. high) | `attestation.Trust` macht aus einem unbekannten `TrustMode` „kein Store" — Kette, PAA und Revocation werden dann übersprungen —, und der Nullwert ist `Development` mit den CSA-Test-PAAs; über keinen Pfad im Baum erreichbar | `controller/attestation/trust.go:15-26`, `:56-71`; `controller/attestation/validate.go:172-178`; `controller/attestation/store.go:105-112` | `Trust` gibt `(PAAStore, error)` zurück und lehnt einen unbenannten Modus ab; Nullwert fail-closed (K10; ADR 0020 Entscheidung 5 deckt nur den Harness-Default, Abschnitt 5.4) | ja | Pass 3 |
| 146 | 6 | medium (v. high) | Ein Scene-Recall, dessen Writer ablehnt, wird nicht zurückgerollt: `MatterApplySceneValues` verwirft jedes Bewegungsergebnis und nimmt keinen Snapshot, anders als `MatterInvoke` (die vom Reviewer genannte Folge „bleibt im neuen Farbmodus" hat die Verifikation als falsch beschrieben korrigiert; die Korrektur lag mir nur gekürzt vor) | `cluster/light/colorcontrol_scenes.go:34-36`, `:77-101`; Vergleich `cluster/light/colorcontrol_commands.go:30-39`, `:56-68`; `cluster/light/colorcontrol_modes.go:15-35` | Snapshot und `rollback` wie in `MatterInvoke`; besser gibt `MatterApplySceneValues` einen `error` zurück | nein | Pass 3 |
| 147 | 6 | medium (v. high) | `alarmbase`: der Host-Setter `ResetLatchedAlarms` meldet seine Änderung als `OriginCommand`; die Geschwister `SetMask`/`SetState` melden `OriginHostSet` | `cluster/alarmbase/alarmbase.go:394`, `:423`, `:429-439`, `:480-489`; `contract/change.go:25-35` | `resetLatched` bekommt den Origin als Parameter; ein Test je Einstieg | nein | Pass 3 |
| 148 | 6 | medium | WindowCovering ohne `Mover`: Kommandos ändern TargetPosition und OperationalStatus, ohne die Change-Listener zu benachrichtigen | `cluster/cover/windowcovering_server.go:756-797`, `:800-850`, `:968-1012` | Geänderte IDs sammeln und nach Freigabe von `s.mu` mit `NotifyFrom(OriginCommand, …)` melden, wie `MatterWriteCommit` | nein | Pass 3 |
| 149 | 6 | medium | `opstate`: dasselbe Ereignis hat zwei öffentliche Wege mit entgegengesetzter Antwort im unmontierten Zustand — `EmitOperationCompletion` und der OperationalError-Emit geben `nil`, `EmitEvent` gibt `ErrNotMounted` (erweitert einen low-Fund aus Pass 1, dort unverifiziert) | `cluster/opstate/opstate_server.go:937-943`, `:1050-1062`, `:1091-1099`; `cluster/opstate/typed.go:216-219` | Ein Emit-Pfad über die `ErrNotMounted`-Prüfung | nein | Pass 3 |
| 150 | 6 | medium | Switch-Gesten melden nichts zurück: `Fire*` ohne Rückgabe, der `EmitEvent`-Fehler (`ErrNotEmitted`, `ErrNotMounted`) wird verworfen, die Position nicht geprüft | `contract/switchevents.go:25-37`; `cluster/switch/server.go:833-847`, `:857-899`; `cluster/specserver/server.go:1124-1136` | Die Gestenmethoden geben `error` zurück (ändert `contract.SwitchEventEmitter`); mindestens loggen | ja | Pass 3 |
| 151 | 6 | medium | `camera.Service.Close` gibt `nil` und `Release` gar nichts zurück, auch wenn die EndSessions scheiterten — nur ein Log (widerlegt: dass ein kurzer `ctx` jedes EndSession verhindere; sie laufen auf eigenem Budget, `controller/camera/manager.go:217-219`) | `controller/camera/service.go:294-337`, `:488-490`; `controller/camera/manager_session.go:413-434`, `:450-498` | Stop-Fehler mit `errors.Join` zurückgeben; `Release(ctx, owner) error` | ja | Pass 3 |
| 152 | 6 | medium | Ein geschlossener Controller antwortet mit `ErrConfiguration`; kein Sentinel trennt „geschlossen" von „falsch konfiguriert" (`controller/camera` exportiert bereits `ErrClosed`) | `controller/controller.go:83-86`, `:322-328`, `:1352-1355`; `controller/groups.go:125-127`; `controller/code.go:146`; `controller/vendorinfo.go:50`, `:83` | `ErrClosed` exportieren, `errClosed` darauf stützen | ja | Pass 3 |
| 153 | 6 | medium | `announcements.close()` wartet unbegrenzt auf einen Provider-Write, der auf `context.Background()` läuft; der Lebenszeit-Context des Managers existiert und wird nicht benutzt (erweitert einen low-Fund aus Pass 1, dort unverifiziert) | `controller/softwareupdate/announcements.go:134-162`, `:204`, `:233-243`; `controller/softwareupdate/manager.go:591`, `:678`, `:699-701` | Ein Lebenszeit-Context, den `close()` vor `Wait` abbricht (wie `CertificateStore.Close`, `controller/dcl/certstore.go:248-251`) | nein | Pass 3 |
| 154 | 6 | medium | `topology.Service.Close` kehrt zurück, während ein Observer noch gerufen werden kann, und wartet auf keine Goroutine — gegen die eigene Doku (`:565-567`) und ADR 0026 Prinzip 5 | `controller/topology/service.go:406-412`, `:441`, `:531-560`, `:569-590` | `Close` nimmt `emitMu`, nachdem es `closed` gesetzt hat; eine WaitGroup für `runRefresh` und die Timer | nein | Pass 3 |
| 155 | 6 | medium | `fabrictest`: die Wire-Helfer, `rawExchange` und `Discover` lesen Ergebnisvariablen, die die von `Site.Run` verlassene fn-Goroutine noch schreiben kann (für `Commission` und PASE nicht gezeigt; erweitert einen low-Fund aus Pass 1) | `fabrictest/site.go:702-716`; `fabrictest/wire.go:86-92`, `:197-203`, `:211-217`; `fabrictest/raw.go:25-45` | Das Ergebnis über einen Kanal zurückgeben, kein geteilter Zustand — **eingeschränkt:** nicht auf `finished` warten; das Verlassen ist ADR 0028 Entscheidung 3 (Abschnitt 5.4) | nein | Pass 3 |
| 156 | 6 | medium | Die mDNS-Empfangsschleife gibt nach 20 Lesefehlern endgültig auf und loggt nur; nichts meldet den Zustand oder öffnet den Socket neu | `mdns/socket.go:98-101`, `:157-202`; `mdns/responder.go:250-254`, `:493-498` | Den terminalen Fehler dem Besitzer melden (Health-Zustand) oder neu öffnen | nein | Pass 3 |
| 157 | 6 | medium | `otbr.BorderRouter` macht aus jedem `/diagnostics`-Fehler — auch aus einem abgebrochenen `ctx` und einem Transportfehler — einen Erfolg; `ThreadVersion` gibt den Config-Wert zurück, als sei er gemessen | `thread/otbr/borderrouter.go:121-129`, `:359-362`; `thread/otbr/client.go:384-394` | Nur `CodeUnsupported` schlucken, jeden anderen Fehler zurückgeben (ADR 0027, Abschnitt 5.4) | nein | Pass 3 |
| 158 | 4 | medium | `ble/bluez` exportiert `DefaultAdapter`, `ErrNoAdapter` und `ErrServing` nur unter Linux; Code, der sie nennt, kompiliert auf anderen Plattformen nicht | `ble/bluez/central_linux.go:55-59`; `ble/bluez/peripheral_linux.go:54-59`; `ble/bluez/doc.go:49-60` | Konstanten und Sentinels in eine Datei ohne Build-Tag | nein | Pass 3 |
| 159 | 4 | medium | Ein TCP-Kanal wird über die Identität eines neu allozierten `*net.UDPAddr` benannt; eine wertgleiche Adresse wählt still den UDP-Socket; `Session.Transport` schließt BLE aus einem Manager-weiten Flag (erweitert einen low-Fund aus Pass 1: der BLE-Kanal mit `"ble-"`-Zone) | `client/exchange/channel.go:61-106`, `:163-168`, `:172-189`; `client/exchange/manager.go:358`, `:538`, `:1053` | Ein typisierter Träger je Session (`ChannelID` oder `Route`), zusammen mit dem BLE-Fall (E18) | ja | Pass 3 |
| 160 | 4 | medium | Die monotone Lesung ist ein optionales Interface per Type-Assertion; eine umhüllende `Clock` fällt still auf die Wanduhr zurück — `device/queue.go:47-79` im eigenen Baum tut es | `clock/monotonic.go:21-35`; `client/peer/peer.go:663-667`; `device/queue.go:47-79`; `internal/inflight/inflight.go:166` | `Monotonic()` als Methode von `clock.Clock` (E21) | ja | Pass 3 |
| 161 | 4 | medium | Session-Eigentum der Kamera als benachbarte bare Strings (`owner`, `key`, `requestedBy`); `""` ist doppelt belegt („kein Owner" und „Release") | `controller/camera/service.go:150-159`, `:449-455`, `:469`, `:488`; `controller/camera/provider_route.go:96`; `controller/camera/manager_session.go:378` | `type Owner`, `type SessionKey` oder ein `SessionRef` | ja | Pass 3 |
| 162 | 4 | medium | `operational.Entry` exportiert veränderliche Identitäts- und Schlüsselfelder (`SessionID`, `Session`, `AttestationChallenge`) und zwei Setter auf einem geteilten Struct, das dem Manager gehört | `secure/operational/manager.go:623-643`, `:739`, `:764`, `:1615-1637`, `:1994` | Unexportierte Felder mit Lese-Accessoren; die `Set*` in die Open-Pfade — **eingeschränkt:** nicht „hinter den Seam" (Seam-Urteil) | ja | Pass 3 |
| 163 | 4 | medium | `AckTracker` nimmt den Exchange-Schlüssel als drei Positionsskalare, obwohl `ExchangeKey` exportiert ist; Aufrufer mit einem `ExchangeKey` packen ihn wieder aus | `transport/mrp/ack.go:117-124`, `:160-262`; `bridge/ackpump.go:280` | Die Methoden nehmen `ExchangeKey`; `LookupAndDischarge` entfällt | ja | Pass 3 |
| 164 | 1/6 | medium | Die NOC-Identität erreicht CASE über drei optionale Extraktor-Interfaces per Type-Assertion, jedes dekodiert das NOC erneut; fehlt der CAT-Extraktor oder scheitert er, gibt es still keine CATs (erweitert einen low-Fund aus Pass 1 zur Revocation-Assertion) | `secure/mattercert/verify.go:304-378`; `secure/sigma/protocol.go:1311-1316`, `:1345-1368`; `secure/sigma/initiator.go:143-147` | Eine `PeerVerifier`-Methode mit einem geprüften Ergebnis `PeerIdentity{PublicKey, NodeID, FabricID, CATs}` (E21) | ja | Pass 3 |
| 165 | 1/6 | medium (v. high) | Nur der modul-eigene `sqlstore` weiß, welche gespeicherten Werte Geheimnisse sind (kopierte unexportierte IDs, per Test im Gleichschritt); der `Store` eines Hosts erhält Setup-Passcode und ICD-Schlüssel ohne Kennzeichnung — ein fehlendes Signal im Port, kein Leck | `controller/client/store.go:12-39`; `controller/client/onboarding.go:20-35`; `controller/client/sqlstore/sqlstore.go:55-75`; `controller/client/sqlstore/seal.go:40-53` | Geheimhaltung in den Port: ein typisierter Wert oder ein exportiertes Prädikat (E14) | ja | Pass 3 |
| 166 | 1 | medium | `exchange.Session` exportiert Ein-Slot-Hooks (`OnAddressChanged`, `SetPeerMargins`, `SetTimingParameters`), an denen `client/peer` hängt; ein Aufruf des Embedders ersetzt den Beobachter des Peers | `client/exchange/session.go:159-166`, `:257`, `:365`; `client/peer/peer.go:445`, `:449`; `client/interaction/interaction.go:208` | Beobachter mit mehreren Abonnenten, oder bei der Konstruktion setzen — **eingeschränkt:** nicht hinter `exchangeseam` (`seams-verdict.md:152`) (E20) | ja | Pass 3 |
| 167 | 1 | medium | Peer-Ereignisse auf zwei Wegen: Set-weite `Context`-Hooks und ein `Observer` je Peer; drei Ereignisse werden über beide nacheinander zugestellt | `client/peer/set.go:60-97`; `client/peer/observer.go:16-41`; `client/peer/peer.go:406-413`, `:467-474`; `client/peer/connection.go:1351-1360` | Ein Weg: `Observe(SetObserver)` mit `stop`; `Context` behält nur Kollaborateure (E20) | ja | Pass 3 |
| 168 | 1 | medium | Knoten-Ereignisse über ein `Hooks`-Struct bei der Konstruktion, ICD-Ereignisse über sechs `On*`-Abos — verschiedene Multiplizität, Lebensdauer und Panic-Policy an einem `Node` | `controller/client/config.go:55`, `:93-182`; `controller/client/icd.go:383-440` | Eine Beobachtungsform für alle Ereignisse des Knotens (E20) | ja | Pass 3 |
| 169 | 1 | medium | Ein mit `client.New` gebauter `Node` bekommt weder Image-Quota noch ICD-Client; nur die `Registry` setzt beides (unexportiertes Feld in der exportierten `Config`) | `controller/client/config.go:64-67`; `controller/client/registry.go:257`, `:353`; `controller/client/node.go:141`, `:202`, `:811`; `controller/client/icd.go:295`; `controller/client/interact.go:123-128` | Eine Form: Konstruktion nur über die Registry, oder exportierte Felder | ja | Pass 3 |
| 170 | 1 | medium | PowerSource: Replaceability und Wired-Auswahl erreichen den Server nur über den Materializer des Moduls, der ein unexportiertes Feld schreibt; kein öffentlicher Konstruktor kann sie angeben | `cluster/measurement/materializers.go:146-166`; `cluster/measurement/measurement.go:1685-1730`, `:1769`, `:1850` | Ein Konstruktor mit `PowerSourceConfig`, den auch der Materializer ruft (das Materializer-Muster selbst: ADR 0017, Abschnitt 5.4) | ja | Pass 3 |
| 171 | 1 | medium | `mdns.Advertiser` lässt den Broadcast-Lebenszyklus aus; `node` und `bridge` finden ihn per anonymer Type-Assertion, ein umhüllender Advertiser verliert ihn still (im Code als gewollt kommentiert) | `mdns/advertiser.go:27-39`, `:107-126`; `mdns/responder.go:421-467`; `node/reannounce.go:19-39`; `bridge/securechannel.go:3100-3110`, `:3170-3175`; `bridge/ackpump.go:757-765` | Die Broadcast-Ereignisse in den Vertrag; `Noop` implementiert sie leer (E21) | ja | Pass 3 |
| 172 | 1 | medium | Zwei Resolver für eine operationale Instanz, beide mit Verweis auf `IpServiceResolution.ts`: `mdns.OperationalResolver` mit eigener Retry-Schleife und `client/discovery.Service.Resolve` | `mdns/operational_resolver.go:42-133`; `client/discovery/operational.go:31-60`; `node/security.go:728`, `:1610-1614` | Ein Resolver (`client/discovery`), den `node` über den bestehenden Port `AttachOperationalResolver` einhängt; `bridge` bleibt ohne `client/`-Import (ADR 0032; E18) | ja | Pass 3 |
| 173 | 1 | medium | `SessionIntervals` dreimal definiert (`controller`, `node`, `bridge`); die Validierung doppelt, mit verschiedenem Rückgabetyp | `controller/sessions.go:13-68`; `node/sessions.go:24`, `:53-74`; `bridge/bridge.go:402-404` | Ein Typ mit Validierung in einem rollenneutralen Paket (ADR 0026 Prinzip 12); die Fassaden aliasieren ihn (E1, E18) | ja | Pass 3 |
| 174 | 1 | medium | Die geprüften Header-Encoder `MarshalPacket`/`MarshalPayload` werden umgangen: die Produktion sendet an den acht gelesenen Stellen mit dem ungeprüften `Marshal`; `MarshalPayload` hat keinen Produktionsaufrufer | `transport/message/packet.go:26-88`; `transport/message/message.go:194`; `bridge/ackpump.go:881`, `:917`; `bridge/icd.go:128`; `bridge/case_initiator.go:545`; `bridge/securechannel.go:3086`; `bridge/ota_provider_link.go:796`; `client/exchange/manager.go:1524`, `:1534` | Ein öffentlicher Encoder, und der prüft; `Marshal` unexportiert | ja | Pass 3 |
| 175 | 1 | medium | `controller/dcl` und `snapshot` exportieren Helfer des Maintainer-Werkzeugs als öffentliche API (`PEMToDER`, `CheckTrustStoreCertificate`, `Fetch`, `FetchVendors`, `CDSignerKeyIDs`, `DefaultGitHubConfig`) | `controller/dcl/cert.go:107-129`; `controller/dcl/snapshot/fetch.go:24-115`; `controller/dcl/snapshot/vendors.go:144-179`; `controller/dcl/github.go:44-49` | In ein internes Paket, das `script/dclsnapshot` und beide `dcl`-Pakete importieren | ja | Pass 3 |
| 176 | 1/4 | medium | Schema-Constraints von Hand neben einer generierten Definition, die sie trägt; `ModeTagsMin` ist exportiert, ungenutzt und für MicrowaveOvenMode falsch | `cluster/modebase/modebase_server.go:224-231`, `:524-525`, `:540-549`; `cluster/light/colorcontrol_fields.go:147-153`, `:308-384`; `cluster/modeselect/modeselect_server.go:88-93` | Die Grenzen aus der generierten Definition ableiten (wie `modeTagBounds`) oder generieren; die exportierten Limits entfernen (E8) | ja | Pass 3 |
| 177 | 1 | medium | Der Idle-Reaper sagt zweimal „Mirrors matter.js"; dieselbe Datei und `by_design.md:1178` sagen, matter.js habe keinen (BD-Matter-IdleSessionReaper) — ein falsches Zitat, kein Verhaltensbefund | `secure/operational/manager.go:225`, `:575-586`, `:2053-2055` | Beide Sätze durch den Verweis auf den `by_design`-Eintrag ersetzen; Fable liest das Zitat | nein | Pass 3 |

**Was Pass 2 an Zeilen aus Pass 1 ergänzt** (keine neue Zeile, keine neue Zählung):

- **#26** — der null-Fallback hat bereits Umgehungen in Servern erzeugt:
  `contract/matter.go:66`; `cluster/core/time_synchronization_features.go:479-482`;
  `cluster/core/time_format_localization.go:146-155`.
- **#32** — auch `ElementQualities` und `WriteTransaction` reisen als `ctx`-Werte:
  `im/wildcard_path_flags.go:58-72`; `im/write.go:949-959`.
- **#33** — `Privilege` als `uint8` auch in `schema` (`schema/invoke_privilege.go:8-13`,
  `:24`; `schema/writable.go:85`, `:98`; `schema/fabric_scoped.go:90-115`). `schema`
  importiert nichts, also gehört der eine Typ dorthin oder in ein Blatt darunter.
- **#50** — der Store kodiert die Setting-Keys seiner Konsumenten fest, und nur das
  Modul kann versiegeln: `store/seal.go:293-325`; `store/port.go:253-279`. Vorschlag
  geschärft: Geheimhaltung als Teil des Settings-Ports, kein generischer Store (das
  wäre der in Pass 2 widerlegte Befund).
- **#55** — dieselbe Klasse in `node`: Serverrollen über unexportierte Interfaces
  (`node/failsafe.go:22-31`, `:53`; `node/jointfabric.go:22-57`;
  `node/matter_time.go:36-50`; `node/nonvolatile.go:63-67`; `node/node.go:317`).

**Was Pass 3 an bestehenden Zeilen ergänzt** (keine neue Zeile, keine neue Zählung;
15 der 49 Befunde). Zuerst die fünf, die eine Zeile erneut gefunden haben:

- **#3** — in Pass 3 erneut per Scratch-Lauf gemessen (`NewVerifier(nil, nil)` und
  `NewVerifier([]byte{}, nil)`). Zwei Aufrufer fallen auf `NewVerifier` durch, wenn die
  Fabric-Zeile kein RCAC hat: `node/security.go:74-78` (von `:497`),
  `cluster/core/operational_credentials.go:2609-2614` (von `:2659`). Bleibt medium.
- **#5** — dazu: `Trust` gibt Wert und Fehler zugleich zurück
  (`controller/open.go:61-100`). Die Formfrage steht jetzt als K10.
- **#54** — `secure/attestation/files.go:103-118`, `:157-177`;
  `secure/mattercert/csr.go:23`; `node/root.go:475`. Die Controller-Seite hat
  `crypto.Signer` schon (BD-Controller-KeysBehindSigner, `by_design.md:4459-4474`).
- **#76** — die zwei Keystream-Formen haben verschiedene MIC-Regeln (genau 16 Bytes in
  `secure/channel/group.go:130-133`, mindestens 16 in `secure/channel/privacy.go:129-131`,
  `:143`); Senden und Empfangen nutzen je eine andere (`groups/sender.go:362`,
  `groups/decode.go:313-314`). Ohne Produktionsaufrufer: `PrivacyMask`,
  `PrivacyMICSuffixSize`, `Session.PrivacyKey`, `Session.PeerPrivacyKey`.
- **#82** — `controller/controller.go:1138-1141`, `:1392-1418`: `keptCode` existiert nur,
  um einen von `Edit` ersetzten Passcode nachträglich zu erkennen. „Still" überzeichnet:
  die Überschreibung ist dokumentiert.

Dann die zehn Erweiterungen, in neun Zeilen:

- **#1** — dieselbe Klasse an zwei weiteren Stellen, je medium; high bleibt der
  Commissioning-Pfad. `Peer.Delete` loggt eine gescheiterte Löschung nur
  (`client/peer/peer.go:780-793`; beide Aufrufer verwerfen das Ergebnis,
  `controller/client/registry.go:550-553`, `node/client.go:381-383`); matter.js lässt
  den Fehler an der Stelle durch (`packages/protocol/src/peer/Peer.ts:525-532` am Pin).
  Und die Settings-Mutatoren `Disable`, `Enable`, `SetAutoSubscribe`,
  `SetDefaultSubscription` geben `nil` zurück, wenn das Speichern scheitert
  (`controller/client/node.go:449-460`, `:698-699`, `:753-758`, `:769-770`;
  `controller/client/network.go:166-168`, `:174-181`) — ein deaktivierter Knoten startet
  nach einem Neustart wieder (`controller/client/registry.go:573-581`).
- **#6** — `CertificateStore.AddCertificate` gibt `(true, nil)` zurück, nachdem
  `saveIndex` den Fehler nur geloggt hat; `putCDSigner` ebenso
  (`controller/dcl/certstore.go:659`, `:693-695`, `:768-773`). matter.js lässt ihn durch
  (`packages/protocol/src/dcl/DclCertificateService.ts:858`, `:881`, `:1156-1165` am
  Pin). Der Teil zu `Update` ist widerlegt.
- **#21** — ColorControl gibt seinen Writern für jeden Wert `context.Background()`;
  `SyncColorTemperatureWithLevel` verwirft sein `ctx`
  (`cluster/light/colorcontrol_transitions.go:137-145`, `:379`).
- **#33** — `spec.Privilege` und `spec.Priority` sind typisiert, der Vertrag nimmt
  `uint8` (`cluster/specserver/instance.go:229-250`; `contract/matter.go:343-349`,
  `:378`, `:403`, `:428`). Neu: die Event-Priorität existiert als zwei unabhängig
  nummerierte Enums mit barer Konvertierung (`cluster/specserver/instance.go:271`;
  `contract/matter.go:1130-1140`; `cluster/spec/model.go:400-407`). Der Status-Teil
  desselben Befunds ist #31 (`contract/status.go:25`; `cluster/specserver/status.go:38-41`).
- **#41** — der Wi-Fi-Port: Status, Security und Band als `uint8`
  (`contract/wifi.go:22-31`, `:125-127`, `:134-135`); der Treiber castet generierte
  Enums herunter (`wifi/wpasupplicant/driver.go:85-88`; `wifi/wpasupplicant/bss.go:160-165`),
  der Cluster wieder hinauf (`cluster/core/network_commissioning_wifi.go:1191-1193`).
  Vorschlag: benannte Typen in `contract` (bleibt stdlib-only; ADR 0031 Entscheidung 2).
- **#43** — die zwei Host-Set-Wege von ColorControl haben verschiedene Semantik: `Set`
  konvertiert beim Moduswechsel und bestätigt ein Echo
  (`cluster/light/colorcontrol_set.go:49-79`); `SetAttributes` tut beides nicht und
  lässt ein inkonsistentes Paar ColorMode/EnhancedColorMode zu
  (`cluster/light/colorcontrol_typed.go:51-95`, `:100-123`, `:128-156`).
- **#78** — `camera.Signal` und fünf Konstanten sind Forwarding-Aliase von
  `controller.CameraSignal` (`controller/camera/service.go:79-91`;
  `controller/serve.go:84-86`). Gemessener Konsument laut Verifikation:
  `go-fabric-server` `controllerapi/camera_events.go:179` (Commit nicht genannt).
- **#100** — in `modebase` verlieren die Zweitnamen zusätzlich den Typ: jede
  Tag-Konstante ist `uint16(<Ableitung>.ModeTagX)`, die Tags einer Ableitung kompilieren
  in den Modi einer anderen (`cluster/modebase/modebase_server.go:157-218`, `:233-238`);
  ebenso `cluster/onoff/onoff.go:57`.
- **#101** — Folge der zwei Controller-Formen: ein `ControllerOptions`-Struct für beide,
  und jede Form ignoriert still eine andere Teilmenge der Felder
  (`fabrictest/controller_config.go:28-31`, `:48-107`; `fabrictest/controller.go:86-99`,
  `:152-180`).

Fünf neue Zeilen aus Pass 3 setzen auf einen low-Fund aus Pass 1 auf, der dort nicht
verifiziert und in keiner Tabelle war: #149, #153, #155, #159, #164.

Dubletten über Gruppen hinweg (dieselbe Ursache, zwei Berichte): #11/#26, #29/#106,
#22/#92, #40 und die `HasFeature`-Funde der Gruppen camera und examples; aus Pass 2:
#49/#128 (Host-Adressen in `endpoint`), #60/#133 (zwei Adressierungen des Bridged
Device), #64/#135 (Fail-Safe-Kopplung), #32/#114/#140 (Request-Deskriptor über `ctx`);
aus Pass 3: #5/#145 (`TrustMode`), #50/#165 (Geheimhaltung außerhalb des Ports),
#85/#167/#168 (zwei Beobachtungswege), #27/#160/#164/#171 (Fähigkeit per Assertion),
#132/#172/#173 (dasselbe zweimal in den zwei Stacks).

## 3. Stärken

Die Punkte 1–8 stammen aus Pass 1 und 2. Pass 3 ändert keinen davon, erweitert 4 und
fügt 9–12 hinzu; was aus Pass 3 kommt, sind die Stärken-Listen der Chunks — Angaben
der Reviewer mit ihren Zeilen, nicht von Fable gegengelesen.

1. **Ehrlicher Verdrahtungsvertrag.** `bridge/bridge.go:43-258` nennt jeden Port in
   Aufrufreihenfolge und ob sein Fehlen sichtbar oder still scheitert (ADR 0008 hält
   den stillen Noop als bekannte Kosten fest).
2. **Fail-closed auf jedem Pfad.** Ein Dispatcher ohne `ACLChecker` verweigert alles
   (`im/fabric_context.go:202-220`); `CheckACL` ist nach vollständiger Lektüre auf jedem
   Pfad fail-closed (`endpoint/dispatcher.go:1709-1897`); `AttachAuxiliaryACL` scheitert
   geschlossen (ADR 0009/0010). Pass 3 fand außerhalb des Kerns einen Fail-open, der im
   Baum nicht erreichbar ist (#145), und sonst in keinem Chunk einen.
3. **Lebenszyklus mit Slot und Lauf-Generationen.** `bridge/bridge.go:1293-1312`,
   `node/node.go:1576-1641`; WaitGroups unter Lock, `Stop` wartet
   (`bridge/reply.go:96-104`, `im/subscription/engine.go:47-115`).
4. **Begrenzte Tabellen gegen unauthentifizierte Fluten — im ganzen Baum.**
   `bridge/outbound_reliable.go:509-554`, `bridge/receive.go:455-465`; Route und
   Ack-Pflicht werden unter `ackRouteMu` atomar geführt (`bridge/ackpump.go:191-260`).
   Aus Pass 3: die mDNS-Antwortmaschine (`mdns/answer.go:66-132`, `:336-356`), der
   Discovery-Cache (`client/discovery/names.go:35-94`, `:535-570`), die
   TCP-Verbindungsgrenze mit Bedrohungsmodell (`transport/tcp/listener.go:29-99`,
   `:454-482`), der geordnete UDP-Rückstau (`transport/udp/ordered.go:22-39`,
   `:135-162`), das DER-Budget der CRL-Prüfung (`controller/dcl/crl.go:53-67`,
   `:147-184`) und der Ziel-Guard des DCL-Clients (Dial-Kontrolle, Redirects, kein
   Downgrade auf http).
5. **CASE-Zulassung zweifach gegen die Generation geprüft.**
   `node/security.go:765-793`, `:1250-1265`.
6. **Store: nach Bereichen geschnittener Port mit exportierter Contract-Suite und
   Versiegelung.** `store/port.go:56-359`, `store/storetest/storetest.go:43`; AAD,
   Canary und Scrub in `store/seal.go:200-226`, `:421-473` (ADR 0029).
7. **Die Surface ist ein Wert.** Kanonisch geordnet, hashbar, mit zentraler
   Policy-Präzedenz (`surface/policy.go`, ADR 0030); *Ahead of matter.js* als
   typisierte `surface.AheadSet` (`cluster/core/ahead.go:21-48`).
8. **Die Zielform existiert schon.** `examples/quickstart-device/main.go` (~60 Zeilen,
   nur Fassade), `endpoint/assembler.go:24-118` (Config mit `Validate()`), und
   `listeners[T]` als eine Callback-Regel mit `…Async` (`node/listeners.go:22-96`,
   ADR 0025 Prinzip 8). Pass 3 macht daraus einen Maßstab: es ist die Form, die
   E20 unterhalb der Fassade verlangt.
9. **Provenienz als Regel, nicht als Ausnahme.** Alle 25 Chunks von Pass 3 beurteilen
   sie als stark: gespiegeltes Verhalten nennt matter.js oder chip mit `file:line` am
   Pin, und was über matter.js hinausgeht, ist mit Review- oder `by_design`-ID
   markiert. Bestätigt falsch ist ein Zitat (#177); als Lücken genannt, low und
   unverifiziert: `controller/client` zitiert fünf matter.js-Commits neben dem Pin, die
   MRP-Zeitkonstanten und der Salt-Code von SPAKE2+/CASE tragen kein Zitat. Ob die
   Zitate inhaltlich stimmen, hat dieses Review nicht geprüft (Parität ist nicht
   Gegenstand).
10. **Geheimnisse haben eine Lebensdauer.** Scrub auf jedem Ausgang in `sigma` und
    `spake2` (`secure/sigma/zero.go`, `secure/spake2/spake2.go:713-742`); der
    Schlüsselabbau der Session über atomare Zeiger (`secure/channel/session.go`);
    `SecretCode` und `ICDRegistration` schwärzen unter `fmt`, `slog` und JSON
    (`controller/client/onboarding.go:131-179`, `controller/client/redact.go:30-60`);
    das Wi-Fi-Credential erreicht weder Log noch Fehler
    (`wifi/wpasupplicant/driver.go:887-899`).
11. **Nebenläufigkeit als geschriebener Vertrag.** Eine Lock-Reihenfolge und Hooks
    außerhalb der Locks in `operational.Manager` (`establishMu` → `mu` → `e.mu`); der
    Discovery-Cache hält allen Zustand auf einer Goroutine
    (`client/discovery/loop.go:23-122`); `onoff` und der Thermostat trennen
    Kommando-Queue und Zustands-Lock, damit ein Host-Port re-entrant rufen kann; das
    Commit-Fenster von `specserver`; `changetx.Tx.Close` läuft jeden Schritt auch nach
    einem Panic (`internal/changetx/tx.go:182-217`). Kein Chunk meldet ein Race in
    diesen Teilen; gelaufen ist keines davon.
12. **Strenge, begrenzte Decoder.** `secure/mattercert/decode.go` und `der.go` prüfen
    jedes Member auf TLV-Typ und Breite; die PASE-, Header-, BTP- und
    Thread-TLV-Decoder lehnen mit zitierter Regel ab; `secure/aesccm` vergleicht das
    Tag in konstanter Zeit und lässt `dst` bei Fehlschlag unberührt; `specserver`
    vergleicht Integer-Grenzen exakt (`cluster/specserver/write.go`).

## 4. Abdeckung

`linesRead` ist in jedem Pass die Angabe des jeweiligen Reviewers. Für diese Fassung
habe ich die Summen einmal nachgezählt (Skript über `git ls-files '*.go'` an
`cb0801c49`; ohne `_test.go`, ohne Dateien mit Generator-Vermerk im Kopf, ohne
`script/`, `notes/`, `internal/chipdm`, `internal/chiptool`):

| Teil | Zeilen (gezählt) | Vollständig gelesen in |
| --- | --- | --- |
| Kern: `bridge`, `cluster/core`, `node`, `device`, `contract`, `surface`, `im`, `endpoint`, `store`, `schema`, `groups`, `conformance`, `eligibility` (mit Unterpaketen; ohne die elf generierten `schema`-Dateien, 11 301 Zeilen) | 132 634 | Pass 2 — die Zahl des Passes trifft die Zählung genau |
| Rest ohne die zwei Gruppen unten | 197 128 | Pass 3 — die Zahl des Passes trifft die Zählung genau |
| `cluster/camera`, `jointfabric`, `tls`, `threadbr`, `netinfra`, `media`, `lock`, `closure`, `servicearea` | 24 040 | **nur Pass 1** (dort „~24 000, Schätzung", Kommentarzeilen herausgefiltert, für vier Pakete keine Zeilenbuchführung) |
| `examples/` | 18 913 | **nur Pass 1** (dort 18 100 gelesen; `reference-bridge/camera.go:760-1503` nur grep, vier Dateien verdichtet) |
| eine 41-Zeilen-Datei (`doc.go` der Wurzel oder `parity/parity.go`; welche, ist nicht auflösbar) | 41 | keinem Pass zuzuordnen |
| **Summe handgeschrieben, ohne Tests** | **372 756** | 329 762 (88,5 %) in Pass 2 und 3 vollständig; 42 953 (11,5 %) nur in Pass 1 |

Gemessen ist die Zeilensumme. **Geschlossen** ist, welche Pakete in Pass 3 fehlten: die
Chunks tragen nur den Namen ihres ersten Pakets; dass genau die zwei genannten Gruppen
fehlen, folgt daraus, dass die Zählung ohne sie auf die Zeile aufgeht und dass die
Urteile der Chunks r05–r11 keines der neun Cluster-Pakete und kein Chunk `examples/`
nennt. Die verdichtete Fassung von Pass 3 nennt außerdem
`cluster/spec/colorcontrol/kelvin_to_xy.go` (1 913 Zeilen, eine Tabelle) als nicht
vollständig gelesen und zugleich 197 128 von 197 128 Zeilen als gelesen; beides kann
nicht stimmen, die Differenz ist höchstens diese eine Datei.

**Nicht reviewt, in keinem Pass:** `script/` (18 849 Zeilen ohne Tests, darunter die
Generatoren), `notes/`, `internal/chipdm`, `internal/chiptool`, sämtliche Tests
(rund 657 000 Zeilen `_test.go`), generierter Code (rund 139 000 Zeilen, darunter
`cluster/spec/*/…_gen.go`, die generierten Gerätetypen unter `device/`, die
`schema`-Tabellen). Wo ein Befund den
Generator betrifft (#19, #41, #46, #47, #102, #103, #121, #176), ist er an der Ausgabe
gefunden, nicht am Generator. **Nicht Gegenstand:** Parität mit matter.js,
Zertifizierbarkeit. **Nicht gelaufen:** `make race`, `make ci`, irgendein Test.

**Pass 3 — der Rest, vollständig bis auf die zwei Gruppen.** 197 128 Zeilen in
25 Chunks. Die Spalte „Inhalt" ist aus den Urteilen der Chunks geschlossen, nicht
geliefert. Konsumenten-Greps und ihre Commits sind für Pass 3 nicht geliefert (eine
Notiz nennt `go-fabric-server`, #78).

| Chunk | Inhalt | Zeilen | medium | low oder herabgestuft | widerlegt |
| --- | --- | --- | --- | --- | --- |
| r00 | `bdx`, `binding`, `ble/bluez` | 8 475 | 1 | 12 | 0 |
| r01 | `ble/esphome`, `client/discovery` | 7 575 | 0 | 10 | 1 |
| r02 | `client/discovery`, `client/exchange` | 7 767 | 1 | 16 | 0 |
| r03 | `client/exchange`, `client/handshake`, `client/interaction` | 8 386 | 2 | 10 | 0 |
| r04 | `client/jcm`, `client/peer`, `clock`, `cluster/alarmbase` | 8 474 | 4 | 15 | 0 |
| r05 | `cluster/appliance`, `boolcfg`, `cover`, `energy` | 7 267 | 1 | 18 | 0 |
| r06 | `cluster/energy`, `fan`, `filter`, `levelcontrol` | 8 248 | 0 | 14 | 0 |
| r07 | `cluster/light`, `measurement`, `modebase`, `modeselect`, `onoff` | 7 882 | 6 | 11 | 1 |
| r08 | `cluster/onoff`, `opstate`, `pump`, `sensing`, `cluster/spec` | 8 280 | 1 | 16 | 0 |
| r09 | `cluster/spec` | 8 461 | 1 | 18 | 0 |
| r10 | `cluster/specserver`, `switch`, `thermo` | 7 092 | 1 | 13 | 1 |
| r11 | `cluster/thermo`, `transition`, `wire`, `controller/attestation` | 8 391 | 0 | 18 | 0 |
| r12 | `controller/attestation`, `ble`, `ca`, `camera` | 8 417 | 1 | 14 | 1 |
| r13 | `controller/camera` | 7 849 | 3 | 10 | 1 |
| r14 | `controller/camera`, `controller/client` | 7 698 | 2 | 15 | 0 |
| r15 | `controller/client` | 8 468 | 2 | 9 | 0 |
| r16 | `controller/commissioner` | 7 454 | 0 | 12 | 0 |
| r17 | `controller` (Wurzel), `controller/dcl`, `softwareupdate` | 8 398 | 7 | 11 | 0 |
| r18 | `controller/softwareupdate`, `topology`, `dcl` | 8 318 | 1 | 13 | 1 |
| r19 | `dcl`, `diagevent`, `fabrictest`, `icd`, `internal/*` | 8 478 | 2 | 13 | 0 |
| r20 | `internal/*`, `logring`, `mdns` | 7 917 | 2 | 13 | 0 |
| r21 | `mdns`, `secure/aesccm`, `attestation`, `channel`, `mattercert` | 6 935 | 5 | 14 | 0 |
| r22 | `secure/operational`, `setup`, `sigma`, `spake2` | 8 129 | 2 | 16 | 1 |
| r23 | `secure/spake2`, `thread`, `tlv`, `transport/btp`, `message` | 8 309 | 2 | 15 | 0 |
| r24 | `transport/mrp`, `tcp`, `udp`, `wifi` | 4 460 | 2 | 11 | 0 |
| **Summe** | | **197 128** | **49** | **337** | **7** |

**Pass 2 — die vier schwachen Gruppen, vollständig.** 132 634 von 132 634 Zeilen,
17 von 17 Chunks, `failed: []`, `missed: []` in jedem Chunk.

| Chunk | Inhalt | Zeilen |
| --- | --- | --- |
| k00–k03 | `bridge` | 8 469 + 7 846 + 7 797 + 8 327 |
| k04 | `bridge`, `cluster/core` | 8 455 |
| k05–k07 | `cluster` (`core`) | 8 469 + 5 806 + 8 115 |
| k08 | `cluster`, `contract`, `conformance`, `device` | 8 458 |
| k09 | `device`, `endpoint`, `eligibility` | 8 232 |
| k10 | `endpoint`, `groups` | 8 413 |
| k11 | `groups`, `im` | 8 073 |
| k12 | `im`, `node` | 7 993 |
| k13 | `node` | 8 371 |
| k14 | `node`, `schema`, `store` | 8 249 |
| k15 | `store` | 7 762 |
| k16 | `store`, `surface` | 3 799 |

`filesPartial` nennt in Pass 2 nur Lektüre **außerhalb** des eigenen Chunks (k01, k10:
`bootid`, ein grep auf die Groupcast-Definition; k16: `store/port.go:250-345`, ein grep
über `memstore`, `surface/profiles_gen.go:1-29`). Zwei Einschränkungen, die aus den
Angaben nicht auflösbar sind: die Chunks tragen nur den Namen des obersten
Verzeichnisses — dass „cluster" in k04–k08 `cluster/core` meint, ist aus dem Auftrag
und der Größe geschlossen; und ob generierte Dateien oder Tests in den Chunks lagen,
steht nirgends. Konsumenten-Greps in Pass 2: openccu-loom `0628d544`, go-ha2fabric
`6bc53a0`, go-fabric-ui `316c50c`, go-fabric-server `013c0f8` (ein Chunk nennt
`acdd47c`); go-fabric `cb0801c49`.

**Pass 1 — alle 13 Gruppen.** Die rechte Spalte ist für die vier Kern-Gruppen durch
Pass 2 und für sieben weitere durch Pass 3 überholt; sie gilt nur noch für die zwei
Gruppen, die allein Pass 1 gelesen hat (`cluster/camera` … `servicearea` und
`examples/*`). Was dort nicht
zeilenweise gelesen wurde, ist nur durch grep auf Signaturen, `any`, Assertions,
Goroutinen und verworfene Fehler abgedeckt — für diese Dateien ist das Fehlen von
Befunden **kein** Befund.

| Gruppe | linesRead | Nicht oder nur teilweise gelesen |
| --- | --- | --- |
| `bridge`, `bridge/bridgetest` | 5 200 | ~15 % von 34 593 Zeilen zeilenweise. Nur grep: `ble.go`, `chunk_send.go`, `chunk_waits.go`, `exchange_routing.go`, `group_messaging.go`, `outbound_reliable.go`, `pase_close.go`, `subscription_persistence.go`, `subscription_reestablish.go`, `supersession.go`, `tcp_listen.go`, `write_hold.go`, `im_gate.go`, `privacy.go`, `session_order.go`, `metrics.go`, die `fields_reader_*.go`; Ausschnitte von `subscribe.go`, `securechannel.go`, `receive_dispatch.go`, `handlers.go`, `reply.go`, `bridge.go` (1346–1799, 2181–2485 ungelesen) |
| `cluster/core` | 3 900 | ~12 % direkt. Nur Signaturen: `access_control_auxiliary.go`, `actions.go`, `descriptor.go`, `group_key_management.go`, `groups.go`, `network_commissioning*.go`, `ota_*.go`, `scenes_attributes.go`, `software_diagnostics.go`, `time_synchronization*.go`, `vid_verification.go`, `general_commissioning_rollback.go`, `general_commissioning_tc.go` u. a. |
| `node`, `node/metrics`, `device`, `contract`, `surface` | 5 000 | ~5 000 von ~30 100 Zeilen. 47 `node`-Dateien ungelesen (u. a. `commissioning.go`, `security.go`, `root.go`, `lifecycle.go`, `ota.go`, `surface.go`), `aggregator.go` und `node.go` teilweise; 15 `device`-Dateien; `surface` großteils nur Signaturen |
| `im`, `im/subscription`, `endpoint/*`, `store/*`, `schema`, `groups`, `conformance`, `eligibility` | 5 600 | `im/read.go`, `read_expansion.go`, `subscribe.go`, `timed.go`, `write_chunking.go`; `endpoint/dispatcher.go:300-2308`, `devicetype_*.go`; fast ganz `store/` (`fabric.go`, `seal.go`, `sqlite.go`, `memstore`, `storetest`); `groups/decode.go`, `sender.go`, `keys.go` |
| `secure/*`, `transport/*`, `tlv`, `mdns` | 12 500 | `mdns/socket.go`; `mdns/answer.go` ab 672; `transport/btp/codec.go:134-353` |
| `client/*`, `binding`, `icd`, `icd/checkin`, `bdx`, `bdx/otaimage` | 10 000 | ~10 000 von 31 536 Zeilen. Voll: `bdx`, `icd`, `binding`. Nur Deklarationen: der Großteil von `client/discovery`, `client/exchange/{bdx,channel,mrp,session}.go`, `client/handshake/{pase,messenger}.go` und der Rumpf von `case.go`, `client/interaction/{invoke,read,write,report}.go`, der Großteil von `client/peer/connection.go` |
| `controller` (Wurzel), `client`, `commissioner`, `ca`, `topology` | 16 000 | keine Auslassung gemeldet |
| `controller/camera`, `softwareupdate`, `dcl` (+snapshot), `attestation`, `ble`, `dcl` | 5 500 | 19 `controller/camera`-Dateien ungeöffnet (alle `policy_*.go`, `registry.go`, `manager*.go`); `softwareupdate/announcements.go`, `script.go`; `controller/dcl/github.go`, `ledger.go`; `attestation/{pqc,profile,nocsr,cert,check}.go`; `controller/ble/bletest`; `dcl/types.go` |
| `cluster`, `cluster/spec`, `specserver`, `wire`, `thermo`, `energy` | 19 500 | `thermo/schedules_write.go`, `setpoints.go`; `energy/commoditytariff.go`, `commodityprice.go`, `commoditymetering.go`, `gridconditions.go`; `energy/evse.go` ab ~420; Mitte von `wire/admincommissioning.go` |
| `cluster/camera`, `jointfabric`, `tls`, `threadbr`, `netinfra`, `media`, `lock`, `closure`, `servicearea` | ~24 000 (Schätzung) | Kommentarzeilen in `jointfabric/datastore*.go` und `cluster/camera` beim Lesen herausgefiltert; für `tls`/`threadbr`/`netinfra`/`media` keine Zeilenbuchführung |
| Geräteserver (`levelcontrol`, `light`, `measurement`, `onoff`, `cover`, `fan`, … `transition`) | 6 600 | Nur umrissen: `alarm`, der Großteil von `alarmbase`, `appliance`, `boolcfg`, `filter`, `fan:420-1069`, `pump`, `valve`, `switch`, `modebase`, `opstate`, `sensing/ambient.go`, sechs `light`-Dateien, `measurement.go:1000-2035` |
| `ble/*`, `wifi/*`, `thread/*`, `fabrictest`, `internal/*` (ohne chipdm, chiptool), `clock`, `logring`, `bootid`, `diag`, `diagevent` | 15 000 | `ble/esphome/esphometest`; ~1 700 von 2 059 Zeilen `ble/bluez/peripheral_linux.go`; ~650 von 920 `central_linux.go`; ~800 von 1 198 `wpasupplicant/driver.go`; `internal/*seam*` nur überflogen (entschieden) |
| `examples/*` | 18 100 | `reference-bridge/camera.go:760-1503` nur grep; vier Dateien in verdichteter Form |
| **Summe** | **~146 900** | |

**Weiterhin nicht vollständig gelesen** (nach allen drei Pässen): die zwei Gruppen,
die nur Pass 1 gelesen hat — 42 953 Zeilen. In der Cluster-Gruppe (`camera`,
`jointfabric`, `tls`, `threadbr`, `netinfra`, `media`, `lock`, `closure`,
`servicearea`) sind Kommentarzeilen in `jointfabric/datastore*.go` und `cluster/camera`
herausgefiltert worden, und für `tls`, `threadbr`, `netinfra`, `media` gibt es keine
Zeilenbuchführung; in `examples/` ist `reference-bridge/camera.go:760-1503` nur per
grep abgedeckt. Dort ist dieses Review eine dichte Stichprobe mit Fable-verifizierten
Befunden (#12–#15, #21, #93–#95 und die `examples`-Zeilen), keine Abnahme: das Fehlen
weiterer Befunde ist dort **kein** Befund. Die Gruppe enthält mit `cluster/tls`,
`cluster/lock` und `cluster/jointfabric` Server mit Schlüssel- und Fabric-Bezug; sie
ist damit die schwächste verbleibende Stelle. Die frühere schwächste Stelle — die
Client-Seite der Sicherheitspfade (`client/handshake`, `client/exchange`) — ist durch
Pass 3 ganz gelesen.

## 5. ADR-Abgleich

Jeder Befund aus Abschnitt 2 und jede Entscheidung aus Abschnitt 7 ist gegen die 33
ADRs gehalten. Zeilenangaben sind die der ADR-Dateien unter `docs/adr/`.

### 5.1 Befunde, die ein ADR rechtfertigt

Vollständig durch ein ADR oder eine festgehaltene Entscheidung gedeckt — **widerlegt**,
nicht in Abschnitt 2:

| Befund | Deckung |
| --- | --- |
| Fassaden-Aliase in `node`, `controller` (Pass 1) | ADR 0025 Prinzip 3 |
| Store-Port generisch statt nach Bereichen (Pass 2) | ADR 0026 Prinzipien 1 und 7; ADR 0029 Konsequenz `:39-41`; `by_design.md:5321-5340` |
| ICD-Schlüssel unter einem Schlüssel im Store (Pass 2) | ADR 0029 Konsequenz `:45-49` |

Auf low herabgestuft, weil eine Entscheidung den Kern deckt (Pass 2, Auswahl):
Fenster-Setter der Commissioning-Server (ADR 0026 Prinzip 2); `OnChanged`/
`OnChangedAsync`-Paare (ADR 0025 Prinzip 8); Messages-Embedding (ADR 0013
Entscheidung 3, `:99-101`); Endpoint-Identität (ADR 0018 Entscheidung 4); Existenz von
`Sessions()`/`Subscriptions()`/`Root()` (ADR 0018 Entscheidung 5); `IdentifyHandler`
unter Lock (ADR 0026 Prinzip 6, Ausnahme für die Command-Queue); CASE-Record als
Zustandsmaschine (ADR 0005); PartsList-Override (W2-api-09, `CHANGELOG.md:1307`);
Aggregator-Batch (Entscheidungen 567/580/582/584/585); Hand-Reader mit Mehrfach-Decode
(`by_design.md:3975-3997`).

**Teilweise gedeckt — die Zeile bleibt, Vorschlag oder Reichweite sind eingeschränkt:**

| # | ADR | Was gedeckt ist, was bleibt |
| --- | --- | --- |
| #23 | ADR 0033 §Instance (`:265-288`); ADR 0013 Entscheidung 3 | Dass 37 exportierte Server `*specserver.Elements` einbetten und das Feld `.Elements` öffentliche API ist, hat der Owner am 2026-12-04 entschieden. Der Vorschlag „unexportierte Felder" kehrt das um und entfällt für diese Hälfte. Es bleibt `DataVersionTracker.Bump()` in der Methodenmenge — für sich nicht neu verifiziert |
| #39 | ADR 0013, Amendment 2026-11-14 (`:255-262`, Owner-Entscheidung 64) | Die deklarierte Feldkarte `MapFields` ist entschieden, und `spec.VerifyFieldMaps` schlägt laut ADR für ein Definitionsfeld ohne Go-Feld fehl. Es bleibt die Form (globale Registry nach `reflect.Type`) und `convertStruct`; ob `VerifyFieldMaps` den Fall „fehlendes Feld bleibt Null" schon fängt, ist unverifiziert |
| #18, #62, #63, #94 | ADR 0026 Prinzip 2 | `Attach…`/`Set…` für echte Spätbindung ist erlaubt. Nicht gedeckt: Config-Feld **und** Setter für denselben Kollaborator |
| #80 | ADR 0032 Konsequenzen (`:167-169`, `:176-181`) | Dass `client/interaction` den Baum des Knotens bedient (`ServerConfig.Dispatch`), ist entschieden; das ADR sagt selbst „two stacks composed … No claim of better". Es bleibt die Form (ein Typ für beide Rollen), und sie gehört in das dort angekündigte Folge-ADR |
| #99 | `by_design.md:9451`, `:9523` (kein ADR) | Dass die Bridge für projizierte Server Events emittiert, ist dort festgehalten. Es bleiben die zwei Server je Cluster |
| #100, #88, #96 | ADR 0013 „What stays"; Migrationsliste | Handgeschriebene Wire-Typen bleiben übergangsweise, der Umzug ist je Cluster ein Folgeschritt. Der Zustand ist also gewollt **vorläufig** — E8 schließt die Liste ab, statt eine Entscheidung zu kippen |
| #113 | ADR 0028 Entscheidung 1 (`:46-55`) | Der Vorschlag der Verifikation (`context.WithTimeoutCause`) ist in `bridge` nicht zulässig: `bridge` ist ein getaktetes Paket (`clock/nowalldeadline_test.go:22`). `clock.WithTimeout` setzt bereits eine Ursache (`clock/context.go:31-51`); der Fix unterscheidet über `context.Cause` |
| #118 | ADR 0027 Konsequenz (`:230-233`) | Ein nicht antwortender Border Router ist „`InterfaceEnabled` false, not a crash" — nicht scheitern ist also gewollt. Nicht gedeckt ist das Schweigen: dieselbe Konsequenz verlangt, dass Fehler die HTTP-Ursache nennen. Vorschlag deshalb: loggen, nicht zurückgeben |
| #107 | ADR 0001 Entscheidung 6 | Der pfadbewusste Reader `func(path, dec, el) (any, error)` rechtfertigt `any` an dieser Stelle; seine Voraussetzung — der Pfad ist bekannt — ist genau das, was #107 für umgestellte Member bricht |
| #121 | ADR 0001 Entscheidung 4 (`:84-91`) | Dass die Bridge `Path.Command` aus dem Go-Typ der Response setzt, ist entschieden; nicht, dass das ein geschlossener Switch sein muss |

### 5.2 ADRs, die die Befunde in Frage stellen

| ADR | Durch | Was daraus folgt |
| --- | --- | --- |
| **0005** (Bridge-Zerlegung vertagt) | #61; dazu aus Pass 2 der CASE-Record als Zustandsmaschine (low, unverifiziert) | Die Prämissen sind überholt: 46 Felder damals, ~116 heute; „matter.js not checked out" gilt nicht mehr. E4 |
| **0013**, `definitionOnly` für AccessControl/OpCreds/GroupKeyManagement | #136 | Der Hand-Reader neben der generierten Form erzeugt zwei Request-Typen mit verschiedener Null-Semantik. E8 |
| **0014** und **0017** (optionale Contract-Capabilities; der Default-Server implementiert jede) | #130 | Das Muster „eine Capability mehr per Type-Assertion" ist dort zweimal entschieden worden und steht heute bei ~21. E11 kehrt es um und ist damit eine Neuöffnung beider ADRs |
| **0018** Entscheidung 5 (die Fassade gibt Bridge und Root-Cluster-Satz heraus) | #108 | Die Existenz von `Root()` ist entschieden; dass der Ausgang ersetzende Setter trägt, macht aus dem Notausgang einen zweiten Weg an der Fassade vorbei. E12 |
| **0018** Konsequenz („renamed device type becomes an alias with a deprecation"), **0025** Prinzipien 4 und 9 (Wortlaut „deprecation window") | Owner-Regel vom 2026-12-04 | Text überholt, keine Sachfrage. Kleine Entscheidung K8 |
| **0026** Prinzip 11 (Guards) | #14, #16 (Prinzip 5); #112 (6); #119 (8); `slog.Default()` in `bridge/reply.go` und `ScenesState` (9, aus #115) | Alle Verstöße liegen in Prinzipien ohne Guard (2, 5, 6, 8, 9). Das ADR ist nicht falsch, aber ohne Guard nicht durchgesetzt. K9 |
| **0032** (zwei Stacks, eine Session-Schicht als Richtung) | #132, #122, #80, #77 | Die doppelten StatusReport-Codecs und Handshake-Formen sind die Kosten der dort gewählten Shape 1. Das angekündigte Folge-ADR steht aus. E18 |
| **0016** („No automatic Binding") | `endpoint/binding_mount.go` (unverifiziert — aus einer abgeschnittenen Verifikationsnotiz) | Vor einer Aussage nachlesen |
| **0006** (nennt `buildInitialReport`, `streamInitialReportChunks`, `TouchLastReport`) | low-Funde aus Pass 2: nur noch Test-Aufrufer (unverifiziert) | Vor einer Aussage nachlesen |
| **0032** Wortlaut („`ConnectPeer` and `ConnectOtaProvider` are deprecated") | grep: in `bridge/*.go` nicht mehr deklariert | Text überholt, folgenlos |

### 5.3 Die Owner-Entscheidungen gegen die ADRs

Kehrt ein ADR oder eine festgehaltene Entscheidung um: **E4** (ADR 0005), **E8**
(Owner-Entscheidung 168; ADR 0013 `definitionOnly`), **E11** (ADR 0014, 0017),
**E12** (ADR 0018 Entscheidung 5), **E7** (`by_design.md:4387-4391`), **K5**
(Entscheidung 569), **K6** (W2-api-09). **E6** steht in Spannung zu Entscheidung 701:
dort hat der Owner für eine nicht kodierbare *Event*-Payload „verwerfen und loggen"
gewählt; E6 empfiehlt für einen nicht kodierbaren *Attributwert* den Fehler. Beide
Regeln können nebeneinander stehen (ein Event hat keinen Antwortpfad, ein Read schon),
aber die Begründung gehört dann in beide Einträge.

Bleibt innerhalb der ADRs: E1 (schärft ADR 0025 Prinzip 3), E2 (ADR 0026 Prinzip 2
bleibt), E3 (setzt ADR 0026 Prinzip 5 durch, nimmt `ClusterQuiescer` aus ADR 0014 in
sich auf; Timeouts über die Uhr, ADR 0028), E9 (ADR 0025 Prinzip 2), E10 (ändert die in
ADR 0032 `:158-169` aufgezählten `ctx`-Fakten, nicht dessen Entscheidung), E14 (ADR
0026 Prinzip 7; das Muster „Schlüssel im Store" aus ADR 0029), E17 (ADR 0016: eine
Materialisierung je Assemblierung), E19 (ADR 0019/0021: der Host wendet das Image über
einen Port an; ein Default-Applier ist dort nicht entschieden). Zu E5 (retired
extension IDs) steht in Entscheidung und Konsequenzen von ADR 0030 nichts; zu E13, E15,
E16 fand sich kein ADR.

### 5.4 Pass 3 gegen die ADRs

Jede der 34 neuen Zeilen und jede der 14 erweiterten ist gegen die ADRs gehalten; dafür
erneut gelesen: ADR 0008 `:126-138`, 0013 `:166-175`, 0017 `:70-80`, 0019 `:66-78`,
0020 `:54-60` und `:102-112`, 0025 Prinzip 8, 0026 Prinzipien 4, 5, 7, 8, 12, 0027
`:222-236`, 0028 `:58-80`, 0031 `:56-70`, 0032 `:150-185`. **Kein Befund aus Pass 3 ist
durch ein ADR vollständig gerechtfertigt; keiner entfällt.** Welche Entscheidungen die
sieben in Pass 3 widerlegten Befunde gedeckt haben, ist nicht geliefert.

Teilweise gedeckt — die Zeile bleibt, Vorschlag oder Reichweite sind eingeschränkt:

| # | ADR | Was gedeckt ist, was bleibt |
| --- | --- | --- |
| #145 | ADR 0020 Entscheidung 5 (`:107-109`) | „the CSA test PAAs as the default for the harness" — der Test-Default ist für den Harness entschieden. Nicht gedeckt: dass er der Nullwert eines öffentlichen Typs ist und dass ein unbekannter Modus die Prüfung abschaltet. K10 schärft die Entscheidung, statt sie zu kippen |
| #155 | ADR 0028 Entscheidung 3 (`:63-71`) | Der Site „logs what it abandons and moves on" — dass `Run` die fn-Goroutine verlässt, ist gewollt. Der Vorschlag „auf `finished` warten" entfällt; es bleibt der geteilte Zustand der Helfer |
| #157 | ADR 0027 Konsequenz (`:230-233`) | Ein nicht antwortender Border Router ist „`InterfaceEnabled` false, not a crash"; dieselbe Konsequenz verlangt Fehler mit HTTP-Ursache. Einen abgebrochenen `ctx` als Erfolg und einen Config-Wert als Messung deckt sie nicht (wie #118) |
| #170 | ADR 0017 (`:74-77`) | „The measurement materializers' pattern … stays for the sensor family." Das Muster ist entschieden; nicht, dass der Materializer mehr kann als der öffentliche Konstruktor |
| #172 | ADR 0008 (`:133-135`); ADR 0020 (`:57`); ADR 0032 (`:150-154`) | Der Port `AttachOperationalResolver` ist entschieden, und `bridge` bleibt ohne `client/`-Import. Zwei Implementierungen hinter dem Port sind Kosten der zwei Stacks, keine Entscheidung; der Vorschlag hält beide Regeln ein |
| #175 | ADR 0026 Prinzip 7 (`:139-142`) | Der Snapshot-Fetch ist dort als Rest benannt, der hinter einen Seam zieht — für den Dateizugriff. Dass seine Helfer öffentliche API sind, steht dort nicht |

ADRs, die Pass 3 stützt oder in Frage stellt:

| ADR | Durch | Was daraus folgt |
| --- | --- | --- |
| **0026** Prinzip 5 (jede Goroutine hat einen Besitzer, `:112-116`) | #153, #154, #155 (neben #14, #16 aus Pass 1) | Drei weitere Verstöße in einem Prinzip ohne Guard. K9 |
| **0026** Prinzip 12 (rollenneutrale Pakete, `:172-179`) | #172, #173 | Das Prinzip verlangt, was die Vorschläge tun: ein Resolver, ein `SessionIntervals` unterhalb der Rollen |
| **0026** Prinzip 3 und **0013** Konsequenz (`:173-175`: „A transcription defect has nowhere to live in a generated element") | #176, #100 | Handgeschriebene Grenzen und Tags neben der Definition sind genau der Ort, den das ADR ausschließen wollte. E8 |
| **0025** Prinzip 8 (`:82-87`: eine Regel, „the same for every callback") und Prinzip 10 (derselbe Maßstab innen) | #166, #167, #168 | Die Regel gilt an der Fassade (`listeners[T]`), nicht darunter. E20 |
| **0019** Konsequenz (`:71-73`: „a transport-neutral connection abstraction in `bridge/`") | #159 | Auf der Geräteseite angekündigt; der Client-Stack benennt den Träger weiter über einen `*net.UDPAddr`. E18 |
| **0032** (zwei Stacks) | #159, #172, #173, #174 | Vier weitere Posten derselben Rechnung wie #132 und #122. E18 |
| **0014**, **0017** (optionale Capabilities) | #160, #164, #171 | Dasselbe Muster außerhalb von `contract`; E21 ist die Regel dazu, E11 ihr größter Einzelfall |

Die neuen Entscheidungen gegen die ADRs: **E20** bleibt innerhalb von ADR 0025
(Prinzipien 8 und 10) und setzt es unterhalb der Fassade durch. **E21** hat kein ADR,
das die Regel festlegt; sie berührt ADR 0014 und 0017 nur über E11. **K10** schärft
ADR 0020 Entscheidung 5.

## 6. Zuordnung zu Wellen

Der Zuschnitt der typed-ID-Welle lag auch diesem Urteil nicht als Dokument vor (unter
`notes/` und `docs/` nennt nur diese Datei sie). Die Zuordnung folgt deshalb einem
Kriterium, nicht einem Plan: **in die Welle gehört, was dieselben Signaturen ein
zweites Mal brechen würde.** Stimmt der tatsächliche Zuschnitt nicht damit überein,
verschiebt sich die Grenze, nicht das Kriterium.

**Welle A — in die typed-ID-Welle (API-Brüche an denselben Signaturen).**
Pass 1: #28, #31, #33 (mit `schema`, jetzt auch Event-Priorität), #38, #40, #41 (jetzt
mit `contract.WiFiDriver`), #42, #46, #47, #48, #104, #29/#106, #34, #36, #88/#90, #43
und #45, soweit Generator-Ausgabe.
Pass 2: #122 (Handshake-Antwort), #123 (ProductAppearance), #125 (Konformitäts-Enums),
#127 (Surface-Diff — mit `go-fabric-ui` in derselben Welle), #136 (KeySetWrite nur
generiert); #121 bricht nichts, ist aber dieselbe Generator-Arbeit.
Pass 3: #161 (Kamera-Eigentum), #162 (`operational.Entry`), #163 (`ExchangeKey`), #176
und der Typ-Teil von #100 (Grenzen und Mode-Tags aus der Definition).
Der Generator (`script/clustergen`) bleibt die Engstelle: #41, #46, #47, #102, #103,
#121, #176 sind Template-Änderungen — und er ist in keinem Pass gelesen.

**Welle B — „eine Form je Operation" (API-Brüche ohne Typbezug, getrennt).**
Löschen ohne Migration, weil ohne Aufrufer: #56, #57, #58, #65, #69, #74, #75, #76 (mit
den toten Privacy-Namen aus Pass 3), #79, #141; aus Pass 3 #175 (in ein internes
Paket). Doppelformen zusammenlegen: #60, #62, #63, #66, #70, #73, #78 (mit
`camera.Signal`), #81, #82, #85, #86, #89, #92–#100, #126, #137, #139, #140, #143; aus
Pass 3 #173, #174. Die vier Konsumenten wandern mit; die Konsumenten-Greps
sind vor der Welle vollständig zu wiederholen (`go-fabric-server` nutzt
`Subscriptions()`, `bridgeapi/api.go:171-174`, und `camera.Signal`) — für Pass 3
liegen keine vor.

**Welle C — ctx und Fehler auf den Ports (API-Brüche, eine Regel).**
#1 (Record-Mutatoren; aus Pass 3 `Peer.Delete`), #2, #6 (aus Pass 3
`CertificateStore.AddCertificate`), #7, #9, #15, #20, #21 (aus Pass 3 ColorControl),
#24, #120; aus Pass 3 #144 (`InvokeBatch`-Ergebnis), #150 (Switch-Gesten), #151
(`Close`/`Release` der Kamera), #152 (`ErrClosed`). Hängt an E7.

**Welle D — Robustheit, nicht brechend, sofort und unabhängig.**
Pass 1: #3, #5 (die Form dahinter: K10), #10, #12, #16; aus #1 der Save-Fehler in
`Commission`.
Pass 2: #107, #109, #110, #112, #113, #115, #116, #117, #118, #119, #124, #138.
Pass 3: #146, #147, #148, #149, #153, #154, #155, #156, #157, #158, #177; aus #1 die
Settings-Mutatoren (kein Signaturbruch, aber der dokumentierte Vertrag „Fehler heißt
nicht geändert" gilt dann auch für Speicherfehler — CHANGELOG `### Changed`).
Je ein kleiner PR mit Test. Mit Fable-Lektüre vor dem Merge: #3, #12, #107 (Wire-Pfad),
#112, #138 (ACL-Urteil), aus Pass 3 #146 (die Verifikation hat die Folge anders
beschrieben als der Reviewer), #156 und #177 (ein Zitat). #109 und #110 ändern einen
Vertrag ohne Signaturbruch und brauchen eine CHANGELOG-Zeile unter `### Changed` (E3).

**Welle E — Struktur, nicht brechend, nach A–C.**
#61, #67, #72, #84, #101 (mit dem Options-Struct aus Pass 3). Bewusst zuletzt.

**Mit den Seam-Entscheidungen zusammen, nicht getrennt.**
#55 (mit `node`), #59, #68, #77, #94, #131, #134, #142: dieselbe Klasse wie die 21
(b)-Zeilen des Seam-Urteils (eine private Tür, die der Embedder nicht öffnen kann) bzw.
dessen Klasse c (#142); sie gehören in dessen Migrationsschritte 3–5. Aus Pass 3
dieselbe Klasse ohne Seam-Variable: #165, #169, #170 (das Modul erreicht, was der
öffentliche Konstruktor oder Port nicht hergibt) und #166 (Ein-Slot-Hooks — das
Seam-Urteil nennt „observer hooks instead of two slots" als die bessere Form,
`seams-verdict.md:152`). #135, #162 und #166 gehören ausdrücklich **nicht** als neue
Seams dorthin (siehe die Zeilen).

**Hängen an einer Owner-Entscheidung (Abschnitt 7).**
#4, #8, #11/#26, #13, #14, #19, #25, #30, #32, #49–#54, #64, #80, #83, #87, #91; aus
Pass 2 #108, #111, #114, #128, #129, #130, #132, #133, #135; aus Pass 3 #145 und #5
(K10), #159, #172 (E18), #160, #164, #171 (E21), #165 (E14), #166, #167, #168 (E20).

## 7. Offene Entscheidungen für den Owner

E1–E14 und die fünf kleinen Entscheidungen der ersten Fassung sind mit den neuen
zusammengeführt und neu nummeriert; die alte Nummer steht in Klammern. Pass 3 lässt
E1–E19 und K1–K9 stehen, erweitert neun davon (jeweils als „Pass 3:" vermerkt) und
fügt drei hinzu: **E20, E21 und K10**. Die Empfehlung
steht zuerst und ist die nach meinem Urteil beste Architektur; wo sie eine
festgehaltene Entscheidung umkehrt, steht das dabei. Der Koordinator stellt sie als
Wizard, einen Schritt je Entscheidung.

**E1 (alt E1) — ADR 0025 Prinzip 3: wo ist ein Alias die Fassade, wo ein Altname?**
- **(Empfehlung) Prinzip schärfen:** Aliase nur in `node` und `controller` und dort
  vollständig; jeder Alias außerhalb (#70, #78, #90, `diag.Event`,
  `fabrictest/surface.go`) fällt. Beste Architektur: ein Name je Typ je Schicht, und
  die Regel wird prüfbar (`archcheck`). Pass 3: `camera.Signal` (#78) fällt darunter;
  `SessionIntervals` (#173) wird ein Typ unterhalb der Rollen, den beide Fassaden
  aliasieren — die erlaubte Richtung der Regel.
- Aliase ganz abschaffen: ~70 Konvertierungen ohne Gewinn für den Host.
- Status quo: unentscheidbar, was ein Altname ist.

**E2 (alt E2, erweitert) — Bridge-Verdrahtung: prüft `Start` die Pflicht-Ports, und
verdrahtet sich die Bridge selbst? (#55, #59, #111)**
- **(Empfehlung) `Attach…/Set…` bleiben (ADR 0026 Prinzip 2); `Start` scheitert an
  einem fehlenden Pflicht-Port; `AttachSessionRegistry` hängt `SessionClosed` selbst
  ein; die Session-Capabilities werden exportiert.** Beste Architektur: der Zyklus
  bleibt lösbar, aus „antwortet falsch" und „räumt nicht auf" wird „startet nicht".
  Braucht einen Close-Hook mit mehreren Beobachtern am Session-Manager.
- Deps-Struct in `New`: stärker typisiert, kehrt aber Prinzip 2 um.
- Status quo: 22 dokumentierte stille Fehlermodi plus die Aufräumpflicht des Hosts.

**E3 (alt E13, erweitert) — Lebenszyklus-Vertrag: sagen `Start` und `Stop`, was nicht
gelang, und haben Server mit Hintergrundarbeit eine Form? (#14, #109, #110; Pass 3:
#151, #153, #154, #156)**
- **(Empfehlung) Ein Contract-Interface `Start(ctx) error` / `Close(ctx) error`, über
  das der Knoten iteriert (`MatterQuiesce` geht darin auf); `Bridge.Stop` und
  `Node.Start` geben unvollständige Arbeit als Fehler zurück, und der Knoten schließt
  den Store nach einem unvollständigen Stop nicht still.** Beste Architektur: ADR 0026
  Prinzip 5 wird durchgesetzt statt je Server dokumentiert, und der Host erfährt den
  Zustand, den er heute nur im Log findet. Pass 3: dieselbe Klasse außerhalb des
  Kerns — `Close`, das `nil` meldet (#151), nicht wartet (#154) oder unbegrenzt wartet
  (#153), und eine Schleife, die still endet (#156). Die Regel gilt damit für jeden
  Typ mit `Close`, nicht nur für Cluster-Server: `Close(ctx) error`, wartet auf die
  eigene Arbeit, meldet, was offen blieb.
- Nur die Fehler-Rückgaben (nicht brechend), Lifecycle-Interface später.
- `MatterQuiesce(ctx)` ergänzen, wo es fehlt; `nil` bleibt.

**E4 (alt E3) — ADR 0005 neu öffnen (Bridge-Zerlegung)? (#61)**
- **(Empfehlung) Ja, als Welle E:** Secure-Channel-Router, Subscription-Reporter,
  Commissioning-Gate, Routentabelle als Komponenten mit eigenem Lock; nicht brechend.
  Die Prämissen des ADRs sind beide überholt.
- Vertagt lassen, neuen Stand im ADR festhalten.

**E5 (alt E4) — Gilt die Regel „retired extension IDs" nach dem 2026-12-04 weiter?**
- **(Empfehlung) Nein:** `RetiredExtensions`/`ExtensionRetired` und
  `README.md:203-212` fallen, `device/doc.go:39-41` wird korrigiert. Die Regel hängt an
  einem ausgesetzten Fenster; ADR 0030 trägt sie nicht.
- Ja, als eigene Regel für Konfigurationswerte, neu begründet.

**E6 (alt E5) — Unbekannter Werttyp: null oder Fehler? (#11, #26)**
- **(Empfehlung) Fehlerstatus:** `im.AttributeValueWriter` bekommt eine
  Fehler-Rückgabe; Attributwerte müssen `Encodable` sein oder über die generierte
  Definition gehen. Beste Architektur: ein falscher Typ scheitert sichtbar; Pass 2
  zeigt, dass der null-Fallback schon Umgehungen in drei Servern erzeugt hat.
  **Vorbehalte:** was matter.js für einen nicht kodierbaren Wert antwortet, ist nicht
  gelesen (Referenzfrage für Fable); und die Abgrenzung zu Entscheidung 701 (Events:
  verwerfen) gehört dazugeschrieben.
- null mit Warn-Log behalten und als `by_design`-Eintrag festhalten.

**E7 (alt E6) — `ctx` auf allen Ports, als eine Welle? (Welle C, #116, #120; Pass 3:
die Erweiterungen von #1 und #6, #144, #150)**
- **(Empfehlung) Ja, ctx-first überall,** einschließlich `PAAStore`/`Revocations` und
  `device.New(ctx, …)`. Kehrt die Klausel in `by_design.md:4387-4391` um, deren
  Begründung (API-Stabilität vor dem Freeze) seit dem 2026-12-04 nicht mehr trägt.
  Pass 3: dieselbe Welle trägt die Fehlerhälfte der Regel — ein Mutator, dessen
  Persistenz scheitert, gibt den Fehler zurück, und ein Nullwert heißt nie Erfolg;
  das sind dieselben Signaturen.
- Fallweise: der dritte und vierte Bruch derselben Interfaces.

**E8 (alt E7, erweitert) — Eine Heimat für das generierte Vokabular? (#88, #96, #100,
#121, #123, #136; Pass 3: #176)**
- **(Empfehlung) Die generierten Definitionspakete sind die einzige Quelle;**
  `cluster/wire` schrumpft auf Codecs ohne generiertes Gegenstück, Kommandos nehmen nur
  den generierten Request, jede Response trägt ihre ID selbst (`ResponsePayload`).
  Kehrt Owner-Entscheidung 168 um, schließt ADR 0013s Migrationsliste ab und passt zu
  ADR 0033 (Vokabular in `cluster/spec`, ein Paket je Cluster). Pass 3: das gilt auch
  für Grenzen und Mode-Tags (#176, #100) — ADR 0013 nennt genau das als Gewinn der
  generierten Definition (`:173-175`).
- Server-Paket besitzt das Vokabular: ein Import für den Host, Zweitnamen bleiben Handpflege.
- Status quo.

**E9 (alt E8, erweitert) — Eine Host-Setter-, eine Konstruktor- und eine Config-Form?
(#18, #22, #43, #92, #95, #98, #126, #137)**
- **(Empfehlung) Generiertes typisiertes `Patch` als Host-API, `map[uint32]any` nur
  intern; ein Konstruktor `New(Config) (*T, error)`; sich ausschließende Alternativen
  als versiegelte Varianten; Setter nur für dokumentierte Spätbindung.** ADR 0025
  Prinzip 2 wörtlich.
- Typisierte `SetX` je Attribut: lesbar, nicht atomar über mehrere Attribute.

**E10 (alt E9, erweitert) — Dispatcher und Request-Deskriptor? (#32, #68, #114, #140)**
- **(Empfehlung) Ein typisierter Subject-Deskriptor (Fabric, Auth-Mode einschließlich
  Gruppe, Session-Fakten, Qualitäten) als expliziter Parameter von
  `HandleRead/Write/Invoke` und von `ACLChecker`; Pflicht-Capabilities im
  `Dispatcher`-Interface.** Beste Architektur für eine öffentliche IM-Schicht: ein
  dritter Aufrufer kann kein Gate vergessen. Größter Einzelbruch in `im`; ändert die in
  ADR 0032 aufgezählten `ctx`-Fakten.
- Stempel behalten, „ungestempelt" auf fail-closed drehen: kleiner, lässt die Form stehen.

**E11 (neu in Pass 2) — Der Vertrag `contract.ClusterServer`: eine Write-Methode, eine
Beschreibung? (#130)**
- **(Empfehlung) Ein `MatterWrite`, das `changed` zurückgibt, und ein `Describe()`,
  das die heute ~21 per Assertion erfragten Eigenschaften als Wert liefert;
  Verhaltens-Capabilities bleiben wenige, benannte Interfaces.** Beste Architektur:
  `contract` ist das Produkt für den unbekannten Embedder, und dessen Server liegt
  außerhalb von `cluster/` — also außerhalb des einzigen Guards. Kehrt das Muster aus
  ADR 0014 und 0017 um; größter Bruch der ganzen Liste, deshalb mit Welle A zusammen
  zu planen, nicht danach.
- Den Guard exportieren (`endpointtest`), Form lassen: schützt nur, wer ihn aufruft.
- Status quo.

**E12 (neu in Pass 2) — Der Notausgang der Fassade: was geben `Node.Root()` und `Node.Bridge()`
heraus? (#108, #134, #135, #64)**
- **(Empfehlung) ADR 0018 Entscheidung 5 schärfen: `Root()` liefert eine Sicht ohne
  ersetzende Setter; was die Fassade verdrahtet (Fail-Safe-Rollback, lokale ACL-Zeilen),
  ist ein nicht ersetzbarer Slot; die Fail-Safe-Kopplung wird eine typisierte Rolle
  (`FailSafeContext`), kein Bündel exportierter Operationen und kein neuer Seam.**
  Beste Architektur: der Ausgang bleibt, aber er ist kein zweiter Weg an den
  Invarianten der Fassade vorbei. Kein Konsument ersetzt heute einen dieser Hooks.
- Hooks additiv machen (mehrere Beobachter), Setter lassen.
- Status quo, als bewusste Vertrauensannahme dokumentiert.

**E13 (alt E10) — DAC- und Signierschlüssel als `crypto.Signer`? (#54)**
- **(Empfehlung) Ja, als einzige Form** in `sigma.Identity`, `attestation.Chain`,
  `OpcredsConfig`. Ein Secure Element ist für reale Geräte der erwartbare Weg (Ziel 2).
  Pass 3: nach vollständiger Lektüre von `secure/` bestätigt, und die Controller-Seite
  hat die Form schon (BD-Controller-KeysBehindSigner, `by_design.md:4459-4474`) — die
  Entscheidung stellt nur die Symmetrie her.
- Erst, wenn ein Host es braucht.

**E14 (alt E11, geschärft) — Wer persistiert Modul-Clusterzustand und versiegelt
Host-Secrets? (#50, #51, #52; Pass 3: #165)**
- **(Empfehlung) Das Modul:** nicht-flüchtige Attribute der Modul-Server über den
  Store-Port; Geheimhaltung als Eigenschaft eines Settings-Eintrags statt einer festen
  Key-Liste im Store; Trigger-Codes je Cluster-Server. Der richtige Schnitt: was nur
  das Modul korrekt kann, verlangt es nicht vom Host — und der Store hört auf, seine
  Konsumenten zu kennen. Kein generischer Store (in Pass 2 widerlegt). Pass 3: dieselbe
  Regel für den Client-Store des Controllers (#165) — dort kennt umgekehrt nur die
  Modul-Implementierung die geheimen Schlüssel. Eine Regel für beide Ports: das
  Geheimnis ist am Wert markiert, nicht in einer Liste neben dem Port.
- Host-seitig lassen, generiertes `Persisted`-Subset anbieten.

**E15 (alt E12) — `Provider.Send` (JSON-Route der Kamera, #53)?**
- **(Empfehlung) Aus dem Modul nach `go-fabric-server`;** im Modul bleiben typisierte
  Methoden. Wire-Wissen eines Hosts gehört nicht in die Bibliothek. Pass 3 (low,
  unverifiziert): dasselbe Vokabular — Fehlercodes 7/8 und 102–106, snake_case-Keys,
  das Owner-Modell des WebSocket-Servers — liegt breiter in `controller/camera` und
  auch in `controller/client`; der Umzug ist vor der Entscheidung zu vermessen.
- Behalten und als `by_design`-Eintrag begründen.

**E16 (alt E14) — Kamera-Hooks und `softwareupdate`-Fläche im Controller? (#83, #85, #86)**
- **(Empfehlung) Der Controller besitzt den Hook-Punkt** (additiv, mit Unsubscribe);
  `softwareupdate.New` wird controller-intern mit schmaler Host-Fassade. Die Form des
  Hooks ist die von E20.
- Config-Mutation behalten, die Prüfung verschärfen.

**E17 (neu in Pass 2) — Das Bridged Device: ein Server, ein Schlüssel, einmal materialisiert?
(#49, #60, #128, #133, #138)**
- **(Empfehlung) Ein langlebiger BridgedDeviceBasicInformation-Server je Gerät mit
  eigenem Zustand; die Fläche wird einmal je (Request, Endpoint) materialisiert;
  `endpoint.Spec` trägt einen opaken Gruppierungsschlüssel statt
  `DeviceAddress`/`ChannelAddress`, und nichts davon erreicht den Draht.** Beste
  Architektur: das ist „rich model, dumb bridge" an der einen Stelle, an der das Modell
  heute Host-Form hat, und das ACL-Urteil fällt an der Instanz, die antwortet. Ändert
  `Spec` (ADR 0018 Entscheidung 4) und berührt die `by_design`-Einträge, die „je
  Dispatch neu gebaut" als Tatsache nennen (`by_design.md:9451`).
- Nur #138 (nicht brechend) und der ProductName-Fallback; `Spec` bleibt.
- Status quo.

**E18 (neu in Pass 2, erweitert) — Ein StatusReport-, ein Handshake- und ein
Träger-Typ jetzt, oder mit der einen Session-Schicht? (#122, #132, #131; Pass 3: #159,
#172, #173, #174)**
- **(Empfehlung) Jetzt, als Vorgriff auf das in ADR 0032 angekündigte Folge-ADR:** ein
  typisierter StatusReport in `transport/mrp` für beide Stacks, eine `HandshakeReply`,
  Commissioning-Ereignisse auf Contract-Ebene statt Assertions auf `core`-Typen. Beste
  Architektur: der gemeinsame Typ ist die Voraussetzung der einen Session-Schicht und
  kostet allein wenig; warten heißt, dieselben Signaturen zweimal zu brechen. Pass 3
  legt vier Posten dazu, die dieselbe Vorarbeit sind: ein typisierter Träger je
  Session statt eines `*net.UDPAddr` (#159; ADR 0019 nennt die transportneutrale
  Abstraktion als Ziel), ein Resolver hinter dem bestehenden Port (#172), ein
  `SessionIntervals` (#173), ein prüfender Header-Encoder (#174).
- Erst mit dem Folge-ADR.

**E19 (neu in Pass 2) — OTA: ist der Applier Pflicht, und wohin gehören die Harness-Schalter?
(#129, #142)**
- **(Empfehlung) `OTAConfig.Applier` ist Pflicht; der Beispiel-Applier und der
  Harness-Applier ziehen nach `examples/`; die Schalter verlassen die öffentliche
  `Config`.** Beste Architektur: ein Default, der nie installiert, ist für den
  unbekannten Embedder ein stiller Fehler, und ADR 0019/0021 legen die Anwendung
  ohnehin zum Host.
- Default behalten, aber `Start` warnt.

**E20 (neu in Pass 3) — Eine Beobachtungsform im ganzen Modul? (#166, #167, #168;
berührt #85, #111, E12, E16)**
- **(Empfehlung) Additive Abos `On…(fn) (stop func())` nach dem Muster `listeners[T]`
  der Fassade — eine Zustellreihenfolge, eine Panic-Policy, inline mit
  `…Async`-Variante — auch in `client/peer`, `controller/client`, `exchange.Session`
  und `softwareupdate`; Hook-Structs und Ein-Slot-Setter für Ereignisse fallen.** Beste
  Architektur: ein zweiter Beobachter — der Host neben dem Modul — ist für einen
  Embedder der Normalfall, und heute ersetzt er an drei Stellen still den Beobachter
  des Moduls. Die Form ist schon entschieden (ADR 0025 Prinzip 8) und gebaut
  (`node/listeners.go:22-96`); sie gilt nur nicht unterhalb der Fassade, obwohl
  Prinzip 10 denselben Maßstab innen verlangt.
- Ein Hook-Struct bei der Konstruktion als einzige Form: einfacher, aber ein Abonnent
  je Ereignis — und den belegt das Modul selbst.
- Status quo je Paket.

**E21 (neu in Pass 3) — Optionale Fähigkeit eines öffentlichen Ports: Type-Assertion
oder Vertrag? (#160, #164, #171; verallgemeinert E10, E11, #27, #55, #94)**
- **(Empfehlung) Eine Regel: eine Fähigkeit, deren Fehlen das Verhalten still ändert,
  gehört ins Interface, mit einer einbettbaren Basis-Implementierung; per Assertion
  bleibt nur, was bei Fehlen sichtbar scheitert.** Konkret: `Monotonic()` in
  `clock.Clock`, ein `PeerVerifier.Verify` mit `PeerIdentity` als Ergebnis, die
  Broadcast-Ereignisse in `mdns.Advertiser`. Beste Architektur: der unbekannte Embedder
  umhüllt Ports — für Logging, Metriken, Tests —, und genau die Hülle verliert heute
  die Fähigkeit, ohne dass Compiler oder Fehler es sagen; im eigenen Baum ist das
  schon geschehen (`device/queue.go:47-79`). E10 und E11 sind dieselbe Regel an ihren
  zwei größten Stellen, und sie ist als Guard prüfbar (K9).
- Assertions lassen, aber jede fail-closed machen und als exportiertes
  Capability-Interface benennen: kleinerer Bruch, die Hülle verliert weiter.
- Status quo.

**Kleinere Entscheidungen, je ein Wizard-Schritt** (Empfehlung zuerst):

- **K1 (#4)** `TimeSource` am `Verifier`: entfernen — oder die versprochene Prüfung bauen.
- **K2 (#30)** `MeasurementClass`: der Host vergibt die ID — oder Persistenzverbot.
- **K3 (#8)** Die Fail-Safe-Probe wird Pflichtfeld der AdministratorCommissioning-Config — oder fail-open bleibt dokumentiert.
- **K4 (#25)** `bootid` als Option je Knoten — oder Prozess-Global bleibt.
- **K5 (#13)** Schlüsselerzeugung des Locks auf den `AuthStore`-Port (kehrt Entscheidung 569 um) — oder Map behalten.
- **K6** PartsList-Override-Seam entfernen (öffnet W2-api-09, `CHANGELOG.md:1307`; in Pass 2 nur low, unverifiziert) — oder behalten.
- **K7 (#117)** `FailSafeMaxSeconds` unter der Untergrenze: ablehnen — oder anheben und loggen. Der Paritätsteil ist eine Referenzfrage für Fable.
- **K8** ADR-Texte nachziehen: Amendment-Notiz an ADR 0018 (Konsequenz), 0025 (Prinzipien 4, 9), 0032 (`ConnectPeer`), nach Prüfung 0006 und 0016 — oder als Historie stehen lassen.
- **K9** Guards für ADR 0026 Prinzipien 5, 6, 8, 9 (dort liegen alle Verstöße; Pass 3: drei weitere in Prinzip 5 — #153, #154, #155 —, und die Regel aus E21 wäre ein weiterer Guard) — oder weiter per Review.
- **K10 (neu in Pass 3; #5, #145)** `TrustMode`: der Nullwert ist ungültig, ein unbekannter Modus ist ein Fehler, `None` gilt nur, wenn die Config es ausdrücklich nennt, und der Harness setzt `Development` selbst (schärft ADR 0020 Entscheidung 5) — oder der Nullwert bleibt `Development` und nur der Durchfall wird fail-closed. Die erste Form ist die bessere: ein vergessenes Feld darf nie den Test-Wurzeln vertrauen.

## 8. Owner-Entscheidungen (2026-12-05)

Alle Empfehlungen angenommen, per Wizard: E1–E21 jeweils die erste (empfohlene)
Option, K1–K10 vollständig. Dazu aus derselben Sitzung: typisierte Matter-IDs in einer
Welle, die vier umstrittenen Seam-Gruppen öffentlich und typisiert
(`notes/review/seams-verdict.md`). Vorbehalte, die vor der Umsetzung eine Fable-Referenzlesung
brauchen: E6 (matter.js-Antwort auf einen nicht kodierbaren Wert), K7 (Parität der
FailSafeMaxSeconds-Untergrenze).
