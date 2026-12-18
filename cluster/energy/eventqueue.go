// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package energy

import (
	"context"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// eventQueue emits the events a server raises under its own lock once that
// lock is released, in the order they were raised. An event's emitter may
// reach a host hook inline (the bridge's SetOnEvent), and a hook may call
// the server back — the module's contract for every observer
// (specserver.AroundStore's rule, server.go) — so no lock of the server's
// may be held across the emit.
//
// The server raises an event while it holds its lock ([eventQueue.raise]),
// so the queue's order is the order the server decided the events in, and
// emits after it released the lock ([eventQueue.emit]). One goroutine
// emits at a time: a caller that finds another emitting leaves its events
// to that one and returns — a hook's call back into the server among them,
// whose events are emitted when the hook has returned. A caller nobody
// races emits before it returns.
type eventQueue struct {
	mu       sync.Mutex
	pending  []queuedEvent
	emitting bool
}

// queuedEvent is one raised event and the ctx it is emitted under.
type queuedEvent struct {
	ctx     context.Context
	eventID datatype.EventID
	data    any
}

// raise queues eventID on srv under ctx: an event outside EventList is
// refused now ([specserver.ErrNotEmitted]), as [specserver.Server.EmitEvent]
// would refuse it. The caller holds the lock that orders the server's
// decisions.
func (q *eventQueue) raise(ctx context.Context, srv *specserver.Server, eventID datatype.EventID, data any) error {
	if !srv.Emits(eventID) {
		return fmt.Errorf("energy: %w: %s event 0x%02X", specserver.ErrNotEmitted, srv.Definition().Name, eventID)
	}
	q.mu.Lock()
	q.pending = append(q.pending, queuedEvent{ctx: ctx, eventID: eventID, data: data})
	q.mu.Unlock()
	return nil
}

// emit emits the queued events on srv in the order raised, with no lock
// held across an emit. A server not in the topology
// ([specserver.ErrNotMounted]) has no event log to record in: the state
// change stands, the event is dropped.
func (q *eventQueue) emit(srv *specserver.Server) {
	q.mu.Lock()
	if q.emitting {
		q.mu.Unlock()
		return
	}
	q.emitting = true
	locked := true
	defer func() { // a hook's panic leaves the next caller to emit
		if !locked {
			q.mu.Lock()
		}
		q.emitting = false
		q.mu.Unlock()
	}()
	for len(q.pending) > 0 {
		next := q.pending[0]
		q.pending[0] = queuedEvent{}
		q.pending = q.pending[1:]
		locked = false
		q.mu.Unlock()
		_ = srv.EmitEvent(next.ctx, next.eventID, next.data)
		q.mu.Lock()
		locked = true
	}
}
