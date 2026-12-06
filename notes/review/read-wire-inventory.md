# `cluster/wire` inventory (B2 step 1)

Measured at 73aeaf477 with `go/packages` (type-checked uses, tests included, every package of the module; `_b2inv`, not committed): one row per exported package-level identifier of `cluster/wire`. **Users** counts files outside `cluster/wire` that use the identifier (non-test / test). Methods and fields are not counted. The verdict is the plan's (B2 step 2): an identifier with a generated counterpart is removed; `appcodec.go` stays; `admincommissioning.go` is B4's (O5).

## admincommissioning.go (17)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `AdministratorCommissioning` | TypeName | 1/1 | B4 (O5): moves to cluster/core | B4 |
| `AdministratorCommissioningConfig` | TypeName | 1/0 | B4 (O5): moves to cluster/core | B4 |
| `AnyWindowReporter` | TypeName | 1/0 | B4 (O5): moves to cluster/core | B4 |
| `CommissioningWindowStatus` | TypeName | 0/2 | B4 (O5): moves to cluster/core | B4 |
| `ErrAdmCommBusy` | Var | 1/3 | B4 (O5): moves to cluster/core | B4 |
| `ErrAdmCommPakeParameter` | Var | 0/0 | B4 (O5): moves to cluster/core | B4 |
| `ErrAdmCommWindowNotOpen` | Var | 0/2 | B4 (O5): moves to cluster/core | B4 |
| `FabricCounter` | TypeName | 0/0 | B4 (O5): moves to cluster/core | B4 |
| `NewAdministratorCommissioning` | Func | 0/2 | B4 (O5): moves to cluster/core | B4 |
| `NewAdministratorCommissioningWith` | Func | 1/0 | B4 (O5): moves to cluster/core | B4 |
| `OpenWindowParams` | TypeName | 3/19 | B4 (O5): moves to cluster/core | B4 |
| `VendorIDResolver` | TypeName | 0/0 | B4 (O5): moves to cluster/core | B4 |
| `WindowController` | TypeName | 3/0 | B4 (O5): moves to cluster/core | B4 |
| `WindowStatusBasic` | Const | 2/3 | B4 (O5): moves to cluster/core | B4 |
| `WindowStatusClosed` | Const | 3/12 | B4 (O5): moves to cluster/core | B4 |
| `WindowStatusEnhanced` | Const | 2/8 | B4 (O5): moves to cluster/core | B4 |
| `WindowStatusSnapshot` | TypeName | 3/2 | B4 (O5): moves to cluster/core | B4 |

## appcodec.go (9)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `AttributeValueReader` | Func | 1/1 | — (bridge/client codec glue) | stays |
| `AttributeValueWriter` | Func | 1/1 | — (bridge/client codec glue) | stays |
| `CommandFieldsReader` | Func | 1/0 | — (bridge/client codec glue) | stays |
| `CommandFieldsWriter` | Func | 1/2 | — (bridge/client codec glue) | stays |
| `DecodeGenericTagMap` | Func | 0/0 | — (bridge/client codec glue) | stays |
| `DrainContainer` | Func | 0/0 | — (bridge/client codec glue) | stays |
| `EncodeApplicationResponse` | Func | 0/0 | — (bridge/client codec glue) | stays |
| `EncodeApplicationValue` | Func | 0/0 | — (bridge/client codec glue) | stays |
| `ResponseCommandOf` | Func | 1/0 | — (bridge/client codec glue) | stays |

## modebase.go (11)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `ChangeToModeFieldNewMode` | Const | 0/1 | `<derivation>.ChangeToModeRequest.NewMode` | removed |
| `ChangeToModeResponse` | TypeName | 2/5 | `<derivation>.ChangeToModeResponse` | removed |
| `DishwasherModeClusterID` | Const | 0/1 | `dishwashermode.ClusterID` | removed |
| `LaundryWasherModeClusterID` | Const | 0/2 | `laundrywashermode.ClusterID` | removed |
| `ModeBaseCmdChangeToMode` | Const | 0/2 | `<derivation>.CmdChangeToMode` | removed |
| `ModeBaseCmdChangeToModeResponse` | Const | 1/0 | `<derivation>.CmdChangeToModeResponse` | removed |
| `ModeOptionList` | TypeName | 1/0 | `<derivation>.ModeOptionStruct` (list: `[]…`) | removed |
| `ModeOptionStruct` | TypeName | 2/3 | `<derivation>.ModeOptionStruct` | removed |
| `ModeTagStruct` | TypeName | 1/1 | `<derivation>.ModeTagStruct` | removed |
| `RvcCleanModeClusterID` | Const | 0/1 | `rvccleanmode.ClusterID` | removed |
| `RvcRunModeClusterID` | Const | 0/2 | `rvcrunmode.ClusterID` | removed |

