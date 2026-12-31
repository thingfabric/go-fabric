// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/thermostat/ThermostatServer.ts (matter.js) — pin lifts are followed function by function.

// Package thermo provides the Matter Thermostat cluster server (0x0201).
// The server supports HEAT-only, COOL-only, and HEAT+COOL (with optional
// AUTO) configurations, enforcing conformance rules on feature-gated
// attributes per Matter Application Cluster Specification §4.3, and the
// selectable Occupancy (the unoccupied setpoints, occupancy from the host)
// and Presets (presets, the active preset and the atomic writes a
// controller changes them with, persisted through a [tdef.PresetStore])
// features, as matter.js's ThermostatServer serves them, and on request
// the optional TemperatureSetpointHold (with TemperatureSetpointHoldDuration)
// and ThermostatRunningState. MatterScheduleConfiguration (the device's
// week programs, the active one, SetActiveScheduleRequest and the atomic
// write of Schedules) follows matter.js, which serves it released since
// #5044 (no forward gate at 2fc8945be), with a [tdef.SchedulePort]
// (schedules.go); and ThermostatSuggestions (the presets a
// controller suggests for a span of time, the one the thermostat follows)
// after matter.js's ThermostatSuggestions (the server reconciled onto it,
// by_design.md BD-chip-Thermostat-Suggestions), on the host clock or the
// host's own time source ([ThermostatConfig.SuggestionTime], suggestions.go).
//
// The server holds its own state. Without a host port it answers every
// write and command without forwarding it anywhere — the reference daemon
// (examples/reference-bridge) mounts it that way, to put the surface in
// front of chip-tool. A host that drives a device sets
// [ThermostatConfig.Sink]: SystemMode and occupied-setpoint changes a
// controller asks for reach the host before they are stored, and the
// host refuses one by returning an error; so does a TemperatureSetpointHold
// write when the server serves the hold. The device's own changes come
// back through [ThermostatServer.SetSystemMode],
// [ThermostatServer.SetOccupiedHeatingSetpoint],
// [ThermostatServer.SetOccupiedCoolingSetpoint],
// [ThermostatServer.SetLocalTemperature],
// [ThermostatServer.SetTemperatureSetpointHold] and
// [ThermostatServer.SetThermostatRunningState], which do not call the Sink.
//
// The cluster's identity is the generated definition (cluster/spec/
// thermostat, ADR 0013): ids, revision, the feature check, the attribute
// and command lists, the write statuses and type checks, the
// ControlSequenceOfOperation / SystemMode enum conformance and the
// privileges. SetpointRaiseLower decodes through the definition. The
// setpoint, limit and deadband rules (setpoints.go), the SystemMode /
// ControlSequenceOfOperation coupling and SetpointRaiseLower's arithmetic
// are the server's.
package thermo

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// servedFeatures are the features whose elements the server serves.
// MatterScheduleConfiguration is selected by its feature bit, as matter.js
// serves it released (no forward gate in ThermostatServer.ts's initialize,
// :253, at 2fc8945be; schedules.go). The Events feature's events are served
// as matter.js implements them behind its thermostat-events forward gate
// (:262-266; #setupEvents :2070, called at :366, the events emitted at
// :2078-2156 and :2230; events.go; the BD-chip-Thermostat-Events row,
// ahead.go), and ThermostatSuggestions as matter.js serves it
// (#setupSuggestions, :2245, called at :365; suggestions.go).
// ScheduleConfiguration (removed from the specification, refused,
// :254-258) and Setback (deprecated, refused, :259-261) are not.
const servedFeatures = tdef.FeatureHeating | tdef.FeatureCooling | tdef.FeatureAutoMode | tdef.FeatureLocalTemperatureNotExposed |
	tdef.FeatureOccupancy | tdef.FeaturePresets | tdef.FeatureMatterScheduleConfiguration | tdef.FeatureEvents | tdef.FeatureThermostatSuggestions

// ErrFeatures reports a ThermostatConfig.Features the server refuses.
var ErrFeatures = errors.New("thermo: feature selection not served")

// ErrSetpoints reports a ThermostatConfig whose setpoint limits and
// initial setpoints violate the setpoint rules in a way [NewThermostat] cannot
// repair — an absolute minimum above its maximum, or an AUTO deadband the
// absolute limits leave no room for.
var ErrSetpoints = errors.New("thermo: setpoint configuration cannot be fixed")

// defaultMinSetpointDeadBand is MinSetpointDeadBand's default, 2.0 °C in
// its 0.1 °C unit (thermostat-cluster.element.ts: default celsius 2;
// matter.js ThermostatBehaviorTest "correctly specifies
// Thermostat-specific value in defaults").
const defaultMinSetpointDeadBand = 20

// ThermostatConfig holds the static configuration for a Thermostat
// cluster server instance. All temperature values are in units of
// 0.01°C (Matter signed int16), e.g. 2000 = 20.00°C.
type ThermostatConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features selects the active feature set, from the generated
	// [tdef.Feature] bits: HEAT, COOL or both (matter.js's
	// "AUTO, O.a+" — at least one), optionally AUTO (cleared without
	// HEAT+COOL), LTNE, OCC, PRES, MSCH, TEVT and TSUGGEST (TSUGGEST with
	// PRES). [NewThermostat] refuses any other selection — Setback and
	// ScheduleConfiguration — with [ErrFeatures].
	Features tdef.Feature
	// AbsMinHeatSetpointLimit is the absolute minimum heating setpoint
	// (conformance [HEAT]). Default: 700 (7.00°C).
	AbsMinHeatSetpointLimit int16
	// AbsMaxHeatSetpointLimit is the absolute maximum heating setpoint
	// (conformance [HEAT]). Default: 3000 (30.00°C).
	AbsMaxHeatSetpointLimit int16
	// AbsMinCoolSetpointLimit is the absolute minimum cooling setpoint
	// (conformance [COOL]). Default: 1600 (16.00°C).
	AbsMinCoolSetpointLimit int16
	// AbsMaxCoolSetpointLimit is the absolute maximum cooling setpoint
	// (conformance [COOL]). Default: 3200 (32.00°C).
	AbsMaxCoolSetpointLimit int16
	// InitialHeatingSetpoint is the initial OccupiedHeatingSetpoint
	// (conformance HEAT). Default: 2000 (20.00°C).
	InitialHeatingSetpoint int16
	// InitialCoolingSetpoint is the initial OccupiedCoolingSetpoint
	// (conformance COOL). Default: 2600 (26.00°C).
	InitialCoolingSetpoint int16
	// MinHeatSetpointLimit, MaxHeatSetpointLimit, MinCoolSetpointLimit and
	// MaxCoolSetpointLimit are the initial user setpoint limits; nil takes
	// the absolute limit (matter.js #userLimit: an unset user limit is its
	// absolute bound, ThermostatServer.ts:1363-1367 at 2fc8945be). [NewThermostat] reconciles them
	// with the rest.
	MinHeatSetpointLimit, MaxHeatSetpointLimit *int16
	MinCoolSetpointLimit, MaxCoolSetpointLimit *int16
	// MinSetpointDeadBand is the AUTO deadband in 0.1 °C (0 to 127); nil is
	// the default, 20 (2.0 °C). A negative one is refused, as matter.js's
	// initialize refuses one below 0 (ThermostatServer.ts:275-277 at
	// 2fc8945be); matter.js also resets one above 127 to 20 (:272-274),
	// which an int8 cannot hold.
	MinSetpointDeadBand *int8
	// InitialUnoccupiedHeatingSetpoint and InitialUnoccupiedCoolingSetpoint
	// are the unoccupied setpoints (conformance HEAT & OCC, COOL & OCC); nil
	// is the attribute default, 2000 and 2600 (thermostat-cluster.element.ts
	// default celsius 20 and 26).
	InitialUnoccupiedHeatingSetpoint, InitialUnoccupiedCoolingSetpoint *int16
	// Occupied is the initial occupancy with OCC — matter.js's
	// externallyMeasuredOccupancy (ThermostatServer.ts:1007-1044 at
	// 2fc8945be, the default :1011, the warning :1034-1037); nil is
	// occupied, with the warning matter.js logs. The host reports changes
	// through [ThermostatServer.SetOccupied].
	Occupied *bool
	// NumberOfPresets, PresetTypes, Presets and ActivePresetHandle configure
	// the Presets feature (PRES): the number of presets the thermostat
	// holds, the preset types it supports, the presets it ships with and
	// the active preset's handle (nil for none). The configured presets are
	// the stored ones on the first start — a preset without a handle gets
	// one, a null BuiltIn is false — and a [tdef.PresetStore] that holds presets
	// replaces them (ThermostatServer.ts:284-295, the normalisation
	// #normalizePresets :1985-2009, at 2fc8945be).
	NumberOfPresets    uint8
	PresetTypes        []tdef.PresetTypeStruct
	Presets            []tdef.PresetStruct
	ActivePresetHandle []byte
	// PresetStore persists the presets and the active handle; nil keeps
	// them in memory.
	PresetStore tdef.PresetStore
	// TemperatureSetpointHold serves the optional TemperatureSetpointHold
	// attribute (TemperatureSetpointHoldEnum: 0 SetpointHoldOff — follow the
	// schedule, 1 SetpointHoldOn — hold the setpoint) starting at the value
	// given; nil does not serve it. With it the server also serves
	// TemperatureSetpointHoldDuration, null, as matter.js initialises it
	// (ThermostatServer.ts:851-855 at 2fc8945be) — stored as written, with no
	// hold timer. SetpointHoldExpiryTimestamp is not served (matter.js
	// leaves it unset, :858-866). A controller's write of the hold reaches
	// the [Sink]; the device's own change comes back through
	// [ThermostatServer.SetTemperatureSetpointHold].
	TemperatureSetpointHold *tdef.TemperatureSetpointHoldEnum
	// ThermostatRunningState serves the optional, read-only
	// ThermostatRunningState attribute (RelayStateBitmap: Heat, Cool, Fan
	// and their stages) starting at the bitmap given; nil does not serve
	// it. The device reports changes through
	// [ThermostatServer.SetThermostatRunningState].
	ThermostatRunningState *tdef.RelayStateBitmap
	// ScheduleTypes, NumberOfSchedules, NumberOfScheduleTransitions and
	// NumberOfScheduleTransitionPerDay (nil for no per-day limit) configure
	// MatterScheduleConfiguration (MSCH): the schedule types the device
	// supports, the number of schedules and of transitions across them it
	// holds, and the transitions a day may carry. ScheduleTypes name Auto,
	// Heat or Cool, each once, each supporting presets or setpoints.
	// Schedules are the device's own week programs, held to the content
	// rules a controller's write is — a null handle gets one, a null
	// BuiltIn is false (set BuiltIn for a program a controller may not
	// remove) — and
	// ActiveScheduleHandle the one it follows (nil for none; one that names
	// no schedule is cleared with a warning). The
	// device's later changes come back through [ThermostatServer.SetSchedules]
	// and [ThermostatServer.SetActiveScheduleHandle].
	ScheduleTypes                    []tdef.ScheduleTypeStruct
	NumberOfSchedules                uint8
	NumberOfScheduleTransitions      uint8
	NumberOfScheduleTransitionPerDay *uint8
	Schedules                        []tdef.ScheduleStruct
	ActiveScheduleHandle             []byte
	// SchedulePort switches the device's active schedule and stores the
	// schedules a controller wrote, with MSCH; nil keeps them in memory.
	SchedulePort tdef.SchedulePort
	// MaxThermostatSuggestions is how many thermostat suggestions the
	// thermostat holds with ThermostatSuggestions (TSUGGEST, which needs
	// PRES): at least 5, 0 for 5 — raised, with a notice, to cover the
	// entries SuggestionStore holds.
	MaxThermostatSuggestions uint8
	// SuggestionStore persists ThermostatSuggestions and the manual
	// override with TSUGGEST, so both survive a restart; nil keeps them in
	// memory. A start drops the stored entries that name no preset.
	SuggestionStore SuggestionStore
	// LocalTemperatureChangeThreshold is the smallest change of
	// LocalTemperature, in 0.01 °C as LocalTemperature, that the
	// LocalTemperatureChange event reports; nil is the default, 50
	// (0.5 °C). With the event (TEVT without LTNE) [NewThermostat] refuses a value
	// of 0 or below; [ThermostatServer.SetLocalTemperatureChangeThreshold]
	// changes it later.
	LocalTemperatureChangeThreshold *int16
	// Clock times the atomic writes, the ThermostatSuggestions timer and
	// the 60 s window of LocalTemperatureChange; nil is the system clock.
	// It is also the suggestions' time while SuggestionTime is nil.
	Clock clock.Clock
	// SuggestionTime is the time the ThermostatSuggestions are judged
	// against, in Matter epoch seconds, and whether it is synchronised:
	// without it AddThermostatSuggestion answers INVALID_IN_STATE and no
	// suggestion is current. nil is the host clock, Clock, trusted once it
	// reads 2025-01-01T00:00:00Z or later — matter.js's default, which
	// reads no TimeSynchronization cluster (ThermostatServer.ts:67,
	// :689-691 at 2fc8945be). A host with its own time source sets it and
	// calls [ThermostatServer.ReevaluateSuggestions] whenever the source
	// becomes synchronised or moves, as matter.js's override of
	// hasSynchronizedTime calls reevaluateThermostatSuggestions (:661-671).
	SuggestionTime clock.MatterTime
	// Sink is the optional host port; nil keeps the server self-contained.
	Sink Sink
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// CriticalFreezeProtection and CriticalOverheatProtection serve the
	// attributes of the name, optional with HEAT and COOL from Matter 1.7
	// on: whether the device heats against frost, or cools against heat, on
	// its own, whatever the setpoints say. They start at the value given,
	// nil does not serve one, and the device reports a change through
	// [ThermostatServer.SetAttributes]. A version or a selection without the
	// attribute refuses it ([ErrFeatures]). connectedhomeip serves each when
	// its feature is there and the application lists it, with the value of
	// its delegate (src/app/clusters/thermostat-server/CodegenIntegration.cpp:78-81
	// emberAfContainsAttribute, ThermostatClusterHeatingSetpoints.cpp:290-292
	// GetCriticalFreezeProtection, ThermostatClusterCoolingSetpoints.cpp:157-159
	// GetCriticalOverheatProtection at 043d5633).
	CriticalFreezeProtection   *bool
	CriticalOverheatProtection *bool
}

