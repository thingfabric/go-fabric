// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"net"
	"net/netip"
	"slices"
	"strings"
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
	// Reach is how far a send reached on the interface.
	Reach Reach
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
	Change InterfaceChange
}

// InterfaceChange is the direction of a [ResponderInterfacesChanged] event.
type InterfaceChange string

// The directions.
const (
	ChangeGained InterfaceChange = "gained"
	ChangeLost   InterfaceChange = "lost"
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
// removes it; several observers run in registration order. The events come
// one at a time, in the order the responder produced them, on the goroutine
// that did the work or on the one that is telling already, and after the
// responder released its lock, so fn may call the responder; a panic in it is logged and
// contained, and the observers after it still run. A nil fn registers
// nothing; calling stop more than once is safe. The node's reachability
// recorder is one user (notes/reads/2026-12-14-fact-reachability-report.md
// §1.5, §7.4, §7.5): a responder of its own sees the queries a system
// responder in front of it would hide.
func (r *Responder) OnObserve(fn func(ResponderEvent)) (stop func()) {
	return r.observers.Add(fn)
}

// maxObservedPending bounds the events that wait for the observers, also
// while one of them takes its time; the oldest beyond it are dropped.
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
	if len(r.observed) == 0 {
		r.telling.Add(r.tellObserved)
	}
	r.observed = append(r.observed, e)
}

// unlock releases r.mu and then has the observers told what waits for
// them, in order: no observer runs under the lock.
func (r *Responder) unlock() {
	r.mu.Unlock()
	r.telling.Deliver(false)
}

// tellObserved tells the observers every event that waits.
func (r *Responder) tellObserved() {
	r.mu.Lock()
	pending := r.observed
	r.observed = nil
	r.mu.Unlock()
	for i := range pending {
		r.observers.Emit(r.logger(), "mdns.observer.panic", "responder_event", pending[i])
	}
}

// observing reports whether an observer listens.
func (r *Responder) observing() bool { return r.observers.Len() > 0 }

// observePublishLocked reports one publication on l: its goodbyes and
// its announcement, with the send's reach. Caller holds r.mu.
func (r *Responder) observePublishLocked(l link, services map[string]bool, all, goodbye, announced bool, rc Reach) {
	var instances []string
	for key, e := range r.services.All() {
		if all || services[key] {
			instances = append(instances, e.svc.InstanceName)
		}
	}
	if goodbye {
		r.observeLocked(ResponderEvent{Kind: ResponderGoodbye, Interface: l.name, Reach: rc})
	}
	if announced {
		r.observeLocked(ResponderEvent{Kind: ResponderAnnounced, Interface: l.name, Reach: rc, Instances: instances})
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
