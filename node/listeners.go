// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"

	obs "thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serialqueue"
)

// observerPanic is the log message of a host callback's panic the node
// contained.
const observerPanic = "node.observer.panic"

// rareEvents are the events of which each one counts for the host and few happen: a
// fabric's, a commissioning's and its window's.
var rareEvents = map[string]bool{
	"fabric_added": true, eventFabricRemoved: true, eventFabricUpdated: true,
	"commissioning_complete": true, "window_transition": true,
}

// queued wraps fn to run on the node's callback goroutine, one call after
// the other, while the node runs; Stop waits for every queued call until its
// context ends, and the calls' contexts end then. The calls take ctx's values.
// An OnFabricRemoved or OnFabricUpdated call queued while an owed event's
// hooks run (owedHookCalls: at start, and at a run-time rollback a
// fail-safe's end delivers) is exempt from the queue's drop rule, as
// queuedExempt — a call another goroutine queues in that window included. So is a
// call of a rare event while few wait: the calls of a frequent one that fill the
// queue drop each other.
func (n *Node) queued(ctx context.Context, event string, fn func(ctx context.Context)) {
	owed := n.owedHooks.Load() && (event == eventFabricRemoved || event == eventFabricUpdated)
	if owed || rareEvents[event] && n.callbacks.Exempt() < serialqueue.Bound {
		n.queuedExempt(ctx, event, fn)
		return
	}
	n.queuedCalls.Add(1)
	n.callbacks.Enqueue(ctx, n.contained(event, fn))
}

// queuedExempt is queued with fn exempt from the callback queue's drop
// rule (serialqueue.Queue.EnqueueExempt): it runs while the node runs,
// however full the queue is. It is for the rare events ([rareEvents]), up to the
// queue's bound, and for an owed fabric event's hooks and
// its acknowledgement, at start and at a run-time rollback — one
// call per owed event and async fabric hook, one acknowledgement per owed
// event, and a fabric hook another goroutine queues in that window — so
// what it queues is bounded: by the bound, the events the store owes and the fabric
// changes made in that window.
func (n *Node) queuedExempt(ctx context.Context, event string, fn func(ctx context.Context)) {
	n.queuedCalls.Add(1)
	n.callbacks.EnqueueExempt(ctx, n.contained(event, fn))
}

// contained is fn with its panic contained and logged as event's.
func (n *Node) contained(event string, fn func(ctx context.Context)) func(ctx context.Context) {
	return func(ctx context.Context) { obs.Contain(n.logger, observerPanic, event, func() { fn(ctx) }) }
}
