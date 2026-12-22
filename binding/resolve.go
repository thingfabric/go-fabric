// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package binding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Everything in this file runs on the worker goroutine.

// recordLocked returns (creating) the record of a source endpoint —
// matter.js #record (BindingManager.ts:109-117). Called with stateMu held.
func (m *Manager) recordLocked(source datatype.EndpointNumber) *record {
	rec := m.records[source]
	if rec == nil {
		rec = &record{pending: map[string]*pendingEntry{}, dormant: map[string]*item{}}
		m.records[source] = rec
	}
	return rec
}

// forgetIfEmptyLocked drops an empty record (#forgetIfEmpty, BindingManager.ts:143-147).
// Called with stateMu held.
func (m *Manager) forgetIfEmptyLocked(source datatype.EndpointNumber) {
	if rec := m.records[source]; rec != nil && rec.empty() {
		delete(m.records, source)
	}
}

func (m *Manager) entryAttrs(it *item) []any {
	e := it.entry
	return []any{
		slog.Int("source_endpoint", int(it.source)), slog.Int("fabric_index", int(e.FabricIndex)),
		slog.Uint64("node_id", uint64(valueOf(e.Node))), slog.Int("group_id", int(valueOf(e.Group))),
		slog.Int("endpoint", int(valueOf(e.Endpoint))), slog.Uint64("cluster", uint64(valueOf(e.Cluster))),
	}
}

// drop warns that an entry is ignored, with matter.js's reason.
func (m *Manager) drop(reason string, it *item, extra ...any) {
	m.log.Warn("binding.entry.ignored", append(append([]any{slog.String("reason", reason)}, m.entryAttrs(it)...), extra...)...)
}

func (m *Manager) info(msg, reason string, it *item, extra ...any) {
	m.log.Info(msg, append(append([]any{slog.String("reason", reason)}, m.entryAttrs(it)...), extra...)...)
}

// resolveAndEmit resolves one entry and emits established for it, or
// drops it with a warning, or leaves it waiting — matter.js
// #resolveAndEmit (BindingManager.ts:239-337), in its order.
func (m *Manager) resolveAndEmit(it *item) {
	clients, isOurNode, ok := m.admit(it)
	if !ok || m.parkUnlessListened(it) { // BindingManager.ts:287-289
		return
	}
	e := it.entry
	topo := m.cfg.Topology
	res := Resolution{Entry: e, SourceEndpoint: it.source, Clients: clients}
	switch {
	case e.Group != nil: // BindingManager.ts:292-305
		if !topo.HasGroupKey(e.FabricIndex, valueOf(e.Group)) {
			m.info("binding.group.waiting", reasonGroupWaitsForKey, it)
			return
		}
		target, ok := m.resolveGroup(it)
		if !ok {
			return
		}
		res.Kind, res.Group, res.Endpoint = KindGroup, target, it.source
		// An unregister or a withdrawn key may have come in meanwhile
		// (BindingManager.ts:332-335).
		if !m.isRegisteredGroup(it) || !topo.HasGroupKey(e.FabricIndex, valueOf(e.Group)) {
			return
		}
		m.emitEstablished(it, res)
	case isOurNode: // BindingManager.ts:306-311
		res.Kind, res.Endpoint = KindServer, valueOf(e.Endpoint)
		m.emitEstablished(it, res)
	default: // BindingManager.ts:313-329
		if m.cfg.Peers == nil {
			m.drop(reasonClientStackDisabled, it)
			return
		}
		addr := exchange.PeerAddress{FabricIndex: e.FabricIndex, NodeID: valueOf(e.Node)}
		// Has then For are two calls — client/peer.Set offers no atomic
		// "for, and did you create it": a host that adds the node's peer
		// between them has it counted as the manager's, whose release then
		// stops a connection process the host may have started. Narrow,
		// and the peer and its sessions stay (decision 221).
		set, tracks := m.cfg.Peers.(peerSet)
		creates := tracks && !set.Has(addr)
		p, err := m.cfg.Peers.For(addr)
		if err != nil || p == nil {
			if err == nil {
				err = fmt.Errorf("binding: no peer for %d:%d", e.FabricIndex, valueOf(e.Node))
			}
			m.drop(reasonClientPeerFailed, it, slog.Any("err", err))
			return
		}
		m.trackCreated(addr, p, creates)
		res.Kind, res.Peer, res.Endpoint = KindClient, p, valueOf(e.Endpoint)
		res.Interaction = interaction.ForPeer(p, m.cfg.Interaction)
		m.establishClientKind(it, res)
	}
}

