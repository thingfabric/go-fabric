// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022-2026 Project CHIP Authors, Apache-2.0.

package fan_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// genPort is a fan host port in the generated types: its state, and every
// Patch the server applied.
type genPort struct {
	state   fandef.State
	patches []fandef.Patch
	steps   []fandef.StepRequest
}

func (p *genPort) FanState(context.Context) fandef.State { return p.state }

func (p *genPort) ApplyFanSettings(_ context.Context, patch fandef.Patch) error {
	p.patches = append(p.patches, patch)
	return nil
}

func (p *genPort) Step(_ context.Context, req fandef.StepRequest) error {
	p.steps = append(p.steps, req)
	return nil
}

// TestPortInTheGeneratedTypes: a host port in the generated types
// (Config.Source, Config.Stepper — what fancontroldef.Declare carries)
// receives every setting as a Patch, a null setting in Null, the rock,
// wind and airflow settings too, and the Step command as the generated
// request.
func TestPortInTheGeneratedTypes(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	p := &genPort{state: fandef.State{FanMode: fandef.FanModeLow, PercentCurrent: 33}}
	srv, err := fan.New(fan.Config{
		Version: versiontest.Profile(),
		Source:  p, Stepper: p,
		Features:    fandef.FeatureRocking | fandef.FeatureWind | fandef.FeatureAirflowDirection | fandef.FeatureStep | fandef.FeatureAuto,
		Sequence:    fandef.FanModeSequenceOffLowMedHighAuto,
		RockSupport: fandef.RockRockLeftRight, WindSupport: fandef.WindSleepWind,
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.AttrPercentCurrent); v != uint8(33) && v != uint64(33) {
		t.Errorf("PercentCurrent %v, want the port's 33", v)
	}
	writes := []struct {
		attr  datatype.AttributeID
		value any
	}{
		{fandef.AttrFanMode, uint64(fandef.FanModeAuto)},
		{fandef.AttrPercentSetting, uint64(40)},
		{fandef.AttrRockSetting, uint64(fandef.RockRockLeftRight)},
		{fandef.AttrWindSetting, uint64(fandef.WindSleepWind)},
		{fandef.AttrAirflowDirection, uint64(fandef.AirflowDirectionReverse)},
	}
	for _, w := range writes {
		if _, err := srv.MatterWrite(ctx, w.attr, w.value); err != nil {
			t.Fatalf("write 0x%04X: %v", w.attr, err)
		}
	}
	if len(p.patches) != len(writes) {
		t.Fatalf("the port saw %d patches, want %d: %+v", len(p.patches), len(writes), p.patches)
	}
	if auto := p.patches[0]; auto.FanMode == nil || auto.PercentSetting == nil || !auto.PercentSetting.Null {
		t.Errorf("FanMode Auto as %+v, want the mode and the nulled settings", auto)
	}
	if pct := p.patches[1]; pct.PercentSetting == nil || *pct.PercentSetting != spec.ValueOf(uint8(40)) {
		t.Errorf("PercentSetting 40 as %+v", pct)
	}
	if p.patches[2].RockSetting == nil || p.patches[3].WindSetting == nil || p.patches[4].AirflowDirection == nil {
		t.Errorf("rock, wind, airflow as %+v", p.patches[2:])
	}
	wrap := true
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease, Wrap: &wrap}); err != nil {
		t.Fatal(err)
	}
	if len(p.steps) != 1 || p.steps[0].Wrap == nil || !*p.steps[0].Wrap {
		t.Errorf("the Stepper saw %+v, want one Step with Wrap", p.steps)
	}
}

// scribblingPort changes the patch it is handed.
type scribblingPort struct{ genPort }

func (p *scribblingPort) ApplyFanSettings(_ context.Context, patch fandef.Patch) error {
	*patch.FanMode = fandef.FanModeLow
	*patch.PercentSetting = spec.ValueOf(uint8(50))
	return nil
}

// TestPortMayKeepItsPatch: the patch is the host's; what it does with it
// does not change which attributes the write names.
func TestPortMayKeepItsPatch(t *testing.T) {
	t.Parallel()
	half := uint8(50)
	p := &scribblingPort{genPort{state: fandef.State{FanMode: fandef.FanModeLow, PercentSetting: &half}}}
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: p, Sequence: fandef.FanModeSequenceOffLowMedHigh})
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	changed, err := srv.MatterWrite(ctx, fandef.AttrFanMode, uint64(fandef.FanModeOff))
	if err != nil {
		t.Fatal(err)
	}
	if want := []datatype.AttributeID{fandef.AttrFanMode, fandef.AttrPercentSetting}; !slices.Equal(changed, want) {
		t.Errorf("changed %v, want %v", changed, want)
	}
}
