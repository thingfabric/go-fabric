// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/discovery/BorderRouterRegistry.ts (matter.js) — pin lifts are followed function by function.

// Package brdiscovery is a passive registry of the Thread border routers
// on the LAN, discovered over DNS-SD: a port of matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts at
// 2fc8945be. It watches the `_meshcop._udp.local` and `_trel._udp.local`
// instances the controller's DNS-SD cache (client/discovery) admits, keys
// each border router by its extended address — the TXT `xa`, 8 bytes, or for
// a TREL instance the instance name (Thread §11.4.2) — and keeps what the
// instances state ([Entry]): names, versions and identifiers, the host the
// SRV record names with its ports and addresses, and when it was last seen.
// [Rank] orders the entries a request can be sent to. controller/topology
// classifies a Thread neighbour by the registry; controller.Controller keeps
// one per DNS-SD cache (controller.Config.BorderRouters).
//
// Left out of matter.js's registry: the start/stop lifecycle (a [Registry]
// runs from [New] to [Registry.Close]). The registry sends nothing to a
// border router, joins no Thread network and speaks no MeshCoP; thread/otbr
// is the border router's REST client.
package brdiscovery

import (
	"cmp"
	"encoding/hex"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/internal/outbox"
	"thingfabric.dev/go-fabric/mdns"
)

// StaleRetention is how long an entry no instance carries any more stays
// listed after it was last seen; pruning is lazy, on [Registry.List],
// [Registry.Get] and a newly discovered instance. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:28-33
// (STALE_RETENTION, 24 hours) at 2fc8945be.
const StaleRetention = 24 * time.Hour

// maxEntries caps the registry; a new border router past it evicts the
// oldest stale entry, else the oldest live one. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:23
// (REGISTRY_MAX_ENTRIES) and :565-610 (#evictOldest) at 2fc8945be.
const maxEntries = 256

// maxInstances caps the instances the registry watches, with the
// tombstones of evicted ones; a new instance past it evicts the instance
// without a valid xa seen first, else the oldest entry with its instances,
// until one is free. Without it every instance name a LAN announces — also
// one that never carries a valid xa and so never becomes an entry — is
// kept until its last record goes.
//
// Mirrors matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:24-27 (INSTANCE_OBSERVER_CAP), :225-233 (the eviction loop) and :242-267 (#evictOldestPendingInstance) at 2fc8945be; the tombstones and their bound are the module's own.
const maxInstances = 512

// The service suffixes the registry watches. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:34-37 at
// 2fc8945be.
const (
	meshcopType   = "_meshcop._udp.local"
	trelType      = "_trel._udp.local"
	meshcopSuffix = "." + meshcopType
	trelSuffix    = "." + trelType
)

// Source is a kind of DNS-SD instance that carries an entry.
type Source string

// The sources — matter.js BorderRouterEntry.sources
// (packages/thread-br-client/src/discovery/BorderRouterEntry.ts:58 at
// 2fc8945be).
const (
	// SourceMeshCoP is a `_meshcop._udp.local` instance.
	SourceMeshCoP Source = "meshcop"
	// SourceTREL is a `_trel._udp.local` instance.
	SourceTREL Source = "trel"
)

// Entry is one border router — matter.js BorderRouterEntry
// (packages/thread-br-client/src/discovery/BorderRouterEntry.ts:22-61 at
// 2fc8945be). A field an instance no longer states keeps its last value. The
// slices of an entry the registry hands out are the caller's.
type Entry struct {
	// ExtAddress is the border router's 64-bit Thread extended address,
	// 16 upper-case hex digits: the key, the value a commissioned node's
	// neighbour table lists.
	ExtAddress string
	// ExtPanID is the extended PAN id, 16 upper-case hex digits; "" while
	// unknown.
	ExtPanID string
	// NetworkName, VendorName and ModelName are the `_meshcop` TXT nn, vn
	// and mn; "" while unknown.
	NetworkName, VendorName, ModelName string
	// HostName is the SRV target as cached ("kitchen.local"); "" while
	// unknown.
	HostName string
	// Addresses are the addresses of HostName: IPv4 first, then IPv6 as
	// global (2000::/3), unique local (fc00::/7), link-local (fe80::/16) and
	// the rest, ascending in each class. A link-local one is zoned to the
	// interface it was announced on. The last ones known stay when the
	// records expire; nil until the first is known.
	Addresses []netip.Addr
	// MeshCoPPort and TRELPort are the SRV ports of the `_meshcop` and the
	// `_trel` instance, both UDP; 0 while unknown.
	MeshCoPPort, TRELPort uint16
	// ThreadVersion, SoftwareVersion, RecordVersion and DomainName are the
	// `_meshcop` TXT tv, sv, rv and dn; "" while unknown.
	ThreadVersion, SoftwareVersion, RecordVersion, DomainName string
	// BorderAgentID is the `_meshcop` TXT ai, or dd without one; StateBitmap
	// sb (4 bytes, see [Entry.State]), ActiveTimestamp at (8 bytes) and
	// PartitionID pt (4 bytes): upper-case hex, "" while unknown.
	BorderAgentID, StateBitmap, ActiveTimestamp, PartitionID string
	// Sources are the kinds of instance that carry the entry now, meshcop
	// before trel; empty for a stale entry, which [StaleRetention] prunes.
	Sources []Source
	// LastSeen is when an instance last installed or updated the entry; a
	// change of its addresses alone does not move it.
	LastSeen time.Time
}

