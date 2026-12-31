// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/net/dns-sd/IpService.ts (matter.js) — pin lifts are followed function by function.

package discovery

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/mdns"
)

// Address is one way to reach a service: matter.js ServerAddressIp
// (packages/general/src/net/ServerAddress.ts), an IP and port with the
// health and DNS priority the desirability order weighs. An IPv6
// link-local address carries the zone of the interface its AAAA arrived
// on.
type Address struct {
	IP   netip.Addr
	Port uint16
	// Host is the SRV target that owns the address — the host name whose A
	// or AAAA record named it, lower-cased, without the trailing dot —
	// empty when unknown (an address not from discovery). An address two
	// targets name keeps the first owner until it leaves the set (a
	// deletion drops the address whichever target named it, as matter.js
	// does). matter.js's ServerAddressIp
	// carries no host; it is this module's, so a peer can rank the host a
	// session proved first (issue 478: a border router answering a node's
	// instance with an SRV to its own host).
	Host string
	// HealthyAt is the last successful use, zero when unknown.
	HealthyAt time.Time
	// UnhealthyAt is the last failed use, zero when unknown.
	UnhealthyAt time.Time
	// Priority is the DNS priority, nil when unknown.
	Priority *uint16
}

// AddrPort returns the address as a netip.AddrPort (zone included).
func (a Address) AddrPort() netip.AddrPort { return netip.AddrPortFrom(a.IP, a.Port) }

// UDPAddr returns the address as a *net.UDPAddr.
func (a Address) UDPAddr() *net.UDPAddr { return net.UDPAddrFromAddrPort(a.AddrPort()) }

// String formats the address as host:port, IPv6 in brackets.
func (a Address) String() string { return a.AddrPort().String() }

// Selection preferences, lower first. Mirrors matter.js 2fc8945be
// packages/general/src/net/ServerAddress.ts:170-176
// (ServerAddress.SelectionPreference).
const (
	PreferenceIPv6LinkLocal = iota
	PreferenceIPv6ULA
	PreferenceIPv6
	PreferenceIPv4
)

// SelectionPreference ranks an IP for connection attempts: IPv6
// link-local, then ULA (fc00::/7), then other IPv6, then IPv4. It
// classifies the address text as matter.js does — ULA by /^f[cd]/i,
// link-local by /^fe[89ab]/i, IPv6 by a ":" — so an IPv4-mapped IPv6
// address counts as IPv6. Mirrors matter.js 2fc8945be
// packages/general/src/net/ServerAddress.ts:178-209
// (selectionPreferenceOfIp).
func SelectionPreference(ip netip.Addr) int {
	s := strings.ToLower(ip.String())
	switch {
	case strings.HasPrefix(s, "fc"), strings.HasPrefix(s, "fd"):
		return PreferenceIPv6ULA
	case strings.HasPrefix(s, "fe8"), strings.HasPrefix(s, "fe9"), strings.HasPrefix(s, "fea"), strings.HasPrefix(s, "feb"):
		return PreferenceIPv6LinkLocal
	case strings.Contains(s, ":"):
		return PreferenceIPv6
	}
	return PreferenceIPv4
}

// CompareDesirability orders two addresses for communication, negative
// when a is preferred: selection preference first, then health, then —
// when both are known — the higher DNS priority value. Mirrors matter.js
// 2fc8945be packages/general/src/net/ServerAddressSet.ts:165-184
// (compareDesirability).
func CompareDesirability(a, b Address) int {
	if v := SelectionPreference(a.IP) - SelectionPreference(b.IP); v != 0 {
		return v
	}
	if h := compareHealth(a, b); h != 0 {
		return h
	}
	if a.Priority != nil && b.Priority != nil {
		return int(*b.Priority) - int(*a.Priority)
	}
	return 0
}

// healthOf drops an UnhealthyAt older than HealthyAt. Mirrors matter.js
// 2fc8945be ServerAddress.ts:149-161.
func healthOf(a Address) (healthyAt, unhealthyAt time.Time) {
	if a.UnhealthyAt.IsZero() {
		return a.HealthyAt, time.Time{}
	}
	if !a.HealthyAt.IsZero() && a.HealthyAt.After(a.UnhealthyAt) {
		return a.HealthyAt, time.Time{}
	}
	return a.HealthyAt, a.UnhealthyAt
}