## closurecontrol.go (60)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `ClosureControlAttrCountdownTime` | Const | 0/1 | `closurecontrol.AttrCountdownTime` | removed |
| `ClosureControlAttrCurrentErrorList` | Const | 2/3 | `closurecontrol.AttrCurrentErrorList` | removed |
| `ClosureControlAttrLatchControlModes` | Const | 1/2 | `closurecontrol.AttrLatchControlModes` | removed |
| `ClosureControlAttrMainState` | Const | 2/10 | `closurecontrol.AttrMainState` | removed |
| `ClosureControlAttrOverallCurrentState` | Const | 1/4 | `closurecontrol.AttrOverallCurrentState` | removed |
| `ClosureControlAttrOverallTargetState` | Const | 1/6 | `closurecontrol.AttrOverallTargetState` | removed |
| `ClosureControlClusterID` | Const | 0/2 | `closurecontrol.ClusterID` | removed |
| `ClosureControlCmdCalibrate` | Const | 0/4 | `closurecontrol.CmdCalibrate` | removed |
| `ClosureControlCmdMoveTo` | Const | 0/6 | `closurecontrol.CmdMoveTo` | removed |
| `ClosureControlCmdStop` | Const | 0/6 | `closurecontrol.CmdStop` | removed |
| `ClosureControlEventEngageStateChanged` | Const | 0/1 | `closurecontrol.EventEngageStateChanged` | removed |
| `ClosureControlEventMovementCompleted` | Const | 0/2 | `closurecontrol.EventMovementCompleted` | removed |
| `ClosureControlEventOperationalError` | Const | 0/1 | `closurecontrol.EventOperationalError` | removed |
| `ClosureControlEventSecureStateChanged` | Const | 0/1 | `closurecontrol.EventSecureStateChanged` | removed |
| `ClosureControlFeatureCalibration` | Const | 2/5 | `closurecontrol.FeatureCalibration` | removed |
| `ClosureControlFeatureInstantaneous` | Const | 2/4 | `closurecontrol.FeatureInstantaneous` | removed |
| `ClosureControlFeatureManuallyOperable` | Const | 1/4 | `closurecontrol.FeatureManuallyOperable` | removed |
| `ClosureControlFeatureMotionLatching` | Const | 3/6 | `closurecontrol.FeatureMotionLatching` | removed |
| `ClosureControlFeaturePedestrian` | Const | 1/2 | `closurecontrol.FeaturePedestrian` | removed |
| `ClosureControlFeaturePositioning` | Const | 1/9 | `closurecontrol.FeaturePositioning` | removed |
| `ClosureControlFeatureProtection` | Const | 1/2 | `closurecontrol.FeatureProtection` | removed |
| `ClosureControlFeatureSpeed` | Const | 3/3 | `closurecontrol.FeatureSpeed` | removed |
| `ClosureControlFeatureVentilation` | Const | 1/2 | `closurecontrol.FeatureVentilation` | removed |
| `ClosureCurrentPosition` | TypeName | 2/1 | `closurecontrol.CurrentPositionEnum` | removed |
| `ClosureCurrentPositionFullyClosed` | Const | 1/3 | `closurecontrol.CurrentPositionFullyClosed` | removed |
| `ClosureCurrentPositionFullyOpened` | Const | 1/3 | `closurecontrol.CurrentPositionFullyOpened` | removed |
| `ClosureCurrentPositionOpenedAtSignature` | Const | 1/0 | `closurecontrol.CurrentPositionOpenedAtSignature` | removed |
| `ClosureCurrentPositionOpenedForPedestrian` | Const | 1/0 | `closurecontrol.CurrentPositionOpenedForPedestrian` | removed |
| `ClosureCurrentPositionOpenedForVentilation` | Const | 1/2 | `closurecontrol.CurrentPositionOpenedForVentilation` | removed |
| `ClosureCurrentPositionPartiallyOpened` | Const | 0/3 | `closurecontrol.CurrentPositionPartiallyOpened` | removed |
| `ClosureError` | TypeName | 1/1 | `closurecontrol.ClosureErrorEnum` | removed |
| `ClosureErrorBlockedBySensor` | Const | 0/2 | `closurecontrol.ClosureErrorBlockedBySensor` | removed |
| `ClosureErrorInternalInterference` | Const | 0/1 | `closurecontrol.ClosureErrorInternalInterference` | removed |
| `ClosureErrorList` | TypeName | 3/4 | `[]closurecontrol.ClosureErrorEnum` | removed |
| `ClosureErrorListMax` | Const | 2/1 | definition bound of CurrentErrorList (`max 10`) | removed |
| `ClosureErrorMaintenanceRequired` | Const | 0/0 | `closurecontrol.ClosureErrorMaintenanceRequired` | removed |
| `ClosureErrorPhysicallyBlocked` | Const | 0/2 | `closurecontrol.ClosureErrorPhysicallyBlocked` | removed |
| `ClosureErrorTemperatureLimited` | Const | 0/0 | `closurecontrol.ClosureErrorTemperatureLimited` | removed |
| `ClosureMainState` | TypeName | 2/3 | `closurecontrol.MainStateEnum` | removed |
| `ClosureMainStateCalibrating` | Const | 1/3 | `closurecontrol.MainStateCalibrating` | removed |
| `ClosureMainStateDisengaged` | Const | 2/2 | `closurecontrol.MainStateDisengaged` | removed |
| `ClosureMainStateError` | Const | 2/3 | `closurecontrol.MainStateError` | removed |
| `ClosureMainStateMoving` | Const | 1/7 | `closurecontrol.MainStateMoving` | removed |
| `ClosureMainStateProtected` | Const | 0/1 | `closurecontrol.MainStateProtected` | removed |
| `ClosureMainStateSetupRequired` | Const | 1/4 | `closurecontrol.MainStateSetupRequired` | removed |
| `ClosureMainStateStopped` | Const | 2/9 | `closurecontrol.MainStateStopped` | removed |
| `ClosureMainStateWaitingForMotion` | Const | 1/1 | `closurecontrol.MainStateWaitingForMotion` | removed |
| `ClosureOverallCurrentState` | TypeName | 1/3 | `closurecontrol.OverallCurrentStateStruct` | removed |
| `ClosureOverallStateFieldLatch` | Const | 0/1 | OverallCurrentStateStruct field id | removed |
| `ClosureOverallStateFieldPosition` | Const | 0/1 | OverallCurrentStateStruct field id | removed |
| `ClosureOverallStateFieldSecureState` | Const | 0/1 | OverallCurrentStateStruct field id | removed |
| `ClosureOverallStateFieldSpeed` | Const | 0/1 | OverallCurrentStateStruct field id | removed |
| `ClosureOverallTargetState` | TypeName | 1/5 | `closurecontrol.OverallTargetStateStruct` | removed |
| `ClosureTargetPosition` | TypeName | 1/2 | `closurecontrol.TargetPositionEnum` | removed |
| `ClosureTargetPositionMoveToFullyClosed` | Const | 1/2 | `closurecontrol.TargetPositionMoveToFullyClosed` | removed |
| `ClosureTargetPositionMoveToFullyOpen` | Const | 1/5 | `closurecontrol.TargetPositionMoveToFullyOpen` | removed |
| `ClosureTargetPositionMoveToPedestrianPosition` | Const | 1/2 | `closurecontrol.TargetPositionMoveToPedestrianPosition` | removed |
| `ClosureTargetPositionMoveToSignaturePosition` | Const | 1/0 | `closurecontrol.TargetPositionMoveToSignaturePosition` | removed |
| `ClosureTargetPositionMoveToVentilationPosition` | Const | 1/5 | `closurecontrol.TargetPositionMoveToVentilationPosition` | removed |
| `ErrClosureControlMalformed` | Var | 1/1 | — (status from the definition decoder) | removed |

