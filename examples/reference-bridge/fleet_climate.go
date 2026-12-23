// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	acfdef "thingfabric.dev/go-fabric/cluster/spec/activatedcarbonfiltermonitoring"
	epdef "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	hepadef "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tuidef "thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
)

// --- device: a ceiling fan -------------------------------------------------

// demoFan is a ceiling fan with ten speeds, an Auto mode and the Step
// command. The kit's FanControl server owns the coupling rules between
// FanMode, PercentSetting and SpeedSetting; the device decides only what
// the rules leave to the manufacturer — which percentage Low, Medium and
// High mean — and reports where it ended up.
//
// The fan has no spin-up time: the current values follow the settings
// inside the write.
//
// The ceiling fan also serves OnOff (device), which powers the motor
// without touching the settings: Off (also at startup) zeroes
// PercentCurrent and SpeedCurrent and keeps FanMode, PercentSetting and
// SpeedSetting; a setting written while off follows the cluster's rules,
// but the currents stay zero; On brings the currents back to the settings,
// a null setting leaving its current as it is. This is chip's example
// delegate (LoggingFanDelegate.cpp of the all-devices app at 043d5633, lines
// 55-80 ApplyOnOffToFan, 233-237 a settings change while off, 260-276 the
// startup and change hooks), which TC-FAN-4.1 checks
// (src/python_testing/TC_FAN_4_1.py:201-312). The coupling is the
// device's, not the cluster server's: matter.js has none
// (FanControlServer.ts:13-19 at effbe2151) and chip's FanControl server
// leaves the currents to the application (FanControlCluster.h:199-200).
type demoFan struct {
	name string
	notifier

	mu    sync.Mutex
	state fandef.State
	// off is the OnOff gate: true while the endpoint's OnOff is off. A
	// fan without OnOff (the air purifier's) is never off.
	off bool
}

var (
	_ contract.ChangeNotifier = (*demoFan)(nil)
	_ fandef.StateSource      = (*demoFan)(nil)
)

// fanSpeedMax is SpeedMax: ten speeds, so one speed is ten percent.
const fanSpeedMax uint8 = 10

// fanRockSupport are the rocking motions the fan has (RockSupport).
const fanRockSupport = fandef.RockRockLeftRight | fandef.RockRockUpDown | fandef.RockRockRound

func newDemoFan(name string) *demoFan {
	zero := uint8(0)
	return &demoFan{name: name, state: fandef.State{
		FanMode: fandef.FanModeOff, PercentSetting: &zero, SpeedSetting: &zero, RockSupport: fanRockSupport,
	}}
}

// declaration declares the fan's FanControl: MultiSpeed, Auto, Step and
// Rocking (left-right, up-down and round), the Off/Low/Med/High/Auto
// sequence, ten speeds, the fan as the kit's server's StateSource.
//
// The OnOff server and its coupling are added by device.
func (f *demoFan) declaration() device.Declaration {
	sequence, speeds, rock := fandef.FanModeSequenceOffLowMedHighAuto, fanSpeedMax, fanRockSupport
	return fandef.Declare{
		Features:    fandef.FeatureMultiSpeed | fandef.FeatureAuto | fandef.FeatureStep | fandef.FeatureRocking,
		StateSource: f,
		Initial:     fandef.Patch{FanModeSequence: &sequence, SpeedMax: &speeds, RockSupport: &rock},
	}
}

// FanState implements [fandef.StateSource].
func (f *demoFan) FanState(_ context.Context) fandef.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state
	st.PercentSetting = copyUint8(f.state.PercentSetting)
	st.SpeedSetting = copyUint8(f.state.SpeedSetting)
	return st
}

// fanModePercent is this fan's own meaning of the three named speeds.
var fanModePercent = map[fandef.FanModeEnum]uint8{
	fandef.FanModeLow: 30, fandef.FanModeMedium: 60, fandef.FanModeHigh: 100,
}