// admit holds an entry to the checks before its resolution and drops it
// with matter.js's reason where one fails (BindingManager.ts:242-285): it
// returns the clients the entry directs and whether it names our own
// node.
func (m *Manager) admit(it *item) (clients []datatype.ClusterID, isOurNode, ok bool) {
	e := it.entry
	topo := m.cfg.Topology
	hasNode, hasGroup := e.Node != nil, e.Group != nil
	if hasNode == hasGroup { // BindingManager.ts:242-247
		m.drop(reasonNodeXorGroup, it)
		return nil, false, false
	}
	clients, unbindable := selectClientClusters(topo.ClientClusters(it.source), e) // BindingManager.ts:249-256
	if len(clients) == 0 {
		m.drop(ignoredEntryReason(it.source, valueOf(e.Cluster), e.Cluster != nil, unbindable), it)
		return nil, false, false
	}
	ourID, fabricKnown := topo.NodeID(e.FabricIndex)
	isOurNode = hasNode && fabricKnown && ourID == valueOf(e.Node) // BindingManager.ts:258, :629-634
	switch {
	case hasGroup: // BindingManager.ts:259-266
		if !fabricKnown {
			m.drop(reasonGroupFabricUnknown, it)
			return nil, false, false
		}
		if !m.isRegisteredGroup(it) {
			return nil, false, false
		}
	case isOurNode: // BindingManager.ts:267-281
		if e.Endpoint == nil || !topo.HasEndpoint(valueOf(e.Endpoint)) {
			m.drop(reasonSelfNoEndpoint, it)
			return nil, false, false
		}
		if e.Cluster != nil && !topo.HasServer(valueOf(e.Endpoint), valueOf(e.Cluster)) {
			m.drop(reasonSelfNoServer, it)
			return nil, false, false
		}
	case e.Endpoint == nil: // BindingManager.ts:282-285
		m.drop(reasonClientNoEndpoint, it)
		return nil, false, false
	}
	return clients, isOurNode, true
}

// selectClientClusters are the declared clients an entry directs: those
// of the cluster the entry names, or all without one, split into the
// bindable ones and those left out as not bindable — matter.js
// #selectClientClusters (BindingManager.ts:540-561).
func selectClientClusters(declared []datatype.ClusterID, e bindingdef.TargetStruct) (clients, unbindable []datatype.ClusterID) {
	for _, c := range declared {
		if e.Cluster != nil && c != valueOf(e.Cluster) {
			continue
		}
		if schema.ClusterBindable(c) {
			clients = append(clients, c)
		} else {
			unbindable = append(unbindable, c)
		}
	}
	return clients, unbindable
}

// observed reports whether something observes established.
func (m *Manager) observed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.established) > 0
}

// parkUnlessListened makes an entry dormant if established has no observer;
// then no peer is registered and no CASE session opened. It reports whether it
// parked the entry — matter.js #parkUnlessListened
// (BindingManager.ts:369-408), the info logged once per entry.
func (m *Manager) parkUnlessListened(it *item) bool {
	if m.observed() {
		return false
	}
	m.stateMu.Lock()
	rec := m.recordLocked(it.source)
	_, known := rec.dormant[it.key]
	rec.dormant[it.key] = it
	m.stateMu.Unlock()
	if !known {
		m.info("binding.entry.dormant", reasonDormant, it)
	}
	return true
}