## doorlock.go (15)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `DecodeDoorLockRequest` | Func | 0/0 | definition decoder (with the DoorLock relaxations) | removed |
| `DoorLockAttrActuatorEnabled` | Const | 0/1 | `doorlock.AttrActuatorEnabled` | removed |
| `DoorLockAttrLockState` | Const | 1/1 | `doorlock.AttrLockState` | removed |
| `DoorLockAttrLockType` | Const | 0/2 | `doorlock.AttrLockType` | removed |
| `DoorLockAttrOperatingMode` | Const | 0/2 | `doorlock.AttrOperatingMode` | removed |
| `DoorLockAttrSupportedOperatingModes` | Const | 0/2 | `doorlock.AttrSupportedOperatingModes` | removed |
| `DoorLockClusterID` | Const | 0/2 | `doorlock.ClusterID` | removed |
| `DoorLockCmdLockDoor` | Const | 0/2 | `doorlock.CmdLockDoor` | removed |
| `DoorLockCmdUnboltDoor` | Const | 0/2 | `doorlock.CmdUnboltDoor` | removed |
| `DoorLockCmdUnlockDoor` | Const | 0/2 | `doorlock.CmdUnlockDoor` | removed |
| `DoorLockEventDoorLockAlarm` | Const | 0/1 | `doorlock.EventDoorLockAlarm` | removed |
| `DoorLockEventLockOperation` | Const | 0/1 | `doorlock.EventLockOperation` | removed |
| `DoorLockEventLockOperationError` | Const | 0/1 | `doorlock.EventLockOperationError` | removed |
| `DoorLockRequest` | TypeName | 0/0 | `doorlock.LockDoorRequest` / `UnlockDoorRequest` / `UnboltDoorRequest` | removed |
| `ErrDoorLockMalformed` | Var | 0/0 | — (status from the definition decoder) | removed |

