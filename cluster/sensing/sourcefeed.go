// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package sensing

import (
	"sync"

	"thingfabric.dev/go-fabric/contract"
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
type sourceFeed struct {
	src   contract.BoolMeasurementSource
	store func()

	// mu guards started, gen, unsub, pending and running.
	mu      sync.Mutex
	started bool   // between start and stop
	gen     uint64 // counts the starts and the stops
	unsub   func()
	pending bool // a reading not yet stored
	running bool // a goroutine is storing
}

// start stores the source's reading and, on a notifying source, follows
// its notifications until stop. Idempotent: a started feed only stores
// the reading again. A feed without a source does nothing.
func (f *sourceFeed) start() {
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
	f.refresh(gen)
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
	unsub := n.OnMatterValueChanged(func() { f.refresh(gen) })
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

// refresh stores the source's reading for the start gen, or leaves it to
// the goroutine storing now. A refresh of another start, or of a stopped
// feed, stores nothing.
func (f *sourceFeed) refresh(gen uint64) {
	f.mu.Lock()
	if !f.started || f.gen != gen {
		f.mu.Unlock()
		return
	}
	f.pending = true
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
		f.mu.Unlock()
	}()
	for f.pending && f.started {
		f.pending = false
		locked = false
		f.mu.Unlock()
		f.store()
		f.mu.Lock()
		locked = true
	}
	f.pending = false
}
