// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"

	"thingfabric.dev/go-fabric/diag"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Diagnostics is the type of [Config].Diagnostics: the node's diagnostic
// trace, a bounded in-memory ring of the moments that explain a failed
// pairing or a lost session ([DiagnosticEvent]). The ring is memory only;
// the logs are the durable record. It is [diag.Diagnostics], shared with
// the controller.
type Diagnostics = diag.Diagnostics

// DefaultDiagnosticsCapacity is the trace's capacity when
// [Diagnostics].Capacity is 0.
const DefaultDiagnosticsCapacity = diag.DefaultDiagnosticsCapacity

// DiagnosticEvents returns the node's diagnostic trace, newest first: a
// copy the caller may keep (the REST handler of a daemon serialises it).
func (n *Node) DiagnosticEvents() []DiagnosticEvent {
	return n.diagRing.Snapshot()
}

// OnDiagnosticEvent registers fn for every event the node records from
// now on. fn runs inline, on the goroutine that recorded the event — the
// receive path of a pairing or a session — after the trace stored it and
// outside its lock: it must not block, and may read
// [Node.DiagnosticEvents]. [Node.OnDiagnosticEventAsync] queues it
// instead. fn takes the context the event was recorded under, without
// its cancellation: the request's that caused it, else the node's run
// values. It returns the unsubscribe function.
func (n *Node) OnDiagnosticEvent(fn func(ctx context.Context, e DiagnosticEvent)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return n.diagRing.Observe(fn)
}

// OnDiagnosticEventAsync is [Node.OnDiagnosticEvent] with fn queued on
// the node's callback goroutine: the event is taken when it is recorded,
// and fn runs later, one call after the other, while the node runs
// (between [Node.Start] and [Node.Stop]; Stop waits for every queued
// call, and ends their contexts, when its own ends). An event recorded while the node does not run is not
// delivered. fn must not stop the node. fn takes the context captured
// when the event was recorded, entered (internal/hostcall.Enter).
func (n *Node) OnDiagnosticEventAsync(fn func(ctx context.Context, e DiagnosticEvent)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	// Through queued, which contains a panic as every queued host
	// callback's.
	return n.diagRing.Observe(func(ctx context.Context, e DiagnosticEvent) {
		ctx = hostcall.Enter(ctx)
		n.queued(ctx, "diagnostic_event", func(ctx context.Context) { fn(ctx, e) })
	})
}
