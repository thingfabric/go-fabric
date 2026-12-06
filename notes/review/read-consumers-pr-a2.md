# Konsumenten-Grep fuer PR A Teil 2 (nur Fundstellen)

Gelesen, nichts geaendert. Basis: `git ls-files '*.go'` je Repo (getrackte Dateien, ohne `vendor/`, ohne `.claude/worktrees`), HEAD wie angegeben. Importpfade beider Modulnamen (`github.com/SukramJ/go-fabric`, `thingfabric.dev/go-fabric`) und Import-Aliase (z. B. `clusterwire`, `mattercore`, `matterbridge`) wurden aufgeloest; Symbole sind als `alias.Symbol` ausgewiesen.

| Repo | HEAD | Soll laut Auftrag |
| --- | --- | --- |
| openccu-loom | a16e61e6 | a16e61e6 |
| go-ha2fabric | 6bc53a0 | 6bc53a0 |
| go-fabric-ui | 316c50c | 316c50c |
| go-fabric-server | aea3568 | aea3568 |

Abgleich: kein Repo weicht vom genannten Commit ab.

## Keine Treffer in allen vier

- 02 bridge.PaseHandler / CaseHandler
- 03 mrp.EncodeStatusReport / SCStatus* / SCOpcode*
- 04 exchange.StatusReport / DecodeStatusReport
- 04b AttachChannel
- 04c NewUnsecuredSession
- 04d SetAddr
- 05 bdx.StatusReport
- 06 handshake.PASE / handshake.CASE
- 07 mdns.OperationalResolver
- 08b Header.Marshal (Text, alle Dateien)
- 09 modebase.* Min/Max
- 10 modeselect.DescriptionMaxBytes
- 10b DescriptionMaxBytes (Text)
- 12 core.ProductAppearanceStruct / KeySetWriteRequest / *Response
- 13 SessionIntervals (Text)
- 14b wire.NewAdministratorCommissioning*

Gegenprobe fuer die leeren Qualifizierer-Muster: ein reiner Textsuchlauf (`git grep`) ueber `PaseHandler|CaseHandler|EncodeStatusReport|SCStatus|SCOpcode|DecodeStatusReport|OperationalResolver|modebase|KeySetWriteRequest|bdx.StatusReport|exchange.StatusReport|handshake.(PASE|CASE)` liefert in allen vier Repos nur Treffer ohne Bezug zu go-fabric-Symbolen: go-fabric-server `protocol/schema/tables_gen.go:358,996,5380,6047` enthaelt den Text `ProductAppearanceStruct` als generierten Schema-Namen (kein Import von `cluster/core`). Alle anderen Begriffe: null Treffer.

Hinweis zu go-fabric-ui: das Repo importiert `thingfabric.dev/go-fabric/{device,fabrictest,node}` (und weitere Pakete ausser den gesuchten), kein `cluster/wire`.

## Trefferzahl je Muster und Repo

