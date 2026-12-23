// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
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
// emits after it released the lock and committed the operation's
// [specserver.Tx] ([eventQueue.emit]). One goroutine emits at a time. A
// controller's request that finds another goroutine emitting waits until
// the events raised before its emit are emitted, so its response never
// precedes its event; any other caller — a host call, a timer — leaves its
// events to the emitting goroutine and returns, since it may be a hook's
// call back into the server from inside that emit, whose events are
// emitted when the hook has returned.
type eventQueue struct {
	mu sync.Mutex
	// idle is signalled, under mu, whenever an event was emitted or the
	// emitting goroutine stopped; its L is mu, set at the first emit.
	idle     sync.Cond
	pending  []queuedEvent
	emitting bool
	// raised and emitted count the events raised and the events emitted
	// (or dropped by a panicking hook): an emit waits for emitted to
	// reach the raised it saw.
	raised, emitted uint64
}

// queuedEvent is one raised event and the ctx it is emitted under.
type queuedEvent struct {
	ctx     context.Context
	eventID datatype.EventID
	data    any
}

// eventSink is what the queue emits on: a [specserver.Server].
type eventSink interface {
	EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error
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
	q.raised++
	q.mu.Unlock()
	return nil
}

// emit emits the queued events on srv in the order raised, with no lock
// held across an emit; ctx is the caller's operation's, which decides
// whether it waits for another goroutine's emit (see [eventQueue]).
//
// A server not in the topology ([specserver.ErrNotMounted]) has no event
// log to record in: the state change stands, the event is dropped. Any
// other error of the emitter is the error of the call that emitted the
// event — returned, wrapped, as the servers returned EmitEvent's error
// before the queue — and logged, since the event may be another caller's,
// which returned already.
func (q *eventQueue) emit(ctx context.Context, srv eventSink) error {
	q.mu.Lock()
	if q.idle.L == nil {
		q.idle.L = &q.mu
	}
	mark := q.raised
	waits := contract.SubjectOf(ctx).IsPeer()
	for q.emitting {
		if !waits || q.emitted >= mark {
			q.mu.Unlock()
			return nil
		}
		q.idle.Wait()
	}
	q.emitting = true
	locked := true
	defer func() { // a hook's panic leaves the next caller to emit
		if !locked {
			q.mu.Lock()
			q.emitted++ // the event in flight: emitted or not, it is gone
		}
		q.emitting = false
		q.idle.Broadcast()
		q.mu.Unlock()
	}()
	var errs []error
	for len(q.pending) > 0 {
		next := q.pending[0]
		q.pending[0] = queuedEvent{}
		q.pending = q.pending[1:]
		locked = false
		q.mu.Unlock()
		if err := emitQueued(srv, next); err != nil {
			errs = append(errs, err)
		}
		q.mu.Lock()
		locked = true
		q.emitted++
		q.idle.Broadcast()
	}
	return errors.Join(errs...)
}

// emitQueued emits ev on srv under the ctx it was raised with. An error
// other than [specserver.ErrNotMounted] is returned, wrapped, and logged.
func emitQueued(srv eventSink, ev queuedEvent) error {
	err := srv.EmitEvent(ev.ctx, ev.eventID, ev.data)
	if err == nil || errors.Is(err, specserver.ErrNotMounted) {
		return nil
	}
	err = fmt.Errorf("energy: %w", err)
	logger().WarnContext(ev.ctx, "energy: event not emitted", "event", uint32(ev.eventID), "error", err.Error())
	return err
}

// logger is the package's logger: the process default, as specserver's
// (request_check.go). A server has no configuration of its own to carry
// one.
func logger() *slog.Logger { return slog.Default() }