// Sink is the optional host port: told about every SystemMode and
// setpoint change a controller asks for — a write of SystemMode,
// OccupiedHeatingSetpoint or OccupiedCoolingSetpoint (with OCC also the
// unoccupied pair), and the setpoints a SetpointRaiseLower or a
// SetActivePresetRequest moves — after the server validated it and before
// anything is stored. An error refuses the change: the write or command
// answers with the error's status when it carries one (an
// [im.StatusCodeError], passed through as is), FAILURE otherwise, and
// nothing is stored. It is the Go form of a matter.js host refusing by
// throwing in occupied*Setpoint$Changing / systemMode$Changing: the
// validation runs before the state changes
// (packages/node/src/behaviors/thermostat/ThermostatServer.ts:1068-1077,
// :1088 at 2fc8945be). For comparison, onoff's Sink answers every
// error, a status error included, with FAILURE.
//
// With [ThermostatConfig.TemperatureSetpointHold] a write of
// TemperatureSetpointHold reaches the Sink the same way, as
// SetTemperatureSetpointHold. matter.js stores the hold only (its
// reaction is commented out, ThermostatServer.ts:867 at 2fc8945be);
// connectedhomeip hands the write to its hold delegate, whose status
// answers it
// (src/app/clusters/thermostat-server/ThermostatClusterHold.cpp:76-93 at
// 043d5633). The hold reaching the host follows connectedhomeip
// (BD-Matter-Thermostat-Hold-ReachesHost), so a device that follows a week
// program learns that a controller asked it to hold or to resume.
//
// The setpoint limits (Min/MaxHeat/CoolSetpointLimit) are configuration,
// not device commands: their writes do not call the Sink, and neither
// do LocalTemperatureCalibration and TemperatureSetpointHoldDuration.
// The host's own changes ([ThermostatServer.SetSystemMode],
// [ThermostatServer.SetOccupiedHeatingSetpoint],
// [ThermostatServer.SetOccupiedCoolingSetpoint],
// [ThermostatServer.SetTemperatureSetpointHold]) do not call it.
//
// The Sink runs with no lock held that a read or the setters of a held
// value take: it may read the server (MatterRead) and may confirm the
// change through [ThermostatServer.SetSystemMode], the setpoint setters,
// [ThermostatServer.SetTemperatureSetpointHold], SetLocalTemperature,
// SetOccupied and the running-state setters before it returns — on its own
// goroutine or from any other — without waiting for the write or command
// that called it. Writes and commands stay serialised behind it (the next
// one waits until it returned), and [ThermostatServer.SetPresets],
// [ThermostatServer.SetActivePresetHandle], [ThermostatServer.ActivatePreset]
// and [ThermostatServer.SetAbsoluteSetpointLimit] take their turn with
// them: from inside the call they are refused with [ErrInCommand], and the
// host reports such a change after the call returned. After
// the Sink consented, the server stores on the state as it is then: the
// value the Sink consented to, over whatever an inbound setter stored for
// that attribute meanwhile, and — for a write and SetActivePresetRequest —
// the companions the reconcile computes on that state; a setpoint
// SetActivePresetRequest does not move keeps what is stored then. When those, or the written setpoint
// itself, differ from what the Sink was told (an inbound setter moved a
// setpoint while the Sink ran), the recomputed values are stored and the
// server logs matter.thermostat.sink_companions_moved. The cover server's Mover
// follows the same rule (cluster/cover windowcovering_server.go
// invokeMover).
type Sink interface {
	// SetSystemMode is a SystemMode write the definition admitted.
	SetSystemMode(ctx context.Context, mode tdef.SystemModeEnum) error
	// SetSetpoint is a change of OccupiedHeatingSetpoint or
	// OccupiedCoolingSetpoint — with OCC also UnoccupiedHeatingSetpoint or
	// UnoccupiedCoolingSetpoint — (attrID) to value, with companions: the
	// other attributes that move with it, computed but not yet stored.
	// For a write, value is the written setpoint after the reconcile
	// (matter.js #reconcileSetpoints) — the value the server will store,
	// should the reconcile ever pin it elsewhere than the controller
	// wrote — and the companions are what the reconcile moves besides it. A SetpointRaiseLower makes one call: in Both
	// mode on a HEAT+COOL thermostat the cooling setpoint is the primary
	// and the heating setpoint its companion (matter.js assigns cooling
	// first, ThermostatServer.ts:437-438 at 2fc8945be); when only one of them moves it
	// travels alone, and a single-mode command moves one with no
	// companions.
	//
	// A value equal to the stored one is no change: the write or command
	// answers SUCCESS without calling the Sink (matter.js Datasource.ts
	// notes no change for an equal value on commit, :1692-1697, and fires
	// $Changing only for fields that changed, :1399-1409 with
	// #computePreCommitChange :1614-1617, at 2fc8945be).
	SetSetpoint(ctx context.Context, attrID datatype.AttributeID, value int16, companions []tdef.SetpointChange) error
	// SetTemperatureSetpointHold is a TemperatureSetpointHold write the
	// definition admitted (0 SetpointHoldOff, 1 SetpointHoldOn), on a
	// server that serves the hold. A value equal to the stored one is no
	// change and does not call it.
	SetTemperatureSetpointHold(ctx context.Context, hold tdef.TemperatureSetpointHoldEnum) error
}

// DefaultThermostatConfig returns a heating+cooling thermostat config at
// version with sensible European defaults.
func DefaultThermostatConfig(version *schema.VersionProfile) ThermostatConfig {
	return ThermostatConfig{
		Version:                 version,
		Features:                tdef.FeatureHeating | tdef.FeatureCooling | tdef.FeatureAutoMode,
		AbsMinHeatSetpointLimit: 700,
		AbsMaxHeatSetpointLimit: 3000,
		AbsMinCoolSetpointLimit: 1600,
		AbsMaxCoolSetpointLimit: 3200,
		InitialHeatingSetpoint:  2000,
		InitialCoolingSetpoint:  2600,
	}
}

