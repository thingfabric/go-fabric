# Konsumenten-Last PR A (typisierte IDs, AttributeValueWriter mit error)

Karte für den Koordinator, kein Zitatbeleg. Grobe Grep-Zahlen (Heuristik), nur `.go`, ohne `vendor/`, `.git/`, `.claude/` (loom hat dort 177 weitere importierende Dateien in `.claude/worktrees`, ausgeschlossen).

| Repo | HEAD | .go-Dateien | importieren go-fabric |
| --- | --- | --- | --- |
| openccu-loom | 0628d544 | 3581 | 177 |
| go-ha2fabric | 6bc53a0 | 117 | 46 |
| go-fabric-ui | 316c50c | 107 | 51 |
| go-fabric-server | aea3568 | 195 | 99 |

Alle auf go-fabric v0.34.0 laut Auftrag (go.mod nicht gegengeprüft).

Methode für Punkt 2: Aliase der `cluster/spec/...`-Imports je Datei aufgelöst, dann `<alias>.ClusterID|Attr*|Cmd*|Event*` gezählt. Spec-Konstanten sind heute untypisiert/`uint32` (`func (Declare) ClusterID() uint32 { return ClusterID }`, cluster/spec/onoff/server_gen.go:302); `schema.DeviceTypeID` ist `uint16` (schema/devicetypes.go:15), `schema.DeviceTypeIDOf(devtype uint32)` (schema/lookup.go:44).

## openccu-loom (0628d544)

