// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Package cluster_test — negative-write and negative-invoke parity suite.
//
// # Purpose
//
// The schema parity tests (TestParity_*) hold cluster IDs and revisions;
// this file holds write and invoke constraints: a row states a write or an
// invoke matter.js refuses, and the IM status this module refuses it with.
// Two FanControl rows (FanMode=Medium on OffLowHigh, RockSetting outside
// RockSupport) state a rule matter.js carries in its model's text only and
// does not enforce.
//
// # How to add a row
//
//  1. Read the relevant matter.js source (cluster element or behavior).
//  2. Add a negativeWriteCase (or negativeInvokeCase) row to the table
//     inside TestNegativeWriteParity / TestNegativeInvokeParity.
//  3. Set wantStatus to the IM status matter.js raises (StatusConstraintError,
//     StatusInvalidCommand, …).
//  4. Cite the matter.js path:line in the row comment.
//  5. Add a complementary positive-control row (accepted boundary value)
//     to TestPositiveWriteControl / TestPositiveInvokeControl to prove
//     the suite is not rejecting everything.
package cluster_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"

	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/cluster/boolcfg"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/modebase"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/spec"
	boolcfgdef "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	dishdef "thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	rvcrundef "thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
)

// statusCoder is a local alias for the im.StatusCodeError interface so this
// file needs no direct knowledge of unexported error types.
type statusCoder interface {
	MatterStatusCode() contract.Status
}

// ── helpers ──────────────────────────────────────────────────────────────────

// newSensitivityServer is a BooleanStateConfiguration with SENSLVL and
// three sensitivity levels.
func newSensitivityServer() *boolcfg.Server {
	srv, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: boolcfgdef.FeatureSensitivityLevel, SupportedSensitivityLevels: 3})
	if err != nil {
		panic(err)
	}
	return srv
}

func newHeatOnlyServer() *thermo.ThermostatServer {
	return mustServer(thermo.NewThermostat(thermo.ThermostatConfig{
		Version:                 versiontest.Profile(),
		Features:                tdef.FeatureHeating,
		AbsMinHeatSetpointLimit: 700,
		AbsMaxHeatSetpointLimit: 3000,
		InitialHeatingSetpoint:  2000,
	}))
}

func newCoolOnlyServer() *thermo.ThermostatServer {
	return mustServer(thermo.NewThermostat(thermo.ThermostatConfig{
		Version:                 versiontest.Profile(),
		Features:                tdef.FeatureCooling,
		AbsMinCoolSetpointLimit: 1600,
		AbsMaxCoolSetpointLimit: 3200,
		InitialCoolingSetpoint:  2600,
	}))
}

// refusingThermostatSink is a Thermostat host that refuses every change,
// as a matter.js host throwing in occupied*Setpoint$Changing /
// systemMode$Changing does.
type refusingThermostatSink struct{}

func (refusingThermostatSink) SetSystemMode(context.Context, tdef.SystemModeEnum) error {
	return errors.New("device refused")
}

func (refusingThermostatSink) SetSetpoint(context.Context, datatype.AttributeID, int16, []tdef.SetpointChange) error {
	return errors.New("device refused")
}

func (refusingThermostatSink) SetTemperatureSetpointHold(context.Context, tdef.TemperatureSetpointHoldEnum) error {
	return errors.New("device refused")
}

func newRefusingThermostatServer() *thermo.ThermostatServer {
	cfg := thermo.DefaultThermostatConfig(versiontest.Profile())
	cfg.Sink = refusingThermostatSink{}
	return mustServer(thermo.NewThermostat(cfg))
}

// refusingMover is a WindowCovering host whose device refuses every
// movement.
type refusingMover struct{}

func (refusingMover) GoTo(context.Context, *uint16, *uint16) error {
	return errors.New("device refused")
}

func (refusingMover) Stop(context.Context) error { return errors.New("device refused") }

func newWindowCoveringServer() *cover.WindowCoveringServer {
	return mustServer(cover.New(cover.Config{
		Version:        versiontest.Profile(),
		Type:           0,
		EndProductType: 0,
		Features:       0x05, // LF (bit 0) + PA_LF (bit 2)
	}))
}

// smokeAlarmSource is a SmokeCoAlarm host that accepts every sensitivity
// write and remembers the level.
type smokeAlarmSource struct{ st smokedef.State }

func (s *smokeAlarmSource) SmokeCOState(context.Context) smokedef.State { return s.st }

