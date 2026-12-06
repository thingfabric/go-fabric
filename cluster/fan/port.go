// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package fan

import (
	"context"

	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// portSource is the host port in the generated types — fandef.StateSource
// and, optionally, fandef.Stepper, what fancontroldef.Declare carries — as
// the [source] the server reads and drives: FanState is the generated
// fanState, every setting the server applies one ApplyFanSettings with a
// Patch, the rock, wind and airflow settings included.
type portSource struct{ p fandef.StateSource }

// portStepper is a [portSource] whose host also steps ([fandef.Stepper]).
type portStepper struct {
	portSource
	step fandef.Stepper
}

var (
	_ source         = portSource{}
	_ rockSetter     = portSource{}
	_ windSetter     = portSource{}
	_ airflowSetter  = portSource{}
	_ fandef.Stepper = portStepper{}
)

// sourceOf returns the port as the server's source.
func sourceOf(p fandef.StateSource, step fandef.Stepper) source {
	if step != nil {
		return portStepper{portSource{p}, step}
	}
	return portSource{p}
}

// FanState implements [source].
func (s portSource) FanState() fanState {
	st := s.p.FanState()
	return fanState{
		FanMode: st.FanMode, PercentSetting: st.PercentSetting, PercentCurrent: st.PercentCurrent,
		SpeedSetting: st.SpeedSetting, SpeedCurrent: st.SpeedCurrent,
		RockSetting: st.RockSetting, WindSetting: st.WindSetting, AirflowDirection: st.AirflowDirection,
	}
}

// ApplyFanSettings implements [source]: the settings as a Patch, a
// null setting in Null.
func (s portSource) ApplyFanSettings(ctx context.Context, set settings) error {
	p := fandef.Patch{FanMode: set.FanMode}
	setting := func(v *setting, attr datatype.AttributeID) *uint8 {
		switch {
		case v == nil:
			return nil
		case v.Null:
			p.Null = append(p.Null, attr)
			return nil
		default:
			value := v.Value
			return &value
		}
	}
	p.PercentSetting = setting(set.PercentSetting, fandef.AttrPercentSetting)
	p.SpeedSetting = setting(set.SpeedSetting, fandef.AttrSpeedSetting)
	return s.p.ApplyFanSettings(ctx, p)
}

// SetRockSetting implements [rockSetter].
func (s portSource) SetRockSetting(ctx context.Context, rock fandef.RockBitmap) error {
	return s.p.ApplyFanSettings(ctx, fandef.Patch{RockSetting: &rock})
}

// SetWindSetting implements [windSetter].
func (s portSource) SetWindSetting(ctx context.Context, wind fandef.WindBitmap) error {
	return s.p.ApplyFanSettings(ctx, fandef.Patch{WindSetting: &wind})
}

// SetAirflowDirection implements [airflowSetter].
func (s portSource) SetAirflowDirection(ctx context.Context, dir fandef.AirflowDirectionEnum) error {
	return s.p.ApplyFanSettings(ctx, fandef.Patch{AirflowDirection: &dir})
}

// Step implements [fandef.Stepper].
func (s portStepper) Step(ctx context.Context, req fandef.StepRequest) error {
	return s.step.Step(ctx, req)
}

// stepRequestOf is the decoded Step as the generated request a [fandef.Stepper]
// takes.
func stepRequestOf(req stepRequest) fandef.StepRequest {
	wrap, lowestOff := req.wrap, req.lowestOff
	return fandef.StepRequest{Direction: req.direction, Wrap: &wrap, LowestOff: &lowestOff}
}
