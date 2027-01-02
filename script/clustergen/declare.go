// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The declaration: server_gen.go ends with Declare, the one form in which a
// host states a cluster of a device — its initial state, its feature
// selection, the controller-write veto, the typed command handlers, and the
// host ports the kit's own server for the cluster runs on. device.New<Type>
// and device.FromSpec take it as a device.Declaration; the kit reads it
// through ClusterDeclaration (cluster/specserver/declaration.go).
//
// The elements a declaration serves follow matter.js's rule: an optional
// attribute with a value is supported, an optional command with an
// implementation is. Mirrors matter.js
// packages/node/src/behavior/cluster/ValidatedElements.ts:251-252 and
// :270-278 (attributes), :301-318 (commands).

// transitionClusters are the clusters whose servers run their commands
// over time when the declaration asks, with the doc of the Declare field:
// LevelControl and ColorControl as transitions (ADR 0014), WindowCovering
// as a travelling movement.
var transitionClusters = map[string][]string{
	"LevelControl": transitionDoc,
	"ColorControl": transitionDoc,
	"WindowCovering": {
		"Transitions makes a movement travel: the kit's server moves the",
		"axis in six steps, OperationalStatus Opening or Closing until it",
		"arrives — matter.js's CHIP test node (TestWindowCoveringServer.ts,",
		"six 950 ms steps); false moves at once. A Mover moves the device",
		"instead, and excludes it.",
	},
}

// transitionDoc is the Transitions field's doc of LevelControl and
// ColorControl.
var transitionDoc = []string{
	"Transitions runs the commands as transitions over their",
	"TransitionTime (ADR 0014); false applies the target at once.",
}

// portDecl is one host port a declaration carries: an interface declared
// in the cluster's package, in the generated request and state types, and
// the Declare field of that type.
type portDecl struct {
	name    string   // the interface and the Declare field
	doc     []string // the interface's doc (the field's names it)
	methods []string // the interface's method lines
	// field is the Declare field when it is not named as the interface;
	// fieldDoc, when set, replaces the field's standard doc line.
	field    string
	fieldDoc []string
	// optional marks an optional interface of another port, found on it by
	// type assertion: it gets no Declare field.
	optional bool
	// commands, when set, adds one method per command after methods: a port
	// that performs commands takes each as its own method, never a command
	// id to dispatch on.
	commands *commandMethods
}

// commandMethods states a port's methods of one per command: each is
// named as the command, its signature sig follows the name.
type commandMethods struct {
	sig string // "(ctx context.Context) error"
	// names are the commands, each checked against the snapshot; empty
	// is every request command of the cluster whose conformance is not
	// "X", the snapshot's set.
	names []string
}

// commandMethodLines are the method lines of cm for cluster c: a doc line
// and the method of each command. A named command the snapshot does not
// give c as a request, or gives it conformance "X", fails the generation.
func commandMethodLines(c *cluster, cm *commandMethods) []string {
	allowed := func(e *element) bool {
		return e.Effective.Direction == "request" && (e.Effective.Conformance == nil || e.Effective.Conformance.Text != "X")
	}
	var names []string
	if len(cm.names) == 0 {
		for _, e := range c.Commands {
			if allowed(e) {
				names = append(names, e.Name)
			}
		}
	}
	for _, n := range cm.names {
		i := slices.IndexFunc(c.Commands, func(e *element) bool { return e.Name == n })
		if i < 0 || !allowed(c.Commands[i]) {
			panic(renderError{fmt.Errorf("port method %s: no request command %s of conformance other than X", n, n)})
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		panic(renderError{fmt.Errorf("a per-command port of %s with no command", c.Name)})
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, fmt.Sprintf("// %s performs the %s command.", exportName(n), n), exportName(n)+cm.sig)
	}
	return out
}

// fieldName is the Declare field that carries the port.
func (p portDecl) fieldName() string {
	if p.field != "" {
		return p.field
	}
	return p.name
}

// portSet is a cluster's host ports, with the types they need beyond the
// generated ones.
type portSet struct {
	// chip is the copyright notice of the connectedhomeip file the method
	// sets are from, "" for sets of the module's own; a port's doc names it.
	chip  string
	ports []portDecl
	types []string
	// imports are the packages the ports name beyond the generated ones
	// (a store's record type).
	imports []string
	// options are the settings of the kit's server a declaration carries
	// beside its ports, a Declare field each after the ports'.
	options []kitOption
}

// kitOption is one setting of the kit's server a declaration carries: a
// plain Declare field the device layer passes into the server's
// configuration, its zero value the server's default.
type kitOption struct {
	name string   // the Declare field
	typ  string   // its Go type
	doc  []string // its doc
}

