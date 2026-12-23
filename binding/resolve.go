// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package binding

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/peer"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// Everything in this file runs on the worker goroutine.

func (m *Manager) entryAttrs(it *item) []any {
	e := it.entry
	return []any{
		slog.Int("source_endpoint", int(it.source)), slog.Int("fabric_index", int(e.FabricIndex)),
		slog.Uint64("node_id", uint64(valueOf(e.Node))), slog.Int("group_id", int(valueOf(e.Group))),
		slog.Int("endpoint", int(valueOf(e.Endpoint))), slog.Uint64("cluster", uint64(valueOf(e.Cluster))),
	}
}

// drop warns that an entry is ignored, and why.
func (m *Manager) drop(reason string, it *item, extra ...any) {
	m.log.Warn("binding.entry.ignored", append(append([]any{slog.String("reason", reason)}, m.entryAttrs(it)...), extra...)...)
}

func (m *Manager) info(msg, reason string, it *item, extra ...any) {
	m.log.Info(msg, append(append([]any{slog.String("reason", reason)}, m.entryAttrs(it)...), extra...)...)
}

// resolveAndEmit resolves one entry: it is established, or waits — dormant,
// for a key of its group, for its peer's session — or is dropped with a
// warning. The order of the checks decides which of them an entry with
// several faults is warned of, and is matter.js's
// (packages/node/src/behaviors/binding/BindingManager.ts:239-337 at
// effbe2151).
func (m *Manager) resolveAndEmit(it *item) {
	clients, isOurNode, ok := m.admit(it)
	if !ok || m.parkUnlessListened(it) {
		return
	}
	e := it.entry
	topo := m.cfg.Topology
	res := Resolution{Entry: e, SourceEndpoint: it.source, Clients: clients}
	switch {
	case e.Group != nil:
		if !topo.HasGroupKey(e.FabricIndex, valueOf(e.Group)) {
			m.info("binding.group.waiting", reasonGroupWaitsForKey, it)
			return
		}
		target, ok := m.resolveGroup(it)
		if !ok {
			return
		}
		res.Kind, res.Group, res.Endpoint = KindGroup, target, it.source
		// An unregister or a withdrawn key may have come in meanwhile.
		if !m.isRegisteredGroup(it) || !topo.HasGroupKey(e.FabricIndex, valueOf(e.Group)) {
			return
		}
		m.emitEstablished(it, res)
	case isOurNode:
		res.Kind, res.Endpoint = KindServer, valueOf(e.Endpoint)
		m.emitEstablished(it, res)
	default:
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
// with the reason where one fails: it returns the clients the entry directs
// and whether it names our own node.
func (m *Manager) admit(it *item) (clients []datatype.ClusterID, isOurNode, ok bool) {
	e := it.entry
	topo := m.cfg.Topology
	hasNode, hasGroup := e.Node != nil, e.Group != nil
	if hasNode == hasGroup {
		m.drop(reasonNodeXorGroup, it)
		return nil, false, false
	}
	clients, unbindable := selectClientClusters(topo.ClientClusters(it.source), e)
	if len(clients) == 0 {
		m.drop(ignoredEntryReason(it.source, valueOf(e.Cluster), e.Cluster != nil, unbindable), it)
		return nil, false, false
	}
	ourID, fabricKnown := topo.NodeID(e.FabricIndex)
	isOurNode = hasNode && fabricKnown && ourID == valueOf(e.Node)
	switch {
	case hasGroup:
		if !fabricKnown {
			m.drop(reasonGroupFabricUnknown, it)
			return nil, false, false
		}
		if !m.isRegisteredGroup(it) {
			return nil, false, false
		}
	case isOurNode:
		if e.Endpoint == nil || !topo.HasEndpoint(valueOf(e.Endpoint)) {
			m.drop(reasonSelfNoEndpoint, it)
			return nil, false, false
		}
		if e.Cluster != nil && !topo.HasServer(valueOf(e.Endpoint), valueOf(e.Cluster)) {
			m.drop(reasonSelfNoServer, it)
			return nil, false, false
		}
	case e.Endpoint == nil:
		m.drop(reasonClientNoEndpoint, it)
		return nil, false, false
	}
	return clients, isOurNode, true
}

// selectClientClusters are the declared clients an entry directs — those of
// the cluster it names, all of them when it names none — apart from the
// ones no binding ever directs, which are returned beside them for the
// warning.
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

// parkUnlessListened leaves an entry dormant without an observer of
// established, so that a host without use for bindings pays for no peer and
// no CASE session (as matter.js does,
// packages/node/src/behaviors/binding/BindingManager.ts:369-408 at
// effbe2151). It reports whether the entry is dormant now, and logs that
// once per entry.
func (m *Manager) parkUnlessListened(it *item) bool {
	if m.observed() {
		return false
	}
	m.stateMu.Lock()
	was := m.table.put(it.source, it.key, tracked{state: dormant, item: it})
	m.stateMu.Unlock()
	if was.state != dormant {
		m.info("binding.entry.dormant", reasonDormant, it)
	}
	return true
}

// wakeAll resolves every dormant entry once something observes established,
// in the order they went dormant. One observer hears every source endpoint
// here, so all wake together, one entry after the other; matter.js has an
// observer per endpoint and wakes that endpoint's
// (packages/node/src/behaviors/binding/BindingManager.ts:410-422 at
// effbe2151).
func (m *Manager) wakeAll() {
	m.stateMu.Lock()
	items := m.table.takeDormant()
	m.stateMu.Unlock()
	for _, it := range items {
		m.resolveAndEmit(it)
	}
}

// errNoGroupSender and errNoGroupTarget are the reasons a group entry
// is dropped without an error of the sender's: the node has none, or it
// answered no target.
var (
	errNoGroupSender = errors.New("binding: the node has no group sender")
	errNoGroupTarget = errors.New("binding: no group sender")
)

// resolveGroup is the sender of a group entry; without one the entry is
// dropped.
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

// isRegisteredGroup reports whether it is the group entry registered under
// its key and not established yet. An unregister or a disposal shows here
// at once, also to an entry that is being resolved on the worker.
func (m *Manager) isRegisteredGroup(it *item) bool {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.table.awaitsGroup(it)
}

// recheckGroups resolves the registered group entries of a fabric whose
// group holds a key now. An established one stays as it is.
func (m *Manager) recheckGroups(fabricIndex datatype.FabricIndex) {
	m.stateMu.Lock()
	items := m.table.groupsOf(fabricIndex)
	m.stateMu.Unlock()
	for _, it := range items {
		if m.isRegisteredGroup(it) && m.cfg.Topology.HasGroupKey(fabricIndex, valueOf(it.entry.Group)) {
			m.resolveAndEmit(it)
		}
	}
}

// establishClientKind connects to the bound peer in the background and
// establishes the entry once the peer has a session: at once when it has
// one, else with the next one it gets. matter.js waits for the client node
// to come online (packages/node/src/behaviors/binding/BindingManager.ts:593-606
// at effbe2151), which it is while it has a session.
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

	wait := &sessionWait{peer: p}
	online := func() { m.post(func() { m.onClientOnline(it, res, wait) }) }
	m.stateMu.Lock()
	was := m.table.put(it.source, it.key, tracked{state: connecting, wait: wait})
	m.stateMu.Unlock()
	was.wait.stop()
	wait.cancel = m.link.observe(p, online)
	if m.link.hasSession(p) {
		online()
	}
}

// onClientOnline establishes a client entry whose peer has a session,
// unless the entry was unregistered or replaced meanwhile.
func (m *Manager) onClientOnline(it *item, res Resolution, wait *sessionWait) {
	m.stateMu.Lock()
	current := m.table.get(it.source, it.key).wait == wait
	if current {
		m.table.take(it.source, it.key)
	}
	m.stateMu.Unlock()
	if !current {
		return
	}
	wait.stop()
	m.emitEstablished(it, res)
}

// emitEstablished records a resolution and tells it to the observers. It
// parks the entry again when none is left: an observer may have gone since
// the entry began to resolve.
func (m *Manager) emitEstablished(it *item, res Resolution) {
	if m.parkUnlessListened(it) {
		return
	}
	m.stateMu.Lock()
	m.table.put(it.source, it.key, tracked{state: established, res: &res})
	m.stateMu.Unlock()
	m.log.Debug("binding.established", append([]any{slog.String("reason", reasonEstablished), slog.String("kind", res.Kind.String())}, m.entryAttrs(it)...)...)
	m.mu.Lock()
	hs := slices.Clone(m.established)
	m.mu.Unlock()
	for _, h := range hs {
		m.call(h, res, reasonEstablishedFailed, it, slog.LevelWarn)
	}
}

// forget drops the entry under key from its state: a wait for a session
// ends, and removed is emitted for an established entry.
func (m *Manager) forget(source datatype.EndpointNumber, key string) {
	m.stateMu.Lock()
	e := m.table.take(source, key)
	m.stateMu.Unlock()
	e.wait.stop()
	if e.state == established {
		m.emitRemoved(*e.res, slog.LevelWarn)
	}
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

// call runs one handler. A panic is logged with reason and goes no further:
// the next handler and the entry's state do not depend on it.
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
// the established ones, in the order they were established. A handler that
// fails here is logged as an error, not a warning, as matter.js does
// (packages/node/src/behaviors/binding/BindingManager.ts:218-227 at
// effbe2151).
func (m *Manager) disposeServer(source datatype.EndpointNumber) {
	m.stateMu.Lock()
	entries := m.table.takeAll(source)
	m.stateMu.Unlock()
	for _, e := range entries {
		e.wait.stop()
	}
	for _, e := range entries {
		if e.state == established {
			m.emitRemoved(*e.res, slog.LevelError)
		}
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
// created whose node no connecting or established entry names any more:
// the entries' Connect calls are ended and waited for, then the peer's
// connection process is stopped. The peer stays in the set and is never
// closed, its sessions with it — another holder may use the same peer
// (owner decision 221) — and its record stays, so a later entry for the
// node opens a new period and is released again; a record whose address
// the set no longer holds is dropped here. It runs on the worker
// after every task, so an entry that went — unregistered, its server
// detached, parked again — stops the connecting it started. Ahead of
// matter.js, which keeps connecting to the peer after the entry has gone
// (packages/node/src/behaviors/binding/BindingManager.ts:584-585, :613-627
// at effbe2151); the rule is this module's (review II, R2-P6-bound-2104,
// TM R3.4).
func (m *Manager) releaseUnbound() {
	m.stateMu.Lock()
	if len(m.created) == 0 {
		m.stateMu.Unlock()
		return
	}
	inUse := make(map[*peer.Peer]bool)
	for s := range m.table.sources.Values() {
		for e := range s.entries.Values() {
			switch {
			case e.wait != nil:
				inUse[e.wait.peer] = true
			case e.res != nil && e.res.Peer != nil:
				inUse[e.res.Peer] = true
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

// realLink is [peerLink] over client/peer.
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