| Muster | openccu-loom | go-ha2fabric | go-fabric-ui | go-fabric-server |
| --- | --- | --- | --- | --- |
| 01 cluster/wire (jedes Symbol) | 85 | 0 | 0 | 0 |
| 04e .Addr() (nur Dateien, die go-fabric importieren) | 0 | 1 | 1 | 7 |
| 08 .Marshal( in Dateien, die transport/message importieren | 4 | 0 | 0 | 0 |
| 11 Symbole aus Paketen pump / alarm / fan | 66 | 0 | 0 | 0 |
| 14 AdministratorCommissioning (Text) | 13 | 0 | 2 | 1 |
| 15 SessionID / ExchangeID / MessageCounter (Dateien mit go-fabric-Import) | 45 | 14 | 8 | 8 |

## 01 cluster/wire (jedes Symbol)

Symbole (Anzahl): `clusterwire.ClosureControlAttrCurrentErrorList` x2, `clusterwire.ClosureControlAttrMainState` x6, `clusterwire.ClosureControlAttrOverallCurrentState` x4, `clusterwire.ClosureControlAttrOverallTargetState` x2, `clusterwire.ClosureControlClusterID` x2, `clusterwire.ClosureControlCmdCalibrate` x1, `clusterwire.ClosureControlCmdMoveTo` x7, `clusterwire.ClosureControlCmdStop` x4, `clusterwire.ClosureControlFeaturePositioning` x1, `clusterwire.ClosureControlFeatureVentilation` x1, `clusterwire.ClosureCurrentPosition` x1, `clusterwire.ClosureCurrentPositionFullyClosed` x1, `clusterwire.ClosureCurrentPositionFullyOpened` x1, `clusterwire.ClosureCurrentPositionOpenedForVentilation` x1, `clusterwire.ClosureMainState` x1, `clusterwire.ClosureMainStateMoving` x2, `clusterwire.ClosureMainStateSetupRequired` x1, `clusterwire.ClosureMainStateStopped` x2, `clusterwire.ClosureOverallCurrentState` x2, `wire.DoorLockAttrActuatorEnabled` x1, `wire.DoorLockAttrLockState` x2, `wire.DoorLockAttrLockType` x2, `wire.DoorLockAttrOperatingMode` x1, `wire.DoorLockAttrSupportedOperatingModes` x1, `wire.DoorLockCmdLockDoor` x5, `wire.DoorLockCmdUnboltDoor` x4, `wire.DoorLockCmdUnlockDoor` x4, `wire.LevelStepModeDown` x4, `wire.LevelStepModeUp` x3, `wire.MoveToLevelRequest` x14, `wire.StepRequest` x2

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1149 | `clusterwire.ClosureControlClusterID` | `if srv.MatterClusterID() != clusterwire.ClosureControlClusterID {` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1151 | `clusterwire.ClosureControlClusterID` | `srv.MatterClusterID(), clusterwire.ClosureControlClusterID)` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1158 | `clusterwire.ClosureControlAttrMainState` | `err := srv.MatterWrite(context.Background(), clusterwire.ClosureControlAttrMainState,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1185 | `clusterwire.ClosureControlAttrMainState` | `clusterwire.ClosureControlAttrMainState,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1186 | `clusterwire.ClosureControlAttrCurrentErrorList` | `clusterwire.ClosureControlAttrCurrentErrorList,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1187 | `clusterwire.ClosureControlAttrOverallCurrentState` | `clusterwire.ClosureControlAttrOverallCurrentState,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1188 | `clusterwire.ClosureControlAttrOverallTargetState` | `clusterwire.ClosureControlAttrOverallTargetState,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1216 | `clusterwire.ClosureControlCmdMoveTo` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1222 | `clusterwire.ClosureControlCmdStop` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdStop,` |
| openccu-loom | internal/model/custom/cover/cover_functions_test.go:1228 | `clusterwire.ClosureControlCmdCalibrate` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdCalibrate,` |
| openccu-loom | internal/model/custom/cover/matter_closure_command_priority_test.go:66 | `clusterwire.ClosureControlCmdMoveTo` | `{"MoveTo fully open", clusterwire.ClosureControlCmdMoveTo, closuredef.MoveToRequest{Position: &open}},` |
| openccu-loom | internal/model/custom/cover/matter_closure_command_priority_test.go:67 | `clusterwire.ClosureControlCmdMoveTo` | `{"MoveTo fully closed", clusterwire.ClosureControlCmdMoveTo, closuredef.MoveToRequest{Position: &closed}},` |
| openccu-loom | internal/model/custom/cover/matter_closure_command_priority_test.go:68 | `clusterwire.ClosureControlCmdMoveTo` | `{"MoveTo ventilation", clusterwire.ClosureControlCmdMoveTo, closuredef.MoveToRequest{Position: &vent}},` |
| openccu-loom | internal/model/custom/cover/matter_closure_command_priority_test.go:69 | `clusterwire.ClosureControlCmdStop` | `{"Stop", clusterwire.ClosureControlCmdStop, nil},` |
| openccu-loom | internal/model/custom/cover/matter_closure_command_priority_test.go:84 | `clusterwire.ClosureControlCmdStop` | `if c.cmdID == clusterwire.ClosureControlCmdStop {` |
| openccu-loom | internal/model/custom/cover/matter_closure_motion_test.go:66 | `clusterwire.ClosureControlAttrMainState` | `if got, _ := srv.MatterRead(clusterwire.ClosureControlAttrMainState); got != uint8(clusterwire.ClosureMainStateMoving) {` |
| openccu-loom | internal/model/custom/cover/matter_closure_motion_test.go:66 | `clusterwire.ClosureMainStateMoving` | `if got, _ := srv.MatterRead(clusterwire.ClosureControlAttrMainState); got != uint8(clusterwire.ClosureMainStateMoving) {` |
| openccu-loom | internal/model/custom/cover/matter_closure_motion_test.go:71 | `clusterwire.ClosureControlAttrMainState` | `if got, _ := srv.MatterRead(clusterwire.ClosureControlAttrMainState); got != uint8(clusterwire.ClosureMainStateStopped) {` |
| openccu-loom | internal/model/custom/cover/matter_closure_motion_test.go:71 | `clusterwire.ClosureMainStateStopped` | `if got, _ := srv.MatterRead(clusterwire.ClosureControlAttrMainState); got != uint8(clusterwire.ClosureMainStateStopped) {` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:28 | `clusterwire.ClosureMainState` | `want  clusterwire.ClosureMainState` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:30 | `clusterwire.ClosureMainStateSetupRequired` | `{"nothing observed (SetupRequired)", func(*Garage) {}, clusterwire.ClosureMainStateSetupRequired},` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:33 | `clusterwire.ClosureMainStateStopped` | `}, clusterwire.ClosureMainStateStopped},` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:37 | `clusterwire.ClosureMainStateMoving` | `}, clusterwire.ClosureMainStateMoving},` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:52 | `clusterwire.ClosureControlAttrMainState` | `if v, _ := srv.MatterRead(clusterwire.ClosureControlAttrMainState); v != uint8(c.want) {` |
| openccu-loom | internal/model/custom/cover/matter_closure_stop_forward_test.go:55 | `clusterwire.ClosureControlCmdStop` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdStop, nil); err != nil {` |
| openccu-loom | internal/model/custom/cover/matter_test.go:200 | `clusterwire.ClosureCurrentPosition` | `want  clusterwire.ClosureCurrentPosition` |
| openccu-loom | internal/model/custom/cover/matter_test.go:202 | `clusterwire.ClosureCurrentPositionFullyOpened` | `{DoorStateOpen, clusterwire.ClosureCurrentPositionFullyOpened},` |
| openccu-loom | internal/model/custom/cover/matter_test.go:203 | `clusterwire.ClosureCurrentPositionOpenedForVentilation` | `{DoorStateVentilation, clusterwire.ClosureCurrentPositionOpenedForVentilation},` |
| openccu-loom | internal/model/custom/cover/matter_test.go:204 | `clusterwire.ClosureCurrentPositionFullyClosed` | `{DoorStateClosed, clusterwire.ClosureCurrentPositionFullyClosed},` |
| openccu-loom | internal/model/custom/cover/matter_test.go:208 | `clusterwire.ClosureControlAttrOverallCurrentState` | `v, ok := srv.MatterRead(clusterwire.ClosureControlAttrOverallCurrentState)` |
| openccu-loom | internal/model/custom/cover/matter_test.go:212 | `clusterwire.ClosureOverallCurrentState` | `st, ok := v.(*clusterwire.ClosureOverallCurrentState)` |
| openccu-loom | internal/model/custom/cover/matter_test.go:238 | `clusterwire.ClosureControlAttrOverallCurrentState` | `v, ok := srv.MatterRead(clusterwire.ClosureControlAttrOverallCurrentState)` |
| openccu-loom | internal/model/custom/cover/matter_test.go:242 | `clusterwire.ClosureOverallCurrentState` | `st, _ := v.(*clusterwire.ClosureOverallCurrentState)` |
| openccu-loom | internal/model/custom/cover/matter_test.go:265 | `clusterwire.ClosureControlFeatureVentilation` | `if fm&clusterwire.ClosureControlFeatureVentilation == 0 {` |
| openccu-loom | internal/model/custom/cover/matter_test.go:268 | `clusterwire.ClosureControlFeaturePositioning` | `if fm&clusterwire.ClosureControlFeaturePositioning == 0 {` |
| openccu-loom | internal/model/custom/cover/matter_test.go:292 | `clusterwire.ClosureControlCmdMoveTo` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:599 | `clusterwire.ClosureControlAttrMainState` | `clusterwire.ClosureControlAttrMainState,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:600 | `clusterwire.ClosureControlAttrCurrentErrorList` | `clusterwire.ClosureControlAttrCurrentErrorList,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:601 | `clusterwire.ClosureControlAttrOverallCurrentState` | `clusterwire.ClosureControlAttrOverallCurrentState,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:602 | `clusterwire.ClosureControlAttrOverallTargetState` | `clusterwire.ClosureControlAttrOverallTargetState,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:756 | `clusterwire.ClosureControlCmdMoveTo` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,` |
| openccu-loom | internal/model/custom/cover/matter_test.go:765 | `clusterwire.ClosureControlCmdMoveTo` | `if _, err := srv.MatterInvoke(context.Background(), clusterwire.ClosureControlCmdMoveTo,` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:102 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: 0}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:123 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: 100}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:146 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: level}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:171 | `wire.LevelStepModeDown` | `fields := map[uint8]any{0: uint64(wire.LevelStepModeDown), 1: uint64(200)}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:190 | `wire.LevelStepModeDown` | `fields := map[uint8]any{0: uint64(wire.LevelStepModeDown), 1: uint64(200)}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:212 | `wire.LevelStepModeUp` | `fields := map[uint8]any{0: uint64(wire.LevelStepModeUp), 1: uint64(20)}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:33 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: 100}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:51 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: 100, OptionsMask: 1, OptionsOverride: 1}` |
| openccu-loom | internal/model/custom/light/matter_level_options_test.go:80 | `wire.MoveToLevelRequest` | `req := wire.MoveToLevelRequest{Level: 100, OptionsMask: tc.optionsMask, OptionsOverride: tc.optionsOverride}` |
| openccu-loom | internal/model/custom/light/matter_step_wire_fields_test.go:30 | `wire.LevelStepModeUp` | `fields := map[uint8]any{0: uint64(wire.LevelStepModeUp), 1: uint64(20)}` |
| openccu-loom | internal/model/custom/light/matter_step_wire_fields_test.go:48 | `wire.LevelStepModeDown` | `fields := map[uint8]any{0: uint64(wire.LevelStepModeDown), 1: uint64(20)}` |
| openccu-loom | internal/model/custom/light/matter_test.go:382 | `wire.MoveToLevelRequest` | `if _, err := lv.MatterInvoke(context.Background(), levelcontrol.CmdMoveToLevelWithOnOff, wire.MoveToLevelRequest{Level: matterLevelMinDefault}); err !` |
| openccu-loom | internal/model/custom/light/matter_test.go:392 | `wire.MoveToLevelRequest` | `if _, err := lv.MatterInvoke(context.Background(), levelcontrol.CmdMoveToLevelWithOnOff, wire.MoveToLevelRequest{Level: 190}); err != nil {` |
| openccu-loom | internal/model/custom/light/matter_test.go:528 | `wire.MoveToLevelRequest` | `if _, err := srv.MatterInvoke(context.Background(), 0x00, wire.MoveToLevelRequest{Level: 190}); err != nil {` |
| openccu-loom | internal/model/custom/light/matter_test.go:553 | `wire.MoveToLevelRequest` | `fields := wire.MoveToLevelRequest{Level: 190, TransitionTime: &tt}` |
| openccu-loom | internal/model/custom/light/matter_test.go:599 | `wire.MoveToLevelRequest` | `fields := wire.MoveToLevelRequest{Level: 1, TransitionTime: &tt}` |
| openccu-loom | internal/model/custom/light/matter_test.go:628 | `wire.MoveToLevelRequest` | `fields := wire.MoveToLevelRequest{Level: 190}` |
| openccu-loom | internal/model/custom/light/matter_test.go:652 | `wire.MoveToLevelRequest` | `fields := wire.MoveToLevelRequest{Level: 190, TransitionTime: &tt}` |
| openccu-loom | internal/model/custom/light/matter_test.go:676 | `wire.MoveToLevelRequest` | `fields := wire.MoveToLevelRequest{Level: 190, TransitionTime: &tt}` |
| openccu-loom | internal/model/custom/light/matter_test.go:697 | `wire.StepRequest` | `fields := wire.StepRequest{StepMode: wire.LevelStepModeUp, StepSize: 10}` |
| openccu-loom | internal/model/custom/light/matter_test.go:697 | `wire.LevelStepModeUp` | `fields := wire.StepRequest{StepMode: wire.LevelStepModeUp, StepSize: 10}` |
| openccu-loom | internal/model/custom/light/matter_test.go:716 | `wire.StepRequest` | `fields := wire.StepRequest{StepMode: wire.LevelStepModeDown, StepSize: 200}` |
| openccu-loom | internal/model/custom/light/matter_test.go:716 | `wire.LevelStepModeDown` | `fields := wire.StepRequest{StepMode: wire.LevelStepModeDown, StepSize: 200}` |
| openccu-loom | internal/model/custom/lock/matter_command_priority_test.go:61 | `wire.DoorLockCmdLockDoor` | `{"LockDoor", wire.DoorLockCmdLockDoor},` |
| openccu-loom | internal/model/custom/lock/matter_command_priority_test.go:62 | `wire.DoorLockCmdUnlockDoor` | `{"UnlockDoor", wire.DoorLockCmdUnlockDoor},` |
| openccu-loom | internal/model/custom/lock/matter_command_priority_test.go:63 | `wire.DoorLockCmdUnboltDoor` | `{"UnboltDoor", wire.DoorLockCmdUnboltDoor},` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:105 | `wire.DoorLockAttrLockState` | `c.MatterRead(wire.DoorLockAttrLockState)` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:106 | `wire.DoorLockAttrLockType` | `c.MatterRead(wire.DoorLockAttrLockType)` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:38 | `wire.DoorLockCmdLockDoor` | `if _, err := c.MatterInvoke(requesterCtx(), wire.DoorLockCmdLockDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:54 | `wire.DoorLockCmdUnlockDoor` | `if _, err := c.MatterInvoke(requesterCtx(), wire.DoorLockCmdUnlockDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:70 | `wire.DoorLockCmdUnboltDoor` | `if _, err := c.MatterInvoke(requesterCtx(), wire.DoorLockCmdUnboltDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:85 | `wire.DoorLockCmdLockDoor` | `cmds := []uint32{wire.DoorLockCmdLockDoor, wire.DoorLockCmdUnlockDoor, wire.DoorLockCmdLockDoor}` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:85 | `wire.DoorLockCmdUnlockDoor` | `cmds := []uint32{wire.DoorLockCmdLockDoor, wire.DoorLockCmdUnlockDoor, wire.DoorLockCmdLockDoor}` |
| openccu-loom | internal/model/custom/lock/matter_dataversion_test.go:85 | `wire.DoorLockCmdLockDoor` | `cmds := []uint32{wire.DoorLockCmdLockDoor, wire.DoorLockCmdUnlockDoor, wire.DoorLockCmdLockDoor}` |
| openccu-loom | internal/model/custom/lock/matter_test.go:140 | `wire.DoorLockCmdLockDoor` | `if _, err := srv(r.lock).MatterInvoke(requesterCtx(), wire.DoorLockCmdLockDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/matter_test.go:152 | `wire.DoorLockCmdUnlockDoor` | `if _, err := srv(r.lock).MatterInvoke(requesterCtx(), wire.DoorLockCmdUnlockDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/matter_test.go:168 | `wire.DoorLockCmdUnboltDoor` | `_, err := srv(r.lock).MatterInvoke(requesterCtx(), wire.DoorLockCmdUnboltDoor, nil)` |
| openccu-loom | internal/model/custom/lock/matter_test.go:182 | `wire.DoorLockCmdUnboltDoor` | `if _, err := srv(r.lock).MatterInvoke(requesterCtx(), wire.DoorLockCmdUnboltDoor, nil); err != nil {` |
| openccu-loom | internal/model/custom/lock/parity_matterjs_test.go:75 | `wire.DoorLockAttrLockState` | `{wire.DoorLockAttrLockState, "LockState (0x0000)"},` |
| openccu-loom | internal/model/custom/lock/parity_matterjs_test.go:76 | `wire.DoorLockAttrLockType` | `{wire.DoorLockAttrLockType, "LockType (0x0001)"},` |
| openccu-loom | internal/model/custom/lock/parity_matterjs_test.go:77 | `wire.DoorLockAttrActuatorEnabled` | `{wire.DoorLockAttrActuatorEnabled, "ActuatorEnabled (0x0002)"},` |
| openccu-loom | internal/model/custom/lock/parity_matterjs_test.go:78 | `wire.DoorLockAttrOperatingMode` | `{wire.DoorLockAttrOperatingMode, "OperatingMode (0x0025)"},` |
| openccu-loom | internal/model/custom/lock/parity_matterjs_test.go:79 | `wire.DoorLockAttrSupportedOperatingModes` | `{wire.DoorLockAttrSupportedOperatingModes, "SupportedOperatingModes (0x0026)"},` |

## 04e .Addr() (nur Dateien, die go-fabric importieren)

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| go-ha2fabric | cmd/ha2fabric/exits_test.go:36 | `.Addr()` | `"LISTEN": freePort(t, "udp"), "WEB_LISTEN": taken.Addr().String(),` |
| go-fabric-ui | fabricui/abandoned_status_test.go:63 | `.Addr()` | `addr := srv.Listener.Addr().String()` |
| go-fabric-server | controllerapi/cmd_node.go:277 | `.Addr()` | `si, sj := targets[i].Addr().String(), targets[j].Addr().String()` |
| go-fabric-server | controllerapi/cmd_node.go:296 | `.Addr()` | `r := pingResult{IP: ap.Addr().String(), Port: ap.Port()}` |
| go-fabric-server | controllerapi/ping_internal_test.go:45 | `.Addr()` | `return client.NetworkAddress{IP: ap.Addr(), Port: ap.Port()}` |
| go-fabric-server | internal/daemon/daemon_test.go:354 | `.Addr()` | `addr := ln.Addr().String()` |
| go-fabric-server | internal/daemon/proxy_test.go:154 | `.Addr()` | `c, err := newProxyCentral([]esphome.Proxy{{Addr: f.Addr(), Key: testKey}}, esphome.Options{Logger: slog.New(slog.DiscardHandler)})` |
| go-fabric-server | internal/daemon/run.go:446 | `.Addr()` | `if err := protocol.CheckBound(ln.Addr(), c.Token); err != nil {` |
| go-fabric-server | internal/daemon/run.go:449 | `.Addr()` | `c.apiAddr = ln.Addr()` |

## 08 .Marshal( in Dateien, die transport/message importieren

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| openccu-loom | tests/scenario/scenario_harness_test.go:1000 | `.Marshal(` | `datagram := append(ackHdr.Marshal(), enc.Ciphertext...)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:944 | `.Marshal(` | `payload := append(proto.Marshal(), body...) //nolint:gocritic // appendAssign: the header is the prefix of a fresh datagram` |
| openccu-loom | tests/scenario/scenario_harness_test.go:955 | `.Marshal(` | `datagram := append(hdr.Marshal(), enc.Ciphertext...)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:995 | `.Marshal(` | `enc, err := peerSess.Encrypt(&ackHdr, securityFlagsByte(&ackHdr), ackProto.Marshal())` |

## 11 Symbole aus Paketen pump / alarm / fan

Symbole (Anzahl): `alarm.AlarmCritical [cluster/alarm]` x4, `alarm.AlarmNormal [cluster/alarm]` x6, `alarm.AlarmState [cluster/alarm]` x2, `alarm.AlarmWarning [cluster/alarm]` x3, `alarm.AttrBatteryAlert [cluster/alarm]` x2, `alarm.AttrCOState [cluster/alarm]` x4, `alarm.AttrEndOfServiceAlert [cluster/alarm]` x1, `alarm.AttrExpressedState [cluster/alarm]` x6, `alarm.AttrHardwareFaultAlert [cluster/alarm]` x1, `alarm.AttrSmokeState [cluster/alarm]` x5, `alarm.AttrTestInProgress [cluster/alarm]` x1, `alarm.ClusterID [cluster/alarm]` x5, `alarm.CmdSelfTestRequest [cluster/alarm]` x1, `alarm.EventSmokeAlarm [cluster/alarm]` x1, `alarm.ExpressedNormal [cluster/alarm]` x6, `alarm.ExpressedSmokeAlarm [cluster/alarm]` x6, `alarm.ExpressedState [cluster/alarm]` x2, `alarm.FeatureCOAlarm [cluster/alarm]` x1, `alarm.FeatureSmokeAlarm [cluster/alarm]` x2, `alarm.Revision [cluster/alarm]` x1, `alarm.SelfTester [cluster/alarm]` x1, `alarm.Server [cluster/alarm]` x5

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:48 | `alarm.AlarmState [cluster/alarm]` | `wantAlarm     alarm.AlarmState` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:49 | `alarm.ExpressedState [cluster/alarm]` | `wantExpressed alarm.ExpressedState` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:52 | `alarm.AlarmNormal [cluster/alarm]` | `{SmokeStatusIdleOff, alarm.AlarmNormal, alarm.ExpressedNormal, "idle"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:52 | `alarm.ExpressedNormal [cluster/alarm]` | `{SmokeStatusIdleOff, alarm.AlarmNormal, alarm.ExpressedNormal, "idle"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:53 | `alarm.AlarmCritical [cluster/alarm]` | `{SmokeStatusPrimaryAlarm, alarm.AlarmCritical, alarm.ExpressedSmokeAlarm, "this detector sensed smoke"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:53 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `{SmokeStatusPrimaryAlarm, alarm.AlarmCritical, alarm.ExpressedSmokeAlarm, "this detector sensed smoke"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:54 | `alarm.AlarmWarning [cluster/alarm]` | `{SmokeStatusSecondaryAlarm, alarm.AlarmWarning, alarm.ExpressedSmokeAlarm, "a peer detector sensed smoke"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:54 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `{SmokeStatusSecondaryAlarm, alarm.AlarmWarning, alarm.ExpressedSmokeAlarm, "a peer detector sensed smoke"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:55 | `alarm.AlarmNormal [cluster/alarm]` | `{SmokeStatusIntrusion, alarm.AlarmNormal, alarm.ExpressedNormal, "the installation is using the sounder; no smoke was sensed"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:55 | `alarm.ExpressedNormal [cluster/alarm]` | `{SmokeStatusIntrusion, alarm.AlarmNormal, alarm.ExpressedNormal, "the installation is using the sounder; no smoke was sensed"},` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:58 | `alarm.AttrSmokeState [cluster/alarm]` | `if got, ok := srv.MatterRead(alarm.AttrSmokeState); !ok \|\| got != uint8(tc.wantAlarm) {` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:61 | `alarm.AttrExpressedState [cluster/alarm]` | `if got, ok := srv.MatterRead(alarm.AttrExpressedState); !ok \|\| got != uint8(tc.wantExpressed) {` |
| openccu-loom | internal/model/custom/siren/matter_intrusion_test.go:79 | `alarm.AlarmNormal [cluster/alarm]` | `matterSaysSmoke := smokeStatusToAlarmState(st) != alarm.AlarmNormal` |
| openccu-loom | internal/model/custom/siren/matter_test.go:386 | `alarm.AlarmState [cluster/alarm]` | `want   alarm.AlarmState` |
| openccu-loom | internal/model/custom/siren/matter_test.go:388 | `alarm.AlarmNormal [cluster/alarm]` | `{SmokeStatusIdleOff, alarm.AlarmNormal},` |
| openccu-loom | internal/model/custom/siren/matter_test.go:389 | `alarm.AlarmWarning [cluster/alarm]` | `{SmokeStatusSecondaryAlarm, alarm.AlarmWarning},` |
| openccu-loom | internal/model/custom/siren/matter_test.go:390 | `alarm.AlarmCritical [cluster/alarm]` | `{SmokeStatusPrimaryAlarm, alarm.AlarmCritical},` |
| openccu-loom | internal/model/custom/siren/matter_test.go:394 | `alarm.AlarmNormal [cluster/alarm]` | `{SmokeStatusIntrusion, alarm.AlarmNormal},` |
| openccu-loom | internal/model/custom/siren/matter_test.go:399 | `alarm.ClusterID [cluster/alarm]` | `srv := findCluster(t, r.siren, alarm.ClusterID)` |
| openccu-loom | internal/model/custom/siren/matter_test.go:400 | `alarm.AttrSmokeState [cluster/alarm]` | `v, ok := srv.MatterRead(alarm.AttrSmokeState)` |
| openccu-loom | internal/model/custom/siren/matter_test.go:411 | `alarm.ClusterID [cluster/alarm]` | `srv := findCluster(t, r.siren, alarm.ClusterID)` |
| openccu-loom | internal/model/custom/siren/matter_test.go:416 | `alarm.FeatureSmokeAlarm [cluster/alarm]` | `if got := v.(uint32); got != uint32(alarm.FeatureSmokeAlarm) {` |
| openccu-loom | internal/model/custom/siren/matter_test.go:417 | `alarm.FeatureSmokeAlarm [cluster/alarm]` | `t.Fatalf("FeatureMap = 0x%08X, want 0x%08X (SMOKE only)", got, uint32(alarm.FeatureSmokeAlarm))` |
| openccu-loom | internal/model/custom/siren/matter_test.go:426 | `alarm.ClusterID [cluster/alarm]` | `srv := findCluster(t, r.siren, alarm.ClusterID)` |
| openccu-loom | internal/model/custom/siren/matter_test.go:427 | `alarm.AttrCOState [cluster/alarm]` | `if v, ok := srv.MatterRead(alarm.AttrCOState); ok {` |
| openccu-loom | internal/model/custom/siren/matter_test.go:436 | `alarm.SelfTester [cluster/alarm]` | `// source implements no alarm.SelfTester, SelfTestRequest stays out of` |
| openccu-loom | internal/model/custom/siren/matter_test.go:440 | `alarm.ClusterID [cluster/alarm]` | `srv := findCluster(t, r.siren, alarm.ClusterID)` |
| openccu-loom | internal/model/custom/siren/matter_test.go:441 | `alarm.CmdSelfTestRequest [cluster/alarm]` | `for _, cmd := range []uint32{alarm.CmdSelfTestRequest, 0xFE} {` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:100 | `alarm.AttrBatteryAlert [cluster/alarm]` | `{alarm.AttrBatteryAlert, "BatteryAlert"},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:101 | `alarm.AttrHardwareFaultAlert [cluster/alarm]` | `{alarm.AttrHardwareFaultAlert, "HardwareFaultAlert"},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:102 | `alarm.AttrEndOfServiceAlert [cluster/alarm]` | `{alarm.AttrEndOfServiceAlert, "EndOfServiceAlert"},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:103 | `alarm.AttrTestInProgress [cluster/alarm]` | `{alarm.AttrTestInProgress, "TestInProgress"},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:129 | `alarm.FeatureCOAlarm [cluster/alarm]` | `if fm.(uint32)&uint32(alarm.FeatureCOAlarm) != 0 {` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:133 | `alarm.AttrCOState [cluster/alarm]` | `if id == alarm.AttrCOState {` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:137 | `alarm.AttrCOState [cluster/alarm]` | `if _, ok := srv.MatterRead(alarm.AttrCOState); ok {` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:151 | `alarm.ExpressedState [cluster/alarm]` | `want   alarm.ExpressedState` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:153 | `alarm.ExpressedNormal [cluster/alarm]` | `{SmokeStatusIdleOff, alarm.ExpressedNormal},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:154 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `{SmokeStatusSecondaryAlarm, alarm.ExpressedSmokeAlarm},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:155 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `{SmokeStatusPrimaryAlarm, alarm.ExpressedSmokeAlarm},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:159 | `alarm.ExpressedNormal [cluster/alarm]` | `{SmokeStatusIntrusion, alarm.ExpressedNormal},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:162 | `alarm.AttrExpressedState [cluster/alarm]` | `got, ok := alarmServerFor(t, c.status).MatterRead(alarm.AttrExpressedState)` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:284 | `alarm.ClusterID [cluster/alarm]` | `{alarm.ClusterID, "SmokeCoAlarm", alarm.Revision()},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:284 | `alarm.Revision [cluster/alarm]` | `{alarm.ClusterID, "SmokeCoAlarm", alarm.Revision()},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:77 | `alarm.Server [cluster/alarm]` | `func smokeAlarmServer(t *testing.T) *alarm.Server {` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:80 | `alarm.Server [cluster/alarm]` | `srv, ok := matterServers(t, s)[0].(*alarm.Server)` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:82 | `alarm.Server [cluster/alarm]` | `t.Fatalf("SmokeSiren assembles %T, want *alarm.Server", matterServers(t, s)[0])` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:98 | `alarm.AttrExpressedState [cluster/alarm]` | `{alarm.AttrExpressedState, "ExpressedState"},` |
| openccu-loom | internal/model/custom/siren/parity_matterjs_test.go:99 | `alarm.AttrSmokeState [cluster/alarm]` | `{alarm.AttrSmokeState, "SmokeState"},` |
| openccu-loom | internal/model/custom/siren/siren_test.go:788 | `alarm.AttrExpressedState [cluster/alarm]` | `v, ok := srv.MatterRead(alarm.AttrExpressedState)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:789 | `alarm.ExpressedNormal [cluster/alarm]` | `if !ok \|\| v != uint8(alarm.ExpressedNormal) {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:790 | `alarm.ExpressedNormal [cluster/alarm]` | `t.Errorf("ExpressedState before observation = %v ok=%v, want (%d, true)", v, ok, alarm.ExpressedNormal)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:797 | `alarm.AttrExpressedState [cluster/alarm]` | `v, ok = srv.MatterRead(alarm.AttrExpressedState)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:798 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `if !ok \|\| v != uint8(alarm.ExpressedSmokeAlarm) {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:799 | `alarm.ExpressedSmokeAlarm [cluster/alarm]` | `t.Errorf("ExpressedState PRIMARY = %v ok=%v, want (%d, true)", v, ok, alarm.ExpressedSmokeAlarm)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:803 | `alarm.AttrSmokeState [cluster/alarm]` | `v, ok = srv.MatterRead(alarm.AttrSmokeState)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:804 | `alarm.AlarmCritical [cluster/alarm]` | `if !ok \|\| v != uint8(alarm.AlarmCritical) {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:805 | `alarm.AlarmCritical [cluster/alarm]` | `t.Errorf("SmokeState PRIMARY = %v ok=%v, want (%d, true)", v, ok, alarm.AlarmCritical)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:809 | `alarm.AttrCOState [cluster/alarm]` | `if v, ok = srv.MatterRead(alarm.AttrCOState); ok {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:826 | `alarm.AttrExpressedState [cluster/alarm]` | `if err := srv.MatterWrite(context.Background(), alarm.AttrExpressedState, nil); err == nil {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:849 | `alarm.AttrBatteryAlert [cluster/alarm]` | `v, ok := srv.MatterRead(alarm.AttrBatteryAlert)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:850 | `alarm.AlarmNormal [cluster/alarm]` | `if !ok \|\| v != uint8(alarm.AlarmNormal) {` |
| openccu-loom | internal/model/custom/siren/siren_test.go:862 | `alarm.AttrSmokeState [cluster/alarm]` | `v, ok := srv.MatterRead(alarm.AttrSmokeState)` |
| openccu-loom | internal/model/custom/siren/siren_test.go:863 | `alarm.AlarmWarning [cluster/alarm]` | `if !ok \|\| v != uint8(alarm.AlarmWarning) {` |
| openccu-loom | internal/model/custom/siren/smoke_matter_events_test.go:40 | `alarm.Server [cluster/alarm]` | `srv, ok := matterServers(t, s)[0].(*alarm.Server)` |
| openccu-loom | internal/model/custom/siren/smoke_matter_events_test.go:42 | `alarm.Server [cluster/alarm]` | `t.Fatalf("SmokeSiren assembles %T, want *alarm.Server", matterServers(t, s)[0])` |
| openccu-loom | internal/model/custom/siren/smoke_matter_events_test.go:51 | `alarm.EventSmokeAlarm [cluster/alarm]` | `if id == alarm.EventSmokeAlarm {` |

## 14 AdministratorCommissioning (Text)

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| openccu-loom | cmd/openccu-loom/daemon_matter.go:1081 | `AdministratorCommissioning` | `// commissioner's AdministratorCommissioning.` |
| openccu-loom | cmd/openccu-loom/daemon_matter.go:573 | `AdministratorCommissioning` | `// paired controller's AdministratorCommissioning (multi-admin).` |
| openccu-loom | cmd/openccu-loom/daemon_matter_facade_test.go:226 | `AdministratorCommissioning` | `// controller's AdministratorCommissioning).` |
| openccu-loom | cmd/openccu-loom/daemon_matter_window_cluster_wiring_test.go:22 | `AdministratorCommissioning` | `// endpoint serves AdministratorCommissioning, and a window the daemon` |
| openccu-loom | cmd/openccu-loom/daemon_matter_window_cluster_wiring_test.go:25 | `AdministratorCommissioning` | `// AdministratorCommissioning attributes for administrator windows alone,` |
| openccu-loom | cmd/openccu-loom/daemon_matter_window_cluster_wiring_test.go:76 | `AdministratorCommissioning` | `t.Fatalf("AdministratorCommissioning.WindowStatus read = %+v; the root endpoint must serve it", results)` |
| openccu-loom | cmd/openccu-loom/daemon_matter_window_cluster_wiring_test.go:92 | `AdministratorCommissioning` | `"the REST opener never reached the window the AdministratorCommissioning cluster is wired to",` |
| openccu-loom | cmd/openccu-loom/matter_status_adapter.go:60 | `AdministratorCommissioning` | `// Open rather than the AdministratorCommissioning snapshot: the node's` |
| openccu-loom | internal/north/rest/node_api.go:27 | `AdministratorCommissioning` | `// for a commissioner's (AdministratorCommissioning) window. The handler` |
| openccu-loom | tests/chiptool/admincommissioning_test.go:18 | `AdministratorCommissioning` | `// AdministratorCommissioning.WindowStatus. After commissioning the` |
| openccu-loom | tests/chiptool/commissioning_test.go:87 | `AdministratorCommissioning` | `// window via the AdministratorCommissioning REST flow and pairs a` |
| openccu-loom | tests/chiptool/descriptor_test.go:130 | `AdministratorCommissioning` | `// AdministratorCommissioning (0x003C), GeneralDiagnostics (0x0033).` |
| openccu-loom | tests/chiptool/descriptor_test.go:149 | `AdministratorCommissioning` | `0x003C, // AdministratorCommissioning` |
| go-fabric-ui | fabricui/gofabric/window_kind_e2e_test.go:37 | `AdministratorCommissioning` | `// AdministratorCommissioning (0x003C) OpenBasicCommissioningWindow (0x01).` |
| go-fabric-ui | fabricui/ports.go:82 | `AdministratorCommissioning` | `// node's own included, which the AdministratorCommissioning snapshot` |
| go-fabric-server | protocol/schema/tables_gen.go:1067 | `AdministratorCommissioning` | `&Cluster{ID: 60, Name: "AdministratorCommissioning", Revision: 1,` |

## 15 SessionID / ExchangeID / MessageCounter (Dateien mit go-fabric-Import)

| Repo | datei:zeile | Symbol | Kontext |
| --- | --- | --- | --- |
| openccu-loom | tests/scenario/scenario_harness_test.go:1114 | `ExchangeID` | `ctx, dg.size, dg.proto.ProtocolID, dg.proto.Opcode, dg.proto.ExchangeID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:1126 | `SessionID` | `h.subMgr.CloseSession(spec.SessionID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:1144 | `SessionID` | `if seen := h.seenCounters[hdr.SessionID]; seen != nil {` |
| openccu-loom | tests/scenario/scenario_harness_test.go:1145 | `MessageCounter` | `delete(seen, hdr.MessageCounter)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:1187 | `ExchangeID` | `h.sendStatusResponseOn(spec, proto.ExchangeID, im.StatusSuccess, true)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:1190 | `ExchangeID` | `h.bindings[st.BindExchangeIDTo] = proto.ExchangeID` |
| openccu-loom | tests/scenario/scenario_harness_test.go:254 | `SessionID` | `if _, dupe := bridgeSessionByID[spec.SessionID]; dupe {` |
| openccu-loom | tests/scenario/scenario_harness_test.go:255 | `SessionID` | `t.Fatalf("scenario: subscriptions[%d]: session_id %d already used by an earlier subscription", i, spec.SessionID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:257 | `SessionID` | `bridgeSessionByID[spec.SessionID] = bSess` |
| openccu-loom | tests/scenario/scenario_harness_test.go:258 | `SessionID` | `peerSessionByID[spec.SessionID] = pSess` |
| openccu-loom | tests/scenario/scenario_harness_test.go:264 | `SessionID` | `fabricByID[spec.SessionID] = spec.fabric()` |
| openccu-loom | tests/scenario/scenario_harness_test.go:373 | `ExchangeID` | `h.sendStatusResponseOn(spec, proto.ExchangeID, im.StatusSuccess, true)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:701 | `SessionID` | `peerSess, sessOK := h.peerSessionByID[hdr.SessionID]` |
| openccu-loom | tests/scenario/scenario_harness_test.go:703 | `SessionID` | `h.t.Errorf("%s: no peer session for header.SessionID=%d (have %v)", ctx, hdr.SessionID, sortedSessionIDs(h.peerSessionByID))` |
| openccu-loom | tests/scenario/scenario_harness_test.go:703 | `SessionID` | `h.t.Errorf("%s: no peer session for header.SessionID=%d (have %v)", ctx, hdr.SessionID, sortedSessionIDs(h.peerSessionByID))` |
| openccu-loom | tests/scenario/scenario_harness_test.go:742 | `SessionID` | `seen := h.seenCounters[dg.hdr.SessionID]` |
| openccu-loom | tests/scenario/scenario_harness_test.go:745 | `SessionID` | `h.seenCounters[dg.hdr.SessionID] = seen` |
| openccu-loom | tests/scenario/scenario_harness_test.go:747 | `MessageCounter` | `if _, dup := seen[dg.hdr.MessageCounter]; dup {` |
| openccu-loom | tests/scenario/scenario_harness_test.go:751 | `MessageCounter` | `seen[dg.hdr.MessageCounter] = struct{}{}` |
| openccu-loom | tests/scenario/scenario_harness_test.go:823 | `ExchangeID` | `if st.ExchangeIDFresh && h.seenExchanges[proto.ExchangeID] {` |
| openccu-loom | tests/scenario/scenario_harness_test.go:824 | `ExchangeID` | `h.t.Errorf("%s: proto.ExchangeID = %d was met earlier in this scenario — the bridge reused an exchange instead of opening a new one", ctx, proto.Exc` |
| openccu-loom | tests/scenario/scenario_harness_test.go:824 | `ExchangeID` | `h.t.Errorf("%s: proto.ExchangeID = %d was met earlier in this scenario — the bridge reused an exchange instead of opening a new one", ctx, proto.Exc` |
| openccu-loom | tests/scenario/scenario_harness_test.go:826 | `ExchangeID` | `h.seenExchanges[proto.ExchangeID] = true` |
| openccu-loom | tests/scenario/scenario_harness_test.go:829 | `ExchangeID` | `if proto.ExchangeID == sp.PeerSubscribeExchangeID {` |
| openccu-loom | tests/scenario/scenario_harness_test.go:830 | `ExchangeID` | `h.t.Errorf("%s: proto.ExchangeID = %d equals subscription[session=%d] subscribe-exchange — an ongoing report reused the peer-opened exchange",` |
| openccu-loom | tests/scenario/scenario_harness_test.go:831 | `ExchangeID` | `ctx, proto.ExchangeID, sp.SessionID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:831 | `SessionID` | `ctx, proto.ExchangeID, sp.SessionID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:838 | `ExchangeID` | `h.bindings[st.BindExchangeIDTo] = proto.ExchangeID` |
| openccu-loom | tests/scenario/scenario_harness_test.go:841 | `MessageCounter` | `h.bindings[st.BindCounterTo] = hdr.MessageCounter` |
| openccu-loom | tests/scenario/scenario_harness_test.go:932 | `SessionID` | `peerSess, ok := h.peerSessionByID[spec.SessionID]` |
| openccu-loom | tests/scenario/scenario_harness_test.go:934 | `SessionID` | `h.t.Errorf("scenario: no peer session for session_id %d", spec.SessionID)` |
| openccu-loom | tests/scenario/scenario_harness_test.go:941 | `ExchangeID` | `ExchangeID: exchangeID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:946 | `SessionID` | `SessionID:  spec.SessionID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:946 | `SessionID` | `SessionID:  spec.SessionID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:973 | `SessionID` | `peerSess, ok := h.peerSessionByID[hdr.SessionID]` |
| openccu-loom | tests/scenario/scenario_harness_test.go:975 | `SessionID` | `peerSess, ok = h.peerSessionByID[spec.SessionID]` |
| openccu-loom | tests/scenario/scenario_harness_test.go:985 | `MessageCounter` | `AckCounter: hdr.MessageCounter,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:987 | `ExchangeID` | `ExchangeID: proto.ExchangeID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:987 | `ExchangeID` | `ExchangeID: proto.ExchangeID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:991 | `SessionID` | `SessionID:  hdr.SessionID,` |
| openccu-loom | tests/scenario/scenario_harness_test.go:991 | `SessionID` | `SessionID:  hdr.SessionID,` |
| openccu-loom | tests/scenario/scenario_transport_filter_test.go:113 | `SessionID` | `delete(h.seenCounters[dg.hdr.SessionID], dg.hdr.MessageCounter)` |
| openccu-loom | tests/scenario/scenario_transport_filter_test.go:113 | `MessageCounter` | `delete(h.seenCounters[dg.hdr.SessionID], dg.hdr.MessageCounter)` |
| openccu-loom | tests/scenario/scenario_transport_filter_test.go:24 | `SessionID` | `hdr:   message.Header{SessionID: sessionID, MessageCounter: counter},` |
| openccu-loom | tests/scenario/scenario_transport_filter_test.go:24 | `MessageCounter` | `hdr:   message.Header{SessionID: sessionID, MessageCounter: counter},` |
| go-ha2fabric | internal/bridge/bridge_r6_e2e_test.go:119 | `SessionID` | `if c := e.ha.Candidates()[0]; c.SessionID != e.ha.Offers()[0].SessionID \|\| c.Candidate["candidate"] != "candidate:9 1 UDP 1 192.0.2.1 5000 typ host"` |
| go-ha2fabric | internal/bridge/bridge_r6_e2e_test.go:119 | `SessionID` | `if c := e.ha.Candidates()[0]; c.SessionID != e.ha.Offers()[0].SessionID \|\| c.Candidate["candidate"] != "candidate:9 1 UDP 1 192.0.2.1 5000 typ host"` |
| go-ha2fabric | internal/bridge/bridge_r6_e2e_test.go:264 | `SessionID` | `e.ha.SetWebRTCScript(func(o hatest.Offer) []map[string]any { return []map[string]any{hatest.SessionEvent(o.SessionID)} })` |
| go-ha2fabric | internal/bridge/bridge_r6_e2e_test.go:295 | `SessionID` | `e.ha.SetWebRTCScript(func(o hatest.Offer) []map[string]any { return []map[string]any{hatest.SessionEvent(o.SessionID)} })` |
| go-ha2fabric | internal/bridge/bridge_r6_e2e_test.go:92 | `SessionID` | `e.ha.SetWebRTCScript(func(o hatest.Offer) []map[string]any { return []map[string]any{hatest.SessionEvent(o.SessionID)} })` |
| go-ha2fabric | internal/camera/camera.go:490 | `SessionID` | `old := h.sessions[args.SessionID]` |
| go-ha2fabric | internal/camera/camera.go:491 | `SessionID` | `delete(h.sessions, args.SessionID)` |
| go-ha2fabric | internal/camera/camera.go:498 | `SessionID` | `h.log.Warn("camera.offer_failed", slog.Int("session", int(args.SessionID)), slog.String("error", err.Error()))` |
| go-ha2fabric | internal/camera/camera.go:502 | `SessionID` | `h.tell(ctx, args.SessionID, ReasonICEFailed)` |
| go-ha2fabric | internal/camera/camera.go:506 | `SessionID` | `ss := &session{id: args.SessionID, stream: stream}` |
| go-ha2fabric | internal/camera/camera.go:519 | `SessionID` | `Id: args.SessionID, PeerNodeId: args.PeerNodeID, PeerEndpointId: args.OriginatingEndpointID,` |
| go-ha2fabric | internal/camera/camera.go:720 | `SessionID` | `ss.haID = ev.SessionID` |
| go-ha2fabric | internal/camera/camera.go:726 | `SessionID` | `err := h.up.Candidate(cctx, h.entity, ev.SessionID, c)` |
| go-ha2fabric | internal/camera/camera_test.go:231 | `SessionID` | `SessionID: id, StreamUsage: wpdef.StreamUsageLiveView, VideoStreams: &[]uint16{3, 4}, AudioStreams: &[]uint16{},` |
| go-fabric-ui | fabricui/events.go:197 | `SessionID` | `SessionID        uint16 'json:"session_id"'` |
| go-fabric-ui | fabricui/gofabric/e2e_test.go:343 | `SessionID` | `SessionID     int    'json:"session_id"'` |
| go-fabric-ui | fabricui/handlers_controller.go:2088 | `SessionID` | `SessionID:        int(c.ID),` |
| go-fabric-ui | fabricui/handlers_diagnostics.go:23 | `SessionID` | `SessionID        uint16 'json:"session_id"'` |
| go-fabric-ui | fabricui/handlers_diagnostics.go:41 | `SessionID` | `SessionID:        s.ID,` |
| go-fabric-ui | fabricui/handlers_topology.go:298 | `SessionID` | `SessionID: ptr(s.ID), FabricIndex: ptr(s.FabricIndex), NodeIDHex: hex64(s.PeerNodeID),` |
| go-fabric-ui | fabricui/handlers_topology.go:59 | `SessionID` | `SessionID     *uint16          'json:"session_id,omitempty"'` |
| go-fabric-ui | fabricui/handlers_topology_test.go:150 | `SessionID` | `if !ok \|\| ev.SessionID != 17 \|\| ev.Subscriptions != 3 \|\| ev.PeerNodeIDHex != "000000000001B669" \|\| ev.PeerIdleSeconds != 45 {` |
| go-fabric-server | controllerapi/camera_events.go:228 | `SessionID` | `k := sessionAt{e.NodeID, e.Endpoint, e.SessionID}` |
| go-fabric-server | controllerapi/camera_events.go:247 | `SessionID` | `if st := c.cam.starts[i]; !st.answered && st.returned && st.node == e.NodeID && st.endpoint == e.Endpoint && st.id == e.SessionID {` |
| go-fabric-server | controllerapi/camera_events.go:305 | `SessionID` | `if e.SessionID == sess.ID {` |
| go-fabric-server | controllerapi/camera_events_internal_test.go:103 | `SessionID` | `c.sessionEnded(camera.SessionEnd{NodeID: 1, Endpoint: 1, SessionID: 3, Cause: camera.EndPeer})` |
| go-fabric-server | controllerapi/camera_events_internal_test.go:109 | `SessionID` | `c.sessionEnded(camera.SessionEnd{NodeID: 1, Endpoint: 1, SessionID: 9, Cause: camera.EndPeer})` |
| go-fabric-server | controllerapi/camera_wire.go:463 | `SessionID` | `NodeID: e.NodeID, EndpointID: e.Endpoint, WebRTCSessionID: e.SessionID, Cause: string(e.Cause),` |
| go-fabric-server | controllerapi/camera_wire_internal_test.go:153 | `SessionID` | `ended := string(protocol.MustEncode(wireSessionEnded(camera.SessionEnd{NodeID: 1, Endpoint: 1, SessionID: 3, Cause: camera.EndPeer, Reason: ptr(uint8(` |
| go-fabric-server | controllerapi/camera_wire_internal_test.go:159 | `SessionID` | `overflow := string(protocol.MustEncode(wireSessionEnded(camera.SessionEnd{NodeID: 1, Endpoint: 1, SessionID: 4, Cause: camera.EndSignalOverflow})))` |
