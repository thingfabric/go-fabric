// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"log/slog"
	"net/netip"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
)

// retention is one retained address: the address with the host discovery
// named for it, since when it is no longer advertised, why it is kept and
// the timer of its bound.
type retention struct {
	addr   discovery.Address
	since  time.Time
	reason string
	timer  clock.Timer
}

// retentionOn reports whether the process retains addresses
// (Timing.ProvenAddressRetention positive).
func (c *connection) retentionOn() bool { return c.timing.ProvenAddressRetention > 0 }

// withdrawnLocked handles discovery's deletion of a: the address is retained
// when retainLocked keeps it — marked as fallback where a deletion would have
// kept it as one (keptAsFallbackLocked) — and deleted otherwise.
func (c *connection) withdrawnLocked(a discovery.Address) {
	ap := a.AddrPort()
	a.Host = c.candidates.at(ap).host
	c.candidates.note(ap, func(k *candidate) { k.host = "" })
	if c.retentionOn() && advertised(c.p.service.Addresses(), ap) {
		// Advertised again before this deletion was handled: the addition
		// follows, and finds the attempt running (addAddressLocked).
		return
	}
	if c.retainLocked(a, "no longer advertised") {
		if c.keptAsFallbackLocked(a, false) {
			c.candidates.setFallback(&a)
			c.rewakeLocked()
		}
		return
	}
	c.deleteAddressLocked(a, "the address is withdrawn", false)
}

// retainLocked keeps an address discovery stopped advertising as a
// candidate for Timing.ProvenAddressRetention, measured on the set's
// clock from now, and reports whether it does. It keeps an attempted or
// pending address of the proven host (Descriptor.OperationalHost) while no
// discovered address carries the host, and — no host learned — the stored
// operational address while discovery does not carry it. A retained
// address ranks ahead of the other targets (shiftLocked), its attempt in
// flight goes on, and the fallback retirement passes it by
// (fallbackSupersededLocked). Its retention ends when the address is
// advertised again (addAddressLocked), when the proven host is advertised
// again without it — it is then deleted (provenHostReturnedLocked) — when
// the process ends (run), and at the bound, when it is deleted as
// discovery's deletion would have deleted it (expireLocked).
//
// Ahead of matter.js, whose deleteAddress keeps the operational address
// only while no other attempt remains (packages/protocol/src/peer/PeerConnection.ts:427-449 at
// 2fc8945be), and of BD-Matter-ProvenOperationalHost, which ranks the
// proven host first only while discovery carries it: another responder's
// cache-flush SRV for the node's instance removes the node's own records
// for as long as it answers (issue 507: a border router answering a Thread
// node's instance with its own host, the SRV set flipping thousands of
// times a day), and with them the addresses the node answers at. The
// node's last addresses — all of them: in issue 507's log the stored
// address was stale and the node answered at another address of its host —
// stay candidates until the bound.
func (c *connection) retainLocked(a discovery.Address, reason string) bool {
	// The process ended: nothing is retained for it any more (run's
	// cleanup ran, or runs, before the attempts' goroutines return).
	if c.ctx.Err() != nil || !c.retentionOn() || !c.candidates.inUse(a.AddrPort()) {
		return false
	}
	ap := a.AddrPort()
	if c.retainedLocked(ap) {
		return true
	}
	discovered := c.p.service.Addresses()
	if advertised(discovered, ap) {
		return false // advertised again already: the next addition follows
	}
	switch host := c.p.operationalHost(); {
	case host != "":
		if a.Host != host || provenHost(host, discovered) != "" {
			return false
		}
	case c.candidates.at(ap).spent:
		return false
	default:
		op := c.p.Descriptor().OperationalAddress
		if op == nil || addressOf(op).AddrPort() != ap {
			return false
		}
	}
	r := &retention{addr: a, since: c.p.set.clock.Now(), reason: reason}
	r.timer = c.p.set.clock.AfterFunc(c.timing.ProvenAddressRetention, func() { c.expire(ap, r) })
	c.candidates.note(ap, func(k *candidate) { k.retention = r })
	c.signal() // the order, and the anchor's start beside it, may change
	c.p.log.Info("matter.controller.peer.address_retained", slog.String("address", a.String()), slog.String("host", a.Host), slog.String("reason", reason))
	return true
}

// retainedLocked reports whether the address at ap is retained.
func (c *connection) retainedLocked(ap netip.AddrPort) bool {
	return c.candidates.at(ap).retention != nil
}

