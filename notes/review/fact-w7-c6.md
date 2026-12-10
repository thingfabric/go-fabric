# Fact note W7 / C6 „`cluster/core` und `node.Config`" — Sicherheits- und Referenz-Gegenlesung, mit A56/A60/A66/A67

Gelesen: Worktree `go-fabric-w7-c6`, Branch `bc-w7-c6`, HEAD `ba9469b85`; Diff `ea6e15a74..ba9469b85`, gezielt je
Pfad (Nicht-Test-Code; Tests nur an Namen und am neuen Identify-Parity-Fall). Go-Zeilen unten am HEAD.
matter.js am Pin `db91886c` (`parity/schema.json:7` = HEAD von `../matter.js`), connectedhomeip `6170af84` (= HEAD
von `../connectedhomeip`).
**Nichts ausgeführt** (kein Test, kein Build, kein chip-tool): alles unten ist gelesen. „Gemessen" = an der Zeile
gelesen; „gefolgert" und „nicht geprüft" stehen so da.

Kurzurteil: **kein high, kein medium.** R1–R3, H1–H4, K1, Z1–Z3 geschlossen (R1 und H2 mit je einem Rest, low).
Arm/Expiry/Commit/Rollback in Verhalten und Reihenfolge unverändert; Commit/Rollback/Start der Credentials nur noch
über die Control, die die node unexportiert hält. Kein fail-open durch die versiegelten Varianten. A60: vier Stellen
geschlossen; die 25 Reststellen sind auf dem Draht nicht erreichbar, aber **keine** weist einen Nicht-Peer-Subject
mit gesetztem Fabric ab, und an drei Fail-Safe-Stellen gilt der Null-Subject als PASE (low, nur direkter Aufruf).
Identify stimmt; die Fassade kann den Typ aber nicht setzen (low). Neu: N1 (Race in `AttachCommissioningWindow`,
low), N2–N5 (low/none).

## Frage 1 — Befunde aus `fact-w6-c4.md`

| Befund | Stand | Beleg (gemessen) |
| --- | --- | --- |
| R1 Port-Vergleich panikt | **geschlossen, Rest R1' low** | `cluster/core/same_port.go:15-21`; benutzt in `general_commissioning.go:350` und `administrator_commissioning.go:332` |
| R2 Teil-Attach gegen Doku | geschlossen (Doku) | `bridge/bridge.go:2547-2552` „no server is published … leaves the earlier ones holding the port" |
| R3 Panic der Rolle überspringt PASE-Close | geschlossen | `general_commissioning.go:393-405`: Closer per `defer` vor `role.FailSafeExpired`; Test `attach_once_c6_test.go:97` (nicht ausgeführt) |
| H1 OpCreds-Exporte | geschlossen | `prepareFreshFailSafe`, `commitFailSafe`, `onFailSafeExpiry` unexportiert (`operational_credentials.go:865, :893, :956`), `ClearPendingState` entfernt; erreichbar nur über `FailSafeControl.PrepareCredentials/CommitCredentials/RollBackCredentials` (`failsafe_context.go:244-271`) |
| H1 Fenster-Setter | geschlossen | `SetFailSafeChecker`/`SetFailSafeExpirer` entfernt; `bridge.NewCommissioningWindow(cfg)` (`commissioning_window.go:236-252`), node: `node/commissioning.go:112-115` |
| A66 AdminComm-Setter | geschlossen | `SetController`/`SetIsFailSafeArmed`/`SetFabricCounter`/`SetVendorIDResolver` entfernt; Config (`administrator_commissioning.go:~222-250`), `AttachWindowController` einmalig (`:322-336`) |
| H2 `AttachCommissioningWindow` nach Start | **geschlossen ab Start, Rest H2' none–low, neu N1 low** | `bridge/bridge.go:2450-2473` (`ErrRequiredPortFixed`), Test `required_ports_test.go:289` |
| H3 exportiertes `GeneralCommissioning.Close` | geschlossen | `close` unexportiert (`general_commissioning.go:873`), `FailSafeControl.Close` (`failsafe_context.go:216-221`), node `node/node.go:1714, :1773` |
| H4 `Node.Root`-Doku | geschlossen | `node/node.go:1895-1907`; die Aussagen decken sich mit H1–H3 oben |
| K1 veraltete Kommentare | geschlossen | `general_commissioning_rollback.go:80, :92-93`; `general_commissioning.go:1265, :1348`; `operational_credentials.go:774-776`. `git grep` nach `onFailSafeExpired\|onFailSafeStarting\|post-arm hook\|Nil port: always` im Nicht-Test-Code: kein Treffer |
| Z1 `OperationalCredentialsCluster.cpp:558` | geschlossen | `failsafe_context.go:133`, `operational_credentials.go:614-615` |
| Z2 `FailsafeContext.ts:255-264` | geschlossen | ebenda `:134-135`, `:615-616` |
| Z3 | geschlossen | `general_commissioning.go:821-823` (`:90-116 at db91886c`), `operational_credentials.go:249-250` (`:276-279, :313-315`), `bridge/pase_close.go:146-147` (`:82-88 at db91886c`) |