func (s *smokeAlarmSource) SetSmokeSensitivityLevel(_ context.Context, level smokedef.SensitivityEnum) error {
	s.st.SmokeSensitivityLevel = level
	return nil
}

func newSmokeAlarmServer() *alarm.Server {
	srv, err := alarm.New(alarm.Config{
		Version:    versiontest.Profile(),
		Source:     &smokeAlarmSource{st: smokedef.State{SmokeSensitivityLevel: smokedef.SensitivityStandard}},
		Features:   smokedef.FeatureSmokeAlarm,
		Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel},
	})
	if err != nil {
		panic(err)
	}
	return srv
}

// fanSource is a FanControl host that accepts every change.
type fanSource struct{ st fandef.State }

func (f *fanSource) FanState(context.Context) fandef.State { return f.st }

func (f *fanSource) ApplyFanSettings(_ context.Context, p fandef.Patch) error {
	if p.FanMode != nil {
		f.st.FanMode = *p.FanMode
	}
	if p.PercentSetting != nil && !p.PercentSetting.Null {
		f.st.PercentSetting = &p.PercentSetting.Value
	}
	if p.SpeedSetting != nil && !p.SpeedSetting.Null {
		f.st.SpeedSetting = &p.SpeedSetting.Value
	}
	if p.RockSetting != nil {
		f.st.RockSetting = *p.RockSetting
	}
	return nil
}

// newFanServer is a fan without Auto (sequence OffLowHigh), with four
// speeds, rocking left-right only, and the Step command.
func newFanServer() *fan.Server {
	srv, err := fan.New(fan.Config{
		Version:     versiontest.Profile(),
		Source:      &fanSource{},
		Features:    fandef.FeatureMultiSpeed | fandef.FeatureRocking | fandef.FeatureStep,
		Sequence:    fandef.FanModeSequenceOffLowHigh,
		SpeedMax:    4,
		RockSupport: fandef.RockRockLeftRight,
	})
	if err != nil {
		panic(err)
	}
	return srv
}

// opstateHost accepts every OperationalState command.
type opstateHost struct{}

func (opstateHost) HandleOperationalCommand(context.Context, opstate.Command) (opstate.ErrorState, error) {
	return opstate.ErrorState{}, nil
}

// newOpStateServer is a washer's OperationalState with Stop alone, or an
// RVC's with Pause / Resume / GoHome, running.
func newOpStateServer(rvc bool) *opstate.Server {
	states := []opstate.StateEntry{{ID: opstate.StateStopped}, {ID: opstate.StateRunning}, {ID: opstate.StatePaused}, {ID: opstate.StateError}}
	build, cmds := opstate.NewOperationalState, []datatype.CommandID{opdef.CmdStop}
	if rvc {
		states = append(states, opstate.StateEntry{ID: opstate.StateSeekingCharger})
		build, cmds = opstate.NewRvcOperationalState, []datatype.CommandID{opdef.CmdPause, opdef.CmdResume, rvcopdef.CmdGoHome}
	}
	srv, err := build(opstate.Config{Version: versiontest.Profile(), Handler: opstateHost{}, Commands: cmds, States: states, State: opstate.StateRunning})
	if err != nil {
		panic(err)
	}
	return srv
}

// modeHost accepts every mode change.
type modeHost struct{}

func (modeHost) ChangeToMode(context.Context, uint8) (modebase.Status, string, error) {
	return modebase.Status(rvcrundef.ModeChangeStatusSuccess), "", nil
}

// newDishwasherModeServer is a DishwasherMode with Normal (0) and Heavy (1).
func newDishwasherModeServer() *modebase.Server {
	srv, err := modebase.NewDishwasherMode(modebase.Config{Version: versiontest.Profile(), Changer: modeHost{}, SupportedModes: []modebase.ModeOption{
		{Label: "Normal", Mode: 0, Tags: []modebase.ModeTag{{Value: modebase.DishwasherTagNormal}}},
		{Label: "Heavy", Mode: 1, Tags: []modebase.ModeTag{{Value: modebase.DishwasherTagHeavy}}},
	}})
	if err != nil {
		panic(err)
	}
	return srv
}

// pumpSource is a PumpConfigurationAndControl host that accepts every
// write.
type pumpSource struct{ st pumpdef.State }

func (p *pumpSource) PumpState(context.Context) pumpdef.State { return p.st }

func (p *pumpSource) SetOperationMode(_ context.Context, m pumpdef.OperationModeEnum) error {
	p.st.OperationMode = m
	return nil
}

func (p *pumpSource) SetControlMode(_ context.Context, m pumpdef.ControlModeEnum) error {
	p.st.ControlMode = m
	return nil
}

