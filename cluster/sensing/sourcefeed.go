// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sensing

import (
	"context"
	"sync"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// sourceFeed carries a host's reading into the server that holds the
// attribute: store reads src and stores the reading as the host's set.
// While the server is started (start … stop) every notification of a src
// that is a [contract.ChangeNotifier] stores again; outside it nothing is
// stored — a notification still in flight when stop ran, or one of a
// subscription an earlier start made, is dropped. The stores run one at a
// time, in the order of the notifications, and none holds a lock across
// the store: a notification that arrives while another goroutine stores —
// a change listener's own among them — leaves its reading to that
// goroutine, which reads the source once more when it is done, so the
// last reading is the one stored. stop does not wait for a store that has
// begun: it may end after stop returned (a change listener may stop the
// server it hears). cluster/measurement's HeldBooleanState carries the
// same feed.
//
// store runs under the context of the reading it stores: start's, or the
// notification's — the latest one's when readings coalesce.
type sourceFeed struct {
	src   contract.BoolMeasurementSource
	store func(ctx context.Context)

	// mu guards started, gen, unsub, pending, pendingCtx and running.
	mu         sync.Mutex
	started    bool   // between start and stop
	gen        uint64 // counts the starts and the stops
	unsub      func()
	pending    bool            // a reading not yet stored
	pendingCtx context.Context // the context of the latest reading not yet stored
	running    bool            // a goroutine is storing
}

// start stores the source's reading under ctx and, on a notifying source,
// follows its notifications until stop. Idempotent: a started feed only
// stores the reading again. A feed without a source does nothing.
func (f *sourceFeed) start(ctx context.Context) {
	if f.src == nil {
		return
	}
	n, notifies := f.src.(contract.ChangeNotifier)
	f.mu.Lock()
	first := !f.started
	if first {
		f.started = true
		f.gen++
	}
	gen := f.gen
	f.mu.Unlock()
	if first && notifies {
		f.subscribe(n, gen)
	}
	f.refresh(ctx, gen)
}

// subscribe registers the feed's callback for the start gen. The host's
// registration runs with no lock held (ADR 0026 P6); a registration that
// panics leaves the feed stopped, so the next start registers again.
func (f *sourceFeed) subscribe(n contract.ChangeNotifier, gen uint64) {
	registered := false
	defer func() {
		if registered {
			return
		}
		f.mu.Lock()
		if f.started && f.gen == gen {
			f.started = false
			f.gen++
		}
		f.mu.Unlock()
	}()
	// The notification is a host call: its ctx is entered, so neither the
	// host's cancellation nor a request value it carries reaches the store
	// (concept v15 invariant I) — the coalesced store may run after the
	// host's call has returned.
	unsub := n.OnMatterValueChanged(func(ctx context.Context) { f.refresh(hostcall.Enter(ctx), gen) })
	registered = true
	f.mu.Lock()
	if f.started && f.gen == gen {
		f.unsub, unsub = unsub, nil
	}
	f.mu.Unlock()
	if unsub != nil { // stopped, or started anew, meanwhile
		unsub()
	}
}

// stop ends following the source: no store begins after it.
func (f *sourceFeed) stop() {
	f.mu.Lock()
	unsub := f.unsub
	f.unsub = nil
	if f.started {
		f.started = false
		f.gen++
	}
	f.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

// refresh stores the source's reading for the start gen under ctx, or
// leaves it to the goroutine storing now, which stores it under ctx. A
// refresh of another start, or of a stopped feed, stores nothing.
func (f *sourceFeed) refresh(ctx context.Context, gen uint64) {
	f.mu.Lock()
	if !f.started || f.gen != gen {
		f.mu.Unlock()
		return
	}
	f.pending, f.pendingCtx = true, ctx
	if f.running {
		f.mu.Unlock()
		return
	}
	f.running = true
	locked := true
	defer func() { // a panicking store leaves the next refresh to store
		if !locked {
			f.mu.Lock()
		}
		f.running = false
		f.pendingCtx = nil
		f.mu.Unlock()
	}()
	for f.pending && f.started {
		next := f.pendingCtx
		f.pending, f.pendingCtx = false, nil
		locked = false
		f.mu.Unlock()
		f.store(next) //nolint:contextcheck // the stored reading's own context: the latest coalesced notification's
		f.mu.Lock()
		locked = true
	}
	f.pending = false
}
