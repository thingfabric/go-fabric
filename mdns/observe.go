// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package mdns

import (
	"net"
	"net/netip"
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
	// ResponderInterfacesChanged: the addresses of the interfaces the
	// responder sends on changed; announcements follow (matter.js
	// packages/protocol/src/mdns/MdnsServer.ts:40-43, :298-300 at
	// db91886c announces again, with goodbyes for lost addresses).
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
	// db91886c).
	Reach string
	// Instances are the instance names of the services announced.
	Instances []string
	// Names are a query's question names the responder owns.
	Names []string
	// Source is a query's source address.
	Source netip.AddrPort
}

// SetObserver registers fn for every announcement, goodbye and answered
// query of the responder; nil removes it. fn runs on the responder's
// goroutine under its lock: it must not block and must not call the
// responder. The node's reachability recorder is its user
// (notes/reads/2026-12-14-fact-reachability-report.md §1.5, §7.4, §7.5):
// a responder of its own sees the queries a system responder in front of
// it would hide.
func (r *Responder) SetObserver(fn func(ResponderEvent)) {
	if fn == nil {
		r.observer.Store(nil)
		return
	}
	r.observer.Store(&fn)
}

// observeLocked hands the observer e, stamped. Caller holds r.mu.
func (r *Responder) observeLocked(e ResponderEvent) {
	p := r.observer.Load()
	if p == nil {
		return
	}
	e.At = r.clock.Load().Now()
	(*p)(e)
}

// observing reports whether an observer listens.
func (r *Responder) observing() bool { return r.observer.Load() != nil }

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
