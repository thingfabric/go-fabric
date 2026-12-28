// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/PeerSet.ts (matter.js) — pin lifts are followed function by function.

package peer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/transport/route"
)

// ErrorHandler is consulted when a connection attempt failed with an error
// after which the process would wait and retry: it may replace the delay
// (replace true) or end the connection process with a fatal error (a
// non-nil fatal). It is matter.js PeerConnection.Context.handleError
// (PeerConnection.ts:837-848), whose "return a Duration / return nothing /
// throw" becomes the three results.
type ErrorHandler func(err error) (delay time.Duration, replace bool, fatal error)

// Context is what a [Set] works with — matter.js PeerSetContext
// (PeerSet.ts:43-51) and Peer.Context (Peer.ts:693-697): its
// collaborators only; the set's and its peers' events are observed with
// the On… registrations (observer.go). Exchanges, Names and Fabrics are
// required.
type Context struct {
	// Exchanges is the controller's exchange manager: its socket is the one
	// a peer connects over (matter.js PeerSet.#openSocket, PeerSet.ts:274-304,
	// has no counterpart here).
	Exchanges *exchange.Manager
	// Names is the DNS-SD cache a peer's operational service lives on.
	Names *discovery.Names
	// Fabrics returns our side of the fabric of a peer address — matter.js
	// SessionManager.fabricFor (session/SessionManager.ts:504-509).
	Fabrics func(exchange.PeerAddress) (handshake.Fabric, bool)
	// Resumption keeps the CASE resumption records; nil keeps none.
	Resumption handshake.ResumptionStore
	// Store keeps the peer descriptors; nil keeps none.
	Store Store
	// Timing overrides [DefaultTiming] field-wise; nil is the defaults.
	Timing *Timing
	// HandleError is the set's [ErrorHandler]; nil uses the delays as they
	// are.
	HandleError ErrorHandler
	// Logger receives the diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// Clock paces the connection process and the address monitor; nil is
	// the system clock.
	Clock clock.Clock
	// Rand returns the jitter draw in [0, 1) of a Busy delay; nil is
	// math/rand/v2.Float64.
	Rand func() float64

	// DialTCP opens a TCP connection for a connection attempt over TCP;
	// nil is no TCP interface — an attempt over TCP fails as a network
	// error (PeerSet.ts:285-288 at 2fc8945be).
	DialTCP DialTCP
	// TransportPreference is the transport preference each new peer takes
	// (PeerSet.ts:151-157, :178-180): [route.TransportTCP] or UDP.
	TransportPreference route.Transport
	// Networks are the network profiles that throttle the peers'
	// connections and exchanges and pad their MRP backoff; nil is
	// NewNetworkProfiles over the defaults on Clock (matter.js PeerSet's
	// env.get(NetworkProfiles), PeerSet.ts:212 at 2fc8945be).
	Networks *NetworkProfiles
	// Interfaces, when non-empty, are the names of the host's interfaces the
	// peers are reached over: an IPv6 link-local address of another interface
	// is not dialled, whether discovery, the store or a hint names it. For any
	// other address the routing table decides.
	Interfaces []string
}

// Set manages the peers on our fabrics and their operational connections.
// It is matter.js PeerSet (packages/protocol/src/peer/PeerSet.ts:56-339 at
// 2fc8945be), without group lookups. It is safe for concurrent use.
type Set struct {
	ctx   Context
	log   *slog.Logger
	clock clock.Clock
	rand  func() float64

	// networks is [Context].Networks or the default profiles.
	networks *NetworkProfiles
	// initiated are the sessions a connection process of the set opened
	// (Initiated).
	initiated sync.Map

	// events are the set's observers (observer.go).
	events setEvents

	// mu guards disconnected, handleError, peers and timing.
	mu           sync.Mutex
	peers        []*Peer
	timing       Timing
	handleError  ErrorHandler
	disconnected bool
}

// NewSet returns a set over c.
func NewSet(c Context) (*Set, error) {
	if c.Exchanges == nil || c.Names == nil || c.Fabrics == nil {
		return nil, errors.New("peer: a Set needs Exchanges, Names and Fabrics")
	}
	s := &Set{ctx: c, log: c.Logger, clock: c.Clock, rand: c.Rand, timing: DefaultTiming(), handleError: c.HandleError}
	if c.Timing != nil {
		s.timing = Merge(s.timing, *c.Timing)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	if s.rand == nil {
		s.rand = rand.Float64
	}
	s.networks = c.Networks
	if s.networks == nil {
		s.networks = NewNetworkProfiles(s.clock, nil, s.log)
	}
	return s, nil
}

// Initiated reports a session a connection process of the set opened —
// a CASE session we initiated, not one the peer opened towards us
// (the armer's session isInitiator, RebootResubscribeArmer.ts:150-153).
func (s *Set) Initiated(x *exchange.Session) bool {
	_, ok := s.initiated.Load(x)
	return ok
}

// Networks are the set's network profiles.
func (s *Set) Networks() *NetworkProfiles { return s.networks }

// Timing is the set's timing (PeerSet.ts:226-228).
func (s *Set) Timing() Timing {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timing
}

// SetTiming replaces the set's timing with t over the defaults, for
// connections started from now on (PeerSet.ts:230-232).
func (s *Set) SetTiming(t Timing) {
	s.mu.Lock()
	s.timing = Merge(DefaultTiming(), t)
	s.mu.Unlock()
}

// SetHandleError replaces the set's error handler (PeerSet.ts:234-236).
func (s *Set) SetHandleError(h ErrorHandler) {
	s.mu.Lock()
	s.handleError = h
	s.mu.Unlock()
}

func (s *Set) errorHandler() ErrorHandler {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handleError
}

func (s *Set) isDisconnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disconnected
}