// compareHealth: an unhealthy address after any other (the earlier
// failure first among two), then the most recently healthy first, then an
// unused one. Mirrors matter.js 2fc8945be ServerAddressSet.ts:191-229.
func compareHealth(a, b Address) int {
	ha, ua := healthOf(a)
	hb, ub := healthOf(b)
	if !ua.IsZero() {
		if !ub.IsZero() {
			return ua.Compare(ub)
		}
		return 1
	}
	if !ub.IsZero() {
		return -1
	}
	if !ha.IsZero() {
		if !hb.IsZero() {
			return hb.Compare(ha)
		}
		return -1
	}
	if !hb.IsZero() {
		return 1
	}
	return 0
}

// sortByDesirability orders addrs in place, stable for equals.
func sortByDesirability(addrs []Address) {
	slices.SortStableFunc(addrs, CompareDesirability)
}

// AddressChangeKind says whether an [AddressChange] adds or deletes.
type AddressChangeKind int

// Address change kinds.
const (
	AddressAdded AddressChangeKind = iota
	AddressDeleted
)

// AddressChange is one element of [Service.AddressChanges], matter.js
// IpService.AddressChange.
type AddressChange struct {
	Kind    AddressChangeKind
	Address Address
}

type srvEntry struct {
	name         *Name
	host         string
	discoveredAt time.Time
	ttl          time.Duration
	port         uint16
	priority     uint16
	weight       uint16
	hold         *nameHold
}

// Service is the live view of one DNS-SD service name: its SRV targets,
// the addresses they resolve to, and its TXT parameters, updated as the
// [Names] cache changes. It is matter.js IpService
// (packages/general/src/net/dns-sd/IpService.ts). Close it when done; an
// open Service keeps its name and SRV targets in the cache.
type Service struct {
	names *Names
	// resolves marks a caller's resolution ([NewService]).
	resolves bool

	name      *Name
	nameHold  *nameHold
	services  *omap[string, *srvEntry]
	addresses *omap[netip.AddrPort, Address]
	changed   observe.Listeners[struct{}]
	notified  bool
	paramSig  string
	reachable bool
	status    Status
	closed    bool
	// ended is closed by close: an AddressChanges stream ends on it.
	ended chan struct{}
	// streams counts the AddressChanges goroutines; Close waits for them.
	// Added to in a turn while the service is open only.
	streams sync.WaitGroup
}

// NewService returns the view of qname (without the trailing dot) on
// names, seeded from the records already cached.
func NewService(names *Names, qname string) *Service {
	var s *Service
	if !names.turn(func() { s = newService(names, qname, true) }) {
		ended := make(chan struct{})
		close(ended)
		s = &Service{names: names, name: newName(qname, names), services: newOmap[string, *srvEntry](), addresses: newOmap[netip.AddrPort, Address](), closed: true, ended: ended}
		s.status.s = s
	}
	return s
}

// newService. Mirrors matter.js 2fc8945be IpService.ts:36-52. resolves
// marks a caller's resolution (NewService): the cache evicts the records
// of its names last; a browse's or a scanner's services do not.
func newService(names *Names, qname string, resolves bool) *Service {
	s := &Service{
		names:     names,
		resolves:  resolves,
		services:  newOmap[string, *srvEntry](),
		addresses: newOmap[netip.AddrPort, Address](),
		ended:     make(chan struct{}),
	}
	s.status.s = s
	s.name = names.get(qname)
	s.nameHold = s.name.follow(s.onServiceChanged, resolves)
	for _, r := range s.name.records.values() {
		if r.Type == mdns.DNSTypeSRV {
			s.updateService(r.TTL, r.SRV.Target, r.SRV.Port, r.SRV.Priority, r.SRV.Weight)
		}
	}
	s.paramSig = s.name.parameters().signature()
	return s
}

// Name returns the service's DNS-SD name.
func (s *Service) Name() *Name { return s.name }

// Addresses returns the known addresses, most desirable first
// ([CompareDesirability]); none on a closed cache.
func (s *Service) Addresses() []Address {
	if !s.names.open() {
		return nil
	}
	defer s.names.mu.Unlock()
	return s.orderedAddresses()
}

// Parameters returns the service's TXT parameters, nil on a closed cache.
func (s *Service) Parameters() Parameters {
	if !s.names.open() {
		return nil
	}
	defer s.names.mu.Unlock()
	return s.name.parameters()
}

// HasTXTRecord distinguishes a service without parameters from one that has
// not answered yet; false on a closed cache. Mirrors matter.js
// IpService.ts:103-110 at 2fc8945be.
func (s *Service) HasTXTRecord() bool {
	if !s.names.open() {
		return false
	}
	defer s.names.mu.Unlock()
	return s.hasTXTRecord()
}