// wakeAll resolves every dormant entry once something observes
// established, in the order they were registered. matter.js wakes the
// record whose event got its observer, its entries started together
// (#wake, BindingManager.ts:410-422); here one observer hears every
// record, one entry after the other.
func (m *Manager) wakeAll() {
	m.stateMu.Lock()
	var items []*item
	for ep, rec := range m.records {
		for _, it := range rec.dormant {
			items = append(items, it)
		}
		clear(rec.dormant)
		m.forgetIfEmptyLocked(ep)
	}
	m.stateMu.Unlock()
	slices.SortFunc(items, func(a, b *item) int {
		switch {
		case a.seq < b.seq:
			return -1
		case a.seq > b.seq:
			return 1
		default:
			return 0
		}
	})
	for _, it := range items {
		m.resolveAndEmit(it)
	}
}

// clearDormant forgets a dormant entry (#clearDormant, BindingManager.ts:424-434).
func (m *Manager) clearDormant(source datatype.EndpointNumber, key string) bool {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	rec := m.records[source]
	if rec == nil {
		return false
	}
	if _, ok := rec.dormant[key]; !ok {
		return false
	}
	delete(rec.dormant, key)
	m.forgetIfEmptyLocked(source)
	return true
}

// errNoGroupSender and errNoGroupTarget are the reasons a group entry
// is dropped without an error of the sender's: the node has none, or it
// answered no target.
var (
	errNoGroupSender = errors.New("binding: the node has no group sender")
	errNoGroupTarget = errors.New("binding: no group sender")
)

// resolveGroup is a group entry's sender — matter.js #resolveGroup
// (BindingManager.ts:436-458).
func (m *Manager) resolveGroup(it *item) (GroupTarget, bool) {
	if m.cfg.Groups == nil {
		m.drop(reasonGroupPeerFailed, it, slog.Any("err", errNoGroupSender))
		return nil, false
	}
	target, err := m.cfg.Groups.Sender(m.life, it.entry.FabricIndex, valueOf(it.entry.Group))
	if err != nil || target == nil {
		if err == nil {
			err = errNoGroupTarget
		}
		m.drop(reasonGroupPeerFailed, it, slog.Any("err", err))
		return nil, false
	}
	return target, true
}

// isRegisteredGroup reports whether it is its server's registered group
// entry and not yet established — matter.js #isRegisteredGroup
// (BindingManager.ts:528-532). The registration is the one of the time of
// the call, so an unregister or a disposal that came in while the entry
// resolved makes it false.
func (m *Manager) isRegisteredGroup(it *item) bool {
	m.mu.Lock()
	registered := m.registered[regKey{source: it.source, key: it.key}] == it
	m.mu.Unlock()
	if !registered {
		return false
	}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	rec := m.records[it.source]
	return rec == nil || !rec.established.Has(it.key)
}

