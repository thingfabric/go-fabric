// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"context"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	dwadef "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	dwmdef "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	ldcdef "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	mwocdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovencontrol"
	mwomdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	ovenmdef "thingfabric.dev/go-fabric/cluster/spec/ovenmode"
	tcdef "thingfabric.dev/go-fabric/cluster/spec/temperaturecontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
)

// The kitchen appliances: a dishwasher with its alarm, an oven with a
// heating cabinet, a microwave oven, and a laundry dryer. Like the washer
// (fleet_appliances.go) each declares its clusters on the device kit's
// servers; what they do on a command is this host's own, the clusters'
// rules are the servers'.

// Device types (parity/schema.json).
const (
	deviceTypeOven          uint16 = 0x007B
	deviceTypeMicrowaveOven uint16 = 0x0079
)

// conditionHeater is the TemperatureControlledCabinet condition a heating
// compartment states; with it the cabinet's OvenMode and
// OvenCavityOperationalState ("[Heater]") are in scope, and the Oven's
// descendant requirement is met.
const conditionHeater = "Heater"

// ovenCavityPhases are the PhaseList entries OvenCavityOperationalState
// allows (matter.js OvenCavityOperationalStateServer.ts:24, :35-46).
var ovenCavityPhases = []string{"pre-heating", "pre-heated", "cooling down"}

// cycleStates are the OperationalStateList of an appliance that starts and
// stops a cycle.
func cycleStates() *[]opdef.OperationalStateStruct {
	return &[]opdef.OperationalStateStruct{
		{OperationalStateId: opdef.OperationalStateStopped},
		{OperationalStateId: opdef.OperationalStateRunning},
		{OperationalStateId: opdef.OperationalStateError},
	}
}

// cycle is a Start / Stop handler for an OperationalState derivation's
// server: Start runs, Stop stops, and stopping a running cycle reports its
// completion. Start while OperationalError is not NoError answers
// UnableToStartOrResume without changing state, as CHIP's all-clusters
// oven does (oven-operational-state-delegate.cpp HandleStartStateCallback
// :139-146 at the harness pin; TC-OVENOPSTATE-2.2 step 17). It is the
// CommandHandler of OperationalState and of OvenCavityOperationalState,
// whose state and error types are OperationalState's; the functions reach
// the typed server it runs on.
type cycle struct {
	name string
	// state reads OperationalState and OperationalError's id.
	state func() (opdef.OperationalStateEnum, opdef.ErrorStateEnum)
	// set moves OperationalState.
	set func(state opdef.OperationalStateEnum) error
	// complete emits OperationCompletion with NoError.
	complete func() error
}

var (
	_ opdef.CommandHandler   = cycle{}
	_ ovendef.CommandHandler = cycle{}
)

// Start implements [opdef.CommandHandler] and [ovendef.CommandHandler].
func (c cycle) Start(context.Context) (opdef.ErrorStateStruct, error) {
	if _, errorID := c.state(); errorID != opdef.ErrorStateNoError {
		return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume}, nil
	}
	if err := c.set(opdef.OperationalStateRunning); err != nil {
		return opdef.ErrorStateStruct{}, err
	}
	slog.Info("appliance.command", slog.String("device", c.name), slog.String("command", "start"))
	return opdef.ErrorStateStruct{}, nil
}

// Stop implements [opdef.CommandHandler] and [ovendef.CommandHandler].
func (c cycle) Stop(context.Context) (opdef.ErrorStateStruct, error) {
	state, _ := c.state()
	if err := c.set(opdef.OperationalStateStopped); err != nil {
		return opdef.ErrorStateStruct{}, err
	}
	if state == opdef.OperationalStateRunning {
		if err := c.complete(); err != nil {
			return opdef.ErrorStateStruct{}, err
		}
	}
	slog.Info("appliance.command", slog.String("device", c.name), slog.String("command", "stop"))
	return opdef.ErrorStateStruct{}, nil
}

// Pause and Resume implement [opdef.CommandHandler]: a cycle that only
// starts and stops declares neither (Declare.Commands), so the server
// never calls them; they answer CommandInvalidInState.
func (c cycle) Pause(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateCommandInvalidInState}, nil
}

// Resume: see [cycle.Pause].
func (c cycle) Resume(context.Context) (opdef.ErrorStateStruct, error) {
	return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateCommandInvalidInState}, nil
}

