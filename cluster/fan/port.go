// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fan

import (
	"context"

	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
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
func (s portSource) FanState(ctx context.Context) fanState {
	st := s.p.FanState(ctx)
	return fanState{
		FanMode: st.FanMode, PercentSetting: st.PercentSetting, PercentCurrent: st.PercentCurrent,
		SpeedSetting: st.SpeedSetting, SpeedCurrent: st.SpeedCurrent,
		RockSetting: st.RockSetting, WindSetting: st.WindSetting, AirflowDirection: st.AirflowDirection,
	}
}

// ApplyFanSettings implements [source]: the settings as a Patch, a
// null setting as its spec.NullOf. The patch holds copies: the server
// reads its settings after the port returned (MatterWrite), so the host
// gets none of its pointers.
func (s portSource) ApplyFanSettings(ctx context.Context, set settings) error {
	return s.p.ApplyFanSettings(ctx, fandef.Patch{
		FanMode:        copyOf(set.FanMode),
		PercentSetting: nullableCopy(set.PercentSetting),
		SpeedSetting:   nullableCopy(set.SpeedSetting),
	})
}

// copyOf is a pointer to a copy of what p points to; nil for nil.
func copyOf[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// nullableCopy is a setting as a Patch field: a copy, nil for nil.
func nullableCopy(v *setting) *spec.Nullable[uint8] {
	if v == nil {
		return nil
	}
	return &spec.Nullable[uint8]{Value: v.Value, Null: v.Null}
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
