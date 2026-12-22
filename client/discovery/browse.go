// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/mdns"
)

// Instance is one instance of a DNS-SD service type that [Names.Browse]
// found: its name, the addresses its SRV targets resolve to and its TXT
// parameters.
type Instance struct {
	// Name is the instance label, QName without the service type
	// ("kitchen-proxy").
	Name string
	// QName is the instance's service name without the trailing dot
	// ("kitchen-proxy._esphomelib._tcp.local").
	QName string
	// Addresses are the instance's addresses, most desirable first
	// ([CompareDesirability]); each carries its SRV port.
	Addresses []Address
	// Parameters are the instance's TXT entries.
	Parameters Parameters
}

// errServiceType is a Browse without a service type.
var errServiceType = errors.New("discovery: browse: empty service type")

// Browse finds the instances of one DNS-SD service type — any type, not
// only Matter's, e.g. "_esphomelib._tcp.local" — until ctx ends, and
// returns those advertised and resolved to an address by then, ordered by
// QName. It queries the type's PTR on the solicitor's retry schedule, asks
// for the SRV and TXT an instance lacks and the A and AAAA of every SRV
// target, as [Scanner] does for commissionable nodes. While it runs the
// cache admits the type's records, and the instances already cached from
// an earlier browse count at once. It returns [ErrClosed] when the cache
// closes.
//
// matter.js browses no foreign service type: its DnssdNames
// (packages/general/src/net/dns-sd/DnssdNames.ts at effbe2151) is generic,
// and MdnsService narrows it to Matter's types
// (packages/protocol/src/mdns/MdnsService.ts:27, :107-111). Browse widens
// the same cache for one type by an ingress filter, as the commissionable
// scanner does (CommissionableMdnsScanner.ts:100-105).
func (n *Names) Browse(ctx context.Context, serviceType string) ([]Instance, error) {
	st := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(serviceType)), ".")
	if st == "" {
		return nil, errServiceType
	}
	b := &browse{n: n, st: st, instances: newOmap[string, *browsed](), hosts: map[string]bool{}}
	if !n.turn(b.start) {
		return nil, ErrClosed
	}
	select {
	case <-ctx.Done():
	case <-n.done:
		return nil, ErrClosed
	}
	var out []Instance
	if !n.turn(func() {
		out = b.collect()
		b.stop()
	}) {
		return nil, ErrClosed
	}
	return out, nil
}

// browse is one running [Names.Browse]; its functions run in a turn.
type browse struct {
	n         *Names
	st        string
	filter    *ingressFilter
	ptr       *Name
	ptrObs    *nameObserver
	instances *omap[string, *browsed]
	hosts     map[string]bool
	cancel    func()
}

// browsed is one instance a browse follows.
type browsed struct {
	svc *Service
	obs *nameObserver
}

func (b *browse) matches(r *Record) bool {
	l := strings.ToLower(strings.TrimSuffix(r.Name, "."))
	return l == b.st || strings.HasSuffix(l, "."+b.st)
}

func (b *browse) start() {
	b.filter = b.n.addFilter(b.matches)
	b.ptr = b.n.get(b.st)
	b.ptrObs = &nameObserver{fn: func(Changes) { b.follow() }}
	b.ptr.on(b.ptrObs)
	b.follow()
	b.cancel, _ = b.n.solicitor.discover(&solicitation{name: b.ptr, types: []mdns.DNSType{mdns.DNSTypePTR}}, fabricclock.RetrySchedule{})
}

// follow opens a view of every instance the type's PTR records name and
// closes the view of every instance they no longer name — its PTR expired,
// was withdrawn or evicted from the cache — with the SRV targets only it
// asked for, so what a browse holds stays within what the cache holds
// ([maxCachedRecords]) however many instances a sender names over the
// browse (review II, R2-P6-bound-2151).
func (b *browse) follow() {
	named := make(map[string]bool)
	for _, r := range b.ptr.records.values() {
		if r.Type != mdns.DNSTypePTR || !b.matches(&Record{Name: r.PTR}) {
			continue
		}
		qname := strings.TrimSuffix(r.PTR, ".")
		named[strings.ToLower(qname)] = true
		b.track(qname)
	}
	dropped := false
	for _, key := range b.instances.snapshotKeys() {
		if named[key] {
			continue
		}
		in, _ := b.instances.get(key)
		b.instances.del(key)
		in.svc.name.off(in.obs)
		in.svc.close()
		dropped = true
	}
	if dropped {
		b.pruneHosts()
	}
}