// opCycleOn is the cycle of the OperationalState server *srv points to
// once the device is built.
func opCycleOn(ctx context.Context, name string, srv **opdef.Server) cycle {
	return cycle{
		name: name,
		state: func() (opdef.OperationalStateEnum, opdef.ErrorStateEnum) {
			st := (*srv).Get(ctx)
			return st.OperationalState, st.OperationalError.ErrorStateId
		},
		set: func(state opdef.OperationalStateEnum) error {
			return (*srv).Set(ctx, opdef.Patch{OperationalState: &state})
		},
		complete: func() error {
			return mountedOnly((*srv).RecordOperationCompletion(ctx, opdef.OperationCompletionEvent{CompletionErrorCode: uint8(opdef.ErrorStateNoError)}))
		},
	}
}

// --- device: a dishwasher ---------------------------------------------------

// The dishwasher's alarms: the four it can detect, of which a blocked
// inflow and a blocked drain latch until reset.
const (
	dishwasherAlarms = dwadef.AlarmInflowError | dwadef.AlarmDrainError | dwadef.AlarmDoorError | dwadef.AlarmTempTooHigh
	dishwasherLatch  = dwadef.AlarmInflowError | dwadef.AlarmDrainError
)

// demoDishwasher is a dishwasher: OperationalState runs the programme,
// DishwasherAlarm reports its faults (with Reset and ModifyEnabledAlarms),
// and DishwasherMode selects the programme.
type demoDishwasher struct {
	name string
	dev  *device.Device
	ops  *opdef.Server

	// failModeChange makes every ChangeToMode fail; the app pipe's
	// ModeChange ToggleFailTransition toggles it (TC-DISHM-2.1).
	mu             sync.Mutex
	failModeChange bool
}

var (
	_ dwadef.Delegate    = (*demoDishwasher)(nil)
	_ dwmdef.ModeChanger = (*demoDishwasher)(nil)
)

// The dishwasher's programmes (DishwasherMode SupportedModes), as
// connectedhomeip's all-clusters app serves them
// (examples/all-clusters-app/all-clusters-common/include/dishwasher-mode.h:32-55
// at the harness commit 043d5633): Normal, Heavy and Light.
const (
	dishwasherNormal uint8 = 0
	dishwasherHeavy  uint8 = 1
	dishwasherLight  uint8 = 2
)

// dishwasherModes are the dishwasher's SupportedModes.
func dishwasherModes() *[]dwmdef.ModeOptionStruct {
	tags := func(t ...dwmdef.ModeTag) []dwmdef.ModeTagStruct {
		out := make([]dwmdef.ModeTagStruct, 0, len(t))
		for _, v := range t {
			out = append(out, dwmdef.ModeTagStruct{Value: v})
		}
		return out
	}
	return &[]dwmdef.ModeOptionStruct{
		{Label: "Normal", Mode: dishwasherNormal, ModeTags: tags(dwmdef.ModeTagNormal)},
		{Label: "Heavy", Mode: dishwasherHeavy, ModeTags: tags(dwmdef.ModeTagMax, dwmdef.ModeTagHeavy)},
		{Label: "Light", Mode: dishwasherLight, ModeTags: tags(dwmdef.ModeTagLight, dwmdef.ModeTagNight, dwmdef.ModeTagQuiet)},
	}
}

func newDemoDishwasher(name string) *demoDishwasher { return &demoDishwasher{name: name} }

// device builds the dishwasher.
func (d *demoDishwasher) device(ctx context.Context, opts device.Options) (*device.Dishwasher, error) {
	stopped := opdef.OperationalStateStopped
	supported, latch, mask := dishwasherAlarms, dishwasherLatch, dishwasherAlarms
	normal := dishwasherNormal
	dev, err := device.NewDishwasher(ctx, opts,
		opdef.Declare{
			CommandHandler: opCycleOn(ctx, d.name, &d.ops),
			Commands:       opdef.Commands{Start: true, Stop: true},
			Initial:        opdef.Patch{OperationalStateList: cycleStates(), OperationalState: &stopped},
		},
		dwadef.Declare{
			Features: dwadef.FeatureReset, Delegate: d, Commands: dwadef.Commands{ModifyEnabledAlarms: true},
			Initial: dwadef.Patch{Supported: &supported, Latch: &latch, Mask: &mask},
		},
		dwmdef.Declare{ModeChanger: d, Initial: dwmdef.Patch{SupportedModes: dishwasherModes(), CurrentMode: &normal}})
	if err != nil {
		return nil, err
	}
	d.dev, d.ops = dev.Device, dev.OperationalState()
	return dev, nil
}