## levelcontrol.go (22)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `DecodeMove` | Func | 1/0 | definition decoder + `requestFallbacks` (O4) | removed |
| `DecodeMoveToLevel` | Func | 1/0 | definition decoder + `requestFallbacks` (O4) | removed |
| `DecodeStep` | Func | 1/0 | definition decoder + `requestFallbacks` (O4) | removed |
| `DecodeStop` | Func | 1/0 | definition decoder + `requestFallbacks` (O4) | removed |
| `ErrLevelControlMalformed` | Var | 0/0 | — (status from the definition decoder) | removed |
| `LevelCtrlCmdMove` | Const | 0/0 | `levelcontrol.CmdMove` | removed |
| `LevelCtrlCmdMoveToClosestFrequency` | Const | 0/0 | `levelcontrol.CmdMoveToClosestFrequency` | removed |
| `LevelCtrlCmdMoveToLevel` | Const | 0/0 | `levelcontrol.CmdMoveToLevel` | removed |
| `LevelCtrlCmdMoveToLevelWithOnOff` | Const | 0/0 | `levelcontrol.CmdMoveToLevelWithOnOff` | removed |
| `LevelCtrlCmdMoveWithOnOff` | Const | 0/0 | `levelcontrol.CmdMoveWithOnOff` | removed |
| `LevelCtrlCmdStep` | Const | 0/0 | `levelcontrol.CmdStep` | removed |
| `LevelCtrlCmdStepWithOnOff` | Const | 0/0 | `levelcontrol.CmdStepWithOnOff` | removed |
| `LevelCtrlCmdStop` | Const | 0/0 | `levelcontrol.CmdStop` | removed |
| `LevelCtrlCmdStopWithOnOff` | Const | 0/0 | `levelcontrol.CmdStopWithOnOff` | removed |
| `LevelMoveModeDown` | Const | 1/0 | `levelcontrol.MoveModeDown` (MoveModeEnum) | removed |
| `LevelMoveModeUp` | Const | 1/0 | `levelcontrol.MoveModeUp` (MoveModeEnum) | removed |
| `LevelStepModeDown` | Const | 1/0 | `levelcontrol.StepModeDown` (StepModeEnum) | removed |
| `LevelStepModeUp` | Const | 1/0 | `levelcontrol.StepModeUp` (StepModeEnum) | removed |
| `MoveRequest` | TypeName | 5/7 | `levelcontrol.MoveRequest` (+ `…WithOnOffRequest`) | removed |
| `MoveToLevelRequest` | TypeName | 6/15 | `levelcontrol.MoveToLevelRequest` (+ `…WithOnOffRequest`) | removed |
| `StepRequest` | TypeName | 5/7 | `levelcontrol.StepRequest` (+ `…WithOnOffRequest`) | removed |
| `StopRequest` | TypeName | 5/6 | `levelcontrol.StopRequest` (+ `…WithOnOffRequest`) | removed |

## onoff.go (11)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `DecodeOffWithEffect` | Func | 0/0 | definition decoder (`onoff.Definition`) | removed |
| `DecodeOnWithTimedOff` | Func | 0/0 | definition decoder (`onoff.Definition`) | removed |
| `ErrOnOffMalformed` | Var | 0/0 | — (status from the definition decoder) | removed |
| `OffWithEffectRequest` | TypeName | 0/0 | `onoff.OffWithEffectRequest` | removed |
| `OnOffCmdOff` | Const | 0/0 | `onoff.CmdOff` | removed |
| `OnOffCmdOffWithEffect` | Const | 0/0 | `onoff.CmdOffWithEffect` | removed |
| `OnOffCmdOn` | Const | 0/0 | `onoff.CmdOn` | removed |
| `OnOffCmdOnWithRecallGlobalScene` | Const | 0/0 | `onoff.CmdOnWithRecallGlobalScene` | removed |
| `OnOffCmdOnWithTimedOff` | Const | 0/0 | `onoff.CmdOnWithTimedOff` | removed |
| `OnOffCmdToggle` | Const | 0/0 | `onoff.CmdToggle` | removed |
| `OnWithTimedOffRequest` | TypeName | 0/0 | `onoff.OnWithTimedOffRequest` | removed |

