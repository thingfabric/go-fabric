// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestEmitEventNeedsTheEndpoint: EmitEvent before the server knows its
// endpoint is ErrNotMounted and emits nothing — never on endpoint 0; after
// SetEndpoint it emits on that endpoint, and the generated typed
// Record<Event> goes the same way; an event outside EventList stays
// ErrNotEmitted; after the emitter is withdrawn it is ErrNotMounted again
// (R2-P5-apispec-07, coordinator round 2 Q5).
func TestEmitEventNeedsTheEndpoint(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(bsdef.Definition, specserver.Selection{Features: uint32(bsdef.FeatureChangeEvent)}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	typed := wrapseam.Wrap[bsdef.Server](srv)
	if err := srv.EmitEvent(context.Background(), bsdef.EventStateChange, bsdef.StateChangeEvent{StateValue: true}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("EmitEvent before SetEndpoint: %v, want ErrNotMounted", err)
	}
	if err := typed.RecordStateChange(context.Background(), bsdef.StateChangeEvent{StateValue: true}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("RecordStateChange before SetEndpoint: %v, want ErrNotMounted", err)
	}
	if len(em.events) != 0 {
		t.Fatalf("emitted before the endpoint was known: %+v", em.events)
	}
	var _ contract.EndpointReceiver = srv
	srv.SetEndpoint(4)
	if err := typed.RecordStateChange(context.Background(), bsdef.StateChangeEvent{StateValue: true}); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || em.events[0].endpoint != 4 || em.events[0].event != bsdef.EventStateChange {
		t.Fatalf("emitted %+v, want StateChange on endpoint 4", em.events)
	}
	if err := srv.EmitEvent(context.Background(), 0x7F, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event outside EventList: %v", err)
	}
	held := specserver.NewSelfHeld(srv)
	if err := held.EmitEvent(context.Background(), bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil || len(em.events) != 2 {
		t.Errorf("SelfHeld.EmitEvent: %v, %d events", err, len(em.events))
	}
	// Withdrawn (the server left the topology): ErrNotMounted, nothing
	// emitted; SelfHeld.Emit, on a named endpoint, drops it.
	srv.SetMatterEventEmitter(nil)
	if err := srv.EmitEvent(context.Background(), bsdef.EventStateChange, bsdef.StateChangeEvent{}); !errors.Is(err, specserver.ErrNotMounted) {
		t.Errorf("EmitEvent after the emitter was withdrawn: %v, want ErrNotMounted", err)
	} else if !strings.Contains(err.Error(), "no event emitter") {
		// The text names this cause too, not only the unknown endpoint
		// (review II, phase 5b).
		t.Errorf("EmitEvent after the emitter was withdrawn: %q does not name the missing emitter", err)
	}
	if err := held.Emit(context.Background(), 4, bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil {
		t.Errorf("SelfHeld.Emit after the emitter was withdrawn: %v", err)
	}
	srv.SetMatterEventEmitter(em)
	if err := srv.EmitEvent(context.Background(), bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil || len(em.events) != 3 {
		t.Errorf("EmitEvent with the emitter back: %v, %d events", err, len(em.events))
	}
}