// ChangeToMode implements [dwmdef.ModeChanger]: the dishwasher takes every
// programme the server lets through, unless the app pipe made mode
// changes fail — then InvalidInMode with connectedhomeip's text
// (examples/all-clusters-app/all-clusters-common/src/dishwasher-mode.cpp:37-46
// at 043d5633).
func (d *demoDishwasher) ChangeToMode(_ context.Context, newMode uint8) (status dwmdef.ModeChangeStatus, text string, err error) {
	d.mu.Lock()
	fail := d.failModeChange
	d.mu.Unlock()
	if fail {
		return dwmdef.ModeChangeStatusInvalidInMode, "Mode change not allowed due to device state", nil
	}
	slog.Info("dishwasher.mode", slog.String("device", d.name), slog.Int("mode", int(newMode)))
	return dwmdef.ModeChangeStatusSuccess, "", nil
}

// toggleFailModeChange is the app pipe's ModeChange ToggleFailTransition:
// mode changes fail from now on, or no longer.
func (d *demoDishwasher) toggleFailModeChange() {
	d.mu.Lock()
	d.failModeChange = !d.failModeChange
	fail := d.failModeChange
	d.mu.Unlock()
	slog.Info("dishwasher.fail_mode_change", slog.String("device", d.name), slog.Bool("fail", fail))
}

// ModifyEnabledAlarms implements [dwadef.Delegate]: the dishwasher
// monitors whatever the controller enables.
func (d *demoDishwasher) ModifyEnabledAlarms(_ context.Context, mask dwadef.AlarmBitmap) error {
	slog.Info("dishwasher.alarm_mask", slog.String("device", d.name), slog.Uint64("mask", uint64(mask)))
	return nil
}

// ResetAlarms implements [dwadef.Delegate]: the dishwasher clears the
// fault conditions it was asked to.
func (d *demoDishwasher) ResetAlarms(_ context.Context, alarms dwadef.AlarmBitmap) error {
	slog.Info("dishwasher.alarm_reset", slog.String("device", d.name), slog.Uint64("alarms", uint64(alarms)))
	return nil
}

// --- device: an oven --------------------------------------------------------

// Oven modes (OvenMode SupportedModes); the numbers are this host's own.
const (
	ovenBake       uint8 = 0
	ovenConvection uint8 = 1
)

// Oven cavity temperatures, in 0.01 °C: 50 °C to 250 °C.
const (
	ovenMin      int16 = 5000
	ovenMax      int16 = 25000
	ovenSetpoint int16 = 18000
)

// demoOven is an oven: its own endpoint serves nothing beyond the
// Descriptor, and its one cavity — a TemperatureControlledCabinet part
// stating the Heater condition — serves OvenMode,
// OvenCavityOperationalState and TemperatureControl.
type demoOven struct {
	name   string
	cavity *demoOvenCavity
}

func newDemoOven(name string) *demoOven {
	return &demoOven{name: name, cavity: &demoOvenCavity{name: name + " cavity"}}
}

// device builds the oven — the Oven device type mandates no application
// cluster of its own — with its cavity as a part: a
// TemperatureControlledCabinet stating the Heater condition.
func (o *demoOven) device(ctx context.Context, opts device.Options) (*device.Oven, error) {
	oven, err := device.NewOven(ctx, opts)
	if err != nil {
		return nil, err
	}
	cavity, err := device.NewTemperatureControlledCabinet(ctx, partOf(opts, "demo:oven:cavity", conditionHeater), o.cavity.declarations(ctx)...)
	if err != nil {
		return nil, err
	}
	o.cavity.bind(cavity.Device)
	if err := oven.AddPart(cavity.Device); err != nil {
		return nil, err
	}
	return oven, nil
}

// demoOvenCavity is the oven's heating compartment.
type demoOvenCavity struct {
	name string

	mu  sync.Mutex
	dev *device.Device
	ops *ovendef.Server
}

var (
	_ ovenmdef.ModeChanger    = (*demoOvenCavity)(nil)
	_ tcdef.TemperatureSetter = (*demoOvenCavity)(nil)
)