// modeChanger is the port of every ModeBase derivation that accepts
// ChangeToMode.
var modeChanger = portSet{ports: []portDecl{{
	name: "ModeChanger",
	doc: []string{
		"ModeChanger moves the device to a supported mode other than the",
		"current one: ModeChangeStatusSuccess makes newMode the CurrentMode,",
		"any other ModeChangeStatus — the cluster's or a manufacturer's",
		"code — is the response's with text for the user; an",
		"error answers its status, FAILURE without one. The kit's ModeBase",
		"server runs on it",
		"(cluster/modebase).",
	},
	methods: []string{"ChangeToMode(ctx context.Context, newMode uint8) (status ModeChangeStatus, text string, err error)"},
}}}

// ports are the host ports of the clusters whose kit server needs one to
// run; a declaration that carries the port makes that server the
// device's default. Hand- written: what a port is, is the server's
// decision, not the schema's.
var ports = map[string]portSet{
	"OnOff": {ports: []portDecl{{
		name: "Sink",
		doc: []string{
			"Sink switches the device: the kit's OnOff server calls it before it",
			"stores a change of OnOff a command makes, and an error leaves the",
			"state and answers its status, FAILURE without one (cluster/onoff",
			"Sink).",
		},
		methods: []string{"SetOnOff(ctx context.Context, on bool) error"},
	}}},
	"LevelControl": {ports: []portDecl{{
		name: "LevelSource",
		doc: []string{
			"LevelSource is the device's level: the kit's LevelControl server",
			"reads it and hands it the eight commands, after its own checks",
			"(cluster/levelcontrol). A device that holds no level of its own",
			"needs none: the kit's server holds it. A controller's Options or",
			"OnLevel write reaches SetOptions or SetOnLevel only when the",
			"written value differs from the one Options or OnLevel reads; the",
			"held value reaches no setter. A write that reaches one counts as a",
			"change whether or not the getter shows it when the setter returns.",
		},
		methods: []string{
			"CurrentLevel(ctx context.Context) (level uint8, known bool)",
			"Options(ctx context.Context) OptionsBitmap",
			"OnLevel(ctx context.Context) (level uint8, known bool)",
			"SetOptions(ctx context.Context, options OptionsBitmap) error",
			"SetOnLevel(ctx context.Context, level *uint8) error",
			"MoveToLevel(ctx context.Context, req MoveToLevelRequest) error",
			"Move(ctx context.Context, req MoveRequest) error",
			"Step(ctx context.Context, req StepRequest) error",
			"Stop(ctx context.Context, req StopRequest) error",
			"MoveToLevelWithOnOff(ctx context.Context, req MoveToLevelWithOnOffRequest) error",
			"MoveWithOnOff(ctx context.Context, req MoveWithOnOffRequest) error",
			"StepWithOnOff(ctx context.Context, req StepWithOnOffRequest) error",
			"StopWithOnOff(ctx context.Context, req StopWithOnOffRequest) error",
		},
	}, {
		name: "LevelWriter",
		doc: []string{
			"LevelWriter drives the device's level whenever a command, a step of",
			"a transition or a scene changes it in the kit's LevelControl server,",
			"which holds the level itself (cluster/levelcontrol",
			"HeldConfig.LevelWriter). An error refuses the change and answers its",
			"status, FAILURE without one; CurrentLevel and a colour temperature",
			"that follows it stay as they were. A device that owns its level is a",
			"[LevelSource] or a [NativeRamp] instead, and a LevelWriter beside one",
			"of them is refused.",
			"",
			"It is called for a level other than the held one, before the level is",
			"stored, and not for what the host sets, for a restored level, for",
			"StartUpCurrentLevel, nor for the OnLevel that follows an On. With",
			"Transitions it is called for every step: a command that takes time is",
			"answered before its first step, and a refused step ends the",
			"transition at the level reached, with OnOff as it is.",
			"",
			"A \"with On/Off\" command switches through the OnOff cluster's Sink.",
			"On a light that is off, the Sink is asked for the On first. When a",
			"level applied at once is then refused, the Sink is asked to switch",
			"off again and OnOff stays false; a Sink that refuses this leaves the",
			"light on, and OnOff says so. Until the level is accepted OnOff reads",
			"false. A command that ends at the minimum level switches the light",
			"off: the Sink decides on that level, LevelWriter is not called for",
			"it, also on a light that is off, and a refused Off leaves the level as",
			"it was. A Sink that confirms the On by setting OnOff makes it visible",
			"before the level is accepted.",
			"",
			"A refused command leaves a transition that was running as it is. A",
			"refused colour temperature that follows the level does not take the",
			"level back.",
			"",
			"The call may set the servers of its endpoint and read them, but sends",
			"them no command. Setting the level it was given confirms the change",
			"and counts only when the call succeeds; another level stands.",
		},
		methods: []string{"SetCurrentLevel(ctx context.Context, level uint8) error"},
	}, {
		name:  "NativeRamp",
		field: "Ramp",
		fieldDoc: []string{
			"Ramp is a device that ramps its level by itself ([NativeRamp]):",
			"the kit's server runs on cluster/levelcontrol's NativeSource over",
			"it, coupled under the OO feature to the endpoint's OnOff server, so",
			"the host implements no On/Off port; Options and OnLevel start from",
			"Initial. The device ramps by itself, so Ramp is refused beside",
			"LevelSource, LevelWriter and Transitions.",
		},
		doc: []string{
			"NativeRamp is a device that ramps its level by itself — a dimmer",
			"with a ramp time, a player with a volume. It is all a host",
			"implements to take the hand-off path: the kit builds",
			"cluster/levelcontrol NewNativeSource on it, which keeps the Options",
			"and OnLevel attributes, applies the ExecuteIfOff gate, turns each of",
			"the eight commands into one target level and one duration, and",
			"couples the endpoint's On/Off state for the \"with On/Off\" commands,",
			"as matter.js LevelControlServer does on its own transitions. The",
			"optional interfaces [NativeMover], [NativeSwitcher] and",
			"[NativePersister] are found on it by type assertion. Under the OO",
			"feature the kit couples to the endpoint's OnOff server itself, so",
			"the host implements no On/Off port for it. A device declares a",
			"NativeRamp or a [LevelSource], not both, and a NativeRamp without",
			"Transitions.",
		},
		methods: []string{
			"// Level reports the device's current level; known=false is a level",
			"// the device has not reported, which reads as null. A level below the",
			"// server's MinLevel (a dimmer whose 0 means off) is reported as it is:",
			"// the source counts it as at the minimum for an owed switch-off, so a",
			"// host need not crop it.",
			"Level(ctx context.Context) (level uint8, known bool)",
			"// Ramp drives the device to level over d; d == 0 is at once. withOnOff",
			"// true makes the device's power this call's as well, and nothing else",
			"// switches it: the device is on afterwards when level lies above the",
			"// server's MinLevel (1 with Lighting, else 0), and off once a ramp to",
			"// MinLevel has arrived. A device with a power switch of its own turns",
			"// it here; the OnOff cluster's Sink is not called. Stop, or a later Ramp",
			"// that replaces a ramp to MinLevel, takes its switch-off with it: the",
			"// device stays on. The OnOff attribute and what goes with it follow by",
			"// themselves, and an error leaves them as they are.",
			"//",
			"// withOnOff false never switches the device: a command without On/Off,",
			"// an endpoint without an OnOff cluster, or an On/Off port of the host's",
			"// own (cluster/levelcontrol NewNativeSource), whose SetOnOff the source",
			"// calls, on before the ramp and off once it has arrived.",
			"//",
			"// A call that switches the device on runs inside the OnOff cluster's",
			"// command, as the Sink's does. It may set that server's attributes; a",
			"// command it sends the server is refused (cluster/onoff ErrInCommand),",
			"// and under another context than the call's never returns.",
			"Ramp(ctx context.Context, level uint8, d time.Duration, withOnOff bool) error",
			"// Stop halts a running ramp where it is.",
			"Stop(ctx context.Context) error",
		},
	}, {
		name:     "NativeMover",
		optional: true,
		doc: []string{
			"NativeMover is an optional interface of a [NativeRamp]: a device that",
			"implements it replaces the source's Move logic, as an implementation",
			"overrides matter.js's \"default implementation of the Move commands\",",
			"moveLogic (LevelControlServer.ts:446-471). Move and MoveWithOnOff call",
			"MoveLevel after the ExecuteIfOff gate (which matter.js applies in move",
			"before moveLogic, :416-427) instead of ramping to the bound; the On/Off",
			"coupling of MoveWithOnOff is then the host's, as an override of",
			"moveLogic skips transition and its couple (:611-645). A device for",
			"which a jump to the bound is no reading of a continuous move — a",
			"speaker's volume — returns nil and keeps its level. Stop and",
			"StopWithOnOff are unaffected. The request is the generated",
			"[MoveRequest], the form a host's [LevelSource] takes too.",
		},
		methods: []string{"MoveLevel(ctx context.Context, req MoveRequest, withOnOff bool) error"},
	}, {
		name:     "NativeSwitcher",
		optional: true,
		doc: []string{
			"NativeSwitcher is an optional interface of a [NativeRamp] whose On/Off",
			"and level are written together — a player that takes \"start at volume",
			"X\" and \"stop\" as one write each — and whose OnOff follows its own",
			"feedback. For a \"with On/Off\" command the source calls SwitchOn(level, d)",
			"instead of a ramp that switches the device on, and SwitchOff(d) instead",
			"of a ramp to the minimum that switches it off.",
			"The source then sets nothing on the OnOff attribute itself: the host's",
			"OnOff reflects what the device did. matter.js has no counterpart — it",
			"couples On/Off and the transition in one transaction against local",
			"state (LevelControlServer.ts:611-645 transition, :703-716",
			"#turnOnForLevel at 2fc8945be) — so the interface is a bridged host's",
			"affordance; a device without it gets both in Ramp. A",
			"[NativeMover] still takes Move and",
			"MoveWithOnOff.",
		},
		methods: []string{
			"SwitchOn(ctx context.Context, level uint8, d time.Duration) error",
			"SwitchOff(ctx context.Context, d time.Duration) error",
		},
	}, {
		name:     "NativePersister",
		optional: true,
		doc: []string{
			"NativePersister is an optional interface of a [NativeRamp] that keeps",
			"the Options and OnLevel attributes across restarts: PersistLevel",
			"receives the values a write would leave in effect, before they take",
			"effect, and an error refuses the write and keeps the previous values",
			"(cluster/levelcontrol NativeConfig.Persist). They start from the",
			"declaration's Initial.",
		},
		methods: []string{"PersistLevel(ctx context.Context, options OptionsBitmap, onLevel *uint8) error"},
	}}, imports: []string{"time"}},
	"FanControl": {ports: []portDecl{{
		name: "StateSource",
		doc: []string{
			"StateSource is the fan: FanState reports its state (FanMode,",
			"PercentSetting, PercentCurrent, SpeedSetting, SpeedCurrent,",
			"RockSetting, WindSetting, AirflowDirection), and ApplyFanSettings",
			"applies what a controller's write or a Step resolved to — the",
			"fields the coupling rules determine, the others nil",
			"(cluster/fan). A controller's write reaches ApplyFanSettings (or",
			"a setter) only when the written value differs from the one",
			"FanState reads; the held value reaches no setter. A write that",
			"reaches one counts as a change whether or not FanState shows it",
			"when the setter returns.",
		},
		methods: []string{
			"FanState(ctx context.Context) State",
			"ApplyFanSettings(ctx context.Context, p Patch) error",
		},
	}, {
		name: "Stepper",
		doc: []string{
			"Stepper takes the Step command over; without one the kit's",
			"FanControl server steps by its own rule (cluster/fan Stepper).",
		},
		methods: []string{"Step(ctx context.Context, req StepRequest) error"},
	}}},
	"DoorLock": {ports: []portDecl{{
		name: "StateSource",
		// The one declaration of the port: cluster/lock aliases it, so this doc
		// carries the whole contract.
		doc: []string{
			"StateSource is the lock's actuator: it reports whether the bolt is",
			"jammed and locked, and LockDoor, UnlockDoor and UnboltDoor run a",
			"lock operation the kit's DoorLock server admitted (cluster/lock",
			"StateSource). The server reads LockState from it at every read",
			"and stores none: IsJammed true is NotFullyLocked, IsLocked's",
			"observed false (the lock's state is not known) is a null",
			"LockState, else locked is Locked or Unlocked; after an operation",
			"the next read asks IsLocked again. Without one the server keeps",
			"its own lock state.",
			"",
			"A source that reports its changes (contract.ChangeNotifier) tells",
			"one only once IsLocked and IsJammed answer the new state: the",
			"server asks them then, and not again until the next change.",
			"",
			"UnlockWithTimeout and an auto-relock arrive as UnlockDoor and",
			"LockDoor. No operation is called for a request without an",
			"accessing fabric or one the authorization refuses, and a source",
			"that also implements cluster/lock's LockOperationHandler is called",
			"through HandleLockOperation instead. A returned error fails the",
			"command: the server emits LockOperationError (the reason a",
			"cluster/lock LockOperationFailedError names, Unspecified",
			"otherwise), and the error answers its status, FAILURE without one.",
			"The implementation owns the southbound urgency of the write it",
			"performs: the cluster contract carries no priority, so a host",
			"whose command queue ranks by urgency names the value it wants",
			"inside the operation.",
		},
		methods: []string{
			"IsJammed(ctx context.Context) bool",
			"IsLocked(ctx context.Context) (locked, observed bool)",
		},
		commands: &commandMethods{sig: "(ctx context.Context) error", names: []string{"LockDoor", "UnlockDoor", "UnboltDoor"}},
	}, {
		name: "AuthStore",
		doc: []string{
			"AuthStore persists the lock's users, credentials and schedules",
			"under the device's StableKey, and its credential key; the node's",
			"store (node.Node.Store) is one. Without one they stay in memory",
			"(cluster/lock AuthStore). CreateSetting creates the credential",
			"key atomically (store.Settings), so locks that start together on",
			"one store end on one key.",
		},
		methods: []string{
			"GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)",
			"CreateSetting(ctx context.Context, key store.SettingKey, value string) (stored string, created bool, err error)",
			"LoadDoorLockAuth(ctx context.Context, endpointKey string) (auth store.DoorLockAuth, saved bool, err error)",
			"SaveDoorLockAuth(ctx context.Context, endpointKey string, auth store.DoorLockAuth) error",
		},
	}}, imports: []string{"thingfabric.dev/go-fabric/store"}},
	"WindowCovering": {ports: []portDecl{{
		name: "Mover",
		doc: []string{
			"Mover moves the covering: GoTo to the targets in percent100ths",
			"(nil leaves an axis), Stop stops every movement. It returns once",
			"the device accepted the target; the position comes back through",
			"the server's Set (cluster/cover Mover). Without one a command",
			"moves the covering at once.",
		},
		methods: []string{
			"GoTo(ctx context.Context, lift, tilt *uint16) error",
			"Stop(ctx context.Context) error",
		},
	}}},
	"Thermostat": {
		ports: []portDecl{{
			name: "Sink",
			doc: []string{
				"Sink applies a SystemMode write, a setpoint change (a write or",
				"a SetpointRaiseLower) with the companions that move with it,",
				"and a TemperatureSetpointHold write, each one the kit's",
				"Thermostat server admitted; an error answers its status,",
				"FAILURE without one, and stores nothing (cluster/thermo Sink).",
			},
			methods: []string{
				"SetSystemMode(ctx context.Context, mode SystemModeEnum) error",
				"SetSetpoint(ctx context.Context, attrID datatype.AttributeID, value int16, companions []SetpointChange) error",
				"SetTemperatureSetpointHold(ctx context.Context, hold TemperatureSetpointHoldEnum) error",
			},
		}, {
			name: "PresetStore",
			doc: []string{
				"PresetStore persists the presets (their TLV encoding) and the",
				"active handle (nil for null); Load reports ok false when nothing",
				"was saved, and the kit's server starts with the declaration's",
				"Presets (cluster/thermo PresetStore).",
			},
			methods: []string{
				"LoadPresets(ctx context.Context) (presets, activeHandle []byte, ok bool, err error)",
				"SavePresets(ctx context.Context, presets, activeHandle []byte) error",
			},
		}, {
			name: "SchedulePort",
			doc: []string{
				"SchedulePort is the device's week program behind the",
				"MatterScheduleConfiguration feature: SetActiveSchedule switches",
				"to a stored schedule a SetActiveScheduleRequest named, and",
				"CommitSchedules stores the list an atomic write committed; an",
				"error refuses the change with its status, FAILURE without one",
				"(cluster/thermo SchedulePort).",
			},
			methods: []string{
				"SetActiveSchedule(ctx context.Context, handle []byte) error",
				"CommitSchedules(ctx context.Context, schedules []ScheduleStruct) error",
			},
		}},
		types: []string{
			"// SetpointChange is one setpoint a Sink's setpoint change moves with",
			"// it: the attribute and its new value.",
			"type SetpointChange struct {",
			"\tAttrID datatype.AttributeID",
			"\tValue  int16",
			"}",
		},
	},
	"ThreadNetworkDirectory": {ports: []portDecl{{
		name: "ThreadNetworkStore",
		doc: []string{
			"ThreadNetworkStore persists the directory's operational datasets,",
			"each an opaque blob keyed by its Extended PAN ID, and the preferred",
			"network: Capacity is ThreadNetworkTableSize, LoadNetworks returns",
			"the stored datasets in a stable order, SaveNetwork adds or replaces",
			"one and RemoveNetwork drops one; LoadPreferred returns the saved",
			"PreferredExtendedPanID (ok false when none was saved) and",
			"SavePreferred stores it (nil or empty for null). An error answers",
			"the command or write with its status, FAILURE without one",
			"(RESOURCE_EXHAUSTED for a SaveNetwork refused with",
			"netinfra.ErrStoreFull), and changes nothing. Without one the kit's",
			"server keeps both in memory (cluster/netinfra ThreadNetworkStore).",
		},
		methods: []string{
			"Capacity() uint8",
			"LoadNetworks(ctx context.Context) (datasets [][]byte, err error)",
			"SaveNetwork(ctx context.Context, extendedPanID, dataset []byte) error",
			"RemoveNetwork(ctx context.Context, extendedPanID []byte) error",
			"LoadPreferred(ctx context.Context) (extendedPanID []byte, ok bool, err error)",
			"SavePreferred(ctx context.Context, extendedPanID []byte) error",
		},
	}}},
	"ThreadBorderRouterManagement": {chip: "2026 Project CHIP Authors", ports: []portDecl{{
		name: "BorderRouter",
		doc: []string{
			"BorderRouter is the Thread Border Router the kit's",
			"ThreadBorderRouterManagement and ThreadNetworkDiagnostics servers",
			"manage and read, connectedhomeip's",
			"ThreadBorderRouterManagementDelegate in Go (cluster/threadbr",
			"BorderRouter; thread/otbr adapts an OpenThread Border Router's",
			"REST API to it). Dataset returns the active or the pending",
			"dataset, nil when there is none; SetActiveDataset returns once the",
			"router has joined the network or ctx ends, which the",
			"fail-safe's expiry does; CommitActiveDataset and",
			"RevertActiveDataset run at CommissioningComplete and at the",
			"fail-safe's expiry; Diagnostics is the node's diagnostics. Without",
			"one the generated servers serve both clusters.",
		},
		methods: []string{
			"BorderRouterName(ctx context.Context) string",
			"BorderAgentID(ctx context.Context) ([]byte, error)",
			"ThreadVersion(ctx context.Context) (uint16, error)",
			"InterfaceEnabled(ctx context.Context) (bool, error)",
			"Dataset(ctx context.Context, pending bool) (dataset []byte, err error)",
			"SetActiveDataset(ctx context.Context, dataset []byte) error",
			"CommitActiveDataset(ctx context.Context) error",
			"RevertActiveDataset(ctx context.Context) error",
			"SetPendingDataset(ctx context.Context, dataset []byte) error",
			"Diagnostics(ctx context.Context) (thread.NodeDiagnostics, error)",
		},
	}}, imports: []string{"thingfabric.dev/go-fabric/thread"}},
	"LaundryWasherMode": modeChanger,
	"DishwasherMode":    modeChanger,
	"RvcRunMode":        modeChanger,
	"RvcCleanMode":      modeChanger,
	"OvenMode":          modeChanger,
	"RefrigeratorAndTemperatureControlledCabinetMode": modeChanger,
	"EnergyEvseMode":             modeChanger,
	"WaterHeaterMode":            modeChanger,
	"DeviceEnergyManagementMode": modeChanger,
	"ThermostatMode":             modeChanger,
}