// recheckGroups resolves the registered group entries of a fabric whose
// group now holds a key; an established one stays — matter.js
// #recheckGroups (BindingManager.ts:506-525).
func (m *Manager) recheckGroups(fabricIndex datatype.FabricIndex) {
	m.mu.Lock()
	var items []*item
	for _, it := range m.registered {
		if it.entry.FabricIndex == fabricIndex {
			items = append(items, it)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(items, func(a, b *item) int {
		if a.source != b.source {
			return int(a.source) - int(b.source)
		}
		return strings.Compare(a.key, b.key)
	})
	for _, it := range items {
		if m.isRegisteredGroup(it) && m.cfg.Topology.HasGroupKey(fabricIndex, valueOf(it.entry.Group)) {
			m.resolveAndEmit(it)
		}
	}
}

// establishClientKind connects to the bound peer in the background and
// emits established once it has a session — matter.js
// #establishClientKind (BindingManager.ts:569-611), the peer's session
// standing in for the client node's lifecycle.online: immediately when it
// has one, else on the next SessionAdded.
func (m *Manager) establishClientKind(it *item, res Resolution) {
	p := res.Peer
	m.info("binding.peer.connecting", reasonInitiatingCASE, it)
	// A peer the manager did not create connects on the manager's
	// lifetime, in a period no release ends.
	period := &bindingPeriod{ctx: m.life}
	m.stateMu.Lock()
	addr := exchange.PeerAddress{FabricIndex: it.entry.FabricIndex, NodeID: valueOf(it.entry.Node)}
	if c := m.created[addr]; c != nil && c.peer == p && c.period != nil {
		period = c.period
	}
	// Counted on the worker, before the release can look: the release
	// waits for this call (releaseUnbound).
	period.calls.Add(1)
	m.stateMu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if err := period.connect(m.link, p); err != nil {
			m.log.Debug("binding.peer.connect_failed", append([]any{slog.Any("err", err)}, m.entryAttrs(it)...)...)
		}
	}()

	pe := &pendingEntry{peer: p}
	online := func() { m.post(func() { m.onClientOnline(it, res, pe) }) }
	m.stateMu.Lock()
	rec := m.recordLocked(it.source)
	prev := rec.pending[it.key]
	rec.pending[it.key] = pe
	m.stateMu.Unlock()
	if prev != nil && prev.cancel != nil {
		prev.cancel()
	}
	pe.cancel = m.link.observe(p, online)
	if m.link.hasSession(p) {
		online()
	}
}

// onClientOnline emits established for a pending client entry whose peer
// has a session, unless the entry was unregistered or replaced meanwhile.
func (m *Manager) onClientOnline(it *item, res Resolution, pe *pendingEntry) {
	if !m.clearPending(it.source, it.key, pe) {
		return
	}
	m.emitEstablished(it, res)
}

// clearPending cancels a pending client entry — matter.js #clearPending
// (BindingManager.ts:613-627); with only set, only that one.
func (m *Manager) clearPending(source datatype.EndpointNumber, key string, only *pendingEntry) bool {
	m.stateMu.Lock()
	rec := m.records[source]
	if rec == nil {
		m.stateMu.Unlock()
		return false
	}
	pe := rec.pending[key]
	if pe == nil || (only != nil && pe != only) {
		m.stateMu.Unlock()
		return false
	}
	delete(rec.pending, key)
	m.forgetIfEmptyLocked(source)
	m.stateMu.Unlock()
	if pe.cancel != nil {
		pe.cancel()
	}
	return true
}

// emitEstablished keeps the resolution and tells the observers of established,
// or, if the last of them has gone, makes the entry dormant once more —
// matter.js #emitEstablished (BindingManager.ts:339-367).
func (m *Manager) emitEstablished(it *item, res Resolution) {
	if m.parkUnlessListened(it) {
		return
	}
	m.stateMu.Lock()
	rec := m.recordLocked(it.source)
	rec.established.Set(it.key, res)
	m.stateMu.Unlock()
	m.log.Debug("binding.established", append([]any{slog.String("reason", reasonEstablished), slog.String("kind", res.Kind.String())}, m.entryAttrs(it)...)...)
	m.mu.Lock()
	hs := slices.Clone(m.established)
	m.mu.Unlock()
	for _, h := range hs {
		m.call(h, res, reasonEstablishedFailed, it, slog.LevelWarn)
	}
}

// dropEstablished ends an established entry, with removed as its event
// (#dropEstablished, BindingManager.ts:149-189).
func (m *Manager) dropEstablished(source datatype.EndpointNumber, key string) {
	m.stateMu.Lock()
	rec := m.records[source]
	if rec == nil {
		m.stateMu.Unlock()
		return
	}
	res, ok := rec.established.Delete(key)
	if !ok {
		m.stateMu.Unlock()
		return
	}
	m.forgetIfEmptyLocked(source)
	m.stateMu.Unlock()
	m.emitRemoved(res, slog.LevelWarn)
}

// emitRemoved emits removed for one resolution.
func (m *Manager) emitRemoved(res Resolution, failLevel slog.Level) {
	it := &item{source: res.SourceEndpoint, entry: res.Entry}
	m.log.Debug("binding.removed", append([]any{slog.String("reason", reasonRemoved), slog.String("kind", res.Kind.String())}, m.entryAttrs(it)...)...)
	m.mu.Lock()
	hs := slices.Clone(m.removed)
	m.mu.Unlock()
	for _, h := range hs {
		m.call(h, res, reasonRemovedFailed, it, failLevel)
	}
}

// call runs one handler; a panic is logged with reason, not raised —
// matter.js catches a handler's error and logs it (BindingManager.ts:358-366, :180-188).
func (m *Manager) call(h *handler, res Resolution, reason string, it *item, level slog.Level) {
	defer func() {
		if r := recover(); r != nil {
			m.log.Log(m.life, level, "binding.handler.failed",
				append([]any{slog.String("reason", reason), slog.String("kind", res.Kind.String()), slog.Any("panic", r)}, m.entryAttrs(it)...)...)
		}
	}()
	h.fn(res)
}

// disposeServer forgets a source endpoint's entries and emits removed for
// each established one, in the order they were established — matter.js
// disposeServer (BindingManager.ts:191-228), whose handler failures log as
// errors.
func (m *Manager) disposeServer(source datatype.EndpointNumber) {
	m.stateMu.Lock()
	rec := m.records[source]
	if rec == nil {
		m.stateMu.Unlock()
		return
	}
	delete(m.records, source)
	snapshot := slices.Collect(rec.established.Values())
	pendings := make([]*pendingEntry, 0, len(rec.pending))
	for _, pe := range rec.pending {
		pendings = append(pendings, pe)
	}
	m.stateMu.Unlock()
	for _, pe := range pendings {
		if pe.cancel != nil {
			pe.cancel()
		}
	}
	for _, res := range snapshot {
		m.emitRemoved(res, slog.LevelError)
	}
}

// trackCreated records p as the manager's when the set held no peer for
// addr before (creates), and opens a binding period for a recorded peer
// that has none, after the previous period's release. A record whose peer
// is no longer the set's (another peer at addr) is dropped, and its open
// period ended: the set closed that peer, and nothing else would end the
// period's context before the manager's (R2-P6-bound-2104).
func (m *Manager) trackCreated(addr exchange.PeerAddress, p *peer.Peer, creates bool) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	rec := m.created[addr]
	if rec != nil && rec.peer != p {
		dropCreated(m.created, addr, rec)
		rec = nil
	}
	switch {
	case rec == nil && creates:
		rec = &createdPeer{peer: p}
		m.created[addr] = rec
	case rec == nil:
		return
	}
	if rec.period == nil {
		ctx, cancel := context.WithCancel(m.life)
		rec.period = &bindingPeriod{ctx: ctx, cancel: cancel, after: rec.released, released: make(chan struct{})}
	}
}

