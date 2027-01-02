// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

package main

// The host ports of the appliance, closure, energy and pump servers: each
// is the port its server in cluster/<package> runs on, in the generated
// types, and the server package names it by alias — one form. The method
// lines carry their docs as comments.
var devicePorts = map[string]portSet{
	"PumpConfigurationAndControl": {
		ports: []portDecl{{
			name: "StateSource",
			doc: []string{
				"StateSource is the pump: PumpState reports its state (the",
				"limits come from the declaration's Initial, not from here),",
				"SetOperationMode applies a controller's OperationMode write. A",
				"source that also implements ControlModeSetter,",
				"RunningHoursSetter or EnergyConsumedSetter takes those writes",
				"(cluster/pump). A controller's write reaches a setter only when",
				"the written value differs from the one PumpState reads; the held",
				"value reaches no setter. A write that reaches one counts as a",
				"change whether or not PumpState shows it when the setter returns.",
			},
			methods: []string{
				"PumpState(ctx context.Context) State",
				"SetOperationMode(ctx context.Context, mode OperationModeEnum) error",
			},
		}},
		types: []string{
			"// ControlModeSetter is a StateSource that takes a controller's",
			"// ControlMode write; the optional ControlMode attribute needs it.",
			"type ControlModeSetter interface {",
			"\tSetControlMode(ctx context.Context, mode ControlModeEnum) error",
			"}",
			"",
			"// RunningHoursSetter is a StateSource that takes a controller's",
			"// LifetimeRunningHours write (nil for null).",
			"type RunningHoursSetter interface {",
			"\tSetLifetimeRunningHours(ctx context.Context, hours *uint32) error",
			"}",
			"",
			"// EnergyConsumedSetter is a StateSource that takes a controller's",
			"// LifetimeEnergyConsumed write (nil for null).",
			"type EnergyConsumedSetter interface {",
			"\tSetLifetimeEnergyConsumed(ctx context.Context, kWh *uint32) error",
			"}",
		},
	},
	"SmokeCoAlarm": {
		ports: []portDecl{{
			name: "StateSource",
			doc: []string{
				"StateSource is the alarm: SmokeCOState reports its state, read on",
				"every attribute read; the kit's server derives ExpressedState from",
				"it by the priority order — Inoperative is for a host whose sensor",
				"is out of order — and emits the events of each",
				"change when the source, a contract.ChangeNotifier, reports one. A",
				"source that also implements SelfTester takes SelfTestRequest, one",
				"that implements SensitivitySetter the SmokeSensitivityLevel write",
				"(cluster/alarm).",
			},
			methods: []string{"SmokeCOState(ctx context.Context) State"},
		}},
		types: []string{
			"// SelfTester is a StateSource that runs the self-test: SelfTest starts",
			"// it and returns; the source then reports TestInProgress until it ends.",
			"type SelfTester interface {",
			"\tSelfTest(ctx context.Context) error",
			"}",
			"",
			"// SensitivitySetter is a StateSource that takes a controller's",
			"// SmokeSensitivityLevel write — only when the written level differs",
			"// from the one SmokeCOState reads; the held level reaches no setter.",
			"// A write that reaches it counts as a change whether or not",
			"// SmokeCOState shows it when the setter returns.",
			"type SensitivitySetter interface {",
			"\tSetSmokeSensitivityLevel(ctx context.Context, level SensitivityEnum) error",
			"}",
		},
	},
	"ThermostatUserInterfaceConfiguration": {ports: []portDecl{{
		name: "SettingStore",
		doc: []string{
			"SettingStore persists KeypadLockout under the device's StableKey;",
			"the node's store (node.Node.Store) is one. Without one it stays in",
			"memory (cluster/thermo SettingStore).",
		},
		methods: []string{
			"GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)",
			"SetSetting(ctx context.Context, key store.SettingKey, value string) error",
		},
	}}, imports: []string{"thingfabric.dev/go-fabric/store"}},
	"BooleanStateConfiguration": {ports: []portDecl{{
		name: "Delegate",
		doc: []string{
			"Delegate is told what a controller changed — CurrentSensitivityLevel",
			"(quality N, the host persists it), and what EnableDisableAlarm and",
			"SuppressAlarm did; an error answers its status, FAILURE without one",
			"(cluster/boolcfg Delegate).",
		},
		methods: []string{
			"CurrentSensitivityLevelChanged(ctx context.Context, level uint8) error",
			"AlarmsEnabledChanged(ctx context.Context, enabled AlarmModeBitmap) error",
			"AlarmsActiveChanged(ctx context.Context, active AlarmModeBitmap) error",
			"AlarmsSuppressedChanged(ctx context.Context, suppressed AlarmModeBitmap) error",
		},
	}}},
	"ColorControl": {
		ports: []portDecl{{
			name: "ColorTemperatureWriter",
			doc: []string{
				"ColorTemperatureWriter drives the device's colour temperature",
				"(mireds) whenever the kit's ColorControl server changes it; an",
				"error refuses the change (cluster/light ColorTemperatureWriter).",
			},
			methods: []string{"SetColorTemperatureMireds(ctx context.Context, mireds uint16) error"},
		}, {
			name: "ColorWriter",
			doc: []string{
				"ColorWriter drives the device with the whole colour whenever the",
				"kit's ColorControl server changes it (not on a colour mode",
				"switch); an error refuses the change (cluster/light ColorWriter).",
				"The call may set the server. Setting the colour it was given confirms",
				"the change and counts only when the call succeeds; another colour",
				"stands.",
			},
			methods: []string{"SetColor(ctx context.Context, c Color) error"},
		}},
		types: []string{
			"// Color is a colour in the attributes' Matter units: Mode says which",
			"// fields describe it — X / Y (CurrentX, CurrentY), Hue / Saturation",
			"// (CurrentHue, CurrentSaturation), EnhancedHue / Saturation, or",
			"// ColorTemperatureMireds; the others keep the last value of their mode.",
			"type Color struct {",
			"\tMode                   EnhancedColorModeEnum",
			"\tX, Y                   uint16",
			"\tHue                    uint8",
			"\tEnhancedHue            uint16",
			"\tSaturation             uint8",
			"\tColorTemperatureMireds uint16",
			"}",
		},
	},
	"CommodityTariff": {ports: []portDecl{{
		name: "TimeSource",
		doc: []string{
			"TimeSource is the time the kit's CommodityTariff server reads the",
			"current day and day entry from, in place of the node's clock — a",
			"host that runs the tariff on its own time, as chip's",
			"energy-gateway app runs it on its TestTimeManager. A TimeSource",
			"that is also a contract.ChangeNotifier makes the server derive",
			"the current attributes again whenever it notifies: a clock that",
			"jumped (cluster/energy).",
		},
		methods: []string{"Now() time.Time"},
	}}, imports: []string{"time"}},
	"ValveConfigurationAndControl": {ports: []portDecl{{
		name: "StateSource",
		doc: []string{
			"StateSource is the valve: the readers report its state, known",
			"false for null (quality X), and the command methods drive it",
			"after the kit's checks (cluster/valve).",
			"",
			"Its optional interfaces [LevelSource] and [DefaultOpenLevelSource]",
			"unlock the Level (LVL) feature and its optional DefaultOpenLevel",
			"attribute. The kit's server",
			"(cluster/valve) refuses a declared selection whose interface the",
			"StateSource lacks, naming it; it resolves an Open's level — the",
			"command's TargetLevel, else DefaultOpenLevel, else 100 — and hands it to",
			"[StateSource.Open] in the request's TargetLevel (connectedhomeip",
			"ValveConfigurationAndControlCluster.cpp HandleOpenCommand :312-341 at",
			"043d5633; the delegate's HandleOpenValve(level),",
			"valve-configuration-and-control-delegate.h:40).",
		},
		methods: []string{
			"// CurrentState reports the valve's observed state.",
			"CurrentState(ctx context.Context) (state ValveStateEnum, known bool)",
			"// TargetState reports the state the valve is moving towards.",
			"TargetState(ctx context.Context) (state ValveStateEnum, known bool)",
			"// OpenDuration reports the duration of the current opening, in seconds.",
			"OpenDuration(ctx context.Context) (seconds uint32, known bool)",
			"// RemainingDuration reports the time left before the valve closes.",
			"RemainingDuration(ctx context.Context) (seconds uint32, known bool)",
			"// DefaultOpenDuration reports the configured default open duration.",
			"DefaultOpenDuration(ctx context.Context) (seconds uint32, known bool)",
			"// SetDefaultOpenDuration persists a new default; nil for a null",
			"// write, which clears it.",
			"SetDefaultOpenDuration(ctx context.Context, seconds *uint32) error",
			"// Open drives the valve open: an absent OpenDuration means",
			"// DefaultOpenDuration, a null one stays open until closed.",
			"Open(ctx context.Context, req OpenRequest) error",
			"// Close drives the valve closed.",
			"Close(ctx context.Context) error",
		},
	}, {
		name:     "LevelSource",
		optional: true,
		doc: []string{
			"LevelSource is an optional interface of a [StateSource] for Level",
			"(LVL): the readers report the valve's level in percent, known false",
			"for null (quality X). A valve reports CurrentLevel as it moves and",
			"TargetLevel while a level is outstanding — the level an Open resolved,",
			"0 after a Close (chip ValveConfigurationAndControlCluster.cpp:253-257)",
			"— and null once it is reached.",
		},
		methods: []string{
			"// CurrentLevel reports the valve's observed level.",
			"CurrentLevel(ctx context.Context) (percent uint8, known bool)",
			"// TargetLevel reports the level the valve is moving towards.",
			"TargetLevel(ctx context.Context) (percent uint8, known bool)",
		},
	}, {
		name:     "DefaultOpenLevelSource",
		optional: true,
		doc: []string{
			"DefaultOpenLevelSource is an optional interface of a [StateSource] for",
			"the DefaultOpenLevel attribute (conformance \"[LVL]\", access \"RW VO\",",
			"quality N): the level an Open without TargetLevel opens to, 1 to 100,",
			"persisted by the host. The server checks a write against the range",
			"and LevelStep before SetDefaultOpenLevel (chip",
			"ValveConfigurationAndControlCluster.cpp:175-193).",
		},
		methods: []string{
			"// DefaultOpenLevel reports the configured default open level.",
			"DefaultOpenLevel(ctx context.Context) (percent uint8)",
			"// SetDefaultOpenLevel persists a new default open level.",
			"SetDefaultOpenLevel(ctx context.Context, percent uint8) error",
		},
	}}},
	"ModeSelect": {ports: []portDecl{{
		name: "ModeSource",
		doc: []string{
			"ModeSource is the device's mode selection: the description,",
			"namespace and modes it offers, the mode it is in, and",
			"ChangeToMode for a mode the kit's server checked against",
			"SupportedModes (cluster/modeselect).",
		},
		methods: []string{
			"// ModeDescription is what this instance selects between.",
			"ModeDescription(ctx context.Context) string",
			"// ModeNamespace is the StandardNamespace; present false is null.",
			"ModeNamespace(ctx context.Context) (namespace uint8, present bool)",
			"// SupportedModes are the selectable modes, each Mode distinct.",
			"SupportedModes(ctx context.Context) []ModeOptionStruct",
			"// CurrentMode is the mode the device is in.",
			"CurrentMode(ctx context.Context) uint8",
			"// ChangeToMode applies a checked mode.",
			"ChangeToMode(ctx context.Context, newMode uint8) error",
		},
	}}},
	"ServiceArea": {ports: []portDecl{{
		name: "Selector",
		doc: []string{
			"Selector decides a SelectAreas request whose areas are all",
			"supported (areas without duplicates): a non-Success status is",
			"answered as is and changes nothing, an error answers its status,",
			"FAILURE without one (cluster/servicearea). What the device sets on",
			"the server with ctx is a part of the command.",
		},
		methods: []string{"SelectAreas(ctx context.Context, areas []uint32) (SelectAreasStatus, string, error)"},
	}, {
		name: "Skipper",
		doc: []string{
			"Skipper carries out SkipArea for a selected area and updates",
			"Progress itself, with ctx, which makes the change the command's;",
			"without one SkipArea is not accepted (cluster/servicearea).",
		},
		methods: []string{"SkipArea(ctx context.Context, area uint32) (SkipAreaStatus, string, error)"},
	}}},
	"ClosureControl": {ports: []portDecl{{
		name: "Mover",
		doc: []string{
			"Mover drives the closure after the kit's checks: MoveTo to a",
			"target position, Stop halts motion; an error answers its status,",
			"FAILURE without one, and leaves the target state (cluster/closure).",
			"",
			"Its optional interfaces [Latcher], [SpeedMover] and [Calibrator]",
			"unlock the features whose commands and fields need more than a",
			"position: MotionLatching (LT),",
			"Speed (SP) and Calibration (CL). Instantaneous (IS) needs none — it",
			"withdraws Stop, MovementCompleted and CountdownTime, a fact of the",
			"declaration's Features. The kit's server (cluster/closure) refuses a",
			"declared feature whose interface the Mover lacks, naming it.",
			"Those interfaces are the kit server's capability ports",
			"(connectedhomeip ClosureControlClusterDelegate.h HandleMoveToCommand's",
			"latch and speed, HandleCalibrateCommand, at 043d5633).",
		},
		methods: []string{
			"MoveTo(ctx context.Context, position TargetPositionEnum) error",
			"Stop(ctx context.Context) error",
		},
	}, {
		name:     "StopObserver",
		optional: true,
		doc: []string{
			"StopObserver is an optional interface of a [Mover]: the kit's server",
			"calls StopIgnored for a Stop it answers without motion — the",
			"closure is not Moving, WaitingForMotion or Calibrating, so the",
			"command changes nothing (cluster §5.4.8.1). A bridged device whose",
			"reported state lags its drive can halt it anyway; an error answers",
			"its status, FAILURE without one, as a Mover.Stop error does.",
			"matter.js has no counterpart:",
			"its ClosureControlServer has no Stop logic. Without one the idle",
			"Stop is a SUCCESS no-op (cluster/closure).",
		},
		methods: []string{"StopIgnored(ctx context.Context) error"},
	}, {
		name:     "Latcher",
		optional: true,
		doc: []string{
			"Latcher is an optional interface of a [Mover] for MotionLatching (LT):",
			"LatchControlModes reports which of latching and unlatching a",
			"controller may request (the fixed attribute, read once when the server",
			"is built), Latch drives the latch after the server's checks — true",
			"latches, false unlatches. In a MoveTo that also moves, the server",
			"unlatches before the motion and latches after it is accepted, as",
			"connectedhomeip's closure-app orders a panel's actions. An error",
			"answers its status, FAILURE without one, and leaves the target",
			"state.",
		},
		methods: []string{
			"LatchControlModes() LatchControlModesBitmap",
			"Latch(ctx context.Context, latch bool) error",
		},
	}, {
		name:     "SpeedMover",
		optional: true,
		doc: []string{
			"SpeedMover is an optional interface of a [Mover] for Speed (SP):",
			"SetSpeed applies the speed of a MoveTo after the server's checks,",
			"before the motion it accompanies. An error answers its status,",
			"FAILURE without one, and leaves the target state.",
		},
		methods: []string{"SetSpeed(ctx context.Context, speed ThreeLevelAutoEnum) error"},
	}, {
		name:     "Calibrator",
		optional: true,
		doc: []string{
			"Calibrator is an optional interface of a [Mover] for Calibration (CL):",
			"Calibrate starts the calibration after the server's checks; on success",
			"the server sets MainState Calibrating unless the drive reported a",
			"MainState meanwhile (that report stands), and the drive reports",
			"Stopped when it is done. An error answers its status, FAILURE",
			"without one, and leaves MainState.",
		},
		methods: []string{"Calibrate(ctx context.Context) error"},
	}}},
	"ClosureDimension": {ports: []portDecl{{
		name: "DimensionHandler",
		doc: []string{
			"DimensionHandler carries out SetTarget and Step after the kit's",
			"checks and before TargetState changes; an error answers its status,",
			"FAILURE without one (cluster/closure).",
		},
		methods: []string{
			"// SetTarget takes Position after the LimitRange clamp and the",
			"// Resolution rounding (which may exceed 10000 when Resolution does",
			"// not divide it), Latch and Speed as sent.",
			"SetTarget(ctx context.Context, position *uint16, latch *bool, speed *ThreeLevelAutoEnum) error",
			"// Step takes the request's fields as sent.",
			"Step(ctx context.Context, direction StepDirectionEnum, numberOfSteps uint16, speed *ThreeLevelAutoEnum) error",
		},
	}}},
	"TemperatureControl": {ports: []portDecl{{
		name: "TemperatureSetter",
		doc: []string{
			"TemperatureSetter applies a SetTemperature the kit's server",
			"checked: target (TN, 0.01 °C) or level (TL, an index into",
			"SupportedTemperatureLevels). Nil error stores it; an error",
			"wrapping thermo.ErrTemperatureRefused answers INVALID_IN_STATE,",
			"any other its status, FAILURE without one (cluster/thermo).",
		},
		methods: []string{"SetTemperature(ctx context.Context, target *int16, level *uint8) error"},
	}}},
	"MicrowaveOvenControl": {chip: "2026 Project CHIP Authors", ports: []portDecl{{
		name: "Oven",
		doc: []string{
			"Oven is the oven behind the kit's MicrowaveOvenControl server:",
			"the first four answer from the endpoint's OperationalState and",
			"MicrowaveOvenMode, the last two carry out a command; an error",
			"wrapping an IM status answers it, any other FAILURE",
			"(cluster/appliance). Its methods are those of connectedhomeip's",
			"src/app/clusters/microwave-oven-control-server/IntegrationDelegate.h",
			"and src/app/clusters/microwave-oven-control-server/AppDelegate.h.",
		},
		methods: []string{
			"// OperationalState is the endpoint's current OperationalState.",
			"OperationalState(ctx context.Context) uint8",
			"// NormalMode is the MicrowaveOvenMode mode tagged Normal.",
			"NormalMode(ctx context.Context) (uint8, bool)",
			"// SupportedMode reports whether mode is a MicrowaveOvenMode mode.",
			"SupportedMode(ctx context.Context, mode uint8) bool",
			"// StartSupported reports whether OperationalState accepts Start.",
			"StartSupported(ctx context.Context) bool",
			"// SetCookingParameters applies checked parameters: exactly one",
			"// of power (PWRNUM) and wattIndex (WATTS) is set.",
			"SetCookingParameters(ctx context.Context, mode uint8, cookTime uint32, start bool, power, wattIndex *uint8) error",
			"// ModifyCookTime applies AddMoreTime's new CookTime.",
			"ModifyCookTime(ctx context.Context, cookTime uint32) error",
		},
	}}},
	"WaterHeaterManagement": {ports: []portDecl{{
		name: "Booster",
		doc: []string{
			"Booster starts and cancels a boost the kit's server admitted;",
			"the device ends it through the server (cluster/energy).",
		},
		methods: []string{
			"Boost(ctx context.Context, info WaterHeaterBoostInfoStruct) error",
			"CancelBoost(ctx context.Context) error",
		},
	}}},
	"DeviceEnergyManagement": {chip: "2024 Project CHIP Authors", ports: []portDecl{{
		name: "DemManager",
		doc: []string{
			"DemManager is the device's energy management behind the kit's",
			"server: the hooks run after the server's checks; an error",
			"answers its status, FAILURE without one, and changes nothing",
			"(cluster/energy). A command and SetOptOutState sent with a hook's",
			"context are refused (energy.ErrInCommand): they would wait for",
			"the hook. The methods are those of connectedhomeip's",
			"DEMManufacturerDelegate.h.",
		},
		methods: []string{
			"// ApproxEnergyDuringSession is PowerAdjustEnd's EnergyUse, in mWh.",
			"ApproxEnergyDuringSession(ctx context.Context) int64",
			"PowerAdjust(ctx context.Context, powerMw int64, durationS uint32, cause AdjustmentCauseEnum) error",
			"PowerAdjustCompleted(ctx context.Context) error",
			"CancelPowerAdjust(ctx context.Context, cause CauseEnum) error",
			"StartTimeAdjust(ctx context.Context, requestedStartTime uint32, cause AdjustmentCauseEnum) error",
			"Pause(ctx context.Context, durationS uint32, cause AdjustmentCauseEnum) error",
			"PauseCompleted(ctx context.Context) error",
			"CancelPause(ctx context.Context, cause CauseEnum) error",
			"CancelRequest(ctx context.Context) error",
			"ModifyForecast(ctx context.Context, forecastID uint32, adjustments []SlotAdjustmentStruct, cause AdjustmentCauseEnum) error",
			"RequestConstraintBasedForecast(ctx context.Context, constraints []ConstraintsStruct, cause AdjustmentCauseEnum) error",
		},
	}}, types: []string{
		"// DemPowerRangeManager is what a [DemManager] implements beside its own",
		"// methods to serve PowerRangeAdjustment (PRA, Matter 1.7): the kit's",
		"// server refuses the feature on a manager without them. The hooks run",
		"// after the server's checks and under the contexts of DemManager's; an",
		"// error of the first or the last answers its status, FAILURE without",
		"// one, and changes nothing. ApproxEnergyDuringSession is",
		"// PowerRangeAdjustEnd's EnergyUse as well.",
		"type DemPowerRangeManager interface {",
		"\t// PowerRangeAdjust keeps the device's power within the bounds given for",
		"\t// durationS seconds, a nil one leaving its side open; at least one is",
		"\t// set. During an adjustment it replaces the one before.",
		"\tPowerRangeAdjust(ctx context.Context, minPowerMw, maxPowerMw *int64, durationS uint32, cause AdjustmentCauseEnum) error",
		"\t// PowerRangeAdjustCompleted tells that the duration is over.",
		"\tPowerRangeAdjustCompleted(ctx context.Context) error",
		"\t// CancelPowerRangeAdjust ends the adjustment before that. The user's",
		"\t// opt-out (CauseUserOptOut) ends it whatever the answer.",
		"\tCancelPowerRangeAdjust(ctx context.Context, cause CauseEnum) error",
		"}",
		"",
		"// DemInterruptedEnergy is what a [DemManager] may implement beside its own",
		"// methods: the energy of a power adjustment, or a power range adjustment,",
		"// that the end of the process interrupted. PowerAdjustEnd and",
		"// PowerRangeAdjustEnd have to name it. ApproxEnergyDuringSession cannot",
		"// say that it is not known, so without this port, or an answer, the kit's",
		"// server ends such an adjustment without the event.",
		"type DemInterruptedEnergy interface {",
		"\t// InterruptedSessionEnergy is the energy since the adjustment began, in mWh;",
		"\t// false when the host does not know it. It is asked after the cancel hook.",
		"\tInterruptedSessionEnergy(ctx context.Context) (energyMwh int64, known bool)",
		"}",
	}},
}