// unretainLocked ends the retention of the address at ap, if any, without
// deleting it.
func (c *connection) unretainLocked(ap netip.AddrPort) {
	r := c.candidates.at(ap).retention
	if r == nil {
		return
	}
	r.timer.Stop()
	c.candidates.note(ap, func(k *candidate) { k.retention = nil })
	c.rewakeLocked()
}

// provenHostReturnedLocked: the proven host is advertised again — a
// carries it and discovery carries it now — so its fresh set replaces its
// retained addresses: one the host still carries stays as it is, one it
// no longer carries is deleted as discovery's deletion would have deleted
// it.
func (c *connection) provenHostReturnedLocked(a discovery.Address) {
	host := c.p.operationalHost()
	if host == "" || a.Host != host {
		return
	}
	discovered := c.p.service.Addresses()
	if provenHost(host, discovered) == "" {
		return // gone again already: the next deletion follows
	}
	fresh := map[netip.AddrPort]bool{a.AddrPort(): true}
	for _, d := range discovered {
		if d.Host == host {
			fresh[d.AddrPort()] = true
		}
	}
	for _, ap := range c.candidates.retained() {
		r := c.candidates.at(ap).retention
		if r.addr.Host != host || fresh[ap] {
			continue
		}
		c.unretainLocked(ap)
		c.deleteAddressLocked(r.addr, "the proven host is advertised without the address", false)
	}
}

// anchorLocked queues and retains the stored operational address of a peer
// without a proven host while discovery advertises other addresses and not
// it (retainLocked), and reports whether it did. With nothing discovered
// the operational address is the fallback instead
// (maybeAttemptFallbackLocked); once its retention expired it is not
// anchored again until discovery advertises it (spent).
func (c *connection) anchorLocked() bool {
	if c.ctx.Err() != nil || !c.retentionOn() || c.p.operationalHost() != "" {
		return false
	}
	op := c.p.Descriptor().OperationalAddress
	if op == nil {
		return false
	}
	a := addressOf(op)
	ap := a.AddrPort()
	if c.candidates.at(ap).spent {
		return false
	}
	if c.retainedLocked(ap) {
		return true
	}
	discovered := c.p.service.Addresses()
	if len(discovered) == 0 || advertised(discovered, ap) {
		return false
	}
	if !c.candidates.inUse(a.AddrPort()) {
		for _, v := range c.expand(a) {
			c.pendingAddLocked(v)
		}
	}
	return c.retainLocked(a, "operational address not advertised")
}

// anchorBesideLocked reports whether the next pending address starts
// without the stagger: no proven host, the anchored operational address
// is in flight, another address is pending that may start (heldLocked), and no
// address has started beside the anchor this way yet. The anchor is a guess from the last
// session, as matter.js treats its fallback — it resets the stagger when
// it retires the fallback (lastAttemptAt = undefined,
// packages/protocol/src/peer/PeerConnection.ts:308-311 at 2fc8945be) — so a genuinely new address the
// discovery offers does not wait DelayBeforeNextAddress behind it; the
// addresses after it do. With a proven host the stagger stays: the other
// targets are foreign ones.
func (c *connection) anchorBesideLocked(discovered []discovery.Address) bool {
	if c.candidates.granted(exemptAnchor) || c.p.operationalHost() != "" {
		return false
	}
	op := c.p.Descriptor().OperationalAddress
	if op == nil {
		return false
	}
	ap := addressOf(op).AddrPort()
	if !c.retainedLocked(ap) || !c.candidates.attempted(ap) {
		return false
	}
	for a := range c.candidates.queue.Values() {
		if a.AddrPort() != ap && !c.heldLocked(a, discovered) {
			return true
		}
	}
	return false
}

// advertised reports whether discovered carries ap.
func advertised(discovered []discovery.Address, ap netip.AddrPort) bool {
	for _, d := range discovered {
		if d.AddrPort() == ap {
			return true
		}
	}
	return false
}

// expire ends the retention r of the address at ap at its bound: the
// address is deleted as discovery's deletion would have deleted it
// (deleteAddressLocked), and the fallback looked at again.
func (c *connection) expire(ap netip.AddrPort, r *retention) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.candidates.at(ap).retention != r {
		return
	}
	c.unretainLocked(ap)
	c.candidates.note(ap, func(k *candidate) { k.spent = true })
	c.p.log.Info("matter.controller.peer.address_retention_expired",
		slog.String("address", r.addr.String()), slog.String("host", r.addr.Host),
		slog.String("reason", r.reason), slog.Duration("after", c.p.set.clock.Now().Sub(r.since)))
	c.deleteAddressLocked(r.addr, "the retention of the address ran out", false)
	c.maybeAttemptFallbackLocked()
}
