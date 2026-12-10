# Wellenplan Klasse b (nach v0.37.0)

Stand: go-fabric `main` f410e3b59. Konsumenten gelesen an: openccu-loom 62595cf9 (Branch
`docs/ha-loom-backend-current`, nicht `main`), go-ha2fabric 67e3fc0, go-fabric-ui 316c50c, go-fabric-server 0a18d37.
Grundlage: Sonnet-Karte `read-b-status.md` (Karte, kein Zitat) + eigene Stichproben (§6). Was ich nicht selbst
gelesen habe, steht als **[U]** (unverifiziert). Größen sind Schätzungen, nicht gemessen.
Umfang: 39 Befunde, davon 2 erledigt (#115, #155), 1 ohne Änderung zu schließen (#142), **36 umzusetzen**.

In Arbeit und nicht überplant: #739, #741, #726 — das sind **Issues mit Branches** (`fix-739-close-ctx`,
`fix-741-multicast-windows`, `fix-726-resume-flake`, je ein gesperrter Worktree), noch keine Pull Requests
(`gh pr view` kennt die Nummern nicht). Ihre Pfade nehme ich aus dem Auftrag, nicht aus einem Diff.

## 1. PR-Schnitt

| PR | Inhalt | Befunde | Pfade | Agenten (disjunkt) | Größe | Start |
| --- | --- | --- | --- | --- | --- | --- |
| **B-1** cluster | Robustheit + Host-Setter + Seam-Rest in `cluster/` | #10, #12, #94, #118, #146, #147, #148, #149, #157, #170, #65 · #9, #15 | 1a: `cluster/{energy,tls,threadbr,light,levelcontrol,onoff,alarmbase,cover,opstate,measurement}`, `cluster/core/{scenes_attributes,network_commissioning_thread,access_control,binding,messages}.go`, `thread/otbr`, `script/clustergen/hosts.go` + regeneriertes `cluster/spec/tlscertificatemanagement` · 1b: `cluster/thermo`, `cluster/closure`, `cluster/camera/avsettings.go` | 2 | L | sofort |
| **B-2** bridge + im | Geräteseite Protokoll | im: #69, #107, #141 · bridge: #2, #27, #56, #57, #58, #112, #113 | 2a: `im/`, `im/subscription/`, neuer `internal/`-Seam für `Tick` · 2b: `bridge/` (ohne `bridge/*_test.go`-Massenumbenennung), `bridge/bridgetest`, `node/node.go` (Aufrufer #2/#56), `cluster/camera/provider_peer.go` (#113), `clock/` (#113) | 2, dann 1 Skript-Commit (Tick/Append/`*Request` in ~45 Testdateien, davon 27 in `bridge/`) | L | sofort |
| **B-3** Sicherheitspfad | `secure/` + CASE-Resumption | #74, #75, #76, #177 · #7 | 3a: `secure/sigma`, `secure/operational` · 3b: `secure/channel`, `groups/` · 3c: `client/handshake`, `client/peer` + deren Store-Implementierungen | 3, dann 1 Skript-Commit (#75-Umbenennung, ~50 Testdateien in `bridge/`, `node/`, `secure/operational/`) | L | 3b, 3c, #74, #177 sofort; **#75-Skript erst nach Merge von B-2 und #726** |
| **B-4** controller + client | Client-/Controller-API | #77, #79, #169, #152 · #175 | 4a: `client/interaction`, `controller/client`, `controller/commissioner` (Read-Aufrufer), `controller/controller.go` · 4b: `controller/dcl`, `controller/dcl/snapshot`, `script/dclsnapshot`, neues `internal/`-Paket, `README.md` §API stability | 2 | M | 4b sofort; **4a nach Merge von #739** (`controller/controller.go`, `client/exchange`-Aufrufer [U]) |
| **B-5** BLE (Nested) | Plattform-BLE | #16, #24, #158 | `ble/bluez`, `ble/esphome`, `ble/bluez/cmd/reference-controller` | 1 | M | **nach Merge von #739** (gleiche Module) |