// ovenCavityStates are the oven cavity's OperationalStateList: the four
// states of CHIP's all-clusters oven (oven-operational-state-delegate.h:37-40
// at the harness pin), Paused included although the cavity offers no Pause
// command — TC-OVENOPSTATE-2.2 step 3 requires every OperationalStateEnum
// value in the list. matter.js's OvenCavityOperationalStateServer requires
// only the Error entry (#assertOperationalStateList).
func ovenCavityStates() *[]opdef.OperationalStateStruct {
	return &[]opdef.OperationalStateStruct{
		{OperationalStateId: opdef.OperationalStateStopped},
		{OperationalStateId: opdef.OperationalStateRunning},
		{OperationalStateId: opdef.OperationalStateError},
		{OperationalStateId: opdef.OperationalStatePaused},
	}
}

// declarations declare the cavity's clusters.
func (c *demoOvenCavity) declarations(ctx context.Context) []device.Declaration {
	mode := func(label string, m uint8, tag ovenmdef.ModeTag) ovenmdef.ModeOptionStruct {
		return ovenmdef.ModeOptionStruct{Label: label, Mode: m, ModeTags: []ovenmdef.ModeTagStruct{{Value: tag}}}
	}
	modes := []ovenmdef.ModeOptionStruct{mode("Bake", ovenBake, ovenmdef.ModeTagBake), mode("Convection", ovenConvection, ovenmdef.ModeTagConvection)}
	bake, stopped, phase := ovenBake, opdef.OperationalStateStopped, uint8(0)
	phases := ovenCavityPhases
	lo, hi, setpoint := ovenMin, ovenMax, ovenSetpoint
	return []device.Declaration{
		ovenmdef.Declare{ModeChanger: c, Initial: ovenmdef.Patch{SupportedModes: &modes, CurrentMode: &bake}},
		ovendef.Declare{
			CommandHandler: c.cycle(ctx),
			Commands:       ovendef.Commands{Start: true, Stop: true},
			Initial: ovendef.Patch{
				OperationalStateList: ovenCavityStates(), OperationalState: &stopped, PhaseList: new(spec.ValueOf(phases)), CurrentPhase: new(spec.ValueOf(phase)),
				// CountdownTime is served, null: the cavity knows no
				// cycle length (TC-OVENOPSTATE-2.6 reads it).
				CountdownTime: new(spec.NullOf[uint32]()),
			},
		},
		tcdef.Declare{
			Features: tcdef.FeatureTemperatureNumber, TemperatureSetter: c,
			Initial: tcdef.Patch{MinTemperature: &lo, MaxTemperature: &hi, TemperatureSetpoint: &setpoint},
		},
	}
}

// bind keeps the cavity's device for its commands and reports.
func (c *demoOvenCavity) bind(d *device.Device) {
	ops, _ := device.ServerOf[ovendef.Server](d)
	c.mu.Lock()
	c.dev, c.ops = d, ops
	c.mu.Unlock()
}

// server is the cavity's OvenCavityOperationalState; nil before the device
// is built.
func (c *demoOvenCavity) server() *ovendef.Server {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ops
}

// cycle is the cavity's Start / Stop.
func (c *demoOvenCavity) cycle(ctx context.Context) cycle {
	return cycle{
		name: c.name,
		state: func() (opdef.OperationalStateEnum, opdef.ErrorStateEnum) {
			st := c.server().Get(ctx)
			return st.OperationalState, st.OperationalError.ErrorStateId
		},
		set: func(st opdef.OperationalStateEnum) error { return c.setState(ctx, st) },
		complete: func() error {
			return mountedOnly(c.server().RecordOperationCompletion(ctx, ovendef.OperationCompletionEvent{CompletionErrorCode: uint8(opdef.ErrorStateNoError)}))
		},
	}
}

// setState moves the cavity's OperationalState, as a command or as the
// device's own report (the app pipe's OperationalStateChange).
func (c *demoOvenCavity) setState(ctx context.Context, st opdef.OperationalStateEnum) error {
	srv := c.server()
	if srv == nil {
		return errNotBuilt
	}
	return srv.Set(ctx, ovendef.Patch{OperationalState: &st})
}

// setError sets the cavity's OperationalError (the app pipe's OnFault).
func (c *demoOvenCavity) setError(ctx context.Context, id opdef.ErrorStateEnum) error {
	srv := c.server()
	if srv == nil {
		return errNotBuilt
	}
	return srv.Set(ctx, ovendef.Patch{OperationalError: &opdef.ErrorStateStruct{ErrorStateId: id}})
}

