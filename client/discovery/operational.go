// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/IpServiceResolution.ts (matter.js) — the order of its steps is the behaviour, held by TestCharacterization_ResolutionPackets.

package discovery

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	fabricclock "thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// OperationalQName is the DNS-SD name of a node's operational instance,
// `<CFID>-<NODEID>._matter._tcp.local`, both ids as 16 upper-case hex
// digits, without the trailing dot. Mirrors matter.js effbe2151
// packages/protocol/src/mdns/MdnsConsts.ts:36-37
// (getOperationalDeviceQname); it is [mdns.OperationalInstanceQName]
// without the root dot.
func OperationalQName(compressedFabricID [8]byte, nodeID datatype.NodeID) string {
	return strings.TrimSuffix(mdns.OperationalInstanceQName(compressedFabricID, nodeID), ".")
}

// Service returns the operational service of nodeID on the fabric with
// compressedFabricID — the view a matter.js Peer owns for its node
// (packages/protocol/src/peer/Peer.ts:108-117). Close it when done.
func (n *Names) Service(compressedFabricID [8]byte, nodeID datatype.NodeID) *Service {
	return NewService(n, OperationalQName(compressedFabricID, nodeID))
}

// Resolve queries for the service until an address it did not know when
// Resolve started appears, and returns the addresses then known, most
// desirable first. It asks for SRV and TXT of the service name — with its
// SRV targets' records as known answers — and for A and AAAA of every SRV
// target that has no address yet, on the solicitor's default schedule,
// following the SRV targets as they change. It returns ctx's error when
// ctx ends first and [ErrClosed] when the cache closes. Mirrors matter.js
// packages/general/src/net/dns-sd/IpServiceResolution.ts:26-134 at
// effbe2151.
func (s *Service) Resolve(ctx context.Context) ([]Address, error) {
	addrs, _, err := s.resolve(ctx, false)
	return addrs, err
}

// resolve is [Service.Resolve]; with knownSuffices it returns the
// addresses the service already knows, most desirable first, without
// starting a resolution, and resolves only when it knows none — checked
// and started in one turn, so an address arriving in between is not taken
// for the known set. The TXT parameters it returns are read in the same
// turn as the addresses, so the two are one state of the cache.
func (s *Service) resolve(ctx context.Context, knownSuffices bool) ([]Address, Parameters, error) {
	var r *resolution
	var known []Address
	var params Parameters
	if !s.names.turn(func() {
		if knownSuffices {
			if known = s.orderedAddresses(); len(known) > 0 {
				params = s.name.parameters()
				return
			}
		}
		r = s.startResolution()
	}) {
		return nil, nil, ErrClosed
	}
	if r == nil {
		return known, params, nil
	}
	return r.wait(ctx)
}

// OperationalInstance is what one resolution of a node's operational
// instance found: its addresses, most desirable first, and the parameters
// of its TXT record (zero when no TXT record is known), read as one state
// of the cache. The TXT record's SII, SAI and SAT are the node's MRP
// intervals where nothing better is known of them (matter.js
// packages/protocol/src/peer/Peer.ts:303-305 at effbe2151).
type OperationalInstance struct {
	Addresses []Address
	TXT       TXTData
}

// ResolveOperational returns nodeID's operational instance on the fabric
// with compressedFabricID: its addresses, most desirable first, with its
// TXT parameters. Addresses the cache holds for it (records not yet
// expired) are returned at once; only when it holds none does it run one
// [Service.Resolve] on a view of the cache, closed when it returns. node
// adapts it to the bridge's port bridge.OperationalResolver, so the
// bridge never imports this package. It returns ctx's error when ctx
// ends before an address is known and [ErrClosed] when the cache closes.
//
// Mirrors matter.js's cut at effbe2151: a peer's address stream starts
// with every known address (packages/general/src/net/dns-sd/IpService.ts:151-170),
// and IpServiceResolution runs only while the service is not reachable
// and a connection attempt is outstanding (IpServiceStatus.ts:152-155) —
// a service with an address is reachable (IpService.ts:324-325). The port
// has no "unreachable" report back, so a cached address that fails is
// returned again until its record expires or the peer re-announces
// (notes/parity/by_design.md BD-Matter-OperationalResolveKnownFirst).
func (n *Names) ResolveOperational(ctx context.Context, compressedFabricID [8]byte, nodeID datatype.NodeID) (OperationalInstance, error) {
	svc := n.Service(compressedFabricID, nodeID) //nolint:contextcheck // the view takes no ctx: a status resolution it may start runs on the cache's context (status.go maybeStartResolving); this call's work, svc.resolve, takes ctx
	defer svc.Close()
	found, params, err := svc.resolve(ctx, true)
	if err != nil {
		return OperationalInstance{}, fmt.Errorf("discovery: resolve %s: %w", OperationalQName(compressedFabricID, nodeID), err)
	}
	return OperationalInstance{Addresses: found, TXT: ParseTXTData(params)}, nil
}

// maxHostDiscoveries is how many host discoveries one service resolution
// runs at once. A target beyond them waits, in the order the SRV records
// named it, until one ends because its host is no longer targeted; a host
// whose addresses are cached needs none and is never kept waiting, and an
// address that arrives ends the resolution as before. Ahead of matter.js,
// which starts a discovery for every SRV target without addresses
// (packages/general/src/net/dns-sd/IpServiceResolution.ts:54-62 at
// effbe2151); the rule is this module's (review II, U3-ctl-lan-1).
const maxHostDiscoveries = 4

