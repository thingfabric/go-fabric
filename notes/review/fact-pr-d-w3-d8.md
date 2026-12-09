# Faktnotiz PR D, Welle 3, Brief D8 (#51, #52, #18)

Fable, 2026-12-09. Pins geprüft mit `git rev-parse HEAD`: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02`
(= `parity/schema.json:7` `sourceCommit`), connectedhomeip `6170af8461b10b1766044122ac83332c6d00ab20`.
Gelesen sind nur die zitierten Zeilen; **[U]** = nicht gelesen. Pfade relativ zum jeweiligen Checkout.

## 1 Persistenz (#51)

- **Welche Schlüssel.** `packages/node/src/behavior/supervision/RootSupervisor.ts:160-175` `persistentKeys`: ein
  Member ist persistent, wenn `member.effectiveQuality.nonvolatile` (`:166`) **oder** es ein Attribut ist mit
  `effectiveAccess.writable || effectiveAccess.fabricScoped` (`:168-169`; Kommentar `:167` "Persist all writable
  attributes in addition to those officially marked as nonvolatile"). Kein weiteres Kriterium in der Schleife
  `:163-173`. Was `#members` umfasst (nur Attribute/Felder?) **[U]**.
- **Wer schreibt, spielt keine Rolle.** `Datasource.ts:765` `storeFields = supervisor.persistentKeys(primaryKey)`.
  `#computeStoredChanges` `:1651-1686` läuft über alle `#values` (`:1662`), nimmt jedes geänderte Feld, das in
  `storeFields` ist (`:1666-1667`); die Funktion liest weder Session noch Akteur noch Zugriff. Commit Phase eins
  `:1444-1469`: `stored = #computeStoredChanges()` (`:1444`), dazu der Features-Schlüssel und `undefined` für
  `discardedStoreKeys` (`:1449-1456`), dazu `migratedStoreKeys` (`:1458-1466`), dann `store?.set(transaction, stored)`
  (`:1469`). Ein N-Attribut ohne Schreibzugriff wird also persistiert, wenn der Server es ändert. **Der D8-Satz stimmt**
  ("jedes Element mit Qualität nonvolatile, dazu jedes schreibbare oder fabric-scoped Attribut, unabhängig davon, wer
  schreibt"); genauer zitiert: `RootSupervisor.ts:166-169` für die Menge, `Datasource.ts:1662-1667` für "unabhängig
  davon, wer schreibt". Der Zweig vor `:1444` (Remote-Store, `:1436-1442`) nur am Rand gelesen.
- **Jedes Behavior gleich, Kamera ohne Ausnahme.** Der Mechanismus sitzt im Datasource, den `BehaviorBacking` für
  jedes Behavior baut (`behavior/internal/BehaviorBacking.ts:131`, `:226`, Store `:276`, `:286`;
  `ServerBehaviorBacking.ts:38` `Datasource.PersistentStore`). `CameraAvStreamManagementServer.ts:18` ist eine leere
  Klasse (`extends CameraAvStreamManagementBehavior {}`), ebenso `ChimeServer.ts` (14 Zeilen) und
  `CameraAvSettingsUserLevelManagementServer.ts` (18 Zeilen) — Zeilenzahl per `wc`, Chime/UserLevel-Inhalt **[U]**.
  `grep -rni 'persist|nonvolatile|storage'` über die vier Kamera-Behavior-Verzeichnisse trifft nur
  `zone-management/ZoneManagementServer.ts:8`, `:258` (ein zusätzliches `@field(uint16, nonvolatile)`, also mehr
  Persistenz, keine Ausnahme). Beispiel nicht schreibbarer N-Attribute im Modell:
  `packages/model/src/standard/elements/camera-av-stream-management.element.ts:84`, `:88`, `:92`, `:96`
  (`AllocatedVideoStreams`, `AllocatedAudioStreams`, `AllocatedSnapshotStreams`, `StreamUsagePriorities`, je
  `access: "R V"`, `quality: "N"`). Negativ-Grep, kein Beweis für "nirgends eine Ausnahme".
- **Laden — Korrektur zu Plan §1.3.** `reconcileStoredValues` (`Datasource.ts:75-121`) verwirft (a) Schlüssel, die
  nicht mehr persistent sind (`:96-100`, Grund "not persistent") und (b) jeden Wert, dessen Feld-Validator
  `ValidateError` wirft (`:103-118`; nach jedem Verwurf neu validieren, der Wert fällt auf den Default zurück, Doc
  `:66-69`). **Aufgerufen wird sie nur, wenn der gespeicherte Features-Schlüssel vom aktuellen abweicht** (`:664-675`,
  Bedingung `:668`, nicht für Mirrors `:669-673`) — also nicht bei jedem Laden und nie für Cluster ohne Features
  (`:664`). Die verworfenen Schlüssel werden beim nächsten Commit als `undefined` gespeichert (`:1451-1455`).
- **Laden bei unverändertem Features-Schlüssel.** Gespeicherte Werte werden ohne Validierung über die Defaults gelegt
  (`:746-756`). Immer läuft nur `shortenStoredStrings` (`:657`, Funktion `:134`): zu lange Strings werden auf das
  numerische Constraint-Maximum in UTF-8-Bytes gekürzt, auch in Listen und Structs. Dessen Doc `:126-127` sagt, ohne
  diesen Schritt "the value fails validation after initialization and the behavior does not start" — das ist ein
  Kommentar; die Stelle, an der diese Validierung nach der Initialisierung läuft, **[U]**. Ein Wert mit falschem Typ
  oder verletztem Constraint wird bei unverändertem Features-Schlüssel an den gelesenen Stellen **nicht** verworfen.
  `options.migrate` (`:652-654`) **[U]**.

## 2 Test-Event-Trigger, GeneralDiagnostics (#52)

**matter.js** `packages/node/src/behaviors/general-diagnostics/GeneralDiagnosticsServer.ts`:

| Schritt | Zeile | Status |
| --- | --- | --- |
| 1. `!state.testEventTriggersEnabled` | `:214-216` | `ConstraintError` |
| 2. empfangener Key all-zero | `:217-219` | `ConstraintError` |
| 3. Key ungleich `deviceTestEnableKey` (konstante Zeit; Länge ≠ 16 passt nie, `:107-111`) | `:220-222` | `ConstraintError` |
| 4. `triggerTestEvent(eventTrigger)`, Default wirft | `:225-229`, `:231-233` | `InvalidCommand` |

`testEventTriggersEnabled` folgt beim Initialisieren aus dem Key (`:144-154`: true genau dann, wenn
`deviceTestEnableKey` nicht all-zero ist). Die Key-Prüfung liegt vor jedem Handler (`:226` vor `:228`).

**chip** `src/app/TestEventTriggerDelegate.h`: `HandleEventTriggers` `:75-88` startet mit
`last_error = CHIP_ERROR_INVALID_ARGUMENT` (`:77`), fragt die Handler der Reihe nach (`:78-80`), bricht beim ersten
`CHIP_NO_ERROR` ab (`:81-84`) und gibt `last_error` zurück (`:87`): leere Liste → `INVALID_ARGUMENT`; sonst der
Fehler des **letzten** Handlers, nicht des ersten. `AddHandler` `:90-95` lehnt ein Duplikat ab (`:92`).
`clearEndpointInEventTrigger` `:43-47` maskiert `0x0000FFFF00000000`.

chip-Server `src/app/clusters/general-diagnostics-server/GeneralDiagnosticsCluster.cpp`:

| Fall | Zeile | IM-Status |
| --- | --- | --- |
| (a) Key-Länge ≠ 16 (auch leer) | `:65-68` → `:123-126` | `ConstraintError` |
| (a) falscher Key (`DoesEnableKeyMatch` false) oder Delegate `nullptr` | `:75-78` → `:125` | `ConstraintError` |
| (c) empfangener Key all-zero | `:70-73` → `:125` | `ConstraintError` |
| (c) Trigger deaktiviert = Delegate-Key all-zero (`IsTestEventTriggerEnabled` `:41-49`): kein eigener Zweig im Kommando, fällt unter `:70-78` | `:125` | `ConstraintError` |
| (b) Key passt, kein Handler nimmt an (jeder `CHIP_ERROR` ≠ `NO_ERROR`) | `:128-129` | `InvalidCommand` |

**Vergleich.** Status stimmen in allen Fällen überein; die Reihenfolge unterscheidet sich nur innerhalb der
`ConstraintError`-Fälle (matter.js: enabled → all-zero → match; chip: Länge → all-zero → match), auf dem Draht nicht
unterscheidbar. Keine Rangfolge-Frage. Unterschied, der bleibt: chip bildet **jeden** Handler-Fehler auf
`InvalidCommand` ab (`:129`), matter.js reicht durch, was `triggerTestEvent` wirft (`:228`).

**CSA-Fälle.** `src/app/tests/suites/certification/Test_TC_DGGEN_2_3.yaml`: Schritt 3 (`:65-77`) richtiger Key,
`EventTrigger` 0 → `INVALID_COMMAND`; Schritt 4 (`:80-91`) Key 16 Null-Bytes → `CONSTRAINT_ERROR`; Schritt 5
(`:94-105`) Key 8 Null-Bytes → `CONSTRAINT_ERROR`. Folge für D8: Code `0` darf von keinem Server angemeldet sein.
`Test_TC_DGGEN_2_1.yaml:466-479` Schritt 9c sendet `TEST_EVENT_ENABLE_KEY` + `TEST_EVENT_TRIGGER_KEY` (Config
`:26-31`, Defaults `hex:00112233445566778899aabbccddeeff` `:28` und `0x0000000000000003` `:31`) und erwartet Erfolg. `TC_DGGEN_2_4.py`, `2_5.py`,
`3_2.py`: grep nach `TestEventTrigger|test_event_trigger` ohne Treffer. Spezifikationstext nicht gelesen **[U]**
(matter.js verweist auf Core §11.12.7.1.1, §11.12.7.4, `GeneralDiagnosticsServer.ts:209`).

## 3 Trigger je Cluster

Codes in `examples/reference-bridge/` (go-fabric, Arbeitsbaum). chip-Pfade unter `src/app/clusters/` wenn nicht
anders genannt. Jeder chip-Handler unten maskiert zuerst die Endpoint-Bits und liefert `CHIP_ERROR_INVALID_ARGUMENT`,
wenn er den Code nicht kennt. Die Header deklarieren nur `bool Handle…TestEventTrigger(uint64_t)` (je `:33`/`:34`);
die Implementierung liegt in chips Beispiel-Apps **[U]**.

| Familie (Cluster) | Go heute | chip: Konstanten | chip: Handler |
| --- | --- | --- | --- |
| `0x005c` SmokeCoAlarm, 27 Codes | `control.go:494-520`, Dispatch `:548-608` | `smoke-co-alarm-server/SmokeCOTestEventTriggerHandler.h:41-68` | `:75-79` |
| `0x0094` WaterHeaterManagement, 8 | `fleet_energy.go:54-61` | `water-heater-management-server/WaterHeaterManagementTestEventTriggerHandler.h:47-68` | `:76-84` |
| `0x0b06` MeterIdentification, 2 | `fleet_energy.go:416-417` | `meter-identification-server/MeterIdentificationTestEventTriggerHandler.h:48-50` | `:62-70` |
| `0x0080` BooleanStateConfiguration, 2 | `fleet_sensors.go:642-643` | `boolean-state-configuration-server/BooleanStateConfigurationTestEventTriggerHandler.h:27-28` | `.cpp:24-32` |
| `0x0099` EnergyEvse, 17 | `fleet_evse.go:77-93` | `energy-evse-server/EnergyEvseTestEventTriggerHandler.h:49-81` | `:93-101` |
| `0x0098` DeviceEnergyManagement, 19 | `fleet_evse.go:100-118`, `fleet_esa.go:62` | `device-energy-management-server/DeviceEnergyManagementTestEventTriggerHandler.h:46-82` | `:90-98` |
| `0x0036` WiFiNetworkDiagnostics, 3 | `wifi.go:38-40` | `wifi-network-diagnostics-server/WiFiDiagnosticsTestEventTriggerHandler.h:47-55` | `:67-75` |
| `0x0095` CommodityPrice, 2 | `fleet_energy_market.go:47-48` | `commodity-price-server/CommodityPriceTestEventTriggerHandler.h:48-53` | `:61-69` |
| `0x00A0` ElectricalGridConditions, 2 | `fleet_energy_market.go:49-50` | `electrical-grid-conditions-server/ElectricalGridConditionsTestEventTriggerHandler.h:49-55` | `:63-71` |
| `0x0700` CommodityTariff, 5 | `fleet_energy_market.go:51-55` | `commodity-tariff-server/CommodityTariffTestEventTriggerHandler.h:46-54` | `:62-70` |
| `0x0b07` CommodityMetering, 2 | `fleet_energy_market.go:56-57` | `commodity-metering-server/CommodityMeteringTestEventTriggerHandler.h:48-50` | `:62-70` |
| `0x0091` ElectricalEnergyMeasurement (Energy Reporting), 3 | `fleet_energy_market.go:61-63` | `electrical-energy-measurement-server/EnergyReportingTestEventTriggerHandler.h:47-51` | `:60-68` |
| `0x0046` IcdManagement, 6 von 7 | `icd.go:31-36` | `src/app/icd/server/ICDManager.cpp:34-42` (chip hat zusätzlich `…05` `kForceMaximumCheckInBackOffState` `:40`) | `ICDManager.cpp:985-1022`, Default `:1018-1020`; angemeldet in `src/app/server/Server.cpp:646-648` |
| `0x0104` ClosureControl, 3 von 5 | `fleet_closure.go:292-294`, Maske `:312` | **nicht** im Cluster-Server: `examples/closure-app/closure-common/src/ClosureControlEndpoint.cpp:35-51` (chip hat zusätzlich `…01` Protected `:42`, `…02` Disengaged `:45`) | `ClosureControlEndpoint.cpp:101-130` (Maske `:103`, Default `INVALID_ARGUMENT` `:126-127`); Testfälle `src/python_testing/TC_CLCTRL_4_1.py:67-69`, `5_1.py:66-69`, `6_1.py:97-99` |
| generisch `0x…03` und Alias `0xFFFFFFFF_FFF10000` | `control.go:491-492`, `:533-535` | `…03`: Default von `TEST_EVENT_TRIGGER_KEY` in `Test_TC_DGGEN_2_1.yaml:29-31`; chip-Handler dafür **[U]**; Alias: matter.js nur im Testknoten: `support/chip-testing/src/cluster/TestGeneralDiagnosticsServer.ts:18-21` | — |

Anzahlen = Zählung der `= 0x`-Zeilen je Header; die Einzelwerte zwischen erster und letzter Zeile nicht gegen die
Go-Konstanten verglichen **[U]**. `control_energy_market.go` und `main.go` enthalten keine Code-Konstanten (grep).
chip hat weitere Handler, die Go nicht nutzt (Dateiliste per grep, Inhalt **[U]**): `GenericFaultTestEventTriggerHandler`
(`general-diagnostics-server/…h:28` `0x3333'FFFF'10D0'0001`), OTA-Requestor, SoftwareDiagnostics, Humidistat,
ElectricalAlarm, ElectricalProtectionAlarm, NetworkIdentityManagement, CommissioningProxy.

**matter.js.** `grep -rn 'triggerTestEvent|testEventTrigger' packages/node/src` trifft nur
`behaviors/general-diagnostics/GeneralDiagnosticsServer.ts`: **kein** Cluster-Behavior überschreibt den Hook oder
meldet Codes an, für keine der Familien oben. Überschrieben wird er nur im Testknoten außerhalb der Bibliothek:
`support/chip-testing/src/cluster/TestGeneralDiagnosticsServer.ts:16-23` (Alias → 3; 3 angenommen; sonst die
`TestEventTriggerHandler`-Behaviors der Endpoints gefragt, `:25-36`; sonst `InvalidCommand` `:21`) und
`support/chip-testing/src/cluster/IcdTestEventServer.ts:15-20` (sechs ICD-Codes, dieselben Werte wie chip),
`:46-73` (Dispatch, unbekannt → `super.triggerTestEvent` `:73`).

## 4 DiagnosticLogs (#18)

`packages/node/src/behaviors/diagnostic-logs/` hat vier Dateien (64 Zeilen). `DiagnosticLogsServer.ts:14`:
`export class DiagnosticLogsServer extends DiagnosticLogsBehavior {}` — leer, generierter Platzhalter (`:7`).
`DiagnosticLogsBehavior.ts:17` ist `ClusterBehavior.for(DiagnosticLogs)` (generiert, `:7`). Es gibt **keine**
Log-Quelle, kein Delegate, keine State-Erweiterung, keine Konstruktor-Option und keine eigene überschreibbare
Methode; ein Einbetter kann nur das Kommando der generierten Basisklasse überschreiben (dessen Default-Verhalten in
`ClusterBehavior` **[U]**). `DiagnosticLogsClient.ts`, `index.ts` **[U]**. Was Go hier hat, ist damit *Ahead of
matter.js*; ob dafür schon eine Register-Zeile besteht **[U]**.

## Register-Zeile *Ahead of matter.js* (Trigger-Anmeldung je Server)

- **Marker:** `packages/node/src/behaviors/general-diagnostics/GeneralDiagnosticsServer.ts:231-233` — der einzige
  Hook, Default `InvalidCommand`; kein Behavior unter `packages/node/src` meldet Codes an (grep, §3).
- **Quelle des Verhaltens:** chip `src/app/TestEventTriggerDelegate.h:29-48` (Handler, Endpoint-Maske), `:75-95`
  (Liste, `last_error`, `AddHandler`); Statusabbildung `…/general-diagnostics-server/GeneralDiagnosticsCluster.cpp:119-130`;
  Codes und Handler je Cluster: Tabelle §3. Gespiegelt bleibt matter.js für Gate und Status
  (`GeneralDiagnosticsServer.ts:213-233`).
- **Beim Pin-Lift neu lesen:** ob ein Behavior `triggerTestEvent` überschreibt oder matter.js eine Handler-Liste
  bekommt (heute nur `support/chip-testing/…/TestGeneralDiagnosticsServer.ts:25-36`).
- Vorbehalt ClosureControl: die Codes stehen in chips Beispiel-App, nicht im Cluster-Server (§3) — die Quelle der
  Go-Anmeldung ist dort `examples/closure-app/…/ClosureControlEndpoint.cpp:35-51` plus die `TC_CLCTRL`-Fälle.

## ADR 0037 (Spec over matter.js)

**Greift nicht.** Voraussetzung ist ein Verstoß von matter.js gegen eine Pflichtanforderung, den ein CSA-Fall
prüft. Die geprüften Status (`Test_TC_DGGEN_2_3.yaml:77`, `:91`, `:105`) liefert matter.js genauso
(`GeneralDiagnosticsServer.ts:232`, `:218`, `:221` über `:107-111`) wie chip (`GeneralDiagnosticsCluster.cpp:129`,
`:125`). Für die Persistenz (#51) folgt Go matter.js, kein Konflikt gelesen. Spezifikationstext selbst **[U]**.