// Reachable reports whether the service is believed reachable: set when a
// new address appears (matter.js IpServiceStatus.isReachable, set by
// IpService.ts:324-325), and by [Status]. False on a closed cache.
func (s *Service) Reachable() bool {
	if !s.names.open() {
		return false
	}
	defer s.names.mu.Unlock()
	return s.reachable
}

// Close releases the service's observers, letting the cache drop its
// names once nothing else holds them, stops an active resolution of its
// [Status], waiting for it to end (matter.js IpService.ts:85-88 with
// IpServiceStatus.ts:36-41), and ends every [Service.AddressChanges]
// stream, waiting for its goroutine. Idempotent.
func (s *Service) Close() {
	var resolving *statusResolution
	s.names.turn(func() {
		s.close()
		s.stopResolving()
		resolving = s.status.running
	})
	if resolving != nil {
		select {
		case <-resolving.ended:
		case <-s.names.done:
		}
	}
	s.streams.Wait()
}

// AddressChanges streams the service's addresses: first every known
// address as an add, then — whenever the set changes — deletions first,
// then additions in desirability order. The channel closes when ctx ends,
// the service closes or the cache closes, also while an element waits for
// its reader. Mirrors matter.js 2fc8945be
// IpService.ts:137-200 (addressChanges), including its restart: when the
// set changes while changes are being delivered, the set is read again.
// Ahead of it, an address counts as known once it was delivered, not once
// it was read: what an interrupted round had not delivered is in the next
// one, where matter.js loses it (`knownAddresses`, IpService.ts:159-162 at 2fc8945be). See
// notes/parity/by_design.md BD-Matter-Discovery-InterruptedRound.
func (s *Service) AddressChanges(ctx context.Context) <-chan AddressChange {
	out := make(chan AddressChange)
	dirty := make(chan struct{}, 1)
	signal := func() {
		select {
		case dirty <- struct{}{}:
		default:
		}
	}
	var stop func()
	s.names.turn(func() {
		if s.closed {
			return
		}
		stop = s.onChanged(signal)
		s.streams.Add(1)
		s.names.workers.Add(1)
	})
	if stop == nil {
		close(out)
		return out
	}
	go func() {
		defer s.names.workers.Done()
		defer s.streams.Done()
		defer close(out)
		defer s.forget(stop)
		var known []netip.AddrPort
		for {
			// Clear the dirty flag before reading the set.
			select {
			case <-dirty:
			default:
			}
			addrs, open := s.streamed()
			if !open {
				return
			}
			changes := diffAddresses(known, addrs)
			restart := false
			for _, c := range changes {
				select {
				case out <- c:
				case <-ctx.Done():
					return
				case <-s.ended:
					return
				case <-s.names.done:
					return
				}
				if ctx.Err() != nil {
					return
				}
				known = applyChange(known, c)
				select {
				case <-dirty:
					restart = true
				default:
				}
				if restart {
					break
				}
			}
			if restart {
				continue
			}
			select {
			case <-dirty:
			case <-ctx.Done():
				return
			case <-s.ended:
				return
			case <-s.names.done:
				return
			}
		}
	}()
	return out
}

// forget calls stop, the function [Service.onChanged] returned, under the lock:
// the changes are told with it held, so none is under way when forget returns.
func (s *Service) forget(stop func()) {
	if s.names.open() {
		stop()
		s.names.mu.Unlock()
	}
}

// streamed is the addresses an AddressChanges stream compares with what it
// knows; false when the service or the cache has closed.
func (s *Service) streamed() ([]Address, bool) {
	if !s.names.open() {
		return nil, false
	}
	defer s.names.mu.Unlock()
	return s.orderedAddresses(), !s.closed
}

// diffAddresses computes one round of addressChanges: the deletions (in the
// order they were delivered as additions), then the additions (in addrs's
// order).
func diffAddresses(known []netip.AddrPort, addrs []Address) (changes []AddressChange) {
	old := make(map[netip.AddrPort]bool, len(known))
	for _, k := range known {
		old[k] = true
	}
	var adds []AddressChange
	for _, a := range addrs {
		k := a.AddrPort()
		if old[k] {
			delete(old, k)
			continue
		}
		adds = append(adds, AddressChange{Kind: AddressAdded, Address: a})
	}
	for _, k := range known {
		if old[k] {
			changes = append(changes, AddressChange{Kind: AddressDeleted, Address: Address{IP: k.Addr(), Port: k.Port()}})
		}
	}
	return append(changes, adds...)
}

// applyChange is known after c was delivered.
func applyChange(known []netip.AddrPort, c AddressChange) []netip.AddrPort {
	k := c.Address.AddrPort()
	if c.Kind == AddressAdded {
		return append(known, k)
	}
	return slices.DeleteFunc(known, func(x netip.AddrPort) bool { return x == k })
}