// clone copies the entry, slices included. Mirrors matter.js
// BorderRouterRegistry.ts:196-202 (#snapshotEntry) at 2fc8945be.
func (e Entry) clone() Entry {
	e.Addresses, e.Sources = slices.Clone(e.Addresses), slices.Clone(e.Sources)
	return e
}

// EventKind is what happened to an entry.
type EventKind uint8

// The event kinds — matter.js's events.added, updated and removed
// (packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:73-77 at
// 2fc8945be).
const (
	// EventAdded: a border router entered the registry.
	EventAdded EventKind = iota + 1
	// EventUpdated: an instance of a known border router was installed or
	// changed, or its host's addresses did — fired on every such change,
	// whether a field moved or not;
	// the updates of one entry that arrive while an observer is called
	// are delivered as one, with the latest entry.
	EventUpdated
	// EventRemoved: the entry was pruned (stale past [StaleRetention]) or
	// evicted.
	EventRemoved
)

// Event is one change of the registry, with the entry as it stood.
type Event struct {
	Kind  EventKind
	Entry Entry
}

// Config configures a [Registry]; the zero value is the system clock and
// slog.Default().
type Config struct {
	// Clock stamps LastSeen and paces the stale cutoff; nil is the system
	// clock. The controller passes its own.
	Clock clock.Clock
	// Logger receives the registry's debug lines; nil is slog.Default().
	Logger *slog.Logger
}

// Registry is the passive border-router registry. Its methods are safe
// for concurrent use.
type Registry struct {
	clk   clock.Clock
	log   *slog.Logger
	names watcher
	stop  func()

	mu        sync.Mutex
	entries   ordered.Map[string, *Entry] // by ExtAddress, as first seen
	instances map[string]*instance
	targets   map[string]*target // the watched SRV targets, by lower-case host name
	evicted   map[string]uint64  // instance qnames (lower) ignored until gone → when tombstoned (seq)
	seq       uint64             // orders instances and tombstones
	observers observe.Listeners[Event]
	// pending are the events not yet told, oldest first; outbox holds one
	// call of tellNext for each.
	pending []Event
	outbox  outbox.Queue
	closed  bool
}

// instance is one watched `_meshcop` or `_trel` instance name.
type instance struct {
	source Source
	xa     string // the entry it contributed to, "" before one
	target string // the key of its SRV target in Registry.targets, "" without one
	seen   uint64 // when it was first watched (Registry.seq)
}

// target is one watched SRV target and how many instances name it.
type target struct {
	stop func()
	refs int
}

// watcher is what the registry needs of a DNS-SD cache: *discovery.Names.
//
// The registry calls Host, WatchHost and the stop of a WatchHost with its
// lock held. The cache calls back with no lock of its own held and one
// callback at a time, and the registry makes those calls in such a callback
// only: what they cause is told after it, never inside it. Close, which any
// goroutine may call, stops the watches after it released the lock.
type watcher interface {
	Watch(suffixes []string, fn func(discovery.NameState)) (stop func())
	Host(host string) discovery.HostState
	WatchHost(host string, fn func(discovery.HostState)) (stop func())
}

// New starts a registry on names: it watches the border routers'
// instances and asks the LAN once for both service types, as matter.js's
// start does (packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:121-136
// at 2fc8945be). The cache must admit the two types — client/discovery
// admits them by default.
func New(names *discovery.Names, cfg Config) *Registry {
	r := newRegistry(names, cfg)
	for _, t := range []string{meshcopType, trelType} {
		names.Solicitor().Solicit(discovery.Solicitation{Name: names.Get(t), RecordTypes: []mdns.DNSType{mdns.DNSTypePTR}})
	}
	return r
}

