// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/PeerConnection.ts (matter.js) — the order of its steps is the behaviour, held by TestConnectionFallbackKeepsRunningUnmarkedBesideFirstDiscovered.

package peer

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/transport/route"
)

// scheduleAttempts starts an attempt per queued address, the most desirable
// first; the earlier ones go on. It ends with the process, or once an attempt
// has a session.
//
// The next address starts DelayBeforeNextAddress after the latest start. That
// wait ends early when the attempt it is counted from is gone, its address
// deleted (deleteAddressLocked), or when any attempt fails without reaching the
// node (advanceAfterFailure). An address whose deletion ended the wait does not
// start again before the wait it began is over (candidate.notBefore), and one
// whose deletion is on its way does not start (heldLocked).
//
// Three starts are beside an attempt in flight, each once. The proven host's
// address may be queued after an attempt at another target has started — the
// service delivers its addresses one at a time in the desirability order;
// preemptForProvenLocked then starts it at once. So does the first discovered
// address beside an anchored operational address in flight (anchorBesideLocked),
// and a discovered address while only hinted ones are (hintBesideLocked).
func (c *connection) scheduleAttempts() {
	changes := c.p.service.Changes(c.ctx)
	for {
		c.mu.Lock()
		if c.ctx.Err() != nil || c.session != nil {
			c.mu.Unlock()
			return
		}
		started, wait := c.startNextLocked()
		c.mu.Unlock()
		if !started && !c.awaitNext(wait, changes) {
			return
		}
	}
}

// startNextLocked starts the next address when one may start now. Otherwise
// wait is the time until one may; 0 when no time decides that.
func (c *connection) startNextLocked() (started bool, wait time.Duration) {
	if c.candidates.queue.Len() == 0 {
		return false, 0
	}
	discovered := c.p.service.Addresses()
	exempt := exemptNone
	if !c.lastAttemptAt.IsZero() {
		exempt = c.exemptionLocked(discovered)
		delay := c.timing.DelayBeforeNextAddress - c.p.set.clock.Now().Sub(c.lastAttemptAt)
		if exempt == exemptNone && delay > 0 {
			return false, delay
		}
	}
	t, ok := c.shiftLocked(discovered)
	if !ok {
		return false, c.nextReturnLocked()
	}
	c.candidates.grant(t.addr.AddrPort(), exempt)
	c.initiateAttemptLocked(t)
	return true, 0
}

// awaitNext waits until the queue is worth another look: after d, 0 for no
// time, at a signal, or at a change of the service, which may advertise a queued
// address again without a word of the change stream. It is false when the process
// ended.
func (c *connection) awaitNext(d time.Duration, changes <-chan struct{}) bool {
	var due chan struct{}
	if d > 0 {
		due = make(chan struct{})
		t := c.p.set.clock.AfterFunc(d, func() { close(due) })
		defer t.Stop()
	}
	select {
	case <-due:
	case <-c.wake:
	case _, open := <-changes:
		// Closed, the cache is too: the process ends.
		return open
	case <-c.ctx.Done():
		return false
	}
	return true
}

// heldLocked reports whether the queued address a may not start now: it ended
// the wait for the next address by its deletion and the wait it began is not over
// (candidate.notBefore), or discovery does not carry it any more, and its
// deletion is on the way — the service is ahead of the stream the process reads,
// and one packet may withdraw many. What discovery need not carry is a hinted
// address, a retained one and the operational one, the fallback.
func (c *connection) heldLocked(a discovery.Address, discovered []discovery.Address) bool {
	ap := a.AddrPort()
	k := c.candidates.at(ap)
	if k.notBefore.After(c.p.set.clock.Now()) {
		return true
	}
	if k.hint == hintActive || k.retention != nil || k.fallback != nil || advertised(discovered, ap) {
		return false
	}
	op := c.p.Descriptor().OperationalAddress
	return op == nil || addressOf(op).AddrPort() != ap
}

// nextReturnLocked is the time until the first queued address that waits for its
// notBefore may start; 0 for none.
func (c *connection) nextReturnLocked() time.Duration {
	now, first := c.p.set.clock.Now(), time.Duration(0)
	for v := range c.candidates.queue.Keys() {
		if d := c.candidates.at(v.ap).notBefore.Sub(now); d > 0 && (first == 0 || d < first) {
			first = d
		}
	}
	return first
}