// The functions below run in a turn: the caller holds [Names]'s mu.

func (s *Service) orderedAddresses() []Address {
	out := s.addresses.values()
	sortByDesirability(out)
	return out
}

func (s *Service) hasTXTRecord() bool {
	for _, r := range s.name.records.values() {
		if r.Type == mdns.DNSTypeTXT {
			return true
		}
	}
	return false
}

// onChanged calls fn, in the turn, after each change of the service until stop
// is called.
func (s *Service) onChanged(fn func()) (stop func()) {
	return s.changed.Add(func(struct{}) { fn() })
}

func (s *Service) close() {
	if s.closed {
		return
	}
	s.closed = true
	close(s.ended)
	s.nameHold.release()
	for _, e := range s.services.values() {
		e.hold.release()
	}
}

// onServiceChanged follows the service name's SRV records and detects a
// TXT change by its parameter signature. Mirrors matter.js 2fc8945be
// IpService.ts:202-238.
func (s *Service) onServiceChanged(c Changes) {
	before := s.targets()
	txtUpdated, txtSuperseded := false, false
	for _, r := range c.Updated {
		switch r.Type {
		case mdns.DNSTypeSRV:
			s.updateService(r.TTL, r.SRV.Target, r.SRV.Port, r.SRV.Priority, r.SRV.Weight)
		case mdns.DNSTypeTXT:
			txtUpdated = true
		default:
		}
	}
	for _, r := range c.Deleted {
		switch r.Type {
		case mdns.DNSTypeSRV:
			s.deleteService(r.SRV.Target, r.SRV.Port)
		case mdns.DNSTypeTXT:
			txtSuperseded = txtSuperseded || s.isSuperseded(r)
		default:
		}
	}
	// Two responders answering one instance with different SRV targets,
	// each with cache-flush, make the target flip with the last answer
	// (issue 478); the flip is logged so it is readable without a capture.
	if after := s.targets(); after != before {
		s.names.logPerPacket(s.names.logger.Info, "matter.discovery.srv_target_changed",
			slog.String("service", s.name.qname), slog.String("from", before), slog.String("to", after))
	}
	// When the newest TXT expires, the last known parameters stay the best
	// assumption; only a superseded one may change them.
	if txtUpdated || txtSuperseded {
		if sig := s.name.parameters().signature(); sig != s.paramSig {
			s.paramSig = sig
			s.notify()
		}
	}
}

// isSuperseded. Mirrors matter.js 2fc8945be IpService.ts:240-247.
func (s *Service) isSuperseded(deleted *Record) bool {
	for _, r := range s.name.records.values() {
		if r.Type == mdns.DNSTypeTXT && r.InstalledAt.After(deleted.InstalledAt) {
			return true
		}
	}
	return false
}

func hostKey(target string, port uint16) string {
	return target + ":" + strconv.Itoa(int(port))
}

// hostName is an SRV target as [Address.Host] names it: lower-cased,
// without the trailing dot.
func hostName(target string) string {
	return strings.ToLower(strings.TrimSuffix(target, "."))
}

// targets is the service's current SRV targets, sorted and comma-joined:
// the log value of matter.discovery.status.resolving/resolved and of
// matter.discovery.srv_target_changed.
func (s *Service) targets() string {
	var hosts []string
	for _, e := range s.services.values() {
		if !slices.Contains(hosts, e.host) {
			hosts = append(hosts, e.host)
		}
	}
	slices.Sort(hosts)
	return strings.Join(hosts, ",")
}

// updateService tracks one SRV target. Mirrors matter.js 2fc8945be
// IpService.ts:249-277; a new target past maxServiceTargets first
// displaces the one discovered or refreshed longest ago (this module's
// own bound).
func (s *Service) updateService(ttl time.Duration, target string, port, priority, weight uint16) {
	key := hostKey(target, port)
	if e, ok := s.services.get(key); ok {
		e.discoveredAt = s.names.clock.Now()
		e.ttl, e.port, e.priority, e.weight = ttl, port, priority, weight
		return
	}
	for s.services.len() >= maxServiceTargets {
		s.deleteOldestService()
	}
	e := &srvEntry{
		name:         s.names.get(target),
		host:         hostName(target),
		discoveredAt: s.names.clock.Now(),
		ttl:          ttl,
		port:         port,
		priority:     priority,
		weight:       weight,
	}
	e.hold = e.name.follow(func(c Changes) { s.onAddressChanged(e, c) }, s.resolves)
	s.onAddressChanged(e, Changes{Name: e.name, Updated: e.name.records.values()})
	s.services.set(key, e)
}