func (p *pumpSource) SetLifetimeRunningHours(_ context.Context, h *uint32) error {
	p.st.LifetimeRunningHours = h
	return nil
}

// newPumpServer is a constant-pressure pump without SPD or LOCAL, serving
// ControlMode and LifetimeRunningHours.
func newPumpServer() *pump.Server {
	srv, err := pump.New(pump.Config{
		Version:    versiontest.Profile(),
		Source:     &pumpSource{},
		Features:   pumpdef.FeatureConstantPressure,
		Attributes: []datatype.AttributeID{pumpdef.AttrControlMode, pumpdef.AttrLifetimeRunningHours},
	})
	if err != nil {
		panic(err)
	}
	return srv
}

// ── negative write cases ─────────────────────────────────────────────────────

type negativeWriteCase struct {
	name  string
	build func() interface {
		MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
	}
	attrID     datatype.AttributeID
	value      any
	wantStatus contract.Status
}

// TestNegativeWriteParity asserts that each listed attribute write is
// refused by this module with the row's IM status code.
//
// Each row cites the matter.js source the rule comes from. matter.js
// refuses the write too, except in the two FanControl rows that cite
// fan-control.resource.ts, whose rule it carries as text only.
// Positive-control rows live in TestPositiveWriteControl.
func TestNegativeWriteParity(t *testing.T) {
	t.Parallel()

	cases := []negativeWriteCase{
		{
			// Mirrors matter.js packages/model/src/aspects/Constraint.ts:969-1096
			// (evaluate) at 2fc8945be: "max supportedSensitivityLevels - 1"
			// is computed against the served SupportedSensitivityLevels (3)
			// by the generated checks. connectedhomeip refuses it too
			// (SetCurrentSensitivityLevel, BooleanStateConfigurationCluster.cpp:321-324).
			name: "BooleanStateConfiguration/CurrentSensitivityLevel at SupportedSensitivityLevels → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newSensitivityServer()
			},
			attrID:     boolcfgdef.AttrCurrentSensitivityLevel,
			value:      uint64(3),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1326
			// #assertSetpointWithinLimits — rejects values above MaxHeatSetpointLimit.
			name: "Thermostat/OccupiedHeatingSetpoint above maxHeat → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newHeatOnlyServer()
			},
			attrID:     0x0012, // OccupiedHeatingSetpoint
			value:      int16(3001),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1326
			// #assertSetpointWithinLimits — rejects values below MinHeatSetpointLimit.
			name: "Thermostat/OccupiedHeatingSetpoint below minHeat → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newHeatOnlyServer()
			},
			attrID:     0x0012, // OccupiedHeatingSetpoint
			value:      int16(699),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1103-1111
			// #assertSystemModeChanging — CoolingOnly sequence forbids SystemMode=Heat(4).
			name: "Thermostat/SystemMode=Heat(4) on CoolingOnly server → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newCoolOnlyServer()
			},
			attrID:     0x001C, // SystemMode
			value:      uint8(4),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1068
			// (2fc8945be): a host refusing in occupiedHeatingSetpoint$Changing
			// fails the write; thermo.Sink is its Go form, a plain error → Failure.
			name: "Thermostat/OccupiedHeatingSetpoint refused by the host Sink → Failure",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newRefusingThermostatServer()
			},
			attrID:     0x0012, // OccupiedHeatingSetpoint
			value:      int16(2100),
			wantStatus: contract.StatusFailure,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:1088
			// (2fc8945be): a host refusing in systemMode$Changing fails the write.
			name: "Thermostat/SystemMode refused by the host Sink → Failure",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newRefusingThermostatServer()
			},
			attrID:     0x001C, // SystemMode
			value:      uint8(4),
			wantStatus: contract.StatusFailure,
		},
		{
			// Mirrors matter.js packages/model/src/standard/elements/window-covering-cluster.element.ts:95
			// liftPercent100thsValue, a percent100ths ("max 10000", percent100ths.element.ts:12).
			name: "WindowCovering/GoToLiftPercentage liftPercent100ths > 10000 → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				// GoToLiftPercentage is a command, not an attribute: the
				// constraint is held by MatterInvoke and covered in
				// TestNegativeInvokeParity. The row is a pointer to it and is
				// skipped here.
				return newWindowCoveringServer()
			},
			attrID:     0xFFFF, // sentinel — skip: constraint is on invoke, not write
			value:      nil,
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js
			// packages/model/src/standard/elements/window-covering-cluster.element.ts:78-81
			// Mode attribute constraint "max 15".
			name: "WindowCovering/Mode write > 15 → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newWindowCoveringServer()
			},
			attrID:     wcdef.AttrMode, // 0x0017
			value:      uint8(16),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:172-175
			// (2fc8945be): #handleModeChanging refuses CalibrationMode without
			// supportsCalibration (default false, :620).
			name: "WindowCovering/Mode CalibrationMode without calibration → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newWindowCoveringServer()
			},
			attrID:     wcdef.AttrMode, // 0x0017
			value:      uint8(0x02),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// matter.js fan-control.element.ts:106 — FanModeEnum Auto has
			// conformance "AUT"; matter.js rejects a member whose
			// conformance fails with ConstraintError
			// (EnumValueConformanceError, protocol/src/action/errors.ts).
			name: "FanControl/FanMode=Auto without AUT → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrFanMode,
			value:      uint64(fandef.FanModeAuto),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// fan-control.resource.ts:48-51 + :62-63 — Medium is offered
			// only by sequences 0 and 2; any other value is CONSTRAINT_ERROR.
			name: "FanControl/FanMode=Medium on OffLowHigh → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrFanMode,
			value:      uint64(fandef.FanModeMedium),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// fan-control.element.ts:39 — PercentSetting "max 100".
			name: "FanControl/PercentSetting=101 → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrPercentSetting,
			value:      uint64(101),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// fan-control.element.ts:48 — SpeedSetting "max speedMax".
			name: "FanControl/SpeedSetting > SpeedMax → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrSpeedSetting,
			value:      uint64(5),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// fan-control.resource.ts:162-164 — a RockSetting bit not in
			// RockSupport is CONSTRAINT_ERROR.
			name: "FanControl/RockSetting outside RockSupport → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrRockSetting,
			value:      uint64(fandef.RockRockUpDown),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// fan-control.element.ts:41 — PercentCurrent is access "R V".
			name: "FanControl/PercentCurrent write → UnsupportedWrite",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newFanServer()
			},
			attrID:     fandef.AttrPercentCurrent,
			value:      uint64(10),
			wantStatus: contract.StatusUnsupportedWrite,
		},
		{
			// matter.js pump-configuration-and-control.element.ts:146 —
			// OperationModeEnum Minimum is conformance "SPD"; the resource
			// (pump-configuration-and-control.resource.ts:250-274) answers an
			// unsupported mode with CONSTRAINT_ERROR.
			name: "PumpConfigurationAndControl/OperationMode=Minimum without SPD → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newPumpServer()
			},
			attrID:     pumpdef.AttrOperationMode,
			value:      uint64(pumpdef.OperationModeMinimum),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// pump-configuration-and-control.element.ts:156 — ControlMode
			// ConstantFlow is conformance "FLW"
			// (pump-configuration-and-control.resource.ts:278-289).
			name: "PumpConfigurationAndControl/ControlMode=ConstantFlow without FLW → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newPumpServer()
			},
			attrID:     pumpdef.AttrControlMode,
			value:      uint64(pumpdef.ControlModeConstantFlow),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// pump-configuration-and-control.element.ts:94-97 —
			// LifetimeRunningHours is a nullable uint24: 0xFFFFFF is the null
			// sentinel, outside the value range
			// (pump-configuration-and-control.resource.ts:221).
			name: "PumpConfigurationAndControl/LifetimeRunningHours=0xFFFFFF → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newPumpServer()
			},
			attrID:     pumpdef.AttrLifetimeRunningHours,
			value:      uint64(0xFFFFFF),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// matter.js smoke-co-alarm-cluster.element.ts:44 + :82-87 —
			// SmokeSensitivityLevel is a SensitivityEnum (High 0, Standard
			// 1, Low 2); any other value is refused with
			// UnknownEnumValueError (createEnumValidator,
			// state/validation/ValueValidator.ts:162-185), a CONSTRAINT_ERROR.
			name: "SmokeCoAlarm/SmokeSensitivityLevel=3 → ConstraintError",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newSmokeAlarmServer()
			},
			attrID:     smokedef.AttrSmokeSensitivityLevel,
			value:      uint64(3),
			wantStatus: contract.StatusConstraintError,
		},
		{
			// smoke-co-alarm-cluster.element.ts:28 — ExpressedState is
			// access "R V".
			name: "SmokeCoAlarm/ExpressedState write → UnsupportedWrite",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newSmokeAlarmServer()
			},
			attrID:     smokedef.AttrExpressedState,
			value:      uint64(0),
			wantStatus: contract.StatusUnsupportedWrite,
		},
		{
			// operational-state.element.ts:40 — OperationalState is
			// access "R V"; matter.js AttributeWriteResponse answers
			// UnsupportedWrite.
			name: "OperationalState/OperationalState write → UnsupportedWrite",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newOpStateServer(false)
			},
			attrID:     opdef.AttrOperationalState,
			value:      uint64(opstate.StateStopped),
			wantStatus: contract.StatusUnsupportedWrite,
		},
		{
			// rvc-operational-state.element.ts: OperationalError is
			// inherited "R V".
			name: "RvcOperationalState/OperationalError write → UnsupportedWrite",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newOpStateServer(true)
			},
			attrID:     opdef.AttrOperationalError,
			value:      map[uint8]any{0: uint64(0)},
			wantStatus: contract.StatusUnsupportedWrite,
		},
		{
			// mode-base.element.ts:34 — CurrentMode is "R V".
			name: "DishwasherMode/CurrentMode write → UnsupportedWrite",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newDishwasherModeServer()
			},
			attrID:     rvcrundef.AttrCurrentMode,
			value:      uint64(1),
			wantStatus: contract.StatusUnsupportedWrite,
		},
		{
			// dishwasher-mode.element.ts — StartUpMode is "X": not an
			// attribute of the server.
			name: "DishwasherMode/StartUpMode write → UnsupportedAttribute",
			build: func() interface {
				MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
			} {
				return newDishwasherModeServer()
			},
			attrID:     0x0002,
			value:      uint64(1),
			wantStatus: contract.StatusUnsupportedAttribute,
		},
	}

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Skip rows that delegate to TestNegativeInvokeParity.
			if tc.attrID == 0xFFFF {
				t.Skip("constraint is on invoke path — see TestNegativeInvokeParity")
			}

			srv := tc.build()
			_, err := srv.MatterWrite(ctx, tc.attrID, tc.value)
			if err == nil {
				t.Fatalf("MatterWrite: expected error with status %s, got nil", tc.wantStatus)
			}
			sc, ok := err.(statusCoder)
			if !ok {
				t.Fatalf("MatterWrite error %v does not implement MatterStatusCode()", err)
			}
			if got := sc.MatterStatusCode(); got != tc.wantStatus {
				t.Errorf("MatterStatusCode() = %s (0x%02X), want %s (0x%02X)", got, uint8(got), tc.wantStatus, uint8(tc.wantStatus))
			}
		})
	}
}