// hasAddress reports whether nm holds an A or AAAA record.
func hasAddress(nm *Name) bool {
	for _, r := range nm.records.values() {
		if r.Type == mdns.DNSTypeA || r.Type == mdns.DNSTypeAAAA {
			return true
		}
	}
	return false
}

// resolution is one running resolution of a service: the questions it has
// open and the addresses the service had when it began. A new address ends
// it. Its functions run in a turn, except [resolution.wait].
type resolution struct {
	s *Service
	// ended is closed when it is over.
	ended   chan struct{}
	stopped bool
	// known are the addresses that do not end it.
	known    map[netip.AddrPort]bool
	observer *changeObserver
	// cancel ends the discovery of the service's own SRV and TXT.
	cancel func()
	// hosts are the SRV targets it follows. One without an address is
	// asked for, its cancel in asking, or waits its turn in waiting beyond
	// maxHostDiscoveries, the oldest first.
	hosts   *omap[*Name, struct{}]
	asking  map[*Name]func()
	waiting *omap[*Name, struct{}]
}

// startResolution begins a resolution. Mirrors matter.js
// packages/general/src/net/dns-sd/IpServiceResolution.ts:26-134 at
// effbe2151.
func (s *Service) startResolution() *resolution {
	r := &resolution{
		s:       s,
		ended:   make(chan struct{}),
		known:   make(map[netip.AddrPort]bool, s.addresses.len()),
		hosts:   newOmap[*Name, struct{}](),
		asking:  make(map[*Name]func()),
		waiting: newOmap[*Name, struct{}](),
	}
	for _, a := range s.addresses.values() {
		r.known[a.AddrPort()] = true
	}
	for _, host := range s.targetNames() {
		r.follow(host)
	}
	r.observer = s.onChanged(r.changed)
	// TXT explicitly, because some responders leave it out of the
	// additional records (IpServiceResolution.ts:119-130).
	r.cancel, _ = s.names.solicitor.discover(&solicitation{
		name:       s.name,
		types:      []mdns.DNSType{mdns.DNSTypeSRV, mdns.DNSTypeTXT},
		associated: &associated{own: r.hosts.snapshotKeys},
	}, fabricclock.RetrySchedule{})
	return r
}

// targetNames are the names of the hosts the service's SRV records name.
// They are compared as names: the cache folds case, so a target need not
// equal its name's qname.
func (s *Service) targetNames() []*Name {
	var out []*Name
	for _, r := range s.name.records.values() {
		if r.Type == mdns.DNSTypeSRV {
			out = append(out, s.names.get(r.SRV.Target))
		}
	}
	return out
}

// wait waits for the resolution's end or ctx's, ends it, and returns what
// the service knows then. It is called without the lock.
func (r *resolution) wait(ctx context.Context) ([]Address, Parameters, error) {
	var err error
	select {
	case <-r.ended:
	case <-ctx.Done():
		err = ctx.Err()
	case <-r.s.names.done:
		return nil, nil, ErrClosed
	}
	var addrs []Address
	var params Parameters
	if !r.s.names.turn(func() {
		r.stop()
		addrs, params = r.s.orderedAddresses(), r.s.name.parameters()
	}) {
		return nil, nil, ErrClosed
	}
	if err != nil {
		return nil, nil, err
	}
	return addrs, params, nil
}

// stop ends the resolution and its questions; idempotent.
func (r *resolution) stop() {
	if r.stopped {
		return
	}
	r.stopped = true
	r.cancel()
	for _, cancel := range r.asking {
		cancel()
	}
	r.s.offChanged(r.observer)
	close(r.ended)
}

// changed ends the resolution on a new address; otherwise it follows the
// service's SRV targets (IpServiceResolution.ts:86-117).
func (r *resolution) changed() {
	for _, a := range r.s.addresses.values() {
		if !r.known[a.AddrPort()] {
			r.stop()
			return
		}
	}
	targets := r.s.targetNames()
	for _, host := range targets {
		r.follow(host)
	}
	for _, host := range r.hosts.snapshotKeys() {
		if !slices.Contains(targets, host) {
			r.unfollow(host)
		}
	}
}

// follow takes up a target. One without an address gets a discovery of its
// own (IpServiceResolution.ts:39-64), at most maxHostDiscoveries at once.
func (r *resolution) follow(host *Name) {
	if r.hosts.has(host) {
		return
	}
	r.hosts.set(host, struct{}{})
	if !hasAddress(host) {
		r.waiting.set(host, struct{}{})
		r.ask()
	}
}

// unfollow drops a host no longer targeted (IpServiceResolution.ts:66-75).
func (r *resolution) unfollow(host *Name) {
	r.hosts.del(host)
	r.waiting.del(host)
	if cancel, ok := r.asking[host]; ok {
		delete(r.asking, host)
		cancel()
	}
	r.ask()
}

// ask starts the discoveries of waiting hosts while a place is free; a
// host that found its addresses meanwhile needs none.
func (r *resolution) ask() {
	for len(r.asking) < maxHostDiscoveries {
		host, ok := r.waiting.first()
		if !ok {
			return
		}
		r.waiting.del(host)
		if hasAddress(host) {
			continue
		}
		r.asking[host], _ = r.s.names.solicitor.discover(&solicitation{
			name: host, types: []mdns.DNSType{mdns.DNSTypeA, mdns.DNSTypeAAAA},
		}, fabricclock.RetrySchedule{})
	}
}