func newRegistry(w watcher, cfg Config) *Registry {
	r := &Registry{
		clk: clock.Or(cfg.Clock), log: cfg.Logger, names: w,
		instances: map[string]*instance{},
		targets:   map[string]*target{},
		evicted:   map[string]uint64{},
	}
	if r.log == nil {
		r.log = slog.Default()
	}
	r.stop = w.Watch([]string{meshcopSuffix, trelSuffix}, r.observe)
	return r
}

// Close stops watching and clears the registry; no observer is called
// once it returned — an observer call that had already begun is not
// waited for. It is idempotent, and a no-op on a nil *Registry (the
// controller's when its registry is disabled).
func (r *Registry) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.entries.Clear()
	clear(r.instances)
	targets := r.targets
	r.targets = nil
	r.pending = nil
	r.outbox.Close()
	r.mu.Unlock()
	r.stop()
	for _, t := range targets {
		t.stop()
	}
}

// List is every entry in the order it was first seen, after pruning the
// stale ones; nil on a nil *Registry (the controller's when its registry
// is disabled). Mirrors matter.js BorderRouterRegistry.ts:170-173.
func (r *Registry) List() []Entry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.pruneLocked()
	out := make([]Entry, 0, r.entries.Len())
	for e := range r.entries.Values() {
		out = append(out, e.clone())
	}
	r.mu.Unlock()
	r.outbox.Deliver(false)
	return out
}

// Get is the entry of extAddress, matched ignoring case, after pruning
// the stale ones; not found on a nil *Registry (the controller's when its
// registry is disabled). Mirrors matter.js BorderRouterRegistry.ts:175-179.
func (r *Registry) Get(extAddress string) (Entry, bool) {
	if r == nil {
		return Entry{}, false
	}
	r.mu.Lock()
	r.pruneLocked()
	e, ok := r.entries.Get(strings.ToUpper(extAddress))
	var out Entry
	if ok {
		out = e.clone()
	}
	r.mu.Unlock()
	r.outbox.Deliver(false)
	return out, ok
}

// OnChange calls fn with every event until the returned function is
// called. fn runs one call at a time, on the goroutine that caused the
// event — the one that delivers the DNS-SD cache's callbacks for an
// instance, a caller of List or Get for a prune — or on one that is telling
// already. It may call the registry and the DNS-SD cache, and must not
// block; it must not close the cache or the controller that owns it, whose
// Close waits for the callback in progress ([discovery.Names]). A panic in
// it is logged and keeps the event from no one else. On a nil *Registry (the controller's when its registry is
// disabled) fn is never called and unsubscribe is a no-op.
func (r *Registry) OnChange(fn func(Event)) (unsubscribe func()) {
	if r == nil || fn == nil {
		return func() {}
	}
	return r.observers.Add(func(e Event) {
		// Close may have run while an earlier observer was called: nobody
		// is told after it.
		if !r.isClosed() {
			fn(e)
		}
	})
}

func (r *Registry) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// emitLocked queues an event for delivery. An update of an entry whose
// last queued event is its Added or Updated replaces that event's entry
// instead of queueing another: while one delivery runs, every other
// observation only queues, and each observation of a known instance is
// an update, so without it the queue grows with the observations rather
// than with the entries.
func (r *Registry) emitLocked(kind EventKind, e *Entry) {
	if r.observers.Len() == 0 {
		return
	}
	if kind == EventUpdated {
		for i := len(r.pending) - 1; i >= 0; i-- {
			if r.pending[i].Entry.ExtAddress != e.ExtAddress {
				continue
			}
			if r.pending[i].Kind != EventRemoved {
				r.pending[i].Entry = e.clone()
				return
			}
			break
		}
	}
	r.pending = append(r.pending, Event{Kind: kind, Entry: e.clone()})
	r.outbox.Add(r.tellNext)
}

// tellNext tells the observers the oldest queued event, as it stands by
// then ([Registry.emitLocked]); nothing when the registry closed meanwhile.
func (r *Registry) tellNext() {
	r.mu.Lock()
	if len(r.pending) == 0 {
		r.mu.Unlock()
		return
	}
	ev := r.pending[0]
	r.pending = r.pending[1:]
	r.mu.Unlock()
	r.observers.Emit(r.log, "matter.thread.brdiscovery.observer_panic", "border_router", ev)
}

