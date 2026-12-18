// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// AttachTracer wires the port the bridge reports its spans to
// ([contract.Tracer], concept v16): the Interaction Model requests it
// serves, the cluster calls under an invoke or a write, the subscription
// reports it pushes and the PASE and CASE handshakes it answers. Passing
// nil detaches it; without one nothing is traced, at the cost of a nil
// check (no allocation, no context wrapper).
//
// Tracing is observation only: the bridge sends the same bytes and keeps
// the same state with a tracer and without.
//
// Safe to call while the bridge serves; a request already under way keeps
// the tracer it began with. The node attaches before Start.
func (b *Bridge) AttachTracer(t contract.Tracer) {
	if b == nil {
		return
	}
	if t == nil {
		b.tracer.Store(nil)
	} else {
		p := tracing.New(t)
		b.tracer.Store(&p)
	}
	b.propagateTracer(t)
}

// trace returns the attached tracer's port, the zero port when none is.
func (b *Bridge) trace() tracing.Port {
	if p := b.tracer.Load(); p != nil {
		return *p
	}
	return tracing.Port{}
}
