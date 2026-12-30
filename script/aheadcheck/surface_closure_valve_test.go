// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/surface"
)

// measureMover is a ClosureControl Mover with every capability interface.
type measureMover struct{}

func (measureMover) MoveTo(context.Context, ccldef.TargetPositionEnum) error { return nil }
func (measureMover) Stop(context.Context) error                              { return nil }
func (measureMover) LatchControlModes() ccldef.LatchControlModesBitmap       { return 0 }
func (measureMover) Latch(context.Context, bool) error                       { return nil }
func (measureMover) SetSpeed(context.Context, ccldef.ThreeLevelAutoEnum) error {
	return nil
}
func (measureMover) Calibrate(context.Context) error { return nil }

// measureClosure builds a Positioning ClosureControl through the device
// layer with the row enabled, with or without MotionLatching, Speed and
// Calibration — the row's features but Instantaneous, which Speed's
// "[PS & !IS]" excludes beside them.
func measureClosure(t *testing.T, row string, with bool) surface.Cluster {
	t.Helper()
	features := ccldef.FeaturePositioning
	if with {
		features |= closure.AheadFeatures &^ ccldef.FeatureInstantaneous
	}
	p := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(closure.Ahead.IDs()...)}
	d, err := device.NewClosure(context.Background(), device.Options{StableKey: endpoint.StringKey("cc"), Name: "cc", Surface: p},
		ccldef.Declare{Features: features, Mover: measureMover{}})
	if err != nil {
		t.Fatalf("%s: %v", row, err)
	}
	return endpoint.ClusterSurface(versiontest.Profile(), d.Server(ccldef.ClusterID))
}

// measureValveSource is a valve StateSource with a level.
type measureValveSource struct{}

func (measureValveSource) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) {
	return 0, false
}

func (measureValveSource) TargetState(context.Context) (valvedef.ValveStateEnum, bool) {
	return 0, false
}
func (measureValveSource) OpenDuration(context.Context) (uint32, bool)           { return 0, false }
func (measureValveSource) RemainingDuration(context.Context) (uint32, bool)      { return 0, false }
func (measureValveSource) DefaultOpenDuration(context.Context) (uint32, bool)    { return 0, false }
func (measureValveSource) SetDefaultOpenDuration(context.Context, *uint32) error { return nil }
func (measureValveSource) Open(context.Context, valvedef.OpenRequest) error      { return nil }
func (measureValveSource) Close(context.Context) error                           { return nil }
func (measureValveSource) CurrentLevel(context.Context) (uint8, bool)            { return 0, false }

func (measureValveSource) TargetLevel(context.Context) (uint8, bool) { return 0, false }

// measureValve builds a WaterValve's ValveConfigurationAndControl through
// the device layer with the row enabled, with or without Level and
// TimeSync.
func measureValve(t *testing.T, row string, with bool) surface.Cluster {
	t.Helper()
	var features valvedef.Feature
	if with {
		features = valvedef.FeatureLevel | valvedef.FeatureTimeSync
	}
	p := surface.Policies{Version: surface.Matter16, Extensions: surface.NewExtensions(valve.Ahead.IDs()...)}
	d, err := device.NewWaterValve(context.Background(), device.Options{StableKey: endpoint.StringKey("v"), Name: "v", Surface: p},
		valvedef.Declare{Features: features, StateSource: measureValveSource{}})
	if err != nil {
		t.Fatalf("%s: %v", row, err)
	}
	return endpoint.ClusterSurface(versiontest.Profile(), d.Server(valvedef.ClusterID))
}
