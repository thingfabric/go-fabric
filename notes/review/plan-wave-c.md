# Wellenplan Klasse c (nach v0.38.0)

Stand: go-fabric `main` ffd8fde1c. Konsumenten gelesen an: openccu-loom 62595cf9 (Branch
`docs/ha-loom-backend-current`, nicht `main`), go-ha2fabric da64bf2, go-fabric-ui f4d4c02, go-fabric-server 1495144.
Referenzen: matter.js db91886cbe74 (`git -C ../matter.js rev-parse HEAD` = `parity/schema.json:7` `sourceCommit`),
connectedhomeip 6170af8461b (`git -C ../connectedhomeip rev-parse HEAD`; dass das Harness-Image denselben Commit
trägt: **[U]**).
Grundlage: Sonnet-Karte `.git/wave-c/read-c-status.md` (Karte, kein Zitat) + eigene Stichproben (§6). Was ich nicht
selbst gelesen habe, steht als **[U]**. Größen sind Schätzungen, nicht gemessen. Konsumenten-Treffer mit „(Karte)"
sind Obergrenzen aus der Karte, die übrigen von mir gezählt (`grep -rn --include='*.go'`).
Umfang: 49 Befunde, 0 erledigt, **1 ohne Änderung zu schließen (#91)**, **48 umzusetzen** (davon #23 und #39 mit
eingeschränktem Ziel, §3).

## 1. PR-Schnitt

Ein Agent je PR (WB-S3). `script/clustergen` gehört immer nur einem PR: C-G1 → C-G2 → C-G3 strikt nacheinander,
jede Generator-Änderung als Template-Änderung + Regeneration (`go run ./script/clustergen`), nie als Patch einer
`*_gen.go`. Die anderen Generatoren (`script/generate_matter_schema.go`, `script/devicegen`) sind disjunkt davon.

| PR | Inhalt | Befunde | Pfade | Größe | Start / Abhängigkeit |
| --- | --- | --- | --- | --- | --- |
| **C-0** Fundament | ein `Privilege` (+`AuthMode`) im Fundament; Schema-Maps unexportiert; typisierte Konformität | #33 (ohne `cluster/spec`), #19, #125 | `datatype`, `contract/matter.go`, `store/acl.go` + Stores, `schema/` + `script/generate_matter_schema.go`, `im/dispatcher.go`, `im/group.go`, `endpoint/dispatcher.go`, `device/type.go`, `device/device.go`, Privilege-Konstanten in `cluster/core/access_control.go:236-246` | L | sofort |
| **C-S1** CASE-Responder | je eine Sigma1-/Sigma3-Form, Sentinel | #73 | `secure/sigma`, Aufrufer `bridge/handlers.go`, `bridge/securechannel.go` (nur `:2726`, `:2765` + Handler-Interface), `client/handshake/server.go` | M | sofort |
| **C-S2** Session + Transport | `operational.Entry` unveränderlich nach außen; `ExchangeKey`; `SessionUnicast` | #162, #163, #34 | `secure/operational`, `node/security.go`, `transport/mrp/ack.go` + Aufrufer (`bridge/ackpump.go`, `bridge/reply.go` Ack-Stellen), `transport/message` + Aufrufer | M | sofort |
| **C-S3** Controller | `PairOptions` ohne `Edit`; ein Vendor-Typ, ein begrenzter DER-Decoder; Kamera-Request/-Eigentum typisiert | #82, #87, #37, #161 | `controller/controller.go`, `controller/facade_types.go`, `controller/attestation/cd.go`, `controller/dcl/crl.go`, `controller/dcl/snapshot`, neues `internal/der`, `controller/camera` | L | sofort |
| **C-I** Event-Read | ein `NewEventReports` | #139 | `im/read.go`, `im/event_filter.go`, `bridge/{subscribe_dispatch,receive_dispatch,subscription_reestablish}.go`, `bridge/subscribe.go` (nur `:407`, `:2254`) | M | sofort |
| **C-B** kleine Typen | konkrete Rückgaben, versiegelte Nachricht, Store-Suite | #44, #35, #71 | `ble/bluez` (Nested), `examples/ble-wifi-light/main.go`, `examples/reference-controller/cli/pair.go`; `bdx/`; `endpoint/identity.go`, `endpoint/{memstore,sqlitestore,endpointtest}` | M | sofort |
| **C-U** Surface | typisierte Diff-Werte, Gründe, Level-Herkunft | #127 | `surface/` | M | sofort; go-fabric-ui in derselben Welle (TS-Parser `ui/src/lib/pages/node/surface.ts:13`) |
| **C-K** `cluster/core` Typen | nur generierte Enums/Structs; ein Fabric-Entfernungsweg; Fabrics-Port ein Schreiber; Messages-Presenter | #28, #29, #106, #39, #93, #143, #17 | `cluster/core`, `store/port.go` + `store/fabric.go` + Stores + `store/storetest`, `cluster/tls`, `cluster/jointfabric`, `cluster/thermo/atomic.go`, `node/jointfabric.go`, `cluster/specserver/written.go`, `examples/reference-bridge/{light_switch,messages}.go` | L | **nach C-0** (`access_control.go`, `store/`) |
| **C-G1** clustergen I: Modell + Ports | typisierter `Access`, `HasFeature(Feature)`; Enum-Typen in Port-Signaturen; eine Port-Methode je Kommando + Status-Enum; Basistypen abgeleiteter Cluster; `spec.Privilege` entfällt | #40, #41, #47, #103, #33-Rest | `script/clustergen`, `cluster/spec` (regeneriert + `model.go`), `cluster/specserver/instance.go`, Port-Implementierer `cluster/{opstate,camera,lock,modes…}`, `examples/reference-bridge/fleet_kitchen.go` | L | **nach C-0**; F-103, F-47 vorher |
| **C-G2** clustergen II: Host-Fläche | Accessor je Cluster, `Wrap` intern + ID-Prüfung; typisierter Accessor je Gerätetyp; typisierte Nullable im `Patch`, ID-Listen weg; `Initial` typisiert; eine Nullable-Form; `configFrom` generiert | #102, #45, #46, #43, #89, #124 | `script/clustergen`, `script/devicegen`, `cluster/spec/{codec,value}.go`, `cluster/specserver/{wrapper,patch,server,declaration}.go`, `cluster/onoff`, `cluster/camera/avstream.go`, `device/`, `examples/reference-bridge` | L | **nach C-G1** |
| **C-M** Messwerte + Thermostat | ein Server je Cluster; Tracker nicht mehr in der Methodenmenge; tdef-Typen in der Thermostat-API | #99, #23, #38 | `cluster/measurement`, `cluster/sensing`, `bridge/subscribe.go` (Zwillings-Events `:2888-2889`, `:3321`), `cluster/thermo/thermostat_server.go` | M | **nach C-I** (`bridge/subscribe.go`) und **C-G1** (tdef-Signaturen stabil); F-99 vorher |
| **C-G3** Client | IM-Server als eigener Typ; ein `ReadRequest`; Requests tragen ihren Pfad; getrennte Pfadtypen; typisiertes Read-Modify-Write | #80, #81 · #48, #104, #105 | `client/interaction`, `controller/client`, `node/client.go`, `controller/serve.go` · `script/clustergen` (Request-Template), `im/path.go` + Pfad-Nutzer in `bridge/`, `groups/`, `fabrictest/`, `examples/reference-controller` | L | #80/#81 sofort; **Generator-Teil nach C-G2 und C-I**; F-48, F-105, F-80 vorher |
| **C-E1** Funktionen Sicherheitspfad | Validierung / Staging / Commit / Notify | #67, #72 | `cluster/core/{access_control,operational_credentials}.go`, `im/write.go`, `endpoint/{dispatcher,materialize}.go` | M | **nach C-K, C-0, C-G2** (gleiche Dateien) |
| **C-E2** Controller-Struktur | Manager teilen, ein Dependency-Interface; `AddController` über `controller.New` | #84, #101 | `controller/internal/updates`, `fabrictest/` | M | **nach C-S3, C-G3** |
| **C-E3** Bridge | Typeswitch → Definition; Zerlegung nach ADR 0005 neu (E4) | #26, #61 | `bridge/` | XL | **zuletzt**; beginnt mit Fable-Brief (ADR-0005-Amendment), dann ≥3 PRs nacheinander — in diesem Plan nicht weiter geschnitten |
| **C-Z** Statuscode | ein `contract.Status`, `im.StatusCode` entfällt | #31 | modulweit, ein Skript-Commit | L (mechanisch) | **allerletzter PR vor dem Release** (berührt ~5500 Stellen, §6) |