// dropCreated forgets the record of a peer the set no longer holds and
// ends its open period; the set closed the peer, so there is no process
// left to stop. The caller holds stateMu.
func dropCreated(created map[exchange.PeerAddress]*createdPeer, addr exchange.PeerAddress, rec *createdPeer) {
	if rec.period != nil {
		rec.period.cancel()
	}
	delete(created, addr)
}

// releaseUnbound ends the binding period of every peer the manager
// created whose node no pending or established entry names any more:
// the entries' Connect calls are ended and waited for, then the peer's
// connection process is stopped. The peer stays in the set and is never
// closed, its sessions with it — another holder may use the same peer
// (owner decision 221) — and its record stays, so a later entry for the
// node opens a new period and is released again; a record whose address
// the set no longer holds is dropped here. It runs on the worker
// after every task, so an entry that went — unregistered, its server
// detached, parked again — stops the connecting it started. Ahead of
// matter.js, whose BindingManager keeps the peer it made for an entry
// (BindingManager.ts:584-585, #clearPending :613-627 at effbe2151) with
// the connection process and the resolution that have no end of their
// own; the rule is this module's (review II, R2-P6-bound-2104, TM R3.4).
func (m *Manager) releaseUnbound() {
	m.stateMu.Lock()
	if len(m.created) == 0 {
		m.stateMu.Unlock()
		return
	}
	inUse := make(map[*peer.Peer]bool)
	for _, rec := range m.records {
		for _, pe := range rec.pending {
			inUse[pe.peer] = true
		}
		for res := range rec.established.Values() {
			if res.Peer != nil {
				inUse[res.Peer] = true
			}
		}
	}
	type end struct {
		peer   *peer.Peer
		period *bindingPeriod
	}
	ended := make(map[exchange.PeerAddress]end)
	addrs := make([]exchange.PeerAddress, 0, len(m.created))
	for addr, rec := range m.created {
		addrs = append(addrs, addr)
		if rec.period != nil && !inUse[rec.peer] {
			ended[addr] = end{rec.peer, rec.period}
			rec.released = rec.period.released
			rec.period = nil
		}
	}
	m.stateMu.Unlock()
	m.dropClosed(addrs)
	for addr, e := range ended {
		p, period := e.peer, e.period
		m.log.Debug("binding.peer.released", slog.Uint64("node_id", uint64(addr.NodeID)), slog.Int("fabric_index", int(addr.FabricIndex)))
		period.cancel()
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			// The period's Connect calls return on the cancel; one still
			// running would start the stopped process again.
			period.calls.Wait()
			m.link.release(m.unbound, p)
			close(period.released)
		}()
	}
}

