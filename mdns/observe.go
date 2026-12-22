// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

// ResponderEventKind names what a [ResponderEvent] reports.
type ResponderEventKind string

// The responder's events.
const (
	// ResponderAnnounced: an announcement of Instances left on Interface
	// with Reach.
	ResponderAnnounced ResponderEventKind = "announce"
	// ResponderGoodbye: goodbyes left on Interface with Reach (Instances
	// the services whose records were withdrawn there, when known).
	ResponderGoodbye ResponderEventKind = "goodbye"
	// ResponderQuery: a query naming one of the responder's records was
	// answered on Interface; Names are its questions that name a record
	// of the responder, Source where it came from.
	ResponderQuery ResponderEventKind = "query"
	// ResponderInterfacesChanged: the addresses of an interface the
	// responder sends on changed (Interface, Change); announcements
	// follow (matter.js
	// packages/protocol/src/mdns/MdnsServer.ts:44-47, :305-307 at
	// effbe2151 announces again, with goodbyes for lost addresses).
	ResponderInterfacesChanged ResponderEventKind = "interfaces-changed"
)

// ResponderEvent is one thing the [Responder] did on the wire, at the
// level a diagnostic report records: no record data.
type ResponderEvent struct {
	At        time.Time
	Kind      ResponderEventKind
	Interface string
	// Reach is a send's reach on the interface: "all" (every address
	// family took it), "some" (some did), "failed" (every family refused
	// it, or it did not encode) or "none" (the interface has no family the
	// responder uses) — matter.js's per-interface send result
	// (packages/general/src/net/dns-sd/MdnsSocket.ts:122-137, :372-441 at
	// effbe2151).
	Reach string
	// Instances are the instance names of the services announced.
	Instances []string
	// Names are a query's question names the responder owns.
	Names []string
	// Source is a query's source address.
	Source netip.AddrPort
	// Change is an interface change's direction on Interface:
	// [ChangeGained] when the interface holds an address its last
	// publication did not carry (an announcement follows there),
	// [ChangeLost] when it only lost addresses (goodbyes follow for them,
	// with an announcement of the current records while the interface
	// still has an address).
	// A host-name move is one ChangeGained without an Interface: every
	// interface is announced again.
	Change string
}

// The directions of a [ResponderInterfacesChanged] event.
const (
	ChangeGained = "gained"
	ChangeLost   = "lost"
)

// observeChangeLocked tells the observers ifIndex's change against the
// addresses its last publication carried. Caller holds r.mu.
func (r *Responder) observeChangeLocked(ifIndex int) {
	if !r.observing() {
		return
	}
	l := r.wire.link(ifIndex)
	var before []string
	if st := r.linkStates[ifIndex]; st != nil {
		before = st.published
	}
	change := ChangeLost
	for _, a := range ipStrings(l.addrs) {
		if !slices.Contains(before, a) {
			change = ChangeGained
			break
		}
	}
	r.observeLocked(ResponderEvent{Kind: ResponderInterfacesChanged, Interface: l.name, Change: change})
}

// ipStrings is ips as strings.
func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

// OnObserve registers fn for every announcement, goodbye, answered query
// and interface change of the responder and returns the function that
// removes it; several observers run in registration order. fn runs on
// the goroutine that did the work, after the responder released its
// lock, so it may call the responder; a panic in it is logged and
// contained, and the observers after it still run. A nil fn registers
// nothing; calling stop more than once is safe. The node's reachability
// recorder is one user (notes/reads/2026-12-14-fact-reachability-report.md
// §1.5, §7.4, §7.5): a responder of its own sees the queries a system
// responder in front of it would hide.
func (r *Responder) OnObserve(fn func(ResponderEvent)) (stop func()) {
	if fn == nil {
		return func() {}
	}
	remove := r.observers.Add(fn)
	r.observerCount.Add(1)
	var once sync.Once
	return func() {
		once.Do(func() {
			remove()
			r.observerCount.Add(-1)
		})
	}
}

// maxObservedPending bounds the events one critical section collects
// for the observers; the oldest beyond it are dropped.
const maxObservedPending = 256

// observeLocked stamps e and keeps it for the observers, who get it once
// the lock is released ([Responder.unlock]). Caller holds r.mu.
func (r *Responder) observeLocked(e ResponderEvent) {
	if !r.observing() {
		return
	}
	e.At = r.clock.Load().Now()
	if len(r.observed) >= maxObservedPending {
		r.observed = slices.Delete(r.observed, 0, 1)
	}
	r.observed = append(r.observed, e)
}

// unlock releases r.mu and then hands the observers the events the
// critical section collected, in order: no observer runs under the lock.
func (r *Responder) unlock() {
	pending := r.observed
	r.observed = nil
	r.mu.Unlock()
	for i := range pending {
		r.observers.Emit(r.logger(), "mdns.observer.panic", "responder_event", pending[i])
	}
}

// observing reports whether an observer listens.
func (r *Responder) observing() bool { return r.observerCount.Load() > 0 }

// String names the reach as a [ResponderEvent] carries it.
func (a reach) String() string {
	switch a {
	case reachAll:
		return "all"
	case reachSome:
		return "some"
	case reachFailed:
		return "failed"
	default:
		return "none"
	}
}

// observePublishLocked reports one publication on l: its goodbyes and
// its announcement, with the send's reach. Caller holds r.mu.
func (r *Responder) observePublishLocked(l link, services map[string]bool, all, goodbye, announced bool, rc reach) {
	var instances []string
	for _, key := range r.order {
		if e := r.services[key]; e != nil && (all || services[key]) {
			instances = append(instances, e.svc.InstanceName)
		}
	}
	if goodbye {
		r.observeLocked(ResponderEvent{Kind: ResponderGoodbye, Interface: l.name, Reach: rc.String()})
	}
	if announced {
		r.observeLocked(ResponderEvent{Kind: ResponderAnnounced, Interface: l.name, Reach: rc.String(), Instances: instances})
	}
}

// observeQueryLocked reports an answered query: its owned question names
// and its source. Caller holds r.mu.
func (r *Responder) observeQueryLocked(query *dns.Msg, ifIndex int, src *net.UDPAddr, owned map[string]bool) {
	var names []string
	for _, q := range query.Question {
		if owned[strings.ToLower(q.Name)] {
			names = append(names, q.Name)
		}
	}
	e := ResponderEvent{Kind: ResponderQuery, Interface: r.linkLocked(ifIndex).name, Names: names}
	if src != nil {
		if a, ok := netip.AddrFromSlice(src.IP); ok {
			e.Source = netip.AddrPortFrom(a.Unmap(), uint16(src.Port)) //nolint:gosec // G115: a UDP port
		}
	}
	r.observeLocked(e)
}
