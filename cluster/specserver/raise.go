// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"context"
	"errors"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/datatype"
)

// ErrNotStoring refuses a [StoreCall.EmitEvent] outside the keep step of its
// store.
var ErrNotStoring = errors.New("specserver: StoreCall.EmitEvent outside the store's keep step")

// EmitEvent is [Server.EmitEvent] as a part of t's host set: the event is told
// once t commits, behind the changes stored through t so far, by the goroutine that
// tells the server's changes; what t stores later may still join the change ahead of
// it. The caller may hold the lock its own state is under: nothing is told before the
// commit, and one raised after it is told at once. An event the
// server does not emit, or whose payload it refuses, is an error now
// ([Elements.CheckEvent]); one of a server that is not in the topology when its
// turn comes is dropped, and the change stands.
//
// A peer's request that made the set waits for its event as it waits for its
// changes ([Server.SettleChanges]), for a bounded time: behind a listener or an
// event hook that blocks, the response leaves first.
func (t *Tx) EmitEvent(eventID datatype.EventID, data any) error {
	if err := t.s.CheckEvent(eventID, data); err != nil {
		return err
	}
	t.s.mu.Lock()
	st := t.s.raiseLocked(belongs{tx: t.tx}, nil, t.s.raised(t.ctx, eventID, data))
	t.s.mu.Unlock()
	st.Unlock()
	return nil
}

// EmitEvent queues an event the store emits, from the reaction's keep step
// alone ([ErrNotStoring]): it is told behind the change the store made — for a
// [Tx]'s store once the Tx commits —, under the ctx of the store, and otherwise
// as [Tx.EmitEvent] has it.
func (c StoreCall) EmitEvent(eventID datatype.EventID, data any) error {
	if c.emit == nil {
		return ErrNotStoring
	}
	return c.emit(eventID, data)
}

// emitting returns [StoreCall]'s emit for a store under ctx, and what runs the
// keep step it is open in. The events wait in s.raising, guarded by s.mu, which
// the store holds, for [Server.storeWith] to queue them behind the change.
func (s *Server) emitting(ctx context.Context) (emit func(datatype.EventID, any) error, during func(keep func())) {
	open := false
	emit = func(eventID datatype.EventID, data any) error {
		if !open {
			return ErrNotStoring
		}
		if err := s.CheckEvent(eventID, data); err != nil {
			return err
		}
		s.raising = append(s.raising, s.raised(ctx, eventID, data))
		return nil
	}
	return emit, func(keep func()) {
		open = true
		defer func() { open = false }()
		keep()
	}
}

// raised is the telling of an event that was checked when it was raised.
func (s *Server) raised(ctx context.Context, eventID datatype.EventID, data any) func() {
	return func() {
		if err := s.EmitEvent(ctx, eventID, data); err != nil && !errors.Is(err, ErrNotMounted) {
			logger().WarnContext(ctx, "matter.cluster.event_not_emitted", "cluster", s.def.Name, "event", uint32(eventID), "error", err.Error())
		}
	}
}

// raiseLocked queues the telling of events behind what is queued in st, the hold
// of the store they belong to, or in a hold of its own when st is nil; the caller
// holds s.mu and ends the returned hold after it released it.
func (s *Server) raiseLocked(to belongs, st *cluster.Storing, events ...func()) *cluster.Storing {
	if st == nil {
		st = s.tellLocked(to, nil, func(*cluster.Storing) {})
	}
	for _, event := range events {
		st.Then(event)
	}
	return st
}