// dropClosed drops the record of every address in addrs the set no longer
// holds: the peer was closed (a peer leaves client/peer.Set only so), and
// the record would otherwise keep it until the node is bound again
// (R2-P6-bound-2104). The set is asked outside stateMu; the records
// change only on the worker, where this runs.
func (m *Manager) dropClosed(addrs []exchange.PeerAddress) {
	set, ok := m.cfg.Peers.(peerSet)
	if !ok {
		return
	}
	var gone []exchange.PeerAddress
	for _, addr := range addrs {
		if !set.Has(addr) {
			gone = append(gone, addr)
		}
	}
	if len(gone) == 0 {
		return
	}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	for _, addr := range gone {
		if rec := m.created[addr]; rec != nil {
			dropCreated(m.created, addr, rec)
		}
	}
}

// peerLink is how the manager drives a peer: the peer's own methods,
// replaced in the package's tests.
type peerLink interface {
	connect(ctx context.Context, p *peer.Peer) error
	hasSession(p *peer.Peer) bool
	observe(p *peer.Peer, sessionAdded func()) (stop func())
	// release stops p's connection process; p stays in the set, its
	// sessions open (releaseUnbound).
	release(ctx context.Context, p *peer.Peer)
}

// realLink is [peerLink] over client/peer: PeerSet.for(addr).connect()
// (BindingManager.ts:584-585) and the peer's session set.
type realLink struct{}

func (realLink) connect(ctx context.Context, p *peer.Peer) error {
	_, err := p.Connect(ctx, peer.ConnectOptions{})
	return err
}

func (realLink) hasSession(p *peer.Peer) bool { return p.HasSession() }

func (realLink) release(ctx context.Context, p *peer.Peer) {
	p.Disconnect(ctx, nil)
}

func (realLink) observe(p *peer.Peer, sessionAdded func()) func() {
	return p.OnSessionAdded(func(*exchange.Session) { sessionAdded() })
}

// valueOf is the value of an optional entry field, its zero when absent.
func valueOf[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
