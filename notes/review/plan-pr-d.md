# Plan PR D — Modell + Schnitt (Review-Welle, nach v0.36.1)

Stand 2026-12-08, Basis `main` @ f73e6b9e5 (v0.36.1). Inhalt (Owner-Schnitt `wave-plan.md:16`, §8 der Review):
**E14** (#50, #51, #52, #165, Keystore-Port aus B-O5 `wave-plan.md:220`), **E15** (#53), **E17** (#49, #60, #128, #133,
#138), **K1–K10** (K1 #4, K2 #30, K3 #8, K4 #25, K5 #13, K6, K7 #117, K8, K9 mit #119, K10 #5/#145).

Pins: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (`git -C ../matter.js rev-parse HEAD`, Arbeitsbaum sauber;
= `parity/schema.json` → `matter.sourceCommit` laut Auftrag, hier nicht gegen die Datei geprüft). connectedhomeip
`6170af8461b` (`git -C ../connectedhomeip rev-parse`); dass das Harness-Image denselben Commit trägt: **unverifiziert**.

Kernbefunde der Planung:

1. **K7 hat keine Untergrenze in der Referenz.** matter.js und chip kennen nur den Default 60 s, keine Prüfung (§1.1).
   „Unter der Untergrenze ablehnen" hat damit kein Objekt → Owner-Frage O2.
2. **#51 ist zur Hälfte gebaut.** `node/nonvolatile.go` persistiert schon jedes N-Attribut mit Schreibzugriff
   (Owner-Entscheidung 38); offen sind N-Attribute ohne Schreibzugriff (Kamera) und Server, die der Host montiert (§1.6).
3. **K10 ist zur Hälfte gebaut.** `controller.Trust` lehnt einen unbekannten Modus ab (`controller/open.go:94-99`);
   `attestation.Trust` nicht, und der Nullwert ist weiter `Development` (§1.6).
4. **Fünf offene Befunde außerhalb des Schnitts brechen dieselben Signaturen** wie ein PR-D-Brief (#3, #18, #20, #21,
   #36) → Owner-Frage O1.
5. `cluster/core/**` wird von sechs Briefs berührt; der Statusfehler-Sweep (#119) läuft deshalb allein am Ende (wie C7).

## 1. Faktennotiz

Gelesen am Pin, Funktionen bis zur Antwort bzw. zum Speichern. **[M]** = Mirror-Satz zulässig, **[U]** = unverifiziert.
Zeilen in Go-Kommentaren, die noch `db021da0` nennen, sind hier am Pin `db91886c` neu angegeben.

### 1.1 K7 — FailSafeExpiryLengthSeconds [M]

- matter.js `packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:37-48`: `initialize` setzt
  `failSafeExpiryLengthSeconds = 60` nur bei `undefined` (`:40-43`), `maxCumulativeFailsafeSeconds = 900` nur bei
  `undefined` (`:45-48`). Kein anderer Wert wird geprüft, angehoben oder abgelehnt.
- Schema: `packages/model/src/standard/elements/general-commissioning.element.ts:145` `FailSafeExpiryLengthSeconds`
  `uint16`, `conformance: "M"`, **kein** `constraint`; `:146` `MaxCumulativeFailsafeSeconds` `constraint: "desc"`. Die
  900 aus `:68` sind der Default des **Kommandofelds** `ArmFailSafe.ExpiryLengthSeconds`, nicht des Attributfelds — der
  heutige Go-Kommentar (`cluster/core/general_commissioning.go:277-281`) begründet die 900 mit dieser Zeile.
- `armFailSafe` (`:69-133`) liest `failSafeExpiryLengthSeconds` nie: gearmt/verlängert wird mit dem gesendeten Wert
  (`:90-95`, `:101-107`), 0 ohne gearmten Fail-Safe ist Erfolg ohne Wirkung (`:99`). Einzige weitere Leserin im Baum:
  der Commissioner, als Standard-Fail-Safe-Zeit (`packages/protocol/src/peer/ControllerCommissioningFlow.ts:905`).
- chip `src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:184-186`: beide Werte sind
  Compile-Zeit-Konstanten, `static_assert(MAX_CUMULATIVE >= EXPIRY_LENGTH)`; Defaults 60 und 900
  (`src/include/platform/CHIPDeviceConfig.h:313`, `:323`). Keine Untergrenze.
- „Spec-Untergrenze 60 s" (Go-Kommentar `:279`): **[U]**, keine Referenzzeile gefunden.
- Go: der Wert geht nur in das Attribut (`general_commissioning.go:305`, `:463`); ArmFailSafe begrenzt nicht damit
  (`:752-759`). Die Lücke ist registriert: `notes/parity/matter_behaviour_findings.md:240-248`.

### 1.2 K3 — Fail-Safe-Vorbedingung in AdministratorCommissioning [M]

- matter.js `.../administrator-commissioning/AdministratorCommissioningServer.ts`: `openCommissioningWindow` `:70-113`
  und `openBasicCommissioningWindow` `:116-127` rufen nach `#adminFabric()` (`:171-180`, PAKEParameterError ohne
  Fabric) `#assertNoCommissioningInProgress` (`:216-224`): erst `commissioner.isFailsafeArmed` → `BusyError`, dann
  `isAdministratorWindowOpen` → `BusyError`. Der `DeviceCommissioner` kommt aus `this.env` (`:77`, `:119`) — es gibt
  keinen Zustand „Probe nicht verdrahtet". `isFailsafeArmed` = `#failsafeContext !== undefined`
  (`packages/protocol/src/protocol/DeviceCommissioner.ts:201-203`).
- chip `src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:53` und `:94`:
  `VerifyOrReturnError(failSafeContext.IsFailSafeFullyDisarmed(), …kBusy)`; `failSafeContext` ist Pflichtteil von
  `mContext` (`:49`, `:88`).
- Go: `AdministratorCommissioningConfig.FailSafeArmed` „nil skips the check" (`cluster/core/administrator_commissioning.go:229-236`);
  `NewAdministratorCommissioning` prüft nichts (`:296-303`); nur `node/root.go:293` verdrahtet. Zweite Stelle derselben
  Form: `bridge/commissioning_window.go:766-771` (`checker != nil && …`).

### 1.3 E14 — Persistenz, Geheimhaltung, Trigger, Schlüssel

- **Persistenz [M].** `packages/node/src/behavior/supervision/RootSupervisor.ts:160-175` `persistentKeys`: jedes Element
  mit Qualität `nonvolatile`, dazu jedes Attribut mit Schreibzugriff oder fabric-scoped. `Datasource.ts:1651-1686`
  `#computeStoredChanges` sammelt je Commit die geänderten Felder aus `storeFields` (`:765`); Aufruf `:1444`, Übergabe
  an `store.set` `:1469` (die zwei Zeilen per grep, der Block dazwischen nicht gelesen). Beim Laden werden gespeicherte
  Schlüssel verworfen, die nicht mehr persistent sind (`:87-99`). Persistiert wird also **auch ohne Schreibzugriff**,
  wer immer ändert — der heutige Filter `a.Writable()` (`node/nonvolatile.go:215`) ist enger.
- **Geheimhaltung.** matter.js hat an dieser Stelle keine: `grep -rliE 'encrypt|sealed|cipher'` über
  `packages/general/src/storage`, `packages/nodejs/src/storage`, `packages/node/src/storage` ohne Treffer (Negativ-Grep,
  kein Beweis). Versiegelung ist Go-eigen (`store/seal.go`); **kein Mirror-Satz**. chip: nicht gelesen **[U]**.
- **Test-Event-Trigger.** matter.js: ein überschreibbarer Hook `triggerTestEvent`, Default `InvalidCommand`
  (`.../general-diagnostics/GeneralDiagnosticsServer.ts:225-233`); kein anderer Behavior nennt ihn (grep über
  `packages/node/src/behaviors`). chip: Handler-Liste — `TestEventTriggerHandler::HandleEventTrigger`
  (`src/app/TestEventTriggerDelegate.h:29`, `:41`), `HandleEventTriggers` iteriert sie (`:75-87`), `AddHandler`
  (`:90-94`). #52 folgt chip → Zeile im *Ahead of matter.js*-Register (Marker `GeneralDiagnosticsServer.ts:231-233`).
  Antwort von `HandleEventTriggers`, wenn kein Handler greift (`last_error`-Semantik `:77-87`): nur per grep **[U]**.
- **Betriebsschlüssel.** matter.js `packages/protocol/src/fabric/Fabric.ts:75` `#keyPair`, `sign` `:355-357` signiert
  im Prozess; keine Naht. chip `src/crypto/OperationalKeystore.h`: `NewOpKeypairForFabric` `:80`,
  `ActivateOpKeypairForFabric` `:102`, `CommitOpKeypairForFabric` `:120`, `RemoveOpKeypairForFabric` `:176`,
  `RevertPendingKeypair` `:188`, `SignWithOpKeypair` `:221` (Signaturzeilen; Semantik der Methoden nicht gelesen
  **[U]**). Keystore-Port folgt chip → Register *Ahead of matter.js* (Marker `Fabric.ts:75`).
- **K1 daneben [M].** `packages/protocol/src/certificate/kinds/OperationalBase.ts:99-106`: `notBefore` in der Zukunft
  wird nur geloggt (der `throw` ist auskommentiert), `notAfter` nicht geprüft. Go dokumentiert das schon
  (`secure/mattercert/verify.go:624-634`, dort noch `:95-102`).

### 1.4 E17 — BridgedDeviceBasicInformation [M]

`packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts`:

- Ein Behavior je Endpoint mit eigenem Zustand; `reachable` ist Zustand (`State.reachable = true`, `:129-132`), und der
  Server selbst emittiert `reachableChanged` aus `reachable$Changed` (`:37`, `:100-102`).
- „All attributes are optional except reachable" (`:20`). `uniqueId` wird erzeugt, wenn nicht gesetzt (`:39-43`,
  `BasicInformationServer.createUniqueId` 32 Zeichen, `BasicInformationServer.ts:161-169`), und persistiert
  (`enableUniqueIdPersistence`, Qualität `FN`, `:93-95` / `BasicInformationServer.ts:157-159`).
- `increaseConfigurationVersion(change?, context?)` `:61-91`: wirft, wenn `configurationVersion` nicht aktiviert ist
  (`:65-70`); erhöht per `nextConfigurationVersion` (Überlauf → 1, `BasicInformationServer.ts:144-146`); ohne geteilten
  Kontext erhöht es auch die Version der Bridge (`:79-88`). **Ein** Einstieg, adressiert über die Instanz.
- `#configurePart` `:111-125`: Elternteil muss Aggregator sein, DeviceType `BridgedNode` wird ergänzt.
- ProductName: `validateBasicInfoAttributes` (`:45`) nicht gelesen **[U]**; die Root-Defaults
  (`BasicInformationServer.ts:54-68`) gelten für den Root-Server, nicht belegt für den Bridged-Server.
- `devices/bridged-node.ts` / `aggregator.ts`: unter `packages/node/src/devices/` nicht vorhanden (nur
  `control-bridge.ts`); die Endpoint-Typen liegen unter `#endpoints/` (Import `:10-11`), nicht gelesen **[U]**.
- matter.js hat kein Gegenstück zu `DeviceAddress`/`ChannelAddress` oder einem Gruppierungsschlüssel: Go-eigene Form.

### 1.5 K10 / #145 — Vertrauensmodus [M, soweit vorhanden]

- `packages/protocol/src/dcl/DclCertificateService.ts:433-435`: `acceptsTestCertificates` =
  `acceptTestCertificates ?? fetchTestCertificates ?? false`. `packages/node/src/behavior/system/dcl/DclBehavior.ts:172`:
  `fetchTestCertificates = false`. Der ungesetzte Zustand vertraut den Test-Wurzeln **nicht**.
- Ohne Dienst: `packages/protocol/src/certificate/DeviceAttestationValidator.ts:359-366` — Warnung
  `DclServiceUnavailable`, PAA-, Ketten- und Revocation-Prüfung entfallen.
- Ein Enum mit unbekanntem Wert gibt es dort nicht (Booleans): der Teil „unbekannter Modus = Fehler" ist Go-eigen.

### 1.6 Gemessener Stand im Baum (Go @ f73e6b9e5)

| Punkt | Stand | Beleg |
| --- | --- | --- |
| K1 #4 | offen; `now` nur gespeichert | `secure/mattercert/verify.go:50`, `:53-61`, `:246-262`; drei Konstruktoren mit `ts` (`:246`, `:270`, `:288`) |
| #3 | offen; `rootPubKey[0]` im `Errorf` bei Länge 0 | `verify.go:247-248` |
| K2 #30 | offen; Zähler je Registrierung, Doku „hosts persist them" | `contract/matter.go:255`, `:366-369`, `:372-384`; Aufrufer nur Tests (`endpoint/host_measurement_kind_test.go:42`, `cluster/measurement/materializers_test.go:87`) |
| K3 #8 | offen | §1.2 |
| K4 #25 | offen; Globals, `EnableRotation`, `SetForTest` | `bootid/bootid.go:30-37`, `:79-94`; Leser `cluster/core/basic_information.go:708`, `endpoint/materialize.go:467`, `node/persist.go:308`, `node/factory_reset.go:157` |
| K5 #13 | offen; Paket-Map nach Store-Wert | `cluster/lock/keylock.go:21-63`, `doorlock_server.go:515-530`, `:569-581`; Port generiert: `cluster/spec/doorlock/server_gen.go:911-916` |
| K6 | offen; Seam ohne Aufrufer außerhalb `bridge` (19 Testzeilen) | `bridge/bridge.go:2701-2735`, `:2826-2833`; `CHANGELOG.md:1818` |
| K7 #117 | offen | `cluster/core/general_commissioning.go:276-292` |
| K8 | offen: 0018 `:222` („alias with a deprecation"), 0025 `:64`, `:91-92`, 0032 `:23`, `:110` (`bridge.Bridge.ConnectPeer` existiert nicht mehr — grep leer). Die Amendments vom 2026-12-07 (0018 `:236`, 0025 `:131`, 0026 `:208`, 0032 `:187`) decken diese Stellen nicht. 0006, 0016: nicht geprüft **[U]** | — |
| K9 | Prinzip 11 nennt 2, 5, 6, 8, 9 als unbewacht (`docs/adr/0026-architecture-principles.md:166-171`). Vorhanden: `script/quiescecheck` (5, Server mit Timern, ADR 0026 `:230`), `script/errprefix`, `script/slogkeys` (Inhalt nicht gelesen **[U]**). Kein Guard für 6. #119: 24 private Statusfehlertypen in `cluster/core` (grep `Err struct\|Error struct`), nicht neun | — |
| K10 #5/#145 | teilweise | `controller/attestation/trust.go:19` (`Development = iota`), `:57-72` (unbekannt → nil); `controller/open.go:94-99` (Fehler), `:96-97` (None → nil, nil); `controller/controller.go:438-439` (nil abgelehnt) |
| E14 #50 | offen; geschlossene Liste | `store/seal.go:296-322`, `store/settings.go:68-72`, Port `store/port.go:260-274` |
| E14 #165 | offen; Port ohne Signal und ohne `ctx` | `controller/client/store.go:19-39`, `controller/client/sqlstore/sqlstore.go:55-75` |
| E14 #51 | teilweise | `node/nonvolatile.go:77-96`, `:210-221`; Host-Persistenz `examples/reference-bridge/camera.go:243-261`, `:366-386`; `cluster/camera/doc.go:59-68` |
| E14 #52 | offen; ein Handler | `cluster/core/general_diagnostics.go:117-122`, `:778-792`; `examples/reference-bridge/control.go:485-505`, `main.go:258` |
| Keystore | offen; Schlüssel im Server erzeugt, roh im Record | `cluster/core/operational_credentials.go:2088-2099`, `store/fabric.go:84-86`, `:541` |
| E15 #53 | offen | `controller/camera/provider_route.go:50-71` (104 Z.), `provider_arguments.go` (736 Z.); Aufrufer `go-fabric-server/controllerapi/cmd_camera.go:285` |
| E17 #49 | offen | `endpoint/materialize.go:480-500` |
| E17 #128 | offen | `endpoint/spec.go:50-55`, `:78-82`; `device/options.go:43-47`; Fallback `endpoint/materialize.go:153-160` |
| E17 #60 | offen | `bridge/receive.go:934`, `:1209`, `:1275`, `:1316`; Fassade `node/aggregator.go:1677-1703` |
| E17 #133 | offen | `endpoint/materialize.go:261` (Server je Materialisierung), `bridge/receive.go:1050-1066` (Bridge emittiert und stößt die DataVersion an) |
| E17 #138 | offen | `endpoint/dispatcher.go:998-1000`, Aufrufe `:348`, `:445`, `:541`. „Privileg an anderer Instanz beurteilt": nicht nachverfolgt **[U]** |

### 1.7 Ohne Referenzanteil (kein Mirror-Satz)

K2 (Host-Registry), K4 (Salt-Rotation), K5 (Schlüsselerzeugung; der Satz „matter.js erzeugt 16 Bytes einmal",
`doorlock_server.go:566-567`, ist hier nicht nachgelesen **[U]**), K6, K8, K9, E15, Settings-Versiegelung,
Gruppierungsschlüssel.

## 2. Schnitt: 10 Briefs, 5 Wellen

Alle Implementierer Opus, je eigener Worktree, Integration lokal auf den Wellen-Branch, je Entscheidung ein Commit.
Kein `Deprecated:`, kein Weiterleitungsname, keine Attributionszeile. Fester Report. Jeder Brief: `make ci` (darin
`cover-check`, `reachability-check`, `apidiff-check`), vor dem PR `make ci-net`. `apidiff-check` verlangt je Bruch eine
Zeile unter `[Unreleased]` (`Makefile:132-134`). Neue Tests bewegen `reachability` und `cite-check` mit.

| Welle | Brief | Pfade (exklusiv) | hängt ab von |
| --- | --- | --- | --- |
| 1 | **D1 Kleine Brüche** (K1 +#3, K2, K10) | `secure/mattercert/**`, `contract/matter.go`, `cluster/measurement/**` (nur Registry-Aufrufer), `controller/attestation/**`, `controller/{open,controller,facade_types}.go`, `fabrictest/controller*.go`, `examples/reference-controller/**` | — |
| 1 | **D2 Commissioning-Vorbedingungen** (K3, K7) | `cluster/core/{administrator_commissioning,general_commissioning}*.go`, `node/root.go`, `bridge/commissioning_window.go` | O2 (nur K7) |
| 1 | **D3 Geheimnis am Wert** (E14: #50, #165 +#20, #36; K5 +#21) | `store/**`, `controller/client/{store,settings,record,icd,onboarding}.go`, `controller/client/sqlstore/**`, `controller/ca/**`, `cluster/lock/**`, `cluster/spec/doorlock/**` + `script/clustergen/**` (nur AuthStore), `cluster/jointfabric/datastore.go`, `cluster/core/{network_commissioning_wifi,operational_credentials_pending}.go`, `node/node.go` (nur der Rotating-ID-Schlüssel), `examples/reference-bridge/{tls,jointfabric}.go` | O1 |
| 1 | **D4 Kamera-Route** (E15) | `controller/camera/**`, `controller/client/json.go` | — |
| 2 | **D5 Bridged Device** (E17) | `endpoint/**`, `device/**`, `bridge/receive.go`, `cluster/core/bridged_device_basic_information*.go`, `node/{aggregator,persist,surface_stability}.go`, `examples/reference-bridge/main.go` | D2 (`node/root.go` integriert) |
| 2 | **D6 Keystore-Port** (B-O5) | `cluster/core/operational_credentials*.go`, `store/fabric.go`, `secure/sigma/**`, `secure/operational/**`, `node/security.go`, `contract/` (neuer Port) | D3 integriert |
| 3 | **D7 Knoten-Optionen** (K4, K6) | `bootid/**` (löschen), `cluster/core/basic_information.go`, `endpoint/materialize.go` (nur Salt `:460-470`), `node/{config,persist,factory_reset}.go`, `bridge/bridge.go` (PartsList `:2610-2840`), `cluster/core/descriptor.go` | D5 |
| 3 | **D8 Clusterzustand + Trigger** (E14: #51, #52 +#18) | `node/nonvolatile*.go`, `node/node.go`, `cluster/core/{general_diagnostics,diagnostic_logs}*.go`, `cluster/camera/**`, die Server mit Trigger-Codes (`cluster/**`, Liste aus `examples/reference-bridge/{control,fleet_energy_market}.go`), `examples/reference-bridge/{camera,control,fleet_energy_market}.go` | D5, O1 (#18) |
| 4 | **D9 Statusfehler + Guards** (K9, #119) | `cluster/core/**` (allein, per Skript), `script/<neue Guards>/**`, `Makefile`, `.github/workflows/ci.yml` | alles |
| 5 | **D10 Abschluss** (K8, ADRs, Register, CHANGELOG, Host-Issue) | `docs/**`, `notes/parity/**`, `notes/review/**`, `CHANGELOG.md`, `README.md`, Ratschen | alles |

Geteilte Dateien: `node/node.go` (D3 eine Konstante, dann D8); `endpoint/materialize.go` (D5, dann D7);
`cluster/core/operational_credentials_pending.go` (D3 die Schlüsseldeklaration, dann D6); `node/root.go` (D2, dann D5,
D8 nacheinander); `CHANGELOG.md` (jeder Brief eine Zeile, Konflikte bei der Integration).

### D1 Kleine Brüche (K1 + #3, K2, K10 mit #5/#145)

Lesen: §1.3 (K1), §1.5, §1.6; `docs/adr/0020-…md` Entscheidung 5.

1. **K1/#4:** `TimeSource`, `FixedTime` und der Parameter `ts` entfallen in allen drei Konstruktoren; der Typkommentar
   sagt, was geprüft wird, mit `OperationalBase.ts:99-106`. **#3** (Klasse a, O1): Längenprüfung vor dem Zugriff,
   Testfall nil/leer.
2. **K2/#30:** `RegisterMeasurementKind` nimmt die stabile ID des Hosts (A-K2); doppelte ID = Fehler; der Satz „hosts
   persist them" gilt dann.
3. **K10:** `TrustMode`-Nullwert ungültig (`iota + 1`), `attestation.Trust(...) (PAAStore, error)`, unbekannter Modus =
   Fehler; `None` liefert einen ausdrücklichen „ungeprüft"-Store (A-K10), den `controller.New` annimmt; `nil` bleibt
   `ErrConfiguration`; `fabrictest` und der Referenz-Controller setzen `Development` selbst.

Tests: `controller/attestation/trust_test.go`, `controller/trust_internal_test.go` (Nullwert, 99, None-Pfad bis zum
`DclServiceUnavailable`-Befund); `secure/mattercert` nil/leer; Registry doppelt/leer. Parity: K10 ein Fall gegen
`DclCertificateService.ts:433-435` (ungesetzt = keine Test-Wurzeln).
CHANGELOG-Bruch: **ja** (drei). Guards: apidiff, cover-check (`controller/attestation`, `secure/mattercert`), cite-check.

### D2 Commissioning-Vorbedingungen (K3 #8, K7 #117)

Lesen: §1.1, §1.2.

1. **K3:** `AdministratorCommissioningConfig.FailSafeArmed` Pflicht; `NewAdministratorCommissioning` lehnt `nil` mit
   eigenem Fehler ab (A-K3a). `bridge/commissioning_window.go:766-771`: derselbe Fail-open-Zweig fällt (A-K3b).
   Zitatzeilen im Kommentar auf den Pin (`:216-224`, `:171-180`).
2. **K7:** nach O2. Empfohlene Form: 0 → 60 (`GeneralCommissioningServer.ts:40-43`), jeder andere Wert wie gesetzt,
   `CumulativeFailSafeMaxSeconds < FailSafeMaxSeconds` = Konstruktionsfehler (chip `:186`) statt stiller Anhebung
   (`general_commissioning.go:290-292`). Schließt den Registereintrag `matter_behaviour_findings.md:240-248`.

Tests: Konstruktor ohne Probe; Busy bei gearmtem Fail-Safe (beide Kommandos, Reihenfolge Fabric → Busy → Parameter);
Parity-Fall BasicCommissioningInfo 60/900. CHANGELOG-Bruch: **ja** (K3), K7 `### Changed` (Wire-Wert 900 → 60).
Guards: apidiff, cover-check `cluster/core`; **Fixture-Lauf** (`chiptool.yml` mit `update_fixtures`) vor dem PR, weil
der Attributwert der Referenz-Bridge sich bewegt (`make surface` prüfen).

### D3 Geheimnis am Wert (E14: #50, #165; K5 #13)

Lesen: §1.3, §1.6; `store/seal.go:281-360`, `store/settings.go:54-170`, `controller/client/sqlstore/{sqlstore,seal}.go`,
ADR 0029, ADR 0026 Prinzip 7.

1. **#50:** der Settings-Port nimmt einen typisierten Schlüssel, der sagt, ob sein Wert ein Geheimnis ist (A-E14a);
   jedes Paket deklariert seine Schlüssel selbst; `sealedSettings`/`sealedSettingPrefixes` entfallen bis auf den
   Upgrade-Schritt für Altzeilen. Die Zeile bleibt Wahrheit beim Lesen: versiegelte Zeile über nicht-geheimen Schlüssel
   = Fehler, Klartext über versiegelte Zeile = abgelehnt. Hosts versiegeln damit eigene Schlüssel
   (`examples/reference-bridge/tls.go`, `jointfabric.go`).
2. **#165:** `client.Store` trägt dasselbe Signal am Wert; `sqlstore.isSecret` und die kopierten IDs entfallen. Klasse a
   (O1): **#20** `ctx` auf `client.Store` und `ca.SettingStore`; **#36** eigener Schlüsselraum statt
   Pseudo-Cluster-IDs — vorher den Report-Pfad lesen (Review: „nicht bis zum Ende verfolgt").
3. **K5:** atomares create-if-absent auf dem `AuthStore`-Port (generiert, `script/clustergen`); `keylock.go` entfällt;
   `by_design.md:5214` (Entscheidung 569) wird neu geschrieben. Klasse a (O1): **#21** der gespeicherte
   Background-Context in `doorlock_server.go:391`, `:430`, `:1029`.

Tests: jeder bisherige Seal-Test zieht mit (`TestSealedSettingsNameTheirSources` wird zur Liste der im Modul
deklarierten Geheimnisse; `TestSecretsAddedAfterV11ShipAnUpgradeStep` bleibt); Host-Schlüssel versiegelt/gelesen/ohne
Sealer; Altdatenbank; zwei Locks auf einem Store (`TestConcurrentLocksOnOneStoreShareOneCredentialKey`) ohne Paket-Map.
CHANGELOG-Bruch: **ja** (Settings-Port, `client.Store`, `AuthStore`). Guards: apidiff, cover-check `store`,
`controller/client/sqlstore`, `cluster/lock`; `go test ./script/clustergen/...`; die vier Nested-Module-Checks.

### D4 Kamera-Route (E15 #53)

Lesen: `controller/camera/{provider_route,provider_arguments,wire_names,errors}.go`, `controller/client/json.go:140-160`.

1. **Zuerst vermessen** (Sonnet, `read-e15-camera-json.md`): welche exportierten Bezeichner in `controller/camera` und
   `controller/client` matterjs-server-Vokabular tragen (JSON-Keys, Fehlercodes 7/8 und 102–106, Owner-Modell) — die
   Review nennt das „low, unverifiziert"; gemessen ist hier nur `Send` + `provider_arguments.go`.
2. `Provider.Send` entfällt; je Kommando eine typisierte Methode mit generiertem Request/Response (ProvideOffer,
   SolicitOffer, ProvideAnswer, ProvideIceCandidates). Was aus `provider_arguments.go` Modell-Prüfung ist, bleibt; was
   JSON-Namensabgleich ist, geht mit den `*_parity_matterjsserver_test.go`-Fällen in das Host-Issue.
3. Übergabe: Text des Issues für `go-fabric-server` (Warum, `file:line`, Port-Form, zu portierende Tests,
   Akzeptanz) — angelegt wird es in D10, kein Code dort aus dieser Welle.

CHANGELOG-Bruch: **ja**. Guards: apidiff, cover-check `controller/camera`, **testparity** (Fälle verlassen das Modul —
`make testparity-check`, Snapshot in demselben Commit), reachability.

### D5 Bridged Device (E17: #49, #60, #128, #133, #138)

Lesen: §1.4; `endpoint/{spec,materialize,dispatcher,surface}.go`, `bridge/receive.go:915-1066`, `:1199-1320`,
`cluster/core/bridged_device_basic_information.go`, `node/aggregator.go:1661-1710`, ADR 0018 Entscheidung 4, ADR 0016.

1. **#128/#49:** `Spec.DeviceAddress`/`ChannelAddress` entfallen; ein opaker Gruppierungsschlüssel (A-E17a), der den
   Draht nie erreicht; kein ProductName-Fallback (A-E17b); `renderSourceKey(key SourceKey)`, Zweige gelöscht — die
   persistierte Darstellung darf sich nicht ändern (Golden-Test vor/nach).
2. **#133:** ein langlebiger BDBI-Server je Gerät hält `reachable` und ConfigurationVersion und emittiert selbst
   (`…Server.ts:37`, `:100-102`); `Bridge.notifyReachable` und die drei Hooks entfallen.
3. **#60:** ein Einstieg je Operation, adressiert über den Gruppierungsschlüssel; die Kopplung an die Bridge-Version
   wie `:79-88`.
4. **#138:** die Fläche wird einmal je (Request, Endpoint) materialisiert; ACL-Urteil und Antwort an derselben Instanz.

Tests: Parity-Fälle zu `:37/:100-102`, `:61-91` (nicht aktiviert → Fehler; Überlauf; geteilte Änderung);
Dispatcher-Test „eine Materialisierung je Request"; Endpoint-Identität stabil; `-race`. CHANGELOG-Bruch: **ja**
(`endpoint.Spec`, `device.Options`, Bridge-Methoden). Guards: apidiff, cover-check `endpoint`, `bridge`, `cluster/core`;
reachability; `make surface` + **Fixture-Lauf**, wenn ProductName der Referenz-Bridge entfällt; `by_design`-Einträge
mit „rebuilt on every dispatch" neu lesen (Fable).

### D6 Keystore-Port (B-O5)

Lesen: §1.3; `plan-pr-b.md:86-94`, `:385-389`; `cluster/core/operational_credentials.go:2084-2099` und der
CSR/AddNOC/UpdateNOC/Fail-Safe-Pfad; `store/fabric.go:80-90`, `:415-545`; `secure/sigma/sigma.go:115-130`.

1. Ein Port für den Betriebsschlüssel nach chips `OperationalKeystore` (neu erzeugen mit CSR, aktivieren, committen,
   verwerfen, entfernen, signieren); Default-Implementierung = heutiges Verhalten über den Store (versiegelt wie heute).
2. `store.FabricRecord.PrivateKey` weicht der Form, die der Port vorgibt (A-KS); CASE signiert über `crypto.Signer`
   aus dem Port (E13-Form bleibt).
3. Register *Ahead of matter.js*: Marker `Fabric.ts:75`, Quelle `OperationalKeystore.h`.

Tests: Fail-Safe-Ablauf (CSR → AddNOC → Ablauf verwirft den Schlüssel; UpdateNOC → Ablauf stellt den alten wieder
her), Neustart mit ausstehendem Schlüssel, ein Test-Keystore ohne exportierbaren Schlüssel; chips Keystore-Tests als
Parity-Quelle (Pfad im Brief nachtragen **[U]**). CHANGELOG-Bruch: **ja**. Guards: apidiff, cover-check `store`,
`cluster/core`, `secure/*`; `make race`; chip-tool-Familien OPCREDS/CGEN vor dem PR.

### D7 Knoten-Optionen (K4 #25, K6)

1. **K4:** Rotation als Option je Knoten (`node.Config`), das Salt wird an `BasicInformation` und die Materialisierung
   übergeben; Paket `bootid` mit `SetForTest` entfällt (A-K4).
2. **K6:** `AttachRootPartsListProvider`, `AttachAggregatorPartsListProvider`, `PartsListProviderSetter` entfallen; die
   Bridge installiert ihre Live-Liste wie seit `CHANGELOG.md:1818`; `Descriptor.SetPartsListProvider` wird intern
   erreichbar (Seam-Form der Welle, kein Duck-Typing).

Tests: zwei Knoten in einem Prozess mit verschiedener Rotation; die 19 Override-Testzeilen entfallen oder prüfen die
Live-Liste. CHANGELOG-Bruch: **ja** (beide). Guards: apidiff, archcheck/docscheck (Paket entfällt, `README.md` §API
stability), cover-check `bridge`, reachability.

### D8 Clusterzustand + Trigger (E14: #51, #52; +#18)

Lesen: §1.3; `node/nonvolatile.go:40-100`, `:205-250`, `:501-630`; `cluster/camera/doc.go:59-68`;
`cluster/core/general_diagnostics.go:766-840`.

1. **#51:** der Persister nimmt jedes N-Attribut, nicht nur schreibbare (`RootSupervisor.ts:166`), und jeden Server,
   den das Modul gebaut hat — auch die Kamera-Server; `keptElsewhere` bleibt. Die Host-Persistenz in
   `examples/reference-bridge/camera.go` entfällt, `cluster/camera/doc.go` wird berichtigt.
2. **#52:** jeder Cluster-Server meldet seine Trigger selbst an (chip `TestEventTriggerDelegate.h:75-94`); der Host
   liefert nur den Enable-Key; die Codes verlassen `examples/`. Klasse a (O1): **#18** die Spätbindungs-Setter von
   GeneralDiagnostics und DiagnosticLogs in je eine Config, weil `EnableTestEventTriggers` ohnehin bricht.

Tests: Neustart stellt nicht schreibbare N-Attribute wieder her (Kamera, Chime); gekürzte/ungültige Altwerte
(`decodeNonVolatile`); Trigger je Server, unbekannter Code → `InvalidCommand` (`GeneralDiagnosticsServer.ts:231-233`);
chips Trigger-Fälle als Parity. CHANGELOG-Bruch: **ja** (#52, #18), #51 `### Changed`. Guards: apidiff, cover-check
`node`, `cluster/core`, `cluster/camera`; reachability; `make race`; quiescecheck.

### D9 Statusfehler + Guards (K9, #119) — allein, per Skript

1. **#119:** die privaten Statusfehlertypen in `cluster/core` (24 gemessen) werden `spec.Errorf`/`im`-Formen
   (ADR 0026 Prinzip 8); `%v` → `%w` an den zwei Stellen. Ein Skript mit geprüften Ankern; exportierte Sentinels
   (`ErrAdmCommBusy`, `bridge/commissioning_window.go:770`) bleiben mit `errors.Is` erreichbar.
2. **K9:** je Prinzip ein Guard in `make ci` und `ci.yml` (`TestMakeCIRunsWhatCIRuns`): 8 (kein zweiter Statustyp
   unter `cluster/**`), 9 (`slog.Default()` nur als nil-Default eines injizierten Loggers; heute 152 Treffer —
   Ratsche), 5 (über `quiescecheck` hinaus: #153–#155 laut Review), 6 (A-K9: als „nicht maschinell prüfbar" im ADR
   benannt, statt eines Schein-Guards), dazu die E21-Regel. ADR 0026 Prinzip 11 nennt danach nur, was wirklich offen ist.

CHANGELOG-Bruch: nein, sofern kein exportierter Fehlertyp fällt (apidiff zeigt es). Guards: alle; neue Guards mit
Negativfall im eigenen Test.

### D10 Abschluss

K8: Amendment-Notizen 0018 `:222`, 0025 `:64`/`:91-92`, 0032 `:23`/`:110`; 0006 und 0016 erst prüfen. ADR-Amendments
aus der Welle: 0018 Entscheidung 4 (E17, angekündigt `:267`), 0020 Entscheidung 5 (K10), 0026 Prinzip 7 (E14) und 11
(K9), 0029 (Schlüssel im Store). `by_design.md`: Register-Zeilen (Trigger, Keystore), Entscheidung 569 (K5),
BDBI-Einträge; `matter_behaviour_findings.md`: K7-Eintrag schließen. `findings-status.md` fortschreiben. CHANGELOG mit
Migration je Bruch; Guides (`docs/guides/*`), `README.md`. Host-Issue in `go-fabric-server` (E15) und
Migrations-Issues der Konsumenten (§6). Reference-Statements schreibt Opus aus Fables Faktennotiz; Fable liest einmal.

## 3. Sicherheitspfade — Fable-Read vor dem Merge

| Brief | Datei / Funktion | Frage |
| --- | --- | --- |
| D2 (K3) | `cluster/core/administrator_commissioning.go` Konstruktor und `MatterInvoke`; `bridge/commissioning_window.go` `OpenWindow` | kein Pfad mehr, auf dem die Vorbedingung übersprungen wird; Reihenfolge Fabric → Busy (Fail-Safe, dann Fenster) → Parameter wie `…Server.ts:70-97`, `:216-224`; Busy auch für OpenBasic (chip `:94`); kein Lock über die Probe |
| D2 (K7) | `NewGeneralCommissioning` | Attributwert = gesetzter Wert, 0 → 60; keine stille Anhebung mehr; Kumulativgrenze wirkt unverändert (`:752-775`) |
| D1 (K10) | `controller/attestation/{trust,validate,store}.go`, `controller/open.go`, `controller/controller.go` `checkRequired` | Nullwert und unbekannter Modus erreichen nie einen Store mit Test-Wurzeln und nie „kein Store"; `None` nur über die ausdrückliche Nennung; der „ungeprüft"-Pfad erzeugt den Befund wie `DeviceAttestationValidator.ts:359-366`; `validate.go:172-178` hat keinen stillen Durchfall mehr |
| D1 (K1) | `secure/mattercert/verify.go` | ohne `ts` ändert sich kein Prüfergebnis; der Kommentar behauptet nur, was `OperationalBase.ts:99-106` zeigt |
| D3 (E14) | `store/seal.go`, `store/settings.go`, jede Schlüsseldeklaration | jedes Geheimnis der alten Liste (`seal.go:296-309`) ist als geheim deklariert (Test als Beleg lesen); versiegelte Zeile nie als Klartext lesbar oder überschreibbar; AAD bindet weiter Tabelle/Spalte/Schlüssel; Upgrade einer Datenbank mit Klartext-Altzeilen; Verhalten ohne Sealer (`ErrNoSealer`) unverändert |
| D3 (#165, #36) | `controller/client/sqlstore/**`, `controller/client/{onboarding,icd}.go` | Setup-Passcode und ICD-Schlüssel bleiben versiegelt; ein Host-Store erhält das Signal; kein gemeldetes Attribut eines Geräts kann den neuen Schlüsselraum treffen |
| D3 (K5) | `cluster/lock/doorlock_server.go` `loadRecords`, `credentialKey` | zwei Server auf einem Store enden auf einem Schlüssel ohne Paket-Map; ein abgelehnter Start hinterlässt keinen Schlüssel (R4-store-4201); der Test-Decrypt beim Start bleibt |
| D6 | `cluster/core/operational_credentials*.go` CSR/AddNOC/UpdateNOC/Rollback, `store/fabric.go`, `secure/sigma` | Lebenszyklus gegen `OperationalKeystore.h` (Semantik dort lesen, §1.3 [U]); kein Fenster, in dem ein verworfener Schlüssel signiert oder ein committeter fehlt; der Schlüssel verlässt den Port nicht; Default-Verhalten byte-gleich zu heute |
| D5 (#138) | `endpoint/dispatcher.go` Read/Write/Invoke/Subscribe, `endpoint/materialize.go` | ACL-Urteil und Antwort an derselben Instanz; die einmal materialisierte Fläche überlebt keinen Request (kein veralteter Server nach Topologiewechsel); Wildcard- und konkrete Pfade gleich |
| D5 (#128) | `endpoint/materialize.go` BDBI-Aufbau | kein Host-Bezeichner auf dem Draht (ProductName, SerialNumber, UniqueID); UniqueID stabil wie zuvor |
| D8 (#52) | `cluster/core/general_diagnostics.go` | Enable-Key-Prüfung vor jedem Handler (`…Server.ts:213-229`); ohne Key kein Trigger |

Zusätzlich liest Fable jedes Zitat, das Grund für Verhalten ist (D2 beide, D5 BDBI, D8 Persistenzfilter), gegen §1.

## 4. Entscheidungen

### 4.1 Owner-Fragen (kritisch, als Wizard)

**O1 — Wächst PR D über den Owner-Schnitt hinaus?** (bricht den Wellenplan)
- **(Empfehlung) Ja, um genau die fünf Befunde der Klasse a:** #3 (in K1), #20 und #36 (in #165), #21 (in K5), #18
  (in #52). Beste Architektur: jede dieser Signaturen (`NewVerifier`, `client.Store`, `AuthStore`,
  `EnableTestEventTriggers`) bricht in PR D ohnehin; getrennt würde sie zweimal entworfen, zweimal von Fable gelesen
  und zweimal migriert. Kosten: D3 und D8 werden größer; #36 braucht vorher die Lektüre des Report-Pfads.
- Strikt der Owner-Schnitt; die fünf als Folge-PRs vor dem Tag. Kleinere Briefs, aber dieselben Ports brechen im
  selben Release zweimal — für Konsumenten unsichtbar, im Modul doppelte Arbeit.
- Zusätzlich die Gruppen B2–B4 (§5) in PR D. Nicht empfohlen: 23 weitere Befunde, PR nicht mehr prüfbar.

**O2 — K7: Was heißt „unter der Untergrenze ablehnen", wenn die Referenz keine Untergrenze hat?** (§1.1; die
angenommene K7-Entscheidung stand unter Fable-Vorbehalt)
- **(Empfehlung) matter.js spiegeln:** 0 → 60, jeder andere Wert wie gesetzt; abgelehnt wird nur die widersprüchliche
  Config (kumulativ < Einzelwert, chips `static_assert`). Beste Architektur: schließt die registrierte Lücke
  (`matter_behaviour_findings.md:240-248`), kein stilles Umschreiben mehr, keine erfundene Grenze. Wirkung: der
  Default auf dem Draht fällt von 900 auf 60.
- 0 → 60 und 1–59 ablehnen: strenger als beide Referenzen, braucht einen `by_design`-Eintrag ohne Referenzzeile.
- Default 900 behalten, darunter ablehnen: die Divergenz bleibt und wird zur Regel.

**Owner-Antwort (2026-12-08, Wizard):** O1 = Empfehlung — PR D wächst um genau #3, #18, #20, #21, #36 (Klasse a).
O2 = Empfehlung — K7 spiegelt matter.js: 0 → 60 s, jeder andere Wert wie gesetzt, abgelehnt wird nur kumulativ <
Einzelwert; Fixture-Lauf (`chiptool.yml` mit `update_fixtures`) vor dem PR. K7-Referenz vom Koordinator nachgelesen:
`GeneralCommissioningServer.ts:39-42` (60 s nur bei `undefined`), `general-commissioning.element.ts:68` (900 ist der
Default des Kommandofelds `ArmFailSafe.ExpiryLengthSeconds`), `:145` (Attributfeld ohne `constraint`).

### 4.2 Angenommene Entscheidungen

| Nr. | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| A-K2 | Form der stabilen ID | (a) String-Key des Hosts, Klasse daraus abgeleitet; (b) Host vergibt die Zahl; (c) Persistenzverbot | (a) | unabhängig von Registrierreihenfolge und Modulversion, kollisionsfrei per Fehler | Bruch von `RegisterMeasurementKind` |
| A-K3a | Probe fehlt | (a) Konstruktorfehler; (b) fail-closed zur Laufzeit (immer Busy) | (a) | E21-Regel der Welle: fehlende Pflicht scheitert bei der Konstruktion | gering |
| A-K3b | Fail-open-Zweig im Bridge-Fenster | (a) mit K3 schließen; (b) lassen | (a) | dieselbe Vorbedingung an zweiter Stelle; verschärft nur | gering |
| A-K4 | Wohin die Rotation | (a) `node.Config`-Option, Salt als Wert weitergereicht; (b) Paket behalten, Globals kapseln | (a) | zwei Knoten je Prozess; kein Test-Hook in der API | Bruch (Paket kommt nicht zurück) |
| A-K10 | Form von `None` | (a) ausdrücklicher „ungeprüft"-Store; (b) `nil` zulassen | (a) | `nil` bleibt der vergessene Wert und fail-closed; spiegelt „Dienst fehlt = Warnbefund" | Bruch von `Trust` |
| A-E14a | Geheimnis-Signal | (a) typisierter Schlüssel mit Geheim-Eigenschaft; (b) zweite Methodenfamilie `SetSecret…`; (c) exportiertes Prädikat | (a) | eine Form für Modul und Host, der Store kennt seine Konsumenten nicht mehr; (c) ließe die Liste bestehen | Bruch des Settings-Ports |
| A-E14b | Sicherung gegen vergessene Deklaration | (a) Test listet die Modul-Geheimnisse + Zeile ist Wahrheit beim Lesen; (b) Liste im Store als Untergrenze behalten | (a) | (b) wäre der Befund #50 | gering |
| A-E14c | Umfang #51 | (a) alle N-Attribute der vom Modul gebauten Server; (b) zusätzlich Host-Server über `Config.RootServers` | (a) | Entscheidung 38 bleibt: der Host hält, was er baut | additiv später |
| A-E14d | Trigger-Form | (a) optionale Server-Fähigkeit, vom Knoten eingesammelt (chip-Liste); (b) ein Handler wie matter.js | (a) | E14 angenommen; chip ist Autorität, wo matter.js offen lässt; Register-Zeile | Bruch von `EnableTestEventTriggers` |
| A-KS | Keystore: eigener Brief in PR D | (a) in PR D (B-O5); (b) eigener PR | (a) | Owner-Entscheidung B-O5; `store.FabricRecord` bricht nur einmal, zusammen mit D3 | hoch (Port ist API) |
| A-E15 | Schnitt des Umzugs | (a) Route + JSON-Abgleich gehen, Modellprüfung bleibt; (b) alles matterjs-server-Förmige | (a), (b) erst nach der Vermessung in D4 | ohne Messung kein Umfang | Folge-Issue |
| A-E17a | Gruppierungsschlüssel | (a) opaker, vergleichbarer Wert (`SourceKey`-artig), nie gerendert; (b) String | (a) | kein Host-Vokabular im Typ; kann nicht versehentlich auf den Draht | Bruch von `endpoint.Spec` |
| A-E17b | ProductName ohne Angabe des Hosts | (a) nicht servieren (`…Server.ts:20`); (b) Konstante „Bridged Device" | (a); Vorbehalt aufgelöst: `validateBasicInfoAttributes` liest ProductName nicht und setzt nichts, chip-Datenmodell `<optionalConform/>`, TC-BRBINFO-2.1 liest es nur hinter `attribute_guard` (`fact-pr-d-followup.md` §1) | matter.js: alles optional außer `reachable` | Wire-Änderung, Fixture |
| A-K9 | Prinzip 6 (Locks) | (a) als nicht maschinell prüfbar benennen, `make race` bleibt der Beleg; (b) heuristischer Guard | (a) | ein Guard, der die Regel nicht prüft, behauptet sie nur | gering |
| A-Seq | #119 allein am Ende | (a) Sweep nach allen `cluster/core`-Briefs; (b) je Brief mitziehen | (a) | sechs Briefs teilen das Paket; ein Skript, ein Review | — |
| A-E15 (Welle 1) | Umfang nach der Vermessung `read-e15-camera-json.md` | (a) Route + JSON-Abgleich; (b) dazu Owner-Modell, snake_case-Wertemengen, Fehlercodes, `wire_names.go` | (a); (b) als Folge-Kandidaten §5 | `Send` produktiv unbenutzt; (b) ist ein eigener Entwurf | Folge-PR |
| W1-D1a | Klasse aus der Host-ID (A-K2) | (a) FNV-1a 32, Bit 30; (b) SHA-256 gekürzt; (c) String-Klasse | (a) | stdlib, 32 bit, Kollision = Fehler | Bruch (Ableitung ist Vertrag) |
| W1-D1b | fehlendes `Materialize` | Panic / Fehler | Fehler | `RegisterMeasurementKind` gibt ohnehin `error` | gering |
| W1-D1c | Form von `Unchecked` | Variable / Funktion über unexportierten Typ | Funktion | nicht nachbaubar, per Typ erkennbar | gering |
| W1-D1d | `Validate` mit nil-Store | still / `ErrNoTrustStore` | `ErrNoTrustStore` | kein stiller Durchfall (§3) | Bruch |
| W1-D1e | `commissioner.New` mit nil-Attestation | annehmen / ablehnen | ablehnen — **Owner-Entscheidung 2026-12-08** (Wizard), `by_design` `BD-Matter-Attestation-TrustIsNamed` | folgt chip, `None` bleibt über `Unchecked()` erreichbar | gering |
| W1-D1f | `fabrictest`-Default | `TestStore()` / `Trust(Development)` mit DCL | `TestStore()` | schon ausdrücklich gesetzt | gering |
| W1-D2a | Bridge-Fenster ohne Probe (A-K3b) | Konstruktorfehler / fail-closed zur Laufzeit | Konstruktorfehler, `(*CommissioningWindow, error)` | dieselbe Regel wie A-K3a | gering |
| W1-D2b | Nullwert-Server/-Fenster | nur Konstruktorfehler / zusätzlich Busy | zusätzlich Busy | `&T{}` ist baubar; kein Pfad überspringt die Vorbedingung | gering |
| W1-D2c | Feldnamen K7 | behalten / matter.js-Namen | `FailSafeExpiryLengthSeconds`, `MaxCumulativeFailsafeSeconds` (Fable Q8) | Feld begrenzt nichts; ein Bruch statt zwei | Bruch |
| W1-D3a | Schlüsselform (A-E14a) | Interface mit zwei Arten / Struct / Flag | versiegeltes Interface `Setting`/`SecretSetting` | Art am Deklarationsort | Bruch aller Settings-Ports |
| W1-D3b | Klartext-Host-Geheimnis unter Sealer | strikt `ErrUnseal` / still übernehmen | strikt; einmalige Übernahme nur über `store.AdoptSecretSetting` (Fix-Runde 2, K7) | DB-Schreiber kann keinen Wert dauerhaft einschleusen (Fable §5a) | mittel |
| W1-D3c | v4-Down mit versiegelten Einträgen | verweigern / erlauben | verweigern (Test `TestV4DownRefusesSealedEntries`) | kein Verlust, kein Klartext | gering |
| W1-D3d | eigene Schreibvorgänge des Client-Knotens | ctx durch alle Helfer / `ownStoreIO` | `ownStoreIO` + `nolint:contextcheck` | ein abgebrochener Aufrufer schneidet keinen Zustand ab | mittel |
| W1-D3e | Schlüsselraum der Client-Einträge (#36) | eigener Typ / `store.SettingKey` | `store.SettingKey`, Tabelle `matter_client_entries` | ein Geheimnis-Signal im Modul | mittel |
| W1-D3f | v3-versiegelte Werte umziehen | SQL / `NewSealed` | `NewSealed` nach Canary-Prüfung, einmalig per `sqlstore.entries_moved` | AAD neu binden braucht den Schlüssel | gering |
| W1-D3g | ctx-Reichweite (#20) | nur Store-Methoden / auch Konstruktoren | auch Konstruktoren | jede Store-I/O hat einen Aufrufer-Context | Bruch |
| W1-F2a | `ca.SettingStore` mit eigenem Key (K3) | Modul-Upgrade / CHANGELOG + `AdoptSecretSetting` | CHANGELOG | nur der Host kennt die Geschichte seines Keys | gering |
| W1-F2b | `EraseNode` über unverschobenen v3-Werten | verweigern / löschen | löschen | Knoten entfernen muss ohne Sealer gehen | gering |
| W1-D4a | `client.ValueOf` | entfernen / behalten | behalten | go-fabric-server nutzt es; allgemeines Werkzeug | Bruch |
| W1-D4b | Ort der typisierten Kommandos | `Session` / `Provider` | `Provider` | rohe Route hat kein `*Session`; eine Form | Bruch |
| W1-D4c | Modellprüfung | je Feld handgeschrieben / TLV-Vertrag aus `wpdef.Definition` | TLV-Vertrag | neue Constraints wirken automatisch | intern |
| W2-D5a | Reichweite #128 (Faktnotiz `fact-pr-d-w2-d5.md`) | (a) nur ProductName; (b) jeder Go-Default ohne matter.js-Gegenstück: ProductName, ProductLabel aus `DeviceAddress`, VendorName, VendorID, ProductID | (b) | matter.js belegt nur `uniqueId` und `reachable` (`…Server.ts:41-43`, `:131`); `validateBasicInfoAttributes` setzt nichts | Wire-Änderung, Fixture |
| W2-D5b | UniqueID-Stabilität | (a) Golden-Test mit festem Salt, Ableitung unverändert, Salt-Umbau in D7; (b) jetzt persistieren wie matter.js (`FN`) | (a) | Salt gehört D7 (A-K4); ein Bruch der Ableitung statt zwei | gering |
| W2-D6a | Wiederholter CSRRequest im selben Fail-Safe | (a) dasselbe Paar wie matter.js (`FailsafeContext.ts:185`) und heute; (b) neues Paar wie chip (`OperationalKeystore.h:65`) | (a), Port-`New` einmal je Fail-Safe | Rangfolge: matter.js modelliert es; Default byte-gleich zu heute | gering |
| W2-D6b | Feldname im Plan | `store.FabricRecord.PrivateKey` existiert nicht | Ziel sind `store.IdentityRecord.PrivateKey` (`store/identity.go:30`) und `store.FabricCredentials.PrivateKey` (`store/fabric.go:86`) | Plan-Korrektur (Fable) | — |
| W2-D5c | VendorID-Prüfung am Bridged-Server, nachdem die Defaults entfallen (`fact-pr-d-w2-adr0037.md` §8) | (a) wie matter.js werfen (`basic-information-validators.ts:32-36`); (b) weiter nur warnen (`cluster/core/bridged_device_basic_information.go:344-350`) | (a) in D5 | gewöhnliche Parity-Lücke, der Fall prüft sie (`binfo_attributes_verification.py:145-147`); kein ADR-0037-Fall | gering |
| W2-D6c | Was „einmal je Fail-Safe" heißt (W2-D6a) | (a) je Fail-Safe-Kontext: nach `ArmFailSafe(0)` oder Ablauf erzeugt der nächste CSRRequest ein neues Paar; (b) je Fabric | (a), Akzeptanzkriterium + Port-Test | sonst scheitert `TC_OPCREDS_3_1.py:542-546` (`InvalidPublicKey`) | gering |
| W2-ADR0037 | Prüfung der Welle-2-Entscheidungen gegen ADR 0037 | — | keine greift; Register bleibt leer (`fact-pr-d-w2-adr0037.md`) | kein Pflichtattribut/-verhalten mit prüfendem Fall verletzt | — |
| W2-D5d | Form des Gruppierungsschlüssels (A-E17a) | `string` / Struct um `any` | Struct `endpoint.DeviceKey` mit `DeviceKeyOf[K comparable]`, Facade `device.Key`/`device.KeyOf` (revive: kein Stotterer); ohne Angabe der Schlüssel des `StableKey` | opak, nie gerendert, nicht serialisierbar | Bruch |
| W2-D5e | ConfigurationVersion servieren | immer / nur aktiviert | nur aktiviert (`Spec.ConfigurationVersion != 0`), `node` aktiviert mit max(persistiert, 1); Draht von `node` unverändert | optional (`fact-pr-d-w2-adr0037.md` §4), wie `BDBI.ts:65-70` | gering |
| W2-D5f | Ort des Gerätezustands | `endpointState` / `keyState` | `keyState` | wie Entscheidung 594; ein Server je Gerät | mittel |
| W2-D5g | Hooks (#133) | alle drei entfernen / Persistenz behalten | `OnNodeLabelWrite`, `HoldNodeLabel` entfallen, `SaveNodeLabel` bleibt als Persistenz-Port | ein abgelehnter Store muss den Write ablehnen | gering |
| W2-D6f | Fabric-Index bei `New` für AddNOC (D6 AD1) | `NoFabric`, `Activate` bindet / Index vorab reservieren | `NoFabric` | kein Eingriff in den Index-Zähler; Divergenz zu chip (`FT:1604-1608`), `by_design`-Kandidat D10 | gering |
| W2-D6g | Wiederholter CSRRequest mit anderem Ziel (AD2) | neues Paar / altes Paar | neues Paar (RevertPending, New) | Bindung bleibt konsistent; Abweichung von `FailsafeContext.ts:185` nur in diesem Randfall, `by_design` D10 | gering |
| W2-D6h | Wiederholter CSRRequest, CSR-Bytes (AD3) | neu signieren / gemerkte CSR | gemerkte CSR | `New` liefert Schlüssel und CSR in einem Aufruf (`OK.h:59-60`) | eine Port-Methode |
| W2-D6i | Commit-Reihenfolge (AD4) + W2-D6d | Store, dann Keystore; Keystore-Fehler → Fabric löschen wie chip `FabricTable.cpp:2064-2071` | so | matter.js ohne Naht → chip | gering |
| W2-D6j | `PrivateKey`-Felder (AD5, W2-D6e) | entfernen / leer erlauben | leer erlauben; Default-Keystore fail-closed bei leerer Zeile (Test) | kein DB-Formatbruch; Siegel unverändert (Fable-Read hält) | Bruch des `store.Port`-Vertrags |
| W2-D6k | Frühe NOC-Schlüsselprüfung (AD6) | im Server / nur `Activate` | beides | Statusreihenfolge unverändert | gering |
| W2-Fix | Befunde des Sicherheits-Reads `fact-pr-d-w2-security.md` | — | B1 (high) + B2–B6 in der Fix-Runde (`pr-d-w2-fix`); B7 → D10; B8 → §5.1 | Regel: lows in den Fix-PR | — |
| W3-D7a | Wo die Root-UniqueID rotiert | (a) Salt an `DeriveUniqueID`/`BasicInformationConfig`; (b) der Knoten rotiert den abgeleiteten Wert und pinnt nicht | (b), `rotatedUniqueID` in `node/persist.go` | `cluster/core` braucht keine Rotation, kein Bruch an `DeriveUniqueID`; Abweichung vom Plan-Satz „an BasicInformation übergeben" | Signaturbruch `DeriveUniqueID` |
| W3-D7b | Form der Option (A-K4) | bool / Salt-Wert / Quelle | `node.Config.RotateUniqueIDs bool`; Baustein `endpoint.Config.UniqueIDSalt [16]byte` | Fassade nennt die Absicht, der Baustein bleibt deterministisch testbar ohne Test-Hook | gering |
| W3-D7c | Seam für den PartsList-Provider (K6) | Setter öffentlich + Typ-Assertion / `internal/coreseam` / neuer Seam | `internal/coreseam.SetPartsListProvider`, Setter unexportiert; Bridge erkennt `*core.Descriptor` am Typ | ein Besitzer der PartsList; Descriptor fremder Typen bekommt keine Liste mehr (CHANGELOG) | Setter wieder exportieren |
| W3-D8a | Restore nicht schreibbarer N-Attribute (#51) | AttributeSetter / neues Interface / Initial neu bauen | `specserver.Restorer` (OnOff, Level, Color, AvStream, PushTransport) | Serverregeln (StartUp, ReferenceCount 0) brauchen einen Ort | Interface + 5 Impl. entfernen |
| W3-D8b | `ErrNotHeld` beim Restore | Fehler / Debug | Debug-Log, Wert gehört dem Port | Host-Port hält den Wert | Filter im Persister |
| W3-D8c | Konfigurations-/Topologie-Attribute vom Persister ausnehmen | persistieren / `keptElsewhere`(+`Clusters`) | ausnehmen (Liste im Report D8) | gespeicherter Wert würde Host-Konfiguration überschreiben; Fable prüft gegen matter.js (`fact-pr-d-w3-read.md`) | Einträge löschen |
| W3-D8d | StartUp-Regel nach Restore | nicht / erneut wie in `New` | erneut, wo `New` sie anwendet (nicht Bridged) | Reihenfolge wie Kaltstart; Fable prüft | gering |
| W3-D8e | Trigger, die beim Host bleiben | in Server / Host | generischer Code 3, ClosureControl beim Host; ICD-Codes exportiert, Host behandelt | chip hält sie in Beispiel-Apps, nicht im Cluster-Server (`fact-pr-d-w3-d8.md` §3) | gering |
| W3-D8f | Doppelte Codes | Fehler beim Aufbau / Listen-Semantik | Listen-Semantik: Server in Endpoint-Reihenfolge, dann Host; erstes nil gewinnt, sonst letzter Fehler | wie chip `TestEventTriggerDelegate.h:75-95` | gering |
| W3-D8g | #18 und #52 | zwei Commits / einer | ein Commit (geteilte `general_diagnostics.go`); `SetDeviceLoadProvider`, `SetMatterEventEmitter`, `SetEndpoint` bleiben (binden Späteres) | — | — |
| W3-Int | `node.Config.TestEventTriggers` | — | bei der Integration eingehängt (D7 hielt `node/config.go`), Referenz-Bridge setzt es im Compose vor `node.New` | — | — |
| W3-Fix | Befunde Fable-Read + Gegenlese (`fact-pr-d-w3-read.md`) | — | M1–M3, L1–L5, G1–G3, (a)–(c) umgesetzt; neue Register-Zeilen `BD-chip-TestEventTriggers-PerServer`, `BD-chip-DiagLogs-BDX` (ältere Lücke) | Regel: lows in den Fix-PR | — |
| W3-Fix2 | Fabric-scoped Einträge in `keptElsewhere` (Binding, GroupKeyMap, DefaultOTAProviders) | streichen / behalten | behalten | dokumentiert den eigenen Speicher, schützt falls F-Attribute je aufgenommen werden; Test nennt sie | drei Zeilen |
| W4-a | Umfang des #119-Sweeps | (a) nur `cluster/core` (Plan, 24); (b) ganz `cluster/**` | (b): 54 Typen (core 27, übrige 27), dazu `bridge.commWindowDurationInvalidErr`, `controller.invalidCommand` | Prinzip-8-Guard `script/statuscheck` startet ohne Ausnahmeliste; Welle allein, kein Pfadkonflikt; `bridge.invokeStatusError`, `node.peerStatusError` bleiben (Status des Peers) | Guard mit Ausnahmeliste |
| W4-b | Cluster-Status in der einen Form | Feld an `spec.StatusError` + `im.MatterClusterStatusError` `(uint8, bool)` / Dispatcher liest `*spec.StatusError` / zweiter Typ | Feld + `spec.ClusterErrorf`; Interface-Signatur bricht (CHANGELOG) | Dispatcher bleibt typagnostisch über `im`, ein Typ | weiterer Bruch in `im` |
| W4-c | `media.StatusError` | `contract.StatusError` / eigener Typ | `contract.StatusError` (Bruch, CHANGELOG) | Statustyp des Hosts, den der Dispatcher kennt | gering |
| W4-d | Exportierte AdmComm-Sentinels | Typ `error` / `im.StatusCodeError` behalten | behalten | kein API-Bruch, `errors.Is` erreichbar | gering |
| W4-e | `%v` → `%w` in `spec.Errorf` | überall `%w` / `.Error()` | `%w`, außer zwei sekundären Port-Fehlern (`camera/avstream.go`, `camera/provider.go`); ein Host-`contract.StatusError` in der Kette gewinnt nun (CHANGELOG); Fable prüft Sicherheitspfade (`fact-pr-d-w4-read.md`) | Fehlerkette erhalten (#119) | gering |
| W4-f | Prinzip 5: Guard | ADR-0036-Regel „jedes `Close` nimmt ctx" / engere Regel | `script/closecheck`: wer Goroutinen startet, nimmt ctx in `Close`; 22 Ausnahmen „gemessen, nicht gelesen" als Ratsche | ADR-0036-Regel hält am Baum nicht (10 von 80) | Guard verschärfen |
| W4-g | Prinzip 9 und E21 | Ratschen | `script/slogcheck` (6 begründete Ausnahmen; sieben Server bekommen `Logger`-Feld, additiv), `script/assertcheck` (anonyme Interfaces, 10 Ausnahmen „nicht gegen E21 gelesen") | ehrliche Marker statt geratener Gründe | — |
| W4-h | Make-Target | je Guard / gemeinsam | `make principles-check` in `ci:` und im vet-Job von `ci.yml` | ein Schritt | gering |
| W4-i | Fable-Read B1: `%w` lässt Host-`contract.StatusError` an fünf Sicherheitsstellen durch (ACL-Extension, UpdateNOC/UpdateFabricLabel, RemoveFabric, SignVIDVerificationRequest) | `%w` (Host-Status gewinnt) / FAILURE fest | FAILURE fest (`err.Error()` mit `%s`), Test; vier ältere durchlässige Stellen (`access_control.go:939`, `:1310`, `group_key_management.go:1429`, `:1470`) bleiben, Folgepunkt | frühere Entscheidung R2-P6-err-1027 (FAILURE bei Store-Fehler, wie chip) nicht still kippen | fünf Zeilen |
| W4-Fix-a | Freistehende Zitat-Absätze (Fable B3), deren Inhalt schon am Konstrukt steht | duplizieren / Helfer / streichen | streichen (opcreds-ConstraintError, `windowcovering_server.go`, Doppel `bridge/commissioning_window.go`); übrige an ihr Konstrukt verschoben; Drift-Ratsche 399 → 398 | keine neue Aussage, kein Doppel | drei Absätze |
| W4-Fix-b | Thermo-Absatz an zwei toten Typen | an einen Ort / teilen | geteilt auf `handleSetpointRaiseLower` und `assertSetpointWithinLimits` | jede Aussage an ihrem Konstrukt | gering |
| W4-i-b | Folge-PR W4-i (2026-12-09): welche Store-Fehler-Stellen auf ACL/GKM FAILURE fest, und in welcher Form | (a) nur die vier aus §5.3, `%s`; (b) alle Stellen mit Draht-Status, `%s`; (c) alle Stellen mit Draht-Status, `%w` über `storeFailure` (errors.Is erreicht die Ursache, errors.As nicht) | (c), auch für die fünf W4-i-Stellen | Fable-Read `fact-w4i-followup.md`: §5.3 zu eng (ACL `:1179`, GKM `:959`, `:971`, `:1371`, `:1391`, `:1486` fehlten), chip FAILURE an allen; `%s` brach neun `errors.Is`-Tests und umging die `%w`-Regel von statuscheck (ADR 0026 Prinzip 8); KeySetRead FAILURE statt chips NotFound → `BD-chip-KeySetReadStoreFailureIsFailure` | gering: eine Hilfsfunktion, Tests |
| W4-g-b | Folge-PR W4-g (2026-12-09): nur die sieben Server aus §5.3 mit Logger versorgen, oder die Klasse | (a) die sieben Stellen von Hand; (b) alle Stellen der Klasse plus Guard `script/loggercheck` (typgeprüft, Ausnahmen mit Grund, Liste schrumpft nur) | (b) | Messung (go/packages, alle Nicht-Test-Literale eines Structs mit `Logger *slog.Logger` ohne `Logger:`): 30 Literale, davon 21 echte Lücken über die sieben hinaus (ColorControl, WindowCovering, Thermostat über `DefaultThermostatConfig`, BDBI, UDP-Listener und FabricConfig im Controller, Test-Kits); ohne Guard kehrt die Lücke mit jedem neuen Server zurück. `LoadScenesState(data, persist)` → `(data, ScenesStateConfig)` als Bruch (0 Treffer in den vier Konsumenten) statt eines dritten Parameters: eine Form mit `NewScenesState` | gering: Guard löschen, Bruch zurück |
| FU-assert-a | Folge-PR assertcheck (2026-12-09): welche Form je anonymer Probe | (a) alles als benannte optionale Fähigkeit; (b) je Stelle: Methode des Ports, wo jeder Implementierer sie hat, benannte Fähigkeit, wo Implementierer sie zu Recht nicht haben, konkreter Typ, wo der Typ schon geprüft ist; (c) Ausnahmen mit Grund behalten | (b) | E21: was beim Fehlen still das Verhalten ändert, gehört ins Interface. `maxPayloadSize` ist Pflichtmitglied von matter.js `Channel` (`packages/general/src/net/Channel.ts:25-26` @db91886c); jeder Commissioning-`Channel` ist BLE (Doc `controller/commissioner/commissioner.go`); jeder Cluster-Server beschreibt sich. Handgeschriebene Server haben keine Stubs, nur OnOff/Level/Color nutzen Szenen, nur der Adapter meldet seine Verdrahtung: dort benannte Fähigkeit | mittel: zwei Brüche (`transport.Conn`, `commissioner.Channel`; 0 Treffer in den vier Konsumenten) zurücknehmen |
| FU-assert-b | `udp.Conn.MaxMessageSize`: welcher Wert | (a) `udp.MaxDatagramSize` (2048, was `Listener.Send` annimmt); (b) matter.js `MAX_UDP_MESSAGE_SIZE` (1232) | (a) | Dieselbe Bedeutung wie bei `tcp.Conn`/`btp.Conn` („das Größte, was Send annimmt"); `connMessageLimit` liest den Wert für UDP nicht (`Reliable()` false) | gering |
| FU-assert-c | `specserver.CommandImplementationReporter`: ein Interface für `Handles` und `UnimplementedMandatoryCommands` oder zwei | (a) eins; (b) zwei je Leser | (a) | Eine Fähigkeit (Implementierungsstand der Kommandos) eines Typs; ein Wrapper reicht beide weiter oder keine | gering |
| FU-b8-a | B8: Umfang der Sicht einer Subscription | (a) je Durchgang (Subscribe-Request mit Priming, jeder Report-Aufruf); (b) je Subscription-Leben; (c) je Engine-Tick über alle Subscriptions | (a) | (b) hielte Server über ein `Reassemble` hinaus (verletzt „keine Materialisierung überlebt den Request"); (c) bringt nichts und mischt Subjekte; ein Report ist ein Request-Äquivalent | gering |
| FU-b8-b | `handleSubscribeRequest`: die Sicht von `handleIMOpcode` (`bridge/receive.go` `requestDispatcher`) durchreichen oder eine eigene | (a) eigene; (b) durchreichen | (a) | Die Sicht ist lazy (die ungenutzte materialisiert nichts); 17 Testaufrufe rufen `handleSubscribeRequest` direkt und behalten so dieselbe Semantik | gering |
| FU-race-a | Folge-PR statuscheck-Race (2026-12-09): wie die typprüfenden Guards mit dem `go/types`-Race (golang/go#81122) umgehen | (a) nur `t.Parallel` in statuscheck entfernen; (b) eigener serieller Lader (Syntax laden, `go/types` selbst in Topo-Reihenfolge); (c) unter `-race` überspringen, ohne `-race` laufen sie in `principles-check`/`archcheck`/`test`/`cover-check` | (c), für die ganze Klasse (statuscheck, loggercheck, zwei archcheck-Tests) | Messung: Race liegt innerhalb eines `packages.Load` (refine-Goroutinen), (a) beseitigt ihn nicht; (b) wäre ein zweiter Lader ohne Mehrwert, die Guards sind statische Analysen ohne eigene Nebenläufigkeit, die der Detektor prüfen könnte; `GOMAXPROCS` greift nicht, `cpuLimit` wird beim Paket-Init gesetzt (`go/packages/packages.go:1366`) | gering: Skip entfernen, sobald der Fix in der Toolchain ist |
| FU-D6g-a | Test W2-D6g: Keystore des Tests | (a) Default-Keystore; (b) Host-Keystore `opaqueKeystore`, der `New` bei anhängigem Schlüssel für anderes Ziel ablehnt | (b) | der strenge Keystore macht das `RevertPending` vor `New` beobachtbar (ohne es scheitert der CSRRequest), wie chips Default-Keystore (`PS.cpp:205-209` laut `fact-pr-d-w5.md`) | gering |
| FU-close-a | closecheck: unbegrenztes Warten von `CommissionerControl.Close` auf den Host | nicht warten / `Close(ctx) error` | `Close(ctx) error`, im Node als `ErrStopIncomplete` gemeldet | ADR 0026 Prinzip 5; `node.Stop` hat den ctx schon; 0 Konsumenten-Treffer (loom 62595cf98, ha2fabric 67e3fc0bf, ui 316c50c1d, server 0a18d3704) | gering: eine Aufrufstelle |
| FU-close-b | topology.Service, discovery.Service, controller/ble.Channel: ctx an `Close`? | Signatur ändern / intern warten | intern warten, Signatur bleibt | jedes Warten endet an einem Cancel, den das Modul hält (Life-ctx, `ended`, Life); `Channel.Close() error` ist der `exchange.Channel`-Port | mittel, falls später ein ctx gewünscht Überholt durch FU-739-a bis -e (#739), soweit es `controller/ble.Channel` und `exchange.Manager` betrifft. |
| FU-close-c | `exchange.Manager`: `Close()` neben `Shutdown(ctx)` | zusammenlegen zu `Close(ctx)` / beide lassen | beide, mit Grund in der Ausnahmeliste | Zusammenlegen zieht den ganzen `exchange.Channel`-Port (BLE-Channel, `tcp.Conn`, Commissioner) mit; **Owner 2026-12-09 (Wizard): Issue nach v0.37.0, #739** | gering Überholt durch FU-739-a bis -e (#739), soweit es `controller/ble.Channel` und `exchange.Manager` betrifft. |
| FU-close-d | `im/subscription.Manager.Close(id)` | umbenennen / lassen | lassen, mit Grund | kein Lebenszyklus-Close (beendet eine Subscription); Umbenennen nur, um dem Guard auszuweichen | gering |
| FU-close-e | `client/interaction.Interaction`/`Subscription`: `Close` wartet nicht auf seine Goroutinen | jetzt warten / nach Fable-Read | nicht warten, wie matter.js (Fable-Schlussread `fact-pr-d-followup.md` Nachtrag 2: `ClientSubscription.close` wartet nicht, `ClientInteraction.close` nur auf Interaktionen); Ausnahme mit Grund | Warten würde einen Close aus dem eigenen Loop (`ActiveChanged`) oder einem `Closed`-Callback blockieren; über matter.js hinaus warten brächte nur diese Risiken | gering |
| FU-739-a | #739: was ein `Close(ctx)` am `exchange.Channel`-Port bei abgelaufenem ctx tut | (a) erst freigeben, dann begrenzt warten; (b) bei abgelaufenem ctx sofort zurück, ohne Freigabe | (a): jede Freigabe (Sitzungen, Kanäle, Life, GATT) vor dem Warten; ein abgeschnittenes Warten gibt einen Fehler, der ctx' Fehler wrappt (`ble.Channel` mit dem Freigabefehler per `errors.Join`), nil, wenn nichts mehr lief | Muster `internal/serverlife.Life.Close` (`internal/serverlife/serverlife.go:141`), wie schon `Shutdown(ctx)`; `client/exchange/manager.go:762`, `controller/ble/channel.go:701-746` | gering |
| FU-739-b | `tcp.Conn.Close(ctx)`: auf Leser und Handler warten? | begrenzt auf `served` warten / nicht warten | nicht warten, ctx unbenutzt; `Conn.Wait(ctx)` bleibt das Warten | ein Handler schließt seine eigene Verbindung (`closeChannelIfLast` `client/exchange/channel.go:191`, `bridge.closeConnRoute` `bridge/conn.go:509`): ein Warten dort hinge bis zum ctx-Ende; `transport/tcp/conn.go:293` | gering: Warten nachrüsten bräuchte eine Handler-Erkennung |
| FU-739-c | welcher ctx an den Aufrufstellen ohne eigenen | `context.Background()` überall / der nächstliegende ctx | der nächstliegende: Manager `closeAll` den von `Close`, `closeChannelIfLast` `m.lifetime`; Peer-Versuch `local`/`ctx` (`client/peer/connection.go:1450,1470,1606`); Commissioner der von `Commission` (`closePASE` bekommt ctx, `commissioner.go:388,484`) und `pctx` für den Manager eines verlorenen Kanals (`:524`); `pair_race.go:130` `unbounded`; Background nur, wo nicht gewartet wird (`bridge/conn.go:509`) oder vorher unbegrenzt gewartet wurde (Renegotiation-Fehler `controller/ble/channel.go:455`) | die Freigabe hängt nicht am ctx, nur das Warten; ein ctx, der den Aufrufer begrenzt, begrenzt auch sein Schließen | gering |
| FU-739-d | Ergebnis von `exchange.Manager.Close` bei abgelaufenem ctx und nichts mehr laufend (`select` wählt zufällig) | zufällig lassen / Zähler | Zähler `running` neben der WaitGroup (`startWorkLocked`, `manager.go:795`): nichts laufend → nil, deterministisch; `ble.Channel`s `waitDone` prüft `done` zuerst | ein Rückgabewert, der vom Scheduler abhängt, ist kein Vertrag; ein Kanal-Watcher, der gerade endet, kann weiter ctx' Fehler liefern (Test erlaubt beides, prüft die Freigabe) | gering |
| FU-739-e | `commissioner.Channel.Close` mitziehen? | ja / nein | ja, `Close(ctx) error` | der Port, den `ble.Channel` für den Commissioner erfüllt (Issue: „the commissioner's channel“); zwei `Close`-Formen am selben Typ wären die Inkonsistenz, die #739 behebt | gering |
| FU-739-f | Review F1: `ble.Channel.close` wartete in `mgr.Close(ctx)` auf Handler, bevor BTP-Sitzung und GATT freigegeben waren — ein in Host-Code blockierter Handler hielt Link und `Closed` bei unbegrenztem ctx | (a) `mgr.Close` mit abgelaufenem ctx als Freigabe, dann erneut zum Warten; (b) Freigabe ohne Warten über die Einweg-Naht `internal/exchangeseam` | (b): `exchangeseam.ReleaseManager` = `(*Manager).closeAll` (`client/exchange/seam.go`), in `controller/ble/seam.go` einmal typgeprüft; `close` gibt Manager, BTP-Sitzung (C2-Unsubscribe) und GATT frei, schließt `Closed`, dann `mgr.Close(ctx)` (wiederholt `closeAll` als No-op: `Session.closeWith` prüft `closed`, Sitzungen sind vergessen, `cancelLifetime` idempotent; BLE-Manager hat keine angehängten Kanäle) | keine neue öffentliche API, keine geparkte Hilfs-Goroutine wie bei (a); dasselbe Nahtmuster wie die CASE-Hooks (`client/handshake/seam.go`); Test `TestCloseReleasesBeforeItWaitsForAHandler`, mit alter Reihenfolge rot | gering: Naht entfernen, Reihenfolge zurück |
| FU-739-g | Review F2/F3: Windows-`SendMulticast` — Tabellenlesen je Schnittstelle, prozessweiter Mutex über `WriteTo`, `IPV6_MULTICAST_IF` bleibt auf der letzten Schnittstelle | Mutex prozessweit lassen und dokumentieren / je Socket | je Socket: `Listener.mcast multicastSender`, je Plattform ein Typ (`multicast_send_{unix,windows}.go`; unix leer, die Methode benutzt das Feld, also kein `unused`); eine `net.Interfaces()`-Lesung je Aufruf → Indexmenge, fehlender Index weiter abgelehnt; Sperre über die ganze Schleife eines Aufrufs; danach `SetMulticastInterface(nil)` → Index 0 (x/net `sockopt_posix.go` `setMulticastInterface`), Fehler verworfen | kein `Listener.Send` an eine Multicast-Adresse im Modul (grep: Gruppen gehen über `SendMulticast`, `groups/sender.go:325`); zwei Listener blockieren sich nicht mehr | gering |
| FU-flake-a | Flakes `TestCommissionerControlClose`, `TestManagerRestartQuery…Parity` | Test / Code | CommissionerControl: Code (`approve` prüft `c.ctx.Err()` nach dem select; 5/48000 → 0/48000); updates: Test (wartet auf ersten Fortschritt; 10/24000 → 0/24000) | Ursachen gelesen, unter Last (8× parallel, `-cpu 1,4`) gemessen | gering |
| FU-115-a | #115-Rest: öffentliches `ScenesState.ForgetFabric` ohne Rückgabe, `MatterDropFabric` gibt nil | (a) nur intern `forgetFabric` → `error`, öffentlich unverändert; (b) `ForgetFabric` gibt `error` (Bruch vor 1.0, ohne Alias) | (b) (Koordinator); dazu `ensureLoaded`/`store()` → `error`, Ursache in `MatterStart` an `errScenesNotLoaded` gewrappt, Dekodierfehler/abgelehnte Folgeänderung Warn, abgelehntes Kommando Error; Draht-Status unverändert | ein öffentlicher Weg, der Persistenz anstößt, meldet ihr Scheitern wie `contract.FabricScopedState` (`contract/fabric.go:35-37`); matter.js loggt Commit-Fehler, chip loggt die Fabric-Entfernung (`fact-pr-d-followup.md` §3) | gering: Signatur zurück, keine Konsumenten-Treffer |
| FU-seal-a | Marker `store.secret_sealed:` über den Settings-Port schreib-/löschbar (Sicherheitspfad, Verschärfung) | (a) nur Doku; (b) Präfix reserviert, Marker geht nur mit seinem Wert, Übernahme als transaktionale `*Store`-Fähigkeit | (b): `checkSettingWrite` verweigert das Präfix (`errReservedSetting` „reserved for the store"), `DeleteSettings`/`DeleteSettingsWithPrefix` löschen den Marker mit dem Wert in derselben Transaktion und sparen ihn sonst aus, `store.SecretAdopter` / `Store.AdoptSecret` in einer Transaktion (schließt „not one transaction"); `AdoptSecretSetting` unreleased, CHANGELOG ergänzt | Empfehlung `fact-pr-d-followup.md` §2; drei Probe-Abläufe als Regressionstests, auf altem Code rot | gering: Präfix wieder freigeben; `AdoptSecret` intern machen |
| FU-seal-b | Fable-Sicherheitsread des Markers (`fact-pr-d-followup.md` Nachtrag 3): Freigabe; M1 (SQLITE_BUSY bei gleichzeitiger Übernahme, fail-closed), N1–N4 | beheben / als Folge-Issue | alle behoben: Schreibsperre vor dem Lesen wie `createSetting` (Gegenprobe rot: „database is locked“), reservierte Namen in `AdoptSecret` verweigert, Tests ergänzt (Reset-Semantik gepinnt, Kanarienvogel am richtigen Store, `SecretSetting`-Schreiben des Markers), Doku/CHANGELOG zum Wrapper, Kommentar entwirrt | Sicherheitspfad, kleiner Aufwand; Folge-Issue wäre ein weiterer PR | gering |
| W5-a | Code-Folgepunkte der Wellen (Store-Fehler-Stellen W4-i, closecheck-/assertcheck-Ausnahmen, Logger an 7 Server, #115-Rest, B8) | in D10 / Folge-PRs vor dem Release | Folge-PRs vor dem Release, Liste §5.3 | D10 hat nur Doku-Pfade (§2); die Store-Fehler-Stellen sind Sicherheitspfad und brauchen eigenen Fable-Read | gering |
| W5-b | Wo der Keystore-Port architektonisch festgehalten wird | Amendment ADR 0029 (Plan) / neues ADR 0038 / nur by_design | neues ADR 0038 + Register-Zeile + `BD-chip-OperationalKeystore-Port`; 0029 bekommt nur das ICD-Schlüssel-Amendment | ADR 0029 ist der ICD-ADR (`fact-pr-d-w5.md` §8); ein neuer öffentlicher Port nach chip ist eine nicht-triviale Divergenz (CLAUDE.md Workflow 4) | ADR zurückziehen |
| W5-c | CHANGELOG-Gliederung (D10a) | flach / `####` je Brief unter Changed, Entfernungen unter Removed | `####` je Brief | Stil von v0.36.0; apidiff wertet `####` nicht als Abschnitt | gering |
| W5-d | Fixture-Lauf vor dem Doku-Abschluss | danach / parallel | parallel — **Owner 2026-12-09 (Wizard)**: Branch gepusht, `chiptool.yml` `update_fixtures=true` Run 48283669954 @98b22dcfe | D10 bewegt die Fläche nicht | — |
| W5-e | PR + Host-Issues | — | **Owner 2026-12-09 (Wizard)**: Entwurfs-PR und Host-Issues nach grünen Guards und Fable-Read | — | — |
| W5-i | Ausführung W5-d/W5-e | — | Fixtures übernommen (0988b30bf; nur BDBI 0x01–0x04/0x0E aus den PICS, BRBINFO/2.1 +10 übersprungene Schritte); Entwurfs-PR #734; Host-Issues SukramJ/openccu-loom#1244, thingfabric/go-fabric-server#129, thingfabric/go-fabric-ui#116, SukramJ/go-hamapping#71 (go-ha2fabric nur über go-hamapping) | — | — |
| W5-f | Status des matter.js-Testfalls `ConfigurationVersionTest.ts` im testparity-Register (D10b) | `partial` / `ported` | `ported` (`register.json:3598`, Ratsche 185/1003) | letzter fehlender Fall portiert; `partial` ohne missing lehnt das Register ab | gering |
| W5-g | Ort der ADR-Amendments 2026-12-09 (D10a/D10b) | am Satz / am Dateiende | eigener Abschnitt am Dateiende; 0018 trägt zwei (K8, Entscheidung 4) | Form der Amendments vom 2026-12-07 | gering |
| W5-h | Fable-Gegenread D10b (`fact-pr-d-w5.md` §Gegenread): M1, M2, L3, L4 | — | umgesetzt (ADR 0038 „Than connectedhomeip" ohne die falsche CSR-Aussage; Dateinamen an nackten Zeilenzitaten in ADR 0018 und by_design; Schluss in der Register-Zeile gekennzeichnet). L1/L2 (`at db91886c` anhängen) nicht umgesetzt | Repo-Konvention: Zitate am Pin tragen kein Etikett, nur fremde Pins (`citecheckOffPinRatchet`, Lehre #729) | fünf Kommentare |

## 5. Der Rest der offenen Befunde (93 von 112 offen/teilweise)

Quelle: `findings-status.md` (Sonnet-Erstlesung). Am Code nachgelesen sind hier nur #3, #20, #21, #36 und der
PR-D-Umfang; die Zuordnung der übrigen stützt sich auf Titel und Rest-Spalte — **unverifiziert**.
Kriterium §6 der Review: in die Welle gehört, was dieselben Signaturen ein zweites Mal brechen würde.

| Klasse | Gruppe | Befunde | Begründung |
| --- | --- | --- | --- |
| **a** in PR D | dieselben Signaturen wie ein Brief | #3 (D1), #20, #36 (D3), #21 (D3), #18 (D8) | O1 |
| **b** Folge-PR vor dem Release | B1 Robustheit (Welle D, nicht brechend, je kleiner PR mit Test) | #10, #12, #16, #107, #112, #113, #115, #118, #146, #147, #148, #149, #155, #157, #158, #177 | unabhängig; Fable vor Merge: #12, #107, #112, #146, #177 |
| **b** | B2 Löschen ohne Aufrufer (Welle B, Teil 1) | #56, #57, #58, #65, #69, #74, #75, #76, #79, #141, #175 | brechend ohne Migration; Konsumenten-Grep vorher wiederholen |
| **b** | B3 `ctx` und Fehler, Rest (Welle C) | #2, #7, #9, #15, #24, #152 | eine Regel (E7); mit dem Release migrieren die Konsumenten einmal |
| **b** | B4 Seam-Rest (E21-Klasse) | #27, #77, #94, #142, #169, #170 | dieselbe Regel wie PR 1/2, je eine Tür |
| **c** später | C1 Typ- und Generator-Welle (Welle A, Rest) | #26, #28, #29, #31, #33, #34, #38, #40, #41, #43, #45, #46, #47, #48, #102, #103, #104, #106, #124, #125, #127, #161, #162, #163 | eigene Welle: `script/clustergen` ist die Engstelle, #127 mit `go-fabric-ui` |
| **c** | C2 Doppelformen (Welle B, Teil 2) | #73, #81, #82, #89, #93, #99, #139, #143 | je eine Formentscheidung, teils Sicherheitspfad (#73, #93, #143) |
| **c** | C3 Struktur (Welle E / PR E) | #61, #67, #72, #84, #101 | nicht brechend, bewusst zuletzt (E4) |
| **c** | C4 ohne Wellen- oder E-Zuordnung | #17, #19, #23, #35, #37, #39, #44, #71, #80, #87, #91, #105 | brauchen erst eine Entscheidung (Brief an Fable), dann Zuordnung |

Hinweis: #31 (typisierter IM-Status in `contract`, C1) berührt dieselben Aufrufstellen wie D9, aber nicht dieselbe
Signatur — D9 schreibt die Stellen so, dass #31 ein Typwechsel bleibt.

### 5.1 Nachträge aus Welle 1 (2026-12-08)

- **E15 Variante (b), Folge-Kandidat** (D4-Report): Owner-Modell `controller/camera/session.go:64-65`, `:182`,
  `service.go:141-148`, `:446`, `:465`, `:484`, `provider_route.go:123`, `session.go:29`, `field_ranges.go:197`;
  snake_case-Wertemengen `errors.go:24,:66,:76,:135,:214`, `manager_session.go:20`, `manager.go:47`, `types.go:214`;
  Fehlercode-Kommentare 7/8/102–106 `errors.go:15`, `field_ranges.go:162,178`, `manager.go:627`, `doc.go:36`;
  `wire_names.go:106-162`. Zeilen am Stand pr-d-d4 @19b3dc860.
- **D10:** `by_design` `BD-Matter-CertValidityNotEnforced` (keine Uhr mehr), `docs/guides/testing-in-process.md:157`
  (`attestation.Unchecked()`), `findings-status.md` #3/#4/#5/#13/#20/#21/#30/#36/#50/#53/#117/#145/#165/#8 schließen,
  `matter_behaviour_findings_closed.md` für K7 (28c6890a5), weitere `db021da0`-Zitate
  `cluster/core/administrator_commissioning.go:70,:81,:227`, Host-Issue E15 aus `issue-e15-server.md`, loom-Tests
  auf `store.Setting(…)`/`SecretSetting(…)`.
- **Flake-Kandidat** (Fix-Runde 1, einmal unter race): `controller/internal/updates`
  `TestManagerRestartQuerySuppressesOnlyAQueuedUpdateParity/suppresses_no_startUp…`; `-count=20` grün.
- **Offene Referenzfragen** (Fable, [U]): ob `extend` in `GeneralCommissioningServer.ts` klemmt; welche matter.js-Version
  matterjs-server `0bd06f2` auflöst (`listCheck`, Eintragsgrenze).

### 5.2 Nachträge aus Welle 2 (2026-12-09)

- **B8 / #138 Subscribe** (`fact-pr-d-w2-security.md`): `bridge/receive.go:832`, `bridge/subscribe.go:404-445` materialisieren
  weiter je Aufruf — Folge-Issue vor dem Release (unverändert zu vorher, keine Sicherheitsfolge).
- **D10:** Register *Ahead of matter.js* Keystore (Marker `Fabric.ts:75`, `:355-357`, `:172` @ db91886c; Quelle
  `OperationalKeystore.h:28-249`, Parity `TestPersistentStorageOpKeyStore.cpp:139-306`) und der überholte Satz
  `by_design.md:4638-4640` (B7); `by_design`-Kandidaten W2-D6f, W2-D6g, Pending-Persistenz des Default-Keystores ab
  AddNOC/UpdateNOC (chip nur RAM, `PS.cpp:262`, `:297-303`); `BD-Matter-BridgedDevice-ConfigurationVersionAlwaysServed`
  schließen/ersetzen; „rebuilt on every dispatch" `by_design.md:1432`, `BD-chip-ElectricalEnergy-CumulativeEventOnChange`
  neu lesen; alte Pin-Zitate `FailsafeContext.ts:176-185 at db021da0` in `operational_credentials.go:320`,
  `operational_credentials_test.go:390`, `operational_credentials_parity_test.go:814`,
  `operational_credentials_expiry_race_test.go:152`; Docs zum Keystore-Port.
- **Fixture-Lauf (K7 + D5):** `make surface` — jeder BDBI-Endpoint der Referenz-Bridge verliert 0x01–0x04, 0x0E;
  `chiptool.yml update_fixtures` braucht Push → vor dem PR mit Owner-Freigabe; dazu chip-tool-Familien OPCREDS/CGEN (D6).
- **Host-Issue:** go-fabric-server `bridgeapi/declare.go:57-58`, `:73-74`, `:201`, `:225`, `commands.go:508`,
  `inprocess_test.go:386` (D5); Host-`store.Port` muss leeren `PrivateKey` annehmen (D6).
- **Offene Referenzfragen** [U]: Schema-Default ConfigurationVersion = 1 am Bridged-Endpoint; Event bei Anfangswert
  `reachable: false`.
- **Flake-Kandidat** (Guards @c6d3d73fd, einmal in `make ci`/cover-check): `cluster/core` `TestCommissionerControlClose`
  (`commissioner_control_test.go:351`, „a result after Close"); Datei von Welle 2 unberührt; `-count=50` und `-race -count=30`
  grün. Vermutlich überholt das Ergebnis der Freigabe `Close` — Folge-Issue vor dem Release.
- **Nachlese-Ergebnis:** N1 (Reseal, `openColumn`), H2, N2 (typed-nil-Signer) behoben; H1 (`break`) bleibt, Fable
  einverstanden; Nebenwirkung strenger: versiegelter leerer `epoch_key0` → `errMalformedKey` (`store/groupkeys.go:358-375`, [U]
  nicht gemessen).

### 5.3 Folge-Issues vor dem Release (D10, 2026-12-09)

Zeilen am Branch `pr-d-d10a` (Basis e148bc3bc) nachgelesen; nur Liste, kein Code.

- **Durchlässige Store-Fehler auf Sicherheitspfaden (W4-i):** vier ältere Stellen reichen einen Host-`contract.StatusError`
  aus dem Store weiter, wo FAILURE gelten soll (R2-P6-err-1027): `cluster/core/access_control.go:942`
  (`spec.Errorf(FAILURE, "%w", …list fabrics…)`), `:1317` (`settleOwedClear`, Extension-Write), dazu `:1326`
  (`persistExtension`, ohne `spec.Errorf`); `cluster/core/group_key_management.go:1428` (KeySetRead), `:1469` und
  `:1472` (KeySetRemove). Entscheidung wie W4-i: FAILURE fest, `%s` statt `%w`, Test je Stelle.
  **Erledigt** (Branch `followup-w4i-store-failure`, Entscheidung W4-i-b): alle elf ACL-/GKM-Stellen mit Draht-Status
  plus die fünf W4-i-Stellen über `storeFailure` (`cluster/core/store_failure.go`); GKM `:868`/`:880` ohne Draht-Status.
- **closecheck-Ausnahmen (22)** `script/closecheck/closecheck_test.go:51-72`, alle mit dem Marker `unread` (`:46`):
  je Typ lesen, ob `Close` auf seine Goroutinen wartet; dann Grund eintragen oder `Close(ctx)` (ADR 0026 Prinzip 5).
- **assertcheck-Ausnahmen (10)** `script/assertcheck/assertcheck_test.go:62-71`, Marker `unread` (`:50`): je Stelle
  gegen E21 lesen; Grund eintragen oder benannte Fähigkeit.
  **Erledigt** (Branch `fu-assert-b8`, Entscheidungen FU-assert-a bis -c): alle zehn ohne Ausnahme, die Liste ist leer —
  Methode im Port (`transport.Conn.MaxMessageSize`, `commissioner.Channel.PeripheralAddress`,
  `paritytest.OneCommitSetter.MatterDescribe`), benannte Fähigkeit (`bridge.DescriptorResolutionReporter`,
  `specserver.CommandImplementationReporter` für zwei Stellen, `onoff.ScenesSetter`, `inflight.Carrier`,
  `contract.ClusterDataVersion`) oder der konkrete Typ (`closeConnRoute`: `*tcp.Conn`, schon vorher geprüft).
- **Logger nicht weitergereicht (W4-g):** **Erledigt** (Branch `followup-w4g-logger`, Entscheidung W4-g-b): alle Stellen der Klasse, Guard `script/loggercheck` in `make principles-check`, ADR 0026 Prinzip 9 ergänzt. Ursprünglich: die sieben Server mit neuem `Logger`-Feld werden ohne Logger gebaut —
  `device/defaults_declared.go:124` (pump), `:147` (valve), `:323` (alarm), `device/defaults_appliance.go:203`
  (ThermostatUI), `device/defaults.go:545` (lock), `device/defaults_ports.go:70` (fan),
  `cluster/core/scenes_management.go:277` (ScenesState; `endpoint/types.go:1030` reicht seinen Logger, dieser Pfad nicht).
- **#115-Rest:** `cluster/core/scenes_management.go` — Lade-/Speicherfehler (ensureLoaded, store() nur bool),
  `MatterDropFabric` gibt nil (Zeilen laut `findings-status.md` #115, am Branch nicht einzeln nachgelesen **[U]**).
  **Erledigt** (Branch `followup-statuscheck-d6g`, Entscheidung FU-115-a): `ensureLoaded`/`store()` geben `error`,
  `MatterStart` wrappt die Ursache, `MatterDropFabric` und `ScenesState.ForgetFabric` geben sie zurück, Dekodierfehler
  geloggt; Tests `scenes_management_errors_test.go` (`fact-pr-d-followup.md` §3).
- **B8 / #138 Subscribe:** Priming und Reports materialisieren je Aufruf über `b.Dispatcher()`
  (`bridge/subscribe.go:404`, `:424`, `:445-446`); Read/Write/Invoke gehen über `requestDispatcher` →
  `TopologyDispatcher.ForRequest` (`bridge/receive.go:1080-1084`). `findings-status.md` #138 steht auf teilweise.
  **Erledigt** (Branch `fu-assert-b8`, Entscheidungen FU-b8-a, FU-b8-b): eine Sicht je Durchgang — Subscribe-Request mit
  Priming, Wiederaufbau-Priming, Attribut-, Ereignis- und Flush-Report; #138 erledigt.
- **Flake-Kandidaten:** `controller/internal/updates/provider_attempts_parity_matterjs_test.go:247`
  `TestManagerRestartQuerySuppressesOnlyAQueuedUpdateParity` (§5.1); `cluster/core/commissioner_control_test.go:351`
  `TestCommissionerControlClose` „a result after Close" (§5.2).
  Dazu `fabrictest` `TestRunValueOfAnAbandonedFn`: rot auf ci.yml @92045e806 (Run 48357456583, linux/race: „runValue = [1 2 3],
  … ErrWaited"), lokal 0/300. Ursache gelesen: `Run`s `defer cancel()` weckt das aufgegebene fn, das vor `runValue`s `select`
  in `out` schreiben kann. **Erledigt** (Branch `followup-statuscheck-d6g`): `Site.run` meldet `finished`, `runValue`
  entscheidet darauf statt auf den Kanal.
- **Marker `store.secret_sealed:` nicht reserviert:** `store/secret_adopt.go:16` (`settingSecretSealedPrefix`); der
  Settings-Port verweigert nur `store.seal_canary` (`store/settings.go:139`, `store/seal.go:817`), ein Host kann
  `store.Setting("store.secret_sealed:<name>")` schreiben oder löschen; dass das Löschen die einmalige Übernahme
  erneut öffnet, ist gefolgert, nicht getestet **[U]**.
  **Erledigt** (Branch `followup-statuscheck-d6g`, Entscheidung FU-seal-a): per Probe bestätigt (`fact-pr-d-followup.md`
  §2); Präfix reserviert, Marker geht nur mit seinem Wert, Übernahme transaktional (`Store.AdoptSecret`); Regressionstests
  `store/secret_adopt_mark_test.go`, auf dem alten Code rot.
- **Testüberschrift K6:** `bridge/bridge_hooks_test.go:159` nennt noch `AttachRootPartsListProvider` (Kommentar). **Erledigt** (Branch `followup-w4g-logger`): Überschrift „AttachRootClusters / the live PartsLists“.

- **Flake-Kandidat** (D10b, einmal in `make ci`/race @327ae73d4): `script/statuscheck` `TestOneStatusType` — DATA RACE,
  beide Stacks in `go/types` bzw. im Package-Loader von `golang.org/x/tools` (errgroup); `-race -count=3` danach grün.
  Ob der Guard Typinformation über Goroutinen teilt, ist nicht gelesen [U].
  **Erledigt** (Branch `followup-statuscheck-d6g`, Entscheidung FU-race-a): gemessen ein Race in `go/types` selbst —
  `Checker.isComplete` liest `Named.fromRHS` ohne Lock (`go/types/cycles.go:122` @go1.27.4), `Named.unpack` schreibt es
  unter `n.mu` (`named.go:244`), beide Goroutinen aus `packages.(*loader).refine` (D10b-Log und Reproduktion 1 von 40
  `-count`, gleicher Stack); Upstream golang/go#81122 (laut Suchtreffer offen, nicht gelesen [U]). Der Guard teilt nichts.
  Alle typprüfenden Guard-Tests (statuscheck, loggercheck, archcheck `TestAliasesOnlyInFacadePackages`,
  `TestFacadeSignaturesNameNoLowerType`) überspringen unter `-race` (`skipTypeCheckUnderRace`, `race_on/off_test.go`);
  ohne `-race` laufen sie in `principles-check`, `archcheck`, `test`, `cover-check`. Bei jedem Toolchain-Lift neu lesen.
- **Test-Lücke W2-D6g** (D10b): kein Test für „CSRRequest mit anderem Ziel zieht ein neues Paar"; `BD-chip-OperationalKeystore-Port` sagt das.
  **Erledigt** (Branch `followup-statuscheck-d6g`, Entscheidung FU-D6g-a): `TestOpcredsKeystore_CSRForAnotherTargetDrawsANewPair`
  (UpdateNOC → AddNOC → AddNOC → UpdateNOC, dann UpdateNOC über das letzte Paar); Gegenprobe mit matter.js' „ein Paar je
  Kontext“ im Server rot. by_design-Zeile „no test of its own“ ersetzt.
- **Zitat-Reste** (D10b ausgelassen): `general_commissioning.go:~775` ohne Pin-Etikett; `store/icd_cipher.go:26` `IcdManagementServer.ts:787-791` (Notiz `fact-pr-d-w5.md` §8: `:777-792`, icdKeys `:790-791`).
  **Erledigt** (Branch `followup-statuscheck-d6g`): Texte nach `fact-pr-d-followup.md` §4 — Pins `at db91886c` /
  `at 6170af84`, `FailSafeContext.cpp:112-120`, `:106-133` mit „ArmFailSafe starts … at :115"; der unbelegte Satz
  „chip returns FAILSAFE_REQUIRED_ERROR via StatusCode" gestrichen, matter.js-Satz auf `MatterFlowError` →
  BusyWithOtherAdmin (`GCS.ts:122-129`) beschränkt; `icd_cipher.go` `:788-792`.

## Pfadinventar PR D

Format wie PR C; Verzeichnis = ganzes Paket samt Tests; was nur einem geänderten Aufruf folgt, nennt der Compiler.

- secure/mattercert/ — ändern — D1
- contract/matter.go — ändern — D1
- cluster/measurement/ — ändern (Registry-Aufrufer) — D1
- endpoint/host_measurement_kind_test.go, endpoint/review2_c3_test.go — ändern — D1
- controller/attestation/ — ändern — D1
- controller/open.go, controller/controller.go, controller/facade_types.go, controller/trust_internal_test.go — ändern — D1
- fabrictest/controller*.go, examples/reference-controller/ — ändern — D1
- cluster/core/administrator_commissioning*.go, cluster/core/general_commissioning*.go — ändern — D2 (dann D9)
- node/root.go — ändern — D2, D5, D8
- bridge/commissioning_window.go — ändern — D2
- store/ — ändern — D3 (`store/fabric.go` dann D6)
- controller/client/{store,settings,record,icd,onboarding}.go, controller/client/sqlstore/ — ändern — D3
- controller/ca/ — ändern — D3
- cluster/lock/ — ändern (`keylock.go` löschen) — D3
- cluster/spec/doorlock/, script/clustergen/ — ändern/regenerieren — D3
- cluster/jointfabric/datastore.go, cluster/core/network_commissioning_wifi.go, cluster/core/operational_credentials_pending.go — ändern — D3
- examples/reference-bridge/{tls,jointfabric}.go — ändern — D3
- controller/camera/ — ändern (`provider_route.go`, Teile von `provider_arguments.go` löschen) — D4
- controller/client/json.go — ändern — D4
- endpoint/ — ändern — D5 (`materialize.go` dann D7)
- device/ — ändern — D5
- bridge/receive.go — ändern — D5
- cluster/core/bridged_device_basic_information*.go — ändern — D5
- node/{aggregator,persist,surface_stability}.go — ändern — D5 (`persist.go` dann D7)
- examples/reference-bridge/main.go — ändern — D5, D8
- cluster/core/operational_credentials*.go, cluster/core/vid_verification.go — ändern — D6
- secure/sigma/, secure/operational/, node/security.go — ändern — D6
- contract/ (Keystore-Port) — neu — D6
- bootid/ — löschen — D7
- cluster/core/basic_information.go, cluster/core/descriptor.go — ändern — D7
- node/{config,factory_reset}.go — ändern — D7
- bridge/bridge.go — ändern — D7
- node/nonvolatile*.go, node/node.go — ändern — D8 (`node.go` vorher D3)
- cluster/core/{general_diagnostics,diagnostic_logs}*.go — ändern — D8
- cluster/camera/ — ändern — D8
- examples/reference-bridge/{camera,control,fleet_energy_market}.go — ändern — D8
- cluster/core/ — ändern (Sweep) — D9
- script/<Guards>/, Makefile, .github/workflows/ci.yml — neu/ändern — D9
- docs/adr/{0006,0016,0018,0020,0025,0026,0029,0032}-*.md, docs/guides/, README.md — ändern — D10
- notes/parity/{by_design,matter_behaviour_findings}.md, notes/review/{findings-status,wave-plan}.md — ändern — D10
- CHANGELOG.md, script/coverfloor/floors.go, script/reachability/inventory.json, Zitat- und Testparity-Snapshots — jeder Brief

## 6. Konsumenten-Wirkung

Grep über `*.go` (ohne `vendor`, `.claude/`), nur gezählt, nichts migriert. Gelesen an: **openccu-loom** 62595cf9
(Branch `docs/ha-loom-backend-current`, go-fabric v0.34.0), **go-ha2fabric** 67e3fc0 (`main`, v0.36.0), **go-fabric-ui**
316c50c (`main`, v0.34.0), **go-fabric-server** 0a18d37 (`main`, v0.36.1). loom und ui stehen vor der v0.36-Migration;
ihre Treffer können sich dabei verschieben. Die loom-Zahlen einzelner Muster enthalten eigene Bezeichner des Hosts
(`DeviceAddress`, `AuthStore`), deshalb sind unten nur die nachgelesenen Stellen genannt.

| Brief | Bezeichner | loom | ha2fabric | ui | server |
| --- | --- | --- | --- | --- | --- |
| D1 K1 | `mattercert.TimeSource/FixedTime/NewVerifier` | 0 im Code (1 Kommentar `cmd/openccu-loom/daemon_matter_crypto_paths_test.go:11`) | 0 | 0 | 0 |
| D1 K2 | `RegisterMeasurementKind` | 0 | 0 | 0 | 0 |
| D1 K10 | `TrustMode`, `ParseTrustMode`, `attestation.None/Development` | 0 | 0 | 0 | `internal/daemon/run.go:1106-1112` |
| D2 K3/K7 | `FailSafeArmed` (Config), `FailSafeMaxSeconds` | 0 | 0 | 0 (1 Testname) | 0 |
| D3 #50 | `store.NewSealed/Sealer` (bleiben), `SetSetting/GetSetting…` | `cmd/openccu-loom/matter_seal.go:43`, `matter_seal_cli.go` (12 Zeilen Settings-Aufrufe, nicht einzeln gelesen) | 0 | 0 | `internal/sealfile/sealfile.go:9,26` (nur `Sealer`) |
| D3 #165 | `client.Store`, `sqlstore.` | 0 | 0 | 0 | 0 |
| D3 K5 | `lockdef.AuthStore`, `SettingDoorLockCredentialKey` | 0 (die 36 Treffer sind loom-eigenes `AuthStore`; go-fabric-Bezug nicht gefunden, nicht jede Zeile gelesen) | 0 | 0 | 0 |
| D4 E15 | `Provider.Send` | 0 | 0 (`*camera.Provider`-Signale bleiben: `internal/camera/camera.go:229-237`) | 0 | `controllerapi/cmd_camera.go:281-285`, `cmd_interact.go:399` |
| D5 E17 | `Spec/Options.DeviceAddress`, `ChannelAddress` | `internal/north/matteradapter/reconciler.go:174` | 0 | 0 | `bridgeapi/declare.go:57-58,73-74,201,225`, `bridgeapi/commands.go:508,527-533`, `client/bridge.go:141-142` |
| D5 E17 | `IncreaseConfigurationVersions` (Fassade), `BridgedBasicInformation` | `reconciler.go:601`, `:146` | 0 | 0 | 0 (`SetReachable` der Geräte: `bridgeapi/declare.go:243`, `commands.go:544`) |
| D5 E17 | `SourceKey/StableKey` (bleiben; nur zur Kontrolle) | 790 | 42 | 7 | 19 |
| D6 | `store.FabricRecord` (Feld `PrivateKey`), `sigma.Identity` | nur Tests, die `matterstore.FabricRecord{…}` bauen (z. B. `cmd/openccu-loom/daemon_matter_acl_wiring_test.go:73`, `daemon_error_paths_test.go:237`; erste 4 Treffer gelesen) | 0 | 0 | 0 |
| D7 K4 | `bootid.` | `cmd/openccu-loom/daemon_matter.go:437` (`EnableRotation`), `internal/north/matteradapter/topology_golden_test.go:535` | 0 | 0 | 0 |
| D7 K6 | `…PartsListProvider` | 0 | 0 | 0 | 0 |
| D8 #52 | `EnableTestEventTriggers`, `TestEventTriggerHandler` | 0 | 0 | 0 | 0 |

Größte Wirkung: **go-fabric-server** (E15 — das Host-Issue; E17 — die JSON-Felder `device_address`/`channel_address`
sind dessen Protokoll und brauchen dort eine eigene Entscheidung; K10) und **openccu-loom** (E17, K4, Settings-Port).
go-fabric-ui: kein Treffer. go-ha2fabric: kein Treffer auf einen brechenden Bezeichner.
