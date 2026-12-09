# Fable-Read PR D, Welle 3 (D7 + D8) gegen die Referenz

Fable, 2026-12-09. go-fabric `2426116f3` (`wave/2026-12-08-pr-d`), Diff `fcccd648a..2426116f3`; matter.js
`db91886cbe`, connectedhomeip `6170af8461b` (beide per `git rev-parse` geprüft). Grundlage
`notes/review/fact-pr-d-w3-d8.md`. Gelesen sind nur die zitierten Zeilen; **[U]** = nicht gelesen. Tests der Welle
wurden nicht gelesen und nicht ausgeführt.

## Befunde

Kein Befund **high**.

### medium

- **M1 — Register *Ahead of matter.js* fehlt für die Trigger-Anmeldung.** Die Welle ändert unter `notes/` nichts
  (`git diff --stat fcccd648a..2426116f3 -- notes` leer). matter.js hat nur den einen Hook
  (`GeneralDiagnosticsServer.ts:231-233`), die Liste ist chips (`TestEventTriggerDelegate.h:75-95`); dazu handelt
  `boolcfg.Server` selbst (`cluster/boolcfg/test_event_triggers.go:35-45`) nach chips **Beispiel-App**
  (`examples/all-clusters-app/all-clusters-common/src/boolcfg-stub.cpp:27-49`), nicht nach chips Cluster-Server (der
  hat nur die Hülle, `BooleanStateConfigurationTestEventTriggerHandler.cpp:24-32`). Fix: Register-Zeile aus der
  Faktnotiz §„Register-Zeile" eintragen, mit der Beispiel-App als Quelle des BoolCfg-Verhaltens.
