// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// BenchmarkLevelTransition measures one managed level transition, a second
// long, with the listeners a bridge registers on a server: one of its changes
// and one of its reports. The steps are the work a lamp repeats most often,
// and each of them tells the listeners.
func BenchmarkLevelTransition(b *testing.B) {
	clk := clocktest.New(time.Unix(0, 0))
	level := uint8(1)
	srv, err := levelcontrol.New(levelcontrol.HeldConfig{
		Version: versiontest.Profile(), Features: lvldef.FeatureLighting, Clock: clk, CurrentLevel: &level, ManageTransitions: true,
	})
	if err != nil {
		b.Fatal(err)
	}
	changes := 0
	srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })
	srv.OnAttributeReport(func(context.Context, contract.Change) {})
	targets := [2]uint8{254, 1}
	n := 0
	b.ReportAllocs()
	for b.Loop() {
		req := lvldef.MoveToLevelRequest{TransitionTime: spec.ValueOf(uint16(10)), Level: targets[n%2]}
		req.OptionsOverride, req.OptionsMask = lvldef.OptionsExecuteIfOff, lvldef.OptionsExecuteIfOff
		if _, err := srv.MatterInvoke(context.Background(), lvldef.CmdMoveToLevel, req); err != nil {
			b.Fatal(err)
		}
		for range 12 {
			clk.Advance(100 * time.Millisecond)
		}
		n++
	}
	b.ReportMetric(float64(changes)/float64(n), "changes/op")
}

// BenchmarkColorTransition is BenchmarkLevelTransition for a movement of
// CurrentX and CurrentY, which each step changes together.
func BenchmarkColorTransition(b *testing.B) {
	clk := clocktest.New(time.Unix(0, 0))
	srv, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureXy, Clock: clk, ManageTransitions: true})
	if err != nil {
		b.Fatal(err)
	}
	changes := 0
	srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })
	srv.OnAttributeReport(func(context.Context, contract.Change) {})
	targets := [2]uint16{50000, 10000}
	n := 0
	b.ReportAllocs()
	for b.Loop() {
		req := ccdef.MoveToColorRequest{ColorX: targets[n%2], ColorY: targets[n%2], TransitionTime: 10}
		if _, err := srv.MatterInvoke(context.Background(), ccdef.CmdMoveToColor, req); err != nil {
			b.Fatal(err)
		}
		for range 12 {
			clk.Advance(100 * time.Millisecond)
		}
		n++
	}
	b.ReportMetric(float64(changes)/float64(n), "changes/op")
}

// BenchmarkGenericServerSet measures one host set of one attribute on the
// generic runtime, under the same two listeners.
func BenchmarkGenericServerSet(b *testing.B) {
	srv, err := specserver.New(hepafiltermonitoring.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepafiltermonitoring.FeatureCondition)}, specserver.Config{Unimplemented: true})
	if err != nil {
		b.Fatal(err)
	}
	srv.OnAttributeChange(func(context.Context, contract.Change) {})
	srv.OnAttributeReport(func(context.Context, contract.Change) {})
	n := 0
	b.ReportAllocs()
	for b.Loop() {
		if err := srv.Set(context.Background(), hepafiltermonitoring.AttrCondition, uint8(n%100)); err != nil {
			b.Fatal(err)
		}
		n++
	}
}