// ApplyFanSettings implements [fandef.StateSource]. A nil field is one the
// cluster's rules leave to the device; the device fills it from its own
// mapping and reports the outcome through FanState.
func (f *demoFan) ApplyFanSettings(ctx context.Context, s fandef.Patch) error {
	f.mu.Lock()
	st := &f.state
	if s.RockSetting != nil {
		// A RockSetting write (the kit's server let only motions of
		// RockSupport through) moves nothing else.
		st.RockSetting = *s.RockSetting
		rock := st.RockSetting
		f.mu.Unlock()
		slog.Info("fan.rock", slog.String("device", f.name), slog.Int("rock", int(rock)))
		f.notify(ctx)
		return nil
	}
	if s.FanMode != nil {
		st.FanMode = *s.FanMode
		if p, ok := fanModePercent[*s.FanMode]; ok {
			st.PercentSetting = &p
			speed := percentToSpeed(p)
			st.SpeedSetting = &speed
		}
	}
	st.PercentSetting = settingOf(st.PercentSetting, s.PercentSetting)
	st.SpeedSetting = settingOf(st.SpeedSetting, s.SpeedSetting)
	// A percentage or speed with no mode decided by the rules lands on the
	// named speed the device associates with it.
	if s.FanMode == nil && st.PercentSetting != nil && *st.PercentSetting > 0 {
		st.FanMode = percentToMode(*st.PercentSetting)
	}
	f.followSettingsLocked()
	mode, percent := st.FanMode, st.PercentCurrent
	f.mu.Unlock()
	slog.Info("fan.set", slog.String("device", f.name), slog.Int("mode", int(mode)), slog.Int("percent", int(percent)))
	f.notify(ctx)
	return nil
}

// device builds the ceiling fan: Fan with an OnOff server (off at the
// start, as the fan) that powers the motor (the coupling on demoFan).
func (f *demoFan) device(ctx context.Context, opts device.Options) (*device.Fan, error) {
	dev, err := device.NewFan(ctx, opts, f.declaration(), onoffdef.Declare{Initial: onoffdef.Patch{OnOff: new(false)}})
	if err != nil {
		return nil, err
	}
	f.setPower(ctx, dev.OnOff().Get(ctx).OnOff)
	followOnOff(dev.Device, dev.OnOff(), func(on bool) {
		f.setPower(ctx, on)
		slog.Info("fan.power", slog.String("device", f.name), slog.Bool("on", on))
	})
	return dev, nil
}

// setPower is the OnOff gate (chip's ApplyOnOffToFan,
// LoggingFanDelegate.cpp:55-80 at 043d5633): off zeroes
// the currents, on sets each current to its setting unless the setting is
// null; the settings stay as they are either way.
func (f *demoFan) setPower(ctx context.Context, on bool) {
	f.mu.Lock()
	f.off = !on
	if f.off {
		f.state.PercentCurrent, f.state.SpeedCurrent = 0, 0
	} else {
		f.followSettingsLocked()
	}
	f.mu.Unlock()
	f.notify(ctx)
}

// followSettingsLocked sets the currents after a change: zero while the
// fan is off (LoggingFanDelegate.cpp:233-237), else each non-null setting.
func (f *demoFan) followSettingsLocked() {
	st := &f.state
	if f.off {
		st.PercentCurrent, st.SpeedCurrent = 0, 0
		return
	}
	if st.PercentSetting != nil {
		st.PercentCurrent = *st.PercentSetting
	}
	if st.SpeedSetting != nil {
		st.SpeedCurrent = *st.SpeedSetting
	}
}

// settingOf is the setting after a patch: null when the patch sets the
// null, the patched value when it sets one, else unchanged.
func settingOf(cur *uint8, v *spec.Nullable[uint8]) *uint8 {
	switch {
	case v == nil:
		return cur
	case v.Null:
		return nil
	default:
		out := v.Value
		return &out
	}
}

