// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package fan_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/spec"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTypedFanServer drives fan.Server through its typed server: Get reads
// the StateSource, Set refuses (the fan holds no attribute of its own),
// HandleStep replaces the server's Step, OnWrite vetoes a controller write
// before the StateSource sees it, and Emit refuses (FanControl has no
// event).
func TestTypedFanServer(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{st: fandef.State{FanMode: fandef.FanModeLow, PercentSetting: u8(30), PercentCurrent: 30}}
	srv := newFull(t, d)
	s := wrapseam.Wrap[fandef.Server](srv)

	if st := s.Get(context.Background()); st.FanMode != fandef.FanModeLow || st.PercentSetting == nil || *st.PercentSetting != 30 || st.SpeedMax != 10 {
		t.Errorf("state %+v", st)
	}

	// Set: checked first (a percent above 100 is refused as invalid), then
	// refused as not held.
	mode := fandef.FanModeHigh
	if err := s.Set(context.Background(), fandef.Patch{FanMode: &mode}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set FanMode: %v, want ErrNotHeld", err)
	}
	if err := s.Set(context.Background(), fandef.Patch{PercentSetting: new(spec.NullableOf(u8(150)))}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("Set PercentSetting 150: %v, want ErrInvalidValue", err)
	}
	if err := s.Set(context.Background(), fandef.Patch{}); err != nil {
		t.Errorf("an empty patch: %v", err)
	}
	unsubscribe := s.OnChanged(func(context.Context, fandef.State, contract.Change) { t.Error("OnChanged fired") })
	unsubscribe()

	// HandleStep replaces the default step: the host's handler gets the
	// generated request and the StateSource is not driven.
	var got []fandef.StepRequest
	if err := s.HandleStep(func(_ context.Context, req fandef.StepRequest) (struct{}, error) {
		got = append(got, req)
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	applied := len(d.applied)
	req := fandef.StepRequest{Direction: fandef.StepDirectionIncrease}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, &req); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Direction != fandef.StepDirectionIncrease || len(d.applied) != applied {
		t.Errorf("host Step %v, %d settings applied", got, len(d.applied)-applied)
	}
	// nil hands Step back: the server steps the StateSource itself.
	if err := s.HandleStep(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, req); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(d.applied) != applied+1 {
		t.Errorf("after nil: host Step %d times, %d settings applied", len(got), len(d.applied)-applied)
	}
	if err := srv.Handle(0x7F, specserver.HandlerOf(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Handle of an unknown command: %v, want ErrNotAccepted", err)
	}

	// OnWrite vetoes a controller write before the StateSource sees it.
	refusal := spec.Errorf(contract.StatusConstraintError, "the host says no")
	var seen []uint32
	if err := s.OnWrite(func(_ context.Context, next fandef.State, attrID datatype.AttributeID) error {
		seen = append(seen, uint32(attrID))
		if next.PercentSetting != nil && *next.PercentSetting == 90 {
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	applied = len(d.applied)
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(90)); !errors.Is(err, refusal) {
		t.Errorf("vetoed write: %v", err)
	}
	if len(d.applied) != applied {
		t.Error("a vetoed write reached the StateSource")
	}
	if _, err := srv.MatterWrite(ctx, fandef.AttrPercentSetting, uint64(40)); err != nil || len(d.applied) != applied+1 {
		t.Errorf("an accepted write: %v, %d applied", err, len(d.applied)-applied)
	}
	if len(seen) != 2 || datatype.AttributeID(seen[0]) != fandef.AttrPercentSetting {
		t.Errorf("the veto saw %v", seen)
	}

	if err := s.Underlying().(*fan.Server).EmitEvent(context.Background(), 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("EmitEvent: %v, want ErrNotEmitted", err)
	}
}

// TestStepRequestForms pins the Step payload forms: the generated request
// by value and by pointer (absent LowestOff reads as true,
// fan-control.element.ts:73, a present one is taken).
func TestStepRequestForms(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	st := &stepper{plainDevice: plainDevice{d: &device{}}}
	srv, err := fan.New(fan.Config{Version: versiontest.Profile(), Source: st, Stepper: st, Features: fandef.FeatureStep, Sequence: fandef.FanModeSequenceOffLowMedHigh})
	if err != nil {
		t.Fatal(err)
	}
	wrap, lowestOff := true, false
	for _, fields := range []any{
		fandef.StepRequest{Direction: fandef.StepDirectionDecrease},
		&fandef.StepRequest{Direction: fandef.StepDirectionIncrease, Wrap: &wrap},
		fandef.StepRequest{Direction: fandef.StepDirectionIncrease, LowestOff: &lowestOff},
	} {
		if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, fields); err != nil {
			t.Fatalf("%T: %v", fields, err)
		}
	}
	want := []stepCall{
		{Direction: fandef.StepDirectionDecrease, LowestOff: true},
		{Direction: fandef.StepDirectionIncrease, Wrap: true, LowestOff: true},
		{Direction: fandef.StepDirectionIncrease},
	}
	if len(st.steps) != len(want) {
		t.Fatalf("steps %+v", st.steps)
	}
	for i := range want {
		if st.steps[i] != want[i] {
			t.Errorf("step %d: %+v, want %+v", i, st.steps[i], want[i])
		}
	}
	if _, err := srv.MatterInvoke(ctx, fandef.CmdStep, (*fandef.StepRequest)(nil)); statusOf(t, err) != contract.StatusInvalidCommand {
		t.Errorf("nil pointer: %v", err)
	}
}