// ThermostatServer is the Matter Thermostat cluster server (0x0201).
// It enforces feature-conformance rules: AUTO is only set when both HEAT
// and COOL are active; COOL-only attributes are suppressed without COOL;
// HEAT-only attributes are suppressed without HEAT; LocalTemperatureCalibration
// is only served when LTNE is not set.
type ThermostatServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	// log is the server's logger ([ThermostatConfig.Logger]; slog.Default() when nil).
	log *slog.Logger
	// op serialises the controller's changes (writes, commands): the
	// queue, held across the Sink. Of the host's setters those of the
	// presets and of the absolute limits take it, and are refused from
	// inside a host's call made under it ([ErrInCommand]). mu guards the
	// values; the other setters take only mu, and it is not held while the
	// Sink runs (issue #63).
	op sync.Mutex
	// mu guards the values that change after construction: localTemp
	// through systemMode. It is taken inside op and not held while the Sink
	// runs.
	mu sync.RWMutex
	// persist serialises the PresetStore: every path that changes Presets
	// or ActivePresetHandle holds it across reading the pair, saving it and
	// storing it, so each save writes the pair that is current when it
	// runs and the store never falls behind memory (R2-P6-store-1501). It
	// is taken inside op and outside mu; the inbound setters take it
	// without op, as they take mu (issue #63). It is a one-slot channel, so
	// that a waiter is durably blocked for a testing/synctest bubble.
	persist chan struct{}
	// presetsBehind, guarded by persist, marks a pair memory holds that
	// the PresetStore refused: a direct setpoint change ended the active
	// preset in memory, or a reverted commit restored the presets in memory,
	// and its save failed. The next save of the pair clears it; a direct
	// change that ends nothing saves the pair again while it is set.
	presetsBehind bool
	features      tdef.Feature
	// suggestTime is the time TSUGGEST reads ([ThermostatConfig.SuggestionTime]).
	suggestTime clock.MatterTime
	inst        *specserver.Elements
	sink        Sink

	localTemp      *int16 // nullable per Matter §4.3.11.2
	localTempCalib int16

	// setpoints are the setpoints, their limits and the deadband
	// (setpoints.go).
	setpoints setpointState
	occupied  bool

	// PRES-gated state: matter.js persistedPresets, presetTypes,
	// numberOfPresets and activePresetHandle.
	presets            []tdef.PresetStruct
	presetTypes        []tdef.PresetTypeStruct
	numberOfPresets    uint8
	activePresetHandle []byte
	presetStore        tdef.PresetStore

	systemMode tdef.SystemModeEnum

	// Optional state, served on request
	// ([ThermostatConfig.TemperatureSetpointHold],
	// [ThermostatConfig.ThermostatRunningState]): the hold, its duration
	// (nil is null) and the relay state.
	hold         tdef.TemperatureSetpointHoldEnum
	holdDuration *uint16
	runningState tdef.RelayStateBitmap
	// freezeProtection and overheatProtection are the two critical
	// protections, nil where the attribute is not served.
	freezeProtection, overheatProtection *bool
	// runningMode is ThermostatRunningMode, served with TEVT and AUTO
	// ([ThermostatServer.SetThermostatRunningMode]).
	runningMode tdef.ThermostatRunningModeEnum
	// endpoint is where a host change's events go ([ThermostatServer.SetEndpoint]).
	endpoint endpointStamp
	// startupEvents are the events the construction produced, emitted at
	// the first SetEndpoint (events.go).
	startupEvents []pendingEvent
	// ltEvent is the LocalTemperatureChange state (events.go).
	ltEvent localTempEvent

	// MSCH-gated state (schedules.go): the configuration, the stored
	// schedules, the active handle and the port.
	scheduleTypes               []tdef.ScheduleTypeStruct
	numberOfSchedules           uint8
	numberOfScheduleTransitions uint8
	transitionsPerDay           *uint8
	schedules                   []tdef.ScheduleStruct
	activeScheduleHandle        []byte
	schedulePort                tdef.SchedulePort

	// suggest is the TSUGGEST state (suggestions.go).
	suggest suggestions

	clk    clock.Clock
	atomic atomicWrites

	// changes are the listeners and the queue every change is told from: what is
	// stored under mu is queued in the hold that stored it, with its events, and
	// told once op, persist and mu are free ([ThermostatServer.command]).
	changes cluster.AttributeChanges

	// host, events and veto are the typed server's command handlers,
	// event path and write veto (thermostat_typed.go).
	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto
}

// resolveFeatures is the served selection of a requested FeatureMap: AUTO
// requires HEAT and COOL and is cleared without them; a bit the server
// does not serve is ErrFeatures.
func resolveFeatures(features tdef.Feature) (tdef.Feature, error) {
	if features&tdef.FeatureAutoMode != 0 {
		if features&tdef.FeatureHeating == 0 || features&tdef.FeatureCooling == 0 {
			features &^= tdef.FeatureAutoMode
		}
	}
	if features&^servedFeatures != 0 {
		return 0, fmt.Errorf("%w: 0x%X names features the server does not serve", ErrFeatures, features&^servedFeatures)
	}
	return features, nil
}

// NewThermostat constructs the cluster. AUTO is silently cleared from the feature
// set when HEAT+COOL are not both present. A selection with neither HEAT
// nor COOL — which matter.js's FeatureSelectionErrors refuses, HEAT and
// COOL being "AUTO, O.a+" (thermostat-cluster.element.ts) — or naming a
// feature the server does not serve (Setback, ScheduleConfiguration) or
// ThermostatSuggestions without Presets is refused with [ErrFeatures]; a
// MaxThermostatSuggestions below 5 too; a negative
// MinSetpointDeadBand with [ErrSetpoints], a preset configuration the
// write rules refuse — or a [tdef.PresetStore] or [SuggestionStore] that fails
// to load — with [ErrPresets], a schedule configuration with
// [ErrSchedules].
//
// Limits and initial setpoints go through [setpointState.reconcileInitial],
// so a configuration that breaks the setpoint rules is repaired where that is
// possible. New logs matter.thermostat.initial_setpoints_adjusted with the
// violation and every adjustment, and refuses with [ErrSetpoints] only when a
// violation remains. Mirrors matter.js 2fc8945be
// packages/node/src/behaviors/thermostat/ThermostatServer.ts:1474-1501
// (#reconcileInitialSetpoints, run from #setupValidations at :1056-1057,
// after the deadband is captured at :271-281); here the deadband is
// [ThermostatConfig.MinSetpointDeadBand] (the default without it), set before
// the reconcile.
func NewThermostat(cfg ThermostatConfig) (*ThermostatServer, error) {
	if err := versiondef.Check(cfg.Version, "thermo.ThermostatConfig"); err != nil {
		return nil, err
	}
	features, err := resolveFeatures(cfg.Features)
	if err != nil {
		return nil, err
	}
	inst, err := specserver.NewElements(tdef.Definition(cfg.Version), specserver.Selection{Features: uint32(features), Attributes: servedOptionalFor(cfg, features), Events: servedEvents(features)})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFeatures, err)
	}

	s := &ThermostatServer{
		profile:        cfg.Version,
		log:            cmp.Or(cfg.Logger, slog.Default()),
		features:       features,
		inst:           inst,
		sink:           cfg.Sink,
		localTempCalib: 0,
		occupied:       true,
		clk:            clock.Or(cfg.Clock),
		persist:        make(chan struct{}, 1),
	}
	s.suggestTime = suggestionTimeOf(cfg.SuggestionTime, s.clk)
	if err := s.initLocalTemperatureChange(cfg.LocalTemperatureChangeThreshold); err != nil {
		return nil, err
	}
	// Mirrors matter.js ThermostatServer.ts:271-277 at 2fc8945be: a deadband
	// above 127 is reset to the default, one below 0 refused.
	deadband := int8(defaultMinSetpointDeadBand)
	if d := cfg.MinSetpointDeadBand; d != nil {
		if *d < 0 {
			return nil, fmt.Errorf("%w: minSetpointDeadBand below 0", ErrSetpoints)
		}
		deadband = *d
	}
	s.setpoints = configuredSetpoints(cfg, features, deadband)
	s.initOccupancy(cfg.Occupied)
	if err := s.initOptional(cfg); err != nil {
		return nil, err
	}

	st := s.setpoints
	before := st
	violation, adjusted, err := st.reconcileInitial()
	if err != nil {
		return nil, err
	}
	var moved []contract.AttributeValue
	if violation != "" {
		moved = s.commitSetpoints(st)
		s.logger().Warn("matter.thermostat.initial_setpoints_adjusted",
			slog.String("violation", violation),
			slog.String("adjusted", adjustedText(adjusted)))
	}
	if features&tdef.FeaturePresets != 0 {
		if err := s.seedPresets(cfg); err != nil {
			return nil, err
		}
		if err := s.clearPresetMovedByReconcile(before, st); err != nil {
			return nil, err
		}
	}

	if features&tdef.FeatureMatterScheduleConfiguration != 0 {
		if err := s.seedSchedules(cfg); err != nil {
			return nil, err
		}
	}
	if features&tdef.FeatureThermostatSuggestions != 0 {
		if err := s.seedSuggestions(cfg); err != nil {
			return nil, err
		}
	}

	s.systemMode = defaultSystemMode(features)
	// A setpoint the initial reconcile moved is a change of the start; inferred
	// from matter.js's setpoint reactions, which are installed before the
	// initialization commits (ThermostatServer.ts:2134-2171 at 2fc8945be); no
	// matter.js test asserts these events.
	s.startupEvents = append(s.startupEvents, s.setpointEvents(moved)...)
	return s, nil
}

// configuredSetpoints are the setpoints and limits cfg states for features:
// a user limit left out is the absolute one. deadband is
// MinSetpointDeadBand, in 0.1 °C.
func configuredSetpoints(cfg ThermostatConfig, features tdef.Feature, deadband int8) setpointState {
	or := func(v *int16, def int16) int {
		if v != nil {
			def = *v
		}
		return int(def)
	}
	st := setpointState{def: tdef.Definition(cfg.Version), auto: features&tdef.FeatureAutoMode != 0, occ: features&tdef.FeatureOccupancy != 0}
	if st.auto {
		st.deadband = int(deadband) * 10
	}
	if features&tdef.FeatureHeating != 0 {
		st.heat = modeSetpoints{
			served: true,
			absMin: int(cfg.AbsMinHeatSetpointLimit), absMax: int(cfg.AbsMaxHeatSetpointLimit),
			min: or(cfg.MinHeatSetpointLimit, cfg.AbsMinHeatSetpointLimit), max: or(cfg.MaxHeatSetpointLimit, cfg.AbsMaxHeatSetpointLimit),
			occupied: int(cfg.InitialHeatingSetpoint),
		}
		if st.occ {
			st.heat.unoccupied = or(cfg.InitialUnoccupiedHeatingSetpoint, 2000)
		}
	}
	if features&tdef.FeatureCooling != 0 {
		st.cool = modeSetpoints{
			served: true,
			absMin: int(cfg.AbsMinCoolSetpointLimit), absMax: int(cfg.AbsMaxCoolSetpointLimit),
			min: or(cfg.MinCoolSetpointLimit, cfg.AbsMinCoolSetpointLimit), max: or(cfg.MaxCoolSetpointLimit, cfg.AbsMaxCoolSetpointLimit),
			occupied: int(cfg.InitialCoolingSetpoint),
		}
		if st.occ {
			st.cool.unoccupied = or(cfg.InitialUnoccupiedCoolingSetpoint, 2600)
		}
	}
	return st
}

// clearPresetMovedByReconcile clears the active preset when the initial
// reconcile moved a setpoint in effect (before to st). A setpoint in
// effect the initial reconcile moved clears the active preset: the
// reconcile's write is a direct change of that setpoint, whose $Changing
// reaction runs when the initialization pre-commits and leaves the preset
// (ThermostatServer.ts:1197-1204 at 2fc8945be,
// ThermostatServer.ts:753-773 at 2fc8945be; asserted by
// packages/node/test/behaviors/thermostat/ThermostatBehaviorTest.ts:152-167 at 2fc8945be,
// "clears the active preset when it adjusts a setpoint"). The clear is a
// change of the handle at the start, so its ActivePresetChange is queued
// with the start's other events — inferred from the
// activePresetHandle$Changed reaction (ThermostatServer.ts:2110-2118 at 2fc8945be);
// no matter.js test asserts that event.
func (s *ThermostatServer) clearPresetMovedByReconcile(before, st setpointState) error {
	unocc := !s.occupied
	if s.activePresetHandle == nil ||
		(*before.setpoint(true, unocc) == *st.setpoint(true, unocc) && *before.setpoint(false, unocc) == *st.setpoint(false, unocc)) {
		return nil
	}
	s.queueStartupEventLocked(tdef.EventActivePresetChange, activePresetChange(s.activePresetHandle, nil))
	s.activePresetHandle = nil
	if err := s.savePresets(context.Background(), s.presets, nil); err != nil { // no request: construction
		return fmt.Errorf("%w: %w", ErrPresets, err)
	}
	return nil
}