- **R1' — low (Rest).** `samePort` prüft `reflect.Type.Comparable()`. Das ist für einen Struct-Typ mit einem
  **Interface-Feld** true; hält dieses Feld einen nicht vergleichbaren dynamischen Wert (Slice, Map, Func), panikt
  `a == b` weiterhin (Go-Spezifikation; `reflect.Type.Comparable`-Doc: „Even if Comparable returns true, the
  comparison may still panic"). Die Bridge (`commissioningSessions{b}`, `*CommissioningWindow`) ist nicht betroffen.
  Fix: `reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable()` (prüft dynamisch, Go ≥ 1.20) statt der
  Typ-Abfrage, oder `defer recover` → false.
- **H2' — none bis low (Rest, wie Pflicht-Ports).** Zwischen `node.New` und `Node.Start` ist das Fenster über
  `Node.Bridge().AttachCommissioningWindow(nil | anderes)` noch ersetzbar; AdministratorCommissioning hält dann das
  alte (einmalig), die Bridge ein anderes: CASE-Steal-Riegel und `EndCommissioning` lesen das neue
  (`bridge/pase_close.go:148-155`, an W6 gemessen). Entspricht der Regel „ab Start fest" der Pflicht-Ports
  (`node/node.go:1883-1887`). Nach `Stop` ist es wieder frei, die node ist aber nicht neu startbar
  (`node/node.go:1457-1458`, `ErrStopped`). Fix zusammen mit N1.
- **N1 — low (neu).** `bridge/bridge.go:2457-2472`: `w.setSessionOwner(b.closePASESessionsOnRevoke)` läuft **vor**
  der zweiten Prüfung unter `b.mu.Lock`; beginnt `Start` dazwischen, setzt der Rückweg `w.setSessionOwner(nil)`
  (`:2469`). Ist `w` das **bereits angehängte** Fenster (erneutes Attach desselben Fensters, während Start beginnt),
  verliert das laufende Fenster seinen Session-Owner: ein Revoke schlösse die PASE-Sitzungen nicht mehr über die
  Bridge (gefolgert aus `:2460-2463`, nicht ausgeführt). Sehr schmales Fenster, nur Host-Aufruf. Fix: den Rückweg
  nur gehen, wenn `w != b.commissioningWindow` (unter `b.mu` gelesen) — oder das Attach einmalig machen wie
  `AttachCommissioningSessions` (derselbe → No-op ohne Anfassen, anderer/nil → Fehler); das schließt H2' mit.

## Frage 2 — Arm / Expiry / Commit / Rollback gegen `ea6e15a74`

**Ergebnis: Verhalten und Reihenfolge unverändert. Schwere none.**

| Pfad | Basis | HEAD | Urteil |
| --- | --- | --- | --- |
| Start | `role.opCreds.PrepareFreshFailSafe` | `role.ctl.PrepareCredentials` → `o.prepareFreshFailSafe` (`node/root.go:852-857`, `failsafe_context.go:244-249`) | gleich; Rumpf unverändert (nur Umbenennung, `operational_credentials.go:865-877`) |
| Commit | `opCreds.CommitFailSafe` bzw. `wifiFailSafeCommit(opCreds, wifi)` | `ctl.CommitCredentials` bzw. `wifiFailSafeCommit(ctl, wifi)` (`node/root.go:862-871, :924-927`) | gleich, drei Fälle wie zuvor |
| Expiry | OpCreds-Rollback → Teilnehmer → Wi-Fi → (danach) `CloseFailSafeSessions` | `ctl.RollBackCredentials` → Teilnehmer → Wi-Fi (`node/root.go:876-886`), Closer per `defer` (`general_commissioning.go:398-403`) | gleiche Folge; neu nur: der Closer läuft auch bei Panic der Rolle |
| Stop | `GeneralCommissioning.Close` | `failSafe.Close` → `g.close` (`node/node.go:1714, :1773`) | gleich |
| Fenster-Verdrahtung | `SetFailSafeChecker(GC)`, `SetFailSafeExpirer(failSafe)` nach dem Bau | dieselben zwei Werte in der Config (`node/commissioning.go:112-115`) | gleich |
| AdminComm | `SetIsFailSafeArmed(GC.FailSafeArmed)`, Zähler/Resolver per Setter | dieselben Werte in der Config (`node/root.go:288-305`) | gleich |
| CommissioningComplete-Callback | `complete = wifi.OnCommissioningComplete → commissioned` | in `networkCommissioning` ausgelagert (`node/root.go:689, :709-712`), `:315` weist `complete` neu zu | gleich |

- **Nur noch über die Rolle erreichbar: ja (gemessen).** `FailSafeControl{` entsteht an einer Stelle
  (`general_commissioning.go:309`), `creds` wird in `NewOperationalCredentials` einmal gebunden
  (`operational_credentials.go:688-693`, `bindCredentials` `failsafe_context.go:230-235`: zweiter Server →
  `errCredentialsBound`), die node hält die Control unexportiert (`node/root.go:101`; Zugriff nur in
  `node/export_test.go:92`). Die exportierten Methoden von `GeneralCommissioning`, `OperationalCredentials`,
  `AdministratorCommissioning` (Liste per `grep '^func (. \*X) [A-Z]'`): kein Commit, kein Rollback, kein Close, kein
  ersetzender Setter mehr.
- **Host-Weg am Fail-Safe vorbei: keiner über Setter/Exporte gefunden.** Was bleibt (alles vor C6 schon so, none):
  der direkte Aufruf `Root().GeneralCommissioning.MatterInvoke` / `OperationalCredentials.MatterInvoke` mit
  selbstgebautem Subject (ein In-Prozess-Host kann jeden Subject bauen, siehe Frage 4); `OperationalCredentials
  .RemoveFabric` und `NotifyFabricRemoved` (Rümpfe **nicht geprüft**); am Fenster `SetPaseSessionCloser`,
  `SetPaseVerifierInstaller`, `SetFabricCounter`, `SetBlocked`, `EndCommissioning`, `OpenWindow`, `RevokeWindow`
  (`bridge/commissioning_window.go:260-1281`) — sie stören oder beenden ein Commissioning, committen aber nichts und
  lösen den Fail-Safe-Riegel nicht.
- **N2 — none (Notiz).** `CommitCredentials` ohne gebundenen Server ruft `complete(nil)`
  (`failsafe_context.go:256-262`). In der node unerreichbar (OpCreds wird in `buildRoot` gebaut, bevor Verkehr
  läuft). Ein Host, der die Server selbst baut und OpCreds mit der Control eines **anderen** GC baut, bekäme ein
  CommissioningComplete ohne Zeilen-Commit; die Zeile bliebe pending und fiele beim nächsten Start
  (`rollbackPendingAtStart`, `:685`) — fail-closed, aber still (gefolgert).
- **N3 — none (Notiz zu R3).** Bei einem Panic der Rolle setzt der innere `defer` zwar `closed`, die Zuweisung im
  Aufrufer (`general_commissioning_rollback.go:76`) findet aber nicht statt: die geschlossenen PASE-Ids gehen nicht
  in `rollbackClosedPase` (`:60-62`). Der Zähler `rollbackPaseCloses` steigt. Ohne Belang, solange der Panic den
  Prozess beendet; **nicht geprüft**, ob ihn jemand fängt.

## Frage 3 — fail-open durch die versiegelten Varianten von `node.Config`

**Ergebnis: kein neuer fail-open. Schwere none.** `Validate` läuft vor allem anderen (`node/node.go:325` →
`node/surface.go:127`), vor `resolveAttestation` (`:330`) und `cfg.Store.spec()` (`:341`).

- **Zeiger- und Fremdvarianten werden abgewiesen (gemessen).** Die Markermethoden haben Wertempfänger, also erfüllt
  auch `*AttestationMaterial`, `*StorePath`, `*MDNSOff` das Interface — genau der Fall, in dem
  `cfg.Attestation.(AttestationMaterial)` (`node/root.go:420`) still auf die Test-Kette fiele. `Validate` fängt ihn
  je Variante im `default`: Attestation `node/config.go:1135-1143`, Store `:879-897`, MDNS `:1170-1178`,
  TimeSynchronization `:1278-1284`. Typed-nil `AttestationProvider(nil)` → Fehler (`:1137-1140`).
- **Attestation.** nil → CSA-Test-Kette, dokumentiert (`node/config.go:77-82`), wie an der Basis (dort nil-Felder).
  `AttestationFromFiles` mit leeren Pfaden → Test-Kette (`node/attestation.go:35-36`,
  `secure/attestation/files.go:78-80`: nur wenn **alle vier** Pfade leer sind) — unverändert. Ladefehler → `New`
  scheitert, oder mit `BlockCommissioningOnError` Test-Kette plus gesperrtes Commissioning (`:37-40`) — unverändert.
  `AttestationMaterial{Chain: x, CertificationDeclaration: nil}` → Test-CD, dokumentiert (`config.go:940-941`),
  unverändert. Dass die node beim Betrieb mit Test-Material **nicht warnt** (kein Log gefunden per `grep`), ist
  Bestand, kein C6-Thema.
- **Store.** nil → Fehler; `StorePath{}` / `StoreDB{}` / halbes `StorePorts` → Fehler (`config.go:881-894`). Kein
  Sealer = Klartext-Store ist opt-in wie an der Basis (`config.go:820-833`; Basis `Store.Sealer`). Die alte Regel
  „Sealer schließt Credentials aus / braucht Path oder DB" ist erhalten (`:899-901`; `StorePorts` hat kein
  Sealer-Feld). `openStores` liest dieselben Felder aus `n.store` statt `n.cfg.Store` (`node/node.go:619-660`).