// operationalCommands is the port of the three OperationalState
// derivations: the one engine in cluster/opstate serves them, each with its
// own generated ErrorStateStruct.
var operationalCommands = portSet{ports: []portDecl{{
	name: "CommandHandler",
	doc: []string{
		"CommandHandler performs a command the kit's server accepted and",
		"checked against the state (cluster/opstate), one method per",
		"command the cluster defines: it moves OperationalState through the",
		"device's typed Set and returns the ErrorStateStruct the response",
		"reports, the zero value for NoError; an error answers its status,",
		"FAILURE without one. A command the declaration does not accept",
		"(Declare.Commands) is never called.",
	},
	commands: &commandMethods{sig: "(ctx context.Context) (ErrorStateStruct, error)"},
}}}

// alarmDelegate is the port of the three AlarmBase derivations: the one
// engine in cluster/alarmbase asks it before a command changes Mask or
// State.
var alarmDelegate = portSet{ports: []portDecl{{
	name: "Delegate",
	doc: []string{
		"Delegate is asked before a command changes Mask (ModifyEnabledAlarms)",
		"or State (Reset); an error refuses the command and answers its",
		"status, FAILURE without one.",
		"Without one every command is accepted (cluster/alarmbase).",
	},
	methods: []string{
		"ModifyEnabledAlarms(ctx context.Context, mask AlarmBitmap) error",
		"ResetAlarms(ctx context.Context, alarms AlarmBitmap) error",
	},
}}}

