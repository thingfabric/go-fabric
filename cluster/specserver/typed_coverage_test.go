// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// inlineQueue is a Queue that keeps what it is handed and runs it on
// demand.
type inlineQueue struct{ jobs []func() }

func (q *inlineQueue) Enqueue(ctx context.Context, fn func(context.Context)) {
	q.jobs = append(q.jobs, func() { fn(ctx) })
}

func (q *inlineQueue) drain() {
	for _, fn := range q.jobs {
		fn()
	}
	q.jobs = nil
}

// emitted is an EventEmitter that counts its events.
type countingEmitter struct{ events []datatype.EventID }

func (c *countingEmitter) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, _ any, _ contract.EventPriority) {
	c.events = append(c.events, event)
}

// TestSelfHeldPartsOverAnInstance: the parts a self-held server holds over
// its instance hand commands to the host ([specserver.HostHandlers]), refuse the
// events and the commands the instance does not have ([specserver.Events]), and
// run the write veto after the server's own checks ([specserver.WriteVeto]).
func TestSelfHeldPartsOverAnInstance(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	inst := hepaInstance(t)
	var (
		h  specserver.HostHandlers
		ev specserver.Events
		v  specserver.WriteVeto
	)

	if _, handled, _ := h.Invoke(ctx, hepa.CmdResetCondition, nil); handled {
		t.Fatal("handled without a handler")
	}
	if err := h.Register(inst, 0x7F, func(context.Context, any) (any, error) { return nil, nil }); !errors.Is(err, specserver.ErrNotAccepted) {
		t.Errorf("Register(0x7F) = %v, want ErrNotAccepted", err)
	}
	if err := h.Register(inst, hepa.CmdResetCondition, func(_ context.Context, fields any) (any, error) { return fields, nil }); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if resp, handled, err := h.Invoke(ctx, hepa.CmdResetCondition, "x"); !handled || resp != "x" || err != nil {
		t.Errorf("Invoke = %v, %v, %v", resp, handled, err)
	}

	// The instance has no event: the emit is refused, with or without an
	// emitter.
	if err := ev.Emit(context.Background(), inst, 1, 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit = %v, want ErrNotEmitted", err)
	}
	ev.SetEmitter(&countingEmitter{})
	if err := ev.Emit(context.Background(), inst, 1, 0, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("Emit with an emitter = %v, want ErrNotEmitted", err)
	}

	if err := v.Check(ctx, hepa.AttrCondition, uint8(1)); err != nil {
		t.Errorf("Check without a veto = %v", err)
	}
	veto := errors.New("vetoed")
	v.Set(func(_ context.Context, attrID datatype.AttributeID, value any) error {
		if attrID != hepa.AttrCondition || value != uint8(1) {
			t.Errorf("the veto saw 0x%04X %v", attrID, value)
		}
		return veto
	})
	if err := v.Check(ctx, hepa.AttrCondition, uint8(1)); !errors.Is(err, veto) {
		t.Errorf("Check = %v, want the veto", err)
	}
	v.Set(nil)
	if err := v.Check(ctx, hepa.AttrCondition, uint8(1)); err != nil {
		t.Errorf("Check after removing the veto = %v", err)
	}
}

// TestHookErrorNamesTheClusterAndTheHook: nil stays nil.
func TestHookErrorNamesTheClusterAndTheHook(t *testing.T) {
	t.Parallel()

	if err := specserver.HookError("OnOff", "OnWrite", nil); err != nil {
		t.Errorf("HookError(nil) = %v", err)
	}
	cause := errors.New("not accepted")
	err := specserver.HookError("OnOff", "OnWrite", cause)
	if !errors.Is(err, cause) || err.Error() != "OnOff OnWrite: not accepted" {
		t.Errorf("HookError = %v", err)
	}
}

// TestWrapperOnAQueueRunsTheAsynchronousCallbacks: the callbacks run on the
// queue the wrapper holds, one change one job; without a queue the
// subscription is refused, and a nil callback subscribes to nothing.
func TestWrapperOnAQueueRunsTheAsynchronousCallbacks(t *testing.T) {
	t.Parallel()

	srv := hepaServer(t, specserver.Config{})
	var states []hepaState

	specserver.OnChangedAsync(wrapseam.Wrap[hepa.Server](srv).Wrapper, func(context.Context, hepaState, contract.Change) { t.Error("delivered without a queue") })()
	q := &inlineQueue{}
	typed, err := wrapseam.Of[hepa.Server](srv, q)
	if err != nil {
		t.Fatal(err)
	}
	w := typed.Wrapper
	if w.Underlying() != contract.ClusterServer(srv) {
		t.Error("the wrapper does not hold its server")
	}
	unsub := specserver.OnChangedAsync[hepaState](w, nil)
	if unsub == nil {
		t.Fatal("nil callback: no unsubscribe")
	}
	unsub()

	unsub = specserver.OnChangedAsync(w, func(_ context.Context, s hepaState, _ contract.Change) { states = append(states, s) })
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(9)); err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 || len(q.jobs) != 1 {
		t.Fatalf("the callback ran on the reporting goroutine: %d states, %d jobs", len(states), len(q.jobs))
	}
	q.drain()
	if len(states) != 1 || states[0].Condition != 9 {
		t.Errorf("states %+v, want one with Condition 9", states)
	}
	unsub()
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(10)); err != nil {
		t.Fatal(err)
	}
	if len(q.jobs) != 0 {
		t.Error("a change after the unsubscribe was queued")
	}
}

// TestSetPatchOnAServerWithASetter: the patch's values are set as a whole.
func TestSetPatchOnAServerWithASetter(t *testing.T) {
	t.Parallel()

	srv := hepaServer(t, specserver.Config{})
	if err := specserver.SetPatch(context.Background(), srv, hepaPatch{Condition: ptr(uint8(12))}); err != nil {
		t.Fatalf("SetPatch: %v", err)
	}
	if got := specserver.StateOf[hepaState](context.Background(), srv).Condition; got != 12 {
		t.Errorf("Condition %d, want 12", got)
	}
}

// TestInstanceIsTimedCommand: the timed gate reads the definition.
func TestInstanceIsTimedCommand(t *testing.T) {
	t.Parallel()

	inst := hepaInstance(t)
	if got := slices.Contains(inst.MatterDescribe().TimedCommands, hepa.CmdResetCondition); got != inst.IsTimed(hepa.CmdResetCondition) {
		t.Errorf("IsTimedCommand = %v, IsTimed = %v", got, inst.IsTimed(hepa.CmdResetCondition))
	}
}