// pruneLocked drops every entry no instance carries whose LastSeen is
// older than [StaleRetention]. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:181-193
// (#pruneExpired) at 2fc8945be.
func (r *Registry) pruneLocked() {
	cutoff := r.clk.Now().Add(-StaleRetention)
	for xa, e := range r.entries.All() {
		if len(e.Sources) == 0 && e.LastSeen.Before(cutoff) {
			r.removeLocked(xa)
		}
	}
}

// removeLocked deletes an entry and tells the observers.
func (r *Registry) removeLocked(xa string) {
	if e, ok := r.entries.Delete(xa); ok {
		r.emitLocked(EventRemoved, e)
	}
}

// observe is the cache's report of one instance.
func (r *Registry) observe(st discovery.NameState) {
	r.mu.Lock()
	if !r.closed {
		r.observeLocked(st)
	}
	r.mu.Unlock()
	r.outbox.Deliver(false)
}

func (r *Registry) observeLocked(st discovery.NameState) {
	key := strings.ToLower(st.QName)
	source := SourceMeshCoP
	if strings.HasSuffix(key, trelSuffix) {
		source = SourceTREL
	}
	if !st.Discovered {
		r.goneLocked(key, source)
		return
	}
	if _, gone := r.evicted[key]; gone {
		return
	}
	inst, known := r.instances[key]
	if !known {
		// A newly discovered instance. Mirrors matter.js
		// BorderRouterRegistry.ts:204-240 (#onDiscovered).
		r.pruneLocked()
		for len(r.instances) >= maxInstances {
			if !r.evictOldestPendingLocked() && !r.evictOldestLocked() {
				break
			}
		}
		r.seq++
		inst = &instance{source: source, seen: r.seq}
		r.instances[key] = inst
	}
	r.upsertLocked(st, inst)
}

// goneLocked is an instance whose last record went: its source no longer
// carries the entry, which keeps its fields and its LastSeen, and its SRV
// target is no longer watched for it. Mirrors
// matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:269-304
// (#onInstanceChanged) at 2fc8945be.
func (r *Registry) goneLocked(key string, source Source) {
	delete(r.evicted, key)
	inst, ok := r.instances[key]
	if !ok {
		return
	}
	delete(r.instances, key)
	r.releaseTargetLocked(inst)
	if e, ok := r.entries.Get(inst.xa); ok && inst.xa != "" {
		e.Sources = slices.DeleteFunc(e.Sources, func(s Source) bool { return s == source })
	}
}

// targetChanged is the cache's report of a watched SRV target: every entry
// with that host name takes its addresses, and is told as updated with its
// LastSeen unmoved. A target without addresses changes nothing, so an entry
// keeps the last ones known. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:306-327
// (#onTargetChanged) at 2fc8945be.
func (r *Registry) targetChanged(st discovery.HostState) {
	r.mu.Lock()
	if addresses := sortAddresses(st.Addresses); !r.closed && len(addresses) > 0 {
		for e := range r.entries.Values() {
			if strings.EqualFold(e.HostName, st.Host) {
				e.Addresses = addresses
				r.emitLocked(EventUpdated, e)
			}
		}
	}
	r.mu.Unlock()
	r.outbox.Deliver(false)
}

