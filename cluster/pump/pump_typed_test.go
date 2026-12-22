// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pump_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestTypedPumpServer drives pump.Server through its typed server: Get
// reads the StateSource and the limits, Set refuses (the pump holds no
// attribute of its own), a typed event reaches the emitter and an
// undeclared one is refused, a handler is refused (no commands), and
// OnWrite vetoes a controller write before the setter sees it.
func TestTypedPumpServer(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{st: pumpdef.State{OperationMode: pumpdef.OperationModeNormal}}
	srv := newFull(t, d)
	srv.SetEndpoint(3)
	s := wrapseam.Wrap[pumpdef.Server](srv)

	if st := s.Get(context.Background()); st.MaxPressure == nil || *st.MaxPressure != 1000 || st.OperationMode != pumpdef.OperationModeNormal {
		t.Errorf("state %+v", st)
	}
	mode := pumpdef.OperationModeMaximum
	if err := s.Set(context.Background(), pumpdef.Patch{OperationMode: &mode}); !errors.Is(err, specserver.ErrNotHeld) {
		t.Errorf("Set OperationMode: %v, want ErrNotHeld", err)
	}
	if err := s.Set(context.Background(), pumpdef.Patch{}); err != nil {
		t.Errorf("an empty patch: %v", err)
	}

	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	if err := s.RecordDryRunning(context.Background(), pumpdef.DryRunningEvent{}); err != nil {
		t.Fatal(err)
	}
	if len(rec.events) != 1 || rec.events[0].endpoint != 3 || rec.events[0].event != pumpdef.EventDryRunning ||
		rec.events[0].data != (pumpdef.DryRunningEvent{}) || rec.events[0].priority != contract.EventPriorityCritical {
		t.Errorf("emitted %+v", rec.events)
	}
	if err := s.RecordPumpBlocked(context.Background(), pumpdef.PumpBlockedEvent{}); !errors.Is(err, specserver.ErrNotEmitted) || !errors.Is(err, pump.ErrEventUndeclared) {
		t.Errorf("an undeclared event: %v", err)
	}

	if err := specserver.Handle(srv, 0x00, func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("a handler: %v, want ErrNotAccepted", err)
	}

	refusal := spec.Errorf(contract.StatusConstraintError, "the pump is locked")
	var seen []pumpdef.State
	if err := s.OnWrite(func(_ context.Context, next pumpdef.State, attrID datatype.AttributeID) error {
		seen = append(seen, next)
		if attrID == pumpdef.AttrOperationMode && next.OperationMode == pumpdef.OperationModeMaximum {
			return refusal
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(pumpdef.OperationModeMaximum)); !errors.Is(err, refusal) {
		t.Errorf("a vetoed write: %v", err)
	}
	if d.st.OperationMode != pumpdef.OperationModeNormal {
		t.Error("a vetoed write reached the setter")
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(pumpdef.OperationModeMinimum)); err != nil || d.st.OperationMode != pumpdef.OperationModeMinimum {
		t.Errorf("an accepted write: %v, mode %d", err, d.st.OperationMode)
	}
	if len(seen) != 2 || seen[0].OperationMode != pumpdef.OperationModeMaximum {
		t.Errorf("the veto saw %+v", seen)
	}
}