// declaration renders the Declare section of server_gen.go.
//
//nolint:funlen // a template: the fields and methods of the generated type in order
func (g *generator) declaration(w *writer, cmds []hullCommand) {
	c := g.c
	ps := ports[c.Name]
	for _, line := range ps.types {
		w.p("%s", line)
	}
	if len(ps.types) > 0 {
		w.p("")
	}
	for _, p := range ps.ports {
		for _, line := range p.doc {
			w.p("// %s", line)
		}
		w.p("//")
		w.p("// Every method takes the context of the server's work that calls it,")
		w.p("// first: a read's or a command's with its cancellation, which ends")
		w.p("// with the request or the bridge's stop; a timer's with the values of")
		w.p("// the request that armed it, else the server's run values.")
		w.p("type %s interface {", p.name)
		for _, m := range p.methods {
			w.p("\t%s", g.qualify(m))
		}
		if p.commands != nil {
			for _, m := range commandMethodLines(c, p.commands) {
				w.p("\t%s", g.qualify(m))
			}
		}
		w.p("}")
		w.p("")
	}
	g.elementSets(w, cmds)
	w.p("// Declare is the declaration of the %s cluster on a device:", c.Name)
	w.p("// device.New<Type> and device.FromSpec take it, and every field is")
	w.p("// optional — the zero value mounts the cluster (an optional one too)")
	w.p("// with the kit's default server and the device type's defaults. A")
	w.p("// device takes one Declare per cluster.")
	w.p("type Declare struct {")
	w.p("\t// Initial is the state the server starts with, over the device")
	w.p("\t// type's defaults; an optional attribute it sets is served.")
	w.p("\tInitial Patch")
	if len(c.Features) > 0 {
		w.p("\t// Features is the FeatureMap selection; zero is the device type's.")
		w.p("\tFeatures Feature")
		w.p("\t// NoFeatures selects no feature: FeatureMap 0, also where the")
		w.p("\t// device type's default selection enables one. Set beside a")
		w.p("\t// non-zero Features it is refused when the device is built.")
		w.p("\tNoFeatures bool")
	}
	if len(cmds) > 0 {
		w.p("\t// Commands are optional commands the server accepts beyond the")
		w.p("\t// ones the selection mandates: the kit's server carries them out")
		w.p("\t// (through its port), a Handle field below handles one in its place.")
		w.p("\t// Where the device serves the cluster with the generated server")
		w.p("\t// (no kit server for the selection), a command declared here")
		w.p("\t// without its Handle field is refused when the device is built")
		w.p("\t// (device.New), not left out of AcceptedCommandList unannounced.")
		w.p("\tCommands Commands")
	}
	if len(g.hullEvents()) > 0 {
		w.p("\t// Events are optional events the server emits beyond the ones the")
		w.p("\t// selection mandates (Server.Record<Event>).")
		w.p("\tEvents Events")
	}
	w.p("\t// OnWrite vetoes a controller's write before it is stored")
	w.p("\t// (Server.OnWrite); it runs inline.")
	w.p("\tOnWrite func(ctx context.Context, next State, attrID datatype.AttributeID) error")
	if doc, ok := transitionClusters[c.Name]; ok {
		for _, line := range doc {
			w.p("\t// %s", line)
		}
		w.p("\tTransitions bool")
	}
	for _, hc := range cmds {
		w.p("\t// %s handles the %s command in place of the server", hc.method, strings.TrimPrefix(hc.cmdID, "Cmd"))
		w.p("\t// (Server.%s), inline; an optional command it handles is accepted.%s", hc.method, noteSentence(hc.note))
		w.p("\t%s func(ctx context.Context, req %s) (%s, error)", hc.method, hc.request, hc.response)
	}
	for _, p := range ps.ports {
		if p.optional {
			continue
		}
		if len(p.fieldDoc) > 0 {
			for _, line := range p.fieldDoc {
				w.p("\t// %s", line)
			}
		} else {
			w.p("\t// %s is the host port the kit's server runs on ([%s]).", p.fieldName(), p.name)
		}
		w.p("\t%s %s", p.fieldName(), p.name)
	}
	for _, o := range ps.options {
		for _, line := range o.doc {
			w.p("\t// %s", line)
		}
		w.p("\t%s %s", o.name, o.typ)
	}
	w.p("\t// HostServer is the host's own server for the cluster, mounted in")
	w.p("\t// place of the kit's — also for a cluster the device type does not")
	w.p("\t// list. The hooks above go on it; Initial, Features, the ports and the")
	w.p("\t// kit settings are the kit's server's and are refused beside it.")
	w.p("\tHostServer contract.ClusterServer")
	w.p("}")
	w.p("")
	w.p("// ClusterID implements device.Declaration: the cluster declared.")
	w.p("func (Declare) ClusterID() datatype.ClusterID { return ClusterID }")
	w.p("")
	w.p("// ClusterDeclaration implements device.Declaration: the declaration in")
	w.p("// the form the device kit applies it.")
	w.p("func (d Declare) ClusterDeclaration() specserver.ClusterDeclaration {")
	w.p("\tdecl := specserver.ClusterDeclaration{Cluster: ClusterID, Initial: d.Initial.AttributeValues(), Server: d.HostServer, Ports: d}")
	w.p("\tif d.OnWrite != nil {")
	w.p("\t\tdecl.Attach = d.attach")
	w.p("\t}")
	if stated := kitOnly(ps); stated != "" {
		w.p("\tdecl.KitOnly = %s", stated)
	}
	if len(c.Features) > 0 {
		w.p("\tdecl.Features, decl.HasFeatures = uint32(d.Features), d.Features != 0 || d.NoFeatures")
	}
	if len(cmds) > 0 {
		w.p("\tdecl.Elements.Commands = append(decl.Elements.Commands, d.Commands.ids()...)")
	}
	if len(g.hullEvents()) > 0 {
		w.p("\tdecl.Elements.Events = append(decl.Elements.Events, d.Events.ids()...)")
	}
	if _, ok := transitionClusters[c.Name]; ok {
		w.p("\tdecl.Transitions = d.Transitions")
	}
	for _, hc := range cmds {
		w.p("\tif d.%s != nil {", hc.method)
		w.p("\t\tdecl.Elements.Commands = append(decl.Elements.Commands, %s)", hc.cmdID)
		w.p("\t\tdecl.Attach = d.attach")
		w.p("\t}")
	}
	if len(c.Features) > 0 {
		w.p("\tif d.NoFeatures && d.Features != 0 {")
		w.p("\t\tdecl.Attach = func(contract.ClusterServer) error {")
		w.p("\t\t\treturn errors.New(Name + \": Declare sets both NoFeatures and Features\")")
		w.p("\t\t}")
		w.p("\t}")
	}
	w.p("\treturn decl")
	w.p("}")
	w.p("")
	w.p("// attach installs the declaration's veto and handlers on srv; the")
	w.p("// error names each one the server refused, and a server of another")
	w.p("// cluster is refused whole (specserver.ErrWrongCluster).")
	w.p("func (d Declare) attach(srv contract.ClusterServer) error {")
	w.p("\ts, err := wrapseam.Of[Server](srv, nil)")
	w.p("\tif err != nil {")
	w.p("\t\treturn fmt.Errorf(\"%%s: %%w\", Name, err)")
	w.p("\t}")
	w.p("\tvar errs []error")
	w.p("\tif d.OnWrite != nil {")
	w.p("\t\terrs = append(errs, specserver.HookError(Name, \"OnWrite\", s.OnWrite(d.OnWrite)))")
	w.p("\t}")
	for _, hc := range cmds {
		w.p("\tif d.%s != nil {", hc.method)
		w.p("\t\terrs = append(errs, specserver.HookError(Name, %q, s.%s(d.%s)))", hc.method, hc.method, hc.method)
		w.p("\t}")
	}
	w.p("\treturn errors.Join(errs...)")
	w.p("}")
}

