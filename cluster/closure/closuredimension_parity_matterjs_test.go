// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package closure_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/closure"
	"thingfabric.dev/go-fabric/cluster/spec"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_DimensionServer builds every FeatureMap the
// definition admits and holds each server against the matter.js
// conformance of closure-dimension.element.ts (spectest.CheckServer); every
// FeatureMap it refuses, the server refuses too.
func TestParityMatterJS_DimensionServer(t *testing.T) {
	t.Parallel()
	built := 0
	for features := range cd.Feature(1 << 8) {
		srv, err := closure.NewDimension(closure.DimensionConfig{
			Version:  versiontest.Profile(),
			Features: features, Handler: &panel{}, Resolution: 1, StepValue: 1,
			LimitRange: cd.RangePercent100thsStruct{Max: closure.Percent100thsMax},
		})
		if spec.CheckFeatures(cd.Definition(versiontest.Profile()), uint32(features)) != nil {
			if err == nil {
				t.Errorf("FeatureMap 0x%02X: accepted, the definition refuses it", features)
			}
			continue
		}
		if err != nil {
			t.Fatalf("FeatureMap 0x%02X: %v", features, err)
		}
		spectest.CheckServer(t, srv, cd.Definition(versiontest.Profile()), uint32(features))
		built++
	}
	if built == 0 {
		t.Fatal("no FeatureMap was admitted")
	}
}

// TestParityMatterJS_DimensionSnapshot pins the snapshot facts the server
// rests on: revision, the timed commands, CurrentState's quality Q, the
// Position constraint, and ClosurePanel offering the cluster.
func TestParityMatterJS_DimensionSnapshot(t *testing.T) {
	t.Parallel()
	spectest.CheckDefinition(t, versiontest.Profile(), cd.Definition(versiontest.Profile()))
	js := paritytest.ClusterSnapshot(t, cd.ClusterID)
	if js.Revision != cd.Definition(versiontest.Profile()).Revision {
		t.Errorf("revision %d", js.Revision)
	}
	for _, name := range []string{"SetTarget", "Step"} {
		c := js.Command(t, name)
		if c.Response != "status" || c.Effective == nil || c.Effective.Access == nil || !c.Effective.Access.Timed || c.Effective.Access.WritePriv != "O" {
			t.Errorf("%s %+v", name, c)
		}
	}
	if a := js.Attribute(t, "CurrentState"); a.Quality != "X Q" {
		t.Errorf("CurrentState quality %q", a.Quality)
	}
	if c := cd.Definition(versiontest.Profile()).Command(cd.CmdSetTarget, spec.Request).Fields[0].Constraint.Text; c != "max 10000" {
		t.Errorf("SetTarget Position constraint %q", c)
	}
	allowed, known := schema.DeviceTypeAllowsServerCluster(closure.DeviceTypeClosurePanel, cd.ClusterID)
	if !allowed || !known {
		t.Error("ClosurePanel does not offer ClosureDimension")
	}
	if !errors.Is(spec.CheckFeatures(cd.Definition(versiontest.Profile()), uint32(cd.FeaturePositioning)), spec.ErrFeatureSelection) {
		t.Error("PS alone passes the definition's check; the [PS].b rule moved")
	}
}

// TestParityMatterJS_DimensionPayloads round-trips the command payloads
// and the struct attributes through the generated codecs.
func TestParityMatterJS_DimensionPayloads(t *testing.T) {
	t.Parallel()
	speed := cd.ThreeLevelAutoHigh
	spectest.RoundTripCommand(t, cd.Definition(versiontest.Profile()), cd.CmdSetTarget, spec.Request, cd.SetTargetRequest{Position: spectest.Ptr[uint16](5000), Latch: spectest.Ptr(false), Speed: &speed})
	spectest.RoundTripCommand(t, cd.Definition(versiontest.Profile()), cd.CmdStep, spec.Request, cd.StepRequest{Direction: cd.StepDirectionIncrease, NumberOfSteps: 2})
	spectest.RoundTripAttribute(t, cd.Definition(versiontest.Profile()), cd.AttrLimitRange, cd.RangePercent100thsStruct{Min: 100, Max: 9000})
	spectest.RoundTrip(t, cd.UnitRangeStruct{Min: 0, Max: 10000}, spec.DecodeStruct[cd.UnitRangeStruct])
	spectest.RoundTrip(t, cd.DimensionStateStruct{Position: &spec.Nullable[uint16]{Value: 100}, Latch: &spec.Nullable[bool]{Null: true}, Speed: &speed}, spec.DecodeStruct[cd.DimensionStateStruct])
}