// resourceMonitoring is the port of the two ResourceMonitoring
// derivations (cluster/filter).
var resourceMonitoring = portSet{ports: []portDecl{{
	name: "Resetter",
	doc: []string{
		"Resetter resets the device's resource tracking for ResetCondition; on",
		"success the kit's server resets Condition and ChangeIndication. The",
		"ResetCondition command needs it (cluster/filter).",
	},
	methods: []string{"ResetCondition(ctx context.Context) error"},
}, {
	name: "LastChangedTimeWriter",
	doc: []string{
		"LastChangedTimeWriter is told a controller's LastChangedTime write",
		"(nil for null), so the host can persist it; an error refuses the",
		"write (cluster/filter).",
	},
	methods: []string{"WriteLastChangedTime(ctx context.Context, t *uint32) error"},
}}}

func init() {
	addPorts(devicePorts, "DishwasherAlarm", alarmDelegate)
	addPorts(devicePorts, "RefrigeratorAlarm", alarmDelegate)
	addPorts(devicePorts, "TemperatureAlarm", alarmDelegate)
	addPorts(devicePorts, "HepaFilterMonitoring", resourceMonitoring)
	addPorts(devicePorts, "ActivatedCarbonFilterMonitoring", resourceMonitoring)
	addPorts(devicePorts, "OperationalState", operationalCommands)
	addPorts(devicePorts, "RvcOperationalState", operationalCommands)
	addPorts(devicePorts, "OvenCavityOperationalState", operationalCommands)
	mergePorts(ports, devicePorts, "ports_device.go")
}
