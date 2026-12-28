// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"net"
	"net/netip"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/internal/netiface"
	"thingfabric.dev/go-fabric/internal/ordered"
)

// What an address is. A connection process, the peer's proven host and its
// Busy hold compare addresses by IP, zone and port, and nothing leaves one
// of the three out: a link-local address on two interfaces is two
// addresses, and may be two nodes. matter.js identifies an address the same
// way, by its text with the zone
// (packages/general/src/net/ServerAddress.ts:98-103, :131-134 at
// 2fc8945be). The zone names an interface, and the two sources of an
// address have to name it alike: discovery takes the name of the interface
// a record arrived on (in matter.js
// packages/general/src/net/dns-sd/IpService.ts:392-404, the name from
// packages/nodejs/src/net/NodeJsNetwork.ts:144-147), a session's address
// comes from the socket. Go's socket falls back to the interface's index
// where it knows no name; located and netiface.Named bring an address to the
// name where it enters the peer — a descriptor, a session's route, a hint —
// so that comparing two addresses asks the system for nothing.

// Which addresses may be dialled. A set held to interfaces ([Context].Interfaces)
// dials no link-local address of another one, whatever names it: the
// discovered addresses are taken through discovered, a change of them, the
// stored or proven address and a hint through Dialable. A session the node
// opened to us stays at the address it came from.

// Dialable reports whether the set dials ip: not an IPv6 link-local address of
// an interface it is not held to ([Context].Interfaces).
func (s *Set) Dialable(ip netip.Addr) bool { return netiface.Dialable(s.ctx.Interfaces, ip) }

// Dialable is [Set.Dialable] of the peer's set.
func (p *Peer) Dialable(ip netip.Addr) bool { return p.set.Dialable(ip) }

// discovered are the service's addresses the set may dial, most desirable
// first.
func (p *Peer) discovered() []discovery.Address {
	addrs := p.service.Addresses()
	if len(p.set.ctx.Interfaces) == 0 {
		return addrs
	}
	return slices.DeleteFunc(addrs, func(a discovery.Address) bool { return !p.Dialable(a.IP) })
}

// operationalAddress is the descriptor's address, nil when there is none the
// set may dial.
func (p *Peer) operationalAddress() *net.UDPAddr {
	op := p.Descriptor().OperationalAddress
	if op == nil || !p.Dialable(addressOf(op).IP) {
		return nil
	}
	return op
}

// addressOf is a located address as a discovered one.
func addressOf(u *net.UDPAddr) discovery.Address {
	ip, _ := netip.AddrFromSlice(u.IP)
	return discovery.Address{IP: ip.Unmap().WithZone(u.Zone), Port: uint16(u.Port)} //nolint:gosec // a UDP port
}

// located is a copy of u whose zone is the interface's name
// ([netiface.ZoneName]), nil for nil. It may ask the system: no lock is held.
func located(u *net.UDPAddr) *net.UDPAddr {
	if u == nil {
		return nil
	}
	l := cloneUDPAddr(u)
	l.Zone = netiface.ZoneName(u.Zone)
	return l
}

// attemptKey is one variant of an address: an attempt is made at an IP
// address and port over one transport.
type attemptKey struct {
	ap  netip.AddrPort
	tcp bool
}

// target is one variant of an address to attempt: over UDP, or over TCP.
type target struct {
	addr discovery.Address
	tcp  bool
}

func (t target) key() attemptKey { return attemptKey{t.addr.AddrPort(), t.tcp} }

func (t target) String() string {
	if t.tcp {
		return "tcp://" + t.addr.String()
	}
	return t.addr.String()
}

// candidates are the addresses a connection process knows something of,
// each under its identity (addressOf). The process's lock guards them. The
// table keeps and orders; when an address is attempted, kept or let go is
// the process's decision, and nothing here calls out.
type candidates struct {
	known ordered.Map[netip.AddrPort, *candidate]
	// queue are the addresses to attempt, a variant each, in the order they
	// were queued.
	queue ordered.Map[attemptKey, discovery.Address]
	// attempts are the attempts in flight, in the order they started.
	attempts ordered.Map[attemptKey, *attempt]
}

// candidate is what the process knows of one address.
type candidate struct {
	// host is the SRV target of a discovered address, "" once discovery
	// withdrew it: the deletion the service reports carries none
	// (discovery.AddressChanges).
	host string
	// hint is what the process knows of a hinted address (HintAddresses).
	// It stays for the process: an address is hinted once.
	hint hintState
	// spent: the operational address, whose retention ran out. It is not
	// anchored again until discovery advertises it (anchorLocked).
	spent bool
	// retention is set while the process keeps the address although
	// discovery stopped advertising it (retainLocked).
	retention *retention
	// notBefore is the earliest start of an address whose deletion let the next
	// one start (deleteAddressLocked), or that was the superseded fallback: when
	// the wait it had begun would have ended. Zero for any other.
	notBefore time.Time
	// fallback is the address, with its host, while it is the one the process
	// tries for want of a discovered one: at most one is.
	fallback *discovery.Address
	// besideAnchor and besideHint: the address started by that exemption from
	// the stagger. One address may have both, one after the other, and a
	// process grants each once.
	besideAnchor, besideHint bool
}

