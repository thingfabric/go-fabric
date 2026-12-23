// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"cmp"
	"errors"
	"slices"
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
// ([Names.settle]), and hands out what the two put in the outbox once the
// lock is released. It reports whether it ran, which it does not on a
// closed cache. One exported call, one received packet and one timer are a
// turn each. A turn never begins inside another: fn and what it calls use
// the unexported functions.
func (n *Names) turn(fn func()) bool {
	if !n.decide(fn) {
		return false
	}
	n.deliver()
	return true
}

// deliver hands out what is in the outbox. When a callback ends it by a
// panic, which goes on to the caller, a goroutine of the cache hands out
// the rest: a caller that recovers may be the last one for a long time.
func (n *Names) deliver() {
	delivered := false
	defer func() {
		if !delivered && n.open() {
			n.workers.Go(n.deliver)
			n.mu.Unlock()
		}
	}()
	n.outbox.Deliver(false)
	delivered = true
}

// decide is a turn without the delivery.
func (n *Names) decide(fn func()) bool {
	if !n.open() {
		return false
	}
	defer n.mu.Unlock()
	n.now = n.clock.Monotonic()
	fn()
	n.settle()
	return true
}

// recordReaction is what a turn still owes a name whose records changed:
// to tell its observers, or, when unused is set, to drop the name if
// nothing needs it by then.
type recordReaction struct {
	name   *Name
	unused bool
}

// settle does what the turn's changes lead to: first the names it discovered
// are announced, a name whose records went again meanwhile excepted, before the
// reactions to changed records, in the order they were recorded; then each service whose
// addresses or parameters changed tells its observers, once, with the
// reactions that causes; and last the solicitor puts one query together for
// all that was asked for on the way. It reports how many services spoke.
//
// The query comes last because in matter.js the service's pause begins
// before the solicitor's, so what a service's change leads to joins the
// pending query (packages/general/src/net/dns-sd/IpService.ts:342-355 and
// DnssdSolicitor.ts:213-230 at effbe2151).
//
// It ends: what a service's observers do — asking for a host, delivering a
// device — changes no record, so each service speaks once, and the query
// changes nothing.
func (n *Names) settle() (told int) {
	n.react()
	for ; len(n.changed) > 0; told++ {
		s := n.changed[0]
		n.changed = n.changed[1:]
		s.emitChanged()
		n.react()
	}
	n.solicitor.emit()
	return told
}

// react announces discovered names and runs the reactions, those that the one or
// the other leads to included: a discovery goes before every reaction.
func (n *Names) react() {
	for {
		if len(n.newly) > 0 {
			nm := n.newly[0]
			n.newly = n.newly[1:]
			if nm.isDiscovered() {
				n.discovered.Emit(n.logger, "matter.discovery.listener_panic", "discovered", nm)
			}
			continue
		}
		if len(n.reactions) == 0 {
			return
		}
		r := n.reactions[0]
		n.reactions = n.reactions[1:]
		if r.unused {
			r.name.deleteStillUnused()
		} else {
			r.name.emitChanges()
		}
	}
}

// timer is one armed timer of the cache. Firing is a turn, which does
// nothing once the timer was stopped, also when it had fired by then and
// waited for the lock.
type timer struct {
	names *Names
	clock fabricclock.Timer
	fn    func()
	// due is the clock's elapsed reading at which it fires, seq its place
	// in the order of arming.
	due time.Duration
	seq uint64
}

// after arms a timer that runs fn in a turn once d has passed since the
// start of this one, so timers that a turn arms for the same time are due
// together. Called from a turn, or before the cache is shared.
func (n *Names) after(d time.Duration, fn func()) *timer {
	n.armed++
	t := &timer{names: n, fn: fn, due: n.now + d, seq: n.armed}
	n.timers[t] = struct{}{}
	t.clock = n.clock.AfterFunc(d, func() { n.turn(t.fire) })
	return t
}

// fire runs in one turn every timer that is due with t, in the order they
// are due and were armed: what they ask for goes out in one query. In
// matter.js, too, the timers due at one time run before the solicitor
// gathers (notes/parity/matter/dnssd-query-packets.ts).
func (t *timer) fire() {
	n := t.names
	if _, armed := n.timers[t]; !armed {
		return
	}
	var due []*timer
	for o := range n.timers {
		if o.due <= max(n.now, t.due) {
			due = append(due, o)
		}
	}
	slices.SortFunc(due, func(a, b *timer) int {
		return cmp.Or(cmp.Compare(a.due, b.due), cmp.Compare(a.seq, b.seq))
	})
	for _, o := range due {
		if _, armed := n.timers[o]; armed { // not stopped by one before it
			o.stop()
			o.fn()
		}
	}
}

// stop disarms the timer. Called from a turn; stopping one that has fired
// or was stopped does nothing.
func (t *timer) stop() {
	delete(t.names.timers, t)
	t.clock.Stop()
}