- **MDNS.** nil → eigener Responder (wie zuvor), `MDNSOff` → Noop, `MDNSAdvertiser{nil}` → Fehler
  (`config.go:1173-1175`). Eine unbekannte Variante käme in `responderOf` (`node/mdns.go:71-79`) auf `ok=false` →
  Noop, also „nicht ankündigen" — und wird ohnehin von `Validate` abgewiesen.

## Frage 4 — A60

**Vier Stellen geschlossen (gemessen):** `binding.go:416-418` (writeChanged), `access_control.go:960-970`
(writeFabric), `access_control_auxiliary.go:288-289` (requestFabricOf; dazu `:69`, `:239`), `messages.go:300-302`;
zusätzlich AdministratorCommissioning `:434`, `:541`. Alle über `Subject.FabricView` (`contract/subject.go:159-168`):
Internal → (0, kein Request), Peer → sein Fabric, alles andere → Fabric 0 als Request. Vier Tests
(`non_peer_subject_test.go:35, :48, :66`, `non_peer_subject_internal_test.go:17`), nicht ausgeführt.

**Die Reststellen (25 gemessen, `grep 'SubjectOf(…).Fabric'` im Nicht-Test-Code von `cluster/core`):**

- **Draht: nicht erreichbar, none.** `TopologyDispatcher.CheckACL` weist jeden Subject, der nicht PASE/CASE/Group
  ist, mit UnsupportedAccess ab (`endpoint/dispatcher.go:1689-1697`), CASE/Group ohne Fabric ebenso (`:1698-1708`).
  Die modulinternen `InternalSubject()`-Aufrufe (per `grep`, 20 Stellen) setzen kein Fabric.
