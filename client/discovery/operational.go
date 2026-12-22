// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package discovery

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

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
// and started in one step on the loop, so an address arriving in between
// is not taken for the known set. The TXT parameters it returns are read
// in the same loop call as the addresses, so the two are one state of the
// cache.
func (s *Service) resolve(ctx context.Context, knownSuffices bool) ([]Address, Parameters, error) {
	found := make(chan struct{})
	var stop func()
	var known []Address
	var params Parameters
	if err := s.names.loop.call(func() {
		if knownSuffices {
			if known = s.orderedAddresses(); len(known) > 0 {
				params = s.name.parameters()
				return
			}
		}
		stop = s.startResolution(found)
	}); err != nil {
		return nil, nil, err
	}
	if len(known) > 0 {
		return known, params, nil
	}
	var err error
	select {
	case <-found:
	case <-ctx.Done():
		err = ctx.Err()
	case <-s.names.loop.done:
		return nil, nil, ErrClosed
	}
	var addrs []Address
	if cerr := s.names.loop.call(func() {
		stop()
		addrs = s.orderedAddresses()
		params = s.name.parameters()
	}); cerr != nil {
		return nil, nil, cerr
	}
	if err != nil {
		return nil, nil, err
	}
	return addrs, params, nil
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

// startResolution runs IpServiceResolution on the loop; found is closed
// when a new address appears. The returned function stops it (idempotent).
func (s *Service) startResolution(found chan struct{}) func() { //nolint:funlen // one resolution's closures share its state; split, they would pass it around
	hosts := newOmap[*Name, struct{}]()
	resolvers := make(map[*Name]func())
	waiting := newOmap[*Name, struct{}]() // beyond maxHostDiscoveries, oldest first
	stopped := false
	var mainCancel func()
	var observer *changeObserver

	stop := func() {
		if stopped {
			return
		}
		stopped = true
		if mainCancel != nil {
			mainCancel()
		}
		for nm, cancel := range resolvers {
			cancel()
			delete(resolvers, nm)
		}
		waiting.clear()
		if observer != nil {
			s.offChanged(observer)
		}
		close(found)
	}

	// fill starts waiting targets while a place is free (one that found
	// its addresses meanwhile needs none).
	fill := func() {
		for !stopped && len(resolvers) < maxHostDiscoveries {
			nm, ok := waiting.first()
			if !ok {
				return
			}
			waiting.del(nm)
			if hasAddress(nm) {
				continue
			}
			cancel, _ := s.names.solicitor.discover(&solicitation{name: nm, types: []mdns.DNSType{mdns.DNSTypeA, mdns.DNSTypeAAAA}}, nil)
			resolvers[nm] = cancel
		}
	}
	// A host with no A/AAAA gets its own discovery (:39-64), at most
	// maxHostDiscoveries at once.
	addHost := func(nm *Name) {
		if stopped || hosts.has(nm) {
			return
		}
		hosts.set(nm, struct{}{})
		if hasAddress(nm) {
			return
		}
		waiting.set(nm, struct{}{})
		fill()
	}
	// A host no longer targeted stops resolving (:66-75).
	deleteHost := func(nm *Name) {
		hosts.del(nm)
		waiting.del(nm)
		if cancel, ok := resolvers[nm]; ok {
			delete(resolvers, nm)
			cancel()
		}
		fill()
	}

	// Initial SRV targets (:77-84).
	for _, r := range s.name.records.values() {
		if r.Type == mdns.DNSTypeSRV {
			addHost(s.names.get(r.SRV.Target))
		}
	}

	// A new address ends the resolution; SRV changes update the hosts
	// (:86-117).
	existing := make(map[netip.AddrPort]bool, s.addresses.len())
	for _, a := range s.addresses.values() {
		existing[a.AddrPort()] = true
	}
	observer = s.onChanged(func() {
		if stopped {
			return
		}
		for _, a := range s.addresses.values() {
			if !existing[a.AddrPort()] {
				stop()
				return
			}
		}
		// By *Name: the cache folds case, so a target need not equal nm.qname.
		targets := make(map[*Name]bool)
		for _, r := range s.name.records.values() {
			if r.Type == mdns.DNSTypeSRV {
				nm := s.names.get(r.SRV.Target)
				targets[nm] = true
				addHost(nm)
			}
		}
		for _, nm := range hosts.snapshotKeys() {
			if !targets[nm] {
				deleteHost(nm)
			}
		}
	})

	// SRV and TXT of the service, TXT explicitly because some responders
	// leave it out of the additional records (:119-130).
	mainCancel, _ = s.names.solicitor.discover(&solicitation{
		name:       s.name,
		types:      []mdns.DNSType{mdns.DNSTypeSRV, mdns.DNSTypeTXT},
		associated: &associated{own: hosts.snapshotKeys},
	}, nil)
	return stop
}
