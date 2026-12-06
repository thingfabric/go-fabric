# Plan PR C — Formen (Welle v0.36.0)

Stand 2026-12-06, Basis `typed-ids-and-seams` @ 9c9b19856 (PR A #715, nicht gemergt). Inhalt (Owner, §8 der Review):
**E1, E2, E5, E9, E12, E16, E19, E20**. #705–#709 sind mit v0.35.0 erledigt und nicht Teil dieses Plans; E16/E20 bauen
auf deren Formen in `controller/softwareupdate` auf (`ConsentStore`, versiegelte Check-Policy, `StoreFrom`,
`AllowLocalImages` — `notes/review/fact-ota-705-709.md`): sie bleiben, wie sie sind.

Pins: matter.js `db91886cbe742f28d2d6ae513dfc33988436bf02` (`parity/schema.json` → `matter.sourceCommit`; `../matter.js`
steht darauf, Arbeitsbaum sauber). connectedhomeip `6170af84` (Checkout; als Harness-Commit nur über die Zitate in
`internal/chiptool/blecases_test.go:86` belegt, nicht gegen das Image geprüft — **unverifiziert**). chip wurde für
diesen Plan nicht gelesen: kein Brief trägt eine chip-Aussage.

Kernbefund der Planung: **PR C ist nicht als Ganzes parallel zu PR B fahrbar.** E9 fasst jeden Server unter `cluster/**`
an, B/E11 (ein `MatterWrite`, `Describe()`) und B/E7 (`ctx`) ebenso; E2 und B/Establishing teilen
`secure/operational/manager.go` und `node/security.go`; E12/E20 und B/Observer-Abos teilen die Hook-Setter in
`cluster/core` und `internal/facadeseam`; #55 steht in E2 **und** in E21 (B). Deshalb der Schnitt in §2 und Frage O1/O2.

## 1. Faktennotiz

Einzige Quelle für Referenzaussagen. matter.js-Zeilen am Pin `db91886c`, Pfade unter `../matter.js/packages/`.
Was hier nicht steht, wird nicht als „Mirrors"/„as matter.js" geschrieben, sondern gemeldet.

### 1.1 Identify (E9, #137)

- `node/src/behaviors/identify/IdentifyServer.ts:37-40`: `initialize()` setzt `identifyType = None` **nur wenn
  `state.identifyType === undefined`** — der Wert ist Konfiguration des Verhaltens, None ist der Default.
- `model/src/standard/elements/identify.element.ts:22`: `IdentifyType`, id 0x1, `access: "R V"`, `conformance: "M"`,
  `constraint: "desc"` — nicht schreibbar über den Draht. Enum ab `:34`: None 0, LightOutput 1, VisibleIndicator 2,
  AudibleBeep 3 (`:35-38`); weitere Werte nicht gelesen (**unverifiziert**; aus `cluster/spec/identify` nehmen).
- `IdentifyServer.ts:130-132` `identify()` schreibt `state.identifyTime`; `:134-139` `triggerEffect()` ersetzt eine
  unbekannte `effectVariant` durch `Default` und emittiert `effectTriggered`. Das bestehende Zitat
  `cluster/core/identify.go:176-180` nennt `:129-135 at db021da0` — am Pin sind es `:130-139`; nachziehen.
- Go heute: `cluster/core/identify.go:385-386` antwortet immer `identifyTypeNone`; `NewIdentify()` ohne Config (`:166`),
  `SetClock` (`:170`), `SetHandler` (`:181`).

### 1.2 FailsafeContext (E12, #64, #135)

- `protocol/src/common/FailsafeContext.ts:39`: `abstract class FailsafeContext` — **ein** typisiertes Objekt hält Timer und
  Rollback-Zustand; abstrakt sind `storeEndpointState` (`:325`), `restoreNetworkState` (`:328`), `restoreBreadcrumb` (`:334`).
- `node/src/behaviors/general-commissioning/ServerNodeFailsafeContext.ts:16` leitet ab; `:36` registriert es genau einmal
  im Environment (`env.set(FailsafeContext, this)`), `:37-39` trägt es bei `Destroyed` aus. Kein ersetzbarer Hook.
- `FailsafeContext.ts:138-160` `completeCommission`: Timer `complete()` → `persistFabrics()` wenn `fabricIndex` gesetzt →
  `commissioned.emit()` → `closePaseSession` → `close()`.
- `:198-208` `close`: nur wenn `#failsafe` noch besteht → `failsafe.close()`, dann `rollback`.
- `:275-323` `rollback`, Reihenfolge: (a) `fabricIndex` gesetzt und nicht `forUpdateNoc` → `associatedFabric.delete(exchange)`
  (`:276-279`); (b) `closePaseSession` (`:283`); (c) CASE-Sitzungen des Fabric-Index schließen, wenn der Fabric noch
  existiert (`:288-297`); (d) `restoreNetworkState` (`:301`); (e) `forUpdateNoc` → `restoreFabric` (`:306-309`);
  (f) nicht `forUpdateNoc` und Fabric gefunden → `associatedFabric.delete()` (`:313-315`); (g) `restoreBreadcrumb` (`:318`).
- **E12 ändert kein Verhalten.** Die Go-Rolle `FailSafeContext` trägt den Namen von matter.js, ihre Methodenmenge ist Gos
  eigene (die heutigen Closures, §1.6) — **kein** „Mirrors" für die Methodenmenge. Bestehende Zitate wandern mit dem Code.

### 1.3 OTA-Requestor (E19, #129, #142)

Datei `node/src/behaviors/ota-software-update-requestor/OtaSoftwareUpdateRequestorServer.ts`:

- `:1293-1295`: der Default `applyUpdate` wirft `ImplementationError("To apply the update the applyUpdate() method must
  be implemented.")` — matter.js hat **keinen** installierenden Default. `:1297-1304` ebenso `requestUserConsent`.
- `:1273-1281`: wirft `applyUpdate`, wird geloggt, `updateInProgressDetails = null`, Zustand Idle mit `ChangeReason.Failure`.
  matter.js scheitert also spät (beim Anwenden), nicht bei der Konstruktion.
- `:1376-1381`: `canConsent = false` ist der Default (der Klassenkommentar `:142` sagt „Default is set to true" — der Code
  gilt). `:739-742`: Consent nötig und `!canConsent` → Update ignoriert, Provider als „no update" markiert. `:855`:
  `requestorCanConsent` wird nur gesendet, wenn `canConsent && !localConfigDisabled`.
- `:1323`: `announcedUpdateQueryDelay` undefiniert als Default; `:410`: dann zufällig 1–600 s.
- Go heute: `node/ota.go:231-239` baut bei `Applier == nil` den `otaApplier` (`:44`), dessen Zwilling
  `examples/reference-bridge/ota.go` schon existiert; `harness` ist unexportiert (`node/config.go:850`), gesetzt über
  `nodeseam.UseOTAHarness` (`node/seam.go:34`), und steuert drei Dinge: den In-place-Applier (`node/ota.go:123`),
  `CanConsent` (`:245`) und die 250-ms-Verzögerung (`:258-262`). `by_design.md:2712-2727` beschreibt `OtaApplier` als Host-Fläche.

### 1.4 Beobachtungsform (E20, E16)

- Form: `node/listeners.go:22-56` (`add` `:28-45` → idempotentes `unsubscribe`, `emit` `:48-56` klont unter Lock, jeder
  Callback in `contain`), Panic-Policy `:59-66` (Log `node.observer.panic`, die übrigen laufen), Queue-Variante `:75-82`.
  Regel: ADR 0025 Prinzip 8 (`docs/adr/0025-…:82-87`), Prinzip 10 (`:94-98`).
- matter.js `node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2280-2309`: `updateAvailable` (`:2285`),
  `updateApplying` (`:2298`), `updateDone` (`:2301`), `updateFailed` (`:2309`) sind `Observable`s — mehrere Abonnenten.
  Die Zitate in `controller/softwareupdate/manager.go:266-277` stimmen; sie wandern an die `UpdateEvent`-Arten.
- matter.js `protocol/src/protocol/ExchangeManager.ts:757-767`: je Session eine `ObserverGroup`, `:767` hängt
  `gracefulClose` ein; `:748-755` `#closeTcpChannelIfLastSession` (Zitat `bridge/conn.go:553-554` stimmt).
- `protocol/src/peer/Peer.ts:190-195` `get updated()` stimmt. Das zweite Zitat in `client/peer/observer.go:25-28`
  (`Peer.ts:576-580 at db021da0`) ist am Pin eine andere Stelle; es nennt db021da0, dort nicht gelesen — **unverifiziert**.
- matter.js' `Observable` selbst (Zustellreihenfolge, Fehlerverhalten) wurde **nicht** gelesen: die Panic-Policy und
  die Reihenfolge der Go-Form sind Gos eigene (ADR 0025), kein Mirror.

### 1.5 Gemessener Stand im Baum (Go, @ 9c9b19856)

- **Aliase (E1):** 141 exportierte Typ-Aliase (AST-Zählung, alle `.go` außer `testdata`): `node` 66, `controller/client` 29
  (`surface.go` 27, `json.go` 2), `fabrictest` 13, `controller` 4 (davon `export_ota_test.go` 1), `controller/softwareupdate`
  4, `device` 3, `client/exchange` 3, je 2 `eligibility`, `cluster/spec/specjson`, `cluster/spec/channel`, `client/peer`,
  je 1 `binding`, `bridge`, `client/handshake`, `cluster`, `controller/ble`, `controller/camera`,
  `controller/commissioner`, `diag`, `secure/sigma`, `surface`, `thread/otbr`. `eligibility` re-exportiert zusätzlich drei
  Konstanten (`eligibility/eligibility.go:43-47`).
- **Vierfach-IDs (#90):** `cluster/globals.go:10-28` (`AttrGlobal…`) und `cluster/spec/features.go:14-…` (`Attr…`) bestehen
  beide; `cluster.AttrGlobal*` 283 Treffer in 107 Dateien, `cluster.DataVersionTracker` 72/33, `handshake.PeerAddress`
  169/64, `exchange.Clock|Timer|SystemClock` 56/26, `endpointtest.FakeStore` 49/39 (im Modul selbst).
- **Bridge (E2):** `Start` prüft keinen Port (`bridge/bridge.go:1133-1140`, begründet mit „session lookup after Start");
  `AttachSessionRegistry` (`bridge/securechannel.go:2793-2815`) verdrahtet drei Rückwärts-Hooks per Assertion auf
  unexportierte Interfaces (`:2766`, `:2776`, `:2820`); den Close-Hook setzt der Host (`node/security.go:678-682`,
  **ein** Slot: `operational.Manager.SetOnSessionClose`, `secure/operational/manager.go:352`); `SetOnEvict` setzt der Host
  (`node/security.go:716`). 22 unexportierte Capability-Interfaces in `bridge/*.go` (grep `type [a-z]… interface`).
  Die Fassade hängt den PASE-Provider absichtlich erst bei offenem Fenster ein (`node/security.go:702-704`).
- **Fassade (E12):** `Node.Bridge()` gibt `*bridge.Bridge` (`node/node.go:1796`), `Node.Root()` `*RootClusters` mit 19
  exportierten Server-Zeigern (`node/root.go:63-103`). Hook-Setter, die ersetzen: `GeneralCommissioning` 10
  (`cluster/core/general_commissioning.go:375-567`, `…_rollback.go:310`), `OperationalCredentials` 6 (`:225-246`, `:781-821`).
  Exportierte Fail-Safe-Operationen: `general_commissioning.go:1562`, `:1583`, `:1604`, `:1642`, `:1717`,
  `general_commissioning_tc.go:268`, `:296`. Lokale ACL: `access_control.go:1600`, `:1649`; Aufrufer
  `node/webrtc_requestor_acl.go:116`, `node/ota_provider.go:297`. Vier Fassaden-Slots laufen über `facadeseam`
  (`node/root.go:263`, `:322`, `node/node.go:502-509`) — das ist PR B's Observer-Gruppe (`seams-verdict.md:105-111`).
- **Konstruktoren (E9):** panikende Zwillinge: `closure.NewControlServer`, `valve.NewServer`, `lock.NewDoorLockServer`,
  `thermo.NewThermostatServer`, `cover.NewWindowCoveringServer`, `light.NewColorControlServer`; ohne Fehler-Rückgabe und
  ohne Zwilling: `levelcontrol.NewServer`, `modeselect.NewServer`, 21 in `cluster/measurement`, 13 in `cluster/core`
  (`NewIdentify`, `NewDiagnosticLogs`, `NewTimeSynchronization`, `NewGeneralDiagnostics[With]`,
  `NewAdministratorCommissioning[With]`, `NewNetworkCommissioning`, `NewBinding`, `NewEcosystemInformation`,
  `NewScenesState`, `NewPersistedScenesState`, `NewOTAUpdateAttempts`); positionale Parameter statt Config:
  `core.NewDescriptor`, `NewGroups`, `NewPowerSourceConfiguration`, `NewFixedLabel`, `NewOperationalCredentials(s, cfg)`,
  `NewGroupKeyManagement(s, cfg)`, alle `measurement.New…Server(src)`. `…With`-Varianten: 4 in `core`.
- **Host-Setter (E9):** 58 exportierte `SetAttributes(map[datatype.AttributeID]any)` + 4 `SetAttributesFrom` in 26 Paketen;
  der generierte `Patch` existiert (`cluster/spec/<x>/server_gen.go`, z. B. `onoff:48`), `specserver.SetPatch`
  (`cluster/specserver/typed.go:93-99`) reicht ihn über das exportierte `AttributeSetter.SetAttributes` durch.
  Auswahl optionaler Elemente: `specserver.Selection` (`cluster/specserver/instance.go:31-41`) neben `pump.Optional`
  (Bitset, `cluster/pump/pump_server.go:55-71`), `Features uint32` (`valve:88`) u. a.
- **Controller (E16, E20):** `client.Hooks` als Struct bei der Konstruktion (`controller/client/config.go:110`),
  `controller.Config.HooksFor` (`controller/controller.go:149`), ICD über sechs `On…`-Abos (`controller/client/icd.go:387-406`);
  `camera.Reports.Install(cfg)` mutiert die Config (`controller/camera/reports.go:50-70`);
  `softwareupdate.Config` trägt `OnUpdateAvailable/Applying/Done/Failed`, `OnStatus` (`manager.go:272-282`) neben
  `Manager.Observe` (`observe.go:154`) und die drei Script-Hooks (`manager.go:292-294`); Plumbing exportiert:
  `NodeChanged`, `NodeEvent`, `NodeSubscription`, `SetProvider`, `NodeDeleted`, `ProviderConfig`, `SetBDX`;
  `softwareupdate.New` hat einen Aufrufer (`controller/ota.go:99`). `exchange.Session`: Ein-Slot `OnRouteChanged` (`session.go:172`),
  `SetTimingParameters` (`:266`), `SetPeerMargins` (`:374`). `client/peer`: `Context`-Hooks (`set.go:63-77`) neben `Observer`
  (`observer.go:17-41`).
- **E5:** `surface/ahead.go:87-96`, `:121`; Regeltext `README.md:203-212`; `device/doc.go:39-41`.

## 2. Schnitt: 9 Briefs, 7 Wellen

Alle Implementierer Opus, je eigener Worktree, Integration lokal auf den Wellen-Branch; Bruch außerhalb der eigenen Pfade
minimal heilen und im Report listen. Je Entscheidung ein Commit. Keine Co-Authored-By-/Attributionszeile in Commit, PR
oder Datei. Kein `Deprecated:`, kein Weiterleitungsname.

| Welle | Brief | Pfade (exklusiv) | hängt ab von |
| --- | --- | --- | --- |
| 0 | **C0 Beobachter-Fundament** (E20) | `internal/observe/**`, `node/listeners.go` | — (vor der Gabelung B/C, O2) |
| 1 | **C1 Geräteseite klein** (E5, E19) | `surface/**`, `node/surface*.go`, `node/ota*.go`, `node/seam.go`, `internal/nodeseam/**`, `examples/reference-bridge/{main,ota}*.go`, `device/doc.go` | C0 |
| 1 | **C2 Client- und Controller-Stack** (E20, E16) | `client/exchange/**`, `client/peer/**`, `client/interaction/**`, `client/handshake/{case,pase,server}.go`, `controller/**`, `fabrictest/controller*.go`, `examples/reference-controller/**` | C0 |
| 2 | **C3 Bridge-Verdrahtung** (E2) | `bridge/**`, `secure/operational/**`, `node/security.go`, `node/session_events.go` | B integriert (O1) |
| 2–4 | **C5 Anwendungscluster** (E9) | `cluster/**` ohne `cluster/core/**`; `device/**`; `script/clustergen/**`, `script/devicegen/**`; `examples/reference-bridge/fleet_*.go` | B integriert (E11, E7) |
| 3 | **C4 Fassaden-Notausgang** (E12) | `node/root.go`, `node/node.go`, `node/local_acl.go`, `node/*_acl.go`, `node/commissioning.go`, `cluster/core/{general_commissioning*,operational_credentials*,access_control*}.go`, `bridge/pase_close.go`, `bridge/receive.go`, `bridge/commissioning_window.go` | C3; B/Observer integriert (O2) |
| 4 | **C6 `core` + `node.Config`** (E9) | `cluster/core/**`, `node/config.go`, `node/root.go`, `endpoint/{materialize,defaults}.go` | C4 |
| 5 | **C7 Alias-Sweep** (E1) | ganzer Baum (allein, per Skript) | alles |
| 6 | **C8 Abschluss** | ADRs, `notes/parity/**`, `CHANGELOG.md`, `docs/**`, `README.md`, Ratschen | alles |

Geteilte Dateien **innerhalb** von C: `controller/ota_e2e_test.go` (C1 nur `newOTARigHarness` `:64-75`, sonst C2);
`node/ota_live_test.go` (C1 der Harness-Teil `:251-253`, C2 die `client.Hooks`-Stellen); `examples/reference-bridge/main.go`
(C1; C5 nur über `fleet_*.go`); `node/root.go` (C1 das Feld `otaApplier` `:85`, dann C4, dann C6 — nacheinander).

### C0 Beobachter-Fundament (E20)

Lesen: §1.4; `node/listeners.go`, `script/archcheck/layers.json:4`, ADR 0025 `:82-98`.

1. `internal/observe`: `Listeners[T]` mit `Add(fn) (stop func())` (nil registriert nichts, `stop` idempotent),
   `Emit(logger, event, v)` (Klon unter Lock, Registrierungsreihenfolge, jeder Callback in `Contain`), `Contain`.
   Der Log-Schlüssel ist Parameter (heute `node.observer.panic` — `slogkeys` prüfen). Kein exportierter Typ in einer
   öffentlichen Signatur: nach außen nur `On…(fn) (stop func())`.
2. `node/listeners.go` nutzt es; `queued`/`queuedExempt` bleiben in `node` (sie hängen an der Callback-Queue).
3. Tests ziehen mit (`node/*listeners*_test.go`, was der Compiler nennt) plus ein eigener Test in `internal/observe`
   (Reihenfolge, Panic eines Abonnenten, `stop` während `Emit`, doppeltes `stop`), mit `-race`.

Guards: `make ci` (archcheck: Schicht `foundation`; docscheck: `README.md` §API stability nennt das Paket), `make race`.
Kein CHANGELOG (kein öffentlicher Bezeichner). Kein Zitat.

### C1 Geräteseite klein (E5, E19)

Lesen: §1.3, §1.5 (E5); `surface/ahead.go:60-125`, `surface/policy.go:110-120`, `:300-312`, `node/surface.go:60-75`,
`node/ota.go` ganz, `node/config.go:844-870`, `examples/reference-bridge/ota.go`, `main.go:315-345`, `:585-605`.

**E5.** `surface.RetiredExtensions`, `ExtensionRetired` und die Tabelle `retiredExtensions` entfallen; ein Host, der
`BD-chip-Thermostat-Schedules` noch nennt, bekommt den Fehler für eine unbekannte Extension (Test, der das festhält,
ersetzt `TestRetiredExtensionSelectsNothing`, `TestRetiredExtensionOnTheNodeOnly`). `node.AheadRows` listet nur offene
Zeilen. `README.md:203-212` (Absatz „Retired register IDs") entfällt, `device/doc.go:39-41` wird auf die Regel vom
2026-12-04 korrigiert (kein Alias mit Deprecation vor v1.0.0). Kommentare in `cluster/thermo/ahead.go:27`,
`internal/forward/forward.go:28`, `examples/reference-bridge/fleet_climate.go:199`. Docs: `docs/architecture.md:126`,
`docs/guides/thermostat.md:54`, `docs/guides/migrating-to-the-facade.md:116-122`.
CHANGELOG **Breaking**: entfernt `surface.RetiredExtensions`, `surface.ExtensionRetired`; Migration: die ID aus
`Policies.Extensions` streichen (sie wählte seit v0.29.0 nichts).

**E19.** `OTAConfig.Applier` ist Pflicht: `node.New` scheitert mit einem Sentinel (`ErrOTAApplierRequired`), wenn `OTA`
gesetzt und `Applier` nil ist. `node.otaApplier`, `otaHarnessApplyHold`, das Feld `harness`, `nodeseam.UseOTAHarness`
und das Feld `RootClusters.otaApplier` entfallen. Was der Harness-Modus sonst setzte, wird gewöhnliche Config (O8):
`OTAConfig.CanConsent bool` (matter.js `canConsent`, §1.3) und das schon öffentliche `AnnouncedUpdateQueryDelay`; der
Daemon setzt bei `--ota-harness` beides selbst und behält seinen Applier (`examples/reference-bridge/ota.go`).
Tests: `node/ota_*_test.go` und `controller/ota_e2e_test.go:newOTARigHarness` bekommen einen Test-Applier
(`node/ota_applier_test.go` bzw. lokal im Controller-Test — kein Import aus `examples/`); Test „OTA ohne Applier →
Fehler bei `New`"; `node/ota_default_manager_internal_test.go` prüfen, ob es am Default-Applier hängt.
Parity: `node/ota_parity_matterjs_test.go` — Fall „`CanConsent` false ist der Default" (§1.3 `:1381`).
CHANGELOG **Breaking**: `node.OTAConfig.Applier` Pflicht; Migration: den Applier des Referenz-Daemons kopieren oder den
eigenen setzen. **Added**: `OTAConfig.CanConsent`, `ErrOTAApplierRequired`.
`by_design`-Kandidat an C8: „Applier fehlt → Fehler bei der Konstruktion statt beim Anwenden" (matter.js wirft erst in
`applyUpdate`, §1.3 `:1293-1295`, `:1273-1281`).

Guards: `go build ./... && go vet ./...`, `go test -race -count=1 ./surface/... ./node/... ./device/... ./examples/...
./script/aheadcheck/...`; `make surface` (darf sich nicht bewegen); chip-tool-Lauf nötig, **wenn** `make surface` oder das
`--ota-harness`-Verhalten sich bewegt (SU-Familie: `GOFABRIC_CHIP_FAMILIES=SU`) — sonst begründet auslassen.

### C2 Client- und Controller-Stack (E20, E16; #83, #85, #86, #166, #167, #168)

Lesen: §1.4, §1.5; `client/exchange/session.go:140-180`, `:255-270`, `:365-380`; `client/peer/{set,observer}.go`,
`peer.go:400-480`, `connection.go:1340-1365`; `controller/client/config.go:90-185`, `icd.go:380-440`;
`controller/camera/{reports,service}.go`; `controller/softwareupdate/{manager.go:180-300,:940-1000,observe.go,provider.go}`;
`controller/{ota,controller}.go` (`:140-150`, `:560-610`); `fact-ota-705-709.md`.

1. `exchange.Session`: `OnRouteChanged(fn) (stop func())` additiv; `SetPeerMargins` und `SetTimingParameters` sind
   Kollaborateur bzw. Zustand, keine Ereignisse — sie wandern in `SecureSessionConfig`/die Konstruktion, wenn kein
   Aufrufer sie spät setzt (prüfen: `client/peer/peer.go:445-449`, `client/interaction/interaction.go:208`,
   `client/handshake/*`); was wirklich spät gebunden wird, bleibt Setter mit dokumentierter Spätbindung. Nicht hinter
   `exchangeseam` (`seams-verdict.md:152`).
2. `client/peer`: ein Weg — `Set.On…(fn) (stop)` je Ereignis (`Disconnected`, `Updated`, `SessionMigrated`,
   `EstablishmentUnresponsive`) und `Peer.On…` für die Peer-eigenen (`SessionAdded`, `SessionDeleted`,
   `ReachabilityVerified`); `Context` behält nur Kollaborateure (`Fabrics`, `Rand`, …); das `Observer`-Struct und `Observe`
   entfallen. Kein Ereignis wird doppelt zugestellt (Test für die drei aus #167).
3. `controller/client`: `Hooks` entfällt; `Node.On…(fn) (stop)` je Ereignis, dieselbe Form wie `ICDClient.On…`;
   `Config.Hooks` und `controller.Config.HooksFor` entfallen; Registry-weite Abos (`Registry.OnNode…`) für das, was heute
   über `HooksFor` je id verteilt wird. Der Controller selbst (`otaHooks`, `diagHooks`) abonniert wie ein Host.
4. E16 Kamera: `camera.Reports`, `Reports.Install`, `ErrReportsNotInstalled` entfallen; `camera.NewService` abonniert über
   den Hook-Punkt des Controllers (Schritt 3). Test: jede Reihenfolge von Service-Bau und Controller-Start funktioniert
   oder scheitert mit Fehler — keine besteht still.
5. E16/E20 `softwareupdate`: `Config.OnUpdate*`, `OnStatus` entfallen zugunsten `Observe`; die drei Script-Hooks verlassen
   die Produktions-`Config` (Test-Seam der Klasse c, Form V nach `seams-verdict.md` Empfehlung 2); `NodeChanged`,
   `NodeEvent`, `NodeSubscription`, `SetProvider`, `NodeDeleted`, `ProviderConfig`, `SetBDX` und `New` werden
   controller-intern, Schnitt nach O6. `controller.traceOTAStatus` (`diagnostics.go:598`) abonniert `Observe`.
6. `…Async`-Varianten nur dort, wo ein Host blockieren darf und die Zustellung auf dem Empfangspfad läuft (`OnStatus`
   heute: „must not block", `manager.go:279-282`) — je Ereignis im Report begründen.

Parity: die `*_parity_matterjs_test.go` in `client/peer`, `controller/client`, `controller/softwareupdate` ziehen auf die
Abo-Form; keiner entfällt. Neu: zweiter Abonnent neben dem des Moduls bekommt jedes Ereignis (je Paket ein Test — die
drei Stellen aus E20, die heute still ersetzen). Zitate: nur Umzug; nach jedem verschobenen Zitat-Kommentar `make cite-report`.
CHANGELOG **Breaking** je Schritt mit Migration (Struct-Feld → `On…`-Aufruf nach der Konstruktion; `Reports.Install`
entfällt ersatzlos; `SoftwareUpdates()` nach O6).
Guards: `go test -race -count=1 ./client/... ./controller/... ./fabrictest/... ./binding/... ./node/...
./examples/reference-controller/...`, `go vet -tags … ./internal/chiptool/` (die Go-TH-Tests kompilieren).

### C3 Bridge-Verdrahtung (E2; #55, #59, #111)

Lesen: §1.5 (Bridge); `bridge/bridge.go:44-215` (Portliste), `:1110-1145`; `bridge/securechannel.go:184-245`, `:2745-2830`;
`bridge/conn.go:540-562`; `bridge/case_provider.go:40-62`, `:225-245`; `secure/operational/manager.go:150-230`, `:345-410`;
`node/security.go:640-730`; `bridge/host_without_facade_test.go`.

1. `operational.Manager.OnSessionClose(fn) (stop func())` auf `internal/observe` — mehrere Beobachter, Reihenfolge =
   Registrierung; `SetOnSessionClose` entfällt. (Die übrigen `SetOn…` des Managers sind B/Observer bzw. bleiben; nur melden.)
2. `AttachSessionRegistry` hängt `Bridge.SessionClosed` selbst ein (über ein exportiertes Capability-Interface der
   Registry) und löst das Abo beim Detach/Stop; `node/security.go:678-682` verliert `br.SessionClosed(id)`. Die Reihenfolge
   Subscriptions → Bridge → Events bleibt (Registrierungsreihenfolge; Test).
3. `AttachCaseHandlerProvider` verdrahtet `ForgetSigma1Replied` selbst (#59): der Port nimmt den Provider als Interface
   (`Resolve`, `OnEvict`) statt der bloßen Funktion; `node/security.go:716` entfällt. Portliste und Doku korrigieren.
4. Capabilities exportiert und benannt (#55): die 22 unexportierten Interfaces werden exportierte `bridge.…`-Interfaces
   mit Doc; commissioning-kritische Methoden (`AttestationChallengeFor`, `AdoptFabricIndex`, `Sessions`) ziehen ins
   Pflicht-Interface `SessionRegistry`. **Abgleich mit E21 (PR B)**: dieselbe Regel, dieselben Interfaces — nur einer
   fasst sie an (O1); hat B sie schon geändert, übernimmt C3 den Stand und exportiert nur den Rest.
5. `Start` scheitert an einem fehlenden Pflicht-Port (Liste nach O7) mit einem Sentinel je Port (`errors.Is`), bevor ein
   Socket gebunden wird; der Kommentar `bridge.go:1133-1140` wird ersetzt. Noops für Pflicht-Ports entfallen.
   Tabellentest: je Port ein Start ohne ihn; `bridge/bridgetest` und `fabrictest` verdrahten vollständig.
6. Paketdoc `bridge/bridge.go`: aus „silent"/„fails closed" wird je Port „Pflicht (Start scheitert)" oder „optional".

Kein neuer Mirror. Guards: `go test -race -count=1 ./bridge/... ./secure/... ./node/... ./fabrictest/...`, dann
`make race` voll; `make surface` unverändert; chip-tool-Lauf begründet auslassen (Komposition unbewegt) — die Familien
CADMIN/CGEN laufen im PR-Lauf. CHANGELOG **Breaking**: `Bridge.Start` (neue Fehler), `AttachCaseHandlerProvider`
(Signatur), `SessionRegistry` (Methoden), `Manager.SetOnSessionClose` → `OnSessionClose`; Migration je Zeile.
Docs: `docs/guides/advanced-seams.md`, `docs/guides/ports.md`.

### C4 Fassaden-Notausgang (E12; #108, #134, #135, #64)

Lesen: §1.2, §1.5 (Fassade); ADR 0018 `:171-178`; `node/root.go:55-130`, `:225-335`, `:770-795`; `node/node.go:490-512`,
`:1780-1810`; `node/local_acl.go`; `cluster/core/general_commissioning.go:370-570`, `:1555-1730`;
`…_rollback.go:295-315`; `operational_credentials.go:220-250`, `:575-630`, `:775-825`; `access_control.go:1586-1654`;
`bridge/pase_close.go:120-190`; `contract/commissioning.go:81-93`; `seams-verdict.md:105-111`, `:152`.

1. `core.FailSafeContext`: eine typisierte Rolle (Interface) mit dem, was heute über Closures läuft —
   `SetOnFailSafeStarting`, `SetFailSafeCommit`, `SetOnFailSafeExpiry`, `OperationalCredentials.SetFailSafe` —, als
   **Konstruktor-Parameter** beider Server (`GeneralCommissioningConfig`, `OpcredsConfig`); kein Setter, kein Seam.
   Die zwei still degradierenden Closures (#64) werden Pflicht: fehlt die Rolle, scheitert der Konstruktor.
   Verhalten und Reihenfolge unverändert (§1.2 nur als Lesehilfe; kein neuer Mirror).
2. Exportierte Fail-Safe-Operationen (#135): `SetCurrentFabric`, `ExpireFailSafe*`, `FabricRemoved`, `ArmOnPaseSession`,
   `LastFabricRemoved`, `RestoreTermsAcceptance` wandern hinter die Rolle bzw. `contract.GeneralCommissioningServer`
   (die Bridge ruft über die Capability, `bridge/commissioning_window.go:909`, `node/security.go:1058`); öffentlich bleibt
   ein Lesezugriff.
3. Was die Fassade verdrahtet, ist ein nicht ersetzbarer Slot: `node` registriert über die additiven Abos, die B aus
   `facadeseam` macht (O2); die verbleibenden ersetzenden Setter an `GeneralCommissioning`/`OperationalCredentials`
   werden Abo (`On…`) oder Konstruktor-Config. `facadeSlot` und `withoutFailSafeHooks` (`node/config.go:197-201`) passen sich an.
4. Lokale ACL (#134): **eine** Install-Methode mit `ctx` an `AccessControl`, die schreibt und meldet;
   `NotifyLocalEntryInstalledOn` entfällt. Das ist dieselbe Operation wie B's „ACL-Operation" (`WithACLWriteLock`,
   `seams-verdict.md:111`) — B baut sie, C4 stellt `node/local_acl.go`, `webrtc_requestor_acl.go:116`, `ota_provider.go:297`
   darauf um (O2).
5. `Node.Root()` gibt eine Sicht: die Server-Felder bleiben lesbar (Konsumenten lesen `BasicInformation.MatterRead`,
   `OperationalCredentials.MatterDataVersion`, §6), aber kein Feld bietet mehr einen Setter, der einen Fassaden-Slot
   ersetzt. Form (Sicht-Typ vs. Server ohne solche Setter) und `Node.Bridge()` nach O9.

Tests: `cluster/core/failsafe_hooks_test.go`, `failsafe_context_parity_matterjs_test.go`, `node/facade_slots_test.go` und
die ~60 Testdateien mit Setter-Aufrufen (§1.5-Grep) ziehen auf die Rolle; neu: Host kann den Rollback der Fassade nicht
ersetzen (Compile-Zeit oder Fehler), Konstruktor ohne Rolle scheitert.
CHANGELOG **Breaking** je Schritt. ADR 0018 Entscheidung 5: Amendment (C8). Guards: `go test -race -count=1
./cluster/core/... ./bridge/... ./node/...`, `make race`; chip-tool: Familien CGEN, CADMIN, OPCREDS, ACL im PR-Lauf.

### C5 Anwendungscluster (E9; #22, #43, #92, #95, #98)

Lesen: §1.5 (Konstruktoren, Host-Setter); ADR 0025 `:51-56`; `cluster/specserver/{typed,instance}.go`; je Paket der
Konstruktor und `typed.go`; `script/clustergen/hull.go:320-360`; `script/devicegen` (Aufrufe der Konstruktoren).

1. Ein Konstruktor je Server, Form nach O4: `New(Config) (*T, error)` im Ein-Server-Paket, `New<Server>(<Server>Config)
   (*T, error)` im Mehr-Server-Paket; die sechs panikenden Zwillinge entfallen; `levelcontrol.NewServer`,
   `modeselect.NewServer` und `cluster/measurement` geben Fehler zurück statt zu paniken
   (`measurement/materializers.go`, `definitions.go`: `panic` → Fehler, wo es der Konstruktor ist).
2. Host-Setter (O5): `map[datatype.AttributeID]any` verlässt die exportierte Fläche; der Host setzt über den generierten
   `Patch`; die 62 `SetAttributes`/`SetAttributesFrom` entfallen oder werden unexportiert. Abweichende Setter-Formen in
   `cluster/media` (`media.go:371`, `playback.go:195`) und `cluster/camera` (`avsettings.go:448-460`, `:901-923`,
   `requestor.go:385-392`) fallen auf dieselbe Form. **Abgleich mit B's `specserver.Tx`** (`Tx.SetAttributes(origin,
   values)`): Tx ist die Server-Autoren-API, `Patch` die Host-API — C5 fasst `Tx` nicht an und meldet, wo beide kollidieren.
3. Auswahl optionaler Elemente (#98): ein Vokabular, `specserver.Selection` (Features, Attributes, Commands, Events);
   `pump.Optional`/`OptionalFor`, `valve.Config.Features uint32`, die Formen in `opstate` und `alarmbase` entfallen.
4. Sich ausschließende Alternativen in Server-Configs als versiegelte Varianten, wo ein Paket sie hat (melden, nicht suchen).
5. `device/**` und `script/devicegen`: die generierten Aufrufe folgen (regenerieren, nie patchen); `script/clustergen`
   nur, wenn der Hull eine Methode braucht (O5).

Parity: jede `*parity_matterjs_test.go` der Pakete zieht mit; `TestServedClusterRevisionAndFeatureMap` und `make surface`
dürfen sich nicht bewegen (reine Formänderung). Kein neuer Mirror. Lang laufender Brief: nach je einer Paketgruppe
committen (Reihenfolge: `specserver` → Zwillinge → `measurement` → Rest alphabetisch).
CHANGELOG **Breaking**: ein Block je Regel mit der Liste der Bezeichner; Migration je Regel in einem Satz.
Guards: `go test -race -count=1 ./cluster/... ./device/... ./endpoint/... ./node/... ./script/clustergen/...
./script/devicegen/...`, `make cover-check` (Böden bewegen sich mit entfallenden Zwillingen), `make surface`.

### C6 `cluster/core` und `node.Config` (E9; #18, #126, #137)

Lesen: §1.1, §1.5; `cluster/core/{identify,diagnostic_logs,general_diagnostics,basic_information,time_synchronization*,
administrator_commissioning,access_control,descriptor,groups}.go` (Konstruktor und Setter); `node/config.go:755-805`
und die übrigen Stellen aus #126; `node/root.go` (Konstruktor-Aufrufe).

1. Ein `<Cluster>Config` je `core`-Server, Konstruktor `New<Cluster>(cfg) (*T, error)`; `…With` und positionale Formen
   entfallen (Liste §1.5); `core.Config` → `BasicInformationConfig`. Logger ist überall Config-Feld. Setter bleiben nur
   für dokumentierte Spätbindung (je Setter im Report: bleibt/entfällt, mit Grund); die Fail-Safe-Setter sind schon C4.
2. #137: `IdentifyConfig{Type, Handler, Clock}`; `MatterRead` liefert `Type` (Default None, §1.1); Parity-Fall in
   `cluster/core/…identify…parity_matterjs_test.go`: konfigurierter `IdentifyType` wird serviert, Default ist None,
   Schreiben bleibt verweigert. Mirror-Kommentar nur mit §1.1 (`IdentifyServer.ts:37-40`); das alte Zitat auf `:130-139`
   am Pin nachziehen. `device/**`/`endpoint/materialize.go` reichen den Typ je Gerätetyp nur durch, wenn die Deklaration
   ihn schon trägt — sonst None und melden (kein neuer Default von Hand).
3. #126: `node.Config` — versiegelte Varianten für die sich ausschließenden Felder (`Store`: Path | DB | Ports,
   `node/config.go:755-805`; die weiteren drei Stellen des Befunds am aktuellen Stand suchen und im Report nennen);
   `validate` schrumpft auf das, was Typen nicht ausdrücken.

CHANGELOG **Breaking** je Schritt; `node.Store` trifft alle Hosts (§6). Guards: wie C4, dazu `make surface`,
`go test ./schema/... ./node/...`. `by_design`: wenn #137 eine Zeile in `matter_behaviour_findings.md` schließt, an C8 melden.

### C7 Alias-Sweep (E1; #70, #78, #90, #173) — allein, per Skript

Lesen: §1.5 (Aliase); ADR 0025 `:57-59`; die Alias-Liste (AST-Skript aus dem Report dieses Plans neu laufen lassen).

1. Fällt (E1 wörtlich): `endpointtest.FakeStore` → `memstore.Store`; `eligibility.Verdict`, `State` und die drei
   Konstanten; `exchange.Clock|Timer|SystemClock`; `handshake.PeerAddress`; `peer.ResumptionStore`,
   `MemoryResumptionStore`; `cluster.DataVersionTracker`; `cluster.AttrGlobal*` (IDs nur in `cluster/spec`);
   `diag.Event`; `fabrictest/surface.go` (13); `camera.Signal`; `bridge.SessionIntervals` (die Fassaden-Aliase in
   `node` und `controller` bleiben — erlaubte Richtung).
2. Grenzfälle nach O3: `device` (3), `controller/client` (29), `controller/softwareupdate` (4), `controller.Pairing*` (2),
   `commissioner.TrustInfo`, `ble.CommissionedIdentity`, `binding.Entry`, `surface.Level`, `specjson` (2),
   `sigma.SessionParameters`, `otbr.LeaderData`. `cluster/spec/channel/entry_aliases.go` sind paketinterne Aliase
   (kein Weiterleitungsname) — ob generiert: **unverifiziert**, vor dem Anfassen prüfen.
3. „Dort vollständig": jede Signatur in `node` und `controller`, die einen Typ einer tieferen Schicht nennt, bekommt
   ihren Alias (Liste aus dem Guard).
4. Guard: `script/archcheck` bekommt die Regel als Test (AST): exportierter Alias auf einen Typ eines anderen Pakets nur
   in den erlaubten Paketen; Fassaden-Signatur ohne fremden Typ. Ausnahmen mit Grund in `layers.json`.

Ein Skript mit geprüften Ankern je Ersetzung, ein Commit je Alias-Gruppe, danach `gofumpt`. Kein Zitat bewegt sich
inhaltlich, aber Bezeichner neben Zitaten ändern sich → `make cite-report` nach jedem Commit.
CHANGELOG **Breaking**: ein Block, Tabelle alt → neu. Guards: `make ci`, `make ci-net`, `make race` voll.

### C8 Abschluss

1. ADRs: **0018** Entscheidung 5 — Amendment (E12; geprüft: `docs/adr/0018-…:171-178`, letzter Satz „exposes the bridge
   and the root cluster set"); **0025** Prinzip 3 schärfen (E1, `:57-59`) und Prinzip 8 um „gilt unterhalb der Fassade"
   (E20, `:82-87`); **0026** Prinzip 2 Notiz „`Start` scheitert an einem fehlenden Pflicht-Port" (E2, `:90-95`);
   **0019/0021** Notiz „kein Default-Applier" (E19). Kein neues ADR nötig, wenn der Owner E20 nicht als eigenes will.
   0018 und 0025 fasst auch PR D an (E17, K8) — Abschnitte getrennt halten.
2. `notes/parity/by_design.md`: Kandidat E19 (Applier-Pflicht), E9/#137 falls Zeile; Regeltext „retired" (E5) aus der
   Kopfzeile des Registers, falls dort; `matter_behaviour_findings.md`: was C6 schließt. Opus schreibt aus §1, Fable liest gegen.
3. CHANGELOG `[Unreleased]` ordnen; `docs/guides/{advanced-seams,ports,migrating-to-the-facade,observability,
   testing-in-process,thermostat}.md`, `docs/getting-started/{device,controller}.md`, `docs/architecture.md`,
   `docs/security.md`, `docs/matterjs-comparison.md`; `README.md` §API stability; `mkdocs build --strict`.
4. Ratschen: `cover-check` (`script/coverfloor/floors.go`), `reachability`, `cite-report`, `apidiff-check`,
   `testparity-check`, `surface-check`, `docscheck`, `slogkeys`, `quiescecheck`; dann `make ci`, `make ci-net`,
   `make race` mit Summary-Log (HEAD vorher/nachher, eine `exit`-Zeile je Guard). Danach Opus-Review, Fable-Reads §3, PR.

## 3. Sicherheitspfade — Fable-Read vor dem Merge

| Brief | Datei / Funktion | Frage |
| --- | --- | --- |
| C3 | `secure/operational/manager.go` `OnSessionClose`, jeder Schließpfad (CloseSession, Fabric-Entfernung, NOC-Rotation, Reaper, Eviction) | jeder Pfad erreicht alle Beobachter genau einmal, in Registrierungsreihenfolge; kein Beobachter läuft unter dem Manager-Lock; Panic eines Beobachters lässt die Session nicht halb geschlossen |
| C3 | `bridge/securechannel.go` `AttachSessionRegistry`, `bridge/conn.go` `SessionClosed`/`purgeSessionState`/`unbindSessionRoute` | Selbstverdrahtung räumt wie vorher (`conn.go:556-562`); Detach/Stop löst das Abo; TCP-Kanal schließt bei letzter Session (§1.4 `ExchangeManager.ts:748-755`) |
| C3 | `bridge/bridge.go` `Start`, die Pflicht-Port-Prüfung | fail-closed vor dem Socket; kein Pfad, auf dem ein Noop für ACL/Session weiter antwortet; PASE-Provider bewusst ausgenommen (Fenster) |
| C3 | exportierte Capabilities (`AttestationChallengeFor`, `AdoptFabricIndex`, `Sessions`) im Pflicht-Interface | ein Host ohne die Methode kompiliert nicht mehr statt still weiterzulaufen; `bridge/pase_close.go` schließt PASE wie vorher |
| C4 | `cluster/core/general_commissioning*.go`, `operational_credentials.go` — `FailSafeContext`, Ablauf Arm → AddNOC → Complete / Expiry | Reihenfolge und Ergebnis vor/nach identisch (gegen §1.2 `:138-160`, `:275-323` lesen); fehlt die Rolle, scheitert der Konstruktor; kein Fenster, in dem ein abgelaufener Fail-Safe nicht zurückrollt |
| C4 | `cluster/core/access_control.go` Install-Methode, `node/local_acl.go` | Schreibsperre und Meldung atomar; kein Pfad, der eine lokale Zeile ohne Fabric-Bindung installiert; Zusammenspiel mit B's ACL-Operation |
| C4 | `node/root.go`, `node/node.go` Slots; `Node.Root()`-Sicht | kein exportierter Weg, den Rollback oder die Fabric-Ereignisse der Fassade zu ersetzen |
| C6 | `cluster/core/{access_control,operational_credentials,group_key_management,administrator_commissioning}.go` Konstruktoren | Config-Umbau ändert keinen Default (Fail-Safe-Probe K3 ist PR D — nicht vorwegnehmen), keine Prüfung entfällt |
| C2 | `client/exchange/session.go` (Route-Beobachter), `client/handshake/{case,pase,server}.go` soweit berührt | Session-Bindung an die Route unverändert (PR A, B3); ein zweiter Beobachter kann die Route nicht setzen |
| C1 | `node/ota.go` nach dem Umbau, `OTAConfig.CanConsent` | Consent-Pfad gegen §1.3 (`:739-742`, `:855`, `:1381`); kein Image wird ohne Applier als angewendet gemeldet |

`commissioning/` wird von keinem Brief geplant angefasst; meldet der Compiler es, gehört die Stelle in diese Tabelle.
Zusätzlich liest Fable jedes Zitat, das Grund für Verhalten ist (C6 #137, C1 `CanConsent`), gegen §1.

## 4. Risiken und offene Entscheidungen (Owner, als Wizard)

Risiken ohne Entscheidung: (R1) E9 ist der größte Brief der Welle (≈150 Konstruktoren, 62 Setter, 26 Pakete) —
C5 läuft über drei Wellen und committet gruppenweise. (R2) E1 berührt >300 Dateien mechanisch; läuft B dann noch,
kollidiert jeder Rebase — deshalb zuletzt und allein. (R3) `make surface`/chip-tool: C1 (OTA-Harness) und C6 (Identify)
können die Fixture bewegen; Fixture-Lauf (`chiptool.yml` mit `update_fixtures`) vor dem PR einplanen. (R4) Die
Konsumenten-Zahlen in §6 sind Grep-Treffer; `.Bridge()`/`.Root()` in loom sind nicht typgeprüft zugeordnet.

- **O1 — Reihenfolge B/C.** (a) **Empfehlung:** C0 vor der Gabelung auf den Wellen-Branch; C1 und C2 parallel zu B;
  C3–C7 erst, wenn B integriert ist. (b) Voll parallel mit Datei-Eigentum je PR. (c) C ganz nach B.
  Beste Architektur ist (a): `cluster/**`, `bridge/**`, `secure/operational`, `node/{security,root,node,config}.go`
  brechen sonst zweimal an denselben Signaturen, und zwei Agenten entscheiden dieselbe Form (E21/#55) getrennt. Weicht
  von R9 („B ∥ C") ab — deshalb Frage.
- **O2 — Wem gehören die Beobachter in `cluster/core`/`bridge`?** (a) **Empfehlung:** C0 liefert `internal/observe`;
  B baut darauf die vier `facadeseam`-Abos und die ACL-Operation (wie im Seam-Urteil); C4 baut darauf nur noch Rolle,
  Slot und Sicht. (b) Die Observer-Gruppe wandert von B nach C. (a) ist besser: eine Form, ein Fundament, und B's
  Seam-Arbeit bleibt ein Stück; (b) wäre richtig, wenn B sonst zu groß wird.
- **O3 — E1: welche Pakete sind „Fassade" und dürfen aliasieren?** (a) **Empfehlung:** `node`, `controller` und die zwei
  Fassaden-Pakete daneben, `device` und `controller/client` (ADR 0025 Prinzip 1 nennt `device` als Produkt); alles andere
  fällt, auch `softwareupdate.Peer/Status/ConsentState/QueryImageRequest`, `surface.Level`, `binding.Entry`,
  `specjson.*`, `sigma.SessionParameters`. (b) Wörtlich nur `node` und `controller`: `device.SourceKey/StringKey/
  SemanticTag` werden eigene Typen — 99 Konsumenten-Treffer, kein Gewinn. (a) hält die Regel prüfbar („Alias nur im
  Fassaden-Paket einer Rolle") ohne das Produkt-Paket zu verarmen.
- **O4 — E9: wie weit geht „ein Konstruktor"?** (a) **Empfehlung:** überall, auch `measurement` und `core`
  (`New…(Config) (*T, error)`, `NewServer` → `New`): ohne Deprecation-Fenster ist jetzt der billigste Zeitpunkt, und
  „eine Form" ist nur wahr, wenn sie keine Ausnahme hat. (b) Nur Zwillinge und `…With` entfernen; Namen und positionale
  Formen bleiben — kleiner, lässt drei Formen stehen.
- **O5 — E9: wie verlässt die Map die Host-API?** (a) **Empfehlung:** jede Hülle bekommt `Set(patch)` mit dem
  generierten `Patch`; `specserver.AttributeSetter` nimmt `specserver.Patch` statt der Map; die Map bleibt Rückgabewert
  von `Patch.AttributeValues()` für Server-Autoren. (b) `SetAttributes(map)` bleibt exportiert, als „Server-Autoren-API"
  dokumentiert. (a) ist ADR 0025 Prinzip 2 wörtlich; (b) lässt den untypisierten Weg im godoc jedes Servers.
- **O6 — E16: Schnitt von `softwareupdate`.** (a) **Empfehlung:** die Implementierung (`Manager`, `New`, Plumbing)
  zieht nach `controller/internal/updates`; `controller/softwareupdate` behält Werttypen, `Images`, Ereignisse;
  `Controller.SoftwareUpdates()` gibt eine schmale Fassade des Controllers zurück. (b) Paket bleibt, Plumbing-Methoden
  hinter ein unexportiertes Interface, `New` bleibt exportiert, aber nutzlos ohne Controller. (a) macht die Regel
  „controller-intern" zur Compiler-Regel; ob `docscheck` ein verschachteltes `internal/` listet, ist **unverifiziert**.
- **O7 — E2: welche Ports sind Pflicht?** (a) **Empfehlung:** ACLLister (oder ausdrücklich `endpoint.UnenforcedACL`),
  SessionLookup, SessionRegistry, AckTracker, SubscriptionManager, CaseHandlerProvider; PASE-Provider und
  CommissioningWindow nicht (die Fassade hängt PASE je Fenster ein), GroupMessaging nur, wenn ein Groups-Server
  assembliert ist. (b) Nur die heute „silent" markierten. (a) macht aus jedem dokumentierten stillen Fehlermodus einen
  Startfehler; kehrt die Begründung in `bridge.go:1133-1140` um (Attach nach Start) — Konsumenten-Treffer dafür: 0.
- **O8 — E19: `CanConsent` als öffentliches Feld von `node.OTAConfig`?** (a) **Empfehlung:** ja — es ist ein
  Zustandsfeld von matter.js (§1.3), kein Harness-Schalter; damit braucht der Harness keinen Seam mehr. (b) Aus dem
  Applier ableiten (optionales Interface) — widerspricht E21 (Fähigkeit per Assertion).
- **O9 — E12: Form der Sicht und `Node.Bridge()`.** (a) **Empfehlung:** `Root()` behält die typisierten Server-Felder,
  die Server verlieren die ersetzenden Setter (Schritte 1–3 von C4) — kein zweiter Typ je Server; `Bridge()` bleibt
  `*bridge.Bridge`, und die Ports, die die Fassade verdrahtet, sind nach `Start` nicht mehr ersetzbar (Attach gibt
  Fehler). (b) Eigene `RootView`/`BridgeView`-Typen mit Lesemethoden. (a) ist die kleinere Fläche mit derselben
  Garantie; (b) schützt auch gegen künftige Setter, kostet aber ~20 Hüllen und bricht jeden lesenden Konsumenten.

## Pfadinventar PR C

Format: `- <pfad> — <neu|ändern|löschen> — <Brief>`. Verzeichnis = ganzes Paket samt `*_test.go`. Testdateien außerhalb
der genannten Pakete, die nur einem geänderten Aufruf folgen, nennt der Compiler; sie sind hier als Verzeichnis geführt,
wo §1.5 Treffer gemessen hat.

### Eigene Pfade

- internal/observe/ — neu — C0
- node/listeners.go — ändern — C0
- surface/ahead.go — ändern — C1
- surface/ahead_test.go — ändern — C1
- surface/policy.go — ändern — C1
- node/surface.go — ändern — C1
- node/surface_ahead_test.go — ändern — C1
- node/surface_stability_test.go — ändern — C1
- device/doc.go — ändern — C1
- device/surface_ahead_test.go — ändern — C1
- cluster/thermo/ahead.go — ändern — C1
- internal/forward/forward.go — ändern — C1
- script/aheadcheck/surface_test.go — ändern — C1
- examples/reference-bridge/main.go — ändern — C1
- examples/reference-bridge/surface_test.go — ändern — C1
- examples/reference-bridge/fleet_climate.go — ändern — C1
- examples/reference-bridge/ota.go — ändern — C1
- examples/reference-bridge/ota_test.go — ändern — C1
- examples/reference-bridge/ota_push_e2e_test.go — ändern — C1
- node/ota.go — ändern — C1
- node/seam.go — ändern — C1
- node/ota_applier_test.go — neu — C1
- node/ota_live_test.go — ändern — C1, C2
- node/ota_owner_internal_test.go — ändern — C1
- node/ota_default_manager_internal_test.go — ändern — C1
- node/ota_parity_matterjs_test.go — ändern — C1
- node/config_bounds_test.go — ändern — C1, C6
- node/node_test.go — ändern — C1, C6
- node/facade.go — ändern — C1, C7
- internal/nodeseam/nodeseam.go — ändern — C1
- controller/ota_e2e_test.go — ändern — C1, C2
- client/exchange/ — ändern — C2, C7
- client/peer/ — ändern — C2, C7
- client/interaction/ — ändern — C2
- client/handshake/case.go — ändern — C2, C7
- client/handshake/pase.go — ändern — C2, C7
- client/handshake/server.go — ändern — C2, C7
- client/handshake/resumption.go — ändern — C7
- controller/ — ändern — C2, C7
- controller/client/ — ändern — C2, C7
- controller/camera/ — ändern — C2, C7
- controller/camera/reports.go — löschen — C2
- controller/camera/reports_internal_test.go — löschen — C2
- controller/softwareupdate/ — ändern — C2, C7
- controller/internal/updates/ — neu — C2
- controller/commissioner/ — ändern — C2, C7
- controller/topology/ — ändern — C2
- controller/dcl/commission_test.go — ändern — C2
- controller/ble/scanner.go — ändern — C7
- binding/resolve.go — ändern — C2
- binding/release_test.go — ändern — C2
- binding/manager.go — ändern — C7
- bridge/bridgetest/commissioner.go — ändern — C2
- fabrictest/controller.go — ändern — C2
- fabrictest/controller_config.go — ändern — C2
- fabrictest/surface.go — löschen — C7
- fabrictest/ — ändern — C3, C6, C7
- node/client.go — ändern — C2
- node/client_fabric_internal_test.go — ändern — C2
- node/client_fabric_teardown_internal_test.go — ändern — C2
- node/binding_live_test.go — ändern — C2
- node/commissioner_control_live_test.go — ändern — C2
- node/groupsend_live_test.go — ändern — C2
- node/pending_state_paths_test.go — ändern — C2, C4
- node/export_test.go — ändern — C2, C4
- examples/reference-controller/ — ändern — C2
- internal/chiptool/gocert_camera_test.go — ändern — C2
- internal/chiptool/gocert_su_test.go — ändern — C2
- internal/chiptool/gocontroller_test.go — ändern — C2
- bridge/ — ändern — C3, C4, C7
- bridge/bridgetest/ — ändern — C3
- secure/operational/ — ändern — C3
- secure/sigma/sigma.go — ändern — C7
- node/security.go — ändern — C3
- node/session_events.go — ändern — C3
- cluster/core/ — ändern — C4, C6, C7
- internal/facadeseam/ — ändern — C4
- contract/commissioning.go — ändern — C4
- node/root.go — ändern — C1, C4, C6
- node/node.go — ändern — C1, C4
- node/local_acl.go — ändern — C4
- node/webrtc_requestor_acl.go — ändern — C4
- node/ota_provider.go — ändern — C4
- node/commissioning.go — ändern — C4
- node/facade_slots_test.go — ändern — C4
- node/ — ändern — C4, C6, C7
- node/config.go — ändern — C1, C6
- cluster/specserver/ — ändern — C5
- cluster/alarm/ — ändern — C5
- cluster/alarmbase/ — ändern — C5
- cluster/appliance/ — ändern — C5
- cluster/boolcfg/ — ändern — C5
- cluster/camera/ — ändern — C5
- cluster/closure/ — ändern — C5
- cluster/cover/ — ändern — C5
- cluster/energy/ — ändern — C5
- cluster/fan/ — ändern — C5
- cluster/filter/ — ändern — C5
- cluster/jointfabric/ — ändern — C5
- cluster/levelcontrol/ — ändern — C5
- cluster/light/ — ändern — C5
- cluster/lock/ — ändern — C5
- cluster/measurement/ — ändern — C5
- cluster/media/ — ändern — C5
- cluster/modebase/ — ändern — C5
- cluster/modeselect/ — ändern — C5
- cluster/netinfra/ — ändern — C5
- cluster/onoff/ — ändern — C5
- cluster/opstate/ — ändern — C5
- cluster/pump/ — ändern — C5
- cluster/sensing/ — ändern — C5
- cluster/servicearea/ — ändern — C5
- cluster/switch/ — ändern — C5
- cluster/thermo/ — ändern — C5
- cluster/threadbr/ — ändern — C5
- cluster/tls/ — ändern — C5
- cluster/valve/ — ändern — C5
- cluster/ — ändern — C5, C7
- cluster/globals.go — löschen — C7
- cluster/dataversion.go — ändern — C7
- cluster/spec/features.go — ändern — C7
- cluster/spec/specjson/lookup.go — ändern — C7
- cluster/spec/ — ändern — C5, C7
- script/clustergen/ — ändern — C5
- script/devicegen/ — ändern — C5
- device/ — ändern — C5, C6, C7
- endpoint/materialize.go — ändern — C6
- endpoint/defaults.go — ändern — C6
- endpoint/ — ändern — C5, C6, C7
- endpoint/endpointtest/endpointtest.go — ändern — C7
- internal/paritytest/ — ändern — C5
- examples/reference-bridge/ — ändern — C5, C6
- examples/quickstart-device/main.go — ändern — C1, C6
- examples/host-view/main.go — ändern — C1, C6
- eligibility/eligibility.go — ändern — C7
- diag/diag.go — ändern — C7
- surface/level.go — ändern — C7
- thread/otbr/client.go — ändern — C7
- im/ — ändern — C7
- store/ — ändern — C7
- secure/ — ändern — C7
- groups/ — ändern — C7
- docs/adr/0018-device-layer-and-node-facade.md — ändern — C8
- docs/adr/0025-facade-design-principles.md — ändern — C8
- docs/adr/0026-architecture-principles.md — ändern — C8
- docs/adr/0019-tcp-bdx-and-the-ota-requestor.md — ändern — C8
- docs/adr/0021-ota-provider-and-diagnosticlogs-over-bdx.md — ändern — C8
- notes/parity/matter_behaviour_findings.md — ändern — C8
- notes/review/plan-pr-c.md — neu — Plan

### Geteilte Dateien (jeder PR der Welle fasst sie an)

- CHANGELOG.md — ändern — C1–C7, C8
- README.md — ändern — C0, C1, C7, C8
- notes/parity/by_design.md — ändern — C8
- notes/review/wave-plan.md — ändern — C8
- docs/guides/advanced-seams.md — ändern — C8
- docs/guides/ports.md — ändern — C8
- docs/guides/migrating-to-the-facade.md — ändern — C1, C8
- docs/guides/observability.md — ändern — C8
- docs/guides/testing-in-process.md — ändern — C8
- docs/guides/thermostat.md — ändern — C1
- docs/getting-started/device.md — ändern — C8
- docs/getting-started/controller.md — ändern — C8
- docs/architecture.md — ändern — C1, C8
- docs/security.md — ändern — C8
- docs/matterjs-comparison.md — ändern — C8
- docs/adr/README.md — ändern — C8
- script/reachability/inventory.json — ändern — C8
- script/reachability/summary.md — ändern — C8
- script/citecheck/drift.json — ändern — C1–C7
- script/citecheck/summary.md — ändern — C1–C7
- script/citecheck/registers.json — ändern — C1–C7
- script/surfacecheck/surface.json — ändern — C8 (nur wenn bewegt: C1, C6)
- script/surfacecheck/summary.md — ändern — C8 (nur wenn bewegt)
- script/testparity/register.json — ändern — C2, C5, C6 (umbenannte Tests)
- script/coverfloor/floors.go — ändern — C8
- script/archcheck/layers.json — ändern — C0, C2, C7
- script/archcheck/archcheck_test.go — ändern — C7
- script/docscheck/ — ändern — C0, C2 (Liste der `internal/`-Pakete)
- script/aheadcheck/caught-up.txt — ändern — C1 (nur wenn die Regel dort steht; unverifiziert)
- internal/chiptool/testdata/chip-cases.golden.json — ändern — C8 (nur nach Fixture-Lauf)
- internal/chiptool/testdata/reference-bridge.pics — ändern — C6 (nur wenn Identify die PICS bewegt; unverifiziert)

apidiff führt keinen committeten Snapshot (Vergleich gegen den letzten Tag, `make apidiff-check` liest `CHANGELOG.md`).

### Erwartete Überschneidung mit PR B (zur Kontrolle gegen dessen Inventar)

`contract/**` (B: E11, E21, E7 — C nur `commissioning.go`), `cluster/**` ganz (B: E11, E7, E3 — C5, C6),
`cluster/specserver/**` (B: `Begin() *Tx` — C5), `cluster/core/{general_commissioning*,operational_credentials*,
access_control*,facade_seam}.go` und `internal/facadeseam` (B: Observer/ACL — C4), `bridge/**` (B: E3, E10, E21,
Listener-Factory, Establishing — C3, C4), `secure/operational/{manager,seam}.go` (B: Establishing, `CloseEntry` — C3),
`node/{security,node,root,config,local_acl,seam}.go` (B — C1, C3, C4, C6), `internal/nodeseam` (B: Socket-Factory — C1),
`fabrictest/device.go` (B: Socket — C3, C6), `device/**` (B: `device.New(ctx, …)` — C5), `endpoint/**` (B: E10 — C5, C6),
`client/exchange/**` (B: `SendOptions.OnTransmitted` — C2), `transport/udp` nur B, `clock` nur B, `mdns` nur B.

## 6. Konsumenten-Wirkung

Grep über `*.go` (ohne `vendor`, `.git`, `.claude/worktrees`), Zeilen-Treffer; nur gezählt, nichts migriert.
Gelesen an: **openccu-loom** 62595cf9 (Branch `docs/ha-loom-backend-current`, go-fabric v0.34.0), **go-ha2fabric**
6bc53a0 (`main`, v0.34.0), **go-fabric-ui** 316c50c (`main`, v0.34.0), **go-fabric-server** 8a76538 (`s18-live-check`,
v0.35.0). Die Repos stehen vor PR A; Treffer auf Bezeichner, die erst PR A bringt, sind hier nicht erfasst.

| E | Bezeichner | loom | ha2fabric | ui | server |
| --- | --- | ---: | ---: | ---: | ---: |
| E1 | `endpointtest.FakeStore` | 2 | 0 | 0 | 0 |
| E1 | `eligibility.Verdict`, `State`, `State…`-Konstanten | 13 | 68 | 1 | 0 |
| E1 | `cluster.AttrGlobal…` | 9 | 0 | 0 | 0 |
| E1 | `diag.Event` | 0 | 0 | 3 | 0 |
| E1 | `fabrictest.<Alias>` (13 Namen aus `surface.go`) | 3 | 28 | 0 | 0 |
| E1 | `camera.Signal` | 0 | 0 | 0 | 9 |
| E1 (O3) | `softwareupdate.Peer/Status/ConsentState/QueryImageRequest` | 0 | 0 | 3 | 1 |
| E1 (O3) | `device.SemanticTag/SourceKey/StringKey` | 20 | 45 | 7 | 27 |
| E1 (O3) | `surface.Level` | 4 | 0 | 0 | 1 |
| E1 (O3) | `specjson.Field/Encodable` | 0 | 0 | 0 | 4 |
| E5 | `RetiredExtensions`, `ExtensionRetired`, die ID als String | 1 | 0 | 0 | 15 |
| E9 | panikende Zwillinge (nur `thermo.NewThermostatServer`) | 2 | 0 | 0 | 0 |
| E9 | `node.Store{…}` | 1 | 1 | 0 | 1 |
| E12 | `.Root().<Server>` (nur Lesen: `BasicInformation.MatterRead`, `OperationalCredentials.MatterDataVersion`) | 6 | 0 | 0 | 0 |
| E16 | `camera.Reports`, `ErrReportsNotInstalled` | 0 | 0 | 0 | 2 |
| E16 | `.SoftwareUpdates()` | 0 | 0 | 7 | 6 |
| E20 | `client.Hooks`, `HooksFor` | 0 | 0 | 21 | 13 |
| E19 | `node.OTAConfig`, `OTAApplier` | 0 | 0 | 3 | 3 |

Null Treffer in allen vier: `exchange.Clock|Timer|SystemClock`, `handshake.PeerAddress`, `peer.ResumptionStore`,
`cluster.DataVersionTracker`, `bridge.SessionIntervals`, `binding.Entry`, `commissioner.TrustInfo`,
`sigma.SessionParameters`, `otbr.LeaderData`, `ble.CommissionedIdentity`; E2: `.SessionClosed(`,
`.AttachSessionRegistry(`, `.AttachCaseHandlerProvider(`, `.SetOnSessionClose(`, `.SetOnEvict(`; E9: `…With`-Konstruktoren,
`measurement.New…(`, die `core`-Konstruktoren aus §1.5, `.SetAttributes(`, `specserver.SetPatch(`, `pump.Optional…`; E12:
alle Hook-Setter und Fail-Safe-Operationen aus §1.5; E16: `softwareupdate.New(`, `OnUpdate…`, die Script-Hooks, das
Plumbing; E20: `peer.Context|Observer`, die drei Session-Setter, die ICD-`On…`.

Nicht zugeordnet (**unverifiziert**): `.Bridge()` 118 Zeilen in loom — die Stichprobe zeigt überwiegend looms eigene
Typen (`mqtt.Bridge()`, `wiring.Bridge()`); ein Muster auf `node….Bridge()` trifft im Hauptbaum 0 Zeilen.
`bridge.New(` 2 (loom) / 6 (ha2fabric) sind deren eigene `bridge`-Pakete bzw. `matterbridge` — ob loom
`thingfabric.dev/go-fabric/bridge` direkt startet (E2, O7), ist nicht geprüft; `go-fabric/bridge"` wird in den vier Repos
zusammen 9-mal importiert. go-fabric-server nutzt aus `softwareupdate` u. a. `NewImages`, `Images`, `ImagesConfig`,
`Manager`, `UpdateEvent`, `PeerUpdate`, `SoftwareUpdateInfo` — bei O6 (a) bleiben die Typen im Paket, `Manager` als
Rückgabetyp von `SoftwareUpdates()` bricht.