// ── negative invoke cases ─────────────────────────────────────────────────────

type negativeInvokeCase struct {
	name  string
	build func() interface {
		MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
	}
	cmdID      datatype.CommandID
	fields     any
	wantStatus contract.Status
}

// TestNegativeInvokeParity asserts that Matter commands matter.js rejects
// are also rejected by this module with the correct IM status code.
func TestNegativeInvokeParity(t *testing.T) {
	t.Parallel()

	cases := []negativeInvokeCase{
		{
			// matter.js fan-control.element.ts:71 + :88-92 — Direction is a
			// StepDirectionEnum (Increase 0, Decrease 1); an undefined
			// member is UnknownEnumValueError, ConstraintError.
			name: "FanControl/Step Direction=2 → ConstraintError",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newFanServer()
			},
			cmdID:      fandef.CmdStep,
			fields:     fandef.StepRequest{Direction: 2},
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:406-411
			// setpointRaiseLower — mode=Heat without HEAT feature → InvalidCommand.
			// Heat is 0x0 per SetpointRaiseLowerModeEnum
			// (thermostat-cluster.element.ts:519).
			name: "Thermostat/SetpointRaiseLower mode=Heat without HEAT feature → InvalidCommand",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newCoolOnlyServer()
			},
			cmdID:      0x00, // SetpointRaiseLower
			fields:     tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeHeat, Amount: 5},
			wantStatus: contract.StatusInvalidCommand,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/thermostat/ThermostatServer.ts:406-438
			// (2fc8945be): setpointRaiseLower assigns the setpoints, which pass
			// occupied*Setpoint$Changing (:1068-1075) where a host refuses.
			name: "Thermostat/SetpointRaiseLower refused by the host Sink → Failure",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newRefusingThermostatServer()
			},
			cmdID:      0x00, // SetpointRaiseLower
			fields:     tdef.SetpointRaiseLowerRequest{Mode: tdef.SetpointRaiseLowerModeBoth, Amount: 5},
			wantStatus: contract.StatusFailure,
		},
		{
			// Mirrors matter.js
			// packages/model/src/standard/elements/window-covering-cluster.element.ts:90-97
			// GoToLiftPercentage LiftPercent100thsValue: constraint "desc", its
			// percent100ths type bounds it at 10000.
			name: "WindowCovering/GoToLiftPercentage liftPercent100ths > 10000 → ConstraintError",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newWindowCoveringServer()
			},
			cmdID:      wcdef.CmdGoToLiftPercentage, // 0x05
			fields:     wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 10001},
			wantStatus: contract.StatusConstraintError,
		},
		{
			// Mirrors matter.js packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:289-292
			// (2fc8945be): #assertMotionLockStatus answers Busy in MaintenanceMode.
			name: "WindowCovering/DownOrClose in MaintenanceMode → Busy",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				srv := newWindowCoveringServer()
				if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode, uint8(0x04)); err != nil {
					panic(err)
				}
				return srv
			},
			cmdID:      wcdef.CmdDownOrClose,
			fields:     nil,
			wantStatus: contract.StatusBusy,
		},
		{
			// Mirrors matter.js
			// packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:448-453
			// (2fc8945be): a host's handleMovement that throws fails the command;
			// cover.Mover is its Go form, an error → Failure.
			name: "WindowCovering/UpOrOpen refused by the host Mover → Failure",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return mustServer(cover.New(cover.Config{Version: versiontest.Profile(), Features: 0x05, Mover: refusingMover{}}))
			},
			cmdID:      wcdef.CmdUpOrOpen,
			wantStatus: contract.StatusFailure,
		},
		{
			// rvc-operational-state.element.ts:23 — Start is "X" in the
			// derivation: not in AcceptedCommandList, UnsupportedCommand.
			name: "RvcOperationalState/Start → UnsupportedCommand",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newOpStateServer(true)
			},
			cmdID:      opdef.CmdStart,
			wantStatus: contract.StatusUnsupportedCommand,
		},
		{
			// operational-state.element.ts:65-68 — Start is "O"; a server
			// that does not support it does not accept it.
			name: "OperationalState/Start on a Stop-only server → UnsupportedCommand",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newOpStateServer(false)
			},
			cmdID:      opdef.CmdStart,
			wantStatus: contract.StatusUnsupportedCommand,
		},
		{
			// mode-base.element.ts:49 — NewMode is mandatory; a request the
			// schema does not decode is InvalidCommand.
			name: "DishwasherMode/ChangeToMode without NewMode → InvalidCommand",
			build: func() interface {
				MatterInvoke(context.Context, datatype.CommandID, any) (any, error)
			} {
				return newDishwasherModeServer()
			},
			cmdID:      rvcrundef.CmdChangeToMode,
			fields:     map[uint8]any{},
			wantStatus: contract.StatusInvalidCommand,
		},
	}

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := tc.build()
			_, err := srv.MatterInvoke(ctx, tc.cmdID, tc.fields)
			if err == nil {
				t.Fatalf("MatterInvoke: expected error with status %s, got nil", tc.wantStatus)
			}
			sc, ok := err.(statusCoder)
			if !ok {
				t.Fatalf("MatterInvoke error %v does not implement MatterStatusCode()", err)
			}
			if got := sc.MatterStatusCode(); got != tc.wantStatus {
				t.Errorf("MatterStatusCode() = %s (0x%02X), want %s (0x%02X)", got, uint8(got), tc.wantStatus, uint8(tc.wantStatus))
			}
		})
	}
}