// ChangeToMode implements [ovenmdef.ModeChanger].
func (c *demoOvenCavity) ChangeToMode(_ context.Context, newMode uint8) (status ovenmdef.ModeChangeStatus, text string, err error) {
	slog.Info("oven.mode", slog.String("device", c.name), slog.Int("mode", int(newMode)))
	return ovenmdef.ModeChangeStatusSuccess, "", nil
}

// SetTemperature implements [tcdef.TemperatureSetter].
func (c *demoOvenCavity) SetTemperature(_ context.Context, target *int16, _ *uint8) error {
	if target != nil {
		slog.Info("oven.setpoint", slog.String("device", c.name), slog.Int("centi_celsius", int(*target)))
	}
	return nil
}

// --- device: a microwave oven -----------------------------------------------

// Microwave modes (MicrowaveOvenMode SupportedModes); the numbers are this
// host's own, Normal is the tag MicrowaveOvenControl falls back on.
const (
	microwaveNormal  uint8 = 0
	microwaveDefrost uint8 = 1
)

// microwaveMaxCookTime is the longest cook time the microwave takes, in s;
// microwaveMaxPower the power it starts at (MicrowaveOvenControl's default
// MaxPower, 100 %).
const (
	microwaveMaxCookTime uint32 = 3600
	microwaveMaxPower    uint8  = 100
)

// demoMicrowave is a microwave oven: OperationalState runs it,
// MicrowaveOvenMode picks Normal or Defrost, MicrowaveOvenControl sets
// cook time and power.
type demoMicrowave struct {
	name string

	mu  sync.Mutex
	dev *device.MicrowaveOven
}

var (
	_ mwocdef.Oven         = (*demoMicrowave)(nil)
	_ opdef.CommandHandler = (*demoMicrowave)(nil)
)

func newDemoMicrowave(name string) *demoMicrowave { return &demoMicrowave{name: name} }

// device builds the microwave.
func (m *demoMicrowave) device(ctx context.Context, opts device.Options) (*device.MicrowaveOven, error) {
	states := []opdef.OperationalStateStruct{
		{OperationalStateId: opdef.OperationalStateStopped},
		{OperationalStateId: opdef.OperationalStateRunning},
		{OperationalStateId: opdef.OperationalStatePaused},
		{OperationalStateId: opdef.OperationalStateError},
	}
	stopped := opdef.OperationalStateStopped
	mode := func(label string, m uint8, tag mwomdef.ModeTag) mwomdef.ModeOptionStruct {
		return mwomdef.ModeOptionStruct{Label: label, Mode: m, ModeTags: []mwomdef.ModeTagStruct{{Value: tag}}}
	}
	modes := []mwomdef.ModeOptionStruct{mode("Normal", microwaveNormal, mwomdef.ModeTagNormal), mode("Defrost", microwaveDefrost, mwomdef.ModeTagDefrost)}
	normal, maxCook, power := microwaveNormal, microwaveMaxCookTime, microwaveMaxPower
	d, err := device.NewMicrowaveOven(ctx, opts,
		opdef.Declare{
			CommandHandler: m,
			Commands:       opdef.Commands{Pause: true, Resume: true, Start: true, Stop: true},
			Initial:        opdef.Patch{OperationalStateList: &states, OperationalState: &stopped},
		},
		mwomdef.Declare{Initial: mwomdef.Patch{SupportedModes: &modes, CurrentMode: &normal}},
		mwocdef.Declare{
			Features: mwocdef.FeaturePowerAsNumber, Oven: m, Commands: mwocdef.Commands{AddMoreTime: true},
			Initial: mwocdef.Patch{MaxCookTime: &maxCook, PowerSetting: &power},
		})
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.dev = d
	m.mu.Unlock()
	return d, nil
}

// oven is the microwave's device.
func (m *demoMicrowave) oven() *device.MicrowaveOven {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dev
}

// OperationalState implements [mwocdef.Oven].
func (m *demoMicrowave) OperationalState(ctx context.Context) uint8 {
	return uint8(m.oven().OperationalState().Get(ctx).OperationalState)
}

// NormalMode implements [mwocdef.Oven]: the mode tagged Normal.
func (m *demoMicrowave) NormalMode(_ context.Context) (uint8, bool) { return microwaveNormal, true }