// kitOnly is the expression that a Declare states a port or a setting of
// ps, "" for a cluster without either.
func kitOnly(ps portSet) string {
	var stated []string
	for _, p := range ps.ports {
		if !p.optional {
			stated = append(stated, "d."+p.fieldName()+" != nil")
		}
	}
	for _, o := range ps.options {
		if o.typ == "bool" {
			stated = append(stated, "d."+o.name)
			continue
		}
		stated = append(stated, "d."+o.name+" != 0")
	}
	return strings.Join(stated, " || ")
}

// noteSentence is a version note as a sentence behind another, "" for none.
func noteSentence(note string) string {
	if note == "" {
		return ""
	}
	return " " + note + "."
}

// elementSets renders Commands and Events, the optional commands and
// events a Declare selects: one field per request command and per event
// of the definition, so an id of another cluster, or none at all, is not
// representable.
func (g *generator) elementSets(w *writer, cmds []hullCommand) {
	c := g.c
	if len(cmds) > 0 {
		w.p("// Commands selects optional commands of the %s cluster a Declare", c.Name)
		w.p("// accepts beyond the ones its selection mandates: one field per request")
		w.p("// command of [Definition].")
		w.p("type Commands struct {")
		for _, hc := range cmds {
			w.p("\t%s bool%s", strings.TrimPrefix(hc.cmdID, "Cmd"), comment(hc.note))
		}
		w.p("}")
		w.p("")
		w.p("// ids returns the commands c selects, in the definition's order.")
		w.p("func (c Commands) ids() []datatype.CommandID {")
		w.p("\tvar ids []datatype.CommandID")
		for _, hc := range cmds {
			w.p("\tif c.%s {", strings.TrimPrefix(hc.cmdID, "Cmd"))
			w.p("\t\tids = append(ids, %s)", hc.cmdID)
			w.p("\t}")
		}
		w.p("\treturn ids")
		w.p("}")
		w.p("")
	}
	if evs := g.hullEvents(); len(evs) > 0 {
		w.p("// Events selects optional events of the %s cluster a Declare emits", c.Name)
		w.p("// beyond the ones its selection mandates: one field per event of")
		w.p("// [Definition].")
		w.p("type Events struct {")
		for _, he := range evs {
			w.p("\t%s bool%s", strings.TrimPrefix(he.eventID, "Event"), comment(he.note))
		}
		w.p("}")
		w.p("")
		w.p("// ids returns the events e selects, in the definition's order.")
		w.p("func (e Events) ids() []datatype.EventID {")
		w.p("\tvar ids []datatype.EventID")
		for _, he := range evs {
			w.p("\tif e.%s {", strings.TrimPrefix(he.eventID, "Event"))
			w.p("\t\tids = append(ids, %s)", he.eventID)
			w.p("\t}")
		}
		w.p("\treturn ids")
		w.p("}")
		w.p("")
	}
}

