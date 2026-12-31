// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"log/slog"
	"net/netip"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/internal/netiface"
)

// HintAddresses hands the running connection process addresses learned
// outside DNS-SD — a commissioner reads them from the device over the
// commissioning session while the node's operational record has not
// appeared yet — and returns how many it queued. Each is attempted as a
// discovered address is, beside whatever discovery delivers, and its
// attempt goes on retrying as a discovered address's does until the
// process ends or deletes it (connect). An address is queued once per
// connection process: one hinted before — whether its attempt still runs
// or was deleted since — is passed over, and so is an address attempted
// or queued already, an invalid address, port 0, an IPv6 link-local
// address without a zone or of an interface the set is not held to
// ([Peer.Dialable]), and an address that is no unicast destination
// ([netiface.Unicast]: unspecified, multicast, the IPv4 limited broadcast
// and the IPv4 blocks 0.0.0.0/8 and 240.0.0.0/4).
// Without a running process (none started, or it ended) nothing is queued.
// CASE authenticates the node, so an address needs no trust of its own: at
// a wrong one the attempt finds nobody. It does send there, though, so a
// process takes at most [MaxHintedAddresses] hinted addresses, over all
// calls; the ones past it are passed over, which the process logs once.
//
// A hinted address ranks after the discovered ones (shiftLocked), and
// while only hinted attempts are in flight the first discovered address
// starts without the stagger, once per process (hintBesideLocked):
// discovery, when it answers, takes over as it would without the hint.
// An address discovery advertises too is a discovered one from then on
// (addAddressLocked).
//
// This module's: neither matter.js nor connectedhomeip feeds an address
// into the operational connection other than through discovery (and, in
// connectedhomeip, the commissioning session's own IP address).
func (p *Peer) HintAddresses(addrs ...netip.AddrPort) int {
	p.mu.Lock()
	c := p.connecting
	p.mu.Unlock()
	if c == nil {
		return 0
	}
	usable := make([]discovery.Address, 0, len(addrs))
	for _, ap := range addrs {
		ip := ap.Addr().Unmap()
		if !netiface.Unicast(ip) || ap.Port() == 0 || (ip.Is6() && ip.IsLinkLocalUnicast() && ip.Zone() == "") || !p.Dialable(ip) {
			continue
		}
		usable = append(usable, discovery.Address{IP: netiface.Named(ip), Port: ap.Port()})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil || c.session != nil {
		return 0
	}
	n, over := 0, 0
	for _, a := range usable {
		if c.candidates.at(a.AddrPort()).hint != hintNone || c.candidates.inUse(a.AddrPort()) {
			continue
		}
		if c.candidates.hinted() >= MaxHintedAddresses {
			over++
			continue
		}
		c.candidates.note(a.AddrPort(), func(k *candidate) { k.hint = hintActive })
		for _, v := range c.expand(a) {
			c.pendingAddLocked(v)
		}
		n++
		p.log.Info("matter.controller.peer.address_hinted", slog.String("address", a.String()))
	}
	if over > 0 && !c.hintLimitLogged {
		c.hintLimitLogged = true
		p.log.Warn("matter.controller.peer.address_hint_limit", slog.Int("max", MaxHintedAddresses), slog.Int("dropped", over))
	}
	return n
}

// MaxHintedAddresses bounds the hinted addresses of one connection process
// ([Peer.HintAddresses]). The addresses are a device's own statement that
// nothing verifies, and every one becomes a CASE target:
// without a bound a commissionee steers one Sigma1 per address it names at
// hosts of its choosing, and grows the candidate list for as long as the
// connection runs.
//
// 96 is what one GeneralDiagnostics NetworkInterfaces attribute — the one
// source of hints this module has, the commissioner's reconnect probe —
// can hold: at most 8 interfaces, each with at most 8 IPv6 and 4 IPv4
// addresses (matter.js packages/model/src/standard/elements/
// general-diagnostics.element.ts:27, :195 and :191 at 2fc8945be, the
// constraints "max 8", "max 8" and "max 4"; this module's copy is the
// generated cluster/spec/generaldiagnostics definition, and the
// commissioner's TestReconnectProbeBoundsReportedAddresses holds the
// product against it). A device that reports other addresses on a later
// probe does not get a second allowance: the bound is per process.
const MaxHintedAddresses = 96

// hintState is what the process knows of a hinted address.
type hintState uint8

const (
	// hintNone: not hinted.
	hintNone hintState = iota
	// hintActive: hinted, and not advertised by discovery.
	hintActive
	// hintDiscovered: hinted, then advertised: a discovered address now;
	// kept so a later hint passes it over.
	hintDiscovered
)

// hintedLocked reports whether a is a hinted address discovery has not
// advertised (HintAddresses).
func (c *connection) hintedLocked(a discovery.Address) bool {
	return c.candidates.at(a.AddrPort()).hint == hintActive
}

// hintBesideLocked reports whether the next pending address starts
// without the stagger: the exemption is unused in this process, every
// attempt in flight is at a hinted address and a discovered address is
// pending that may start (heldLocked). A hint is a guess the device made before it had announced
// itself; the address discovery delivers is the one matter.js would
// attempt, and it does not wait DelayBeforeNextAddress behind the guess.
// One discovered address starts this way, as one starts beside the anchor
// (anchorBesideLocked); the addresses after it keep the stagger.
func (c *connection) hintBesideLocked(discovered []discovery.Address) bool {
	if c.candidates.granted(exemptHint) || c.candidates.attempts.Len() == 0 {
		return false
	}
	for att := range c.candidates.attempts.Values() {
		if !c.hintedLocked(att.addr) {
			return false
		}
	}
	for a := range c.candidates.queue.Values() {
		if !c.hintedLocked(a) && !c.heldLocked(a, discovered) {
			return true
		}
	}
	return false
}
