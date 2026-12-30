// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fan_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/fan"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestServerMatchesTheGeneratedDefinition holds every feature selection
// against matter.js fan-control.element.ts (spectest.CheckServer): each of
// the 64 FeatureMaps, with a sequence its Auto bit admits.
func TestServerMatchesTheGeneratedDefinition(t *testing.T) {
	t.Parallel()
	for f := range fandef.Feature(64) {
		seq := fandef.FanModeSequenceOffLowMedHigh
		if f&fandef.FeatureAuto != 0 {
			seq = fandef.FanModeSequenceOffLowMedHighAuto
		}
		srv, err := fan.New(fan.Config{
			Version: versiontest.Profile(),
			Source:  &device{}, Features: f, Sequence: seq, SpeedMax: 10,
			RockSupport: fandef.RockRockLeftRight, WindSupport: fandef.WindSleepWind,
		})
		if err != nil {
			t.Fatalf("features 0x%X: %v", f, err)
		}
		spectest.CheckServer(t, srv, fandef.Definition(versiontest.Profile()), uint32(f))
	}
}

// TestStepTakesTheGeneratedRequest pins the in-process shape: the
// generated StepRequest is taken with its optional fields Wrap and LowestOff
// absent and present.
func TestStepTakesTheGeneratedRequest(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv := newFull(t, d)
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.CmdStep, fandef.StepRequest{Direction: fandef.StepDirectionIncrease}); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if got := d.last(); got.SpeedSetting == nil || got.SpeedSetting.Value != 1 {
		t.Errorf("Step from 0 resolved to %+v, want SpeedSetting 1", got)
	}
	no, yes := false, true
	req := fandef.StepRequest{Direction: fandef.StepDirectionDecrease, Wrap: &yes, LowestOff: &no}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), fandef.CmdStep, req); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if got := d.last(); got.SpeedSetting == nil || got.SpeedSetting.Value != 10 {
		t.Errorf("Step down with Wrap and without LowestOff from 0 resolved to %+v, want SpeedSetting 10", got)
	}
}

// refusingDevice is a device that refuses a rock, wind or airflow setting.
type refusingDevice struct{ device }

var errRefused = errors.New("refused")

func (r *refusingDevice) ApplyFanSettings(ctx context.Context, p fandef.Patch) error {
	if p.RockSetting != nil || p.WindSetting != nil || p.AirflowDirection != nil {
		return errRefused
	}
	return r.device.ApplyFanSettings(ctx, p)
}

// TestSetterRefusalReachesTheController pins that a host refusing a
// checked RockSetting, WindSetting or AirflowDirection write fails the
// write instead of reporting success.
func TestSetterRefusalReachesTheController(t *testing.T) {
	t.Parallel()
	srv, err := fan.New(fan.Config{
		Version: versiontest.Profile(),
		Source:  &refusingDevice{}, Features: fandef.FeatureRocking | fandef.FeatureWind | fandef.FeatureAirflowDirection,
		Sequence: fandef.FanModeSequenceOffHigh, RockSupport: fandef.RockRockLeftRight, WindSupport: fandef.WindSleepWind,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct {
		attr  datatype.AttributeID
		value any
	}{{fandef.AttrRockSetting, uint8(1)}, {fandef.AttrWindSetting, uint8(1)}, {fandef.AttrAirflowDirection, uint8(1)}} {
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), w.attr, w.value); !errors.Is(err, errRefused) {
			t.Errorf("attribute 0x%04X: %v, want the host's refusal", w.attr, err)
		}
	}
}