// ── positive control cases ────────────────────────────────────────────────────

// TestPositiveWriteControl verifies that boundary values matter.js ACCEPTS are
// not rejected by this module.  These rows guard against over-rejection: if any of
// these fail, the negative-write suite is broken and rejecting valid writes.
func TestPositiveWriteControl(t *testing.T) {
	t.Parallel()

	t.Run("Thermostat/OccupiedHeatingSetpoint == maxHeat accepted", func(t *testing.T) {
		t.Parallel()
		// maxHeat = 3000; write exactly 3000 → must succeed.
		srv := newHeatOnlyServer()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012, int16(3000)); err != nil {
			t.Fatalf("write at maxHeat boundary: %v", err)
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0012)
		if !ok {
			t.Fatal("OccupiedHeatingSetpoint read after boundary write: ok=false")
		}
		if v.(int16) != 3000 {
			t.Errorf("OccupiedHeatingSetpoint = %d, want 3000", v.(int16))
		}
	})

	t.Run("BooleanStateConfiguration/CurrentSensitivityLevel == SupportedSensitivityLevels - 1 accepted", func(t *testing.T) {
		t.Parallel()
		// "max supportedSensitivityLevels - 1" with 3 levels admits 2.
		if _, err := newSensitivityServer().MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), boolcfgdef.AttrCurrentSensitivityLevel, uint64(2)); err != nil {
			t.Fatalf("write at the computed bound: %v", err)
		}
	})

	t.Run("WindowCovering/Mode write == 15 accepted, CalibrationMode cleared", func(t *testing.T) {
		t.Parallel()
		// Mode constraint max 15; write exactly 15 → must succeed.
		srv := newWindowCoveringServer()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode, uint8(15)); err != nil {
			t.Fatalf("write Mode=15 (boundary): %v", err)
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrMode)
		if !ok {
			t.Fatal("Mode read after boundary write: ok=false")
		}
		// MaintenanceMode clears CalibrationMode beside it (matter.js
		// WindowCoveringServer.ts:164-166): 15 is stored as 13.
		if v.(uint8) != 13 {
			t.Errorf("Mode = %d, want 13", v.(uint8))
		}
	})
}