// SupportedMode implements [mwocdef.Oven].
func (m *demoMicrowave) SupportedMode(_ context.Context, mode uint8) bool {
	return mode == microwaveNormal || mode == microwaveDefrost
}

// StartSupported implements [mwocdef.Oven]: the OperationalState server
// accepts Start.
func (m *demoMicrowave) StartSupported(_ context.Context) bool { return true }

// SetCookingParameters implements [mwocdef.Oven]: the microwave takes the
// mode and, when asked, starts.
func (m *demoMicrowave) SetCookingParameters(ctx context.Context, mode uint8, cookTime uint32, start bool, power, _ *uint8) error {
	if err := m.oven().MicrowaveOvenMode().Set(ctx, mwomdef.Patch{CurrentMode: &mode}); err != nil {
		return err
	}
	attrs := []any{slog.String("device", m.name), slog.Int("mode", int(mode)), slog.Uint64("cook_time", uint64(cookTime)), slog.Bool("start", start)}
	if power != nil {
		attrs = append(attrs, slog.Int("power", int(*power)))
	}
	slog.Info("microwave.parameters", attrs...)
	if start {
		return m.run(ctx, cookTime)
	}
	return nil
}

// ModifyCookTime implements [mwocdef.Oven].
func (m *demoMicrowave) ModifyCookTime(ctx context.Context, cookTime uint32) error {
	slog.Info("microwave.cook_time", slog.String("device", m.name), slog.Uint64("cook_time", uint64(cookTime)))
	if m.OperationalState(ctx) == uint8(opdef.OperationalStateRunning) {
		return m.oven().OperationalState().Set(ctx, opdef.Patch{CountdownTime: new(spec.ValueOf(cookTime))})
	}
	return nil
}

// run starts cooking for cookTime seconds.
func (m *demoMicrowave) run(ctx context.Context, cookTime uint32) error {
	running := opdef.OperationalStateRunning
	return m.oven().OperationalState().Set(ctx, opdef.Patch{OperationalState: &running, CountdownTime: new(spec.ValueOf(cookTime))})
}

// Pause, Stop, Start and Resume implement [opdef.CommandHandler].
func (m *demoMicrowave) Pause(ctx context.Context) (opdef.ErrorStateStruct, error) {
	return m.operate(ctx, opdef.CmdPause)
}

// Stop: see [demoMicrowave.Pause].
func (m *demoMicrowave) Stop(ctx context.Context) (opdef.ErrorStateStruct, error) {
	return m.operate(ctx, opdef.CmdStop)
}

// Start: see [demoMicrowave.Pause].
func (m *demoMicrowave) Start(ctx context.Context) (opdef.ErrorStateStruct, error) {
	return m.operate(ctx, opdef.CmdStart)
}

// Resume: see [demoMicrowave.Pause].
func (m *demoMicrowave) Resume(ctx context.Context) (opdef.ErrorStateStruct, error) {
	return m.operate(ctx, opdef.CmdResume)
}

// operate runs one command: the oven's own state machine keys its moves by
// the command.
func (m *demoMicrowave) operate(ctx context.Context, cmd datatype.CommandID) (opdef.ErrorStateStruct, error) {
	ops := m.oven().OperationalState()
	set := func(st opdef.OperationalStateEnum) error { return ops.Set(ctx, opdef.Patch{OperationalState: &st}) }
	var err error
	switch cmd {
	case opdef.CmdStart:
		err = m.run(ctx, m.oven().MicrowaveOvenControl().Get(ctx).CookTime)
	case opdef.CmdResume:
		err = set(opdef.OperationalStateRunning)
	case opdef.CmdPause:
		err = set(opdef.OperationalStatePaused)
	case opdef.CmdStop:
		running := m.OperationalState(ctx) != uint8(opdef.OperationalStateStopped)
		stopped := opdef.OperationalStateStopped
		err = ops.Set(ctx, opdef.Patch{OperationalState: &stopped, CountdownTime: new(spec.NullOf[uint32]())})
		if err == nil && running {
			err = mountedOnly(ops.RecordOperationCompletion(ctx, opdef.OperationCompletionEvent{CompletionErrorCode: uint8(opdef.ErrorStateNoError)}))
		}
	default:
		return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateCommandInvalidInState}, nil
	}
	if err != nil {
		return opdef.ErrorStateStruct{}, err
	}
	slog.Info("microwave.command", slog.String("device", m.name), slog.Int("command", int(cmd)))
	return opdef.ErrorStateStruct{}, nil
}