// defaultSystemMode is SystemMode's default: Auto with the AUTO feature,
// Heat with HEAT, Cool when COOL-only.
func defaultSystemMode(features tdef.Feature) tdef.SystemModeEnum {
	switch {
	case features&tdef.FeatureAutoMode != 0:
		return tdef.SystemModeAuto
	case features&tdef.FeatureHeating != 0:
		return tdef.SystemModeHeat
	default: // COOL-only; New refused a selection with neither
		return tdef.SystemModeCool
	}
}

// servedOptionalFor is [servedOptional] with the optional attributes the
// configuration asks for: TemperatureSetpointHold with its duration,
// ThermostatRunningState and the critical protections.
func servedOptionalFor(cfg ThermostatConfig, features tdef.Feature) []datatype.AttributeID {
	optional := servedOptional(features)
	if cfg.TemperatureSetpointHold != nil {
		optional = append(optional, tdef.AttrTemperatureSetpointHold, tdef.AttrTemperatureSetpointHoldDuration)
	}
	if cfg.ThermostatRunningState != nil {
		optional = append(optional, tdef.AttrThermostatRunningState)
	}
	if cfg.CriticalFreezeProtection != nil {
		optional = append(optional, tdef.AttrCriticalFreezeProtection)
	}
	if cfg.CriticalOverheatProtection != nil {
		optional = append(optional, tdef.AttrCriticalOverheatProtection)
	}
	return optional
}

// initOccupancy is matter.js #setupOccupancyIntegration
// (ThermostatServer.ts:1033-1044 at 2fc8945be) for a thermostat without an
// OccupancySensing endpoint: externallyMeasuredOccupancy, else occupied.
func (s *ThermostatServer) initOccupancy(occupied *bool) {
	if s.features&tdef.FeatureOccupancy == 0 {
		return
	}
	if occupied == nil {
		s.logger().Warn("matter.thermostat.occupancy_unset",
			slog.String("reason", "no OccupancySensing on the endpoint and no occupancy from the host"))
		return
	}
	s.occupied = *occupied
}

// initOptional takes the initial critical protections, and the initial
// TemperatureSetpointHold and ThermostatRunningState, each checked against its type
// (TemperatureSetpointHoldEnum, RelayStateBitmap). The hold's duration
// starts null: matter.js's #setupThermostatLogic initialises
// temperatureSetpointHoldDuration to null when temperatureSetpointHold is
// present (ThermostatServer.ts:851-855 at 2fc8945be), which makes it a
// served attribute (packages/node/src/behavior/cluster/ValidatedElements.ts:252:
// an attribute is implemented when its state is not undefined).
func (s *ThermostatServer) initOptional(cfg ThermostatConfig) error {
	if on := cfg.CriticalFreezeProtection; on != nil {
		s.freezeProtection = new(*on)
	}
	if on := cfg.CriticalOverheatProtection; on != nil {
		s.overheatProtection = new(*on)
	}
	if h := cfg.TemperatureSetpointHold; h != nil {
		if _, err := s.inst.CheckSet(tdef.AttrTemperatureSetpointHold, uint8(*h), specserver.LocalRead(s)); err != nil {
			return fmt.Errorf("thermo: TemperatureSetpointHold %d: %w", *h, err)
		}
		s.hold = *h
	}
	if r := cfg.ThermostatRunningState; r != nil {
		if _, err := s.inst.CheckSet(tdef.AttrThermostatRunningState, uint16(*r), specserver.LocalRead(s)); err != nil {
			return fmt.Errorf("thermo: ThermostatRunningState 0x%04X: %w", uint16(*r), err)
		}
		s.runningState = *r
	}
	return nil
}

// servedOptional lists the optional attributes the server serves for a
// selection: the absolute and user setpoint limits of each of HEAT and
// COOL ("[HEAT]" / "[COOL]"), LocalTemperatureCalibration without LTNE
// ("[!LTNE]").
func servedOptional(features tdef.Feature) []datatype.AttributeID {
	var out []datatype.AttributeID
	if features&tdef.FeatureHeating != 0 {
		out = append(out, tdef.AttrAbsMinHeatSetpointLimit, tdef.AttrAbsMaxHeatSetpointLimit,
			tdef.AttrMinHeatSetpointLimit, tdef.AttrMaxHeatSetpointLimit)
	}
	if features&tdef.FeatureCooling != 0 {
		out = append(out, tdef.AttrAbsMinCoolSetpointLimit, tdef.AttrAbsMaxCoolSetpointLimit,
			tdef.AttrMinCoolSetpointLimit, tdef.AttrMaxCoolSetpointLimit)
	}
	if features&tdef.FeatureLocalTemperatureNotExposed == 0 {
		out = append(out, tdef.AttrLocalTemperatureCalibration)
	}
	return out
}

// SetLocalTemperature updates the LocalTemperature attribute (quality X —
// nullable). Pass nil to set null (sensor unavailable). With LTNE the
// value is kept for the server's own use and the attribute reads null
// (ThermostatServer.ts:990-993 at 2fc8945be). The value is
// stored as given — no calibration, no range check, no log. A changed value is
// told to the change listeners and reported to the subscribers, as the host's
// change ([contract.OriginHostSet]); one that LTNE hides is neither. With TEVT a
// changed value emits LocalTemperatureChange (events.go). A host that reports what its sensor
// measured calls [ThermostatServer.SetMeasuredTemperature], which applies
// LocalTemperatureCalibration. It refuses nothing; the error is the
// host setters' one shape.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and its follow-on work (the change listeners, the events, a re-evaluation
// it arms) sees the entered context. It is not abortable.
func (s *ThermostatServer) SetLocalTemperature(ctx context.Context, t *int16) error {
	ctx = hostcall.Enter(ctx)
	if t != nil {
		t = new(*t) // the host keeps its variable
	}
	defer s.changes.PauseChanges()()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteStore(ctx, s.changes.Locked(&s.mu), contract.OriginHostSet, localTemperatureAttrs, func() { s.localTemp = t })
	return nil
}

// SetMeasuredTemperature reports what the host's sensor measured, in
// 0.01 °C: a non-null value is calibrated — LocalTemperatureCalibration,
// in 0.1 °C, times 10 is added — and stored as LocalTemperature, which
// reads null with LTNE while the server keeps the value; nil sets
// LocalTemperature to null. A calibrated value outside int16 is not
// stored ([specserver.ErrInvalidValue]). Otherwise it is
// [ThermostatServer.SetLocalTemperature] of the calibrated value.
//
// Mirrors matter.js ThermostatServer's external measurement input
// (externalMeasuredIndoorTemperature, packages/node/src/behaviors/
// thermostat/ThermostatServer.ts:971-975 at 2fc8945be) and its handler
// #handleMeasuredTemperatureChange (:985-1001): the calibration added to a
// non-null value (:986-988), the attribute written unless
// LocalTemperatureNotExposed (:990-993; the guard :991), a null
// measurement setting the attribute null (:992) and leaving the internal
// value (:997). The internal value that handler keeps beside the attribute
// (:996-1000) feeds matter.js's automatic mode handling, which this server does
// not implement, so the server keeps none apart from the attribute.
//
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetMeasuredTemperature(ctx context.Context, t *int16) error {
	ctx = hostcall.Enter(ctx)
	if t == nil {
		return s.SetLocalTemperature(ctx, nil)
	}
	s.mu.RLock()
	calib := s.localTempCalib
	s.mu.RUnlock()
	v := int32(*t) + int32(calib)*10
	if v < math.MinInt16 || v > math.MaxInt16 {
		return fmt.Errorf("%w: thermo: measured temperature %d calibrates to %d, outside int16", specserver.ErrInvalidValue, *t, v)
	}
	c := int16(v)
	return s.SetLocalTemperature(ctx, &c)
}

// SetSystemMode records a SystemMode the device took on itself: stored and
// reported through the change notifier, without the Sink. A mode the
// definition does not admit for the selection (Auto without AUTO, Heat or
// EmergencyHeat without HEAT, Cool or Precooling without COOL —
// thermostat-cluster.element.ts SystemModeEnum) cannot be served: it is
// refused with [specserver.ErrInvalidValue] and the stored mode kept.
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetSystemMode(ctx context.Context, m tdef.SystemModeEnum) error {
	ctx = hostcall.Enter(ctx)
	if _, err := s.inst.ValidateWrite(tdef.AttrSystemMode, uint8(m), nil); err != nil {
		return fmt.Errorf("%w: thermo: SystemMode %d: %w", specserver.ErrInvalidValue, m, err)
	}
	defer s.changes.PauseChanges()()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noteStore(ctx, s.changes.Locked(&s.mu), contract.OriginHostSet, systemModeAttrs, func() { s.storeSystemModeLocked(m) })
	return nil
}

// SetTemperatureSetpointHold records a TemperatureSetpointHold the device
// took on itself — a manual change on the device holds the setpoint, the
// next program step resumes the schedule: stored and reported through the
// change notifier, without the Sink. A server that does not serve the
// hold ([ThermostatConfig.TemperatureSetpointHold] nil), or a value
// outside TemperatureSetpointHoldEnum, changes nothing and is the error
// ([specserver.ErrNotServed], [specserver.ErrInvalidValue]).
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetTemperatureSetpointHold(ctx context.Context, h tdef.TemperatureSetpointHoldEnum) error {
	ctx = hostcall.Enter(ctx)
	if _, err := s.inst.CheckSet(tdef.AttrTemperatureSetpointHold, uint8(h), specserver.LocalRead(s)); err != nil {
		return fmt.Errorf("thermo: TemperatureSetpointHold %d: %w", h, err)
	}
	defer s.changes.PauseChanges()()
	if s.store(ctx, nil, contract.OriginHostSet, tdef.AttrTemperatureSetpointHold, func() { s.hold = h }) {
		s.scheduleSuggestionReevaluation(ctx)
	}
	return nil
}

// SetThermostatRunningState records the relays the device runs right now
// (RelayStateBitmap: bit 0 Heat, 1 Cool, 2 Fan, 3-6 the second and third
// stages): stored and reported through the change notifier. The
// attribute is read-only to a controller. A server that does not serve it
// ([ThermostatConfig.ThermostatRunningState] nil), or a bitmap with a bit
// RelayStateBitmap does not define, changes nothing and is the error
// ([specserver.ErrNotServed], [specserver.ErrInvalidValue]).
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetThermostatRunningState(ctx context.Context, r tdef.RelayStateBitmap) error {
	ctx = hostcall.Enter(ctx)
	if _, err := s.inst.CheckSet(tdef.AttrThermostatRunningState, uint16(r), specserver.LocalRead(s)); err != nil {
		return fmt.Errorf("thermo: ThermostatRunningState 0x%X: %w", uint16(r), err)
	}
	defer s.changes.PauseChanges()()
	s.store(ctx, nil, contract.OriginHostSet, tdef.AttrThermostatRunningState, func() { s.runningState = r })
	return nil
}

