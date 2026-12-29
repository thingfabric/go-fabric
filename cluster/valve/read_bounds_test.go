// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valve_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/datatype"
)

// TestReadHoldsHostValuesToTheAttribute: a host level above 100 reads
// 100, a DefaultOpenLevel outside 1..100 reads the nearer bound, and a
// ValveState outside the enum reads the last defined one the host
// reported (null before any).
func TestReadHoldsHostValuesToTheAttribute(t *testing.T) {
	t.Parallel()
	h := newLevelHost()
	h.current, h.target, h.targetKnown, h.defaultLevel = 150, 200, true, 0
	h.currentState, h.targetState = 5, 7
	srv := mustServer(valve.New(valve.Config{
		Version: versiontest.Profile(),
		Source:  h, Features: valvedef.FeatureLevel, Attributes: []datatype.AttributeID{valvedef.AttrDefaultOpenLevel},
	}))
	read := func(id uint32) any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		return v
	}
	for id, want := range map[datatype.AttributeID]any{
		valvedef.AttrCurrentLevel: uint8(100), valvedef.AttrTargetLevel: uint8(100), valvedef.AttrDefaultOpenLevel: uint8(1),
		valvedef.AttrCurrentState: nil, valvedef.AttrTargetState: nil,
	} {
		if v := read(uint32(id)); v != want {
			t.Errorf("attribute 0x%X reads %v before any defined state, want %v", id, v, want)
		}
	}
	h.currentState, h.targetState = valvedef.ValveStateOpen, valvedef.ValveStateTransitioning
	_, _ = read(uint32(valvedef.AttrCurrentState)), read(uint32(valvedef.AttrTargetState))
	h.currentState, h.targetState = 5, 7
	if v := read(uint32(valvedef.AttrCurrentState)); v != uint8(valvedef.ValveStateOpen) {
		t.Errorf("CurrentState reads %v after an undefined state, want the last defined %d", v, valvedef.ValveStateOpen)
	}
	if v := read(uint32(valvedef.AttrTargetState)); v != uint8(valvedef.ValveStateTransitioning) {
		t.Errorf("TargetState reads %v after an undefined state, want the last defined %d", v, valvedef.ValveStateTransitioning)
	}
}
