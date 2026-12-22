// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync/atomic"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/metriclabel"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// observationPorts are the bridge's observation ports. metrics is the
// attached metrics port ([Bridge.AttachMetrics]), nil records nothing;
// sessionCount is the session registry's counter for the sessions.open
// gauge; tracer is the attached tracing port ([Bridge.AttachTracer]), nil
// traces nothing; tracedIM counts the Interaction Model spans begun and
// not yet finished ([Bridge.beginIMTrace], [imTrace.finish]), so a deep
// site looks for a request's imTrace only while one can exist
// ([Bridge.imTraceOf]). All atomic for the same reason as
// Bridge.diagEvents: the record sites sit on the receive path, which runs
// concurrently with an attach.
type observationPorts struct {
	metrics      atomic.Pointer[metriclabel.Port]
	sessionCount atomic.Pointer[sessionCounterRef]
	// sessionsOpen and subscriptionsActive keep the attribute sets their
	// gauges reported ([metriclabel.Gauge]).
	sessionsOpen        metriclabel.Gauge
	subscriptionsActive metriclabel.Gauge
	tracer              atomic.Pointer[tracing.Port]
	tracedIM            atomic.Int64
}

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
		b.obs.tracer.Store(nil)
	} else {
		p := tracing.New(t)
		b.obs.tracer.Store(&p)
	}
	b.propagateTracer(t)
}

// trace returns the attached tracer's port, the zero port when none is.
func (b *Bridge) trace() tracing.Port {
	if p := b.obs.tracer.Load(); p != nil {
		return *p
	}
	return tracing.Port{}
}
