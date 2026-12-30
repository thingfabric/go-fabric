// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	bsdef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestEventsEmitEventOnTheMountedEndpoint: a self-held server's
// [specserver.Events] emits through EmitEvent — the typed Record<Event> — once
// it has an emitter and an endpoint; ErrNotMounted before, ErrNotEmitted for an
// event outside EventList.
func TestEventsEmitEventOnTheMountedEndpoint(t *testing.T) {
	t.Parallel()
	inst, err := specserver.NewElements(bsdef.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(bsdef.FeatureChangeEvent)})
	if err != nil {
		t.Fatal(err)
	}
	var h specserver.Events
	if err := h.EmitEvent(context.Background(), inst, bsdef.EventStateChange, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("before mounting: %v, want ErrNotMounted", err)
	}
	em := &emitter{}
	h.SetEmitter(em)
	if err := h.EmitEvent(context.Background(), inst, bsdef.EventStateChange, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("an emitter without an endpoint: %v, want ErrNotMounted", err)
	}
	h.SetEndpoint(2)
	if err := h.EmitEvent(context.Background(), inst, bsdef.EventStateChange, bsdef.StateChangeEvent{}); err != nil || len(em.events) != 1 || em.events[0].endpoint != 2 {
		t.Fatalf("mounted: %v, %+v", err, em.events)
	}
	if err := h.EmitEvent(context.Background(), inst, 0x7F, nil); !errors.Is(err, specserver.ErrNotEmitted) {
		t.Errorf("an event outside EventList: %v", err)
	}
}