- **Direkter Aufruf: keine der 25 ist „harmlos, weil der Null-Subject abgewiesen wird" im Sinn von A60.** Die
  `fabric == 0`-Abfragen weisen nur den Subject **ohne** Fabric ab; ein von Hand gebauter
  `Subject{AuthMode: None|Internal, Fabric: X}` gilt an jeder dieser Stellen als Fabric X. Ausnutzbar ist das nicht:
  wer den Server direkt ruft, kann ebenso `AuthModeCASE` mit Fabric X bauen. **Schwere low (Konsistenz), kein
  Rechtegewinn.**

| Gruppe | Stellen | Verhalten bei Nicht-Peer-Subject |
| --- | --- | --- |
| A: Fabric 0 abgewiesen, Fabric X angenommen | `groups.go:188`, `icd_management.go:1061`, `group_key_management.go:933, :1213`, `groupcast.go:492`, `scenes_management.go:1044`, `ota_software_update_requestor.go:583`, `operational_credentials.go:2720, :2831`, `vid_verification.go:51` | Null-Subject → UnsupportedAccess; mit Fabric X wie ein Peer von X |
| B: zuvor „CASE nötig" geprüft | `commissioner_control.go:297, :390`, `ota_provider.go:373` | die CASE-Prüfung davor; `ota_provider.go:370` ist `caseauth.IsCASE(ctx)`, das Kriterium in `commissioner_control.go` **nicht geprüft** |
| C: **Fabric 0 = PASE** | `general_commissioning.go:661` (ArmFailSafe), `operational_credentials.go:778` (failSafeRequired), `:1968` (CSRRequest), `network_commissioning_wifi.go:1188`, `network_commissioning_thread.go:406` | der **Null-Subject** zählt als PASE-Sitzung vor AddNOC: `FailSafeArmedFor(…, 0)` trifft einen über PASE gescharften Fail-Safe (`general_commissioning.go:1477-1483`), ArmFailSafe nimmt ihn als PASE-Arm |
| D: Vergleich/Protokoll, kein Zugriff | `operational_credentials.go:924, :1091, :2705`, `general_commissioning.go:1096` (0 oder PASE → InvalidAuthentication), `general_diagnostics.go:731` (DeviceLoad je Fabric), `ota_software_update_requestor.go:693`, `time_synchronization_features.go:787` | Fabric X fließt in Vergleich, Stempel oder Ausgabe |