func percentToSpeed(p uint8) uint8 {
	return uint8(min((uint16(p)*uint16(fanSpeedMax)+99)/100, uint16(fanSpeedMax))) //nolint:gosec // bounded by fanSpeedMax, a uint8
}

func percentToMode(p uint8) fandef.FanModeEnum {
	switch {
	case p <= 33:
		return fandef.FanModeLow
	case p <= 66:
		return fandef.FanModeMedium
	default:
		return fandef.FanModeHigh
	}
}

func copyUint8(v *uint8) *uint8 {
	if v == nil {
		return nil
	}
	out := *v
	return &out
}

// --- device: a thermostat ----------------------------------------------------

// demoThermostat is a heating/cooling thermostat. The device kit's
// Thermostat server holds its setpoints itself (cluster/thermo is a
// conformance reference that drives no device); this endpoint puts it in
// front of a real controller. The room temperature is the one thing the
// device reports, via the control hook.
//
// It also serves EnergyPreference with the EnergyBalance feature, which the
// Thermostat device type offers as optional (parity/schema.json): three
// balances from efficient to comfortable, and the two priorities they
// trade between.
//
// Its display settings are a ThermostatUserInterfaceConfiguration, the
// optional cluster the Thermostat device type offers (thermostat-device.element.ts),
// with matter.js's defaults; KeypadLockout persists in the daemon's
// settings.
//
// It serves Presets (PRES) in the shape of matter.js's CHIP test
// thermostat (support/chip-testing/src/AllClustersTestInstance.ts:1087-1132
// at effbe2151): three preset types — UserDefined, Occupied, Unoccupied —
// of one preset each, Automatic and SupportsNames, NumberOfPresets 5, and
// two presets shipped with the device ("UD", UserDefined; "Occ", Occupied,
// built-in), kept in the daemon's store. TC-TSTAT-4.2 fills each scenario
// once. For that null has to count as a name like others, which only one
// preset of a scenario can have; with five unnamed presets in a single
// scenario step 13 of the case would be refused. No Occupancy: the endpoint
// has no occupancy sensor.
//
// It serves the optional TemperatureSetpointHold (off: following its
// program; with it TemperatureSetpointHoldDuration, null) and
// ThermostatRunningState (idle), the attributes a week-program thermostat
// reports (cluster/thermo ThermostatConfig). A controller's hold write is
// stored: the endpoint declares no Sink.
//
// With --thermostat-schedules ([demoThermostat].schedules) it also serves
// MatterScheduleConfiguration (cluster/thermo schedules.go, as matter.js,
// which released the feature in #5044): one schedule type, Heat, of two
// schedules with names and setpoints, eight transitions in all, four a
// day, and one built-in week program, active. The daemon gates the
// feature behind the flag, off by default, until a live ecosystem pairing
// is verified (issue #273) — the host's own gate, not the module's; the
// chip-tool suite turns it on. --extensions no longer accepts
// BD-chip-Thermostat-Schedules: its row closed when matter.js caught up.
//
// It serves ThermostatSuggestions (cluster/thermo suggestions.go), as
// matter.js's ThermostatServer serves the feature
// (packages/node/src/behaviors/thermostat/ThermostatServer.ts:2245-2277 at
// effbe2151, #setupSuggestions): five suggestions of its presets, on the
// host clock, synchronised from 2025 (ThermostatServer.ts:67, :689-691 at
// effbe2151).
type demoThermostat struct {
	name string
	// schedules serves MatterScheduleConfiguration (--thermostat-schedules).
	// Set it before the thermostat's device is built (fleet.endpoints).
	schedules bool

	// presets and settings are the daemon's store (attachStore); nil keeps
	// the presets and KeypadLockout in memory.
	presets  thermostatdef.PresetStore
	settings tuidef.SettingStore

	mu  sync.Mutex
	srv *thermostatdef.Server
}

// thermostatStoreKey names the thermostat's presets in the daemon's store:
// its device address.
const thermostatStoreKey = "demo-thermostat-1"