// exemptionLocked is why the next address starts at once although another
// started just before, exemptNone when it waits.
func (c *connection) exemptionLocked(discovered []discovery.Address) exemption {
	switch {
	case c.anchorBesideLocked(discovered):
		return exemptAnchor
	case c.hintBesideLocked(discovered):
		return exemptHint
	}
	return exemptNone
}

// shiftLocked takes the most desirable queued address: by
// discovery.CompareDesirability, the variants of one address by their index
// in the transport list, the first queued of equals — with the proven host's
// addresses ahead of every other (provenHost, compareForHost) while
// discovered, the service's addresses, carries it, and the fallback ahead of
// every other while it does not (fallbackFirstLocked), then the retained
// addresses ahead of the rest (retainLocked), the hinted ones after the rest
// (HintAddresses). The proven host is learned first (learnHost). An address that
// may not start now is passed over (heldLocked).
func (c *connection) shiftLocked(discovered []discovery.Address) (t target, ok bool) {
	c.p.learnHost(discovered)
	known := c.p.operationalHost()
	host := provenHost(known, discovered)
	first := c.fallbackFirstLocked(known, discovered)
	rank := func(a, b discovery.Address) int {
		if first != nil {
			if af, bf := a.AddrPort() == first.AddrPort(), b.AddrPort() == first.AddrPort(); af != bf {
				if af {
					return -1
				}
				return 1
			}
		}
		if ar, br := c.retainedLocked(a.AddrPort()), c.retainedLocked(b.AddrPort()); ar != br {
			if ar {
				return -1
			}
			return 1
		}
		if ah, bh := c.hintedLocked(a), c.hintedLocked(b); ah != bh {
			if ah {
				return 1
			}
			return -1
		}
		return compareForHost(host, a, b)
	}
	transports := c.p.ResolveTransports(c.required, c.preferred)
	index := func(t target) int {
		return slices.IndexFunc(transports, func(tr route.Transport) bool { return (tr == route.TransportTCP) == t.tcp })
	}
	return c.candidates.next(func(t target) bool { return c.heldLocked(t.addr, discovered) }, func(a, b target) int {
		if d := rank(a.addr, b.addr); d != 0 {
			return d
		}
		return index(a) - index(b)
	})
}

// provenHost is the peer's operational host (Descriptor.OperationalHost)
// while discovery advertises it — some discovered address carries it —
// and empty otherwise: a host no longer advertised at all (a genuine
// re-registration under a new one) gives the parity order back, and the
// next session proves the new host.
//
// Ahead of both references: matter.js ranks an address by
// class, health and DNS priority and knows no host
// (packages/general/src/net/ServerAddressSet.ts:165-184 at 2fc8945be); chip's lookup scores an
// address by class, IPv6 link-local highest, puts one the host knows no
// route to last unless the platform installs a scorer of its own
// (src/lib/dnssd/IPAddressSorter.cpp:30-63, IPAddressSorter.cpp:102-113), and keeps the DNS-SD
// interface only for link-local
// (src/lib/address_resolve/AddressResolve_DefaultImpl.cpp:130-141, both at
// connectedhomeip 043d5633). Neither tells two SRV targets of one instance
// apart. The session does: the node answered from an address one target
// owns (issue 478: a border router answered a Thread node's instance with
// an SRV to its own host, and its link-local address cost every reconnect
// DelayBeforeNextAddress).
func provenHost(host string, discovered []discovery.Address) string {
	if host == "" {
		return ""
	}
	for _, a := range discovered {
		if a.Host == host {
			return host
		}
	}
	return ""
}

// compareForHost orders two addresses for an attempt, negative when a is
// tried first: the proven host's before any other — a ranking, not a
// filter: the other targets stay candidates after it — then
// [discovery.CompareDesirability]. An empty host is the desirability
// order alone.
func compareForHost(host string, a, b discovery.Address) int {
	if host != "" {
		if ah, bh := a.Host == host, b.Host == host; ah != bh {
			if ah {
				return -1
			}
			return 1
		}
	}
	return discovery.CompareDesirability(a, b)
}

// orderForPeer is addrs — discovered, most desirable first — with the
// peer's proven host's addresses moved ahead of the others, each group in
// the order given: the order the address monitor walks the alternates in,
// the same as the connection's (shiftLocked). The proven host is learned
// first (learnHost).
func orderForPeer(p *Peer, addrs []discovery.Address) []discovery.Address {
	out := slices.Clone(addrs)
	p.learnHost(addrs)
	host := provenHost(p.operationalHost(), addrs)
	if host == "" {
		return out
	}
	slices.SortStableFunc(out, func(a, b discovery.Address) int {
		switch ah, bh := a.Host == host, b.Host == host; {
		case ah == bh:
			return 0
		case ah:
			return -1
		}
		return 1
	})
	return out
}