// For returns the peer at addr, creating it when the set does not know it
// (PeerSet.ts:159-175). It fails when no fabric of ours has the address's
// fabric index (matter.js fabricFor throws).
func (s *Set) For(addr exchange.PeerAddress) (*Peer, error) {
	if p := s.Get(addr); p != nil {
		return p, nil
	}
	return s.AddKnownPeer(Descriptor{Address: addr})
}

// Get returns the peer at addr, nil when unknown (PeerSet.ts:241-246).
func (s *Set) Get(addr exchange.PeerAddress) *Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.peers {
		if p.address == addr {
			return p
		}
	}
	return nil
}

// Has reports whether the set knows addr (PeerSet.ts:183-185).
func (s *Set) Has(addr exchange.PeerAddress) bool { return s.Get(addr) != nil }

// Peers returns the peers in the order they joined.
func (s *Set) Peers() []*Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.peers)
}

// Size is the number of peers (PeerSet.ts:187-189).
func (s *Set) Size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.peers)
}

// ErrNoFabric is a peer whose fabric the host's fabric lookup does not
// know — matter.js FabricNotFoundError, as a peer restored against
// another fabric store meets it (PeersLoadFailureTest).
var ErrNoFabric = errors.New("peer: no fabric")

// AddKnownPeer adds the peer d describes, or updates the known peer: its
// operational address replaces the peer's when d gives one, its
// discovery data fills only what the peer does not know, its reported
// session parameters only when the peer has none. Mirrors matter.js
// PeerSet.addKnownPeer (PeerSet.ts:306-338) but for the CATs it replaces
// too, which a Descriptor does not hold.
func (s *Set) AddKnownPeer(d Descriptor) (*Peer, error) {
	d.OperationalAddress = located(d.OperationalAddress)
	if p := s.Get(d.Address); p != nil {
		p.mergeKnown(d)
		return p, nil
	}
	// The host's fabric lookup runs without s.mu (ADR 0026 P6); a peer
	// another call added meanwhile is the one kept.
	fabric, ok := s.ctx.Fabrics(d.Address)
	if !ok || fabric.Identity == nil {
		return nil, fmt.Errorf("%w with index %d", ErrNoFabric, d.Address.FabricIndex)
	}
	s.mu.Lock()
	for _, p := range s.peers {
		if p.address == d.Address {
			s.mu.Unlock()
			p.mergeKnown(d)
			return p, nil
		}
	}
	p := newPeer(s, d, fabric)
	p.preferTCP = s.ctx.TransportPreference == route.TransportTCP
	s.peers = append(s.peers, p)
	s.mu.Unlock()
	func() {
		// Deferred, so a peer-added observer that ends its goroutine
		// (runtime.Goexit) leaves no session unannounced.
		defer func() {
			p.announce()
			p.start()
		}()
		s.events.peerAdded.Emit(s.log, observerPanic, "peer_added", p)
	}()
	return p, nil
}

// Adopt makes a secure session of one of our fabrics its peer's, creating
// the peer — with the session's address as its operational address — when
// the set does not know it. A PASE session, a closed one, or one of a
// fabric we do not have is ignored (nil). Mirrors matter.js
// PeerSet.#adoptSession (PeerSet.ts:113-125) with operationalAddressOf
// (:341-350, the UDP branch). The connection process adopts the session
// its CASE handshake established; commissioning adopts its first CASE
// session the same way.
func (s *Set) Adopt(session *exchange.Session) *Peer {
	if session == nil || !session.IsSecure() || session.FabricIndex() == 0 || session.IsClosed() {
		return nil
	}
	addr := exchange.PeerAddress{FabricIndex: session.FabricIndex(), NodeID: session.PeerNodeID()}
	p, err := s.AddKnownPeer(Descriptor{Address: addr, OperationalAddress: session.Route().UDPAddr()})
	if err != nil {
		s.log.Debug("matter.controller.peer.adopt_failed", slog.String("peer", addressString(addr)), slog.Any("err", err))
		return nil
	}
	p.addSession(session)
	return p
}

// Disconnect ends every peer's connection process and keeps the set from
// connecting again: every attempt a later [Peer.Connect] makes fails with
// [ErrNotConnectable], which the process handles as any other error — it
// waits Timing.DelayAfterUnhandledError and retries — so Connect returns
// an [*UnreachableError] at its timeout, unless the set's [ErrorHandler]
// ends the process with a fatal error. Mirrors matter.js
// PeerSet.disconnect (PeerSet.ts:253-262).
func (s *Set) Disconnect(ctx context.Context) {
	s.mu.Lock()
	s.disconnected = true
	peers := slices.Clone(s.peers)
	s.mu.Unlock()
	for _, p := range peers {
		p.Disconnect(ctx, nil)
	}
}

// Close closes every peer in order (PeerSet.ts:264-272).
func (s *Set) Close(ctx context.Context) {
	for _, p := range s.Peers() {
		p.Close(ctx)
	}
}

// remove drops p from the set — Peer.Context.closed (PeerSet.ts:91).
func (s *Set) remove(p *Peer) {
	s.mu.Lock()
	n := len(s.peers)
	s.peers = slices.DeleteFunc(s.peers, func(x *Peer) bool { return x == p })
	removed := len(s.peers) < n
	s.mu.Unlock()
	if removed {
		s.events.peerRemoved.Emit(s.log, observerPanic, "peer_removed", p)
	}
}

// addressString formats a peer address as matter.js PeerAddress.toString
// does (PeerAddress.ts:59-63): "@<fabric index>:<node id>", both hex.
func addressString(a exchange.PeerAddress) string {
	return fmt.Sprintf("@%x:%x", a.FabricIndex, a.NodeID)
}
