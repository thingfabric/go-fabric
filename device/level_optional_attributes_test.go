// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// rampOnly is a lamp that ramps by itself.
type rampOnly struct{}

func (rampOnly) Level(context.Context) (uint8, bool)                    { return 10, true }
func (rampOnly) Ramp(context.Context, uint8, time.Duration, bool) error { return nil }
func (rampOnly) Stop(context.Context) error                             { return nil }

// TestLevelControlOptionalAttributesFromInitial: a light serves
// OnOffTransitionTime and DefaultMoveRate when its declaration's Initial sets
// them, whatever moves its level, and neither otherwise.
func TestLevelControlOptionalAttributesFromInitial(t *testing.T) {
	t.Parallel()
	set := lvldef.Patch{OnOffTransitionTime: new(uint16(5)), DefaultMoveRate: new(spec.ValueOf(uint8(40)))}
	for name, tc := range map[string]struct {
		decl       lvldef.Declare
		time, rate any
	}{
		"unset":     {},
		"held":      {decl: lvldef.Declare{Initial: set}, time: uint16(5), rate: uint8(40)},
		"port":      {decl: lvldef.Declare{Initial: set, LevelSource: fakeLevel{}}, time: uint16(5), rate: uint8(40)},
		"ramp":      {decl: lvldef.Declare{Initial: set, Ramp: rampOnly{}}, time: uint16(5), rate: uint8(40)},
		"null rate": {decl: lvldef.Declare{Initial: lvldef.Patch{DefaultMoveRate: new(spec.NullOf[uint8]())}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			light, err := NewDimmableLight(t.Context(), testOptions("light"), tc.decl)
			if err != nil {
				t.Fatal(err)
			}
			srv := light.Server(lvldef.ClusterID)
			ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
			for id, want := range map[datatype.AttributeID]struct {
				value  any
				served bool
			}{
				lvldef.AttrOnOffTransitionTime: {tc.time, tc.time != nil},
				lvldef.AttrDefaultMoveRate:     {tc.rate, tc.rate != nil || name == "null rate"},
			} {
				if v, ok := srv.MatterRead(ctx, id); v != want.value || ok != want.served {
					t.Errorf("attribute 0x%02X reads %v (%t), want %v (%t)", id, v, ok, want.value, want.served)
				}
			}
		})
	}
	if _, err := NewDimmableLight(t.Context(), testOptions("light"),
		lvldef.Declare{Initial: lvldef.Patch{DefaultMoveRate: new(spec.ValueOf(uint8(0)))}}); err == nil {
		t.Error("a DefaultMoveRate of 0 was taken")
	}
}