// attachStore persists the thermostat's presets and KeypadLockout in the
// daemon's store. Call it before the thermostat's device is built
// (fleet.endpoints).
func (t *demoThermostat) attachStore(presets thermostatdef.PresetStore, settings tuidef.SettingStore) {
	t.presets, t.settings = presets, settings
}

func newDemoThermostat(name string) *demoThermostat { return &demoThermostat{name: name} }

// device builds the Thermostat with its EnergyPreference and
// ThermostatUserInterfaceConfiguration.
func (t *demoThermostat) device(ctx context.Context, opts device.Options) (*device.Thermostat, error) {
	names := thermostatdef.PresetTypeFeaturesAutomatic | thermostatdef.PresetTypeFeaturesSupportsNames
	presetTypes := []thermostatdef.PresetTypeStruct{
		{PresetScenario: thermostatdef.PresetScenarioUserDefined, NumberOfPresets: 1, PresetTypeFeatures: names},
		{PresetScenario: thermostatdef.PresetScenarioOccupied, NumberOfPresets: 1, PresetTypeFeatures: names},
		{PresetScenario: thermostatdef.PresetScenarioUnoccupied, NumberOfPresets: 1, PresetTypeFeatures: names},
	}
	cool, heat := int16(2600), int16(2000)
	presets := []thermostatdef.PresetStruct{
		{
			PresetHandle: spec.ValueOf([]byte("UserDef")), PresetScenario: thermostatdef.PresetScenarioUserDefined,
			Name: &spec.Nullable[string]{Value: "UD"}, CoolingSetpoint: &cool, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(false),
		},
		{
			PresetHandle: spec.ValueOf([]byte("TestOcc")), PresetScenario: thermostatdef.PresetScenarioOccupied,
			Name: &spec.Nullable[string]{Value: "Occ"}, CoolingSetpoint: &cool, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(true),
		},
	}
	count, room := uint8(5), int16(2150)
	hold, idle := thermostatdef.TemperatureSetpointHoldSetpointHoldOff, thermostatdef.RelayStateBitmap(0)
	efficient, comfort := "Efficient", "Comfort"
	balances := []epdef.BalanceStruct{{Step: 0, Label: &efficient}, {Step: 50}, {Step: 100, Label: &comfort}}
	priorities := []epdef.EnergyPriorityEnum{epdef.EnergyPriorityEfficiency, epdef.EnergyPriorityComfort}
	balance := uint8(1)
	decl := thermostatdef.Declare{
		// AutoMode beside Heating and Cooling, which it requires
		// (TC-TSTAT-2.3): the kit's server holds the setpoint deadband.
		Features:    thermostatdef.FeatureHeating | thermostatdef.FeatureCooling | thermostatdef.FeatureAutoMode | thermostatdef.FeaturePresets,
		PresetStore: t.presets,
		Initial: thermostatdef.Patch{
			NumberOfPresets: &count, PresetTypes: &presetTypes, Presets: &presets, LocalTemperature: new(spec.ValueOf(room)),
			TemperatureSetpointHold: &hold, ThermostatRunningState: &idle,
		},
	}
	if t.schedules {
		t.declareSchedules(&decl)
	}
	decl.Features |= thermostatdef.FeatureThermostatSuggestions
	d, err := device.NewThermostat(ctx, opts,
		decl,
		epdef.Declare{
			Features: epdef.FeatureEnergyBalance,
			Initial:  epdef.Patch{EnergyBalances: &balances, EnergyPriorities: &priorities, CurrentEnergyBalance: &balance},
			// The thermostat takes every balance the server lets through.
			OnWrite: func(_ context.Context, next epdef.State, attrID datatype.AttributeID) error {
				slog.Info("thermostat.preference", slog.String("device", t.name), slog.Int("attribute", int(attrID)),
					slog.Int("index", int(next.CurrentEnergyBalance)))
				return nil
			},
		},
		tuidef.Declare{SettingStore: t.settings})
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.srv = d.Thermostat()
	t.mu.Unlock()
	return d, nil
}