Reihenfolge: C-0, C-S1, C-S2, C-S3, C-I, C-B, C-U und C-G3 (#80/#81) parallel → nach C-0: C-K und C-G1 parallel
(C-G1 fasst `cluster/core` nur in seinem letzten, per Skript erzeugten Commit an: `HasFeature`-Aufrufer, nach Rebase
auf C-K) → C-G2 → C-M, C-G3-Rest → C-E1, C-E2 → C-E3 → C-Z.
Fable liest vor dem Merge: ganz C-S1, C-S2 (#162), C-S3 (#82, #87), C-I, C-K, C-0 (#33), C-E1; aus C-G3 #80; aus C-G1
die `Access`-Leser (`cluster/spec/model.go:44ff`); jede neue oder umgehängte `// Mirrors matter.js …`-Zeile.
Release danach (Hauptmodul + Nested wegen #44) — außenwirksam, Owner-Wizard am Ende, nicht Teil dieses Plans.
Fixture-Lauf chip-tool: C-G1 (Port-Signaturen), C-M (#99) und C-K (#17) können die Fläche des Referenz-Daemons
bewegen — `make surface` nach jedem als Beleg, Fixture-Lauf nur bei Differenz.

## 2. Je Befund

„Bruch" = CHANGELOG `### Changed`/`### Removed` mit Migration. Konsumenten: L=openccu-loom, H=go-ha2fabric,
U=go-fabric-ui, S=go-fabric-server; Treffer messen die Migration, nie ein Veto. F = Faktnotiz vor Umsetzung (§5),
G = Fable-Gegenread vor Merge.

### C-0 Fundament

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 33 | **Ein** Typ `datatype.Privilege` (+ `datatype.AuthMode`), WC-33: `contract.Privilege` (`contract/matter.go:223`), `store.Privilege`/`AuthMode` (`store/acl.go:16`, `:28`), `contract.AuthMode` (`contract/subject.go:16`) entfallen; `im.ACLChecker.CheckACL`, `MinReadPrivilege`, `MinWritePrivilege` (`im/dispatcher.go:83`, `:102`, `:119`), `endpoint/dispatcher.go:1766`, `:1896` und die generierten Tabellen (`schema/attribute_access_gen.go:16`, `:181`, `schema/fabric_scoped.go:96`) nehmen ihn; Literale 1/3/4/5 in `im` werden Konstanten. `spec.Privilege` (`cluster/spec/model.go:18`) fällt in C-G1 | `archcheck` (Schicht), `apidiff`, Schema-Snapshot-Tests; ein Test, dass genau eine `type Privilege`-Deklaration im Modul steht | **ja** — L=3, U=6 (Karte; `fabricui/controller.go:826`) | F-33 | ja |
| 19 | Generator gibt die sechs Maps (`schema/clusters.go:15`, `:154`; `schema/devicetypes.go:15`, `:110`, `:215`, `:836`) unexportiert aus; die Accessoren in `schema/lookup.go:17-82` bleiben, dazu Iteratoren (`iter.Seq2`) `Clusters()`, `DeviceTypes()` und `DeviceTypeServerClusters(id)` als Kopie | `go test ./schema/...` (Staleness), Test: Rückgabe verändern ändert die Tabelle nicht | **ja** — L: `DeviceTypeNames` 9, `DeviceTypeServerClusters` 15; H/U/S 0 | nein | nein |
| 125 | `Classification`, `Conformance.Op`, Bedingungen als Enums im Generat (`schema/devicetype_requirements.go:69`, `:171`; `device/type.go:38`, `:44`); der Vergleich `"node"` (`device/device.go:1010`) wird eine Konstante. Welche Werte der Snapshot trägt, liest der Generator aus `parity/schema.json` — ein Wert, den er nicht kennt, ist ein Generatorfehler, kein Default | `go test ./script/devicegen/... ./schema/...` | **ja** — Konsumenten 0 (Karte) | nein | nein |

### C-S1 / C-S2 / C-S3 Sicherheitspfad (ganz unter Gegenread; alle Änderungen verschärfen oder sind verhaltensneutral)

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 73 | `ProcessSigma1(bytes) (Sigma1ProcessResult, error)` (die Resume-Form übernimmt den Namen, `protocol.go:614`; die schmale `:933` geht), `ProcessSigma3(bytes) (*Established, error)` (`:1210` übernimmt den Namen, Forwarder `:1174` geht); die akzeptierte Retransmission ist `ErrSigma3Retransmitted` statt `(nil, nil)` (`:1219`), Aufrufer quittieren darauf wie heute. Getter, die `Established` duplizieren (`:331-448`), entfallen, soweit ohne Aufrufer **[U]** | Retransmission → Sentinel und erneute Quittung; Parity-Fixtures unverändert; `-race` | **ja** — Konsumenten 0 (gezählt) | nein | ja |
| 162 | `Entry.SessionID`, `.Session`, `.AttestationChallenge` unexportiert mit Lese-Accessoren (`manager.go:637`, `:647`, `:654`); `SetPeerMRPIntervals`/`SetPeerTransportParameters` (`:750`, `:775`) werden Parameter der Open-Pfade — ihre einzigen Aufrufer sind `node/security.go:866-867`, `:1123-1124`, `:1370-1371`, jeweils direkt nach dem Open. Kein neuer Seam (Seam-Urteil) | Entry nach Open trägt die Peer-Parameter; `apidiff`; `-race` | **ja** — Konsumenten 0 (Karte) | nein | ja |
| 163 | `AckTracker`-Methoden nehmen `ExchangeKey` (Typ steht schon, `ack.go:121`); `LookupAndDischarge` (`:227`) entfällt, wenn `Discharge` den Zähler zurückgibt **[U ob gleiche Semantik]** | bestehende Ack-Tests migriert | **ja** — L=3 (Karte, `mrp.NewAckTracker` im Test) | nein | nein |
| 34 | `SessionUnsecured` → `SessionUnicast` (`transport/message/message.go:59`): Typ 0 trägt auch gesicherte Sitzungen — der Code unterscheidet „ungesichert" erst über `SessionID == UnsecuredSessionID` (`:394`) | `apidiff`; Wire-Fixtures unverändert | **ja** — Konsumenten 0 (Karte) | nein | nein |
| 82 | `PairOptions.Edit` (`controller/controller.go:1156`, Anwendung `:1429-1430`) entfällt; was ein Aufrufer braucht, ist ein Feld von `PairOptions`. Der einzige Nutzer im Modul ist ein Test (`controller/diagnostics_site_test.go:275`) — er bekommt einen `internal/`-Seam. Die Sätze „which Edit may replace" (`:155`, `:1153`, `:1242`, `:1408`) fallen | Pair mit jedem Feld; `apidiff` | **ja** — kein Konsument setzt `Edit` (gezählt 0/0/0/0; die Treffer der Karte sind `Pair`-Aufrufe) | nein | ja |
| 87 | `snapshot.Vendor` (`controller/dcl/snapshot/vendors.go:27`) entfällt zugunsten `dcl.VendorInfo` (`dcl/vendorinfo.go:23`) — beide zitieren dieselbe Quelle (`DclVendorInfoService.ts:41-48`, am Pin gelesen); `dcl.Vendor` (`dcl/types.go:184`) bleibt, es ist der rohe Ledger-Datensatz (`vendor.ts:16`). **Ein** DER-Decoder in `internal/der` mit Tiefe und Knotenbudget (Form `controller/dcl/crl.go:53-66`, `:147-149`); `controller/attestation/cd.go:72-99` rekursiert heute unbegrenzt über `encoding/asn1` | Fuzz + Tiefe 33 → Fehler in beiden Aufrufern; CD-Parity-Tests unverändert | **ja** (`snapshot.Vendor`) — Konsumenten 0 (Karte) | nein | ja (Attestation) |
| 37 | `StartRequest`: Spur als ein Wert statt Zeiger + `Decline…`-Bool (`session.go:41-47`), `ICETransportPolicy` als Enum (`:51`), `Codecs` als `[]csdef.VideoCodecEnum`/`[]csdef.AudioCodecEnum` (die Envelope-Typen tragen sie schon) | ungültige Kombination nicht mehr darstellbar; Fehlertexte ohne Websocket-Keys | **ja** — S=7 (Karte, `controllerapi/cmd_camera.go:354`) | nein | nein |
| 161 | `camera.Owner`/`SessionRef{Owner, Key}` statt bare Strings (`service.go:148`, `:484`, `session.go` Owner/Key); „ohne Besitzer" ist ein eigener Wert, nicht `""` | Release eines fremden Owners; `apidiff` | **ja** — S=8 (Karte, `internal/daemon/run.go:596`) | nein | nein |

### C-I Event-Read

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 139 | Ein `im.NewEventReports(ctx, auth, log, req, localNodeID)`, das Knotenfilter, Filter, Bau, ACL-Urteil und Denied-Status in fester Reihenfolge fährt; `EventFiltersFor`, `BuildEventReports`, `EventPathsForNode`, `HandleReadEventRequest`, `AuthorizeEventReports`, `DeniedEventPathStatuses` (`im/read.go:645-1057`) unexportiert. Die drei Aufrufer (`bridge/receive_dispatch.go:311-315`, `bridge/subscribe_dispatch.go:346-352`, `bridge/subscribe.go:407`) setzen die Kette heute je selbst zusammen — kein Aufrufer kann danach das Gate auslassen | Read und Subscribe-Prime liefern dieselben Reports wie vorher (Golden); ein Test, dass kein Report ohne `auth` entsteht | **ja** — L=9 (Karte, im Kommentar) | nein | ja (ACL-Gate) |

### C-B kleine Typen

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 44 | `bluez.NewCentral(ctx, adapter) (*Central, error)`, `NewPeripheral(ctx, PeripheralOptions) (*Peripheral, error)` (eine Form statt `:82`/`:88`); die Typen in einer Datei ohne Build-Tag (wie #158); die `io.Closer`-Assertionen (`examples/ble-wifi-light/main.go:116`, `cli/pair.go:267`) fallen | `GOOS=darwin go build`; `Close` ohne Assertion | **ja** — S: `internal/daemon/run.go:1142` | nein | nein |
| 35 | `bdx.Decode` gibt ein versiegeltes `Message`-Interface zurück (`bdx/messages.go:437`); Aufrufer schalten typisiert | Typeswitch-Vollständigkeit (`exhaustive`-Test) | **ja** — Konsumenten 0 (Karte) | nein | nein |
| 71 | `endpoint.ErrEndpointsExhausted` (ein Sentinel statt `memstore.go:45`, `sqlitestore.go:70`), `endpointtest.RunStore(t, factory)` nach der Form `store/storetest`, Allocator einmal in `endpoint` | beide Stores bestehen `RunStore` | **ja** — L=3 (Karte, `internal/store/matterendpoint/store.go:10`) | nein | nein |

### C-U Surface

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 127 | `Change.Before/After` typisiert (`surface/surface.go:230`), `Cluster`/`ID` als `datatype`-Typen (`:227`, `:229`), `Decision.Reason` als Enum + Detail (`policy.go:74`), `LevelOrigin` als Struct `{Kind, Profiles []string}` (`profile.go:208-216`); Strings nur über `String()` | bestehende Surface-Tests; JSON-Form des Reports festgehalten (Golden) | **ja** — L=13, H=3, U=6, S=2 (Karte); UI parst `"profile "` in `ui/src/lib/pages/node/surface.ts:13` → das API-Feld wird strukturiert | nein | nein |

### C-K `cluster/core` Typen (Sicherheitspfad, ganz unter Gegenread)

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 28 | Die handgeschriebenen `uint8`-Konstanten (`general_commissioning.go:171-189`, `access_control.go:179-182`, `:240-244`) entfallen; Signaturen und Felder nehmen `gcdef.RegulatoryLocationTypeEnum`, `gcdef.CommissioningErrorEnum` (`cluster/spec/generalcommissioning/definition_gen.go:96`, `:140`), `acldef.AccessControlAuxiliaryTypeEnum` (`cluster/spec/accesscontrol/definition_gen.go:66`). Achtung: die generierten Namen schreiben `Ok`, `Tc…` (`:100-107`) — die Migrationsnote nennt jedes Paar | Wire-Fixtures unverändert; `apidiff` | **ja** — Konsumenten 0 (Karte) | nein | ja |
| 29, 106 | `core.TargetStruct` mit `EndpointPresent`/`ClusterPresent` (`binding.go:87-97`) entfällt; nur `bindingdef.TargetStruct` mit Zeigerfeldern (`cluster/spec/binding/definition_gen.go:35-41`) | Endpoint 0 und Cluster 0 als vorhanden; Parity-Fall Binding | **ja** — `core.TargetStruct` Konsumenten 0 (Karte) | nein | ja |
| 39 | Die Write-Formen von AccessControl und GroupKeyManagement werden die generierten Structs; damit verlieren die vier `MapFields`-Aufrufer (`access_control_held.go:17`, `:21`, `:24`; `group_key_management.go:658`) ihren Gegenstand, und `MapFields`, `FieldMap`, `VerifyFieldMaps` (`cluster/specserver/written.go:28-52`) entfallen. **Vorbehalt O1** (§5). Der Teil `convertStruct` (`cluster/spec/convert.go:205`) wird hier nicht angefasst (§3) | ACL-Parity- und Negativ-Write-Tabelle unverändert grün; `store`-Roundtrip | **ja** — Konsumenten 0 (gezählt, alle vier Typen) | nein | ja |
| 93 | `MatterDropFabric` ist der eine Einstieg jedes `contract.FabricScopedState`: es entfallen `tls.ClientManagement.MatterFabricRemoved`/`FabricRemoved` (`client.go:458`, `:463`), dieselben in `certificates.go:817`, `:822`, `jointfabric.Datastore.OnFabricRemoved` (`datastore.go:923`), `ThermostatServer.MatterFabricRemoved` (`thermo/atomic.go:765`), `ICDManagement.FabricRemoved` (`icd_management.go:874`), `TimeSynchronization.FabricRemoved` (`:812`), `OTASoftwareUpdateRequestor.FabricRemoved` (`:903`). `jointfabric.Administrator.OnFabricRemoved` (`administrator.go:324`) hat eigene Arbeit (`vidVerified`, `AdministratorFabricIndex`) → wird selbst `FabricScopedState`, der Sonderweg `fabricRemovedParticipant` (`node/jointfabric.go:27-76`) entfällt. Nicht betroffen: `FailSafeControl.FabricRemoved`, `CommissioningWindow.FabricRemoved` (keine `FabricScopedState`) | je Server: Entfernung über `MatterDropFabric`, Fehler geprüft; Datastore weiter idempotent | **ja** — direkte Nutzung in Konsumenten **[U]** (Treffer der Karte sind `node.Observers.OnFabricRemoved`, ein anderer Typ) | nein | ja |
| 143 | `Fabrics`-Port behält `UpdateFabricVendorVerification` (`store/port.go:107`); `UpdateFabricVendorID` (`:87`) und `UpdateFabricVIDVerification` (`:96`) entfallen — ihre einzigen Produktionsaufrufer sind der Rollback (`operational_credentials_pending.go:183`, `:191`), der damit **ein** atomarer Write wird. `RemoveGroupKeysByFabric` (`:191`) entfällt aus dem Port, wenn `RemoveFabric` die Zeilen mitnimmt (Port-Doku `:108-110`; der Aufruf `:145` steht direkt davor) — der Implementierer liest die Kaskade in beiden Stores zuerst **[U]**; `RemoveResumptionsByFabric` bleibt | `store/storetest` (Suite wandert auf den einen Schreiber); Rollback-Test: beide Teile oder keiner | **ja** — kein Konsument implementiert den Port (gezählt 0) | nein | ja |
| 17 | `Messages.Presented`/`Complete` während eines offenen Present-Flugs werden am Flug vermerkt und beim Einreihen angewandt (der Flug existiert, `messages.go:389-391`); der Port bleibt, die Host-Schleife `presentRetry` (`examples/reference-bridge/messages.go:29-31`, `:82-87`) entfällt. matter.js gibt dem Cluster keine Logik (`MessagesServer.ts:14`), bei chip hält der Delegate die Liste selbst (`MessagesManager.cpp:43-96`); dessen Reihenfolge (einreihen, Queued, präsentieren, `:89-92`) ergibt die Go-Änderung ebenso (Fable 2026-12-11) | `Presented` aus `PresentMessage` heraus → aktiv nach Einreihen, ein Event; Ablehnung → nichts | Verhalten (Changed) — Konsumenten 0 (Karte) | nein | nein |

### C-G1 clustergen I

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 40 | `spec.Access.RW` und `.Fabric` als Enums (`cluster/spec/model.go:36-42`), `Elements.HasFeature(f Feature)` mit dem generierten Feature-Typ statt Name (`cluster/specserver/instance.go:170`) | `go test ./script/clustergen/...`; Leser `Readable`/`Writable` unverändert im Ergebnis | **ja** — S: `internal/gen/gen.go:306` (`Access.RW`, Karte) | nein | ja (Access-Leser) |
| 41 | Generierte Ports nehmen den Enum-/Bitmap-Typ der Definition (`webrtctransportprovider/server_gen.go:272` `reason uint8`; `cluster/camera/provider_peer.go:161`); der Typ kommt aus dem Feldtyp des Kommandos im Snapshot, nie aus dem Parameternamen | Compile-Test des Generators über alle Cluster | **ja** — S=1 (`controllerapi/cmd_interact.go:401`), H=9 (Karte, Kommentare) | nein | nein |
| 47 | Vier Dispatch-Ports (`HandleOperationalCommand(ctx, cmdID)`: `operationalstate`, `ovencavityoperationalstate`, `rvcoperationalstate`, `doorlock`) werden je eine Methode je Kommando; `ChangeToMode(...) (status uint8, …)` der zehn Mode-Cluster (`ovenmode/server_gen.go:212` u. a.) gibt ein generiertes Status-Enum zurück | je Kommando ein Port-Test; Generator-Compile-Test | **ja** — Konsumenten 0 (Karte) | **F-47** | nein |
| 103 | Abgeleitete Cluster teilen die Typen ihrer Basis (ein `ErrorStateStruct`, ein `OperationalStateEnum` je Familie), sodass der Host nicht auf `uint8` radiert (`examples/reference-bridge/fleet_kitchen.go:62-66`) | Host-Beispiel ohne `uint8(…)`-Konversion; Generator-Staleness | **ja** — H=8, S=10 (Karte, teils Schema-Namen) | **F-103** | nein |

### C-G2 clustergen II

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 102 | Ein Weg: der typisierte Accessor des Geräts je deklariertem Cluster; `Wrap`/`WrapOn` (`cluster/spec/onoff/server_gen.go:126`, `:131`, 132 Pakete laut Karte) und `specserver.NewWrapperOn` (`wrapper.go:36`) werden intern; der Accessor prüft die Cluster-ID | falscher Server → Fehler statt falsch getyptem Wrapper | **ja** — L=11 (Karte, `internal/model/generic/matter_onoff.go:48`) | nein | nein |
| 45 | Typisierter Accessor je Gerätetyp gibt den Server-Typ zurück; `.Underlying().(*camera.Provider)` (`examples/reference-bridge/camera.go:814`, `:887`) und `.Server(id).(*T)` entfallen | Beispiel ohne Assertion | **ja** (additiv + Entfernen) — L=12 (Karte) | nein | nein |
| 46 | `Patch` trägt nullbare Attribute typisiert; die ID-Listen `Null []datatype.AttributeID` (`fancontrol/server_gen.go:75`) und `Commands []datatype.CommandID` (`:302`) entfallen bzw. werden typisiert; `settingOf(…, s.Null)` (`fleet_climate.go:101-102`) entfällt | Null setzen über das Feld; unbekannte ID nicht mehr darstellbar | **ja** — siehe #89 | nein | nein |
| 89 | **Eine** Nullable-Form: `spec.Nullable[T]` (Nullwert = Wert, `codec.go:329-332`) bleibt — sie steht in den generierten Structs und in allen vier Konsumenten. `spec.Value[T]` (`value.go:33`) verliert die Null-Rolle: sein Nullwert kodiert heute TLV null (`:38-45`), `spec.Null[T]()` (`:101`) ist genau das; die Null eines Writes wird `spec.NullOf[T]()`, und ein Nullwert-`Value` ist kein Wert mehr, den ein Write annimmt. Die genaue Form (ob `Value` ein versiegeltes Interface ohne konstruierbaren Nullwert wird) wählt der Implementierer — WC-89 | Write von `NullOf` → TLV null; Nullwert-`Value` → Fehler; Wire-Fixtures | **ja** — `spec.Value[`/`spec.Null[` in Konsumenten 0 (gezählt); `Nullable`/`NullOf`/`ValueOf` unverändert (L 150, davon 12 außerhalb von Tests; H 11; U 6; S 8) | nein (Kommentar `value.go:20-30` zitiert `Write.ts:149-185 at db021da0` → Gegenread) | ja (Zitat) |
| 43 | `Initial` typisiert: `onoff.Config.Initial` (`cluster/onoff/server.go:113`) und `camera` (`avstream.go:72`) nehmen das generierte `State` wie `cluster/media` (`audiooutput.go:29`); `specserver.Config.Initial`/`Declaration.Initial` (`server.go:100`, `declaration.go:44`) bleiben die Kit-Ebene | Konstruktor mit typisiertem Initial; Fehlbelegung ist ein Compile-Fehler | **ja** — Konsumenten 0 (Karte) | nein | nein |
| 124 | `configFrom` (`device/defaults_declared.go:93-109`, Reflection + `EqualFold`; `grep -c` 28 Treffer in vier Dateien inkl. Definition, die Karte nennt 34) wird eine von `script/devicegen` erzeugte Zuordnung; ein Config-Feld ohne Attribut ist ein Generatorfehler | `go test ./script/devicegen/...` | nein (unexportiert) | nein | nein |

### C-M Messwerte + Thermostat

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 99 | Ein Server je Cluster: `HeldBooleanState` (`booleanstate_held.go:40`) und `sensing.Occupancy` (`occupancy.go:88`) sind die Form; `measurement.BooleanStateServer` (`measurement.go:663`) und `OccupancySensingServer` (`:765`) entfallen, die Bridge emittiert keine Events mehr für Zwillinge (`bridge/subscribe.go:2888-2889`, `:3321`). `BD-Matter-BooleanState-EventFollowsReadings` (`by_design.md:9839`) wird neu beurteilt | Event genau einmal je Änderung, vom Server; Parity-Fälle beider Cluster | **ja** — L=6 (Karte, Kommentar) | **F-99** | ja (Verhalten) |
| 23 | Nur die Hälfte `contract.DataVersionTracker`: 14 eingebettete Stellen (`measurement.go:270` … `:1940`, `flow.go:52`, `soil.go:72`) werden ein unexportiertes Feld mit `MatterDataVersion()`; `Bump()` verlässt die Methodenmenge. Die Hälfte `*specserver.Elements` ist Owner-Entscheidung (§3) | `apidiff`; Versionszähler-Tests | **ja** — `.Bump()` in Konsumenten 0 (gezählt) | nein | nein |
| 38 | `SetSystemMode(tdef.SystemModeEnum)`, `SetTemperatureSetpointHold(tdef.…Enum)`, `SetThermostatRunningState(tdef.…Bitmap)` (`thermostat_server.go:787`, `:816`, `:838`) und dieselben Typen in Sink und Config **[U welche Felder]** | Setter mit Enum; Wire unverändert | **ja** — L=27 (Karte, `internal/model/custom/climate/…`) | nein | nein |

### C-G3 Client

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 80 | `interaction.Server` als eigener Typ und Protokoll-Handler; `Subscriptions` ist sein Report-Empfänger — die Komposition von matter.js: `InteractionServer.onNewExchange` gibt einen ReportData als erste Nachricht an `clientHandler` (`packages/node/src/node/server/InteractionServer.ts:240-249`, am Pin gelesen). `Subscriptions.Serve`/`HandleExchange` (`server.go:84`, `handler.go:51`) wandern; Aufrufer `controller/serve.go:163`, `node/client.go:134`. Vorgriff auf das Folge-ADR von ADR 0032 (`:137`), wie E18 | Request ohne installierten Server → InvalidAction wie heute; Report-Pfad unverändert | **ja** — Konsumenten 0 (Karte) | **F-80** (nur für den Kommentar) | ja |
| 81 | Ein `ReadRequest`: `IncludeKnownVersions` wird Feld von `interaction.ReadRequest` (`read.go:19`), der einbettende Typ `controller/client/interact.go:35-39` entfällt bzw. wird der eine Name | bestehende Read-Tests | **ja** — U=3, S=5 (Karte) | nein | nein |
| 48 | Generierte Requests tragen Cluster- und Kommando-ID; `Invoke(ctx, ep, req, opts)` leitet den Pfad ab, Pfad und Request sind nicht mehr getrennt übergebbar (`client/interaction/invoke.go:161`, `controller/client/interact.go:297`, `groups/request.go:54`) | Request eines anderen Clusters ist ein Compile-Fehler bzw. nicht darstellbar | **ja** — L=33, H=21, U=5, S=3 (Karte) | **F-48** | nein |
| 104 | Getrennte Typen für Unicast- und Gruppenpfad statt `Has*`-Bools (`im/path.go:141-149`); `invoke.go:162` setzt die Bools heute von Hand; `client.*At` (`controller/client/surface.go:135-151`) ist der eine Bauweg | Dekodierter Pfad ohne Cluster → Fehler am Decoder, nicht am Aufrufer | **ja** — L=27 (Karte) | nein | ja (Pfad liest die ACL) |
| 105 | Typisierter Helfer für fabric-scoped Listen (Lesen, Ändern, Schreiben) im Client; `fabricIndexTag = 254` von Hand (`examples/reference-controller/cli/bind.go:40-46`) entfällt | Binding- und ACL-Liste: nur die eigene Fabric ändert sich | nein (additiv) | **F-105** | ja (ACL-Write) |

### C-E1 / C-E2 / C-E3 Struktur (nicht brechend)

| # | Zielform | Test / Guard | F | G |
| --- | --- | --- | --- | --- |
| 67 | `AccessControl.MatterWrite` (`access_control.go:991`, 394 Z., `nolint`) und `handleAddNOC` (`operational_credentials.go:2255`, 396 Z.) in Validierung / Staging / Commit / Notify; die `nolint`-Zeilen fallen | bestehende Tests + Negativ-Write-Tabelle unverändert; kein Verhalten | nein | ja |
| 72 | `im.HandleWrite` (`write.go:365`), `TopologyDispatcher.WriteAuthorized` (`dispatcher.go:596`), `ClusterServers` (`materialize.go:66`) als benannte Gate-Funktionen | wie #67 | nein | ja |
| 84 | `updates.Manager` (2623 Z.) teilen; die sieben Test-Seams im Struct (`manager.go:453-494`) werden ein unexportiertes Dependency-Interface | bestehende Tests | nein | nein |
| 101 | `fabrictest.AddController` (`controller.go:164`; Handverdrahtung `:281`, `:316`, `:322`, `:336`) als Hülle über `controller.New`; was `controller.Config` dafür fehlt, wird ein Feld dort, kein Sonderweg | `fabrictest`-Suite; Konsumenten L/H/U/S nutzen `fabrictest` (Karte) — Signatur bleibt | nein | nein |
| 26 | Rest ist Struktur: der Fehler für unbekannte Typen steht (`reply.go:1248-1272`, `im/read.go:420`). Ziel: der Writer kodiert über die Definition (`wire.AttributeValueWriter`, den der Client-Stack-Server schon nimmt, `client/interaction/server.go:57-62`), der Typeswitch `:738-1274` schrumpft auf die Fälle ohne Definition. Erst messen: welcher Fall wird im Referenzbaum von welchem (Cluster, Attribut) erreicht — ohne diese Liste wird kein Fall gelöscht | Wire-Fixtures byte-gleich; Messliste als Test | nein | ja (Wire) |
| 61 | ADR 0005 neu (E4): Secure-Channel-Router, Subscription-Reporter, Commissioning-Gate, Routentabelle als Komponenten mit eigenem Lock; `Bridge` hat ≈121 Feldzeilen (`bridge.go:514-1108`, awk-Näherung) | Brief + ADR-Amendment zuerst | Brief | ja |

### C-Z

| # | Zielform | Test / Guard | Bruch, Konsumenten | F | G |
| --- | --- | --- | --- | --- | --- |
| 31 | `contract.Status` als der eine Typ mit allen Konstanten (`contract/status.go:26`, `:35`); `im.StatusCode` (`im/status.go:49`) und die `im.Status…`-Konstanten entfallen (E1 erlaubt Aliase nur in `node`/`controller`), per Skript umbenannt — WC-31 | Build + alle Guards; ein Test, dass genau ein Statustyp deklariert ist | **ja** — L: 184 `im.Status…`, 24 `StatusError{`; H 13+3; U 3+1; S 7+4 (gezählt) | nein | nein |

## 3. Nicht in dieser Welle / ohne Änderung schließen / eingeschränkt

- **#91 — ohne Änderung schließen.** Die Einbettung ist die gewählte Form: `*specserver.Elements` in 37 Servern ist
  Owner-Entscheidung vom 2026-12-04 (ADR 0033 §Instance, `docs/adr/0033-…:265-288`; so auch
  `architecture-review.md:636` zu #23). Für die 24 Einbettungen von `*specserver.Server` (gezählt in `cluster/`) ist
  der Weg des Moduls, die Invariante in den Kit-Hook zu legen statt in einen Wrapper: `ThermostatUIServer` — das
  Beispiel des Befunds — führt jeden Store über `Config.AroundStore` (`thermostatuserinterfaceconfiguration.go:84-90`,
  R3-store-3202), also auch den Write eines Controllers, den ein Wrapper nie sähe. Ein unexportiertes Feld wäre die
  schwächere Form und kehrte die Owner-Entscheidung um. **[U]:** die übrigen 23 habe ich nicht einzeln gelesen —
  Folgeaufgabe in C-M als Test (jeder Einbetter mit eigenem Zustand hält ihn über einen Kit-Hook), kein Befund.
- **#23, Hälfte `Elements`** — aus demselben Grund geschlossen; umgesetzt wird nur `DataVersionTracker` (C-M).
- **#39, Hälfte `convertStruct`** — nicht in dieser Welle: `spec.Convert` hat sieben Aufrufer außerhalb der ACL-Formen
  (`cluster/specserver/patch.go:255`, `:259`, `cluster/thermo/thermostat_server.go:1100`, `cluster/sensing/occupancy.go:531`,
  `cluster/media/appbasic.go:97`, `cluster/spec/specjson/lookup.go:207`, `device/defaults_declared.go:104`); #124 und
  #43 nehmen ihm zwei davon. Was bleibt, ist nach C-G2 neu zu zählen.
- **#39, offener Punkt der Review** („fängt `VerifyFieldMaps` das fehlende Feld?") — ja:
  `cluster/specserver/written_test.go:29-41`. Nur Register.
- **#26, Fehlerstatus-Teil** — erledigt (E6; `bridge/reply.go:1248-1272`); nur Register.
- **#61** — in diesem Plan nur als C-E3 eingeordnet, nicht geschnitten: braucht zuerst das ADR-0005-Amendment (E4).

## 4. Angenommene Entscheidungen

| Nr. | Frage | Optionen | Wahl | Grund | Umkehr |
| --- | --- | --- | --- | --- | --- |
| WC-S1 | Schnitt | ein PR je Befund / nach Klasse C1–C4 / nach Pfad und Generator | nach Pfad und Generator, ein Agent je PR | C1 als ein PR hinge ganz am Generator; so laufen sieben PRs sofort parallel und nur drei warten auf `script/clustergen` | gering |
| WC-S2 | Reihenfolge am Generator | Modell → Host-Fläche → Client / nach Befundnummer | Modell + Ports (C-G1), dann Host-Fläche (C-G2), dann Client-Requests (C-G3) | jede Stufe bricht Signaturen, die die nächste liest; umgekehrt bräche #102/#48 dieselben Signaturen zweimal | mittel |
| WC-33 | Heimat des einen `Privilege` | `contract` (heute, #723) / `schema` / `datatype` | `datatype` | `schema` (Fundament) und `store` dürfen `contract` nicht importieren (`script/archcheck/layers.json`: `schema` in `foundation`, `store` in `security-and-storage`, `contract` in `model-and-protocol`), und `contract` darf nur stdlib + `datatype` (Regel `only`). Unterhalb aller liegt nur `datatype`. Kosten: `contract.Privilege` bricht ein zweites Mal seit #723, und die Paketdoku von `datatype` („identifier types", `datatype/doc.go:4`) wird um zwei Enums weiter | Bruch; U=6, L=3 |
| WC-31 | Ein IM-Statustyp | `contract.Status` neben `im.StatusCode` (Vorschlag der Review) / Alias `im.StatusCode = contract.Status` / nur `contract.Status` | nur `contract.Status`, per Skript | zwei Typen für ein Konzept ist der Befund #33 noch einmal; ein Alias außerhalb von `node`/`controller` verbietet E1 (`architecture-review.md:796-802`). Mechanisch, aber groß — deshalb als letzter PR | Bruch; ein Skript zurück |
| WC-89 | Welche Nullable-Form bleibt | `Nullable[T]` (Nullwert = Wert) / `Value[T]` (Nullwert = null) / neue dritte | `Nullable[T]` | sie trägt die generierten Structs und alle Konsumenten (`Value[`/`Null[` dort 0); der Nullwert eines Go-Structs bleibt „Feld mit Wert 0", wie bei nicht-nullbaren Feldern | Bruch in `cluster/spec/value.go`, klein |
| WC-39 | `MapFields` | Registry an die Konstruktion binden / Write-Formen generiert, Registry entfällt | generiert (**Vorbehalt O1**) | dieselbe Regel wie #28/#29/#106 und E8: die generierte Definition ist die eine Quelle; eine Feldkarte, die niemand braucht, kann nicht falsch sein | hoch (ACL-Typen, ~73 Stellen + ~318 in Tests, gezählt) |
| WC-93 | Umfang von #93 | nur `tls` + `jointfabric` (Befund) / jeder `FabricScopedState` mit zweitem Einstieg | jeder | dieselbe Doppelform steht in `thermo`, ICD, TimeSync, OTA-Requestor (§6); ein halber Schnitt ließe die Regel unprüfbar | gering |
| WC-93b | `Administrator.OnFabricRemoved` | Sonderweg im Knoten behalten / `FabricScopedState` | `FabricScopedState` | ein Port für alle Server; der Knoten kennt keinen zweiten Teilnehmertyp | gering |
| WC-143 | Rollback-Schreiber | zwei Einzel-Writes behalten / ein atomarer | ein atomarer `UpdateFabricVendorVerification` | „beide oder keiner" gilt dann auch im Rollback — eine Verschärfung | gering |
| WC-17 | Messages-Reihenfolge | Presenter nach dem Einreihen / Nachricht übergeben / `Presented` im Flug vermerken | im Flug vermerken | der Presenter bleibt das Veto vor dem Einreihen (kein sichtbarer Zwischenzustand), und der Host braucht keine Wartezeit; kein Port-Bruch | gering |
| WC-19 | Schema-Maps | exportiert lassen / unexportiert + Iteratoren | unexportiert + `iter.Seq2` | eine veränderliche Tabelle des Pins ist kein API; die Accessoren stehen schon (`schema/lookup.go`) | Bruch, L 24 Stellen |
| WC-80 | `Subscriptions` und IM-Server | ein Typ (heute) / eigener `Server`, `Subscriptions` als Delegate | eigener `Server` | matter.js komponiert so (`InteractionServer.ts:240-249`); Vorgriff auf das Folge-ADR von 0032, wie E18 es für die Nachbartypen entschieden hat | mittel |
| WC-87 | Vendor-Typen | einer / zwei | zwei: roh (`dcl.Vendor`) und normalisiert (`dcl.VendorInfo`); `snapshot.Vendor` entfällt | matter.js hat genau diese zwei (`vendor.ts:16`, `DclVendorInfoService.ts:41-48`) | gering |
| WC-87b | DER-Decoder | Budget in `attestation` nachrüsten / ein gemeinsamer in `internal/der` | ein gemeinsamer | zwei Decoder für untrusted Eingaben sind zwei Stellen, an denen eine Grenze fehlen kann — heute fehlt sie in einem | gering |
| WC-91 | #91 | Felder unexportieren / schließen | schließen | §3 | — |
| WC-82 | Test-Zugriff nach Wegfall von `Edit` | Feld behalten für Tests / `internal`-Seam | Seam | keine Testfläche in der API (wie WB-69b) | gering |
| WC-99 | Welcher Zwilling bleibt | zustandslos + Bridge-Events / zustandsbehaftet | zustandsbehaftet (**Vorbehalt F-99**) | der Server, der den Wert hält, emittiert sein Event — „rich model, dumb bridge" | mittel; `by_design`-Eintrag |
| WC-26 | #26-Rest | in C1 als Typarbeit / in C-E3 als Struktur | C-E3, mit Messung zuerst | der Verhaltensteil ist erledigt; welcher Switch-Fall noch lebt, ist nicht gemessen — ohne Messung wäre Löschen geraten | gering |
| WC-44 | `NewPeripheral`/`…WithOptions` | beide lassen / eine Form | eine Form, konkrete Typen | gleiche Doppelform im selben Paket; ein Bruch statt zwei | Bruch, Nested |
| WC-E3 | Bridge-Zerlegung in dieser Welle | mitplanen / eigener Brief | eigener Brief, zuletzt | E4 hat die Richtung entschieden, nicht den Schnitt; ohne ADR-Amendment wäre jeder PR-Schnitt hier geraten | — |
| C0-1 | Nummerierung des einen `AuthMode` (C-0) | `iota` / Wire | Wire: None 0, PASE 1, CASE 2, Group 3 (F-33) | ein Typ für Store, Port und Wire | Bruch, gering |
| C0-2 | Wert von `AuthModeInternal` (C-0) | 4 / 0xFF / eigener Typ | 0xFF, `IsEntry` false | keine Kollision mit einem künftigen Wire-Wert; matter.js kennt keinen | gering |
| C0-3 | `spec.Privilege` (C-0) | jetzt / in C-G1 | in C-G1 (`pendingPrivilegeTypes`) | Plan §2 #33 | — |
| C-S1-a | Antwort des Adapters auf `ErrSigma3Retransmitted` (C-S1) | wie bisher Fehlschlag ohne Antwort / als Erfolg quittieren | wie bisher (`handshakeFailed`, keine Antwort; der Router quittiert) | verhaltensneutral auf dem Draht | gering |
| C-S1-b | `sigma.Responder`-Getter des etablierten Zustands (C-S1) | alle ohne Aufrufer entfernen / behalten | alle sieben entfernen | ein nach dem Schritt gelesener Wert konnte zu einem späteren Sigma1 gehören (R5-sec-5101) | gering (wieder hinzufügen) |
| CS2-1 | Peer-Parameter eines `operational.Entry` (C-S2, #162) | Setter nach dem Öffnen / Parameter der Open-Pfade | Open-Pfade nehmen `peer *sessionparams.Parameters` (nil = keine) | gesetzt, bevor der Eintrag in der Tabelle sichtbar wird — eine Verschärfung (vorher kurz ohne Peer-Parameter sichtbar) | gering |
| CS2-2 | `Entry.AttestationChallenge()` (C-S2, #162) | Slice teilen / Kopie | Kopie | im Agentenbericht nicht ausgeführt; das Review misst kein Aliasing (`TestEntryAttestationChallengeIsACopy`) | gering |
| CS2-3 | Bridge-Helfer am `AckTracker` (C-S2, #163) | auf `mrp.ExchangeKey` umstellen / skalar lassen | skalar lassen (`takeOwedAck`, `dischargeOwedAck`, `expediteDuplicateAck` bauen den Key), Folgeschritt | im Agentenbericht als Folgeschritt geführt, ohne weiteren Grund | gering |
| CS2-4 | Hinweis auf die neuen Namen in ADR 0001 und 0006 (C-S2) | Fußnote / Note-Absatz / umschreiben | Note-Absatz | ADR 0001 nutzt die Form schon; Fußnoten rendert mkdocs ohne Extension nicht | Absatz löschen |
| WC-139a | `im.AuthorizeEventReports` (C-I, #139) | unexportieren / exportiert lassen | exportiert lassen | die Live-Events einer Subscription kommen ungegatet aus `im/subscription`, die Bridge gatet sie selbst (`bridge/subscribe.go`, beide Senken) | gering |
| WC-139b | `im.EventPathsForNode` (C-I, #139) | unexportieren (Plan §2 #139) / exportiert lassen | exportiert lassen | die gespeicherten Pfade einer Subscription und ihres Wiederaufbaus nehmen das Ergebnis direkt (`bridge/subscribe_dispatch.go`, `bridge/subscription_reestablish.go`) | gering |
| WC-139c | Signatur von `im.NewEventReports` (C-I, #139) | `(ctx, auth, log, req, localNodeID)` (Plan §2) / `(ctx, auth, log, paths, filters)` | `(ctx, auth, log, paths, filters)` → `(statuses, events)` | im Agentenbericht nicht ausgeführt; das Review misst: die Knoten-Id kommt aus `auth.Subject.LocalNodeID`, aus demselben Subjekt wie vorher | gering |
| WC-139d | `primingRequest` in `bridge` (C-I, #139) | behalten / entfernen | entfernen | die Filterwahl liegt jetzt in `NewEventReports`; das Priming-Golden ist byte-gleich | gering |
| WC-35n | Name des versiegelten BDX-Payload-Typs (C-B, #35) | `bdx.Message` (Plan §2) / `bdx.Body` | `bdx.Body` | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-44c | Rückgabe von `cli.Options.Central`/`.Proxies` (C-B, #44) | `ble.Central` mit `io.Closer`-Assertion / eigener Typ | `cli.Central` (`ble.Central` + `io.Closer`) | im Bericht nicht ausgeführt; der CHANGELOG nennt die Folge: pair schließt den Central ohne Assertion | nicht im Bericht |
| WC-44t | Form der konkreten BlueZ-Typen auf jeder Plattform (C-B, #44) | — | Hülle `struct{*central}` / `struct{*peripheral}` in `ble/bluez/radios.go` ohne Build-Tag, Stubs `*_other.go` mit `ErrUnsupported` | im Bericht nicht ausgeführt; `Close` ist nil-sicher (Fix-Runde N2) | nicht im Bericht |
| WC-71a | Bereich der Brücken-Endpunkte (C-B, #71) | — | exportierte Konstanten `endpoint.FirstBridgedEndpoint` (2) / `LastBridgedEndpoint` (65534) | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-71b | Fälle, die ein Store nicht tragen kann (C-B, #71) | — | Skip-Liste `endpointtest.RunStore(t, open, skip...)`; sqlitestore überspringt den Erschöpfungsfall und deckt ihn mit `TestFullTableIsExhausted` | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-71c | Coverage-Floor von `endpoint/endpointtest` (C-B, #71) | 90 halten / auf den Messwert | 77 (gemessen 77,7) | im Bericht nicht ausgeführt; mit `RunStore` wuchs das Paket um den Vertragstest | Floor-Konstante |
| WC-127a | JSON-Form des Surface-Reports (C-U, #127) | additive strukturierte Schlüssel neben dem Text (erster Stand des Agenten) / eine Form: verschachtelte Objekte unter den alten Schlüsseln, kein Text | eine Form, verschachtelt (`reason {code,detail,overruled}`, `level_origin {kind,profiles}`, `before`/`after` als Zustand), strenges Einlesen — **Koordinator 2026-12-10, angenommen, nicht Owner** | Architekturstandard (eine Form) und kein Deprecation-Fenster vor 1.0; die go-fabric-ui-Migration steht im Plan dieser Welle | mittel: Wire-Vertrag, go-fabric-ui (TS + OpenAPI) und ein Test in go-fabric-server migrieren |
| WC-127b | Form eines Entscheidungsgrunds (C-U, #127) | Text / Enum + Detail | `surface.Reason{Code, Detail}` (10 Codes, `String()` = alte Texte); ein unbekannter Code beim Einlesen ist ein Fehler (Review N3) | im Bericht nicht ausgeführt | nicht im Bericht |
| G1-1 | Form von `HasFeature` (C-G1, #40) | Interface `spec.FeatureBit` / generische Funktion / `uint32`-Maske | Interface (`FeatureMask` + `FeatureCluster`) | nimmt nur typisierte Konstanten an, prüft den Cluster | mittel (48 Aufrufer, per Skript) |
| G1-2 | Ort des einen `ConformanceOp` (C-G1, N1) | schema / spec / datatype | `schema`, Konstanten umgeschrieben, kein Re-Export | spec importiert schema schon; ein Name je Konstante | mittel |
| G1-3 | Tabellen der Generatoren (C-G1, N2) | Gleichheitstest / Generatoren lesen die schema-Quelle | `script/schemaconst` liest die Konstanten | keine zweite Tabelle | gering |
| G1-4 | Exportierte `Classification()` (C-G1, N4) | nur Feld / auch Methode | auch Methode (`schema.DeviceClass`) | gleiche Typisierung nach außen; 0 Konsumenten | gering |
| G1-5 | Umfang #41 (C-G1) | alle Ports / nur Ports mit Enum/Bitmap im Snapshot | nur letztere | Snapshot-Fakten; geteilte Hosts (`alarmbase.Host.ResetLatchedAlarms`, `mwocdef.Oven.OperationalState`) bleiben | gering |
| G1-6 | Enum für `Provider.End` (C-G1, #41) | `wpdef` / `wrdef` | `wpdef`; `controller.CameraSignal.Reason` = `wrdef` | je Definitionspaket ein eigenes Enum (Entscheidung 633) | gering |
| G1-7 | Umfang #47 (C-G1) | auch `opstate.CommandHandler` / nur generierte Ports | nur generierte Ports; kein eigenes `UnlockWithTimeout` | verhaltensneutral; matter.js' Hook kennt nur lock/unlock/unbolt (Fable) | mittel |
| G1-8 | #103 Alias oder Weglassen (C-G1) | Alias (Plan) / archcheck-Ausnahme / Weglassen | Weglassen: das abgeleitete Paket nennt den Basistyp | archcheck E1 verbietet Aliase außerhalb der Facade; matter.js nennt den Basistyp qualifiziert (Fable) | mittel |
| G1-9 | Lock-Test-Stubs (C-G1) | umschreiben / delegieren | Delegation auf den `LockInvoke`-Rekorder | minimaler Umbau | gering |
| G1-10 | Compile-Assertion `jointfabric.Datastore` ↔ `dsdef.Host` (C-G1) | nein / ja | ja | kein stilles nil von `Server.Host()` | gering |
| G1-11 | Sicherung der Enum-/Bitmap-Typen in den Port-/Host-Tabellen (C-G1, Review M1) | nur Text / Typen generieren / Guard gegen den Snapshot | Typen in den Tabellen + Guard `TestPortParametersTakeTheFieldTypes`, Ausnahmen in `portTypeOutOfReach` | der Port-Schnitt bleibt Entscheidung des Servers, jeder Typ ist gegen den Snapshot gehalten | gering |
| WC-28a | Umfang #28 (C-K) | Plan-Zielform / alle Konstanten im Befund | Plan-Zielform | BootReason & Co. träfen loom (~20 Stellen); eigener Schnitt | gering (Folge-PR) |
| WC-28b | `node.Regulatory*` (C-K) | entfernen / typisiert behalten | typisiert behalten | Facade-Name, loom nutzt ihn; kein Zweittyp | gering |
| WC-29a | Prüfung lokaler Binding-Writes (C-K) | überspringen / immer | immer | ein Pfad; Verschärfung; matter.js prüft jede Zuweisung (Fable) | gering |
| WC-29b | Wire-Breiten des Binding-Reads (C-K) | generierter Encoder / Hand-Encoder | Hand-Encoder | Bytes unverändert | gering |
| WC-29c | Persistenz Node 0 / Cluster 0xFFFFFFFF (C-K, Review M1) | beim Write ablehnen / Präsenz-Flags | Präsenz-Flags (`nodePresent`, `clusterPresent` erweitert) | matter.js hält beide als vorhanden (Fable); alte Stores lesen unverändert | gering |
| WC-39a | `AccessControlAuxiliaryEntryStruct` (C-K) | Wrapper / generiert | generiert | Regel O1; Bytes gleich | gering |
| WC-39b | Normalisierung null/leer im ACL-Write (C-K) | Bridge / Server (`aclRecord`) | Server | eine Stelle, wie matter.js (Fable); Bridge wire-treu | gering |
| WC-93c | `Administrator.MatterHeldFabrics` (C-K) | leer / vidVerified + AdministratorFabricIndex | beide | der Reconcile räumt eine entfernte Fabric (R2-P6-fsm-1104) | gering |
| WC-93d | ICD-Store-Fehler beim Drop (C-K) | loggen / zurückgeben | zurückgeben | `FabricScopedState`-Vertrag | gering |
| WC-93e | Log des ICD-Fehlers (C-K, Review N3) | loggen + zurückgeben / nur zurückgeben | nur zurückgeben, der Aufrufer loggt | kein Doppel-Log; Vertrag am Port | gering |
| WC-17b | Meldung während eines Re-Present einer eingereihten ID (C-K, Review M2) | eingereihte Nachricht / offener Flug | offener Flug | die neue Nachricht ersetzt die alte, die Meldung gehört ihr | gering |
| WC-17c | Auslöser von `TestMessagesRepresentRechecksTheBound` (C-K) | Test löschen / Slot direkt leeren | `removeLocked` | der defensive Zweig bleibt gedeckt | gering |
| WC-17d | Marken eines abgelehnten Re-Present (Charge 3, Fable-Schlussread) | verwerfen / auf die noch eingereihte Nachricht anwenden | anwenden; verworfen bei neuer ID oder wenn ein weiterer markierbarer Present derselben ID läuft (der besitzt die Meldung) | die Meldung betraf die Nachricht, die das Display weiter zeigt; keine Doppelanwendung | gering |
| WC-127c | Grund „mandatory at the pin" (C-U, #127) | — | eigener Code `ReasonMandatoryAtPin`; überstimmter Grund in `Reason.Overruled` (Fix-Runde M3) | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-127d | Grund eines Hosts ohne Code (C-U, #127) | — | `ReasonCustom` mit dem Text als Detail; `Evaluate` lässt nur Custom-Gründe eines Hosts durch und macht jeden anderen zu `{Custom, r.String()}` (Fix-Runde M1) | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-127e | Cluster im Identitätstupel einer Änderung (C-U, #127) | `uint32` / `datatype.ClusterID` | `datatype.ClusterID`; `Change.ID` bleibt `uint32` | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-127f | Nullwert von `LevelOrigin` (C-U, #127) | — | Nullwert = `LevelOriginPin` | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-127g | Wie trägt MandatoryAtPin den überstimmten Grund? (C-U, #127) | Text im Detail / `Overruled ReasonCode` | `Overruled` plus inneres Detail, `String()` wortgleich | der Leser verzweigt auf den Code, nicht auf Text | API-Feld entfernen |
| WC-127h | Alte Reports einlesen (C-U, #127) | konvertieren / still Nullwert / Fehler | klarer Fehler, auch bei fehlenden Objekten und widersprüchlichen Feldern | kein Nullwert, der wie Daten aussieht; ein Report lässt sich neu erzeugen | Konverter ergänzen |
| WC-G3-1 | Wie `interaction.NewServer` die Registry bekommt (C-G3, #80) | Config-Feld / Positionsargument | `NewServer(reports *Subscriptions, cfg)`, `reports` Pflicht (nil = Fehler) | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-G3-2 | Leere `ServerConfig` und Deinstallation des Servers (C-G3, #80) | — | Config ohne Dispatcher/Dispatch = Fehler; deinstalliert wird über `Subscriptions.Register(mgr)` | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-G3-3 | Nicht bediente erste Nachricht eines Exchanges (C-G3, #80) | — | an die Registry delegiert (`reports.HandleExchange`, dort InvalidAction) | im Bericht nicht ausgeführt; Fable (fable-cg3.md:42): auf dem Draht unverändert | nicht im Bericht |
| WC-G3-4 | `client.ReadRequest` (C-G3, #81) | eigener Typ, der `interaction.ReadRequest` einbettet / Alias | Alias auf `interaction.ReadRequest` | ADR 0025 P3 (so im Bericht) | nicht im Bericht |
| WC-82b | Welche Felder ersetzen `Edit`? (C-S3, #82) | nur NodeID / NodeID + Regulatory / alle Optionen | NodeID + RegulatoryLocation + RegulatoryCountryCode (erweitert durch WC-82d) | NodeID war der einzige Nutzer im Modul; Regulatory ist je Gerät sinnvoll | gering |
| WC-82c | Form des Test-Seams (C-S3, #82) | `internal/`-Paket / `export_test.go` + unexportiertes Feld | `export_test.go` (`editForTest`, `WithCommissioningEdit`) | Muster des Pakets, keine API- oder Testfläche | gering |
| WC-82d | Welche Commissioning-Felder `PairOptions` trägt (C-S3, #82, Fix-Runde) | — | CATs, JointFabric, PASETimeout, CASEConnectionTimeout, CASEConnectionTiming als Felder; Finalize und ClaimNodeIDAfterPASE ausgeschlossen | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-87c | Ein Decoder bei zwei Lesarten (C-S3, #87) | eine Lesart für beide (Lockerung der Attestierung) / Regelsätze | `Strict`/`Lenient` mit gemeinsamen Grenzen | Sicherheitspfad nur verschärfen; Neutralität per Differential-Fuzz belegt | gering |
| WC-87d | Knotenbudget der Attestierung (C-S3, #87) | freie Zahl / abgeleitet | `maxPQCDERCertificateSize/2` | lehnt keinen gültigen Eingang ab und begrenzt die Allokation (Owner-Entscheid O2: Grenze behalten) | gering |
| WC-87e | Statische Vendor-Liste (C-S3, #87) | doppelt / `dcl.StaticVendors()` | exportierter Wrapper über das zitierte `staticVendors` | eine Liste; das Zitat bleibt am Bezeichner | gering |
| WC-37b | ICETransportPolicy (C-S3, #37) | uint8-Enum / String-Typ + Konstanten | String-Typ | neutral (wird wie angegeben gesendet); go-fabric-server reicht den String durch | gering |
| WC-37c | Form der Kamera-Spur (C-S3, #37) | Enum + Bounds-Feld / opaker Wert mit Konstruktoren | opaker Wert (`DemandVideo`/`DeclineVideo` …) | nur so ist „abgelehnt und begrenzt zugleich“ nicht darstellbar; typisierte Codecs nennen keine Namen außerhalb der Enum (fable-cs3.md) | mittel (Bruch) |
| WC-161b | Form von Owner (C-S3, #161) | `type Owner string` / Struct + `OwnerOf` | Struct | `""` ist kein Name mehr; der Null-Owner ist ein eigener Wert | mittel (Bruch) |
| WC-161c | SessionRef in den Typen (C-S3, #161) | eigene Felder / eingebettet | eingebettet | ein Begriff überall; Lesezugriffe `x.Owner`/`x.Key` bleiben | gering |
| WC-161d | Schlüssel ohne Besitzer (C-S3, #161, Fix-Runde N2) | — | beides: ein `Key` ohne `Owner` wird mit `ErrInvalidArgument` abgelehnt, und `StopByKey` des Null-Owners gibt false | im Bericht nicht ausgeführt; eine besitzerlose Session hat damit keinen Schlüssel und endet über ihre Id oder `Close` (fable-final-2b.md §2) | nicht im Bericht |
| WC-C-S3-N3 | DER-Länge mit mehr als 8 Längen-Oktetten (C-S3, #87, Fix-Runde N3) | — | Fehler (`der.ErrLengthOctets`) | im Bericht nicht ausgeführt | nicht im Bericht |
| WC-763a | Mechanik des Store-Snapshots (#763, Owner: Pflicht für v0.38.0) | `VACUUM INTO` / Online-Backup-API | `VACUUM INTO` auf einer gepoolten Verbindung | eine Lesetransaktion, Writer warten unter busy_timeout statt neu zu starten; Kopie kompaktiert, also kein Rest gelöschter Zeilen (Erase-Versprechen `store/doc.go`); SQLite 3.54.1 in modernc v1.64.0 gemessen | gering (intern) |
| WC-763b | Schreiben der Kopie (#763) | direkt / Temp-Datei + rename | Temp-Datei im Zielverzeichnis (0600), fsync, rename, Verzeichnis-fsync (nicht unter Windows) | ein Backup sieht nie eine halbe Datei | gering |
| WC-763c | Schnitt (#763) | Primitive je Store / eine Fassade je Rolle | beides: `store.Snapshot(ctx, db, path)`, `node.Node.SnapshotStore`, `controller.Controller.SnapshotStore` | go-fabric-server sichert beide Stores; der Controller im selben PR | gering (additiv) |
| WC-763d | Restore-API (#763) | eigene Funktion / Cookbook-Rezept | Rezept in `docs/guides/persistence.md` (Snapshot, Exclude, Adopt vor `node.New`); Supervisor-Semantik als vom Host zu prüfen | ein umbenannter Snapshot ist ein Store; keine zweite Öffnungsform | gering |
| WC-763e | Form der Primitive (#763) | Funktion / Methoden je Store-Typ / beides | Funktion über `*sql.DB` | eine Primitive für jedes SQLite-Handle (Credentials, Endpoints, Controller, Host-`StoreDB`) | additiv umkehrbar |
| WC-763f | Fassade bei Credentials-/Endpoints-Override (#763) | nur die DB kopieren / verweigern | `node.ErrSnapshotUnsupported` | eine Kopie ohne Fabrics oder Endpoint-Nummern wäre still unvollständig; der Host hat `store.Snapshot` | Verhaltensänderung |
| WC-763g | Lifecycle während des Snapshots (#763) | ohne Gate / Lifecycle-Slot | Lifecycle-Slot | kein Rennen mit dem Stop, der die Datei schließt; ein Stop wartet die Snapshot-Dauer ab | gering (intern) |
| WC-763h | Nach Stop (#763) | beide verweigern / StorePath `ErrStopped`, StoreDB erlaubt | StorePath `ErrStopped`, StoreDB erlaubt | die StorePath-Datei ist zu, das StoreDB-Handle gehört dem Host | gering |
| WC-763i | Controller nach Close (#763) | erlauben / `ErrClosed` | `ErrClosed` | die Regel „jede Methode nach Close“ bleibt ausnahmslos | gering |
| WC-763j | Ziel = Live-Datei (#763) | kein Schutz / `store.ErrSnapshotTarget` | `ErrSnapshotTarget` (`PRAGMA database_list` + `os.SameFile`) | das rename ersetzte sonst den Live-Store unter offenen Verbindungen | additiv |
| WC-763k | Dateiname im Rezept (#763) | `*.db` / außerhalb der Exclude-Muster | `node.snapshot` | `backup_exclude: *.db` schlösse ihn sonst aus | Doku |
| WC-764a | Pin der matter-hub-Zitate im Daemon-Guide (#764) | t0bst4r@`bf6af34d` mit Owner / RiDDiX@`664575af` | RiDDiX `664575af` (go-ha2fabric-Pin), Owner im Zitat; §3 um die Custom-VendorId und UniqueID ergänzt | `bf6af34d` gibt es nur im archivierten t0bst4r-Repo (Fable, `.git/wave-c/fable-764.md`) | Doku |
| WC-763l | Begleitdateien, die noch nicht existieren (#763, Review N2) | nur `os.SameFile` / zusätzlich Namensvergleich | `SameFile` + Namensvergleich (absolut, Verzeichnis-Symlinks aufgelöst, ohne Groß-/Kleinschreibung) für `-wal`, `-shm`, `-journal` | SQLite läse eine dort abgelegte Kopie beim nächsten Öffnen als Log | intern |
| WC-763m | Reste nach einem Absturz (#763, Review N8) | nur Doku / aufräumen | `removeLeftovers` entfernt reguläre Dateien `<base>.tmp-<Ziffern>` vor dem Anlegen; ein Snapshot je Pfad zur Zeit | keine liegengebliebene Schlüsselkopie | intern |
| WC-763n | „No writer fails“ unter Dauer-Snapshots (#763, Fix-Runde) | Aussage lassen / Grenze dokumentieren | Grenze in Godoc und Doku: im Rollback-Modus ist die Wartezeit durch busy_timeout begrenzt, Snapshots ohne Pause können einen Writer darüber halten; ein Backup nimmt einen | unter `make race` gemessen (`SQLITE_BUSY` bei `UpdateFabricLabel`) | Doku |
| WC-763o | Rezept gegen Wiederauferstehung (#763, Review M1) | Snapshot liegen lassen / nur während der Sicherung | Pre-Hook schreibt, Post-Hook löscht; Adopt nur ohne Live-Datei nach Restore; Kopie ausdrücklich außerhalb des Erase-Versprechens von `FactoryReset`/`Controller.Erase` | eine liegengebliebene Kopie überlebte sonst den Werksreset und brächte die alte Identität zurück | Doku |
| G2-1 | Form von „Value ohne Null“ (C-G2, WC-89) | Struct mit Laufzeitfehler / versiegeltes Interface | versiegeltes Interface | Nullwert ist nil, „Write ohne Wert“ greift; kein konstruierbarer Nullwert | gering |
| G2-2 | Bindung generierter Server ohne öffentliches `Wrap` (C-G2, #102) | öffentliches geprüftes Bind / interne Seam + Overlay im Compile-Test / spectest-Helfer | `internal/wrapseam`, Compile-Test per go-Overlay | ein Host-Weg (Geräte-Accessor); kein öffentlicher Testhelfer; kein Temp-Verzeichnis im Baum | mittel (vet für nicht committete Cluster entfällt) |
| G2-3 | `Declare.Events` mittypisieren (C-G2, #46) | nur Commands / beide | beide | dieselbe Klasse „jede uint32“ | gering |
| G2-4 | #43 Initial als State oder Patch | State (Plan) / Patch | generierter Patch | State setzt jedes Feld und überschriebe Defaults; Patch kennt „weggelassen“ | gering |
| G2-5 | #45 Kit-Accessor oder Host()-Erweiterung | Kit-Typ je Gerätetyp / Host-Interface erweitern | Host erweitern (Breaking, im CHANGELOG markiert) | etablierte Form (CK-2); kein Kit-Paket in der Device-API | gering |
| G2-6 | Beispiele importieren `cluster/spec` (C-G2) | erlauben / re-exportieren | erlauben | `spec.Nullable/ValueOf/NullOf` ist die eine Nullable-Form | gering |
| G2-7 | Helfer State → Patch (C-G2) | keiner / `spec.NullableOf` | `spec.NullableOf(*T)` | häufiges Rückschreibmuster | gering |
| G2-8 | Herkunft der configs-Tabelle (C-G2, #124) | Reflection im Generator / Tabelle | explizite Tabelle aus einmaliger Laufzeit-Instrumentierung; Review hat alle 237 Paare gegen die alte Regel bestätigt | gelesen statt per Konvention geraten | gering |
| G2-9 | `Device.Identify()` ohne Identify (C-G2) | Wrapper über nil / nil | nil | ein Wrapper über nil wäre nicht verhaltensneutral | gering |
| G2-10 | `SetPatch`/`StateOf`/`OnWrite` prüfen die Cluster-ID (C-G2, Review N3) | ja (Patch/State tragen `ClusterID()`) / nein | nein; Migration im CHANGELOG vollständig | Prüfung bräuchte `MatterDescribe` und die Server-Sperre bei jedem Set, auch aus Inline-Callbacks (Sperr-Reihenfolge auf heißem Pfad); `StateOf`/`OnChanged` haben keinen Fehlerkanal; der eine Host-Weg (Geräte-Accessor) ist geprüft. Koordinator-Empfehlung war ja, Begründung des Agenten angenommen | mittel |
| G2-11 | „genau ein Element“ im Writer (C-G2, Review M1) | in jedem Writer / Helfer | `spec.EncodeElement` (Unicast und Gruppe), Fehler `im.ErrUnencodableValue`; `Nullable.EncodeTLV` kodiert alles, was ein Nullable-Feld halten kann | ein Ort; kein Write ohne Data mehr | gering |
| G2-12 | Flake `TestSnapshotWritersDoNotFail/rollback` (aus #765) | busy_timeout erhöhen / Sleep / weniger, verteilte Snapshots | ein Snapshot je zehn Fabrics im Rollback-Modus | prüft die Aussage (ein Snapshot je Backup), nicht den Scheduler | gering |
| WC-PR2 | Schnitt der restlichen C-Einheiten (Owner-Wizard 2026-12-11) | ein PR / zwei Charge-PRs / ein PR je Einheit | zwei Charge-PRs: Charge 4 = C-M + C-G3-Rest + C-E1 + C-E2 + #28 Teil 2; Charge 5 = C-E3 (ADR-0005-Amendment zuerst) + C-Z; C-G2 vorher allein | reviewbar und grün, ein Fehler blockiert nicht die Welle | gering |
| WC-28c–f | #28-Rest (Folge-PR, Teil 1 18a6d43df) | — | Teil 1 ohne `node/`/`cluster/spec` (SetRegulatoryConfigResponse, BootReasonEvent, CertificateChainType); Teil 2 in Charge 4; `node.Config.BootReason`/`Node.BootReason()` werden `gendiagdef.BootReasonEnum` (WC-28f) | Muster WC-28b; kein `uint8(...)` beim Host | mittel (loom ~24 Stellen) |
| WC-M1 | Contact/Leak/Occupancy ohne Zwillinge (C-M, #99) | Materialiser entfernen (Planwortlaut) / Materialiser bauen den zustandsbehafteten Server mit `Source` | letzteres | erfüllt „nur zustandsbehaftet“ (Owner 2026-12-10); Entfernen ließe loom-Binärsensoren still ohne Cluster | mittel |
| WC-M2 | Wer trägt den Lesewert in den Server (C-M) | Bridge / Server abonniert die Quelle zwischen `MatterStart` und `MatterClose` | Server | „dumb bridge“ | gering |
| WC-M3 | Unbeobachteter Wert (C-M) | false / letzter Wert / Rohwert | false (`value && observed`) als Regel des Mess-Ports; `L01-D09` ergänzt (Fable: keine Abweichung von matter.js, das „beobachtet“ nicht kennt) | Draht unverändert; Event genau bei Attributänderung | gering |
| WC-M4–M9 | Einzelheiten C-M | — | Occupancy als `AttributeReportNotifier`; `sourceFeed` je Paket kopiert; #38 Ablage intern `uint`, Grenze typisiert; #91-Test als Ratchet (11 offene Einbetter → Folge-Issue); `KeepInstance` nur mit `Source` | siehe `.git/wave-c/report-cm.md` | gering |
| WC-M10 | Gehaltene Instanz bei zwei Topologien (C-M, Review H1) | letzte Materialisierung / neueste Assemblierung | neueste Assemblierung (`Endpoint.gen`/`keptGen`); abgelöste Topologie schreibt `kept` nie zurück | beendet Leak und Einfrieren bei ersetzter Quelle (gemessen) | mittel |
| WC-M11 | Wer schließt eine ersetzte gehaltene Instanz (C-M) | Endpoint sofort / Bridge-Abgleich | Bridge über `endpoint.Endpoint.TakeRetiredServers` (additiv) | der Lebenszyklus gehört der Bridge | gering |
| WC-M12 | `stop` wartet auf laufende Speicherung (C-M) | warten / `gen`-Wache + Occupancy-`closed` | nicht warten | ein Listener, der schließt, würde blockieren | gering |
| WC-M13 | Reihenfolge in `reconcileServer` (C-M) | Start vor Emitter / Emitter und Endpoint vor Start | Emitter vor Start | ein beim Start gespeicherter Wert erreicht sonst kein EventLog | gering |
| WC-M14 | Snapshot-Lasttests aus #765 (C-M) | Sleep / Wartezeit messen / weniger Konkurrenz, strikte Abwechslung | Rollback mit einem Writer; node abwechselnd, höchstens 12 Snapshots | prüft die Behauptung, nicht die Fairness von SQLite; 15/15 unter Last | gering |
| WC-28g–i | #28 Teil 2 | — | `NOCResponse` bleibt handgeschrieben (Optionalität ungleich), `StatusCode` typisiert; lokale `bootReasonSoftwareUpdateCompleted` typisiert; Hand-gegen-generiert-Schleifen entfallen | ~60 Rückgabestellen auf dem Sicherheitspfad unberührt | mittel |
| WC-E1a/b | C-E1 (#67, #72) | — | ctx als Parameter (endpoint) bzw. kurzlebig im `writeHandler` (im); Validierung feiner geschnitten, alle fünf `nolint` fallen | verhaltensneutral (Opus + Fable: keine Lockerung) | gering |
| WC-48a–e | C-G3 #48 | — | `spec.RequestPayload.RequestCommand()`; `spec.CustomRequest` für Vendor/JSON; `bridgetest.Session.Invoke` bleibt Pfad+Felder; Kamera wickelt an der Grenze ein; `client.CommandPath`/`CommandAt` entfernt | ein Wert für Pfad und Payload; kein Deprecation-Fenster | mittel |
| WC-104a–d | C-G3 #104 | — | `im.CommandPath` versiegelt über `ConcreteCommandPath`/`WildcardCommandPath`; Antwort ohne Endpoint als Endpoint 0 (`BD-Matter-Client-ResponseWithoutEndpoint`); Name `WildcardCommandPath` | getrennte Typen statt `Has*` | mittel |
| WC-G3-K | Wildcard-Invoke bei Dispatcher ohne Expansion (Fable KRITISCH latent, Opus M1) | Endpoint 0 / nirgends | nirgends, keine Antwort (fail-closed wie matter.js `CommandInvokeResponse.ts:344-347`) | stellt die frühere Ablehnung wieder her | gering |
| WC-G3-S | Pfad ohne Cluster/Kommando | FAILURE (bisher) / InvalidAction | InvalidAction wie matter.js und chip (`### Fixed`) | Statuscode der Referenzen | gering |
| WC-G3-N | nil-Pfad einer `CommandInvocation` | Panic / InvalidAction / überspringen | `ValidateInvokeBatch` InvalidAction, `HandleInvokeRequest` überspringt | nur programmatisch | gering |
| WC-105a–e | C-G3 #105 | — | `client.UpdateFabricScopedList[T,P]`; `specbase.FabricIndexFieldID`; bedingter Write mit DataVersion aus dem Read (Ahead of matter.js, `BD-Matter-ClientFabricListConditionalWrite`, Fable-Marker `RemoteWriter.ts:132-139`); unbekannte Felder dokumentiert statt erhalten | Fehler statt stillem Lost Update | gering |
| WC-84a/b | C-E2 #84 | — | `deps`-Interface mit Operationen auf Manager-Ebene; `manager.go` in 7 Dateien | verhaltensneutral | gering |
| WC-101a | C-E2 #101, erster Teil | interner Seam / öffentliche Optionen | `controller.Config.FabricID`, `RootNodeID`, `CATs`, `IntermediateCA` öffentlich; Rest (Accessor-Seam, Registry-Hook/Observe, SQLite-Temp-DB je Site, Ausgangsverdrahtung) als eigener Brief | sauberer Teilstand statt halbem Umbau | gering |
| WC-E3-K1 | Merge-Form von Charge 5 (C-E3, Brief `brief-ce3-fable.md` §7 K1) | ein PR Squash / ein PR Rebase / zwei PRs | **Owner 2026-12-11:** zwei PRs — C-E3 eigener PR per Rebase-Merge (Commits einzeln auf `main`), C-Z danach eigener Squash-PR | die Garantie „je Commit verhaltensneutral und grün" überlebt nur einen Rebase-Merge; Lock-Wechsel auf dem Sicherheitspfad bleiben bisectbar | gering |
| WC-E3-K2 | Feste Kodierbreiten im Writer (#26, §7 K2) | belassen / abbauen | **Owner 2026-12-11:** abbauen wie matter.js (kleinste Breite); Fälle 2/5/7/8/9 frei, Fälle 1/3/4/6 (Befund BD-Matter-FixedWidthStructs bzw. Codekommentar) eigener Commit; der Apple-Home-Commissioning-Lauf läuft **nach dem Merge** über einen Pre-Release einer Bridge (Host) auf dem gemergten `main`-Stand, nicht über ein go-fabric-Pre-Release, vor dem Release v0.38.0 (Owner 2026-12-11: „Merge. Wir testen als Pre-Release.“ / „Fabric nicht als Pre-Release, nur eine Bridge“), schlägt er fehl, wird der Commit zurückgenommen (Faktnotiz `fact-ce3.md` §4). Löst WC-29b (Hand-Encoder des Binding-Reads, Bytes unverändert) für die Breite ab | matter.js schreibt jede Ganzzahl in kleinster Breite, chip liest jede Breite; die festen Breiten sind eine Abweichung dieses Moduls ohne festgehaltenen Befund (Fälle 2/5/7/8/9) | gering (ein Commit zurück) |
| WC-E3-N1 | Wo leben die Komponenten | unexportiert in `bridge` + AST-Guard / `bridge/internal/<name>` | im Paket + Guard `TestBridgeComponentStateIsPrivate`; Pakete als Folge-ADR | ein Paketumzug verlangt je Komponente ein volles Host-Interface, Floors, archcheck — zusammen mit den Lock-Wechseln zu viel Risiko; der Guard macht den Umzug später mechanisch | gering |
| WC-E3-N2 | chip-tool zwischen den Schritten | nach jedem / nach 8 und 10 / nur am Ende | Push nach Commit 8 und 10, `chiptool.yml` abwarten | nur die Lock-Wechsel deckt ein Unit-Test nicht voll; V-Commits deckt der Compiler | gering |
| WC-E3-N3 | Ports als unveränderlicher Schnappschuss (Schritt 12) | in Charge 5 / Folge-PR / nie | Folge-PR nach dem Release-Lauf | ändert, wann ein optionaler Port sichtbar wird — nicht streng verhaltensneutral | gering |
| WC-E3-N4 | Report-Zustand nach `subscription/` | in `bridge` / umziehen | in `bridge`; Frage ins Folge-ADR von 0032 | wäre die matter.js-Form, verschiebt aber öffentliche Fläche | mittel |
| WC-E3-N5 | Anzahl Komponenten | vier (E4) / sechs | sechs: `scRouter`, `commissioningGate`, `reporter`, `sessionRoutes`, `changeWiring`, `groupMembership` | die zwei zusätzlichen sind gemessen die kohäsivsten Blöcke; ohne sie bliebe `subscribe.go` über 3000 Zeilen | gering |
| WC-E3-N6 | PASE-Claim: Router oder Gate | Router / Gate | Router | Zustand eines laufenden Handshakes; das Gate besitzt Fenster, Zähler, Lockout | gering |
| WC-E3-N7 | `paseProvider`-Slot | Port-Slot der Bridge / Router | Router | optional, zur Laufzeit wechselnd | gering |
| WC-E3-N8 | Tests mit Feldzugriff | Felder offen / Testmethoden in `_test.go` | Testmethoden, keine Ausnahme im Guard | wie WC-82 | gering |
| WC-E3-N9 | `[][]byte`, leeres `[]any` | in `bridge` / nach `cluster/wire` | nach `cluster/wire`, wenn die Messung sie als lebend zeigt; CHANGELOG `### Changed` | ein Writer für beide Stacks | gering |
| WC-E3-N10 | Klasse D (handgeschriebene `cluster/core`-Typen im Writer) | in C-E3 umstellen / nicht | nicht in C-E3; C-E3 misst nach Charge 4 und fasst `cluster/core` nicht an | gleiche Dateien wie C-K/#28-Rest | gering |
| WC-E3-N11 | Ratchet-Zielwerte | geratene Zahl / nach Schritt 11 messen | nach Schritt 11 messen und setzen | eine geratene Zahl wäre eine Konvention statt einer Messung | gering |
| WC-E3-G1 | Form des Besitz-Guards (C-E3 Commit 0) | `go/types` über `go/packages` / syntaktisch mit `go/ast` | syntaktisch: Zugriff zählt über ein Bridge-Feld vom Komponententyp, einen mit dem Typ deklarierten Bezeichner, ein Composite-Literal oder eine Methode des Typs außerhalb der Dateiliste; Schatten ignoriert (meldet eher zu viel) | läuft unter `-race` und ohne `go list` im Paket-Test (loggercheck muss unter `-race` überspringen); der Negativfall prüft alle fünf Formen | gering |
| WC-E3-G2 | Ratchet-Semantik `TestBridgeFieldCount`/`TestBridgeFileLines` | nur Obergrenze / zweiseitig | zweiseitig: darüber Fehler, darunter Fehler bis die Konstante im selben Commit gesenkt ist | so hält der Ratchet den gemessenen Wert je Commit fest (Regel aus CLAUDE.md: Ratchet im selben Commit nachziehen) | gering |
| WC-E3-B1 | Wo die Logik einer Komponente liegt (Commits 3–6) | Felder in den Typ, Logik bleibt Bridge-Methode in der alten Datei / Logik als Methoden des Typs in eigener Datei | `groupMembership` und `sessionRoutes`: Methoden des Typs in eigener Datei (`group_membership.go`, `session_routes.go`), Bridge-Methoden delegieren; `reporter` und `changeWiring`: Felder im Typ, Dateiliste des Guards nennt `subscribe.go`/`supersession.go` bzw. `subscribe.go`/`write_hold.go` bis zur Dateiteilung (Schritt 11) | die zwei kleinen Blöcke waren als Ganzes verschiebbar; die zwei großen in V zu zerlegen hätte Verschieben und Umschneiden gemischt (Brief §3: V und Dateiteilung getrennt) | gering |
| WC-E3-B2 | Rückruf-Form `groupMembership`/`sessionRoutes` | Host-Zeiger im Typ / Host bzw. Werte als Argument je Aufruf | `groupMembership`: `groupHost` als Argument (52 Test-Literale `&Bridge{}` hätten sonst einen nil-Host); `sessionRoutes`: kein Host, Zeit und Session-Objekt als Argument, die Bridge schließt die zurückgegebene Verbindung | Regel 1 (Leaf: unter dem Komponenten-Lock wird nichts der Bridge gerufen) ohne Initialisierungspflicht | gering |
| WC-E3-B3 | Testzugriff auf Tabellen (`reporter`, `changeWiring`) | Methode je Testfall / Zugriffsmethode auf die Tabelle in der `_access_test.go` | Zugriffsmethoden (`counterOwnerMap()`, `targetMap()`, `commitTable()` …) nur in der Testzugriffsdatei; Testumbau per Skript (reporter 135 Stellen in 41 Dateien, sessionRoutes 93/26, changeWiring 36/7) | verhaltensneutraler Umbau ohne Eingriff in die Testlogik; der Guard lässt keinen Feldzugriff außerhalb der Liste zu (N8) | gering |
| WC-E3-B4 | Lock-Wechsel `changeWiring` (6L): welche Felder | drei (Brief) / alle unter `b.mu` gemessenen | fünf: `measurementUnsubscribers`, `listenerWiring`, `listenerGeneration`, `listenerManager`, `switchUnsubscribers` auf `changeWiring.mu`; genommen unter `b.mu` (Ordnung `b.mu` → `mu`) in `beginWiring`, `manager`, `swapSwitchUnsubscribers`, allein in `install`, `detachGeneration`, `detachAll`, `currentSet` | gemessen stehen fünf Felder unter `b.mu`, nicht drei; `listenerManager` muss mit `subManager` atomar bleiben, daher geschachtelt statt getrennt | gering |
| WC-E3-C1 | Form `scRouter` (Commit 7) | Felder im Typ, Dateiliste nennt `securechannel.go`/`receive.go` / jedes Zugriffsmuster als Router-Methode in `sc_router.go` | Router-Methoden in `sc_router.go` (Claim: `claimPase`, `releasePase`, `paseClaimLive` …; Records: `markSigma1`, `beganHandshake`, `endIfUnchanged`, `forgetUnlessHeld` …), die Orchestrierung (Antworten, Zähler, Release, Abandon) bleibt Bridge-Methode in `securechannel.go`; Dateiliste des Guards nur `sc_router.go`, `sc_router_access_test.go` | so ist der L-Commit 8 nur Lock-Zeilen, und ab 8 hält der Guard „Felder nur unter `scRouter.mu`“ statt der Disziplin | gering |
| WC-E3-C2 | Rückruf der Record-Deadline | Host-Zeiger im Typ / `scHost` als Argument | `scHost` (`clk`, `sigma1DeadlineExpired`) als Argument der armierenden Methoden, wie `groupHost`; die Sigma3-Wartezeit rechnet die Bridge vor dem Lock (liest nur Config und ein Atomic) | keine Initialisierungspflicht für Test-Literale; die Expiry läuft vom Timer ohne Lock | gering |
| WC-E3-C3 | `heldByProvider` in `ForgetSigma1Replied` (Commit 8) | unter `scRouter.mu` lesen (Ordnung `scRouter.mu` → `CaseAdapter.mu`) / lesen, prüfen, per `seq` vergleichend löschen | unter `scRouter.mu`, wie vorher unter `b.mu` | Prüfen und Löschen bleiben ein Schritt — auf dem Sicherheitspfad keine neue Verschränkung; die Ausnahme von Regel 1 (Leaf) steht im Typkommentar, ebenso Uhr-Armieren/-Stoppen unter dem Lock (Muster `groupMembership`) | gering: CAS-Form ein kleiner Folge-Commit |
| WC-E3-C4 | Port neben Router-Zustand lesen (Commit 8) | geschachtelt `b.mu` → `scRouter.mu` / getrennt nacheinander | getrennt: `paseWindowClosed`, `awaitPaseAcceptorOfOpening` (Provider, dann Fenster), `awaitingResumeAdapter` (Record, dann CASE-Provider), `endSigma1RecordIfOver`, `unsecuredExchangeLive` (Router, dann Tracker); im Produktionscode keine Schachtelung | Provider und Fenster-Offen waren schon vorher kein gemeinsamer Schnappschuss (`IsOpen` außerhalb `b.mu`), der Tracker ab `Start` fest; jede Antwort hängt an einem Einzelwert | gering |
| WC-E3-C5 | „Geschlossen“-Bit im Router (Commit 8, Brief §5) | ja / nein | nein | kein Record-Pfad las vor Commit 8 `started`/`handlerCtx` im selben `b.mu`-Abschnitt wie den Record (`markSigma1Replied`, `sigma1BeganHandshake`); `Stop` beendet die Records nach den Handler-Waits (`endSigma1RecordsForStop`) wie vorher, und ein Record nach einem unvollständigen Wait entstand vorher ebenso | gering |
| WC-E3-C6 | `commissioningWindow` im Gate oder Port-Slot (Commit 9) | in den Gate (Brief §2.2) / Port-Slot der Bridge | Port-Slot der Bridge; das Gate hält nur `attemptWindow`, die Kopie für die Zählung | der Attach prüft `requiredPortFixedLocked` und setzt den Slot in einem `b.mu`-Abschnitt (Regel 2 in §2.0: Ports bleiben Slots); `paseWindowClosed` und `CommissioningWindow()` lesen ihn unter `b.mu` | gering |
| WC-E3-C7 | Gate mit `gateHost` (Brief §2.2) | Host-Interface mit `closeSession`/`sessionActive`/`reannounce` / keine Rückrufe | keine Rückrufe: Registry-Close, Session-Aktivität und die Timer bleiben Bridge-Orchestrierung in `pase_close.go`/`pase_deferred_close.go`; das Gate hält nur Zustand, die Bridge reicht Timer hinein und stoppt sie nach dem Lock | Leaf-Lock ohne Rückweg in die Bridge; kein Interface, das nur eine Richtung der heutigen Aufrufe spiegelt | gering |
| WC-E3-C8 | Pin-Etiketten `at b25ed960` an `recordFailedAttempt` und `failSafeSessionsClosed` (Commit 9) | heben auf `db91886c` / lassen | lassen | beide Funktionen sind nicht verschoben worden — der Brief erlaubt das Heben beim Verschieben; es gehört in den Datei-Split (Schritt 11) | gering |
| WC-E3-C9 | Umfang von `gate.mu` (Commit 10) | wie Brief §2.2 | `paseLockoutUntil`, `paseLockoutStreak`, `paseClosing`, `paseDeferred` samt den Timern der Einträge; `failedAttemptsMu` (Ordnung `failedAttemptsMu` → `w.mu`), die Atomics und `sessionTurns` (eigene `sync.Map`) unverändert; `gate.mu` und `failedAttemptsMu` werden nie zusammen gehalten; im Produktionscode keine Schachtelung `b.mu` → `gate.mu` | Lockout und Close-Tabellen teilten mit keinem anderen `b.mu`-Zustand einen Abschnitt (Registry und Tracker wurden schon vorher getrennt gelesen) | gering |
| WC-E3-K3 | PASE-Fehlversuch eines ersetzten Fensters (Test 7a: zählt hier für das neue Fenster, matter.js verwirft ihn, `DeviceCommissioner.ts:182-184`) | beibehalten / wie matter.js schließen | **Owner 2026-12-11:** beibehalten, in `BD-Matter-PASE-TimedLockout` dokumentiert (Satz aus Fable-Notiz) | strengere Seite auf dem Sicherheitspfad, höchstens ein Versuch je Fensterwechsel; keine Ökosystem-Anpassung belegt | gering |

## 5. Kritische Entscheidungen für den Owner

**O1 — #39: Entfällt die deklarierte Feldkarte `MapFields` (Owner-Entscheidung 64, ADR 0013 Amendment 2026-11-14)?**
Betrifft die Write-Formen von AccessControl und GroupKeyManagement (Sicherheitspfad, keine Lockerung: die Prüfung
gegen die Definition bleibt, sie liest dann den generierten Typ direkt).
- **(Empfehlung) Ja — die Write-Formen werden die generierten Structs, `MapFields`/`VerifyFieldMaps` entfallen.**
  Beste Architektur: dieselbe Regel wie E8 (die generierte Definition ist die eine Quelle); eine Zuordnung nach
  Namen, die es nicht gibt, kann weder veralten noch vergessen werden, und die vier handgeschriebenen Zweittypen
  (`access_control_held.go:17-24`, `group_key_management.go:658`) fallen mit. Kosten: großer Umbau auf dem ACL-Pfad.
- Nein — `MapFields` bleibt wie entschieden; nur die Form ändert sich (Karte am Konstruktor statt globaler Registry,
  Prüfung bei der Konstruktion). Kleiner, hält aber zwei Typen je Struct.

**Entschieden (Owner 2026-12-10): Ja** — `MapFields`/`VerifyFieldMaps` entfallen, die Write-Formen werden die
generierten Structs; löst Owner-Entscheidung 64 ab (ADR-0013-Amendment im PR C-K), Fable-Gegenread vor Merge.

Sonst keine. Bedingt kritisch, je nach Faktnotiz:
- **F-99:** emittiert matter.js das Event eines projizierten BooleanState/OccupancySensing bewusst anders, als der
  zustandsbehaftete Server es täte (`by_design.md:9839`), ist WC-99 eine Verhaltensänderung an einem dokumentierten
  Eintrag → dann Wizard-Schritt, sonst nicht.
  **Entschieden (Owner 2026-12-10, nach F-99): nur zustandsbehaftet** — WC-99 gilt; F-99 (`.git/wave-c/fact-99-48-105.md`)
  bestätigt: Event nur bei Wertänderung wie matter.js (`BooleanStateServer.ts:20-28`, `OccupancySensingServer.ts:68-69`)
  und chip; `BD-Matter-BooleanState-EventFollowsReadings` wird in C-M geschlossen. Umgesetzt (WC-M1): die Zwillinge
  entfallen (Bruch), die Bool-Materialiser bleiben und bauen den einen zustandsbehafteten Server mit `Source`.
- **F-105:** verlangt der Helfer ein Schreibverhalten auf ACL-Listen, das von matter.js abweicht → Wizard-Schritt. **Geklärt (F-105): keine Abweichung, kein Wizard.**

**O2 — #87: Behält die Attestierung die neue DER-Grenze (Tiefe ≤ 32, höchstens 5120 Knoten), die matter.js nicht hat?**
**Entschieden (Owner 2026-12-10): Grenze behalten** — `by_design.md` `BD-Matter-Controller-AttestationDerBounded`
(Register „Ahead of matter.js", neben `BD-Matter-Controller-CrlDerNodeBudget`); Fable-Gegenread hält
(`.git/wave-c/fable-final-2b.md` §1).

## 5a. Faktnotizen vor der Umsetzung

| Notiz | Für | Frage | Zu lesen |
| --- | --- | --- | --- |
| **F-33** | C-0 | Wo und wie nummeriert matter.js die Zugriffsstufe, und ist ProxyView dort Teil der Hierarchie? (für die Doku des einen Typs) | `packages/model/src/aspects/Access.ts` (zitiert in `cluster/spec/model.go:15-16`, von mir nicht gelesen) |
| **F-47** | C-G1 | Welche Statuscodes gibt `ChangeToMode` zurück — gemeinsame der ModeBase plus je Cluster eigene — und trägt `parity/schema.json` sie? Wenn nicht: Extraktor erweitern, kein handgeschriebenes Enum | matter.js `packages/model/src/standard/elements/mode-base.element.ts` und ein abgeleitetes (`oven-mode.element.ts`); `parity/schema.json` |
| **F-103** | C-G1 | Was erzeugt matter.js für abgeleitete Cluster (OperationalState → Rvc/OvenCavity; ModeBase → Modi): geteilte Basistypen oder je Cluster eigene? | `packages/model/src/standard/elements/operational-state.element.ts`, `rvc-operational-state.element.ts`; `packages/types/src/clusters/rvc-operational-state.ts` |
| **F-99** | C-M | Wer emittiert StateChange / OccupancyChanged in matter.js, und bei welcher Änderung? Trägt das den Eintrag `BD-Matter-BooleanState-EventFollowsReadings`? | `packages/node/src/behaviors/boolean-state/BooleanStateServer.ts` (`:19-28` laut `by_design.md:7559`), `…/occupancy-sensing/OccupancySensingServer.ts`; chip `OccupancySensingCluster.h:51-56` (laut `by_design.md:6758`); `by_design.md:9839ff` |
| **F-48** | C-G3 | Wie benennt matter.js ein Kommando im Client-Invoke (Cluster + Kommando als ein Wert)? | `packages/protocol/src/action/request/Invoke.ts`, `packages/node/src/node/client/ClientNodeInteraction.ts` (`:197-224` laut `controller/client/interact.go:295`) |
| **F-105** | C-G3 | Wie schreibt ein Client eine fabric-scoped Liste: wird FabricIndex beim Write weggelassen, und ersetzt der Write nur die Einträge der eigenen Fabric? | matter.js `packages/types/src/tlv/TlvObject.ts` (fabric-scoped Felder), `packages/protocol/src/action/request/Write.ts`; chip `src/app/WriteClient.cpp`, `examples/chip-tool/` |
| **F-80** | C-G3 | Wo wird `clientHandler` am `InteractionServer` installiert? Die Zitate `Peers.ts:546-563` und `InteractionServer.ts:218-228` in `client/interaction/handler.go:20-23` zeigen am Pin db91886c nicht mehr auf die Installation (dort stehen `#handlePeerAdded` bzw. `blockNewActivity`) | `packages/node/src/node/client/Peers.ts` (`#configureInteractionServer`), `packages/node/src/node/server/InteractionServer.ts` |

Schon gelesen, keine Notiz mehr nötig: #17 (`MessagesServer.ts:14`, `MessagesManager.cpp:43-96`), #80 Komposition
(`InteractionServer.ts:240-249`), #87 Vendor-Typen (`DclVendorInfoService.ts:41-48`, `vendor.ts:16`).

## 6. Korrekturen an der Sonnet-Karte (Stichproben am HEAD)

- **Zählung:** C2 hat 8 Befunde (Kopf der Karte: 7), C3 hat 5 (Kopf: 6; die Karte berichtigt das selbst).
- **#33:** die CHANGELOG-Zeile ist `:233`, nicht `:73` (Registerzeile). Es gibt mehr Definitionen als die vier
  genannten: `acldef.AccessControlEntryPrivilegeEnum` (`definition_gen.go:98`), die `uint8`-Konstanten
  `cluster/core/access_control.go:243-244`, `AccessControlEntryStruct.Privilege uint8` (`:320`), die generierten
  Tabellen (`schema/attribute_access_gen.go:16`, `:181`). Die Schichtregel (WC-33) fehlt der Karte ganz.
- **#26:** „teilweise" stimmt, aber der Rest ist Struktur, nicht Verhalten: der `default`-Zweig gibt
  `im.ErrUnencodableValue` (`reply.go:1248-1272`), `im.AttributeValueWriter` gibt schon `error` (`im/read.go:420`).
- **#43:** weitere `Initial map[datatype.AttributeID]any`: `cluster/camera/avstream.go:72` und die Kit-Ebene
  `specserver/server.go:100`, `declaration.go:44`; die typisierte Zielform existiert (`cluster/media/audiooutput.go:29`).
  `opstate/typed.go:45` nimmt schon `specserver.Patch`; `booleanstate_held.go:60` (Review) habe ich nicht auf einen Rest gelesen **[U]**.
- **#47:** die [U] der Karte aufgelöst: vier Ports dispatchen auf `cmdID` (`operationalstate`,
  `ovencavityoperationalstate`, `rvcoperationalstate`, `doorlock`); zehn Mode-Cluster geben `status uint8` zurück
  (`ovenmode/server_gen.go:212` und neun weitere).
- **#89:** `spec.Value[T]` hat außerhalb von `cluster/spec` nur `client/surface.go` und `client/json.go` als Nutzer
  und keinen in den Konsumenten; die Konsumenten-Treffer der Karte sind alle `Nullable`. S ist 8, nicht 11.
- **#93:** Umfang zu eng. Dieselbe Doppelform: `ICDManagement` (`icd_management.go:874`/`:910`), `TimeSynchronization`
  (`:812`/`:858`), `OTASoftwareUpdateRequestor` (`:903`/`:949`), `ThermostatServer` (`atomic.go:765`/`:772`).
  `Administrator.OnFabricRemoved` ist kein Forwarder (`administrator.go:324-336`).
- **#143:** die „34 Treffer" sind fast alle `store/storetest`; Produktionsaufrufer der zwei alten Schreiber sind nur
  `operational_credentials_pending.go:183`, `:191` (Rollback), von `RemoveGroupKeysByFabric` nur `:145`.
- **#73:** „30 Aufrufer nicht-Test" nicht bestätigt — sieben Aufrufstellen: `bridge/securechannel.go:2726`, `:2765`,
  `bridge/handlers.go:1192`, `:1455`, `client/handshake/server.go:436`, `:538`, `secure/sigma/protocol.go:1175`.
- **#82:** L=10/U=56/S=28 sind `Pair`-Aufrufe; `Edit` setzt kein Konsument (0 in allen vier).
- **#127:** der Parser der UI steht in TypeScript (`go-fabric-ui/ui/src/lib/pages/node/surface.ts:13`,
  `schema.gen.ts:2214`); der Go-Grep der Karte sieht ihn nicht.
- **#19:** Konsumenten-Treffer sind echt, nicht „evtl. Kommentar": loom nutzt `DeviceTypeNames` (9) und
  `DeviceTypeServerClusters` (15).
- **#124:** `device/defaults_declared.go` ist nicht generiert (kein „Code generated"-Kopf), `configFrom` unexportiert —
  das [U] der Karte ist aufgelöst.
- **#23:** die Karte zitiert einen Kommentar (`measurement.go:261`); eingebettet ist der Tracker an 14 Stellen.
- **#91:** 24 `*specserver.Server` + 37 `*specserver.Elements` (Summe 61 stimmt).
- **#31:** `im.StatusCode` ist ein eigener Typ (`im/status.go:49`); 5497 Treffer `im.Status…` im Modul — die Größe
  „28 `StatusError{`" unterschätzt den Befund, sobald ein Typ das Ziel ist.
- **#87:** bestätigt, Sicherheitsrelevanz genauer: `attestation` dekodiert rekursiv ohne Tiefe (`cd.go:72-99`).
- Bestätigt wie in der Karte: #28, #162 (Setter-Aufrufer nur `node/security.go`), #163, #34, #139 (Aufrufer),
  #67, #72, #61 (Zeilenzahlen), #84 (sieben Seams), #101, #17, #35, #44, #80, #29/#106 (Typen), #102 (`Wrap`/`WrapOn`).
- Nicht nachgeprüft, aus der Karte übernommen: Aufruferzahlen zu #29/#106, #34, #45 (169), #48, #102 (132/272), #104;
  #38 jenseits der drei Setter; #40-Aufrufer; #41 („3 Dateien"); #103; #125; #161 intern; #37- und #71-Treffer; #81.