// SetOccupiedHeatingSetpoint records an OccupiedHeatingSetpoint the device
// took on itself: stored and reported through the change notifier,
// without the Sink. It runs the reconcile a write runs (matter.js
// #reconcileSetpoints on occupiedHeatingSetpoint$Changing), so the
// cooling setpoint may move with it and is reported too. It is not
// refused for its limits: a value outside the effective heating limits is
// clamped to them and logged. A server without HEAT
// ([specserver.ErrNotServed]), or a value the reconcile cannot fit
// ([ErrSetpoints]), changes nothing and is the error.
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetOccupiedHeatingSetpoint(ctx context.Context, v int16) error {
	return s.setInboundSetpoint(hostcall.Enter(ctx), true, v)
}

// SetOccupiedCoolingSetpoint is [ThermostatServer.SetOccupiedHeatingSetpoint]
// for OccupiedCoolingSetpoint (COOL). ctx is the host's, entered as
// [ThermostatServer.SetLocalTemperature] enters it.
func (s *ThermostatServer) SetOccupiedCoolingSetpoint(ctx context.Context, v int16) error {
	return s.setInboundSetpoint(hostcall.Enter(ctx), false, v)
}

// setInboundSetpoint is the two occupied setpoint setters; ctx is the
// entered host context.
func (s *ThermostatServer) setInboundSetpoint(ctx context.Context, heat bool, v int16) error {
	id, feature, name := tdef.AttrOccupiedCoolingSetpoint, tdef.FeatureCooling, "occupied_cooling_setpoint"
	if heat {
		id, feature, name = tdef.AttrOccupiedHeatingSetpoint, tdef.FeatureHeating, "occupied_heating_setpoint"
	}
	if s.features&feature == 0 {
		return fmt.Errorf("%w: thermo: %s without its feature", specserver.ErrNotServed, name)
	}
	// Told at the end: the cleared preset does not wait for a listener of the
	// setpoint.
	defer s.changes.PauseChanges()()
	s.mu.Lock()
	st := s.setpoints
	lo, hi := st.mode(heat).effectiveLimits()
	n := min(max(int(v), lo), hi)
	*st.at(id) = n
	err := st.reconcile(id)
	changed := err == nil && s.noteSetpoints(ctx, s.changes.Locked(&s.mu), contract.OriginHostSet, s.commitSetpoints(st))
	s.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: thermo: %s %d: %w", ErrSetpoints, name, v, err)
	}
	if n != int(v) {
		s.logger().Warn("matter.thermostat.inbound_setpoint_clamped",
			slog.String("attribute", name), slog.Int("value", int(v)), slog.Int("stored", n),
			slog.Int("min", lo), slog.Int("max", hi))
	}
	// A local change of an occupied setpoint is a direct one: it ends the
	// active preset (ThermostatServer.ts:748-773, :1188-1204 at 2fc8945be);
	// changed is false unless the written setpoint itself moved, so a
	// companion the reconcile moved never ends it on its own.
	if changed && s.clearActivePresetOnDirectWrite(ctx, nil, false) {
		s.scheduleSuggestionReevaluation(ctx)
	}
	return nil
}

// sinkError maps a Sink refusal onto the answer: an error naming its
// status by type ([specserver.CarriesStatus] — a host's contract.StatusError or
// an im.StatusCodeError) passes through as is, any other answers FAILURE.
func sinkError(what string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "thermo: %s refused: %w", what, err)
}

// readPlain is MatterRead's read with no request behind it. An attribute the
// selection does not serve returns (nil, false) — the IM dispatcher
// handles the UnsupportedAttribute response.
func (s *ThermostatServer) readPlain(attrID datatype.AttributeID) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.readLocked(attrID)
}

// valueLocked is the value a read answers attrID with, nil for one the server
// does not serve. A list is a copy. The caller holds s.mu.
func (s *ThermostatServer) valueLocked(attrID datatype.AttributeID) any {
	v, _ := s.readLocked(attrID)
	return v
}

// noteStore runs set in hold, the caller's hold of s.mu, and queues there the
// change of the attributes of ids it moved, from origin, and the events of what
// it moved behind it. It reports whether one of ids changed.
func (s *ThermostatServer) noteStore(ctx context.Context, hold *cluster.Storing, origin contract.Origin, ids []datatype.AttributeID, set func()) bool {
	before, was := changetx.Snapshot(ids, s.valueLocked), s.eventStateLocked()
	set()
	changed := changetx.Changed(before, s.valueLocked)
	hold.NotifyValues(ctx, origin, changed)
	s.thenEmit(ctx, hold, s.changeEventsLocked(ctx, was, s.eventStateLocked()))
	return len(changed) > 0
}

// store is [ThermostatServer.noteStore] of attrID alone in a hold of its own, as
// a part of the host set tx collects, nil outside one. It tells nothing: the
// caller does, whose pause ends once it holds no queue.
func (s *ThermostatServer) store(ctx context.Context, tx *changetx.Tx, origin contract.Origin, attrID datatype.AttributeID, set func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noteStore(ctx, changetx.Or(tx, &s.changes).Locked(&s.mu), origin, []datatype.AttributeID{attrID}, set)
}

// command takes the queue of the controller's changes ([ThermostatServer.op])
// and returns its end, which lets go of the queue and then tells what was stored
// meanwhile, so that a listener may command the server; a host's port in between
// holds back nobody else's change ([cluster.AttributeChanges.CallPort]). The host's inbound
// setters pause the changes too: one of its ports may be what calls them, from
// inside a command, and they save the presets under persist.
func (s *ThermostatServer) command() (end func()) {
	s.op.Lock()
	resume := s.changes.PauseChanges()
	return func() {
		s.op.Unlock()
		resume()
	}
}

// localTemperatureAttrs is LocalTemperature, as the host's setters store it.
var localTemperatureAttrs = []datatype.AttributeID{tdef.AttrLocalTemperature}

// systemModeAttrs are SystemMode and the attribute that follows it.
var systemModeAttrs = []datatype.AttributeID{tdef.AttrSystemMode, tdef.AttrThermostatRunningMode}

// storeSystemModeLocked stores mode, and ThermostatRunningMode with it when mode
// is another one; the caller holds s.mu.
func (s *ThermostatServer) storeSystemModeLocked(mode tdef.SystemModeEnum) {
	if s.systemMode != mode {
		s.systemMode = mode
		s.followSystemModeLocked(mode)
	}
}

// readLocked is [ThermostatServer.MatterRead] for a caller holding s.mu.
func (s *ThermostatServer) readLocked(attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	if v, ok := s.readOptionalLocked(attrID); ok {
		return v, true
	}
	if _, ok := setpointRoles[attrID]; ok {
		return wireSetpoint(*s.setpoints.at(attrID)), true
	}
	switch attrID {
	case tdef.AttrLocalTemperature:
		if s.localTemp == nil || s.features&tdef.FeatureLocalTemperatureNotExposed != 0 {
			// nullable quality X: null value, attribute present. With
			// LTNE the attribute stays null whatever the host reports.
			// Mirrors matter.js
			// packages/node/src/behaviors/thermostat/ThermostatServer.ts:990-993
			// at 2fc8945be.
			return nil, true
		}
		return *s.localTemp, true
	case tdef.AttrLocalTemperatureCalibration:
		// The stored form of an int8 attribute, as the veto hears it; the field
		// is int16 for the sums it takes part in.
		return int8(s.localTempCalib), true //nolint:gosec // an int8 per the definition and every setter
	case tdef.AttrMinSetpointDeadBand:
		return int8(s.setpoints.deadband / 10), true //nolint:gosec // an int8 configured, served with AUTO only
	case tdef.AttrOccupancy:
		// OccupancyBitmap: bit 0 Occupied.
		if s.occupied {
			return uint8(1), true
		}
		return uint8(0), true
	case tdef.AttrPresetTypes:
		return spec.List[tdef.PresetTypeStruct](slices.Clone(s.presetTypes)), true
	case tdef.AttrNumberOfPresets:
		return s.numberOfPresets, true
	case tdef.AttrActivePresetHandle:
		if s.activePresetHandle == nil {
			return nil, true
		}
		return bytes.Clone(s.activePresetHandle), true
	case tdef.AttrPresets:
		return spec.List[tdef.PresetStruct](deepcopy.Each(s.presets)), true
	case tdef.AttrThermostatRunningMode:
		return uint8(s.runningMode), true
	case tdef.AttrControlSequenceOfOperation:
		// Mandatory (M conformance). Derived from the supported modes:
		// 4=CoolingAndHeating, 2=HeatingOnly, 0=CoolingOnly. The value
		// follows the device's immutable HEAT/COOL capability; a write is
		// accepted and ignored, as the specification and matter.js have it
		// (see MatterWrite). Being immutable it is (correctly) not in
		// The description's Reportable.
		return controlSequenceOfOperation(s.features), true
	default: // tdef.AttrSystemMode, the last served attribute
		return uint8(s.systemMode), true
	}
}

// readOptionalLocked reads the hold, its duration, the running state, the
// critical protections and
// the MSCH attributes; false for any other attribute. The caller holds
// s.mu and checked that the attribute is served.
func (s *ThermostatServer) readOptionalLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case tdef.AttrTemperatureSetpointHold:
		return uint8(s.hold), true
	case tdef.AttrTemperatureSetpointHoldDuration:
		if s.holdDuration == nil {
			return nil, true
		}
		return *s.holdDuration, true
	case tdef.AttrThermostatRunningState:
		return uint16(s.runningState), true
	case tdef.AttrCriticalFreezeProtection:
		return *s.freezeProtection, true
	case tdef.AttrCriticalOverheatProtection:
		return *s.overheatProtection, true
	case tdef.AttrScheduleTypes:
		return spec.List[tdef.ScheduleTypeStruct](slices.Clone(s.scheduleTypes)), true
	case tdef.AttrNumberOfSchedules:
		return s.numberOfSchedules, true
	case tdef.AttrNumberOfScheduleTransitions:
		return s.numberOfScheduleTransitions, true
	case tdef.AttrNumberOfScheduleTransitionPerDay:
		if s.transitionsPerDay == nil {
			return nil, true
		}
		return *s.transitionsPerDay, true
	case tdef.AttrActiveScheduleHandle:
		if s.activeScheduleHandle == nil {
			return nil, true
		}
		return bytes.Clone(s.activeScheduleHandle), true
	case tdef.AttrSchedules:
		return spec.List[tdef.ScheduleStruct](deepcopy.Each(s.schedules)), true
	}
	return s.readSuggestionLocked(attrID)
}

