// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import (
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/internal/exchangeseam"
	"thingfabric.dev/go-fabric/internal/observe"
)

func init() {
	exchangeseam.ObserveContactAttempts = (*Set).observeContactAttempts
}

// observeContactAttempts registers fn for every contact attempt of the
// set's connection processes (internal/exchangeseam.ObserveContactAttempts).
func (s *Set) observeContactAttempts(fn func(exchangeseam.ContactAttempt)) (stop func()) {
	return s.events.contactAttempt.Add(fn)
}

// The events of a [Set] and of its peers. Each event has one
// registration, on the object that emits it — a set's on the [Set], a
// peer's on the [Peer] — so none is delivered twice over two paths. A
// registration returns the function that removes it, which may be called
// more than once. The observers of an event run in registration order,
// after the emitter released its lock and on the emitter's goroutine; a
// panic in one is logged (matter.controller.peer.observer_panic) and the
// others run (ADR 0025 principle 8, the same rule as the node facade's
// observers).

// observerPanic is the log message of a panicking observer.
const observerPanic = "matter.controller.peer.observer_panic"

// Reachability is the verdict of one address monitor run that probed the
// peer ([Peer.OnReachabilityVerified]).
type Reachability struct {
	// Reason is why the run verified the peer's reachability.
	Reason ReachabilityReason
	// OK is true when the session answered — on its address or, migrated,
	// on an alternate.
	OK bool
	// Address is the session's address after the run; "" when no probe
	// answered and the session was given up.
	Address string
}

// peerEvents are a peer's observers.
type peerEvents struct {
	sessionAdded, sessionDeleted       observe.Listeners[*exchange.Session]
	updated, establishmentUnresponsive observe.Listeners[struct{}]
	heard                              observe.Listeners[struct{}]
	reachabilityVerified               observe.Listeners[Reachability]
}

// setEvents are a set's observers.
type setEvents struct {
	peerAdded, peerRemoved, disconnected observe.Listeners[*Peer]
	sessionMigrated                      observe.Listeners[exchange.PeerAddress]
	// contactAttempt is the module-internal attempt observer
	// (internal/exchangeseam.ObserveContactAttempts).
	contactAttempt observe.Listeners[exchangeseam.ContactAttempt]
}

// signal adapts an observer without a value; nil stays nil, so it
// registers nothing.
func signal(fn func()) func(struct{}) {
	if fn == nil {
		return nil
	}
	return func(struct{}) { fn() }
}

// OnSessionAdded registers fn for every session the peer takes — the
// peer's session set's added event (Peer.ts:68, :264-266, a BasicSet),
// which matter.js's node layer observes per peer (NetworkClient.ts:85-87
// at 2fc8945be).
func (p *Peer) OnSessionAdded(fn func(s *exchange.Session)) (stop func()) {
	return p.events.sessionAdded.Add(fn)
}

// OnSessionDeleted registers fn for every session that leaves the peer —
// the session set's deleted event. When it was the peer's last session,
// the set's [Set.OnDisconnected] observers run first.
func (p *Peer) OnSessionDeleted(fn func(s *exchange.Session)) (stop func()) {
	return p.events.sessionDeleted.Add(fn)
}

// OnHeard registers fn for every message the peer sent on one of its sessions
// ([exchange.Session.OnReceived]): the peer is awake at that moment. fn runs on
// the receive path and must not wait for anything.
func (p *Peer) OnHeard(fn func()) (stop func()) {
	return p.events.heard.Add(signal(fn))
}

// OnUpdated registers fn for every save of the peer's descriptor —
// matter.js Peer.updated, emitted by #save (Peer.ts:190-195, :566-570 at
// 2fc8945be), which CommissioningClient observes per node
// (CommissioningClient.ts:836).
func (p *Peer) OnUpdated(fn func()) (stop func()) {
	return p.events.updated.Add(signal(fn))
}

// OnEstablishmentUnresponsive registers fn for every CASE establishment
// attempt that retransmitted past the MRP budget — matter.js
// Peer.establishmentUnresponsive (Peer.ts:90-92, :197-205).
func (p *Peer) OnEstablishmentUnresponsive(fn func()) (stop func()) {
	return p.events.establishmentUnresponsive.Add(signal(fn))
}

// OnReachabilityVerified registers fn for the verdict at the end of every
// address monitor run that probed the peer ([Peer.VerifyReachability], the
// address check). A run that needs no probe (no live session, a TCP
// session, a sleeping ICD, an address still discovered or probed within
// the cooldown) and a run the peer's closing cut short report nothing.
// This module's event, for the controller's diagnostic trace: matter.js's
// PeerAddressMonitor logs the verdict and emits nothing.
func (p *Peer) OnReachabilityVerified(fn func(r Reachability)) (stop func()) {
	return p.events.reachabilityVerified.Add(fn)
}

// OnPeerAdded registers fn for every peer that joins the set, called once
// per peer right after it joined and outside the set's lock, before the
// peer's connection process starts and before the call that created it
// (AddKnownPeer, Adopt, For) gives it a session — so a peer observer
// registered here sees every session of the peer: a session another
// goroutine hands the already published peer in between (an Adopt of the
// same address), or fn itself, is announced once every fn returned. Mirrors
// matter.js PeerSet.added (packages/protocol/src/peer/PeerSet.ts:131-133
// at 2fc8945be, emitted inside BasicSet.add, `#added`,
// packages/general/src/util/Set.ts:140), which runs before the adopting call
// adds its session (PeerSet.ts:121-124). The controller's reboot armer and
// diagnostic trace observe its peers from here.
func (s *Set) OnPeerAdded(fn func(p *Peer)) (stop func()) { return s.events.peerAdded.Add(fn) }

// OnPeerRemoved registers fn for every closed peer that left the set,
// called outside its lock. Its sessions leave without a session-deleted
// event (the peer's context ends first, [Peer.Close]), so a count of
// sessions over the set is taken again here. This module's event, as
// [Set.OnPeerAdded].
func (s *Set) OnPeerRemoved(fn func(p *Peer)) (stop func()) { return s.events.peerRemoved.Add(fn) }

// OnDisconnected registers fn for every peer whose last session went —
// matter.js PeerSet.disconnected (PeerSet.ts:95-102).
func (s *Set) OnDisconnected(fn func(p *Peer)) (stop func()) {
	return s.events.disconnected.Add(fn)
}

// OnSessionMigrated registers fn for every move of a session the address
// monitor made to another of its peer's addresses. matter.js closes the
// peer's subscriptions after such a move, to be re-established
// (PeerAddressMonitor.ts:243-246 at 2fc8945be,
// ClientSubscriptions.closeForPeer, ClientSubscriptions.ts:163-171); the
// reason its comment gives is the peer's side: the peer still sends its
// reports to the address it holds for this client, and the new
// subscription hands it the current one. Nothing on this side targets
// an address — a subscription is registered by its peer and its id — so
// the close serves the peer's reports alone; the controller does it
// with interaction.Subscriptions.CloseForPeer.
func (s *Set) OnSessionMigrated(fn func(addr exchange.PeerAddress)) (stop func()) {
	return s.events.sessionMigrated.Add(fn)
}