// TestPositiveWriteControlApplicationClusters holds the accepted
// boundaries of the application clusters' writable attributes.
func TestPositiveWriteControlApplicationClusters(t *testing.T) {
	t.Parallel()

	t.Run("FanControl/PercentSetting == 100 and SpeedSetting == SpeedMax accepted", func(t *testing.T) {
		t.Parallel()
		srv := newFanServer()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrPercentSetting, uint64(100)); err != nil {
			t.Fatalf("PercentSetting 100: %v", err)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrSpeedSetting, uint64(4)); err != nil {
			t.Fatalf("SpeedSetting 4 (SpeedMax): %v", err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrPercentSetting); v != uint8(100) {
			t.Errorf("PercentSetting after SpeedSetting=SpeedMax = %v, want 100 (speed rule)", v)
		}
	})

	t.Run("PumpConfigurationAndControl/ControlMode == ConstantPressure and LifetimeRunningHours == 0xFFFFFE accepted", func(t *testing.T) {
		t.Parallel()
		srv := newPumpServer()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrControlMode, uint64(pumpdef.ControlModeConstantPressure)); err != nil {
			t.Fatalf("ControlMode ConstantPressure: %v", err)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrLifetimeRunningHours, uint64(0xFFFFFE)); err != nil {
			t.Fatalf("LifetimeRunningHours 0xFFFFFE: %v", err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrLifetimeRunningHours); v != uint32(0xFFFFFE) {
			t.Errorf("LifetimeRunningHours = %v", v)
		}
	})

	t.Run("SmokeCoAlarm/SmokeSensitivityLevel == Low(2) accepted", func(t *testing.T) {
		t.Parallel()
		srv := newSmokeAlarmServer()
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil {
			t.Fatalf("write Low: %v", err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.AttrSmokeSensitivityLevel); v != uint8(smokedef.SensitivityLow) {
			t.Errorf("SmokeSensitivityLevel = %v, want 2", v)
		}
	})
}

// TestPositiveInvokeControl verifies that boundary command arguments
// matter.js accepts are not rejected by this module.
func TestPositiveInvokeControl(t *testing.T) {
	t.Parallel()

	t.Run("DishwasherMode/ChangeToMode Heavy answered Success", func(t *testing.T) {
		t.Parallel()
		srv := newDishwasherModeServer()
		resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrundef.CmdChangeToMode, dishdef.ChangeToModeRequest{NewMode: 1})
		if err != nil || resp.(dishdef.ChangeToModeResponse).Status != 0 {
			t.Fatalf("ChangeToMode 1: %+v, %v", resp, err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcrundef.AttrCurrentMode); v != uint8(1) {
			t.Errorf("CurrentMode = %v", v)
		}
	})

	t.Run("RvcOperationalState/GoHome while Running answered NoError", func(t *testing.T) {
		t.Parallel()
		resp, err := newOpStateServer(true).MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), rvcopdef.CmdGoHome, nil)
		if err != nil {
			t.Fatalf("GoHome: %v", err)
		}
		if r := resp.(rvcopdef.OperationalCommandResponse); r.CommandResponseState.ErrorStateId != 0 {
			t.Errorf("GoHome = %+v, want NoError", r)
		}
	})

	t.Run("WindowCovering/GoToLiftPercentage == 10000 accepted", func(t *testing.T) {
		t.Parallel()
		// liftPercent100ths == 10000 is the maximum valid value (fully closed).
		srv := newWindowCoveringServer()
		_, err := srv.MatterInvoke(
			context.Background(),
			wcdef.CmdGoToLiftPercentage,
			wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 10000},
		)
		if err != nil {
			t.Fatalf("GoToLiftPercentage(10000) boundary: %v", err)
		}
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrCurrentPositionLiftPercent100ths)
		if !ok {
			t.Fatal("CurrentPositionLiftPercent100ths read after invoke: ok=false")
		}
		if v.(uint16) != 10000 {
			t.Errorf("CurrentPositionLiftPercent100ths = %d, want 10000", v.(uint16))
		}
	})
}