// upsertLocked parses an instance into its entry. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:329-476
// (#parseAndUpsert) at 2fc8945be: the key from xa (8 bytes) or a TREL
// instance's name (:335-346); xp (8 bytes), the SRV target and its addresses
// from the meshcop instance once one contributed (:391-414); the SRV port by
// source (:417, :448); the other TXT fields from a meshcop instance only
// (:416-446), the binary ones of fixed length refused at any other; meshcop
// listed before trel (:451-457); LastSeen now (:458).
func (r *Registry) upsertLocked(st discovery.NameState, inst *instance) {
	xa := rawHex(st.Parameters, "xa", 8)
	if xa == "" && inst.source == SourceTREL {
		xa = xaOfTrelInstance(st.QName)
	}
	if xa == "" {
		r.log.Debug("brdiscovery: instance without a valid xa skipped", "qname", st.QName, "source", string(inst.source))
		return
	}
	var addresses []netip.Addr
	srv, hasSRV := srvOf(st)
	if hasSRV {
		// Watched before it is read: a change after the read is told.
		r.attachTargetLocked(inst, srv.Target)
		addresses = sortAddresses(r.names.Host(srv.Target).Addresses)
	} else {
		r.releaseTargetLocked(inst)
	}
	e, existing := r.entries.Get(xa)
	if !existing {
		e = &Entry{ExtAddress: xa}
	}
	canOverwrite := inst.source == SourceMeshCoP || !slices.Contains(e.Sources, SourceMeshCoP)
	if xp := rawHex(st.Parameters, "xp", 8); xp != "" && canOverwrite {
		e.ExtPanID = xp
	}
	if hasSRV && canOverwrite {
		previous := e.HostName
		e.HostName = srv.Target
		if inst.source == SourceMeshCoP && previous != "" && !strings.EqualFold(previous, srv.Target) {
			r.repointTrelTargetLocked(xa, previous, srv.Target)
		}
	}
	if len(addresses) > 0 && canOverwrite {
		e.Addresses = addresses
	}
	switch inst.source {
	case SourceMeshCoP:
		if hasSRV {
			e.MeshCoPPort = srv.Port
		}
		e.setMeshCoP(st.Parameters)
	case SourceTREL:
		if hasSRV {
			e.TRELPort = srv.Port
		}
	}
	if !slices.Contains(e.Sources, inst.source) {
		if inst.source == SourceMeshCoP {
			e.Sources = append([]Source{inst.source}, e.Sources...)
		} else {
			e.Sources = append(e.Sources, inst.source)
		}
	}
	e.LastSeen = r.clk.Now()
	if existing {
		r.emitLocked(EventUpdated, e)
	} else {
		if r.entries.Len() >= maxEntries {
			r.evictOldestLocked()
		}
		r.entries.Set(xa, e)
		r.emitLocked(EventAdded, e)
	}
	// An instance whose xa changed is repointed without its source leaving
	// the previous entry, so that entry keeps the source (and is never
	// pruned as stale) until it is evicted. Mirrors matter.js
	// BorderRouterRegistry.ts:470-472 (tracking.xaKey = xaKey) at 2fc8945be.
	inst.xa = xa
}

// setMeshCoP takes the TXT fields of a meshcop instance; one it does not
// state, or states with a wrong length, stays as it is. The border-agent id
// has no fixed length. Mirrors matter.js BorderRouterRegistry.ts:418-446 at
// 2fc8945be.
func (e *Entry) setMeshCoP(p discovery.Parameters) {
	for key, field := range map[string]*string{
		"nn": &e.NetworkName, "vn": &e.VendorName, "mn": &e.ModelName,
		"tv": &e.ThreadVersion, "sv": &e.SoftwareVersion, "rv": &e.RecordVersion, "dn": &e.DomainName,
	} {
		if v, ok := p.Get(key); ok {
			*field = v
		}
	}
	setHex := func(field *string, v string) {
		if v != "" {
			*field = v
		}
	}
	setHex(&e.BorderAgentID, cmp.Or(rawHex(p, "ai", 0), rawHex(p, "dd", 0)))
	setHex(&e.StateBitmap, rawHex(p, "sb", 4))
	setHex(&e.ActiveTimestamp, rawHex(p, "at", 8))
	setHex(&e.PartitionID, rawHex(p, "pt", 4))
}

// srvOf is the instance's SRV record.
func srvOf(st discovery.NameState) (mdns.DNSSRV, bool) {
	for i := range st.Records {
		if st.Records[i].Type == mdns.DNSTypeSRV {
			return st.Records[i].SRV, true
		}
	}
	return mdns.DNSSRV{}, false
}

// sortAddresses is addresses without duplicates in the order of
// [Entry].Addresses. The classes are those of matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:489-516
// (#sortAddresses) at 2fc8945be; the order inside one is numeric
// (notes/parity/by_design.md BD-Thread-BRAddressOrder).
func sortAddresses(addresses []netip.Addr) []netip.Addr {
	out := slices.Clone(addresses)
	slices.SortFunc(out, func(a, b netip.Addr) int {
		return cmp.Or(cmp.Compare(addressClass(a), addressClass(b)), a.Compare(b))
	})
	return slices.Compact(out)
}

func addressClass(a netip.Addr) int {
	b := a.As16()
	switch {
	case a.Is4():
		return 0
	case b[0]>>5 == 1: // 2000::/3
		return 1
	case b[0]>>1 == 0xFC>>1: // fc00::/7
		return 2
	case b[0] == 0xFE && b[1] == 0x80:
		return 3
	}
	return 4
}

