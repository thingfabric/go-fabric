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
// that is a [contract.ChangeNotifier] stores again. The stores run one at
// a time, in the order of the notifications, and none holds a lock across
// the store: a notification that arrives while another goroutine stores —
// a change listener's own among them — leaves its reading to that
// goroutine, which reads the source once more when it is done, so the
// last reading is the one stored. cluster/measurement's HeldBooleanState
// carries the same feed.
type sourceFeed struct {
	src   contract.BoolMeasurementSource
	store func()

	// mu guards following, gen, unsub, pending and running.
	mu        sync.Mutex
	following bool   // started on a notifying source, not stopped since
	gen       uint64 // counts the starts that subscribed
	unsub     func()
	pending   bool // a reading not yet stored
	running   bool // a goroutine is storing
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
	first := notifies && !f.following
	if first {
		f.following = true
		f.gen++
	}
	gen := f.gen
	f.mu.Unlock()
	if first {
		// The host's registration runs with no lock held (ADR 0026 P6).
		unsub := n.OnMatterValueChanged(f.refresh)
		f.mu.Lock()
		if f.following && f.gen == gen {
			f.unsub, unsub = unsub, nil
		}
		f.mu.Unlock()
		if unsub != nil { // stopped, or started anew, meanwhile
			unsub()
		}
	}
	f.refresh()
}

// stop ends following the source's notifications.
func (f *sourceFeed) stop() {
	f.mu.Lock()
	unsub := f.unsub
	f.unsub, f.following = nil, false
	f.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

// refresh stores the source's reading, or leaves it to the goroutine
// storing now.
func (f *sourceFeed) refresh() {
	f.mu.Lock()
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
	for f.pending {
		f.pending = false
		locked = false
		f.mu.Unlock()
		f.store()
		f.mu.Lock()
		locked = true
	}
}