// provenHostAbsent reports whether the peer has a proven host
// (Descriptor.OperationalHost) that no discovered address carries.
func provenHostAbsent(known string, discovered []discovery.Address) bool {
	return known != "" && provenHost(known, discovered) == ""
}

// fallbackFirstLocked is the fallback when it ranks ahead of every other
// pending address — the proven host is known and no discovered address
// carries it (BD-Matter-ProvenOperationalHost, issue 488) — else nil.
func (c *connection) fallbackFirstLocked(known string, discovered []discovery.Address) *discovery.Address {
	if !provenHostAbsent(known, discovered) {
		return nil
	}
	return c.candidates.fallback()
}

// hostOwning is the SRV target of the discovered address a is, empty when
// it is none.
func hostOwning(discovered []discovery.Address, a *net.UDPAddr) string {
	ap := addressOf(a).AddrPort()
	for _, d := range discovered {
		if d.Host != "" && d.AddrPort() == ap {
			return d.Host
		}
	}
	return ""
}

// expand is one variant of a per transport to attempt, or its UDP one without
// a transport list.
func (c *connection) expand(a discovery.Address) []target {
	transports := c.p.ResolveTransports(c.required, c.preferred)
	if transports == nil {
		return []target{{addr: a}}
	}
	out := make([]target, 0, len(transports))
	for _, tr := range transports {
		out = append(out, target{addr: a, tcp: tr == route.TransportTCP})
	}
	return out
}

// pendingAddLocked queues t once and reports whether it did. A queued entry
// without a host — the fallback, from the operational address — takes the
// host discovery names for the same address, so the proven host ranks it
// (compareForHost); that counts as queued.
func (c *connection) pendingAddLocked(t target) bool {
	if queued, ok := c.candidates.queue.Get(t.key()); ok {
		if queued.Host != "" || t.addr.Host == "" {
			return false
		}
		queued.Host = t.addr.Host
		c.candidates.queue.Set(t.key(), queued)
		return true
	}
	c.candidates.queue.Set(t.key(), t.addr)
	c.signal()
	return true
}

// preemptForProvenLocked starts a newly queued address of the proven host
// at once: when a carries the peer's operational host and no attempt at
// that host is in flight, the stagger is reset and the scheduler woken;
// shiftLocked ranks the address first, and its attempt sets the stagger
// again for the addresses after it. An attempt already running at another
// target continues. This module's (BD-Matter-ProvenOperationalHost): the
// service delivers its addresses one at a time in the desirability order,
// so the proven host's may arrive after another target's link-local
// address was attempted — a preemption, not a wait.
//
// An attempt queued without a host — the fallback, from the operational
// address — is at the proven host once discovery names the host for its
// address (hostOwning).
func (c *connection) preemptForProvenLocked(a discovery.Address) {
	host := c.p.operationalHost()
	if a.Host == "" || a.Host != host || c.lastAttemptAt.IsZero() {
		return
	}
	var discovered []discovery.Address
	for att := range c.candidates.attempts.Values() {
		if att.addr.Host == host {
			return
		}
		if att.addr.Host == "" {
			if discovered == nil {
				discovered = c.p.service.Addresses()
			}
			if hostOwning(discovered, att.addr.UDPAddr()) == host {
				return
			}
		}
	}
	c.lastAttemptAt = time.Time{}
	c.signal()
}

// retireStaleFallback drops the speculative fallback once discovery
// settled on addresses without it, so the discovered address starts
// without the stagger: the fallback was a guess, not a load on the peer.
//
// It looks again when the service changes and when the process marks the
// fallback or ends a retention (refall): the process marks the fallback on
// its own goroutine after the service's change, so a look at the change
// alone could come before the mark and miss it — the retirement then
// depended on which goroutine ran first (issue 507's reproduction). The
// decision after the stabilization delay is taken under the process's lock
// with the retirement.
func (c *connection) retireStaleFallback() {
	changes := c.p.service.Changes(c.ctx)
	for c.ctx.Err() == nil {
		if !c.fallbackSuperseded() {
			select {
			case _, ok := <-changes:
				if !ok {
					return
				}
			case <-c.refall:
			case <-c.ctx.Done():
				return
			}
			continue
		}
		if !c.sleep(c.ctx, c.timing.AddressChangeStabilizationDelay) {
			return
		}
		c.mu.Lock()
		if c.fallbackSupersededLocked() {
			stale := *c.candidates.fallback()
			c.candidates.setFallback(nil)
			c.lastAttemptAt = time.Time{}
			c.deleteAddressLocked(stale, "the fallback is superseded by discovered addresses", true)
			c.signal()
		}
		c.mu.Unlock()
	}
}

