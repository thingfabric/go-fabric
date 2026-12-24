// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package closure_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestClosureControlEventsAndHandlerAfterTheHooks: ControlServer's own
// EmitEvent reaches the endpoint's emitter, and a host handler takes a
// command.
func TestClosureControlEventsAndHandlerAfterTheHooks(t *testing.T) {
	t.Parallel()
	srv, rec, _ := newEmittingServer(t, closuredef.FeaturePositioning)
	srv.SetEndpoint(3)
	if err := srv.EmitEvent(context.Background(), closuredef.EventSecureStateChanged, closuredef.SecureStateChangedEvent{SecureValue: true}); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitEvent(context.Background(), closuredef.EventSecureStateChanged, closuredef.SecureStateChangedEvent{SecureValue: false}); err != nil {
		t.Fatal(err)
	}
	if got := rec.ids(); len(got) != 2 || got[0] != closuredef.EventSecureStateChanged || rec.events[0].endpoint != 3 {
		t.Errorf("emitted %+v, want two SecureStateChanged, the first on endpoint 3", rec.events)
	}
	called := false
	if err := srv.Handle(closuredef.CmdStop, func(context.Context, any) (any, error) { called = true; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), closuredef.CmdStop, nil); err != nil || !called {
		t.Errorf("Stop with a host handler: %v, handler called %t", err, called)
	}
}

// TestSetTargetRoundedAboveTheTopAnswersFailureAfterTheHandler: a
// Resolution that does not divide 10000 rounds a Position near the top
// above it; the handler runs, the target is refused and the command
// answers FAILURE with TargetState unchanged, as in connectedhomeip
// (HandleSetTargetCommand, ClosureDimensionCluster.cpp:561-564;
// SetTargetState, ClosureDimensionCluster.cpp:350-351).
func TestSetTargetRoundedAboveTheTopAnswersFailureAfterTheHandler(t *testing.T) {
	t.Parallel()
	p := &panel{}
	cfg := chipPanel(p)
	cfg.Resolution, cfg.StepValue = 1500, 1500
	cfg.Features &^= cd.FeatureLimitation
	cfg.LimitRange = cd.RangePercent100thsStruct{}
	cfg.CurrentState = &cd.DimensionStateStruct{Position: pos(9000), Latch: latch(false)}
	srv := newDimension(t, cfg)
	before := srv.TargetState()
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cd.CmdSetTarget, cd.SetTargetRequest{Position: ptrTo(uint16(10000))})
	var sc im.StatusCodeError
	if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusFailure {
		t.Fatalf("SetTarget 10000 at Resolution 1500: %v, want FAILURE", err)
	}
	p.mu.Lock()
	moved := len(p.targets)
	p.mu.Unlock()
	if moved != 1 {
		t.Errorf("the handler ran %d times, want once (the device acts before the refusal)", moved)
	}
	if after := srv.TargetState(); after.Position == nil || before.Position == nil || after.Position.Null != before.Position.Null {
		t.Errorf("TargetState moved from %+v to %+v", before, after)
	}
}

// TestClosureWritesAndTimedCommands: every attribute of both clusters is
// read-only, so a write is refused and changes nothing, through
// MatterWrite too; MoveTo and Calibrate are timed, Stop is not.
func TestClosureWritesAndTimedCommands(t *testing.T) {
	t.Parallel()
	ctrl, _, _ := newEmittingServer(t, closuredef.FeaturePositioning)
	dim := newDimension(t, chipPanel(&panel{}))
	for _, tc := range []struct {
		name string
		w    interface {
			MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error)
		}
		attr datatype.AttributeID
	}{{"ClosureControl", ctrl, closuredef.AttrMainState}, {"ClosureDimension", dim, cd.AttrCurrentState}} {
		changedIDs, err := tc.w.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), tc.attr, uint8(1))
		changed := len(changedIDs) > 0
		var sc im.StatusCodeError
		if changed || !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusUnsupportedWrite {
			t.Errorf("%s: write of attribute 0x%04X: changed %t, %v; want UNSUPPORTED_WRITE", tc.name, tc.attr, changed, err)
		}
	}
	for cmd, timed := range map[datatype.CommandID]bool{closuredef.CmdMoveTo: true, closuredef.CmdCalibrate: true, closuredef.CmdStop: false} {
		if got := slices.Contains(ctrl.MatterDescribe().TimedCommands, cmd); got != timed {
			t.Errorf("IsTimedCommand(0x%02X) = %t, want %t", cmd, got, timed)
		}
	}
}