// started reports whether the address started by the exemption e.
func (k *candidate) started(e exemption) bool {
	switch e {
	case exemptAnchor:
		return k.besideAnchor
	case exemptHint:
		return k.besideHint
	case exemptNone:
	}
	return false
}

// exemption is a reason why a discovered address starts without waiting
// DelayBeforeNextAddress.
type exemption uint8

const (
	exemptNone exemption = iota
	// exemptAnchor: beside the anchored operational address
	// (anchorBesideLocked).
	exemptAnchor
	// exemptHint: beside hinted addresses alone (hintBesideLocked).
	exemptHint
)

// fallback is the address marked as the fallback, nil for none.
func (t *candidates) fallback() *discovery.Address {
	for k := range t.known.Values() {
		if k.fallback != nil {
			return k.fallback
		}
	}
	return nil
}

// isFallback reports whether the address ap is the fallback.
func (t *candidates) isFallback(ap netip.AddrPort) bool { return t.at(ap).fallback != nil }

// setFallback marks a as the fallback in place of the one there is; nil marks
// none.
func (t *candidates) setFallback(a *discovery.Address) {
	if old := t.fallback(); old != nil {
		t.note(old.AddrPort(), func(k *candidate) { k.fallback = nil })
	}
	if a != nil {
		t.note(a.AddrPort(), func(k *candidate) { k.fallback = a })
	}
}

// grant records that the address ap starts by the exemption e.
func (t *candidates) grant(ap netip.AddrPort, e exemption) {
	t.note(ap, func(k *candidate) {
		switch e {
		case exemptAnchor:
			k.besideAnchor = true
		case exemptHint:
			k.besideHint = true
		case exemptNone:
		}
	})
}

// granted reports whether an address has started by the exemption e.
func (t *candidates) granted(e exemption) bool {
	for k := range t.known.Values() {
		if k.started(e) {
			return true
		}
	}
	return false
}

// at is what is known of the address ap, the zero value for nothing.
func (t *candidates) at(ap netip.AddrPort) candidate {
	if k, ok := t.known.Get(ap); ok {
		return *k
	}
	return candidate{}
}

// variants are the two ways to attempt the address ap.
func variants(ap netip.AddrPort) [2]attemptKey {
	return [2]attemptKey{{ap: ap}, {ap: ap, tcp: true}}
}

// inUse reports whether a variant of the address ap is queued or attempted.
func (t *candidates) inUse(ap netip.AddrPort) bool {
	for _, v := range variants(ap) {
		if t.queue.Has(v) || t.attempts.Has(v) {
			return true
		}
	}
	return false
}

// attempted reports whether a variant of the address ap is attempted.
func (t *candidates) attempted(ap netip.AddrPort) bool {
	for _, v := range variants(ap) {
		if t.attempts.Has(v) {
			return true
		}
	}
	return false
}

// attemptedBeside reports whether another address than ap is attempted.
func (t *candidates) attemptedBeside(ap netip.AddrPort) bool {
	for v := range t.attempts.Keys() {
		if v.ap != ap {
			return true
		}
	}
	return false
}

// returnAt records that the address ap does not start again before at, and
// forgets the times that are over, so that addresses that come and go leave
// nothing behind.
func (t *candidates) returnAt(ap netip.AddrPort, at, now time.Time) {
	var over []netip.AddrPort
	for known, k := range t.known.All() {
		if !k.notBefore.IsZero() && !k.notBefore.After(now) {
			over = append(over, known)
		}
	}
	for _, o := range over {
		t.note(o, func(k *candidate) { k.notBefore = time.Time{} })
	}
	t.note(ap, func(k *candidate) { k.notBefore = at })
}

// unqueue takes the variants of the address ap off the queue and reports
// whether there was one.
func (t *candidates) unqueue(ap netip.AddrPort) bool {
	found := false
	for _, v := range variants(ap) {
		_, ok := t.queue.Delete(v)
		found = found || ok
	}
	return found
}

// next takes the best target off the queue that is not held, of equals the one
// queued first; ok is false when there is none. compare is negative when its
// first target goes first.
func (t *candidates) next(held func(target) bool, compare func(a, b target) int) (best target, ok bool) {
	for v, a := range t.queue.All() {
		if x := (target{addr: a, tcp: v.tcp}); !held(x) && (!ok || compare(x, best) < 0) {
			best, ok = x, true
		}
	}
	if ok {
		t.queue.Delete(best.key())
	}
	return best, ok
}

// hinted counts the addresses that were hinted.
func (t *candidates) hinted() int {
	n := 0
	for k := range t.known.Values() {
		if k.hint != hintNone {
			n++
		}
	}
	return n
}

// retained are the retained addresses, in the order the process learned of
// them.
func (t *candidates) retained() []netip.AddrPort {
	var out []netip.AddrPort
	for ap, k := range t.known.All() {
		if k.retention != nil {
			out = append(out, ap)
		}
	}
	return out
}

// note changes what is known of the address ap. An address of which nothing
// is left to know leaves the table.
func (t *candidates) note(ap netip.AddrPort, change func(*candidate)) {
	k, ok := t.known.Get(ap)
	if !ok {
		k = &candidate{}
		t.known.Set(ap, k)
	}
	change(k)
	if *k == (candidate{}) {
		t.known.Delete(ap)
	}
}