// mergePorts adds the port sets of table (declared in file) into dst; a
// cluster dst already holds is a panic at start — two tables naming one
// cluster would otherwise leave the later file's entry silently.
func mergePorts(dst, table map[string]portSet, file string) {
	for name, ps := range table {
		if _, dup := dst[name]; dup {
			panic(fmt.Sprintf("clustergen: %s declares the ports of %s, which another table already declares", file, name))
		}
		dst[name] = ps
	}
}

// addPorts adds one cluster's port set to dst, refusing a cluster dst
// already holds as mergePorts does.
func addPorts(dst map[string]portSet, name string, ps portSet) {
	mergePorts(dst, map[string]portSet{name: ps}, "an init")
}

// mergeHosts adds the host declarations of table (declared in file) into
// dst, refusing a cluster dst already holds as mergePorts does.
func mergeHosts(dst, table map[string]hostDecl, file string) {
	for name, h := range table {
		if _, dup := dst[name]; dup {
			panic(fmt.Sprintf("clustergen: %s declares the host of %s, which another table already declares", file, name))
		}
		dst[name] = h
	}
}

// qualify names, in a hand-written port or host line, each datatype the
// base package declares for the cluster by its package: a line stating
// ErrorStateStruct reads operationalstate.ErrorStateStruct in
// OvenCavityOperationalState's package.
func (g *generator) qualify(line string) string {
	for _, di := range g.dataList {
		if di.alias == "" {
			continue
		}
		local := strings.TrimPrefix(di.goName, di.alias+".")
		line = regexp.MustCompile(`(^|[^.\w])`+regexp.QuoteMeta(local)+`\b`).ReplaceAllString(line, "${1}"+di.goName)
	}
	return line
}
