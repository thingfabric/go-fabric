// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"log/slog"

	obs "thingfabric.dev/go-fabric/internal/observe"
)

// observerPanic is the log message of a host callback's panic the node
// contained.
const observerPanic = "node.observer.panic"

// listeners are the host callbacks of one node event registered with an
// `On…` method, in registration order — [obs.Listeners] with the node's
// panic message bound. Every node event follows the one callback rule
// (ADR 0025 principle 8): `On…` runs the callback inline on the event's
// goroutine, `On…Async` queues it on the node's callback goroutine, and
// both return the unsubscribe function — as matter.js's node events are
// Observables a handler attaches to with `on` and detaches from with
// `off` (packages/general/src/util/Observable.ts:55, :70 at db021da0).
type listeners[T any] struct {
	l obs.Listeners[T]
}

// add registers fn; the returned unsubscribe is idempotent. A nil fn
// registers nothing.
func (l *listeners[T]) add(fn func(T)) (unsubscribe func()) { return l.l.Add(fn) }

// emit runs every registered callback with v, each guarded by
// [contain]: a panic is logged under event and the rest still run.
func (l *listeners[T]) emit(logger *slog.Logger, event string, v T) {
	l.l.Emit(logger, observerPanic, event, v)
}

// contain runs a host callback, logging a panic under event instead of
// letting it unwind the node's goroutine.
func contain(logger *slog.Logger, event string, fn func()) {
	obs.Contain(logger, observerPanic, event, fn)
}

// queued wraps fn to run on the node's callback goroutine, one call after
// the other, while the node runs; Stop returns once every queued call ran.
// An OnFabricRemoved or OnFabricUpdated call queued while an owed event's
// hooks run (owedHookCalls: at start, and at a run-time rollback a
// fail-safe's end delivers) is exempt from the queue's drop rule
// (decisions 615, 622), as queuedExempt — a call another goroutine queues
// in that window included.
func (n *Node) queued(event string, fn func()) {
	if n.owedHooks.Load() && (event == eventFabricRemoved || event == eventFabricUpdated) {
		n.queuedExempt(event, fn)
		return
	}
	n.queuedCalls.Add(1)
	n.callbacks.Enqueue(func() { contain(n.logger, event, fn) })
}

// queuedExempt is queued with fn exempt from the callback queue's drop
// rule (serialqueue.Queue.EnqueueExempt): it runs while the node runs,
// however full the queue is. It is for an owed fabric event's hooks and
// its acknowledgement only, at start and at a run-time rollback — one
// call per owed event and async fabric hook, one acknowledgement per owed
// event, and a fabric hook another goroutine queues in that window — so
// what it queues is bounded by the events the store owes and the fabric
// changes made in that window (review II, R4-err-4751, decisions 615,
// 622).
func (n *Node) queuedExempt(event string, fn func()) {
	n.queuedCalls.Add(1)
	n.callbacks.EnqueueExempt(func() { contain(n.logger, event, fn) })
}
