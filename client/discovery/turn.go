// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"errors"
	"time"

	fabricclock "thingfabric.dev/go-fabric/clock"
)

// ErrClosed is returned by an operation on a [Names] that has been closed.
var ErrClosed = errors.New("discovery: closed")

// clock is the time source of a [Names], the module's port
// ([fabricclock.Clock]). Production uses the wall clock; tests substitute
// a [thingfabric.dev/go-fabric/clock/clocktest.Fake] that fires timers
// on demand.
type clock = fabricclock.Clock

// open takes the cache's lock and reports whether the cache is open; on a
// closed one the lock is not held. The caller releases it:
//
//	if !n.open() {
//		return nil
//	}
//	defer n.mu.Unlock()
//
// That is all a call needs that changes no record and asks for nothing.
// Every other one is a [Names.turn].
func (n *Names) open() bool {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return false
	}
	return true
}

// turn runs fn under the cache's lock, then what follows from it
// ([Names.settle]), and hands out what the two decided to send or to tell
// ([Names.deliver]). It reports whether it ran, which it does not on a
// closed cache. One exported call, one received packet and one timer are a
// turn each. A turn never begins inside another: fn and what it calls use
// the unexported functions.
func (n *Names) turn(fn func()) bool {
	if !n.open() {
		return false
	}
	defer n.mu.Unlock()
	fn()
	n.settle()
	n.deliver()
	return true
}

// recordReaction is what a turn still owes a name whose records changed:
// to tell its observers, or, when unused is set, to drop the name if
// nothing needs it by then.
type recordReaction struct {
	name   *Name
	unused bool
}

// followUp is what a turn does once every name has reacted: a service
// tells its observers, or the solicitor, when service is nil, puts the
// turn's query together.
type followUp struct{ service *Service }

// settle does what the turn's changes lead to, in the order they were
// recorded: first the reactions to changed records, then the follow-ups,
// each with the reactions it causes in turn. So a query holds all that one
// packet leaves open, and a service speaks once about all that changed. It
// reports how many follow-ups it ran.
//
// It ends: a query is due at most once at a time and changes nothing, a
// service speaks once for its changes, and what its observers do — asking
// for a host, delivering a device — changes no record. A turn therefore
// has at most two queries and one follow-up per service that changed.
func (n *Names) settle() (followUps int) {
	n.react()
	for len(n.followUps) > 0 {
		f := n.followUps[0]
		n.followUps = n.followUps[1:]
		if f.service != nil {
			f.service.emitChanged()
		} else {
			n.solicitor.emit()
		}
		n.react()
		followUps++
	}
	return followUps
}

func (n *Names) react() {
	for len(n.reactions) > 0 {
		r := n.reactions[0]
		n.reactions = n.reactions[1:]
		if r.unused {
			r.name.deleteStillUnused()
		} else {
			r.name.emitChanges()
		}
	}
}

// send puts out in the outbox. Called from a turn; out runs without the
// lock.
func (n *Names) send(out func()) { n.outbox = append(n.outbox, out) }

// deliver empties the outbox in order, releasing the lock for each output,
// unless another goroutine does so already or a caller up this goroutine's
// stack: an output that begins a turn leaves what that turn adds to the
// delivery it is part of. The caller holds the lock.
func (n *Names) deliver() {
	if n.delivering != nil {
		return
	}
	done := make(chan struct{})
	n.delivering = done
	defer func() {
		n.delivering = nil
		close(done)
	}()
	for len(n.outbox) > 0 {
		out := n.outbox[0]
		n.outbox[0] = nil
		n.outbox = n.outbox[1:]
		n.handOut(out)
	}
}

func (n *Names) handOut(out func()) {
	n.mu.Unlock()
	defer n.mu.Lock()
	out()
}

// caughtUp waits until what the turns so far put in the outbox has been
// handed out, or the cache closes. Not for a call a callback may make: it
// would wait for itself.
func (n *Names) caughtUp() {
	reached := make(chan struct{})
	if !n.turn(func() { n.send(func() { close(reached) }) }) {
		return
	}
	select {
	case <-reached:
	case <-n.done:
	}
}

// timer is one armed timer of the cache. Firing is a turn of its own,
// which does nothing once the timer was stopped, also when it had fired by
// then and waited for the lock.
type timer struct {
	names *Names
	clock fabricclock.Timer
}

// after arms a timer that runs fn as a turn once d has passed. Called from
// a turn, or before the cache is shared.
func (n *Names) after(d time.Duration, fn func()) *timer {
	t := &timer{names: n}
	n.timers[t] = struct{}{}
	t.clock = n.clock.AfterFunc(d, func() {
		n.turn(func() {
			if _, armed := n.timers[t]; !armed {
				return
			}
			delete(n.timers, t)
			fn()
		})
	})
	return t
}

// stop disarms the timer. Called from a turn; stopping one that has fired
// or was stopped does nothing.
func (t *timer) stop() {
	delete(t.names.timers, t)
	t.clock.Stop()
}