// weekdaysHandle is the handle of the demo thermostat's built-in week
// program.
var weekdaysHandle = []byte("Weekdays")

// declareSchedules adds MatterScheduleConfiguration to the declaration:
// the configuration the type comment names, and the thermostat itself as
// the SchedulePort.
func (t *demoThermostat) declareSchedules(decl *thermostatdef.Declare) {
	decl.Features |= thermostatdef.FeatureMatterScheduleConfiguration
	types := []thermostatdef.ScheduleTypeStruct{{
		SystemMode: thermostatdef.SystemModeHeat, NumberOfSchedules: 2,
		ScheduleTypeFeatures: thermostatdef.ScheduleTypeFeaturesSupportsNames | thermostatdef.ScheduleTypeFeaturesSupportsSetpoints,
	}}
	weekdays := thermostatdef.ScheduleDayOfWeekMonday | thermostatdef.ScheduleDayOfWeekTuesday | thermostatdef.ScheduleDayOfWeekWednesday |
		thermostatdef.ScheduleDayOfWeekThursday | thermostatdef.ScheduleDayOfWeekFriday
	day, night := int16(2100), int16(1800)
	name := "Weekdays"
	schedules := []thermostatdef.ScheduleStruct{{
		ScheduleHandle: spec.ValueOf(weekdaysHandle), SystemMode: thermostatdef.SystemModeHeat, Name: &name,
		Transitions: []thermostatdef.ScheduleTransitionStruct{
			{DayOfWeek: weekdays, TransitionTime: 6 * 60, HeatingSetpoint: &day},
			{DayOfWeek: weekdays, TransitionTime: 22 * 60, HeatingSetpoint: &night},
		},
		BuiltIn: spec.ValueOf(true),
	}}
	total, perDay := uint8(8), uint8(4)
	two := uint8(2)
	active := weekdaysHandle
	decl.Initial.ScheduleTypes, decl.Initial.NumberOfSchedules = &types, &two
	decl.Initial.NumberOfScheduleTransitions, decl.Initial.NumberOfScheduleTransitionPerDay = &total, new(spec.ValueOf(perDay))
	decl.Initial.Schedules, decl.Initial.ActiveScheduleHandle = &schedules, new(spec.ValueOf(active))
	decl.SchedulePort = t
}

// SetActiveSchedule implements thermostatdef.SchedulePort: the demo
// thermostat follows the schedule a controller switched to.
func (t *demoThermostat) SetActiveSchedule(_ context.Context, handle []byte) error {
	slog.Info("thermostat.schedule", slog.String("device", t.name), slog.String("active", string(handle)))
	return nil
}

// CommitSchedules implements thermostatdef.SchedulePort: the demo
// thermostat takes every schedule list the server committed.
func (t *demoThermostat) CommitSchedules(_ context.Context, schedules []thermostatdef.ScheduleStruct) error {
	slog.Info("thermostat.schedules", slog.String("device", t.name), slog.Int("count", len(schedules)))
	return nil
}

// reportTemperature is the device's room sensor reporting, in 0.01 °C.
func (t *demoThermostat) reportTemperature(ctx context.Context, centi int16) {
	t.mu.Lock()
	srv := t.srv
	t.mu.Unlock()
	if srv != nil {
		if err := srv.Set(ctx, thermostatdef.Patch{LocalTemperature: new(spec.ValueOf(centi))}); err != nil {
			slog.Warn("thermostat.temperature", slog.String("device", t.name), slog.Any("err", err))
		}
	}
	slog.Info("thermostat.temperature", slog.String("device", t.name), slog.Int("centi_celsius", int(centi)))
}

// --- device: a circulation pump ------------------------------------------------

// demoPump is a circulation pump: OnOff powers it (Pump mandates OnOff),
// PumpConfigurationAndControl reports and sets how it runs, and a
// FlowMeasurement on the same endpoint reports what it moves — one of the
// optional clusters the Pump device type lists.
type demoPump struct {
	name string
	notifier
	flow *demoReading

	mu   sync.Mutex
	on   bool
	mode pumpdef.OperationModeEnum
	dev  *device.Pump
}