// deleteService. Mirrors matter.js 2fc8945be IpService.ts:279-294.
func (s *Service) deleteService(target string, port uint16) {
	key := hostKey(target, port)
	e, ok := s.services.get(key)
	if !ok {
		return
	}
	s.services.del(key)
	e.hold.release()
	s.onAddressChanged(e, Changes{Name: e.name, Deleted: e.name.records.values()})
}

// deleteOldestService drops the SRV target discovered or refreshed
// longest ago, the first in insertion order on a tie.
func (s *Service) deleteOldestService() {
	var (
		oldestKey string
		oldest    *srvEntry
	)
	for _, k := range s.services.snapshotKeys() {
		if e, _ := s.services.get(k); oldest == nil || e.discoveredAt.Before(oldest.discoveredAt) {
			oldestKey, oldest = k, e
		}
	}
	if oldest == nil {
		return
	}
	s.names.logger.Debug("matter.discovery.srv_target_dropped",
		slog.String("service", s.name.qname), slog.String("target", oldest.host), slog.Int("max", maxServiceTargets))
	s.services.del(oldestKey)
	oldest.hold.release()
	s.onAddressChanged(oldest, Changes{Name: oldest.name, Deleted: oldest.name.records.values()})
}

// onAddressChanged. Mirrors matter.js 2fc8945be IpService.ts:296-313.
func (s *Service) onAddressChanged(e *srvEntry, c Changes) {
	for _, r := range c.Updated {
		if ip, ok := ipOf(r); ok {
			s.updateAddress(e, ip)
		}
	}
	for _, r := range c.Deleted {
		if ip, ok := ipOf(r); ok {
			s.deleteAddress(e, ip)
		}
	}
}

// ipOf gives an A record's address and an AAAA record's, an fe80::/10 one
// zoned to the interface it arrived on. Mirrors matter.js 2fc8945be
// IpService.ts:392-408.
func ipOf(r *Record) (netip.Addr, bool) {
	if r.Type == mdns.DNSTypeA {
		return r.IP, r.IP.IsValid()
	}
	if r.Type != mdns.DNSTypeAAAA || !r.IP.IsValid() {
		return netip.Addr{}, false
	}
	if r.SourceIntf != "" && r.IP.IsLinkLocalUnicast() && r.IP.Zone() == "" {
		return r.IP.WithZone(r.SourceIntf), true
	}
	return r.IP, true
}

// updateAddress adds {ip, port}; a new address marks the service
// reachable. Mirrors matter.js 2fc8945be IpService.ts:315-328.
func (s *Service) updateAddress(e *srvEntry, ip netip.Addr) {
	a := Address{IP: ip, Port: e.port, Host: e.host}
	k := a.AddrPort()
	if s.addresses.has(k) {
		return
	}
	s.addresses.set(k, a)
	s.setReachable(true)
	s.notify()
}

// deleteAddress. Mirrors matter.js 2fc8945be IpService.ts:330-340, and
// goes beyond it for a link-local address (BD-Matter-LinkLocalZoneVariants):
// every variant of the IP at the entry's port that the entry's target owns
// leaves, whatever its zone, not only the one of the record's last
// interface; another target's variant of the same IP stays. A cached AAAA record is
// keyed by its address (DnssdName.ts:348 at 2fc8945be) and keeps the
// interface of its last arrival, which ipOf zones it to
// (IpService.ts:392-408); an arrival on a second interface added a second
// variant (:315-328), which matter.js keeps until the service closes
// (issue 488).
func (s *Service) deleteAddress(e *srvEntry, ip netip.Addr) {
	deleted := s.addresses.del(netip.AddrPortFrom(ip, e.port))
	if ip.IsLinkLocalUnicast() {
		bare := ip.WithZone("")
		for _, k := range s.addresses.snapshotKeys() {
			if k.Port() != e.port || k.Addr().WithZone("") != bare {
				continue
			}
			if a, _ := s.addresses.get(k); a.Host == e.host && s.addresses.del(k) {
				deleted = true
			}
		}
	}
	if !deleted {
		return
	}
	s.notify()
}

// notify has the service's observers told once, after every name of the
// turn has reacted. Mirrors matter.js 2fc8945be IpService.ts:342-355.
func (s *Service) notify() {
	if s.notified {
		return
	}
	s.notified = true
	s.names.changed = append(s.names.changed, s)
}

func (s *Service) emitChanged() {
	s.notified = false
	s.changed.Emit(s.names.logger, "matter.discovery.listener_panic", "service_changed", struct{}{})
}