// rewakeLocked wakes retireStaleFallback to look again.
func (c *connection) rewakeLocked() {
	select {
	case c.refall <- struct{}{}:
	default:
	}
}

// fallbackSuperseded is fallbackSupersededLocked under the process's lock.
func (c *connection) fallbackSuperseded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fallbackSupersededLocked()
}

// fallbackSupersededLocked reports whether the fallback has been replaced:
// discovery knows addresses and the fallback is none of them.
//
// Ahead of matter.js, a fallback queued because the proven host is absent
// from the discovered addresses is not superseded by another target's
// (BD-Matter-ProvenOperationalHost): it stays until a discovered address
// carries the host.
//
// Nor is a retained fallback (retainLocked) before its bound. matter.js
// retires a superseded fallback after addressChangeStabilizationDelay
// (packages/protocol/src/peer/PeerConnection.ts:285-330 at 2fc8945be); this
// module keeps it: another target's SRV answering for the node's instance is
// not evidence that the node's address is stale (issue 507: a border router's
// SRV to its own host), and the stagger still starts the discovered targets
// beside it, so nothing is stranded.
func (c *connection) fallbackSupersededLocked() bool {
	fb := c.candidates.fallback()
	if fb == nil || c.retainedLocked(fb.AddrPort()) {
		return false
	}
	addrs := c.p.service.Addresses()
	if len(addrs) == 0 || provenHostAbsent(c.p.operationalHost(), addrs) {
		return false
	}
	for _, a := range addrs {
		if a.AddrPort() == fb.AddrPort() {
			return false
		}
	}
	return true
}

// addAddressLocked queues a discovered address unless it is attempted. When
// the attempt is the fallback's, discovery has confirmed the guess: the mark
// goes, and the process is kicked, for a fresh Sigma1 may now reach the node.
//
// The address advertised again ends its retention; an address of the
// proven host ends the retention of the host's others too: its fresh set
// replaces them, and a retained address it no longer carries is deleted as
// discovery's deletion would have deleted it (provenHostReturnedLocked).
//
// An address that cannot be the destination of a datagram to one host is
// not queued, silently as a hinted one: the filter a hinted address meets
// (unicastDestination, HintAddresses), since any host on the link can send the
// record that names it. matter.js takes a discovered address as it stands
// (unicastDestination's doc).
func (c *connection) addAddressLocked(a discovery.Address) {
	if !unicastDestination(a.IP) {
		return
	}
	ap := a.AddrPort()
	if a.Host != "" {
		c.candidates.note(ap, func(k *candidate) { k.host = a.Host })
	}
	if c.candidates.at(ap).hint != hintNone {
		c.candidates.note(ap, func(k *candidate) { k.hint = hintDiscovered })
	}
	c.candidates.note(ap, func(k *candidate) { k.spent = false })
	c.unretainLocked(ap)
	c.provenHostReturnedLocked(a)
	for _, v := range c.expand(a) {
		if c.candidates.attempts.Has(v.key()) {
			if c.candidates.isFallback(ap) {
				c.candidates.setFallback(nil)
				c.kickLocked(kickDiscover)
			}
			continue
		}
		if c.pendingAddLocked(v) {
			c.preemptForProvenLocked(v.addr)
		}
	}
}

// maybeAttemptFallbackLocked queues the descriptor's operational address
// when nothing else is attempted, queued or discovered.
//
// Ahead of matter.js (BD-Matter-ProvenOperationalHost), it is queued too
// when the peer's proven host is known but no discovered address carries
// it, and then ranks ahead of the other targets' addresses
// (fallbackFirstLocked): they follow the operational address's transport
// variants, each DelayBeforeNextAddress after the one before. Another
// responder's cache-flush SRV removes the node's own SRV from the cache
// until the node answers again (RFC 6762 §10.2); the session, not the
// momentary cache, says which target is the node (issue 488).
//
// Without a proven host the operational address is queued, too, while
// discovery advertises other addresses and not it (anchorLocked).
func (c *connection) maybeAttemptFallbackLocked() {
	if c.anchorLocked() || c.candidates.attempts.Len() > 0 || c.candidates.queue.Len() > 0 {
		return
	}
	if discovered := c.p.service.Addresses(); len(discovered) > 0 && !provenHostAbsent(c.p.operationalHost(), discovered) {
		return
	}
	op := c.p.Descriptor().OperationalAddress
	if op == nil {
		c.candidates.setFallback(nil)
		return
	}
	a := addressOf(op)
	c.candidates.setFallback(&a)
	c.rewakeLocked()
	for _, v := range c.expand(a) {
		c.pendingAddLocked(v)
	}
}