- **A60-R — low.** Gruppe C ist die, für die die Annahme „Null-Subject abgewiesen oder Fabric 0 passt nicht" **nicht**
  gilt: Fabric 0 passt dort gerade, als PASE. Auf dem Draht ohne Wirkung (CheckACL), im direkten Aufruf gleichwertig
  zu einem gebauten PASE-Subject. Fix (ein Schritt für alle 25): eine Methode an `contract.Subject`, die den
  zugreifenden Fabric nur für einen Peer liefert und sagt, ob es einer ist — z. B. `AccessingFabric() (fabric, ok)`
  mit `ok = IsPeer()` —, und in Gruppe C `!ok` als „kein Fail-Safe-Inhaber" (FAILSAFE_REQUIRED bzw.
  UnsupportedAccess) behandeln statt als PASE. Kein Blocker für C6; als eigener Posten führen, nicht als erledigt.

## Frage 5 — Identify (#137)

**Ergebnis: stimmt mit matter.js. Schwere none; ein low zur Reichweite, ein low Zitat.**

- matter.js am Pin (gemessen): `IdentifyServer.ts:37-40` — `initialize` setzt `identifyType = None` nur, wenn der
  State keinen trägt. `:130-132` `override identify`, `:134-139` `override triggerEffect` (emit `:138`).
  `identify.element.ts:22`: IdentifyType `access: "R V"`, `conformance: "M"`; Enum `:34-40` None=0 … Actuator=5.
- go-fabric (gemessen): Default None = Nullwert von `IdentifyConfig.Type` (`cluster/core/identify.go:161-169`),
  Wert > Actuator → Fehler (`:184-186`), serviert `uint8(i.identifyType)` (`:410`), Schreiben weiter verweigert über
  `identifyInst.ValidateWrite` (`:422-427`). Dass das UNSUPPORTED_WRITE ergibt, prüft der neue Fall
  `identify_type_parity_matterjs_test.go:24-57` (gelesen, **nicht ausgeführt**); dass matter.js ein Schreiben auf
  ein „R V"-Attribut mit UnsupportedWrite beantwortet, ist **gefolgert** aus dem Modell, nicht an matter.js'
  Schreibpfad gelesen.