// pruneHosts forgets the SRV targets no tracked instance names any more;
// one named again is asked for again.
func (b *browse) pruneHosts() {
	targets := make(map[string]bool, len(b.hosts))
	for _, in := range b.instances.values() {
		for _, r := range in.svc.name.records.values() {
			if r.Type == mdns.DNSTypeSRV {
				targets[strings.ToLower(strings.TrimSuffix(r.SRV.Target, "."))] = true
			}
		}
	}
	for host := range b.hosts {
		if !targets[host] {
			delete(b.hosts, host)
		}
	}
}

// track follows one instance: its SRV and TXT asked for when missing, the
// address of each SRV target once.
func (b *browse) track(qname string) {
	key := strings.ToLower(qname)
	if b.instances.has(key) {
		return
	}
	in := &browsed{svc: newService(b.n, qname, false)}
	nm := in.svc.name
	in.obs = &nameObserver{fn: func(c Changes) { b.resolveHosts(c.Name) }}
	nm.on(in.obs)
	b.instances.set(key, in)
	hasSRV, hasTXT := false, false
	for _, r := range nm.records.values() {
		hasSRV = hasSRV || r.Type == mdns.DNSTypeSRV
		hasTXT = hasTXT || r.Type == mdns.DNSTypeTXT
	}
	var types []mdns.DNSType
	if !hasSRV {
		types = append(types, mdns.DNSTypeSRV)
	}
	if !hasTXT {
		types = append(types, mdns.DNSTypeTXT)
	}
	if len(types) > 0 {
		b.n.solicitor.solicit(&solicitation{name: nm, types: types})
	}
	b.resolveHosts(nm)
}

// resolveHosts asks once for the addresses of an SRV target that has none.
// The targets asked for are pruned to those of the tracked instances when
// they reach twice the cache's bound, so SRV records that come and go
// under instances that stay do not grow them either.
func (b *browse) resolveHosts(nm *Name) {
	if len(b.hosts) >= 2*maxCachedRecords {
		b.pruneHosts()
	}
	for _, r := range nm.records.values() {
		if r.Type != mdns.DNSTypeSRV {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(r.SRV.Target, "."))
		if b.hosts[host] {
			continue
		}
		b.hosts[host] = true
		h := b.n.get(r.SRV.Target)
		resolved := false
		for _, hr := range h.records.values() {
			resolved = resolved || hr.Type == mdns.DNSTypeA || hr.Type == mdns.DNSTypeAAAA
		}
		if !resolved {
			b.n.solicitor.solicit(&solicitation{name: h, types: []mdns.DNSType{mdns.DNSTypeA, mdns.DNSTypeAAAA}})
		}
	}
}

// collect is the advertised instances with an address.
func (b *browse) collect() []Instance {
	advertised := map[string]bool{}
	for _, r := range b.ptr.records.values() {
		if r.Type == mdns.DNSTypePTR {
			advertised[strings.ToLower(strings.TrimSuffix(r.PTR, "."))] = true
		}
	}
	var out []Instance
	for _, key := range b.instances.snapshotKeys() {
		in, _ := b.instances.get(key)
		if !advertised[key] {
			continue
		}
		addrs := in.svc.orderedAddresses()
		if len(addrs) == 0 {
			continue
		}
		q := in.svc.name.qname
		label := q
		if len(q) > len(b.st)+1 {
			label = q[:len(q)-len(b.st)-1]
		}
		out = append(out, Instance{Name: label, QName: q, Addresses: addrs, Parameters: in.svc.name.parameters()})
	}
	slices.SortFunc(out, func(x, y Instance) int {
		return cmp.Compare(strings.ToLower(x.QName), strings.ToLower(y.QName))
	})
	return out
}

func (b *browse) stop() {
	b.cancel()
	b.n.deleteFilter(b.filter)
	for _, in := range b.instances.values() {
		in.svc.name.off(in.obs)
		in.svc.close()
	}
	b.ptr.off(b.ptrObs)
}