// initiateAttemptLocked starts the attempt at t unless one runs.
//
// A first address beside the fallback's attempt means that discovery has
// found others: the fallback is let go. That comes before the new attempt is
// registered, and the order matters: while no other address is attempted,
// deleteAddressLocked keeps the operational address, so the fallback's
// attempt goes on, only no longer as the fallback. Registered first, the new
// attempt would end it. matter.js has the order
// (packages/protocol/src/peer/PeerConnection.ts:479-494 before :417 at
// 2fc8945be); TestConnectionFallbackKeepsRunningUnmarkedBesideFirstDiscovered
// holds it.
func (c *connection) initiateAttemptLocked(t target) {
	key := t.key()
	if c.candidates.attempts.Has(key) {
		return
	}
	ctx, cancel := context.WithCancel(c.ctx)
	c.lastAttemptAt = c.p.set.clock.Now()
	c.addrsAttempted++
	att := &attempt{addr: t.addr, tcp: t.tcp, addrNo: c.addrsAttempted, startedAt: c.lastAttemptAt, ctx: ctx, cancel: cancel}
	if fb := c.candidates.fallback(); fb != nil && fb.AddrPort() != key.ap {
		// A retained fallback is not deleted: its attempt goes on beside
		// this one (retainLocked).
		if !c.retainedLocked(fb.AddrPort()) {
			c.deleteAddressLocked(*fb, "a discovered address starts in place of the fallback", false)
		}
		c.candidates.setFallback(nil)
	}
	c.candidates.attempts.Set(key, att)
	c.goWork(func() {
		defer cancel()
		c.connect(att)
		c.mu.Lock()
		if running, _ := c.candidates.attempts.Get(key); running == att {
			c.candidates.attempts.Delete(key)
			c.maybeAttemptFallbackLocked()
		}
		c.mu.Unlock()
	})
}

// deleteAddressLocked ends the attempts at a and takes it off the queue. An
// address without which the process has nowhere to go (keptAsFallbackLocked)
// becomes the fallback instead.
//
// When the latest attempt ends with it, the wait for the next address does too:
// DelayBeforeNextAddress is a pause behind an attempt that may still succeed, and
// this one is gone. The address keeps the wait for itself, also when its attempt
// had failed and ended the wait before, so that one that comes and goes is sent
// no more often than before (BD-Matter-PeerAttemptFailAdvance).
func (c *connection) deleteAddressLocked(a discovery.Address, why string, force bool) {
	ap := a.AddrPort()
	if c.keptAsFallbackLocked(a, force) {
		c.candidates.setFallback(&a)
		c.rewakeLocked()
		return
	}
	c.unretainLocked(ap)
	var latest *attempt
	for _, v := range variants(ap) {
		att, ok := c.candidates.attempts.Delete(v)
		if !ok {
			continue
		}
		c.p.log.Debug("matter.controller.peer.attempt_aborted", slog.String("address", a.String()), slog.Bool("tcp", v.tcp), slog.String("reason", why))
		att.cancel()
		if att.addrNo == c.addrsAttempted {
			latest = att
		}
	}
	if latest != nil {
		c.candidates.returnAt(ap, latest.startedAt.Add(c.timing.DelayBeforeNextAddress), c.p.set.clock.Now())
		if !c.lastAttemptAt.IsZero() {
			c.lastAttemptAt = time.Time{}
			c.signal()
		}
	}
	if c.candidates.unqueue(ap) {
		c.signal()
	}
}

// keptAsFallbackLocked reports whether a is not to be deleted: it is the
// operational address and nothing else is attempted, so without it the
// process would have nowhere to go. A forced deletion has a better address
// and keeps nothing.
func (c *connection) keptAsFallbackLocked(a discovery.Address, force bool) bool {
	ap := a.AddrPort()
	op := c.p.Descriptor().OperationalAddress
	if force || op == nil || addressOf(op).AddrPort() != ap {
		return false
	}
	return !c.candidates.attemptedBeside(ap)
}