// --- device: a laundry dryer ------------------------------------------------

// demoDryer is a laundry dryer: OperationalState runs the cycle,
// LaundryDryerControls picks how dry.
type demoDryer struct {
	name string
	dev  *device.Device
	ops  *opdef.Server
}

func newDemoDryer(name string) *demoDryer { return &demoDryer{name: name} }

// device builds the dryer: Low, Normal and Extra dryness, Normal selected.
func (d *demoDryer) device(ctx context.Context, opts device.Options) (*device.LaundryDryer, error) {
	stopped := opdef.OperationalStateStopped
	levels := []ldcdef.DrynessLevelEnum{ldcdef.DrynessLevelLow, ldcdef.DrynessLevelNormal, ldcdef.DrynessLevelExtra}
	normal := ldcdef.DrynessLevelNormal
	dev, err := device.NewLaundryDryer(ctx, opts,
		opdef.Declare{
			CommandHandler: opCycleOn(ctx, d.name, &d.ops),
			Commands:       opdef.Commands{Start: true, Stop: true},
			Initial:        opdef.Patch{OperationalStateList: cycleStates(), OperationalState: &stopped},
		},
		ldcdef.Declare{
			Initial: ldcdef.Patch{SupportedDrynessLevels: &levels, SelectedDrynessLevel: new(spec.ValueOf(normal))},
			// The dryer takes every level the server lets through.
			OnWrite: func(_ context.Context, next ldcdef.State, _ datatype.AttributeID) error {
				v := -1
				if next.SelectedDrynessLevel != nil {
					v = int(*next.SelectedDrynessLevel)
				}
				slog.Info("dryer.dryness", slog.String("device", d.name), slog.Int("level", v))
				return nil
			},
		})
	if err != nil {
		return nil, err
	}
	d.dev, d.ops = dev.Device, dev.OperationalState()
	return dev, nil
}

// --- device: a cooktop ------------------------------------------------------

// demoCooktop is a cooktop: its own endpoint serves OnOff with the
// OffOnly feature the Cooktop device type mandates — a controller may
// switch it off, never on — and its one cooking zone, a CookSurface part,
// serves TemperatureControl with TemperatureLevel (Low, Medium, High).
// The two features exclude ones the default fleet declares elsewhere
// (OnOff Lighting on the lights, TemperatureControl TemperatureNumber on
// the fridge and the oven), so the certification cases that test them
// (TC-OO-2.6, TC-TCTL-2.3 and 3.3) are scoped to these endpoints.
type demoCooktop struct {
	name string
}

// The cooking zone's levels (TemperatureControl SupportedTemperatureLevels).
var cookSurfaceLevels = []string{"Low", "Medium", "High"}

var _ tcdef.TemperatureSetter = (*demoCooktop)(nil)

func newDemoCooktop(name string) *demoCooktop { return &demoCooktop{name: name} }

// device builds the cooktop, off, with its cooking zone as a part.
func (c *demoCooktop) device(ctx context.Context, opts device.Options) (*device.Cooktop, error) {
	cooktop, err := device.NewCooktop(ctx, opts,
		onoffdef.Declare{Features: onoffdef.FeatureOffOnly, Initial: onoffdef.Patch{OnOff: new(false)}})
	if err != nil {
		return nil, err
	}
	levels, medium := cookSurfaceLevels, uint8(1)
	zone, err := device.NewCookSurface(ctx, partOf(opts, "demo:cooktop:zone"),
		tcdef.Declare{
			Features: tcdef.FeatureTemperatureLevel, TemperatureSetter: c,
			Initial: tcdef.Patch{SupportedTemperatureLevels: &levels, SelectedTemperatureLevel: &medium},
		})
	if err != nil {
		return nil, err
	}
	if err := cooktop.AddPart(zone.Device); err != nil {
		return nil, err
	}
	return cooktop, nil
}

// SetTemperature implements [tcdef.TemperatureSetter]: the zone takes
// every level the server lets through.
func (c *demoCooktop) SetTemperature(_ context.Context, _ *int16, level *uint8) error {
	v := -1
	if level != nil {
		v = int(*level)
	}
	slog.Info("cooktop.level", slog.String("device", c.name), slog.Int("level", v))
	return nil
}