1. 177 Dateien. Pakete (Dateien): device 38, endpoint 33, contract 31, im 27, cluster/onoff 20, node 18, store 16, cluster/spec/onoff 13, cluster/spec 13, parity 12, cluster/wire 12, tlv 11, spec/thermostat 9, bridge 9, surface 8, spec/colorcontrol 8, spec/windowcovering 7, spec/bridgeddevicebasicinformation 7, fabrictest 6, eligibility 6, spec/levelcontrol 6, spec/closurecontrol 6, dahinter Einzelpakete (cluster/levelcontrol, core, alarm, thermo, specserver, schema, mdns, secure/*, transport/*, groups, bootid, ...).
2. Kategorien:
   - `schema.DeviceTypeID`: 13 Treffer in 5 Dateien (pkg/interfaces/matter.go:320; internal/model/generic/matter_device.go:120; tests/integration/matter_endpoint_cluster_conformance_test.go:74,104,129,257). Dazu `schema.DeviceTypeNames[...]` (tests/contract/w2pkg_matter_device_type_name_coverage_test.go:149). Loom hält Gerätetypen als `uint16` (`ep.DeviceType == uint16(fabricdevice.ClosureID)`, cmd/openccu-loom/daemon_matter_surface_test.go:40; internal/model/generic/switch_matter.go:32) — Wechsel auf uint32 trifft diese Stellen.
   - Spec-Konstanten: Attr 231 (29 Dateien; daemon_matter_root_node_label_test.go:45, generic/w2Gen_parity_matterjs_onoff_test.go:121), ClusterID 44 (25 Dateien; custom/siren/matter_test.go:399), Cmd 57 (11 Dateien; custom/lock/matter.go:91), Event 1.
   - ID-benannte uint-Variablen/Felder/Parameter (grob): ca. 87, z. B. `MatterRead(attrID uint32)` (tests/scenario/scenario_topologies_test.go:195), `clusterID uint32` (internal/north/matteradapter/candidates_test.go:26), `fabric uint8` (cmd/openccu-loom/daemon_matter_acl_wiring_test.go:41). Viel davon Test-/Fake-Code.
3. Writer: keine Definition und keine Nutzung von `im.AttributeValueWriter`, `wire.AttributeValueWriter`, `CommandFieldsWriter` in allen `.go`-Dateien. Indirekt: `bridge.EncodeReportData(rd)` (als `matterbridge`) in tests/contract/subscribe_initial_wire_truth_test.go:79,125,162 und internal/model/generic/select_matter_test.go:165 — gibt bereits `(wire, err)` zurück; Signatur der Funktion im go-fabric nicht geprüft. `im.ReportData`-Literale mit `im.AttributeValue{...}` (subscribe_initial_wire_truth_test.go:46-157, select_matter_test.go:165) sind Wertliterale, vom Writer-Typ nicht berührt. Kein `ReportData.MarshalTLV(enc, writer)`-Aufruf gefunden.
4. Explizite Konvertierungen an go-fabric-Stellen: ca. 109 (Heuristik, Zeilen mit uintN( plus ID-Token; enthält Test-Werte). Beispiele: cmd/openccu-loom/daemon_matter_surface_test.go:40; internal/model/generic/switch_matter.go:32; internal/model/custom/switch/matter_parity_test.go:113 (`uint64(0)` als Attributwert, kein ID-Fall — Zahl ist daher obere Schranke).

## go-ha2fabric (6bc53a0)

1. 46 Dateien. Pakete (Vorkommen): node 18, device 15, fabrictest 14, controller/client 9, spec/onoff 8, eligibility 6, spec 6, contract 5, spec/webrtctransportprovider 5, spec/cameraavstreammanagement 5, clock 4, camera 3, spec/windowcovering 3, switchcluster/levelcontrol/bridgeddevicebasicinformation je 2, Rest je 1.
2. `schema.DeviceTypeID`: 0. ClusterID 78 (14 Dateien; internal/bridge/bridge_p2r3_e2e_test.go:108, bridge_r6_e2e_test.go:203, bridge_c2_e2e_test.go:91), Cmd 46 (10 Dateien; bridge_r5_e2e_test.go:187), Attr 21 (4 Dateien; bridge_c1_e2e_test.go:108), Event 8 (2 Dateien; bridge_r5_e2e_test.go:131). Fast alles E2E-Tests über `client.CommandAt(ep, def.ClusterID, cmd)` / `fabrictest.Invoke`. ID-benannte uint-Stellen ca. 13 (z. B. `invoke := func(cmd uint32)` bridge_p2r3_e2e_test.go:107).
3. Writer: keine Treffer.
4. Konvertierungen: ca. 7. Beispiel internal/config/node.go:63 (`DeviceType: uint16(device.AggregatorType().ID)`, `VendorID: c.VendorID`).

## go-fabric-ui (316c50c)

1. 51 Dateien. Pakete: node 30, controller/client 11, surface 10, fabrictest 9, controller 9, eligibility 7, device 5, schema 4, controller/topology 4, controller/softwareupdate 4, contract 4, controller/commissioner 3, client/discovery 3, diag 2, controller/attestation 2, clock 2, spec/icdmanagement 2, spec/accesscontrol 2, Rest je 1 (thread, bletest, spec/operationalcredentials, binding, basicinformation, spec).
2. `schema.DeviceTypeID` 3 (fabricui/devicetype_names.go:54; fabricui/node_detail.go:309 und fabricui/gofabric/node.go:200 jeweils `schema.DeviceTypeIDOf`), sonstige `schema.*` 17 (4 Dateien). Spec-Konstanten: ClusterID 8, Attr 21, in nur 2 Dateien (fabricui/gofabric/gofabric_test.go:104 `accesscontrol.ClusterID != 0x001F`, gofabric/node.go:126,133,224). Lokale uint32-Konstanten statt Spec-Import (`clusterFixedLabel uint32 = 0x0040` node_detail.go:30; `attrReachable uint32 = 0x0011` gofabric/node.go:43); ID-benannte uint-Stellen ca. 63 (z. B. `ep uint16` handlers_endpoint_test.go:58). Das UI hält IDs überwiegend als rohe Zahlen an der node-/client-Grenze.
3. Writer: keine Treffer.
4. Konvertierungen: ca. 4 (fabricui/handlers_controller.go:1797 `u.Consent(ctx, id, uint16(b.VendorID), uint16(b.ProductID), uint32(...))`).

## go-fabric-server (aea3568)

1. 99 Dateien. Pakete: node 35, controller 25, controller/client 23, device 14, fabrictest 13, controller/topology 12, controller/camera 11, clock 11, controller/attestation 10, controller/softwareupdate 9, contract 9, surface 8, controller/commissioner 7, spec/webrtctransportprovider 7, spec/cameraavstreammanagement 6, controller/ble 5, spec/onoff 5, dcl 4, client/discovery 4, thread 3, cameratest 3, spec/{threadnetworkdiagnostics,networkcommissioning,doorlock} je 3, ble/esphome 3, parity 2, ble/bluez 2, bdx/otaimage 2, dazu ca. 40 weitere cluster/spec/* je 1-2 (generierte Registry bridgeapi/clusters_gen.go).
2. `schema.DeviceTypeID` 0 (sonstige `schema.*` 2: internal/daemon/surface.go:113,114). ClusterID 150 (9 Dateien, davon der Großteil als Map-Schlüssel in generiertem `bridgeapi/clusters_gen.go:147,175,236`; controllerapi/camera_session_test.go:355), Cmd 8 (controllerapi/cmd_interact.go:395), Attr 2 (bridgeapi/kit_internal_test.go:105). ID-benannte uint-Stellen ca. 46, überwiegend `nodeID uint64` (controllerapi/cmd_ota.go:93, cmd_subscribe.go:20) — betrifft NodeID/FabricIndex/VendorID-Typisierung.
3. Writer: keine Treffer.
4. Konvertierungen: ca. 26 (internal/daemon/run.go:546 `VendorID: uint16(c.VendorID)`; controllerapi/ota_upload.go:143 `uint64(info.VendorID)`).

## Writer-Stellen (Punkt 3, vollständig)

Keine in allen vier Repos: weder Nutzer noch Definition von `im.AttributeValueWriter`, `wire.AttributeValueWriter`, `CommandFieldsWriter` (auch nicht die Feldnamen `ValueWriter`/`valueWriter` außerhalb von loom `pkg/hmapi/api.go:73,79`, was ein CCU-eigenes Interface ohne go-fabric-Bezug ist). Einzige indirekte Berührung: `bridge.EncodeReportData` in openccu-loom (siehe oben). Nicht gemessen: ob `bridge.Codec{ValueWriter: ...}` (go-fabric/bridge/codec.go:20) von Konsumenten gefüllt wird — Grep nach `Codec{`/`bridge.Codec` fand keine Treffer.

## Aufwand

| Repo | Aufwand | Begründung |
| --- | --- | --- |
| openccu-loom | mittel bis groß | ~330 Spec-Konstanten-Verwendungen und 13 `schema.DeviceTypeID`-Stellen, dazu viele uint16/uint32/uint8-Rohtypen für Gerätetyp, Attribut-, Cluster- und Fabric-IDs in Produktions- und Testcode; keine Writer-Berührung. |
| go-ha2fabric | klein | 46 Dateien, fast nur Spec-Konstanten in E2E-Tests über `client.CommandAt`; je nach untypisierter Konstanten-Zuweisung kaum Konvertierungen (ca. 7). |
| go-fabric-ui | klein | Nur 3 `DeviceTypeID`-Stellen und wenige Spec-Konstanten; eigene uint32-Konstanten und `uint16(VendorID)`-Konvertierungen an der node-/client-Grenze sind die Hauptstellen. |
| go-fabric-server | klein bis mittel | 150 ClusterID-Verwendungen sind überwiegend in generiertem `clusters_gen.go` (Generator anpassen), dazu `nodeID uint64`/VendorID-Konvertierungen (ca. 26) im controllerapi; keine Writer-Berührung. |
