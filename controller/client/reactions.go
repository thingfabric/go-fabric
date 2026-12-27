// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/node/client/Peers.ts (matter.js) — pin lifts are followed function by function.

package client

import (
	"log/slog"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/inflight"
)

// The registry's reactions to a peer's BasicInformation events —
// node/client/Peers.ts:772-948 at 2fc8945be. They hang on each node's
// Event hook: matter.js registers them once per node when the
// BasicInformation client is installed (:772-774); the Go hook exists from
// the node's creation, so that guard has nothing to guard. Each runs on a
// goroutine of its own, apart from the subscription that delivered the event
// — a reaction that deletes the node waits for that subscription to end. In
// matter.js only the Leave reaction runs apart: #onLeave's work is a
// Peers.#mutex task nothing awaits (:847). #onShutdown and #onStartUp are
// async and their promises are awaited by the emit
// (general/src/util/Observable.ts:359-402) and so by the report's processing
// (ClientEventEmitter.ts:56-60, ClientStructure.ts:1848); their guards
// (Peers.ts:901, :931) run before the subscription can become active
// (SustainedSubscription.ts:224, :282), so for an event of the priming
// report they see it inactive by construction. The Go reactions get that
// by the report's live flag: each acts only when the subscription was
// active both when the report arrived and when the reaction runs.

// onEvent runs the registry's reaction to a node's event as background
// work (goWork). A Leave first reaches a decommission's latch
// (CommissioningClient.ts:426-437 at 2fc8945be). live is whether the
// default subscription was active when the report carrying the event
// arrived (RecordedEvent.live).
func (r *Registry) onEvent(n *Node, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, value any, live bool) {
	if endpoint != 0 || cluster != basicinformation.ClusterID {
		return
	}
	if idx, ok := leaveFabricIndex(value); ok && event == basicinformation.EventLeave {
		r.noteLeave(n, idx, live)
	}
	if react := r.reactionTo(n, event, value, live); react != nil {
		r.goWork(react)
	}
}

// reactionTo is what the registry does about a root BasicInformation event
// — StartUp, ShutDown, Leave (basicinformation.EventStartUp 0, EventShutDown
// 1, EventLeave 2) — nil for another one, or a Leave without its fabric
// index. It may run at any later time: what was true when the event arrived
// is bound here, live among it.
func (r *Registry) reactionTo(n *Node, event datatype.EventID, value any, live bool) func() {
	switch event {
	case basicinformation.EventLeave:
		if idx, ok := leaveFabricIndex(value); ok {
			return func() { r.onLeave(n, idx, live) }
		}
	case basicinformation.EventShutDown:
		return func() { r.onShutdown(n, live) }
	case basicinformation.EventStartUp:
		return func() { r.onStartUp(n, live) }
	}
	return nil
}

// goWork runs fn as background work of the registry, unless it is
// closed; Close waits for it. The work is counted in the clock's
// in-flight group (inflight.RegistryReactions) from here until fn
// returned, so a test site holds its clock for it.
func (r *Registry) goWork(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.beginWorkLocked() {
		return
	}
	r.inflight.Enter(inflight.RegistryReactions)
	go func() {
		defer func() {
			r.mu.Lock()
			r.work.endLocked()
			r.mu.Unlock()
		}()
		defer r.inflight.Leave(inflight.RegistryReactions)
		fn()
	}()
}

// leaveFabricIndex is the fabric index of a Leave event's payload, false
// without one. An index no fabric has is none: 0 is also what an entry of the
// peer's Fabrics without its index decodes to, and the two must not meet in
// [Registry.peerLeft]. The event's decoder does not refuse it ([spec.Received]).
func leaveFabricIndex(value any) (datatype.FabricIndex, bool) {
	var index datatype.FabricIndex
	switch v := value.(type) {
	case basicinformation.LeaveEvent:
		index = v.FabricIndex
	case *basicinformation.LeaveEvent:
		if v != nil {
			index = v.FabricIndex
		}
	}
	return index, index.IsValid()
}

func (n *Node) isStarted() bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.started
}

// fabricForDescriptor is FabricManager.forDescriptor: our fabric with
// the descriptor's root public key and fabric id.
func (r *Registry) fabricForDescriptor(f fabricDescriptor) *commissioner.Fabric {
	for _, ours := range r.cfg.Fabrics {
		if sameFabric(ours.RootPublicKey, ours.FabricID, f) {
			return ours
		}
	}
	return nil
}