- Zitate: `:37-40 at db91886c` (identify.go:166-167, Test `:20-21`) und `:130-139 at db91886c` (identify.go:204-205,
  `contract/identify.go:17-18`, `device/identify.go:24-25`) treffen.
- **I1 — low (Zitat, gemischter Pin).** `contract/identify.go:19`: „effectTriggered (:91-105, :133-135 at
  db021da0)" steht jetzt im selben Satz neben `:130-139 at db91886c`. Am Pin: `startIdentifying.emit` `:97`
  (Methode `:93-99`), `stopIdentifying.emit` `:105` (`:101-107`), `effectTriggered.emit` `:138` (`:134-139`); an
  db021da0 lagen sie bei `:96`, `:104`, `:134` (`git show db021da0:…`). Fix: `(:93-107, :134-139 at db91886c)`.
  Ebenso unverändert alt: `identify.go:433` „:57-58, :108-114 at db021da0" — am Pin `:58-59` und `:109-115`.
- **I2 — low (Reichweite von #137).** Der konfigurierte Typ ist nur für den erreichbar, der `core.NewIdentify`
  selbst ruft. Die zwei Erbauer im Modul geben keinen Typ: `endpoint/types.go:644` und `node/root.go:574`
  (`IdentifyConfig{Clock: …}`); `device` und `contract` tragen kein IdentifyType-Feld (`grep IdentifyType endpoint
  device contract node`: nur `endpoint/types.go:646`, ein Kommentar). Über die Fassade serviert also weiter jeder
  Endpunkt None. In matter.js setzt die Anwendung den State je Endpunkt. Fix oder ausdrücklich als Folgeposten
  führen: Typ an der Quelle des Assemblers (`contract`/`device`) durchreichen.

## Sonstiges aus dem Diff

- **N4 — low (veralteter Kommentar).** `cluster/core/administrator_commissioning.go:181` nennt
  `[AdministratorCommissioning.SetFabricCounter]`; den Setter gibt es nicht mehr → `[AdministratorCommissioningConfig].FabricCounter`.
- **N5 — low (Doku, Regel „Seite im selben PR").** `docs/guides/` nennt die entfernte Form weiter:
  `operations.md:15, :52, :55, :231, :276` (`Config.Store.Path`, `Store.DB`, `Config.Advertiser`,
  `Network.MDNS.Off`), `persistence.md:6, :8, :41, :174-175`, `ports.md:83`, `migrating-to-the-facade.md:23, :32, :33`
  (Zieltabelle „wohin migrieren", zeigt auf die alte Form), `examples/reference-bridge/README.md:26, :368, :375`,
  Kommentare `examples/reference-bridge/main.go:24, :306`, `persist.go:12`, `fabrictest/device.go:17`. Per `grep`
  gefunden, die Stellen nicht einzeln im Zusammenhang gelesen.
- Neue bzw. nachgezogene Referenzzitate im Diff, am Pin gemessen und zutreffend:
  `AdministratorCommissioningLogic.cpp:53` und `:94` (`VerifyOrReturnError(failSafeContext.IsFailSafeFullyDisarmed(), …kBusy)`),
  `GeneralDiagnosticsServer.ts:51-52` (DataModelTest als Default), `GeneralCommissioningServer.ts:82-88`.
  Nicht geprüft (verschobener Bestandstext, alte Pin-Angabe): `AdministratorCommissioningServer.ts:201 at db021da0`,
  `GeneralDiagnosticsServer.ts:235-251 at db021da0`, `DeviceCertification.ts:185`,
  `OperationalCredentialsServer.ts:560-572 at db021da0`, `NetworkCommissioningWiFiDriver.cpp:135-167`,
  `NetworkCommissioningCluster.cpp:984-1014`, `CameraAvSettingsUserLevelManagementLogic.cpp:334-407`.
- **Nicht geprüft:** A56 (`SetAttributes(Patch)`, specserver/media/camera) — kein Sicherheitspfad, nur am Diffstat
  gesehen; C6 Schritt 1 außerhalb der genannten Pfade (die übrigen `…Config`-Konstruktoren in `cluster/core`);
  CHANGELOG-Text; alle Tests bis auf die genannten.