var (
	_ contract.ChangeNotifier = (*demoPump)(nil)
	_ pumpdef.StateSource     = (*demoPump)(nil)
)

func newDemoPump(name string) *demoPump {
	return &demoPump{name: name, flow: newDemoReading(name+" flow", 1.5)}
}

// declarations declare the pump's clusters: PumpConfigurationAndControl
// at constant speed with PumpStatus, its limits and the two fault events,
// the pump as the kit's server's StateSource; and the flow it moves.
func (p *demoPump) declarations() []device.Declaration {
	maxPressure, maxSpeed, maxFlow := int16(3000), uint16(3200), uint16(60)
	minSpeed, maxConstSpeed := uint16(500), uint16(3200)
	var status pumpdef.PumpStatusBitmap
	return []device.Declaration{
		pumpdef.Declare{
			Features:    pumpdef.FeatureConstantSpeed,
			StateSource: p,
			Events:      pumpdef.Events{DryRunning: true, PumpBlocked: true},
			Initial: pumpdef.Patch{
				MaxPressure: new(spec.ValueOf(maxPressure)), MaxSpeed: new(spec.ValueOf(maxSpeed)), MaxFlow: new(spec.ValueOf(maxFlow)),
				MinConstSpeed: new(spec.ValueOf(minSpeed)), MaxConstSpeed: new(spec.ValueOf(maxConstSpeed)),
				PumpStatus: &status, // served (OptionalPumpStatus); the source reports it
			},
		},
		p.flow.flowDeclaration(),
	}
}

// device builds the pump: Pump with the device layer's default OnOff
// server, which the pump follows through the device's OnChanged hook.
func (p *demoPump) device(ctx context.Context, opts device.Options) (*device.Pump, error) {
	dev, err := device.NewPump(ctx, opts, append(p.declarations(), device.WithChangeNotifier(p))...)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.dev = dev
	p.mu.Unlock()
	followOnOff(dev.Device, dev.OnOff(), func(on bool) {
		p.setOn(ctx, on)
		slog.Info("pump.set", slog.String("device", p.name), slog.Bool("on", on))
	})
	return dev, nil
}

// PumpState implements [pumpdef.StateSource].
func (p *demoPump) PumpState(_ context.Context) pumpdef.State {
	p.mu.Lock()
	defer p.mu.Unlock()
	var speed uint16
	if p.on {
		speed = map[pumpdef.OperationModeEnum]uint16{
			pumpdef.OperationModeNormal: 2000, pumpdef.OperationModeMinimum: 500, pumpdef.OperationModeMaximum: 3200,
		}[p.mode]
	}
	return pumpdef.State{
		EffectiveOperationMode: p.mode,
		EffectiveControlMode:   pumpdef.ControlModeConstantSpeed,
		Speed:                  &speed,
		OperationMode:          p.mode,
		ControlMode:            pumpdef.ControlModeConstantSpeed,
	}
}

// SetOperationMode implements [pumpdef.StateSource].
func (p *demoPump) SetOperationMode(ctx context.Context, mode pumpdef.OperationModeEnum) error {
	p.mu.Lock()
	p.mode = mode
	p.mu.Unlock()
	slog.Info("pump.mode", slog.String("device", p.name), slog.Int("mode", int(mode)))
	p.notify(ctx)
	return nil
}

func (p *demoPump) setOn(ctx context.Context, on bool) {
	p.mu.Lock()
	p.on = on
	p.mu.Unlock()
	p.notify(ctx)
}