Reihenfolge: B-1, B-2, B-4b parallel → B-3 (ohne #75) parallel dazu → nach #726/B-2: #75-Skript → nach #739: B-4a, B-5.
Fable liest vor dem Merge: ganz B-3; aus B-2 #107, #112, #113, #27, #56; aus B-1 #12, #146, #65 (ACL-Datei); B-4 #77.
Release danach (v0.38.0 + Nested wegen B-5) — außenwirksam, wie üblich Owner-Wizard am Ende, nicht Teil dieses Plans.
Release-Hinweis (#739, Review F4): `ble/bluez/central_linux_test.go` und `ble/esphome/commission_test.go` rufen seit #739 `ch.Close(ctx)`, ihre `go.mod` verlangt aber go-fabric `v0.37.0` (altes `Close()`); das nächste Nested-Release muss das `require` auf das go-fabric-Release mit #739 heben, sonst bauen die Tests ohne `replace` nicht (`nested-release-check` entfernt das `replace`).
Fixture-Lauf chip-tool: voraussichtlich keiner (keine Kompositions-/FeatureMap-Änderung); `make surface` nach B-1 als Beleg.

## 2. Je Befund

„Bruch" = CHANGELOG `### Changed`/`### Removed` mit Migration. Konsumenten-Treffer nur genannt (Migration auf dem anderen System).

### B-1 cluster

| # | Zielform | Quelle / Faktnotiz | Test | Bruch | by_design |
| --- | --- | --- | --- | --- | --- |
| 10 | Origin als Parameter durch `setLocked…` (Form `EvseServer.setLockedFrom`); das Atomic `cause` (`devicemanagement.go:171`) entfällt | — | paralleler Host-Set neben Invoke, `-race`; Origin je Einstieg | nein | nein |
| 12 | `pub`-Mutex über Snapshot **und** `SetAttributesFrom` in `certificates.go:268-272` und `client.go:201-205` (Form `camera.Provider.change`) | — (Fable liest fertig) | zwei verschränkte `publish`, die spätere Liste gewinnt; `-race` | nein | nein |
| 94 | Ein Weg je Kollaborator: `Config.Checker`/`Config.FailSafe` bleiben, `SetDependencyChecker` verlässt `tcmdef.Host` (Generator `script/clustergen/hosts.go:403ff`), `AttachFailSafe` entfällt; die Assertion `cfg.Certificates.(*CertificateManagement)` (`client.go:154`) wird ein Interface, das jede Host-Implementierung erfüllen muss — fehlt der Checker, Konstruktorfehler | chip `Tls::CertificateDependencyChecker` ist schon zitiert (`server_gen.go:272`); keine neue Aussage | Host-Implementierung von `Certificates` ohne Checker → Fehler; `go test ./script/clustergen/...` | **ja** (Konsumenten 0 Treffer) | nein |
| 118 | Konstruktor gibt Border-Router-Fehler zurück; nur „nicht unterstützt" wird geschluckt (eine Regel mit #157). Kein `Start(ctx)` — siehe WB-118 | — | Fake-BR mit Fehler → Konstruktorfehler; mit `CodeUnsupported` → Erfolg | Verhalten (Changed) | nein |
| 146 | `ColorControlServer.MatterApplySceneValues` nimmt Snapshot und rollt zurück wie `MatterInvoke`; `SceneValuesApplier.MatterApplySceneValues` gibt `error` zurück (`scenes_attributes.go:280`, drei Implementierer: `light`, `levelcontrol/scenes.go:99`, `onoff/server.go:552`); welchen Status RecallScene daraus macht → **Faktnotiz F-146 vor Umsetzung** | matter.js `packages/node/src/behaviors/scenes-management/ScenesManagementServer.ts` (Recall-Pfad, `#applySceneValues`), `…/color-control/ColorControlServer.ts`; chip `src/app/clusters/scenes-server/` | Writer lehnt ab → Attribute wie vorher, Status laut F-146 | **ja** (Interface; Konsumenten 0 Treffer) | **Kandidat**, falls matter.js nicht zurückrollt |
| 147 | `resetLatched(origin)`; Host-Einstieg `OriginHostSet`, Kommando `OriginCommand` | — | ein Test je Einstieg | Verhalten (Changed) | nein |
| 148 | Ohne `Mover`: geänderte IDs sammeln, nach Freigabe von `s.mu` `NotifyFrom(OriginCommand, …)` (Form `MatterWriteCommit`) | — | Listener sieht TargetPosition/OperationalStatus je Kommando | nein | nein |
| 149 | Ein Emit-Pfad; unmontiert antworten alle mit `specserver.ErrNotMounted` | — | drei Einstiege unmontiert → derselbe Fehler | Verhalten (Changed) | nein |
| 157 | Nur `CodeUnsupported` schlucken, jeden anderen Fehler (auch `ctx`) zurückgeben; `ThreadVersion` gibt den Config-Wert nur bei „nicht unterstützt" | Fehlertyp in `thread/otbr/client.go` **[U]** — Implementierer liest ihn zuerst | abgebrochener `ctx` und Transportfehler → Fehler | Verhalten (Changed) | nein |
| 170 | `PowerSourceConfig.Replaceability`; der Materializer ruft `NewPowerSource` mit dem Feld, das private Schreiben (`materializers.go:212`) entfällt | — | öffentlicher Konstruktor setzt Replaceability; Materializer-Ergebnis unverändert | nein (additiv) | nein |
| 65 | `RemoveFabricExtension`, `Binding.RemoveFabric`, `Messages.RemoveFabric` löschen; `MatterDropFabric` ist der eine Einstieg. `OperationalCredentials.RemoveFabric` bleibt (echter Aufrufer `node/node.go:1948`, `node/factory_reset.go:76`) | — (Fable liest das ACL-Diff) | Tests wandern auf `MatterDropFabric` und prüfen den Fehler | **ja** (Konsumenten 0) | nein |
| 9 | Alle Thermostat-Host-Setter geben `error` (`:736`–`:869`, `SetOccupied` `:1827`); `%w` ist schon da (`:926`) | — | Ablehnung je Setter als Fehler, `errors.Is` durch die Kette | **ja** — Treffer openccu-loom `internal/model/custom/climate/matter.go:310,312,322,326,336`, `matter_schedule.go:264,275` | nein |
| 15 | `closure.ControlServer`-Setter (`:702,:711,:721,:899,:920`) und `AvSettings` (`:354,:406,:415,:433,:447`) geben `error` (`ErrNotServed`, `ErrInvalidValue`); kein `_ = a.change(...)` | — | je Setter: verworfene Eingabe → Fehler, kein stilles Kürzen | **ja** (Konsumenten 0 Treffer) | nein |

### B-2 bridge + im

| # | Zielform | Quelle / Faktnotiz | Test | Bruch | by_design |
| --- | --- | --- | --- | --- | --- |
| 69 | `HandleGroupInvokeRequest`, `HandleGroupWriteRequest`, `HandleWriteRequest`, `EventLog.Append` löschen; `ValidateInvokeBatchWithin` übernimmt den Namen `ValidateInvokeBatch`; `Manager.Tick` hinter einen `internal/`-Seam (genutzt von 27 Testdateien in `bridge/`, je 1 in `conformance`, `device`, `examples/reference-bridge`) | — | bestehende Tests, per Skript migriert; `apidiff` | **ja** (Konsumenten 0; loom hält nur `*subscription.Manager`, `scenario_harness_test.go:47`) | nein |
| 107 | Element merken, nach dem Pfad dekodieren — Muster R2-P6-wire-0505 (`im/write.go:196`, `im/client.go:570`) für CommandFields (`invoke.go:381`, `:433`) und Event-Data (`client.go:781`) | **Fable-Gegenread vor Merge**: matter.js `packages/types/src/tlv/TlvObject.ts` (Reihenfolge der Member), chip `src/app/MessageDef/CommandDataIB.cpp` | Reihenfolge-Tests nach `im/attribute_data_order_test.go` (Fields vor Path, Data vor Path) | nein | nein |
| 141 | `Subscription.Close` → `close`; einziger Aufrufer `manager.go:253` | — | `apidiff`; bestehende Manager-Tests | **ja** (Konsumenten 0) | nein |
| 2 | `AnnounceFabric`/`WithdrawFabric` geben `error` wie `AnnounceCommissioning`; `node` (`node.go:874,876,913,1069`) loggt auf Warn und bricht AddNOC/Removal nicht ab (WB-2) | — | Publisher-Fehler kommt beim Aufrufer an | **ja** — Treffer openccu-loom `cmd/openccu-loom/matter_tcp_mode_test.go:126` (Test) | nein |
| 27 | `NewOperationalSessionLookup(get, descriptorFor, SessionResolvers{…})`: Pflicht-Resolver als Argument (fehlt → Fehler), optionale in einem Struct, die `With…`-Kette und `DescriptorResolutionWired`/`DescriptorResolutionReporter` (`session_descriptor.go:132-140`) entfallen; die optionalen Fähigkeiten antworten ohne Resolver `ok=false` | — (Fable liest: Pflichtport, Sitzungspfad) | Konstruktor ohne Descriptor-Resolver → Fehler; `required_ports_test.go` | **ja** (Konsumenten 0) | nein |
| 56 | Eine Methode `EmitFabricRemoved(ctx, idx)` mit Sitzungsabbau; die ctx-freie Form und der Name `…Context` entfallen | matter.js `Fabric.ts:447-457` ist am Ort zitiert — Kommentar wird umgehängt, **Fable liest ihn einmal** (er trägt zwei Pins: `db021da0` und `b25ed960`, `bridge.go:2185-2192`) | bestehende Tests (19 Treffer über beide Namen) | **ja** (Konsumenten 0) | nein |
| 57 | `RunAckPumpOnce` → `runAckPumpOnce`, Doku berichtigt (6 Produktionsaufrufer); `bridgetest.AckPumpTick` bleibt der Testeinstieg | — | `apidiff` | **ja** (Konsumenten 0) | nein |
| 58 | `AckHandler`, `AttachAckHandler`, `noopAckHandler`, Feld und Aufrufstelle (`securechannel.go:536`) entfernen; Paketdoku `bridge.go:127` streichen | — | `required_ports_test.go`, docscheck | **ja** (Konsumenten 0) | nein |
| 112 | `groupNetMu` nur für Snapshot und Commit; Port (`Memberships`) und Socket (Join/Leave) außerhalb; Abgleiche hintereinander über `internal/serialqueue` statt über das Lock | — (**Fable liest vor Merge**) | Port ruft während des Abgleichs in die Bridge zurück → kein Deadlock; `-race` | nein | nein |
| 113 | Eigener Timer trägt eine eigene Ursache (`clock.WithTimeoutCause`, additiv); `Receive` meldet Peer-Verlust nur bei `context.Cause` = eigene Ursache (`ota_provider_link.go:891`), ebenso `cluster/camera/provider_peer.go` **[U Zeilen]** | matter.js `MessageExchange.ts:882-892`, `:670-681` schon zitiert; der Zugeständnis-Satz (`:870-878`) fällt → **Faktnotiz F-113** (kurz) + Gegenread | geerbte kürzere Deadline → kein Peer-Verlust, Sessions bleiben; eigener Timeout → Peer-Verlust | nein (`clock` additiv) | nein (Abweichung schließt sich) |

### B-3 Sicherheitspfad (ganz unter Fable-Gegenread; alle Änderungen verschärfen oder sind verhaltensneutral)

| # | Zielform | Quelle / Faktnotiz | Test | Bruch | by_design |
| --- | --- | --- | --- | --- | --- |
| 74 | `NewInitiator` und `ProcessSigma2(Sigma2)` löschen, `peerMode` entfällt; nur `NewPeerInitiator` + `ProcessSigma2Bytes`. Fixture-Tests, die eine feste Destination-ID brauchen, bekommen den Zufall über einen `internal/`-Seam [U ob nötig] | — | ~50 Teststellen migrieren; Parity-Fixtures unverändert grün | **ja** (Konsumenten 0) | nein |
| 75 | Stake-Formen unter den einfachen Namen: `OpenFromSigma(s Stake,…)`, `OpenFromSigmaAsInitiator(s Stake,…)`, `OpenFromPase(s Stake,…)`, `PersistResumption(ctx, rec)`; die stake-losen Formen gehen, Tests nehmen `sessionseam.OpenAt`. Offen für den Implementierer: `OpenFromSigmaWithStake` (Responder) hat **keinen** Produktionsaufrufer (mein Grep) — lesen, ob der Responder-Pfad ihn über `CompleteEstablishment` ersetzt hat; dann geht auch er | — | Skript-Umbenennung; `manager_stake_install_test.go` | **ja** (Konsumenten 0) | nein |
| 76 | Eine Keystream-Funktion: `Obfuscate` ruft `PrivacyKeystream`, die zweite AES-CTR-Schleife (`group.go:162-169`) entfällt; `Obfuscate` wird unexportiert, `Session.PrivacyKey`/`PeerPrivacyKey` gelöscht (nur Tests rufen sie) | — | Byte-Gleichheit beider Wege vor dem Zusammenlegen (Fixture), dann ein Weg | **ja** (Konsumenten 0) | nein |
| 177 | Beide „Mirrors matter.js"-Sätze (`manager.go:588-592`, `:2107-2109`) durch den Verweis auf `BD-Matter-IdleSessionReaper` ersetzen | **Faktnotiz F-177**: `Session.ts` (was `SESSION_IDLE_INTERVAL_MS` dort ist), `SessionManager.ts:564-572` am Pin; Opus schreibt, Fable liest | citecheck | nein | bestehender Eintrag, ggf. Zeilen nachziehen (`by_design.md:1302` nennt `manager.go:307`, `:1448`) |
| 7 | `ResumptionStore`: `ctx` zuerst, `Find…` gibt `(rec, found, err)`; `peer.Store` bekommt `ctx`. Fehlerfolge: Initiator und Responder loggen und fahren mit vollem CASE fort (WB-7); `StoreResumption` reicht den Aufrufer-`ctx` statt `context.Background()` (`store_resumption.go:49,58`) | **Faktnotiz F-7 vor Umsetzung**: matter.js `CaseClient.ts` (Resumption-Angebot), `CaseServer.ts:113-116`, `SessionManager.ts:880-886` — was ohne Record geschieht | Store-Fehler → volles CASE + Log, kein „kein Record" ohne Spur; abgebrochener `ctx` → Abbruch | **ja** (Konsumenten 0 Treffer auf die Namen) | Kandidat (Parity-Aussage: matter.js kennt den Fehlerfall nicht) |

### B-4 controller + client

| # | Zielform | Quelle / Faktnotiz | Test | Bruch | by_design |
| --- | --- | --- | --- | --- | --- |
| 77 | `MaxPathsPerInvoke()` und `Connect(ctx, opts)` als exportierte Member von `interaction.Provider`; die Assertionen (`invoke_batcher.go:149`) entfallen | **Faktnotiz F-77 vor Umsetzung**: `ExchangeProvider.ts:79`, `:130-132`, `PeerExchangeProvider.ts:30-32`, `ClientInteraction.ts:721`, `:756-764` — sind beide Pflicht-Member oder optional | fremder Provider wird gebatcht und vorverbunden | **ja** (fremde `Provider`: 0 gefunden, nicht erschöpfend) | nein |
| 79 | `interaction.New` löschen (kein Produktionsaufrufer), `Bind` bleibt; ein `Read(ctx, ReadRequest)` — `ReadWith` übernimmt den Namen, Aufrufer `commissioner/flow.go:615,742`, `noc_update.go:255`, `reconnect_probe.go:300` wandern | — | bestehende Tests migriert | **ja** (Konsumenten 0; loom ruft `fabrictest.ReadWith`, ein anderes Paket) | nein |
| 169 | Eine Form: Knoten entstehen nur über die `Registry`; `client.New` wird unexportiert, `Config` verliert die unexportierten Felder an einen internen Bau-Parameter (WB-169) | **Faktnotiz F-169**: `ClientNode.ts:105-133` und wer `ClientNode` am Pin baut; wie die Registry heute `New` ruft **[U]** | Knoten aus der Registry hat Quota und ICD-Client; `export_test.go:248` entfällt | **ja** | nein |
| 152 | `controller.ErrClosed` als eigener Sentinel, der **nicht** `ErrConfiguration` ist (WB-152) | — | `errors.Is(err, ErrClosed)` und `!errors.Is(err, ErrConfiguration)` | **ja** (Verhalten) — Treffer go-fabric-ui `fabricui/gofabric/gofabric.go:439,459`, `gofabric_test.go:190`; go-fabric-server `controllerapi/errors.go:67` | nein |
| 175 | `Fetch`, `FetchVendors`, `CDSignerKeyIDs` in ein Modul-`internal/`-Paket (nicht `controller/dcl/internal`: `script/dclsnapshot` könnte es nicht importieren); `PEMToDER`, `CheckTrustStoreCertificate` dorthin oder in ein zweites internes, das `dcl` und `snapshot` teilen; `DefaultGitHubConfig` unexportiert | — | `script/docscheck` (README §API stability), coverfloor `floors.go:349` nachziehen | **ja** (Konsumenten 0) | nein |

### B-5 BLE (nach #739)

| # | Zielform | Test | Bruch |
| --- | --- | --- | --- |
| 16 | WaitGroup auf Central-Ebene (Form `ble/esphome/gatt.go:458-462`), `Close` wartet auf `deliver` und `Disconnect` | kein Callback nach `Close` (Linux-Build; closecheck-Ausnahme fällt) | nein |
| 24 | führendes `ctx` in `esphome.NewCentral`, `bluez.NewCentral`, `bluez.NewPeripheral(WithOptions)` wie `wpasupplicant.New` | abgebrochener `ctx` beendet den Konstruktor | **ja** — Treffer go-fabric-server `internal/daemon/run.go:1142,1147`, `noderadio.go:32` |
| 158 | `DefaultAdapter`, `ErrNoAdapter`, `ErrServing` in eine Datei ohne Build-Tag (wie `ErrUnsupported`, `doc.go:60`) | `GOOS=darwin go build` eines Aufrufers | nein |

## 3. Nicht in dieser Welle / ohne Änderung schließen

- **#115, #155** — erledigt (54465fdc9); nur Register.
- **#142** — ohne Änderung schließen: kein Test-Schalter ist mehr öffentlich. `specificationVersion` und
  `withoutFailSafeHooks` (`node/config.go:212-221`) sind unexportiert und nur über `internal/nodeseam`
  (`node/seam.go:30`) bzw. `export_test.go` erreichbar — die Seam-Form des Moduls; `node/ota.go` hat keinen
  Harness-/TESTING-Treffer mehr. Der Vorschlag „Harness-Applier nach `examples/`" hat keinen Gegenstand mehr.
- **#118 `Start(ctx)`-Teil** — nicht übernommen: ADR 0027 hat keinen Abschnitt 5 und nennt kein `Start(ctx)` (Grep
  über die Datei); der Verweis der Review ist nicht nachvollziehbar.
- **#9 `%w`-Teil** — schon im Code (`thermostat_server.go:926`); nur Register.
- `fabrictest.ReadWith` (gleiche Doppelform wie #79, anderes Paket) — nicht Teil von #79; Kandidat für C2.

## 4. Angenommene Entscheidungen

| Nr. | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| WB-S1 | Schnitt | ein PR je Befund / fünf PRs nach Pfad / ein Wellen-PR | fünf nach Pfad | disjunkte Pfade = parallele Agenten; Sicherheitspfad getrennt lesbar; BLE hängt an #739 | gering |
| WB-S2 | Massenumbenennungen in Tests (#69, #75) | je Agent von Hand / ein Skript-Commit am Ende | Skript am Ende | „Edit by script"; `bridge/*_test.go` gehört sonst drei Agenten | gering |
| WB-118 | Fehler des Border Routers im Konstruktor | loggen / zurückgeben / `Start(ctx)` | zurückgeben, „nicht unterstützt" ausgenommen | Konstruktor hat schon `ctx` und `error`; eine Regel mit #157; der Host entscheidet über den Neuversuch | gering (Verhalten) |
| WB-146 | Scene-Recall mit ablehnendem Writer | nur Rollback / Rollback + `error` durch `SceneValuesApplier` | beides | ein verschluckter Fehler bleibt sonst an der Port-Grenze bestehen; der Status folgt F-146 | Bruch des Interface |
| WB-94 | Checker-Verdrahtung in `tls` | Assertion behalten / Interface + Konstruktorfehler | Interface + Fehler | E21: fehlende Pflicht scheitert bei der Konstruktion; kein stiller Host ohne Checker | Bruch, Generator |
| WB-65 | Fabric-Entfernung | Forwarder mit Fehler / löschen | löschen | ein Einstieg (`MatterDropFabric`), kein Altname | Bruch |
| WB-69a | Name der Batch-Prüfung | `…Within` behalten / einfacher Name | einfacher Name | eine Funktion je Operation; ein Bruch statt zwei | Bruch |
| WB-69b | `Manager.Tick` | öffentlich lassen / `internal`-Seam | Seam | keine Testfläche in der API; 30 Testdateien per Skript | mittel |
| WB-2 | `node` bei Announce-Fehler | AddNOC scheitern lassen / Warn-Log | Warn-Log | die Fabric ist committet; DNS-SD ist nachholbar, ein gescheitertes AddNOC nicht | gering |
| WB-27 | Form des Session-Lookups | Resolver-Struct für alles / Pflicht als Argument + optionales Struct / Port als Func-Struct | Pflicht als Argument + optionales Struct | die versteckte „verdrahtet?"-Probe existiert nur, weil die Pflicht optional aussieht; Host-eigene `SessionLookup` mit Capability-Interfaces bleibt möglich | Bruch |
| WB-56 | Name | `EmitFabricRemovedContext` / `EmitFabricRemoved(ctx,…)` | der einfache Name | `…Context` ist der Altname der Doppelform | Bruch |
| WB-58 | `AckHandler` | behalten (optionaler Port) / entfernen | entfernen | kein Aufrufer im Modul und in vier Konsumenten; der Tracker ist ausdrücklich nicht der Handler (`ackpump.go:48`) | Bruch, additiv zurück |
| WB-113 | Unterscheidung der Deadline | Dokumentieren wie heute / eigene Ursache | eigene Ursache | schließt die im Kommentar zugegebene Abweichung von matter.js | gering |
| WB-7 | Store-Fehler bei Resumption | Handshake abbrechen / volles CASE + Log | volles CASE + Log | Resumption ist eine Abkürzung; volles CASE ist die stärkere Prüfung, also keine Lockerung; Verfügbarkeit bleibt. **Vorbehalt F-7** | mittel |
| WB-75 | Namen der Stake-Formen | `…WithStake` behalten / einfache Namen | einfache Namen | Review II 153/159/160: kein öffentlicher Install ohne Stake — dann ist „WithStake" kein Unterschied mehr | Bruch |
| WB-76 | `Obfuscate` | exportiert lassen / unexportieren | unexportieren | einziger Aufrufer `group.go:118` | Bruch |
| WB-77 | Batching/Pre-Connect fremder Provider | optionale exportierte Interfaces / Member von `Provider` | Member (Vorbehalt F-77) | eine Form, keine Probe; `ReadPathsSupported` steht schon dort | Bruch |
| WB-169 | Knotenbau | Felder exportieren / nur über die Registry | nur Registry (Vorbehalt F-169) | ein Knoten ohne Besitzer ist halb gebaut (kein ICD, keine Quota); exportierte Felder ließen die zweite Form bestehen | Bruch |
| WB-152 | `ErrClosed` und `ErrConfiguration` | `ErrClosed` wrappt `ErrConfiguration` / getrennt | getrennt | „geschlossen" ist kein Konfigurationsfehler; wrappen ließe den Befund bestehen | Bruch (Verhalten), UI/Server-Mapping |
| WB-175 | Ort der DCL-Werkzeuge | `controller/dcl/internal` / Modul-`internal/` | Modul-`internal/` | `script/dclsnapshot` muss importieren können | gering |
| WB-142 | #142 | Felder entfernen / schließen | schließen | nichts Öffentliches übrig; Seam-Form des Moduls | — |
| WB-B5 | BLE vor oder nach #739 | parallel / danach | danach | gleiche Nested-Module, `closecheck` in #739 | — |
| WB-S3 | Agenten je PR (Ausführung, 2026-12-10) | zwei je PR wie §1 / einer je PR | einer je PR | ein Branch je PR, keine Integration zweier Worktrees; die Pfade waren ohnehin disjunkt zwischen den PRs | gering |
| WB-146r | #146 nach F-146 (revidiert, `.git/wave-b/fact-146-113.md`) | Rollback + Fehlerstatus / chip fail-fast / matter.js log-and-continue | matter.js: Applier gibt `error`, Szenen-Server loggt Warn, wendet die übrigen Cluster an, Recall antwortet Success, Szene bleibt aktiv (`ScenesManagementServer.ts:918-922`, `:461-462` @db91886c); Rollback nur in ColorControl | matter.js modelliert den Pfad und entscheidet; ein Attribut meldet keinen vom Host verweigerten Wert → `BD-Matter-ColorControl-SceneRecallRollback` | gering: eine Schleife |
| WB-94b | #94 Fail-Safe (Abweichung von der Zielform) | `AttachFailSafe` löschen / `Config.FailSafe`+`SetBreadcrumb` löschen | `AttachFailSafe` bleibt der eine Weg | `node/failsafe.go` registriert darüber `OnFailSafeExpired`/`OnCommissioningComplete`; ein Config-Feld könnte das nicht | gering |
| WB-94c | #94 TLS-Checker | Typ-Assertion / Methode am Port | `tls.CertificateLookup.SetDependencyChecker` mit `error`; abweichender Checker → `tls.ErrDependencyChecker` | E21: fehlende/konkurrierende Pflicht scheitert laut | gering |
| WB-157b | „nicht unterstützt" ohne otbr-Import in core | eigener Sentinel / `errors.ErrUnsupported` | `otbr.Error.Is(errors.ErrUnsupported)` | eine Regel, Importrichtung bleibt sauber | gering |
| WB-15b | unbekannter Stream in AvSettings-Settern | neuer Sentinel / `camera.ErrStreamNotFound` | vorhandener Sentinel | kein zweiter Name für denselben Fehler | gering |
| WB-149b | #149 Setter unmontiert | Fehler / Event verwerfen | Setter verwirft, Emit-Einstiege geben `ErrNotMounted` | wie `alarmbase`; kein Event auf Endpoint 0 (Fable-Urteil zu matter.js im Gegenread) | gering |
| WB-175a | #175 Pakete | ein / zwei `internal/`-Pakete | `internal/dclcert` + `internal/dclfetch` | ein Paket wäre ein Importzyklus (fetch braucht snapshot, snapshot braucht die Prüfung); zustandslos, daher kein Seam | gering |
| WB-175b | Vendor-Dateiformat | in `snapshot` exportieren / drittes Paket / Kopie | Kopie in `dclfetch`, Round-Trip-Test über `snapshot.LoadAt` | keine neue öffentliche Fläche | gering |
| WB-24a | Was das `ctx` der BLE-Konstruktoren begrenzt | Konstruktion / Lebensdauer des Radios (godbus `WithContext`, `conn.go:311` @v5.2.4 schließt die Verbindung bei Ende des ctx) | nur die Konstruktion (Dial, `GetManagedObjects`, erste Proxy-Dials, erster Browse); Leben bis `Close` | Form von `wpasupplicant.New` (`new_linux.go:16`); ein Radio, das mit dem Öffnungs-ctx stirbt, wäre eine zweite Lebenszeit neben `Close` | gering |
| WB-24b | `examples/reference-controller/cli.Options.Central`/`.Proxies` | Signatur behalten + Closure mit `context.Background()` / führendes `ctx` | führendes `ctx`; `pair` reicht seinen `timeoutCtx` durch | eine Form bis zum Aufrufer; `bluez.NewCentral` bleibt direkt zuweisbar (`ble/bluez/cmd/reference-controller/main.go:19`) | gering (Beispiel-API) |
| WB-24c | Bestehende eigene Schranken (`objectsTimeout`, `peripheralTimeout`, `ConnectTimeout`) | entfernen / behalten | behalten, das `ctx` verengt nur | ein Host mit `context.Background()` bleibt begrenzt wie bisher (`TestNew*IsBounded`) | gering |
| WB-24d | Was `ctx` am Bus-Dial von `ble/bluez` begrenzt (Review B-5, L1) | Dial umbauen (begrenzter privater Bus-Dial) / Doku auf das Gemessene | Doku: `ctx` wird vor und nach `ConnectSystemBus` geprüft und unterbricht es nicht, begrenzt jedes `AddMatchSignalContext` und `GetManagedObjects` (das zusätzlich eigene 5 s hat) (`bus_linux.go:84-110`, AddMatch `:103`) | der Umbau ist hier nicht testbar (kein System-Bus auf macOS/im Fake); ein begrenzter privater Dial bleibt spätere Option | gering |
| WB-16 | Wo `Close` auf `deliver`/`Disconnect` wartet | vor dem Bus-Close / nach `<-dispatched` | nach `<-dispatched`: nur die Signalschleife startet die Goroutinen, also liegt jedes `Go` vor dem `Wait`; ein `Disconnect` endet am geschlossenen Bus statt `disconnectTimeout` abzuwarten | Form `ble/esphome` `Central.wg`; ein C2-Abonnent darf `Close` nicht rufen (dokumentiert, wie beim Scan-Callback) | gering |
| WB-16b | closecheck-Ausnahme zu #16 | entfernen / keine | keine zu entfernen | gemessen: `exceptions` (`script/closecheck/closecheck_test.go:49-68`) hat keinen Eintrag `ble/bluez.central`; die Prüfung sieht nur `go` in Methoden, `central` startet `dispatch` in `newCentral` (Funktion), `connection` hat kein `Close`. Nach #16 enthält keine Methode von `connection` mehr ein `go` | — |
| WB-744a | #744 Empfangs-Interface unter Windows | Socket je Interface / aus der Quelle / `WSARecvMsg` über x/sys | aus der Quelle, wie matter.js (`NodeJsNetwork.getNetInterfaceForRemoteAddress`) | lesbar belegt; Zustellung je Interface unter Windows nicht belegbar; x/sys direkt wäre eine Owner-Entscheidung | gering, eine Datei |
| WB-744b | #744 Interface-Tabelle | je Datagramm / 5 min je Quelle (matter.js) / 5 s TTL | 5 s TTL | neue Adressen schneller sichtbar, Kosten begrenzt | eine Konstante |
| WB-754a | #754 A: BridgedDeviceBasicInformation eines Bridged-Geräts, das der Host nicht vollständig angibt | Modul-Default (VendorID/ProductID/ProductLabel) / `Validate`-Warnung / v0.37.0-Fläche behalten + Doku | v0.37.0-Fläche behalten; veralteten Apple-Kommentar in `endpoint/materialize.go` berichtigen; Kochbuch §3 nennt, was matter.js-basierte Bridges angeben; CHANGELOG korrigiert den ProductId-Rat | matter.js füllt nur UniqueID nach und liest nichts vom Root (`BridgedDeviceBasicInformationServer.ts:39-43`, `:80-87` @db91886c) — das Modul spiegelt das schon; was ein Gerät angibt, ist Hostentscheidung; Apples Bedarf unbelegt (kein Trace) | gering: ein Default wäre additiv nachrüstbar, dann als *Ahead of matter.js*-Eintrag |
| WB-754b | #754 B: Neustart — wiederhergestellte Subscription primt vor dem ersten Batch des Hosts | Facade zum Zurückhalten/Freigeben der Wiederherstellung / Bridged-Topologie persistieren / keine Facade, Reihenfolge im Host + Doku | keine Facade; Kochbuch §4/§6 vereinheitlicht (erster `Batch` vor `node.Start`); Test `TestRestartPrimesPartsListFromTheTreeBuiltBeforeStart` hält beide Reihenfolgen | matter.js stellt beim `online` über den vor `start()` gebauten Baum wieder her (`CommissioningServer.ts:258-262`, `ServerNetworkRuntime.ts:372`, `:424`), persistiert keine Topologie, kennt keinen Aufschub; seine Anwendungen fügen vor `start()` hinzu (Beispiel, HAMH) — go-fabric hat dieselbe Reihenfolge (`node/node.go` Start) | gering: falls je gewollt, ist Halten/Freigeben die nähere Option (der Host entscheidet weiter, wann der Baum vollständig ist) — dann additiv als *Ahead of matter.js*-Eintrag; Persistieren hat kein Gegenstück am Pin |
| WB-dep1 | `modernc.org/libc` mit sqlite v1.64.0 | auf v1.82.14 heben / bei v1.80.1 lassen | v1.80.1 | sqlite verlangt die libc-Version seines `go.mod` (`doc.go:42-48`, „Fragile modernc.org/libc dependency") | eine Zeile in `go.mod` |
| WB-dep2 | `modernc.org/memory` | v1.13.1 / v1.12.1 mit libc | v1.12.1 | Teil des von libc v1.80.1 verlangten Satzes; ein Allokator-Sprung ohne libc ist ungeprüft | eine Zeile in `go.mod` |
| WB-dep3 | Go 1.27.5, `GO_IMAGE`, golangci-lint v2.16.0, x/net/x/tools/x/mod, codeql-action (Sperrfrist läuft 12-11 bis 12-16) | jetzt ohne Sperrfrist / im Release-PR nachziehen, soweit die Frist dann abgelaufen ist | im Release-PR, nach Frist | die Sperrfrist ist die Regel von `dependabot.yml`; der Release-PR hebt ohnehin die Nested-Requires | was bis zum Release nicht reif ist, kommt mit Dependabot |
| WB-dep4 | `golang.org/x/exp` (apidiff) | neuester Commit / bleiben | bleiben | jeder neuere Commit verlangt eine x/tools-Pseudo-Version, das machte einen direkten Require zu einem ungetaggten Commit | eine Zeile in `go.mod` |
| WB-169b | #169: was aus `client.Config` wird, wenn `New` fällt | Per-Knoten-Felder behalten / `Config` = Vorlage der Registry (`FlushInterval`, `EventHistory`, `Logger`, `Clock`, `Rand`), Per-Knoten-Felder in den internen Bau-Parameter `nodeSpec` | Vorlage | ohne öffentliches `New` wären `ID`, `Peer`, `Interaction`, `Store` und die vier Commissioning-Felder tote öffentliche Felder — `nodeConfig` überschrieb sie schon (`registry.go:262-265` vor dem Umbau); eine Form | Bruch (Felder; Konsumenten 0) |
| WB-169c | #169: wie Tests einen Knoten ohne Registry bauen | Registry-Harness in jedem Test / `export_test.go` (`NodeConfig`, `NewNode`) im Paket + Seam `controller/internal/clientseam` (`LoadNode`) für `controller/camera` und `controller/internal/updates` | export_test + Seam | die zwei fremden Tests laden nur einen gespeicherten Knoten; ein Registry-Harness bräuchte Commissioner, Peers, Exchanges, Fabrics. Seam unter `controller/internal` wie `updateseam` (ADR 0035), kein Host erreicht ihn | gering |
| WB-79b | #79: Aufrufer mit Pfadlisten | Hilfsfunktion `ReadAttributes(ctx, paths...)` / Aufrufer bauen `ReadRequest` | `ReadRequest` | eine Form je Operation; die variadische Form war genau die Doppelform, die der Befund streicht. `bridgetest.Session.Read` (öffentlich, variadisch) bleibt — eigenes Paket, nicht im Befund | gering |
| WB-74b | #74 Fixture-Tests ohne feste Destination-ID | `internal/`-Seam für den Zufall / Test-Helper über `NewPeerInitiator` | Helper `newFixtureInitiator` je Paket (sigma, bridge, secure, mattercert) mit einem Verifier, der das Subjekt als erwarteten Peer meldet; kein Seam | die Responder ohne Resolver lesen die Destination-ID nicht; ein Seam wäre Fläche nur für Tests; die Bindung bleibt in jedem Produktionspfad unbedingt | gering, vier Testdateien |
| WB-74c | Reihenfolge in `ProcessSigma2Bytes` | erst dekodieren / erst Zustand prüfen | erst Zustand (`ErrSessionState`), dann dekodieren; Dekodierfehler ändert den Zustand nicht | ein Weg ersetzt `ProcessSigma2(Sigma2{})`-Zustandstests; verhaltensneutral bis auf die Fehlerpriorität | gering |
| WB-75b | #75 `OpenFromSigmaWithStake` (Responder, gleich etabliert) | als `OpenFromSigma(s Stake,…)` behalten / entfernen | entfernen | kein Produktionsaufrufer; der Responder installiert über `OpenEstablishing` + `CompleteEstablishment`; ein Einstieg je Rolle, keine Umgehung des Establishing-Zustands. Tests: Helper `openStaked` (genau diese Folge), `openSigmaFresh`, `openPaseFresh` je Paket, kein neuer Seam | Bruch, additiv zurück |
| WB-76b | #76 Rohschlüssel in `channel.Session` | Kopien behalten / entfernen | entfernen (nur die AES-CCM-Instanzen bleiben, `Close` verwirft sie) | einziger Leser waren die gelöschten Privacy-Accessoren; weniger Kopien von Schlüsselmaterial | gering |
| WB-7b | #7 Kontext der Schreib-/Löschpfade | Aufrufer-`ctx` überall / ohne Abbruch für das Vergessen | Lookups auf dem Aufrufer-`ctx`; Saves nach dem Handshake (CASE-Client und -Server) und Löschen (Peer-Delete, NoSharedTrustRoots, NOC-Update) auf `context.WithoutCancel(ctx)`; Peer-Save-Worker auf `context.Background()` (losgelöst, `Close` wartet) | ein abgebrochener Aufrufer darf keinen Record resumierbar zurücklassen: ein verlorener Löschvorgang ließe den alten stehen, ein verlorener Save den älteren Record des Peers (Review-Befund, korrigiert) | gering |
| WB-7c | #7 by_design | kein Eintrag / Eintrag | `BD-Matter-ResumptionLookupError` (gewöhnlicher Eintrag, kein *Ahead*-Register) | F-7: matter.js kennt den Fehlerfall nicht; Fable entscheidet, ob es eine *Ahead*-Zeile wird | gering |
| WB-7d | Geräteseitiger Lookup-Fehler (Responder `secure/sigma` `tryResume` über `node` resumptionLookup, Initiator `node/security.go` caseInitiatorProvider) | still wie bisher / Warn-Log, sonst unverändert | Warn-Log `case.resumption.lookup_failed` (mit Rolle) im Store-Adapter von `node`, nur für Fehler außer `ErrResumptionNotFound`; volles CASE wie bisher | eine Regel für beide Stacks: kein Lookup-Fehler ohne Spur; `secure/sigma` bleibt ohne Logger und ohne `store`-Import | gering |

## 5. Kritische Entscheidungen für den Owner

**Keine.** Geprüft gegen die Liste: keine Sicherheitseigenschaft wird gelockert (B-3 verschärft oder ist
verhaltensneutral), keine neue Abhängigkeit, keine Scope-Grenze, kein Widerspruch zu einer Owner-Entscheidung.
Zwei Vorbehalte, die eine Frage **werden**, wenn die Faktnotiz anders ausfällt:
- **F-7:** zeigt matter.js am Pin ein anderes Verhalten ohne Record als „volles CASE", ist WB-7 eine Abweichung auf
  einem Sicherheitspfad → Wizard.
- **F-146:** rollt matter.js bewusst nicht zurück (Ökosystem-Anpassung), ist der Rollback eine Abweichung → Eintrag
  in `by_design`, kein Wizard (kein Sicherheitspfad).
Das Release (v0.38.0 + Nested) ist außenwirksam und bleibt der übliche Wizard am Ende der Welle.

## 6. Korrekturen an der Sonnet-Karte (Stichproben am HEAD)

- **Rahmen:** #739/#741/#726 sind Issues mit lokalen Branches, keine offenen PRs.
- **#57:** sechs Produktionsaufrufer, nicht fünf — es fehlt `bridge/receive_dispatch.go:156`.
- **#75:** Produktionsaufrufer auch `node/security.go:849` (`OpenFromSigmaAsInitiatorWithStake`); die Karte nennt nur
  `:410` und `:1103`. `OpenFromSigmaWithStake` selbst hat keinen Produktionsaufrufer (Grep `OpenFromSigma[A-Za-z]*\(`).
- **#79:** „`ReadWith` loom test only" ist `fabrictest.ReadWith`
  (`internal/north/matteradapter/reconciler_replace_announce_test.go:24`), nicht `interaction`.
- **#69:** `Manager.Tick` hat keinen Produktionsaufrufer (`bridge/ackpump.go:689` ist `outbound.Tick`, ein anderer
  Typ), aber 30 Testdateien außerhalb des Pakets; `EventLog.Append` hat keinen Produktionsaufrufer, 16 Testdateien.
- **#56:** beide Formen rufen dasselbe `emitFabricRemoved` (`bridge.go:2200`, `:2347`), nur mit anderem `ctx`; wie der
  Sitzungsabbau daran hängt, habe ich nicht zu Ende gelesen **[U]**.
- **#118:** kein Nicht-Test-Aufrufer von `NewThreadNetworkCommissioning` im Modul (nur die Definition `:126`).
- **#177:** die Sätze stehen bei `:588-592` und `:2107-2109`; `by_design.md:1302` zitiert `manager.go:307` und
  `:1448`, die am HEAD nicht mehr dort liegen können (Datei > 2000 Zeilen verschoben) **[U, nicht nachgelesen]**.
- **#9/#15 Konsumenten** (in der Karte [U]): #9 trifft openccu-loom (sieben Stellen, §2), #15 keinen.
- **#152** (in der Karte „no breaking"): bricht Verhalten, sobald `ErrClosed` nicht mehr `ErrConfiguration` ist —
  go-fabric-ui bildet den geschlossenen Controller heute darüber ab (`gofabric_test.go:190`).
- **#169:** `client.New` hat außerhalb von `controller/client` keinen Nicht-Test-Aufrufer (Grep `client\.New\(`); den
  Aufruf in der Registry habe ich mit meinem Muster nicht gefunden **[U]**.
- Bestätigt: kein Nicht-Test-Aufrufer für `EmitFabricRemoved` (ctx-frei), `AttachAckHandler`, `RemoveFabricExtension`,
  `Binding.RemoveFabric`, `Messages.RemoveFabric`, `sigma.NewInitiator`, `ProcessSigma2`, `Session.PrivacyKey`,
  `PeerPrivacyKey`, die `*Request`-Formen, `ValidateInvokeBatch`, `interaction.New`; DCL-Helfer nur aus
  `script/dclsnapshot` und `controller/dcl/snapshot`; `Subscription.Close` nur `manager.go:253`.
- Nicht nachgeprüft, aus der Karte übernommen: #10, #16, #147, #148, #149, #157, #158, #170, #24 (Zeilen), #112.