- **M2 — `notes/parity/by_design.md:9229-9232` ist seit D8 falsch** („N quality and write access", „not every writable
  attribute"): `node/nonvolatile.go:286-296` nimmt jedes N-Attribut, schreibbar oder nicht. Fix: den Satz auf „N
  quality, writable or not" stellen; schreibbare Attribute ohne N und fabric-scoped bleiben als Divergenz stehen
  (`RootSupervisor.ts:167-169`).
- **M3 — Divergenz „Konfiguration schlägt gespeicherten Wert" ist nirgends verzeichnet** (Frage 3a, unten). Fix: ein
  `by_design`-Absatz für die zweite Gruppe von `keptElsewhere` (`node/nonvolatile.go:85-89`).

### low

- **L1 — Endpoint-Bits.** `node/test_event_triggers.go:84-104` bietet einen Trigger mit Endpoint-Bits ≠ 0 nur den
  Servern dieses Endpoints an. Das trägt **keine** Referenz auf der Verteilerseite: jeder gelesene chip-Handler löscht
  die Bits zuerst und sieht den Endpoint nicht mehr (22 Treffer `clearEndpointInEventTrigger`, u. a.
  `BooleanStateConfigurationTestEventTriggerHandler.cpp:26`, `ICDManager.cpp:987`,
  `ClosureControlEndpoint.cpp:103`); chips All-Clusters-App handelt fest auf Endpoint 1 (`boolcfg-stub.cpp:35`, `:40`);
  matter.js' Testknoten besucht die Endpoints der Reihe nach ohne Bit-Auswertung
  (`support/chip-testing/src/cluster/TestGeneralDiagnosticsServer.ts:25-36`). Gesetzt werden die Bits nur vom
  Python-Harness (`matter_testing.py:3165-3192`: Endpoint des Tests, im Legacy-Modus 0). Verträglich, solange der
  Test-Endpoint den Cluster trägt; betroffen ist heute nur BoolCfg (einziger Server-Handler, grep). Fix: im Kommentar
  `node/test_event_triggers.go:27-29` und in der CHANGELOG-Zeile #52 sagen, dass die Endpoint-Auswahl eigenes Verhalten
  ist („as connectedhomeip's TestEventTriggerDelegate asks its list" deckt nur Reihenfolge und Abbruch), und in M1s
  Register-Zeile aufnehmen.
- **L2 — BoolCfg-Kommentar** (`cluster/boolcfg/test_event_triggers.go:25-34`): Verhalten stimmt mit chip überein
  (`BooleanStateConfigurationCluster.cpp:359-375`, `:377-401`; Ergebnis ignoriert, `boolcfg-stub.cpp:35`, `:40`), aber
  „as connectedhomeip's all-clusters app does" verschweigt, dass die App Endpoint 1 fest adressiert. Fix: Halbsatz
  „the app on its endpoint 1, the server on its own".
- **L3 — CHANGELOG #51** („…, as matter.js persists every member with the nonvolatile quality and every writable or
  fabric-scoped attribute"): Zitate stimmen (`RootSupervisor.ts:166-169`, `Datasource.ts:1662-1667`), das „as" liest
  sich aber als volle Parität; Go nimmt nur den N-Teil. Fix: „matter.js persists …; the node takes the nonvolatile
  part of that set".
- **L4 — alte Pin-Marke in verschobenen Zeilen:** `cluster/core/general_diagnostics.go:329`, `:368` (im D8-Diff als
  `+`), `:611` tragen `db021da0`. `:159-163` (rebootCount) und `:143-157` (initialize) stimmen auch am Pin
  `db91886c`; `:296-411` **[U]**. Fix: Marke auf `db91886c` stellen, `:296-411` vorher nachlesen.
- **L5 — `notes/parity/by_design.md:1280`** nennt `bootid.Salt()` ein drittes Mal (nicht im Auftrag). Fix: „not from
  the UniqueID salt (`endpoint.Config.UniqueIDSalt`)".

## 1 Sicherheitspfad #52 — in Ordnung

- **Gate vor jedem Handler:** `general_diagnostics.go:792` (`assertEnableKey`) vor `:799`; wie
  `GeneralDiagnosticsServer.ts:226` vor `:228`.
- **Ohne Key / all-zero / deaktiviert → `ConstraintError`:** `:772-777` gegen `…Server.ts:214-222`. Konfiguration:
  nil oder all-zero = deaktiviert, sonst 16 Byte oder Konstruktionsfehler (`:410-415` gegen `…Server.ts:144-154`).
  Leerer empfangener Key fällt unter `allZero` → `ConstraintError` (chip `GeneralDiagnosticsCluster.cpp:65-68`).
- **Kein Handler → `InvalidCommand`:** `:795-797`; Knoten ohne Annehmer: `node/test_event_triggers.go:71-77`.
- **Code 0 nie verteilt:** `node/test_event_triggers.go:68-70`, nach dem Maskieren der Endpoint-Bits
  (`Test_TC_DGGEN_2_3.yaml:65-77`).
- **Konstantzeit:** `subtle.ConstantTimeCompare` `:776`, im Diff unverändert — keine Regression. Neu: der Key ist ab
  Konstruktion fest (`EnableTestEventTriggers` entfällt), kein Scharfschalten zur Laufzeit mehr.
- **Reihenfolge:** Server, dann Host; Start mit „unbekannt", Abbruch beim ersten `nil`, sonst letzter Fehler
  (`:71-77`) = `TestEventTriggerDelegate.h:77-87`. Wie chip läuft die Schleife auch nach einem Handler weiter, der
  angenommen hat und gescheitert ist.
- **Bleibender Unterschied zu chip, matter.js-konform:** ein Statusfehler des Handlers wird durchgereicht
  (`:800-802`, `…Server.ts:228`); chip bildet jeden Handler-Fehler auf `InvalidCommand` ab
  (`GeneralDiagnosticsCluster.cpp:128-129`).

## 2 Zitate — stimmen

- Persistenzfilter `node/nonvolatile.go:156-159`, CHANGELOG #51: `RootSupervisor.ts:166-169`, `Datasource.ts:1662-1667` ✓.
  `Datasource.ts:156-163` (Redaktion) ✓.
- Gate und Hook: `…Server.ts:213-222`, `:228`, `:231-233`, `:107-111`, `:144-154` ✓.
- `TestEventTriggerDelegate.h:75-88`, `:43-47` ✓; `Test_TC_DGGEN_2_3.yaml:65-77` ✓ (Faktnotiz).
- Trigger-Konstanten: alle 13 Kopfzeilen-Bereiche in `cluster/{alarm,energy,measurement,core,boolcfg}/test_event_triggers.go`
  = Faktnotiz §3. Neu gemessen: die Wertemenge der Go-Dateien ist gleich der der 12 chip-Header plus
  `ICDManager.cpp` (je 99 Werte, `comm` ohne Rest). Zuordnung Name ↔ Wert nur für BoolCfg gelesen, sonst **[U]**.
- BoolCfg: `.h:27-28`, `.cpp:24-32`, `boolcfg-stub.cpp:27-49` ✓ (siehe L2).
- Kamera: `CameraAVStreamManagementCluster.cpp:1834-1838` ✓ (`referenceCount = 0` in `:1838`);
  `PushAVStreamTransportLogic.cpp:2067` Funktionskopf ✓, Ende `:2131` **[U]**.
- `OnOffServer.ts:34-50` (`cluster/onoff/server.go`, RestoreAttributes) ✓.

## 3 Referenzfragen

**(a) Konfiguration gegen gespeicherten Wert.** matter.js: gespeicherte Werte liegen über den konfigurierten
(`Datasource.ts:746-749` `{...defaults, ...storedValues}`; Doc `:338-339` „override default properties in the state
class but not values persisted in the store"; `defaults` = Optionen des Endpoints, `BehaviorBacking.ts:275`,
`Behaviors.ts:601-615`). Gespeichert wird ein Feld erst, wenn es sich in einer Transaktion ändert
(`Datasource.ts:1662-1667`); ob der konfigurierte Startwert selbst beim ersten Start gespeichert wird **[U]**.

| Attribut | matter.js | Go | Urteil |
| --- | --- | --- | --- |
| FixedLabel LabelList, PowerSourceConfiguration Sources | leere Server (`FixedLabelServer.ts:14`, `PowerSourceConfigurationServer.ts:14`): einmal gespeichert, schlägt der Wert die Konfiguration | Konfiguration bei jedem Start | **Divergenz, Absicht** (Topologie gehört dem Host) — unverzeichnet, M3 |
| PowerSource Order, PowerTopology ActiveEndpoints, Launcher-Listen | wie oben; Server-Dateien nur per grep gesichtet (`PowerSourceServer.ts`, `PowerTopologyServer.ts:35-36`) | wie oben | wie oben |
| ConfigurationVersion | N, im Datasource (`BasicInformationServer.ts:75`, `:134-135`) | eigener Schlüssel (`node/persist.go:157-257`) | persistiert, keine Divergenz |
| RebootCount | `…Server.ts:159-163`: undefined → 0, sonst ++ | `node/persist.go:363-379` `countBoot`, gleiche Regel | persistiert, keine Divergenz |
| ICD Counter | `IcdManagementServer.ts:260-271`, `:544-546` | `cluster/core/icd_management.go:483`, `:509` (store.ICD) | persistiert; Startwert-Regel in Go **[U]** |

Kein Attribut ist „nicht persistiert"; die Ausnahme vermeidet nur den zweiten Speicher. Lücke: keine gefunden.

**(b) StartUp nach Restore.** Gedeckt, gleiche Reihenfolge: matter.js lädt gespeicherte Werte beim Bau des
Datasource (`Datasource.ts:746-756`), `initialize()` wendet danach die Regel auf den geladenen Zustand an
(`OnOffServer.ts:33-50`, `LevelControlServer.ts:222-244`, `ColorControlServer.ts:378-392`), jeweils nicht nach
`SoftwareUpdateCompleted` und nicht unter einem Aggregator. Go: `RestoreAttributes` setzt und wendet die Regel dort
erneut an, wo `New` sie anwandte (`cluster/onoff/server.go`, `cluster/levelcontrol/held.go`,
`cluster/light/colorcontrol_server.go:500-512`; die Bedingungen sitzen in `initializeColorTemperature` `:481` bzw. im
Merker).

## 4 D7 — berichtigte Sätze (Referenzspalten unverändert)

**`by_design.md:1276`, Spalte 3:** `node/persist.go::uniqueID` pins the root UniqueID in the store
(`store.SettingUniqueID`): derived once by `core.DeriveUniqueID` — SHA-256 over a zero salt slot, vendor, product, the
configured label and the serial number (`cluster/core/basic_information.go`) — and read back on every later boot; a
bridged endpoint's UniqueID is `endpoint/materialize.go::uniqueIDSalted` over `endpoint.Config.UniqueIDSalt`, all zero
by default, and the endpoint's source key.

**Spalte 4:** go-fabric produces a stable UniqueID across restarts by default. Rotation is opt-in per node,
`node.Config.RotateUniqueIDs`, a development aid for the workflow where pair-iteration has corrupted Apple's HMHome
state: the node draws 16 random bytes at `node.New` (`node/persist.go::uniqueIDRotationSalt`, `node/node.go:358`),
serves its root UniqueID as `rotatedUniqueID(salt, derived)` without reading or writing the pin
(`node/persist.go:321-323`), and hands the salt to its assembler as `endpoint.Config.UniqueIDSalt`
(`node/node.go:393`). Audit drift L1-D19 (in `audit_runs/2026-05-18_resolution_status.md`) is a **false positive**: it
assumes the salt rotates unconditionally, but the default zero salt means a production node's UniqueID is stable.
`node.Config.RotateUniqueIDs`' documentation (`node/config.go:67-80`) spells out the contract; no code change
required. (Der Satz zu `matter.dev_rotate_unique_ids=true` entfällt: der Name steht in keiner Go-Datei dieses
Repos, grep.)

**`by_design.md:1554-1555`:** matter.js auto-persisted UniqueID per endpoint via `@matter/node` storage ↔ Go: the
root's derived once and pinned in the store (`node/persist.go::uniqueID`), a bridged endpoint's derived from its
source key with `endpoint.Config.UniqueIDSalt` mixed in (zero by default; a node sets it from
`node.Config.RotateUniqueIDs`).

## 5 ADR 0037 — greift nicht

Keine Entscheidung der Welle stellt die Spezifikation über matter.js: die von `Test_TC_DGGEN_2_3.yaml:77`, `:91`,
`:105` geprüften Status liefert matter.js selbst (`…Server.ts:232`, `:218`, `:221`); Persistenz folgt matter.js bzw.
ist eigene Divergenz ohne CSA-Fall; Kamera-Restore und Trigger-Liste sind *Ahead of matter.js* (matter.js-Server
leer bzw. ohne Liste), nicht *Spec over matter.js*. Spezifikationstext **[U]**.

## Freigabe

**Ja** für den Code (Sicherheitspfad und alle verhaltensbegründenden Zitate stimmen) — **mit der Auflage**, M1–M3 und
die D7-Sätze (§4, L5) vor dem Merge im selben PR nachzuziehen; L1–L4 sind Textkorrekturen.

## by_design-Kandidaten

1. *Ahead of matter.js*: Trigger-Anmeldung je Server (M1), mit BoolCfg-Aktion nach chips Beispiel-App und der
   eigenen Endpoint-Auswahl (L1).
2. Konfiguration schlägt gespeicherten Wert für FixedLabel, PowerSource Order, PowerSourceConfiguration,
   PowerTopology, Launcher-Listen (M3; `Datasource.ts:338-339`, `:746-749`).
3. Berichtigung `BD-Matter-NonVolatileWrite-StoredBeforeApplied` (M2).
4. Kamera-Restore: Referenzzähler 0 nach chip (`CameraAVStreamManagementCluster.cpp:1838`), wo matter.js den
   gespeicherten Zähler unverändert lüde (leerer Server, `CameraAvStreamManagementServer.ts:18`) — prüfen, ob die
   bestehende Kamera-Zeile im Register das trägt **[U]**.
5. Restore prüft jeden Wert über den Setter des Servers; matter.js validiert gespeicherte Werte bei unverändertem
   Features-Schlüssel nicht (Faktnotiz §1) — Go strenger, ein Satz genügt.

## Gegenlese Fix-Runde

Fable, 2026-12-09. go-fabric `eee86c51d`, Diff `0104ec8f9..eee86c51d` (ohne `script/citecheck/*`); Pins wie oben, neu
per `git rev-parse` geprüft. Gelesen: jede unten genannte Zeile; **[U]** = nicht gelesen. Kein Test ausgeführt.

**Urteil: die Texte halten.** Kein Befund high oder medium; M1–M3, L1–L5 und die D7-Sätze sind umgesetzt. Vier
Textbefunde low, drei Randnotizen.

### Gelesen und hält

- **`BD-chip-TestEventTriggers-PerServer`, Register-Zeile und Eintrag:** `GeneralDiagnosticsServer.ts:213-222`, `:228`,
  `:231-233` und der Markertext (`Unsupported test event trigger ${eventTrigger}`, `:232`) ✓;
  `TestGeneralDiagnosticsServer.ts:16-36` ✓; `TestEventTriggerDelegate.h:29-48`, `:75-95`, `:77-87` ✓;
  `GeneralDiagnosticsCluster.cpp:119-130`, `:128-129` ✓; `boolcfg-stub.cpp:27-49`, `:35`, `:40` ✓;
  `BooleanStateConfigurationTestEventTriggerHandler.cpp:24-32`, `:26` ✓; `ICDManager.cpp:987` ✓;
  `ClosureControlEndpoint.cpp:103` ✓; `matter_testing.py:3165-3192` ✓ (Legacy-Modus: Endpoint 0, `:3177-3183`). „Today
  BooleanStateConfiguration is the only server that takes triggers" ✓ (grep `HandleTestEventTrigger` über `cluster/`:
  nur `cluster/boolcfg/test_event_triggers.go:36`). Die drei Tests existieren.
- **`BD-Matter-NonVolatile-ConfigurationOverStore`:** `Datasource.ts:746-749`, `:338-339`, `BehaviorBacking.ts:275`,
  `Behaviors.ts:601-615`, `FixedLabelServer.ts:14`, `PowerSourceConfigurationServer.ts:14`,
  `PowerTopologyServer.ts:35-36`, `BasicInformationServer.ts:75`, `:134-135` ✓ (ConfigurationVersion ist `quality: "N"`,
  `basic-information.element.ts:104-105`); die sieben Attribute = zweite Gruppe von `keptElsewhere`
  (`node/nonvolatile.go:109-115`) ✓; die beiden „unverified" stehen dort, wo die Notiz **[U]** hatte ✓.
- **`BD-Matter-NonVolatile-RestoreChecked`:** `Datasource.ts:746-756`, `:657`, `:664-675` (Bedingung `:668`) ✓;
  `setRestored` (`node/nonvolatile.go:670`), `decodeNonVolatile` (`:924`), Log `nonvolatile.restore` ✓; beide Tests
  existieren. Siehe G2.
- **`BD-Matter-NonVolatileWrite-StoredBeforeApplied`:** deckt sich mit `nonVolatileKept` (`node/nonvolatile.go:287-298`:
  N, nicht `Access.Fabric == "F"`, nicht `keptElsewhere`/`keptElsewhereClusters`); `RootSupervisor.ts:167-169`,
  `:168-169` ✓.
- **`BD-Matter-UniqueID-Stable`, `BD-Matter-EndpointID-Persistent`, Mechanismus-Liste (`by_design.md:1555-1559`):** =
  §4 dieser Notiz; `node/persist.go:320-323`, `:342-349` (16 Zufallsbytes), `node/node.go:358`, `:393`,
  `node/config.go:67-80`, `core.DeriveUniqueID` (`cluster/core/basic_information.go:709-714`, Null-Salt, Vendor,
  Produkt, Label, Seriennummer), `endpoint/materialize.go:345`, `store/settings.go:92` ✓.
- **Kamera-Absatz Referenzzähler 0:** `CameraAVStreamManagementCluster.cpp:1834-1838`, `:1838` ✓;
  `CameraAvStreamManagementServer.ts:18` ✓; „would load the stored count unchanged" ist als Folgerung formuliert ✓.
- **Kommentare und CHANGELOG:** `node/test_event_triggers.go` (Reihenfolge/Abbruch chip, Auswahl eigen), BoolCfg-Kommentar
  („endpoint 1 at :35 and :40"), `node/nonvolatile.go` keptElsewhere-Verweis, CHANGELOG #51 („the node takes the
  nonvolatile part of that set") und #52 ✓.

### Befunde (alle low)

- **G1 — Codes nicht nur in `…TestEventTriggerHandler.h`.** Register-Zeile („the codes of each cluster server's
  `…TestEventTriggerHandler.h`") und Eintrag („each cluster server's `…TestEventTriggerHandler.h` carries its codes")
  behaupten mehr als belegt: die ICD-Codes, die Go als `core.TriggerICD…` exportiert, stehen in
  `src/app/icd/server/ICDManager.cpp:34-42` (so zitiert es `cluster/core/test_event_triggers.go:18` selbst). Fix: in
  beiden Sätzen „…, the ICD codes in `src/app/icd/server/ICDManager.cpp:34-42`" anhängen.
- **G2 — „without validating them" ohne Vorbehalt.** `BD-Matter-NonVolatile-RestoreChecked` sagt, matter.js lege
  gespeicherte Werte unvalidiert über die Defaults; belegt ist das nur für die gelesenen Zeilen. matter.js' eigener
  Kommentar `Datasource.ts:128` nennt eine Validierung nach der Initialisierung („the value fails validation after
  initialization and the behavior does not start"); wo sie läuft, ist **[U]** (Faktnotiz D8 §1). Fix: nach
  „(`:746-756`)" einfügen „at the lines read; a validation after initialization, which the comment at `:128` names,
  was not read (unverified)".
- **G3 — nackter Bereich nach fremder Datei.** `BD-Matter-NonVolatile-ConfigurationOverStore`: „(`BehaviorBacking.ts:275`,
  `Behaviors.ts:601-615`), and it stores a field once it changes in a transaction (`:1662-1667`)" — der Bereich gehört
  zu `Datasource.ts`, liest sich aber als `Behaviors.ts`. Fix: `Datasource.ts:1662-1667` ausschreiben.
- **G4 — (a), (b) unten:** Bereich `:296-411` und der Satz „because the host persists" (zwei Stellen).

Randnotizen, kein Fix nötig: `Test_TC_DGGEN_2_3.yaml:65-77` beginnt eine Zeile nach `- label:` (`:64`), Inhalt ✓;
`cluster/camera/avstream_chip_test.go:918` zitiert `TestReferenceCountResetOnBoot` als `:1748-1778`, der Fall reicht
bis `:1784` (die Prüfung `referenceCount == 0` steht in `:1783`); `node/nonvolatile.go:975` nennt für
`shortenStoredStrings` noch den Pin `b25ed960` (am Pin `db91886c`: Aufruf `Datasource.ts:657`, Funktion `:134`).

### (a) `cluster/core/general_diagnostics.go:368`

Die Datei unterscheidet sich zwischen `db021da0` und `db91886c` nur in `:520` und `:650`
(`git diff -U0 db021da0 db91886cbe -- …/GeneralDiagnosticsServer.ts`); alles davor ist zeilengleich, der Inhalt trägt
also am neuen Pin dasselbe. Der Bereich war aber an beiden Pins ungenau: `:296-299` ist das Ende von
`payloadTestRequest`, und `:411` endet eine Zeile vor der schließenden Klammer. Gelesen am Pin `db91886c`:
`registerHardwareFault`/`clearHardwareFault` `:307-323`, Emit mit `current`, `previous` `:325-336`; Radio `:345-361`,
`:363-374`; Network `:383-399`, `:401-412`; Reaktoren `:173-177` ✓.

Korrekt: `(GeneralDiagnosticsServer.ts:300-412 at db91886c) through the lists' $Changed reactors (:173-177)`.

### (b) Kamera: „the seven storage-migration cases :1790-1929 are left out because the host persists"

Der **Grund** ist seit #51 falsch (der Knoten persistiert, `node/nonvolatile.go`), die **Auslassung** bleibt richtig,
und die Fälle sind **keine** Parity-Kandidaten. Sie prüfen `MigrationCameraAVStreamManagementCluster`: die Übernahme
eines Skalars aus chips altem `SafeAttributePersistenceProvider` in den `AttributePersistenceProvider` beim Start
(Fixture `tests/TestCameraAVStreamManagementCluster.cpp:1790-1841`; `MigratesBoolScalar` `:1843`,
`NoDataStartsWithDefaults` `:1887`, `OldDataDeletedAfterMigration` `:1897`, `ExistingNewValueNotOverwritten` `:1910`
gelesen; `MigratesUint8Scalar` `:1854` nur der Anfang, `MigratesUint16Scalar` `:1865`, `MigratesEnumAsUint8` `:1876`
nur der Name **[U]**). Das ist ein Wechsel zwischen zwei Speichern von chip; dieses Modul hat einen (`nonvolatile.`-
Schlüssel) und übernimmt den früheren Host-Zustand ausdrücklich nicht (CHANGELOG #51: `camerasim.state` wird nicht
mehr gelesen). Der Parity-Fall für das Laden selbst ist `TestReferenceCountResetOnBoot` (`:1748-1784`), schon portiert
(`cluster/camera/avstream_chip_test.go:918`) — er gehört als Beleg in den neuen #51-Absatz.

Korrekt, in `by_design.md:6245-6246` und sinngleich in `cluster/camera/avstream_chip_test.go:12-14`:
`(chip's 57 cluster cases; the seven cases of TestCodegenCameraAVStreamManagementMigration, :1790-1929, are left out:
they test connectedhomeip's move of a stored scalar from its earlier persistence provider to the current one, and
this module has one store and no earlier one to move from)`. Im #51-Absatz ergänzen: `connectedhomeip's own case is
TestReferenceCountResetOnBoot (tests/TestCameraAVStreamManagementCluster.cpp:1748-1784), ported in
avstream_chip_test.go.`

### (c) DiagnosticLogs und das Register

#18 selbst braucht **keine** Zeile: es verlegt, was der Server serviert, von späten Settern in die Konstruktion
(CHANGELOG `:28`) — Go-Oberfläche, kein Verhalten jenseits von matter.js. Aber `BD-chip-DiagLogs-BDX`
(`by_design.md:2274`) **deckt es nicht im Sinn des Registers ab**: der Eintrag beschreibt ein Ahead-Verhalten
(matter.js' Server ist die leere Klasse, `DiagnosticLogsServer.ts:14` am Pin `db91886c` ✓ gelesen; chips Server liegt
unter `src/app/clusters/diagnostic-logs-server/`, `BDXDiagnosticLogsProvider.cpp:194`, `:282` ✓), hat aber **keine
Register-Zeile** (keine der 150 Zeilen der Tabelle nennt DiagLogs/DiagnosticLogs), sein Marker wird also von
`script/aheadcheck` an keinem Pin-Lift gelesen. Das ist eine ältere Lücke, nicht von dieser Welle verursacht; low,
im selben PR nachziehbar. Der Eintragskopf nennt außerdem noch `DiagnosticLogsServer.ts:9-14 at 0ceb202d`.

Zeile (Form der Kamera-Zeile `by_design.md:116`; Spalte `surface` **nicht bestimmt** — sie ist ein Messwert von
`script/aheadcheck`s Surface-Test und wird dort gemessen, nicht angenommen):

`| BD-chip-DiagLogs-BDX | `DiagnosticLogsServer.ts:14` at `db91886c` is the empty subclass (absence: the class body) |
`packages/node/src/behaviors/diagnostic-logs/DiagnosticLogsServer.ts` | `class DiagnosticLogsServer` | connectedhomeip
`src/app/clusters/diagnostic-logs-server/` at `6170af84` (`BDXDiagnosticLogsProvider.cpp`, EndLogCollection `:194`,
`:282`) | <gemessen> |`

### Freigabe

Bleibt **Ja**. G1–G3, (a) und (b) sind Textkorrekturen ohne Verhaltensfolge; (c) ist eine Register-Zeile.