## operationalstate.go (10)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `ElapsedS` | TypeName | 1/2 | `spec.Nullable[uint32]` | removed |
| `ErrorStateStruct` | TypeName | 1/3 | `operationalstate.ErrorStateStruct` | removed |
| `HasOperationalStateLabel` | Func | 0/0 | — (unused; the label rule moves into cluster/opstate) | removed |
| `OperationCompletionEvent` | TypeName | 1/2 | `operationalstate.OperationCompletionEvent` | removed |
| `OperationalCommandResponse` | TypeName | 2/4 | `operationalstate.OperationalCommandResponse` | removed |
| `OperationalErrorEvent` | TypeName | 1/2 | `operationalstate.OperationalErrorEvent` | removed |
| `OperationalStateList` | TypeName | 1/0 | `[]operationalstate.OperationalStateStruct` | removed |
| `OperationalStateManufacturerMax` | Const | 0/0 | — (unused; the label rule moves into cluster/opstate) | removed |
| `OperationalStateManufacturerMin` | Const | 0/0 | — (unused; the label rule moves into cluster/opstate) | removed |
| `OperationalStateStruct` | TypeName | 2/2 | `operationalstate.OperationalStateStruct` | removed |

## fancontrol.go (4)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `FanStepFieldDirection` | Const | 1/2 | `fancontrol.StepRequest` field (definition field id) | removed |
| `FanStepFieldLowestOff` | Const | 1/1 | `fancontrol.StepRequest` field (definition field id) | removed |
| `FanStepFieldWrap` | Const | 1/1 | `fancontrol.StepRequest` field (definition field id) | removed |
| `FanStepRequest` | TypeName | 2/4 | `fancontrol.StepRequest` | removed |

## events.go (1)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `FieldlessEvent` | TypeName | 2/5 | generated fieldless event payloads (`smokecoalarm.<X>Event`, `pumpconfigurationandcontrol.<X>Event`) | removed |

## genericswitch.go (8)

| Identifier | Kind | Users (non-test/test) | Generated counterpart | Verdict |
| --- | --- | --- | --- | --- |
| `GenericSwitchActionSource` | TypeName | 1/1 | moves to `cluster/switch` (same name) | moved |
| `GenericSwitchMultiPressSource` | TypeName | 1/2 | moves to `cluster/switch` (same name) | moved |
| `GenericSwitchPositionSource` | TypeName | 1/1 | moves to `cluster/switch` (same name) | moved |
| `GenericSwitchSource` | TypeName | 1/3 | moves to `cluster/switch` (same name) | moved |
| `SwitchInitialPressEvent` | TypeName | 0/1 | `switchcluster.InitialPressEvent` (already an alias) | removed |
| `SwitchLongPressEvent` | TypeName | 0/1 | `switchcluster.LongPressEvent` (already an alias) | removed |
| `SwitchLongReleaseEvent` | TypeName | 0/1 | `switchcluster.LongReleaseEvent` (already an alias) | removed |
| `SwitchShortReleaseEvent` | TypeName | 0/1 | `switchcluster.ShortReleaseEvent` (already an alias) | removed |

## Totals

- B4: 17
- stays: 9
- removed: 138
- moved: 4
- all: 168

## Notes on the measurement

- The plan's heuristic (§1.8: "onoff 11/11 ungenutzt, …, closurecontrol 14/47, doorlock 3/15") is replaced by the rows above.
  OnOff: 11 identifiers, 0 users. LevelControl: the four request structs and the four `Level{Move,Step}Mode*`
  constants are the engine's internal vocabulary in `cluster/levelcontrol` (plus `examples/reference-bridge` tests);
  the nine `LevelCtrlCmd*` and `ErrLevelControlMalformed` have no user. DoorLock: only `cluster/lock` tests.
- Outside this module (`notes/review/read-consumers-pr-a2.md` §01): openccu-loom uses 31 distinct `cluster/wire`
  identifiers (85 sites) — ClosureControl ids/enums/`ClosureOverallCurrentState`, DoorLock ids, `MoveToLevelRequest`,
  `StepRequest`, `LevelStepMode*`; the three other consumers none.
- `appcodec.go` (9) is the bridge/client codec glue `client/interaction` uses; it has no generated counterpart and stays.