// readScoped is MatterRead's read by its reader for the two
// attributes whose value depends on the reader: Presets and Schedules,
// which the peer holding an atomic write of them reads as it staged them —
// matter.js's Presets and Schedules getters (ThermostatServer.ts:3169-3195,
// :3217-3243 at 2fc8945be). Every other attribute falls through to
// [ThermostatServer.MatterRead].
func (s *ThermostatServer) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if (attrID != tdef.AttrPresets && attrID != tdef.AttrSchedules) || !s.inst.Serves(attrID) {
		return nil, false
	}
	staged := s.stagedByPeer(ctx, attrID)
	switch {
	case attrID == tdef.AttrPresets && staged.presets != nil:
		return spec.List[tdef.PresetStruct](deepcopy.Each(staged.presets)), true
	case attrID == tdef.AttrSchedules && staged.schedules != nil:
		return spec.List[tdef.ScheduleStruct](deepcopy.Each(staged.schedules)), true
	}
	return s.readPlain(attrID)
}

// MatterRead implements [contract.ClusterServer]: the read of
// [ThermostatServer.readScoped] for a reader its value depends on, and
// [ThermostatServer.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (s *ThermostatServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, s.profile, s.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return s.readPlain(attrID)
}

// answers reports whether the server reads stored — a written value in its
// stored form — for attrID: the comparison in front of the host's veto.
func (s *ThermostatServer) answers(attrID datatype.AttributeID, stored any) bool {
	cur, ok := s.readPlain(attrID)
	if !ok || cur == nil || stored == nil {
		return ok && cur == nil && stored == nil
	}
	c, ok := spec.Convert(cur, reflect.TypeOf(stored))
	return ok && reflect.DeepEqual(c.Interface(), stored)
}

// writeChanged applies the write, changed when it moved an
// attribute — the comparisons that decide the change report. A staged
// Presets or Schedules write and an ignored write change nothing.
func (s *ThermostatServer) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return false, err
	}
	// The host's veto hears a change only: a write of the value the server
	// answers reaches no veto ([specserver.WriteVeto.Check]); the write goes on
	// as before and changes nothing.
	if stored := spec.Stored(tdef.Definition(s.profile).Attribute(attrID).Type, v); !s.answers(attrID, stored) {
		if err := s.veto.Check(ctx, attrID, stored); err != nil {
			return false, err
		}
	}
	// Presets and Schedules are staged in their atomic write; the
	// attribute changes when the write commits, through its command.
	switch attrID {
	case tdef.AttrPresets:
		return false, s.writePresets(ctx, v)
	case tdef.AttrSchedules:
		return false, s.writeSchedules(ctx, v)
	}
	if hostcall.InCommand(ctx, s) {
		return false, ErrInCommand
	}
	defer s.command()()
	switch attrID {
	case tdef.AttrOccupiedHeatingSetpoint, tdef.AttrOccupiedCoolingSetpoint,
		tdef.AttrUnoccupiedHeatingSetpoint, tdef.AttrUnoccupiedCoolingSetpoint,
		tdef.AttrMinHeatSetpointLimit, tdef.AttrMaxHeatSetpointLimit,
		tdef.AttrMinCoolSetpointLimit, tdef.AttrMaxCoolSetpointLimit:
		n, _ := v.(int64) // an int16 per ValidateWrite
		// The written attribute and what the reconcile moved besides it
		// reach the listeners from the write, as matter.js emits each
		// <setpoint>$Changed on the commit of the write's transaction
		// (queued with the write's session, Datasource.ts:1702-1708,
		// emitted by postCommit, :1510-1525, at 2fc8945be). The
		// subscriber's report of the written attribute is the write
		// path's as well; a subscription reports it once.
		return s.writeSetpoint(ctx, attrID, int(n))
	case tdef.AttrControlSequenceOfOperation:
		// A write is accepted and changes nothing, which Application Cluster
		// §4.3.11.21 asks for the sake of older thermostats: matter.js ThermostatServer.ts
		// #ensureControlSequenceOfOperationNotWritable accepts the write
		// and reverts it (TC-TSTAT-2.2 step 12). The definition checked the
		// enum.
		return false, nil
	case tdef.AttrMinSetpointDeadBand:
		// Likewise optionally writable and silently ignored (matter.js
		// #ensureMinSetpointDeadBandNotWritable); the definition checked
		// "0 to 12.7°C" (0 to 127).
		return false, nil
	case tdef.AttrLocalTemperatureCalibration:
		// "RW VM", plain state in matter.js.
		n, _ := v.(int64) // an int8 per ValidateWrite
		calib := int16(n) //nolint:gosec // an int8 per ValidateWrite
		return s.store(ctx, nil, contract.OriginControllerWrite, attrID, func() { s.localTempCalib = calib }), nil
	case tdef.AttrTemperatureSetpointHold:
		n, _ := v.(uint64)                                           // an enum8 per ValidateWrite
		return s.writeHold(ctx, tdef.TemperatureSetpointHoldEnum(n)) //nolint:gosec // an enum8 per ValidateWrite
	case tdef.AttrTemperatureSetpointHoldDuration:
		// "RW VM", plain state in matter.js, with no hold timer (its
		// reaction is commented out, ThermostatServer.ts:867-872 at
		// 2fc8945be); the definition checked "max 1440" and null.
		var d *uint16
		if n, ok := v.(uint64); ok {
			m := uint16(n) //nolint:gosec // a uint16 per ValidateWrite
			d = &m
		}
		return s.store(ctx, nil, contract.OriginControllerWrite, attrID, func() { s.holdDuration = d }), nil
	default: // tdef.AttrSystemMode, the last writable attribute
		n, _ := v.(uint64)                                    // an enum8 per ValidateWrite, its conformance checked
		return s.writeSystemMode(ctx, tdef.SystemModeEnum(n)) //nolint:gosec // an enum8 per ValidateWrite
	}
}