// attachTargetLocked has the instance's SRV target watched, in place of the
// one it named before; instances that name one host share its watch. Mirrors
// matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:518-543
// (#attachTargetObserver) at 2fc8945be.
func (r *Registry) attachTargetLocked(inst *instance, host string) {
	key := strings.ToLower(host)
	if inst.target == key {
		return
	}
	r.releaseTargetLocked(inst)
	t := r.targets[key]
	if t == nil {
		t = &target{stop: r.names.WatchHost(host, r.targetChanged)}
		r.targets[key] = t
	}
	t.refs++
	inst.target = key
}

// repointTrelTargetLocked moves the TREL instances of xa that name the host
// previous to the host a meshcop instance now states. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:545-553
// (#repointTrelTargetForXa) at 2fc8945be.
func (r *Registry) repointTrelTargetLocked(xa, previous, host string) {
	for _, inst := range r.instances {
		if inst.xa == xa && inst.source == SourceTREL && strings.EqualFold(inst.target, previous) {
			r.attachTargetLocked(inst, host)
		}
	}
}

// releaseTargetLocked ends the instance's part in the watch of its SRV
// target, and the watch with the last part. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:555-562
// (#releaseTarget) at 2fc8945be.
func (r *Registry) releaseTargetLocked(inst *instance) {
	t := r.targets[inst.target]
	if t == nil {
		return
	}
	t.refs--
	if t.refs == 0 {
		delete(r.targets, inst.target)
		t.stop()
	}
	inst.target = ""
}

// evictOldestLocked removes the oldest stale entry, else the oldest live
// one, and ignores its instances until they go and come back. Mirrors
// matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:565-610
// (#evictOldest) at 2fc8945be, where the evicted entry's instance observers
// are released.
func (r *Registry) evictOldestLocked() bool {
	var stale, live string
	var staleSeen, liveSeen time.Time
	for xa, e := range r.entries.All() {
		if len(e.Sources) == 0 {
			if stale == "" || e.LastSeen.Before(staleSeen) {
				stale, staleSeen = xa, e.LastSeen
			}
		} else if live == "" || e.LastSeen.Before(liveSeen) {
			live, liveSeen = xa, e.LastSeen
		}
	}
	victim := stale
	if victim == "" {
		victim = live
	}
	if victim == "" {
		return false
	}
	r.removeLocked(victim)
	for key, inst := range r.instances {
		if inst.xa == victim {
			delete(r.instances, key)
			r.releaseTargetLocked(inst)
			r.tombstoneLocked(key)
		}
	}
	return true
}

// evictOldestPendingLocked stops watching the instance without a valid xa
// that was watched first; false when every instance has one. A later
// observation of it is a new instance.
func (r *Registry) evictOldestPendingLocked() bool {
	var oldest string
	var seen uint64
	for key, inst := range r.instances {
		if inst.xa == "" && (oldest == "" || inst.seen < seen) {
			oldest, seen = key, inst.seen
		}
	}
	if oldest == "" {
		return false
	}
	r.releaseTargetLocked(r.instances[oldest])
	delete(r.instances, oldest)
	return true
}

// tombstoneLocked ignores the instance key until its last record goes; the
// tombstones are bounded by maxInstances, the oldest dropped first — a
// dropped one's next observation is a new instance.
func (r *Registry) tombstoneLocked(key string) {
	r.seq++
	r.evicted[key] = r.seq
	for len(r.evicted) > maxInstances {
		var oldest string
		var at uint64
		for k, s := range r.evicted {
			if oldest == "" || s < at {
				oldest, at = k, s
			}
		}
		delete(r.evicted, oldest)
	}
}

// rawHex is key's raw TXT bytes as upper-case hex, "" when absent, empty
// or not n bytes long; n 0 takes any length. Mirrors matter.js
// packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:630-634
// (rawHex) at 2fc8945be.
func rawHex(p discovery.Parameters, key string, n int) string {
	b, ok := p.Raw(key)
	if !ok || len(b) == 0 || n != 0 && len(b) != n {
		return ""
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

// xaOfTrelInstance is the extended address a TREL instance's name states:
// its first label when that is 16 hex digits, upper-cased. Mirrors
// matter.js packages/thread-br-client/src/discovery/BorderRouterRegistry.ts:642-647
// (deriveXaFromTrelInstance) at 2fc8945be.
func xaOfTrelInstance(qname string) string {
	label, _, _ := strings.Cut(qname, ".")
	if len(label) != 16 {
		return ""
	}
	if _, err := hex.DecodeString(label); err != nil {
		return ""
	}
	return strings.ToUpper(label)
}