// reportEvent is the pump raising one of its declared fault events.
func (p *demoPump) reportEvent(ctx context.Context, event datatype.EventID) error {
	p.mu.Lock()
	dev := p.dev
	p.mu.Unlock()
	if dev == nil {
		return fmt.Errorf("pump %s is not built yet", p.name)
	}
	// Record<Event> emits on the endpoint the pump is mounted on and answers
	// specserver.ErrNotMounted before it is.
	slog.Info("pump.event", slog.String("device", p.name), slog.Int("event", int(event)))
	srv := dev.PumpConfigurationAndControl()
	switch event {
	case pumpdef.EventDryRunning:
		return srv.RecordDryRunning(ctx, pumpdef.DryRunningEvent{})
	case pumpdef.EventPumpBlocked:
		return srv.RecordPumpBlocked(ctx, pumpdef.PumpBlockedEvent{})
	default:
		return errors.New("the pump declares no such event")
	}
}

// --- device: an air purifier -------------------------------------------------

// demoAirPurifier is an air purifier: its fan (FanControl, mandatory for the
// AirPurifier device type) and two filters it monitors, a HEPA filter and an
// activated-carbon filter (HepaFilterMonitoring and
// ActivatedCarbonFilterMonitoring, both optional for the device type). The
// filters start where matter.js's all-clusters test app starts them
// (support/chip-testing/src/AllClustersTestInstance.ts:614-626, :809-821 at
// effbe2151): 20 % left, degrading downwards, one replacement product; the
// HEPA filter with the Warning feature in Warning, the carbon filter without
// it in Critical. Replacing a filter (ResetCondition) brings it back to 100 %
// and Ok (support/chip-testing/src/cluster/TestHEPAFilterMonitoringServer.ts:17-20,
// TestActivatedCarbonFilterMonitoringServer.ts:17-20).
type demoAirPurifier struct {
	*demoFan
}

func newDemoAirPurifier(name string) *demoAirPurifier {
	return &demoAirPurifier{demoFan: newDemoFan(name)}
}

// declarations declare the purifier's fan and its two filters.
func (p *demoAirPurifier) declarations() []device.Declaration {
	condition, inPlace := uint8(20), true
	hepaDown, carbonDown := hepadef.DegradationDirectionDown, acfdef.DegradationDirectionDown
	hepaWarning, carbonCritical := hepadef.ChangeIndicationWarning, acfdef.ChangeIndicationCritical
	hepaProducts := []hepadef.ReplacementProductStruct{{ProductIdentifierType: hepadef.ProductIdentifierTypeEan, ProductIdentifierValue: "1234567890123"}}
	carbonProducts := []acfdef.ReplacementProductStruct{{ProductIdentifierType: acfdef.ProductIdentifierTypeEan, ProductIdentifierValue: "1234567890123"}}
	return []device.Declaration{
		p.declaration(),
		hepadef.Declare{
			Features: hepadef.FeatureCondition | hepadef.FeatureWarning | hepadef.FeatureReplacementProductList,
			Commands: hepadef.Commands{ResetCondition: true},
			Resetter: filterReset{name: p.name + " HEPA filter"},
			Initial: hepadef.Patch{
				Condition: &condition, DegradationDirection: &hepaDown, ChangeIndication: &hepaWarning,
				InPlaceIndicator: &inPlace, ReplacementProductList: &hepaProducts,
				LastChangedTime: new(spec.NullOf[uint32]()),
			},
		},
		acfdef.Declare{
			Features: acfdef.FeatureCondition | acfdef.FeatureReplacementProductList,
			Commands: acfdef.Commands{ResetCondition: true},
			Resetter: filterReset{name: p.name + " carbon filter"},
			Initial: acfdef.Patch{
				Condition: &condition, DegradationDirection: &carbonDown, ChangeIndication: &carbonCritical,
				InPlaceIndicator: &inPlace, ReplacementProductList: &carbonProducts,
				LastChangedTime: new(spec.NullOf[uint32]()),
			},
		},
	}
}

// filterReset is the purifier's side of ResetCondition: a new filter is in.
type filterReset struct{ name string }

func (f filterReset) ResetCondition(context.Context) error {
	slog.Info("filter.replaced", slog.String("filter", f.name))
	return nil
}