// TestEnumManufacturerRangeParity holds the manufacturer ranges the
// snapshot carries as enum range members (matter.js 2fc8945be:
// mode-base.element.ts ModeChangeStatus MfgCodes 128..191 and ModeTag
// MfgTags 32768..49151, operational-state.element.ts OperationalStateEnum
// ManufacturerStates and ErrorStateEnum ManufacturerError 128..191,
// closure-control.element.ts ClosureErrorEnum ManufacturerError 128..191)
// to matter.js's enum validator: a value inside a range is valid, the first
// value past it is UnknownEnumValueError, Status.ConstraintError
// (packages/node/src/behavior/state/validation/ValueValidator.ts:162-185,
// packages/protocol/src/action/errors.ts:99-103).
//
// No enum of these backs a writable attribute (every one is read-only or
// sits inside a read-only struct), so the rows go against
// spec.EnumSupported for each shape and, where an attribute is typed by the
// enum directly, against specserver.Elements.CheckValue — the value checks
// ValidateWrite makes after access.
func TestEnumManufacturerRangeParity(t *testing.T) {
	t.Parallel()
	ctx := spec.Context(opdef.Definition(versiontest.Profile()), 0)
	for _, c := range []struct {
		name   string
		def    *spec.Enum
		lo, hi uint64
	}{
		{"RvcRunMode.ModeChangeStatus.MfgCodes", rvcrundef.ModeChangeStatusDef(versiontest.Profile()), 128, 191},
		{"RvcRunMode.ModeTag.MfgTags", rvcrundef.ModeTagDef(versiontest.Profile()), 32768, 49151},
		{"DishwasherMode.ModeTag.MfgTags", dishdef.ModeTagDef(versiontest.Profile()), 32768, 49151},
		{"OperationalState.OperationalStateEnum.ManufacturerStates", opdef.OperationalStateEnumDef(versiontest.Profile()), 128, 191},
		{"OperationalState.ErrorStateEnum.ManufacturerError", opdef.ErrorStateEnumDef(versiontest.Profile()), 128, 191},
		{"RvcOperationalState.ErrorStateEnum.ManufacturerError", rvcopdef.ErrorStateEnumDef(versiontest.Profile()), 128, 191},
		{"ClosureControl.ClosureErrorEnum.ManufacturerError", closuredef.ClosureErrorEnumDef(versiontest.Profile()), 128, 191},
	} {
		for _, v := range []uint64{c.lo, c.hi} {
			if !spec.EnumSupported(c.def, v, ctx) {
				t.Errorf("%s: %d refused, matter.js accepts it", c.name, v)
			}
		}
		if spec.EnumSupported(c.def, c.hi+1, ctx) {
			t.Errorf("%s: %d accepted, matter.js answers ConstraintError", c.name, c.hi+1)
		}
		// The value just below each range is not a named value either.
		if spec.EnumSupported(c.def, c.lo-1, ctx) {
			t.Errorf("%s: %d accepted, matter.js answers ConstraintError", c.name, c.lo-1)
		}
	}

	inst, err := specserver.NewElements(opdef.Definition(versiontest.Profile()), specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.CheckValue(opdef.AttrOperationalState, uint8(191), nil); err != nil {
		t.Errorf("OperationalState 191 (ManufacturerStates): %v", err)
	}
	_, err = inst.CheckValue(opdef.AttrOperationalState, uint8(192), nil)
	var sc statusCoder
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
		t.Errorf("OperationalState 192: err = %v, want CONSTRAINT_ERROR", err)
	}
	// A read-only attribute stays UNSUPPORTED_WRITE whatever the value.
	_, err = inst.ValidateWrite(opdef.AttrOperationalState, uint8(191), nil)
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusUnsupportedWrite {
		t.Errorf("write OperationalState 191: err = %v, want UNSUPPORTED_WRITE", err)
	}
}