// MatterWrite handles writable attributes (setpoints, setpoint limits,
// LocalTemperatureCalibration, SystemMode, and the two optionally writable
// ones it ignores). The definition checks every write first (matter.js
// AttributeWriteResponse + ValueValidator): an attribute the selection does
// not serve is UNSUPPORTED_ATTRIBUTE, a read-only one UNSUPPORTED_WRITE, a
// value outside its type, its constraint or its enum's conformant values
// CONSTRAINT_ERROR. The rules beyond it are the server's. With a
// [Sink], a SystemMode or occupied-setpoint write reaches it after all of
// that and before anything is stored ([Sink] has the answer to a refusal).
//
// It names the written attribute when [ThermostatServer.writeChanged] reports a change.
func (s *ThermostatServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := s.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// writePresets is a controller's write of Presets: outside the local
// actor and a command, the Presets setter hands it to the atomic write
// that holds the attribute (matter.js ThermostatServer.ts:3197-3212 at
// 2fc8945be, AtomicWriteHandler.writeAttribute), which validates it against
// the stored presets — presets$AtomicChanging, #validatePresetWriteRequest
// (:1744-1746) — and stages it. A list arrives element by element (the
// REPLACE-ALL, then one append each): every step is validated and staged,
// and the dispatcher appends to what the peer staged
// ([ThermostatServer.MatterRead]).
func (s *ThermostatServer) writePresets(ctx context.Context, v any) error {
	presets, err := presetsValue(v)
	if err != nil {
		return err
	}
	presets = deepcopy.Each(presets)
	st, err := s.heldByPeer(ctx, tdef.AttrPresets, contract.StatusBusy)
	if err != nil {
		return err
	}
	s.mu.RLock()
	old, rules := s.presets, s.presetRules()
	s.mu.RUnlock()
	if err := rules.validatePresetWrite(presets, old, false); err != nil {
		return err
	}
	st.stagePresets(presets)
	return nil
}

// writeSystemMode applies a SystemMode the definition admitted for the
// selection: Auto needs AUTO, Cool and Precooling "[COOL]", Heat and
// EmergencyHeat "[HEAT]" (thermostat-cluster.element.ts SystemModeEnum).
// That covers matter.js ThermostatServer.ts #assertSystemModeChanging too:
// CoolingOnly forbids Heat and EmergencyHeat, HeatingOnly Cool and
// Precooling, and controlSequenceOfOperation derives CoolingOnly exactly
// without HEAT and HeatingOnly exactly without COOL — the reheat sequences
// and CoolingAndHeating (which forbids nothing) aside, which it never
// derives or which forbid nothing the enum allows.
//
// With a [Sink] the mode goes to the host first (matter.js
// systemMode$Changing, ThermostatServer.ts:1088 at 2fc8945be, runs before
// the state changes); a refusal stores nothing. The Sink runs without
// s.mu; once it consented the mode is stored over whatever
// [ThermostatServer.SetSystemMode] stored meanwhile. The caller holds
// s.op.
func (s *ThermostatServer) writeSystemMode(ctx context.Context, v tdef.SystemModeEnum) (changed bool, err error) {
	// Mirrors matter.js packages/node/src/behavior/state/managed/Datasource.ts:1692-1697
	// (#noteIfChanged: isDeepEqual notes no change for an unchanged value
	// on commit) and :1399-1409 with :1614-1617 ($Changing only for
	// changed fields) at 2fc8945be: an unchanged mode is no change, and
	// the Sink is not called.
	s.mu.RLock()
	same := s.systemMode == v
	s.mu.RUnlock()
	if same {
		return false, nil
	}
	if s.sink != nil {
		if err := s.inCall(ctx, func(ctx context.Context) error { return s.sink.SetSystemMode(ctx, v) }); err != nil {
			return false, sinkError(fmt.Sprintf("SystemMode %d", v), err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hold := s.changes.Locked(&s.mu)
	changed = s.noteStore(ctx, hold, contract.OriginControllerWrite, systemModeAttrs[:1], func() { s.systemMode = v })
	// The running mode follows a change of the mode alone: one the Sink reported
	// through SetSystemMode has been followed already. matter.js sets it as a
	// local actor (asLocalActor, ThermostatServer.ts:1655 at 2fc8945be).
	if changed {
		s.noteStore(ctx, hold, contract.OriginHostSet, systemModeAttrs[1:], func() { s.followSystemModeLocked(v) })
	}
	return changed, nil
}

// writeHold applies a TemperatureSetpointHold the definition admitted. With
// a [Sink] the hold goes to the host first; a refusal stores nothing and
// answers as [Sink] describes. An unchanged hold is no change and does not
// call the Sink (Datasource.ts:1692-1697 at 2fc8945be, as for SystemMode).
// matter.js stores the value only (ThermostatServer.ts:867 at 2fc8945be);
// the Sink call is this module's. The caller holds s.op.
func (s *ThermostatServer) writeHold(ctx context.Context, v tdef.TemperatureSetpointHoldEnum) (changed bool, err error) {
	s.mu.RLock()
	same := s.hold == v
	s.mu.RUnlock()
	if same {
		return false, nil
	}
	if s.sink != nil {
		if err := s.inCall(ctx, func(ctx context.Context) error { return s.sink.SetTemperatureSetpointHold(ctx, v) }); err != nil {
			return false, sinkError(fmt.Sprintf("TemperatureSetpointHold %d", v), err)
		}
	}
	changed = s.store(ctx, nil, contract.OriginControllerWrite, tdef.AttrTemperatureSetpointHold, func() { s.hold = v })
	// A hold keeps the thermostat off its current suggestion (suggestions.go).
	s.reevaluateSuggestions(contract.WithOrigin(ctx, contract.OriginControllerWrite), nil)
	return changed, nil
}

// writeSetpoint writes an occupied setpoint or a user setpoint limit and
// reconciles the rest, as matter.js ThermostatServer does on
// occupied*Setpoint$Changing (#assertSetpointWithinLimits, then
// #reconcileSetpoints) and on the limits' $Changing
// (#assertLimitWithinAbs, then #reconcileSetpoints). It reports whether the
// write changed an attribute: the written one, or what the reconcile moved
// besides it.
//
// An occupied setpoint goes to the [Sink] after the assert and the
// reconcile, with what the reconcile would move, and before anything is
// stored (matter.js occupied*Setpoint$Changing, ThermostatServer.ts:1068-1075
// at 2fc8945be: the assert and the reconcile run before the state
// changes). A limit does not: limits are configuration. The Sink runs
// without s.mu; afterwards the value goes onto the state as it is then
// and the reconcile runs on that ([Sink] describes the rule). The caller
// holds s.op.
func (s *ThermostatServer) writeSetpoint(ctx context.Context, attrID datatype.AttributeID, v int) (changed bool, err error) {
	role := setpointRoles[attrID]
	unoccupied := role.kind == unoccupiedSetpoint
	s.mu.Lock()
	// Served only with its feature, per ValidateWrite.
	cur := s.setpoints
	// Mirrors matter.js packages/node/src/behavior/state/managed/Datasource.ts:1399-1409
	// with :1614-1617, and :1692-1697, at 2fc8945be: an occupied setpoint
	// equal to the stored one is no change — no $Changing, so neither the
	// assert nor the Sink.
	if role.setpoint() && v == *cur.at(attrID) {
		s.mu.Unlock()
		return false, nil
	}
	st := cur
	if !role.setpoint() {
		if err := st.assertLimitWithinAbs(role.heat, v); err != nil {
			s.mu.Unlock()
			return false, err
		}
	} else if err := st.assertSetpointWithinLimits(role.heat, unoccupied, v); err != nil {
		s.mu.Unlock()
		return false, err
	}
	*st.at(attrID) = v
	if err := st.reconcile(attrID); err != nil {
		s.mu.Unlock()
		return false, err
	}
	if !role.setpoint() || s.sink == nil {
		// No port call: computed and stored under one hold of s.mu, so an
		// inbound setter cannot land in between.
		changed = s.noteSetpoints(ctx, s.changes.Locked(&s.mu), contract.OriginControllerWrite, s.commitSetpoints(st))
		s.mu.Unlock()
		if role.setpoint() && s.clearActivePresetOnDirectWrite(ctx, nil, unoccupied) {
			s.reevaluateSuggestions(ctx, nil)
		}
		// Not for a setpoint that moved because a limit was written. Mirrors
		// matter.js
		// packages/node/src/behaviors/thermostat/ThermostatServer.ts:748-773
		// at 2fc8945be (#leavePresetOnSetpointWrite skips a value
		// #noteReconciledSetpoints recorded, :1431-1466).
		return changed, nil
	}
	// The Sink hears the value the server will store: the written
	// setpoint after the reconcile, not the value the controller wrote.
	// Within the limits the assert admitted the reconcile never moves it
	// (moving it needs v + deadband above MaxCool or v - deadband below
	// MinHeat, which the deadband between the user limits rules out), so
	// in practice the two are equal; the rule is the one the Sink states.
	primary := *st.at(attrID)
	saw := withoutChange(setpointDiff(cur, st), attrID)
	s.mu.Unlock()

	if err := s.inCall(ctx, func(ctx context.Context) error {
		return s.sink.SetSetpoint(ctx, attrID, wireSetpoint(primary), saw)
	}); err != nil {
		return false, sinkError(fmt.Sprintf("setpoint 0x%04X = %d", attrID, primary), err)
	}

	s.mu.Lock()
	// The state as it is now: an inbound setter may have moved a setpoint
	// while the Sink ran. The consented value goes onto it and the
	// reconcile computes the companions afresh; the limits cannot have
	// moved (only writes change them, and writes wait in s.op).
	// The re-run starts from the value the Sink consented to; should it
	// move that value too, the recomputed one is stored and logged with
	// the companions — the host's own state is the truth.
	now := s.setpoints
	next := now
	*next.at(attrID) = primary
	if err := next.reconcile(attrID); err != nil {
		// The written value passed the same limits before the Sink ran, so
		// the reconcile fits it on any setpoint the setters can store;
		// should it not, the state the Sink consented to is stored.
		s.logger().WarnContext(ctx, "matter.thermostat.sink_reconcile_failed",
			slog.Uint64("attribute", uint64(attrID)), slog.Int("value", primary), slog.String("reason", err.Error()))
		next = st
	}
	if moved := companionsMoved(attrID, st, next, saw, withoutChange(setpointDiff(now, next), attrID)); len(moved) > 0 {
		attrs := make([]any, 0, len(moved)+2)
		attrs = append(attrs, slog.Uint64("attribute", uint64(attrID)), slog.Int("value", primary))
		for _, c := range moved {
			attrs = append(attrs, slog.Int(fmt.Sprintf("0x%04X", c.AttrID), int(c.Value)))
		}
		s.logger().WarnContext(ctx, "matter.thermostat.sink_companions_moved", attrs...)
	}
	changed = s.noteSetpoints(ctx, s.changes.Locked(&s.mu), contract.OriginControllerWrite, s.commitSetpoints(next))
	s.mu.Unlock()
	if s.clearActivePresetOnDirectWrite(ctx, nil, unoccupied) {
		s.reevaluateSuggestions(ctx, nil)
	}
	return changed, nil
}

// withoutChange drops attrID's entry from changes.
func withoutChange(changes []tdef.SetpointChange, attrID datatype.AttributeID) []tdef.SetpointChange {
	var out []tdef.SetpointChange
	for _, c := range changes {
		if c.AttrID != attrID {
			out = append(out, c)
		}
	}
	return out
}

// companionsMoved lists, with the value that will be stored, the written
// setpoint (attrID) and every companion — one the Sink was told about
// (saw) or one the reconcile moves on the re-read state (recomputed) —
// whose stored value differs from the one the Sink's call assumed (st). A
// host that echoed a companion makes no difference; one that stored
// another value does.
func companionsMoved(attrID datatype.AttributeID, st, next setpointState, saw, recomputed []tdef.SetpointChange) []tdef.SetpointChange {
	named := map[datatype.AttributeID]bool{attrID: true}
	for _, c := range saw {
		named[c.AttrID] = true
	}
	for _, c := range recomputed {
		named[c.AttrID] = true
	}
	var out []tdef.SetpointChange
	for _, c := range setpointDiff(st, next) {
		if named[c.AttrID] {
			out = append(out, c)
		}
	}
	return out
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]:
// the setpoints a write's reconcile moved besides the written attribute.
// cb gets the change's context, its cancellation stripped. It is told once the
// write or the command that made the change let go of the server's queue, so it may
// send the server what waits for that queue ([ErrInCommand] lists it). What the
// device reports while the host is being asked may be told before that, by a
// goroutine of its own, which then waits for the queue.
func (s *ThermostatServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: every change
// goes on the wire as it happens. With it the bridge compares what the server
// tells with what it last read when the host's own [contract.ChangeNotifier]
// fired, so a change that both announce advances the DataVersion once.
func (s *ThermostatServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeReport(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *ThermostatServer) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// MatterInvoke handles SetpointRaiseLower and, with PRES,
// SetActivePresetRequest and AtomicRequest, with MSCH
// SetActiveScheduleRequest, with TSUGGEST AddThermostatSuggestion and
// RemoveThermostatSuggestion. Without PRES and without
// MatterScheduleConfiguration AtomicRequest is unsupported (matter.js
// ThermostatServer.ts:267-269 at 2fc8945be).
func (s *ThermostatServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	if hostcall.InCommand(ctx, s) {
		return nil, ErrInCommand
	}
	switch {
	case cmdID == tdef.CmdSetpointRaiseLower:
		return nil, s.handleSetpointRaiseLower(ctx, fields)
	case cmdID == tdef.CmdSetActivePresetRequest && s.inst.Accepts(cmdID):
		return nil, s.handleSetActivePresetRequest(ctx, fields)
	case cmdID == tdef.CmdSetActiveScheduleRequest && s.inst.Accepts(cmdID):
		return nil, s.handleSetActiveScheduleRequest(ctx, fields)
	case cmdID == tdef.CmdAddThermostatSuggestion && s.inst.Accepts(cmdID):
		return s.handleAddThermostatSuggestion(ctx, fields)
	case cmdID == tdef.CmdRemoveThermostatSuggestion && s.inst.Accepts(cmdID):
		return nil, s.handleRemoveThermostatSuggestion(ctx, fields)
	case cmdID == tdef.CmdAtomicRequest && s.inst.Accepts(cmdID):
		defer s.command()()
		return s.handleAtomicRequest(ctx, fields)
	default:
		return nil, im.UnsupportedCommandf("thermo: command 0x%02X not supported", cmdID)
	}
}

// handleSetpointRaiseLower implements the SetpointRaiseLower command
// (matter.js ThermostatServer.ts:setpointRaiseLower, :406-492 at 2fc8945be):
// the setpoints in effect — the unoccupied pair while the thermostat is
// unoccupied (heatingSetpoint / coolingSetpoint, :813-847) — move by Amount,
// which is in 0.1 °C steps, as [setpointState.raiseLower] computes; a mode
// the thermostat does not have is INVALID_COMMAND.
//
// The new setpoints are computed first; with a [Sink] what moves goes to
// it in one call before anything is stored; in matter.js the
// assignments pass occupied*Setpoint$Changing (ThermostatServer.ts:1068-1077), where a host
// refuses. A refusal answers the command and stores neither setpoint.
func (s *ThermostatServer) handleSetpointRaiseLower(ctx context.Context, fields any) error {
	req, err := setpointRaiseLowerRequest(fields)
	if err != nil {
		return err
	}
	defer s.command()()
	s.mu.RLock()
	cur, unoccupied := s.setpoints, !s.occupiedLocked()
	s.mu.RUnlock()
	next, err := cur.raiseLower(req.Mode, int(req.Amount)*10, unoccupied)
	if err != nil {
		return err
	}
	return s.applyRaiseLower(ctx, setpointDiff(cur, next))
}

// applyRaiseLower hands moves, what SetpointRaiseLower moves, to the Sink in
// one call — the cooling setpoint as the primary and the heating setpoint as
// its companion when both move, matter.js's order in Both mode
// (ThermostatServer.ts:437-438 at 2fc8945be; in Cool and Heat mode it
// assigns the setpoint the deadband moves first, :457, :465, :479, :487),
// the one that moves alone otherwise — and stores once the call succeeded.
// A setpoint that does not move is no change (Datasource.ts:1692-1697,
// :1399-1409 at 2fc8945be): when neither moves, the Sink is not called.
//
// The Sink runs without s.mu. Once it consented, what the command moved is
// stored as the Sink saw it, over whatever an inbound setter stored for it
// meanwhile; a setpoint the command did not move keeps what is stored
// then. The command runs no reconcile, before the Sink or after it. The
// caller holds s.op.
func (s *ThermostatServer) applyRaiseLower(ctx context.Context, moves []tdef.SetpointChange) error {
	slices.Reverse(moves) // cooling before heating
	if err := s.askSink(ctx, "SetpointRaiseLower", moves); err != nil {
		return err
	}
	changed := make([]contract.AttributeValue, 0, len(moves))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range moves { // each its own commit: the events go out in this order
		next := s.setpoints
		*next.at(m.AttrID) = int(m.Value)
		changed = append(changed, s.commitSetpoints(next)...)
	}
	// What the command moved reaches the listeners from the command, as
	// applyCommandSetpoints reports it (Datasource.ts:1702-1708 at
	// 2fc8945be).
	s.noteSetpoints(ctx, s.changes.Locked(&s.mu), contract.OriginCommand, changed)
	return nil
}

// askSink hands the setpoints the command what moves to the Sink in one
// call, the first of moves as the primary; nil without a Sink or a move.
// The caller holds s.op and not s.mu.
func (s *ThermostatServer) askSink(ctx context.Context, what string, moves []tdef.SetpointChange) error {
	if s.sink == nil || len(moves) == 0 {
		return nil
	}
	primary, companions := moves[0], moves[1:]
	if len(companions) == 0 {
		companions = nil
	}
	if err := s.inCall(ctx, func(ctx context.Context) error {
		return s.sink.SetSetpoint(ctx, primary.AttrID, primary.Value, companions)
	}); err != nil {
		return sinkError(fmt.Sprintf("%s setpoint 0x%04X = %d", what, primary.AttrID, primary.Value), err)
	}
	return nil
}

// applyCommandSetpoints stores the setpoints a command moved (next against
// cur): what moves goes to the [Sink] in one call first — the heating
// setpoint as the primary, matter.js's assignment order for
// setActivePresetRequest (#applyPresetSetpoints, ThermostatServer.ts:545-556 at 2fc8945be) — and a
// refusal stores nothing. The caller holds s.op.
//
// The Sink runs without s.mu. Once it consented, the server stores on the
// state as it is then, as a write does (writeSetpoint): of set — the
// setpoints the command assigns — those that move (next against cur) go
// onto it with the value the Sink was told, and the reconcile computes the
// companions afresh; a setpoint the command does not move keeps what an
// inbound setter stored meanwhile. When a setpoint the Sink was told, or
// one the re-run moves, ends at another value than the Sink was told, the
// server logs matter.thermostat.sink_companions_moved; should the re-run
// not reconcile, next is stored.
func (s *ThermostatServer) applyCommandSetpoints(ctx context.Context, tx *changetx.Tx, cur, next setpointState, set []datatype.AttributeID, what string) error {
	moves := setpointDiff(cur, next)
	if len(moves) == 0 {
		return nil
	}
	slices.SortStableFunc(moves, func(a, b tdef.SetpointChange) int {
		return setpointOrder(a.AttrID) - setpointOrder(b.AttrID)
	})
	if err := s.askSink(ctx, what, moves); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The state as it is now: an inbound setter may have moved a setpoint
	// while the Sink ran; the limits cannot have moved (only writes change
	// them, and writes wait in s.op).
	now := s.setpoints
	stored, err := now.assignMoved(cur, next, set)
	if err != nil {
		s.logger().WarnContext(ctx, "matter.thermostat.sink_reconcile_failed",
			slog.String("command", what), slog.String("reason", err.Error()))
		stored = next
	}
	if moved := companionsMoved(moves[0].AttrID, next, stored, moves[1:], setpointDiff(now, stored)); len(moved) > 0 {
		attrs := make([]any, 0, len(moved)+1)
		attrs = append(attrs, slog.String("command", what))
		for _, c := range moved {
			attrs = append(attrs, slog.Int(fmt.Sprintf("0x%04X", c.AttrID), int(c.Value)))
		}
		s.logger().WarnContext(ctx, "matter.thermostat.sink_companions_moved", attrs...)
	}
	s.noteSetpoints(ctx, changetx.Or(tx, &s.changes).Locked(&s.mu), contract.OriginCommand, s.commitSetpoints(stored))
	return nil
}

// setpointOrder puts the setpoints a command moves first, heating before
// cooling, then the limits.
func setpointOrder(attrID datatype.AttributeID) int {
	r := setpointRoles[attrID]
	switch {
	case !r.setpoint():
		return 2
	case r.heat:
		return 0
	}
	return 1
}

// occupiedLocked is matter.js `occupied` (ThermostatServer.ts:813-815 at
// 2fc8945be): the occupancy with OCC, occupied otherwise. The caller holds
// s.mu.
func (s *ThermostatServer) occupiedLocked() bool {
	return s.features&tdef.FeatureOccupancy == 0 || s.occupied
}

// SetOccupied records the occupancy the host measured — matter.js's
// externallyMeasuredOccupancy (ThermostatServer.ts:1034-1042 at 2fc8945be; the
// handler #handleExternalOccupancyChange, ThermostatServer.ts:1047-1049 at 2fc8945be):
// Occupancy follows and is announced, and the setpoints in
// effect for SetpointRaiseLower and SetActivePresetRequest become the
// occupied or the unoccupied pair. With TEVT a change emits
// OccupancyChange (events.go). Without OCC it changes nothing and is
// [specserver.ErrNotServed].
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it.
func (s *ThermostatServer) SetOccupied(ctx context.Context, occupied bool) error {
	ctx = hostcall.Enter(ctx)
	if s.features&tdef.FeatureOccupancy == 0 {
		return fmt.Errorf("%w: thermo: Occupancy without the OCC feature", specserver.ErrNotServed)
	}
	defer s.changes.PauseChanges()()
	s.store(ctx, nil, contract.OriginHostSet, tdef.AttrOccupancy, func() { s.occupied = occupied })
	return nil
}

// SetAbsoluteSetpointLimit changes an absolute setpoint limit
// (AbsMin/AbsMax Heat/Cool SetpointLimit) as the device's own change: the
// user limits must stay within it, or the change is refused with
// CONSTRAINT_ERROR — matter.js #assertUserSetpointLimits
// (ThermostatServer.ts:1266-1289 at 2fc8945be), which the absolute limits'
// change reactors run. The attributes are read-only to a controller.
// ctx is the host's, entered as [ThermostatServer.SetLocalTemperature]
// enters it. It waits for a running write or command; from inside the
// host's call of one it is refused ([ErrInCommand]).
func (s *ThermostatServer) SetAbsoluteSetpointLimit(ctx context.Context, attrID datatype.AttributeID, v int16) error {
	if hostcall.InCommand(ctx, s) {
		return ErrInCommand
	}
	ctx = hostcall.Enter(ctx)
	role, ok := setpointRoles[attrID]
	if !ok || !role.absolute() {
		return fmt.Errorf("thermo: 0x%04X is not an absolute setpoint limit", attrID)
	}
	if !s.inst.Serves(attrID) {
		return spec.Errorf(contract.StatusUnsupportedAttribute, "thermo: attribute 0x%04X is not served", attrID)
	}
	defer s.command()()
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.setpoints
	*st.at(attrID) = int(v)
	if err := st.assertUserSetpointLimits(role.heat); err != nil {
		return err
	}
	s.noteSetpoints(ctx, s.changes.Locked(&s.mu), contract.OriginHostSet, s.commitSetpoints(st))
	return nil
}

// setpointRaiseLowerRequest reads the SetpointRaiseLower request: the
// generated [tdef.SetpointRaiseLowerRequest], by value or by pointer
// ([specserver.RequestOf]) — what the bridge's definition decoder hands over
// and what an in-process caller builds. Any other payload, a nil pointer
// included, is INVALID_COMMAND: both fields are conformance M
// (thermostat-cluster.element.ts:343-344), so no payload is not a no-op.
func setpointRaiseLowerRequest(fields any) (tdef.SetpointRaiseLowerRequest, error) {
	if req, ok := specserver.RequestOf[tdef.SetpointRaiseLowerRequest](fields); ok {
		return req, nil
	}
	return tdef.SetpointRaiseLowerRequest{}, spec.Errorf(contract.StatusInvalidCommand, "thermo: SetpointRaiseLower expected thermostat.SetpointRaiseLowerRequest, got %T", fields)
}

// controlSequenceOfOperation derives the ControlSequenceOfOperationEnum
// from the advertised feature set.
func controlSequenceOfOperation(features tdef.Feature) uint8 {
	hasHeat := features&tdef.FeatureHeating != 0
	hasCool := features&tdef.FeatureCooling != 0
	switch {
	case hasHeat && hasCool:
		return uint8(tdef.ControlSequenceOfOperationCoolingAndHeating)
	case hasCool:
		return uint8(tdef.ControlSequenceOfOperationCoolingOnly)
	default:
		return uint8(tdef.ControlSequenceOfOperationHeatingOnly)
	}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns 0x0201.
//
// The description's Reportable returns attributes that emit reports on change outside
// a write: the room temperature and SystemMode. The server tells both itself; a
// host whose model also fires a notifier of its own makes no second change of it
// ([ThermostatServer.OnAttributeReport]).
func (s *ThermostatServer) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = tdef.ClusterID
	d.FilteredRead = true
	d.Reportable = []datatype.AttributeID{
		tdef.AttrLocalTemperature,
		tdef.AttrSystemMode,
	}
	return d
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. It stops the
// ThermostatSuggestions timer and drops a scheduled re-evaluation, so no
// suggestion activates a preset on the host's Sink or reports a change
// afterwards, and it closes every atomic write in progress with its
// timeout, as matter.js's [Symbol.asyncDispose] closes the
// AtomicWriteHandler (ThermostatServer.ts:3061-3064 at 2fc8945be; its close,
// AtomicWriteHandler.ts:92-97 at 2fc8945be). A LocalTemperatureChange
// waiting for the end of its window is dropped, as a closed node runs no
// timer (ThermostatEventsTest.ts:795-812 at 2fc8945be, "generates no event
// after the node closed"). The server stays usable: the
// next
// command or ReevaluateSuggestions arms the suggestion timer again, and so
// does the [ThermostatServer.SetEndpoint] of a reassembly that puts the
// server back.
func (s *ThermostatServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	if s.suggest.timer != nil {
		s.suggest.timer.Stop()
		s.suggest.timer = nil
	}
	s.suggest.pending = false
	s.suggest.quiesced = true
	s.stopLocalTemperatureTimerLocked()
	s.mu.Unlock()
	s.atomic.closeAll()
	return nil
}

// MatterStart implements [contract.Lifecycle]: ThermostatServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*ThermostatServer) MatterStart(context.Context) error { return nil }

// Compile-time assertions.
var (
	_ contract.ClusterServer     = (*ThermostatServer)(nil)
	_ contract.FabricScopedState = (*ThermostatServer)(nil) // found by type assertion (node/fabric_state.go)
)

// logger is the ThermostatServer's logger; a value built without its constructor
// logs through slog.Default().
func (s *ThermostatServer) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}