// onLeave decommissions and deletes a node whose device says that it left our
// fabric ([Registry.peerLeft]), unless the node is closing or a decommission
// has it. The observers hear of it, then the sessions go, then the node.
// Mirrors matter.js Peers.#onLeave (Peers.ts:842-892 at 2fc8945be).
//
// live is whether the subscription was active when the event's report
// arrived. The reaction runs on a goroutine of its own, after the report's
// hooks ran on the node's job queue, so a Leave of the priming report can
// reach the check after the subscription became established; read then, the
// subscription is active and the stale Leave would delete the node it was
// just commissioned as (issue #628). The leave counts only when the
// subscription was active at both points, independent of scheduling;
// matter.js ignores one without an active subscription for the same reason
// (Peers.ts:869-881). notes/parity/by_design.md records the difference.
func (r *Registry) onLeave(n *Node, fabricIndex datatype.FabricIndex, live bool) {
	r.mu.Lock()
	h := r.heldLocked(n)
	r.mu.Unlock()
	if h == nil || !r.peerLeft(h, fabricIndex, live) {
		return
	}
	release, err := r.claim(r.ctx, h)
	if err != nil {
		return // gone, or the registry closes
	}
	// Asked again: a decommission or a Forget may have begun meanwhile.
	if n.isClosing() || r.decommissioning(h) {
		release()
		return
	}
	// The device is off the fabric whatever becomes of the delete: a restart
	// that finds the node must not drive it.
	n.warnUnsaved(n.updateRecord(r.ctx, func(rec *Record) { rec.leaving = true }))
	if n.icd != nil {
		_ = n.icd.onDecommissioned(r.ctx) // logged
	}
	fire(r.values(), n, "decommissioned", &n.on.decommissioned, &n.all.decommissioned, struct{}{})
	if p := n.peer(); p != nil {
		p.Disconnect(r.ctx, ErrPeerLeft)
	}
	dropped, err := r.deleteNode(r.ctx, n, nil)
	release()
	if err != nil {
		r.log.Warn("matter.controller.client.registry.delete_failed", slog.String("node", n.ID()), slog.Any("err", err))
	}
	if dropped {
		tellDeleted(r.ctx, n)
	}
}

// decommissioning reports h's node under decommission.
func (r *Registry) decommissioning(h *held) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return h.op != nil && h.op.kind == opDecommission
}

// peerLeft is onLeave's question: does the event say that h's node left our
// fabric?
func (r *Registry) peerLeft(h *held, fabricIndex datatype.FabricIndex, live bool) bool {
	n := h.node
	if n.isClosing() || r.decommissioning(h) {
		return false
	}
	var entry *fabricDescriptor
	for _, f := range peerFabrics(n.opCreds()) {
		if f.FabricIndex == fabricIndex {
			entry = &f
			break
		}
	}
	if entry == nil {
		return false
	}
	addr, ok := n.PeerAddress()
	if !ok {
		return false
	}
	if local := r.fabricForDescriptor(*entry); local == nil || local.FabricIndex != addr.FabricIndex {
		return false
	}
	if !live || !n.SubscriptionActive() {
		r.log.Info("matter.controller.client.registry.leave_ignored", slog.String("node", n.ID()))
		return false
	}
	r.log.Info("matter.controller.client.registry.peer_left", slog.String("node", n.ID()), slog.String("peer", peerAddressString(addr)))
	return true
}

// onShutdown is Peers.#onShutdown (Peers.ts:894-915 at 2fc8945be): a node
// that is closing or not started is left alone, a shutdown without an
// active subscription ignored; the device reboots, so every session with
// it is given up — SessionManager.handlePeerShutdown without a session to
// keep (Peers.ts:913, SessionManager.ts:730-743), every session registered
// now. live is onLeave's: the shutdown counts only when the subscription
// was active when its report arrived and is active now.
func (r *Registry) onShutdown(n *Node, live bool) {
	if n.isClosing() || !n.isStarted() {
		return
	}
	if !live || !n.SubscriptionActive() {
		r.log.Debug("matter.controller.client.registry.shutdown_ignored", slog.String("node", n.ID()))
		return
	}
	if addr, ok := n.PeerAddress(); ok {
		r.cfg.Exchanges.HandlePeerLossBefore(addr, ErrPeerShutdown, nil)
	}
}

// onStartUp is Peers.#onStartUp (Peers.ts:921-948 at 2fc8945be): with the
// same guards and a peer address, the sessions registered before the
// peer's most recently active one are given up — that one and every
// session registered after it are kept, whatever their creation times
// (:945-947, SessionManager.handlePeerShutdown with that session,
// SessionManager.ts:730-743; SessionManager.maybeSessionFor :691-708 is
// peer.Peer.NewestSession). Without a session every session registered
// now is given up. live is onLeave's, as for onShutdown.
func (r *Registry) onStartUp(n *Node, live bool) {
	if n.isClosing() || !n.isStarted() {
		return
	}
	if !live || !n.SubscriptionActive() {
		r.log.Debug("matter.controller.client.registry.startup_ignored", slog.String("node", n.ID()))
		return
	}
	addr, ok := n.PeerAddress()
	if !ok {
		return
	}
	var keep *exchange.Session
	if p := n.peer(); p != nil {
		keep = p.NewestSession()
	}
	r.cfg.Exchanges.HandlePeerLossBefore(addr, ErrPeerShutdown, keep)
}
