// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"iter"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/im/subscription"
)

// reporter is what the ongoing reports of all subscriptions share, a state
// component of the Bridge (ADR 0005, amendment of 2026-12-11): the exchanges
// they ride and the event-emit lock. What belongs to one subscription is its
// [reportState]. Its fields are touched only in the files
// TestBridgeComponentStateIsPrivate lists for it — this file and the
// report path — and elsewhere
// through its methods. Its locks are leaves: nothing of the Bridge and
// no port is called while one is held, except the subscription fan-out
// that emitMu serialises by design ([Bridge.EmitEvent]).
type reporter struct {
	// exchanges finds a subscription by the exchange its last report rides.
	exchanges reportExchanges

	// emitMu makes an event's append and its subscription fan-out one
	// step ([Bridge.EmitEvent]), so subscriptions learn of events in
	// number order: a subscription keeps only the lowest number it owes
	// and reads the rest from the Bridge's eventLog when its report is
	// due.
	emitMu sync.Mutex

	// chunkTimeoutOverride pins the per-chunk
	// StatusResponse wait bound ([Bridge.chunkStatusResponseTimeout])
	// for tests that must not sit through the derived MRP worst case;
	// zero (production) derives it.
	chunkTimeoutOverride time.Duration

	// manager holds the subscriptions, nil before one is attached.
	manager atomic.Pointer[subscription.Manager]
}

// attach makes m the manager whose subscriptions targets covers.
func (r *reporter) attach(m *subscription.Manager) { r.manager.Store(m) }

// targets yields the target of every live subscription.
func (r *reporter) targets() iter.Seq[subTarget] {
	return func(yield func(subTarget) bool) {
		m := r.manager.Load()
		if m == nil {
			return
		}
		for sub := range m.All() {
			if target, live := reportStateOf(sub).live(); live && !yield(target) {
				return
			}
		}
	}
}

// chunkTimeout returns the per-chunk bound a test pinned, zero when none
// is ([Bridge.chunkStatusResponseTimeout]).
func (r *reporter) chunkTimeout() time.Duration { return r.chunkTimeoutOverride }

// withEmitLock runs f under emitMu, which makes an event's append and its
// subscription fan-out one step ([Bridge.recordAndFanOut]).
func (r *reporter) withEmitLock(f func()) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	f()
}
