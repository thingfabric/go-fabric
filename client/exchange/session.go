// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/session/NodeSession.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/protocol/src/session/Session.ts (matter.js) — pin lifts are followed function by function.

package exchange

import (
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/transport/mrp"
	"thingfabric.dev/go-fabric/transport/route"
)

// Session is one session of the controller with a peer: the unsecured
// session a PASE or CASE handshake runs on, or a secure session the
// handshake established. It is safe for concurrent use.
type Session struct {
	m    *Manager
	id   datatype.SessionID
	peer datatype.SessionID // the peer's session id, stamped into outbound headers

	// Secure session state; secure is nil on the unsecured session.
	secure               *channel.Session
	reported             *sessionparams.Parameters
	cats                 []uint32
	attestationChallenge []byte
	suppressPeerLoss     bool
	resumed              bool
	authMode             datatype.AuthMode
	responder            bool
	fabricIndex          datatype.FabricIndex
	createdAt            time.Time
	closing              chan struct{}
	closingOnce          sync.Once
	// peerMargins resolves the MRP margins of the peer's network medium
	// (SetPeerMargins).
	peerMargins atomic.Pointer[func() *Margins]
	// routeChanged are the observers of SetRoute's moves (OnRouteChanged).
	routeChanged observe.Listeners[route.Route]
	// retransmission are the observers of a message sent again
	// (OnRetransmission).
	retransmission observe.Listeners[struct{}]
	// establishing marks a secure session registered before its
	// handshake finished (Manager.newSecureSession): the initiator's is
	// not listed by SessionsFor until activate clears it, the responder's
	// is not counted by the per-peer cap until completeEstablishment
	// clears it.
	establishing atomic.Bool
	// position is the secure session's registration position in its
	// manager ([Manager].registrations), fixed at registration and kept
	// after the session leaves — matter.js
	// RegisteredSessions.positionOf (SessionManager.ts:1298-1301 at
	// 2fc8945be).
	position uint64

	// Unsecured session state: the initiator's ephemeral node id — ours,
	// or the peer's on an inbound session — and the reception window of
	// the peer's counters (matter.js
	// MessageReceptionStateUnencryptedWithRollover, UnsecuredSession.ts:37).
	nodeID datatype.NodeID
	window *mrp.Window
	// inbound marks the unsecured session a peer's initiating message
	// created (ExchangeManager.ts:324-327 at 2fc8945be): nodeID is the peer's, and our
	// messages name it as their destination.
	inbound bool
	// lifetime closes an inbound session [inboundUnsecuredLifetime] after
	// it was opened; guarded by the manager's mu.
	lifetime clock.Timer

	// mu guards the session's mutable state: every field below it (route,
	// parameters, timestamps, the open exchanges, closed, peerLost,
	// deferredClose and released). It is released before an exchange is
	// aborted or the manager is told.
	mu sync.Mutex
	// route is the session's carrier. A UDP session's moves with the peer
	// (SetRoute); a TCP or BLE session's never changes.
	route route.Route
	// channel is the connection the session's TCP route names
	// (channel.go), nil for a session on the manager's [Conn]. It never
	// changes.
	channel         Channel
	params          sessionparams.Parameters
	timestamp       time.Time
	activeTimestamp time.Time
	// activeMono is activeTimestamp on the clock's monotonic reading
	// (clock.MonotonicOf): what the active threshold and the newest-session
	// order are judged on, so a wall-clock step cannot flip them — matter.js
	// keeps the stamps on Time.nowUs (Session.ts:142-152 at 2fc8945be).
	activeMono time.Duration
	exchanges  map[*Exchange]struct{}
	// handshakes counts the exchanges in exchanges a Sigma1 opened on an
	// inbound unsecured session ([maxInboundUnsecuredHandshakes]).
	handshakes int
	// holding and held are the messages received while the session
	// establishes, delivered in order by activate; holding stays set
	// while activate drains them, so a message that arrives meanwhile
	// queues behind them.
	holding       bool
	held          []func()
	closed        bool
	peerLost      bool
	deferredClose bool
	// released marks an inbound unsecured session [Manager.releaseInbound]
	// took out of the manager's table to close it: it takes no exchange
	// from then on, and a message that found it before the release is
	// received on a new one.
	released bool
}

// ID is the local session id: [datatype.UnsecuredSessionID] for the unsecured
// session, the id the peer addresses its messages to otherwise.
func (s *Session) ID() datatype.SessionID { return s.id }

// PeerSessionID is the peer's session id for this session.
func (s *Session) PeerSessionID() datatype.SessionID { return s.peer }

// Route is the session's carrier: the peer's UDP address, the route of
// the TCP connection the session is bound to, or the BLE route of a BTP
// manager.
func (s *Session) Route() route.Route {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.route
}

// SetRoute moves a UDP session to the peer's UDP route r: every later
// transmission on the session goes there, an exchange with an address
// override aside — matter.js `session.channel.networkAddress = address`,
// the in-place migration of PeerAddressMonitor.ts:243 and :170
// (packages/protocol/src/peer/, 2fc8945be). An invalid route, a route of
// another transport and a session that is not on UDP are ignored.
//
// A session bound to a TCP connection stays on it: its route names the
// connection (matter.js probes and migrates UDP sessions only,
// PeerAddressMonitor.ts:138-139 at 2fc8945be).
//
// A move to a different route notifies every observer OnRouteChanged
// registered — matter.js MessageChannel's networkAddressChanged, which the
// peer follows into its operational address (Peer.ts:161-163).
func (s *Session) SetRoute(r route.Route) {
	if !r.IsValid() || r.Transport() != route.TransportUDP {
		return
	}
	s.mu.Lock()
	if s.route.Transport() != route.TransportUDP {
		s.mu.Unlock()
		return
	}
	changed := s.route != r
	s.route = r
	s.mu.Unlock()
	if changed {
		s.routeChanged.Emit(s.m.log, "matter.controller.exchange.observer_panic", "route_changed", r)
	}
}

// OnRouteChanged registers fn, which SetRoute calls after it moved the
// session to a different address — the migration of the address monitor,
// or the source of a message that opened a new exchange (matter.js
// ExchangeManager.ts:474-480 at 2fc8945be) — and returns the function that
// removes it. Every registered observer runs, in registration order, on
// the caller's goroutine and outside the session's lock; a panic in one is
// logged and the others run (ADR 0025 principle 8). Mirrors matter.js
// MessageChannel.networkAddressChanged (MessageChannel.ts:140-142, emitted
// by the socket setter at :155-177), which survives the socket swap.
func (s *Session) OnRouteChanged(fn func(r route.Route)) (stop func()) {
	return s.routeChanged.Add(fn)
}

// OnRetransmission registers fn, which runs each time a message of the session
// is sent again for want of its acknowledgement, and returns the function that
// removes it. It runs on the exchange's timer goroutine, outside every lock of
// this package, and must not block; a panic is logged as [Session.OnRouteChanged]
// says.
func (s *Session) OnRetransmission(fn func()) (stop func()) {
	if fn == nil {
		return func() {}
	}
	return s.retransmission.Add(func(struct{}) { fn() })
}

// unansweredRetransmissions is how often a message is sent again before
// [Session.Unanswered] counts it: one lost datagram is nothing unusual.
const unansweredRetransmissions = 2

// Unanswered reports whether a message of the session waits for its
// acknowledgement now and was sent again twice for want of it. A message to an
// address of its exchange's own ([Options].AddressOverride) does not count: it
// says nothing about the session's.
func (s *Session) Unanswered() bool {
	return slices.ContainsFunc(s.liveExchanges(), (*Exchange).unanswered)
}

// retransmitted tells the observers that a message of the session goes out
// again.
func (s *Session) retransmitted() {
	s.retransmission.Emit(s.m.log, "matter.controller.exchange.observer_panic", "retransmission", struct{}{})
}

// RetransmitPending sends every message of the session that waits for its
// acknowledgement once more, now and not on its schedule: after [Session.SetRoute]
// the peer gets it at the address it answers at. A message whose transmissions
// are spent gets this one more. One whose exchange has an address of its own,
// or whose transmission is in flight, is left alone.
func (s *Session) RetransmitPending() {
	for _, x := range s.liveExchanges() {
		x.retransmitNow()
	}
}

// adoptSource moves a secure, UDP-bound session to the source of a
// message that opened a new exchange on it: the newest address wins.
// Mirrors matter.js ExchangeManager.ts:474-480 at 2fc8945be (session.channel.socket =
// channel for a secure, open session); a message inside an existing
// exchange moves nothing (the "inter exchange" changes matter.js ignores).
// The device side does the same in bridge/receive.go.
func (s *Session) adoptSource(src route.Route) {
	// Only a UDP move: a message carried by a TCP channel names the
	// connection, not a socket address (MessageChannel.ts:155-164 at 2fc8945be);
	// SetRoute moves a UDP session to a UDP route only.
	if s.secure == nil {
		return
	}
	s.SetRoute(src)
}

// IsSecure reports whether the session is encrypted (PASE or CASE).
func (s *Session) IsSecure() bool { return s.secure != nil }

// UsesMRP reports whether the session runs MRP: not over a reliable
// carrier — a BLE route (a BTP channel, matter.js Ble.ts:46) or a reliable
// channel (matter.js Session.ts:368-369, `usesMrp = supportsMRP &&
// !channel.isReliable`).
func (s *Session) UsesMRP() bool {
	if s.channel != nil {
		return !s.channel.Reliable()
	}
	return s.Route().Transport() == route.TransportUDP
}

// NodeID is our node id on the session: the ephemeral initiator node id
// on an unsecured session we opened, the operational node id on a CASE
// session and 0 on a PASE session and on an unsecured session the peer
// opened.
func (s *Session) NodeID() datatype.NodeID {
	if s.secure != nil {
		return s.secure.LocalNodeID()
	}
	if s.inbound {
		return 0
	}
	return s.nodeID
}

// IsInbound reports whether the session is an unsecured session the peer
// opened with an initiating message — the session a CASE responder runs
// on (matter.js ExchangeManager.ts:324-327 at 2fc8945be).
func (s *Session) IsInbound() bool { return s.inbound }

// PeerNodeID is the peer's operational node id: 0 on the unsecured and on
// a PASE session.
func (s *Session) PeerNodeID() datatype.NodeID {
	if s.secure != nil {
		return s.secure.PeerNodeID()
	}
	return 0
}

// Parameters is the peer's session parameters as the session uses them:
// the fallbacks overlaid by what the peer reported — matter.js
// Session.ts:205-228 (parameters).
func (s *Session) Parameters() sessionparams.Parameters {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.params
}

// ReportedParameters is what the peer reported in the handshake, nil when
// it reported nothing — matter.js
// NodeSession.reportedParameters (NodeSession.ts:196-202).
func (s *Session) ReportedParameters() *sessionparams.Parameters {
	if s.reported == nil {
		return nil
	}
	p := *s.reported
	return &p
}

// SetTimingParameters replaces the peer's MRP intervals with those p
// states, the fallback for each one it does not — matter.js
// Session.ts:261-266 (set timingParameters), which the handshakes call
// when the responder's parameters arrive (PaseClient.ts:163-165,
// CaseClient.ts:245-247). The peer has not authenticated when it states
// them, so each interval is clamped to
// [sessionparams.MaxUnauthenticatedInterval] — ahead of matter.js; the
// secure session the handshake establishes takes the parameters as
// stated.
//
// It is state, not an event, and bound late on purpose: the parameters
// arrive inside the handshake that runs on the session (Sigma1, Sigma2,
// PBKDFParamResponse), after the session exists, so they cannot be given
// at its construction.
func (s *Session) SetTimingParameters(p sessionparams.Parameters) {
	p = sessionparams.ClampUnauthenticated(p)
	i := sessionparams.Parameters{
		SessionIdleInterval:    orU32(p.SessionIdleInterval, FallbackIdleInterval),
		SessionActiveInterval:  orU32(p.SessionActiveInterval, FallbackActiveInterval),
		SessionActiveThreshold: orU16(p.SessionActiveThreshold, FallbackActiveThreshold),
	}
	s.mu.Lock()
	s.params.SessionIdleInterval = i.SessionIdleInterval
	s.params.SessionActiveInterval = i.SessionActiveInterval
	s.params.SessionActiveThreshold = i.SessionActiveThreshold
	s.mu.Unlock()
}

// CaseAuthenticatedTags are the peer's CASE Authenticated Tags from its
// NOC, the subject CATs of its requests over this session (nil on PASE) —
// matter.js NodeSession caseAuthenticatedTags (CaseClient.ts:355 at
// 2fc8945be on the initiator side).
func (s *Session) CaseAuthenticatedTags() []uint32 { return append([]uint32(nil), s.cats...) }

// AttestationChallenge is the attestation challenge the session keys
// yielded (the third 16 bytes of the key schedule; NodeSession.ts:95-105).
func (s *Session) AttestationChallenge() []byte {
	return append([]byte(nil), s.attestationChallenge...)
}

// FabricIndex is our fabric index of a CASE session, 0 on the unsecured
// and on a PASE session — the fabric half of matter.js
// NodeSession.peerAddress (NodeSession.ts:516-521).
func (s *Session) FabricIndex() datatype.FabricIndex { return s.fabricIndex }

// Resumed reports that a CASE session came from Sigma2_Resume.
func (s *Session) Resumed() bool { return s.resumed }

// AuthMode is how a secure session was established
// ([SecureSessionConfig].AuthMode): [datatype.AuthModePASE] or
// [datatype.AuthModeCASE]; [datatype.AuthModeNone] on the unsecured
// session and on one whose config did not say.
func (s *Session) AuthMode() datatype.AuthMode { return s.authMode }

// CreatedAt is when the session was registered — matter.js
// Session.createdAt, the cutoff the deprecated asOf of
// SessionManager.#handlePeerLoss compares (SessionManager.ts:840-842 at
// 2fc8945be); peer loss otherwise cuts by registration order
// ([Manager.HandlePeerLossBefore]).
func (s *Session) CreatedAt() time.Time { return s.createdAt }

// IsPeerActive reports whether the peer sent a message within its active
// threshold — matter.js Session.ts:150-152. The unsecured session of an
// initiator starts idle (UnsecuredSession.ts:36), a secure one active
// (NodeSession.ts:137).
func (s *Session) IsPeerActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isPeerActiveLocked(clock.MonotonicOf(s.m.clock))
}

// isPeerActiveLocked judges the active threshold on the monotonic reading
// nowMono (Session.ts:150-152 on Time.nowUs).
func (s *Session) isPeerActiveLocked(nowMono time.Duration) bool {
	if s.activeTimestamp.IsZero() {
		return false
	}
	return nowMono-s.activeMono < IntervalsOf(s.params).ActiveThreshold
}

// notifyActivity records traffic: every message sent or received updates
// the session's timestamp, a received one also its active timestamp —
// matter.js Session.ts:142-148.
func (s *Session) notifyActivity(received bool) {
	now, mono := s.m.clock.Now(), clock.MonotonicOf(s.m.clock)
	s.mu.Lock()
	s.timestamp = now
	if received {
		s.activeTimestamp, s.activeMono = now, mono
	}
	s.mu.Unlock()
}

// lastTimestamp is the time of the session's last traffic.
func (s *Session) lastTimestamp() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timestamp
}

// ActiveTimestamp is the time of the last message received from the peer
// on the session — matter.js Session.activeTimestamp (session/Session.ts:62-66,
// updated by notifyActivity :142-148), the order of Peer.newestSession
// (peer/Peer.ts:572-592). A secure session starts at its creation time
// (Session.ts:120-122 with NodeSession.ts:137; all at 2fc8945be); the
// unsecured session is zero until the peer's first message.
func (s *Session) ActiveTimestamp() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeTimestamp
}

// ActiveMonotonic is [Session.ActiveTimestamp] on the clock's monotonic
// reading, the order [thingfabric.dev/go-fabric/client/peer.Peer.NewestSession]
// sorts by; false while the peer has not been heard from.
func (s *Session) ActiveMonotonic() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeMono, !s.activeTimestamp.IsZero()
}

// SetPeerMargins sets the resolver of the MRP margins of the peer's
// network medium, which an exchange of the session pads its sends with
// unless the exchange carries its own (Options.PeerAdditionalMrpDelay).
// A resolver that returns nil, or none, pads nothing. Mirrors matter.js
// Session.peerMrpMarginsResolver, which the peer sets on each of its
// sessions to its network profile's margins once its medium is known
// (packages/protocol/src/peer/Peer.ts:184-186 at 2fc8945be).
//
// It is a collaborator, not an event, and bound late on purpose: the
// handshake creates the session before any peer takes it, and the peer
// that does sets its resolver then; a later call replaces it.
func (s *Session) SetPeerMargins(fn func() *Margins) {
	if fn == nil {
		s.peerMargins.Store(nil)
		return
	}
	s.peerMargins.Store(&fn)
}

// PeerMargins are the MRP margins of the peer's medium the session's
// exchanges pad their sends with, nil when none is known — matter.js
// Session.peerMrpMargins.
func (s *Session) PeerMargins() *Margins { return s.peerMarginsNow() }

// peerMarginsNow is the resolver's margins, nil without one.
func (s *Session) peerMarginsNow() *Margins {
	if fn := s.peerMargins.Load(); fn != nil {
		return (*fn)()
	}
	return nil
}

// timing is the peer's intervals and whether the peer is active now.
func (s *Session) timing() (Intervals, bool) {
	nowMono := clock.MonotonicOf(s.m.clock)
	s.mu.Lock()
	defer s.mu.Unlock()
	return IntervalsOf(s.params), s.isPeerActiveLocked(nowMono)
}

// IsClosed reports whether the session was closed.
func (s *Session) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// isReleased reports whether [Manager.releaseInbound] released the
// session.
func (s *Session) isReleased() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.released
}

// refusesExchanges reports whether the session takes no exchange any
// more: closed, released and about to close, or lost to its peer
// ([Session.addExchange]).
func (s *Session) refusesExchanges() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.released || s.peerLost
}

// IsPeerLost reports whether the session was given up because the peer
// is gone or closed it — matter.js NodeSession.isPeerLost
// (NodeSession.ts:428-430). A lost session is closing: no CloseSession
// goes to the peer.
func (s *Session) IsPeerLost() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peerLost
}

// Closing is closed once the session begins to close — [Session.Close],
// [Manager.CloseSession], a peer loss or its outbound counter nearing
// exhaustion ([Session.IsClosing]) — matter.js Session.closing
// (Session.ts:71, emitted at :311), which a peer watches to drop the
// session (Peer.ts:169-174).
func (s *Session) Closing() <-chan struct{} { return s.closing }

// IsClosing reports whether the session has begun to close: closed, lost,
// or wound down at counter rollover until its last exchange ends. A
// closing session takes no new exchange. Mirrors matter.js
// Session.isClosing (packages/protocol/src/session/Session.ts:190-192 at
// 2fc8945be, closing or deferredClose), which ExchangeManager.ts:435-438
// consults to decline an exchange the peer opens and peer/Peer.ts:563
// (hasSession) and :578-580 (newestSession) to choose a session (all at
// 2fc8945be).
func (s *Session) IsClosing() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}

func (s *Session) markClosing() {
	s.closingOnce.Do(func() { close(s.closing) })
}

// HandlePeerLoss gives the session up because the peer is gone: it is
// marked lost, the manager's PeerLost hook is called, every exchange on it
// is aborted with cause, and it is closed without a CloseSession on the
// wire. Mirrors matter.js NodeSession.ts:419-422 (handlePeerLoss) and
// :457-460 with Session.ts:331-344 (initiateForceClose). It is a no-op on
// a session already closed or lost.
func (s *Session) HandlePeerLoss(cause error) { s.handlePeerLoss(cause, nil) }

// handlePeerLoss is HandlePeerLoss sparing current, the exchange that
// observed the loss: matter.js lets it finish (PeerLossContext.currentExchange,
// Session.ts:336-342) and closes the session once it has
// (NodeSession.ts:462-470, deferredClose), at 2fc8945be.
func (s *Session) handlePeerLoss(cause error, current *Exchange) {
	s.mu.Lock()
	if s.closed || s.peerLost {
		s.mu.Unlock()
		return
	}
	s.peerLost = true
	_, spared := s.exchanges[current]
	s.deferredClose = spared && current != nil
	s.mu.Unlock()
	s.markClosing()
	s.m.sessionClosing(s.m.lifetime, s, false)
	s.m.reportPeerLost(s, cause)
	for _, x := range s.liveExchanges() {
		if x != current {
			x.abort(cause)
		}
	}
	if !spared || current == nil {
		s.Close()
		return
	}
	s.closeIfDeferred()
}

// deferClose marks the session closing and its close deferred until its
// last exchange ends ([Session.closeIfDeferred]); it reports false for a
// session closed, lost or deferred already. Mirrors matter.js
// NodeSession.initiateClose (packages/protocol/src/session/NodeSession.ts:445-454
// at 2fc8945be: closing is emitted, Session.ts:311, and deferredClose is
// set while exchanges are active).
func (s *Session) deferClose() bool {
	s.mu.Lock()
	if s.closed || s.peerLost || s.deferredClose {
		s.mu.Unlock()
		return false
	}
	s.deferredClose = true
	s.mu.Unlock()
	s.markClosing()
	return true
}

// closeIfDeferred closes a session whose close waits for its last
// exchange once that exchange ended (NodeSession.ts:462-469 at 2fc8945be):
// a lost session at once, without a CloseSession; any other with a
// CloseSession first ([Manager.CloseSession]), as matter.js's close emits
// the graceful close only for a peer not lost (NodeSession.ts:497-503).
// The manager sends the CloseSession on a goroutine of its own: the caller is
// an exchange that is ending, or a send still under way.
func (s *Session) closeIfDeferred() {
	s.mu.Lock()
	ready := s.deferredClose && len(s.exchanges) == 0
	if ready {
		// Cleared first, as NodeSession.ts:466 does: the CloseSession's own
		// exchange ends before the session closes.
		s.deferredClose = false
	}
	lost := s.peerLost
	s.mu.Unlock()
	switch {
	case !ready:
	case lost:
		s.Close()
	default:
		s.m.closeGracefully(s)
	}
}

// addExchange adds x unless the session is closed, released or lost: a
// close that took its snapshot of the exchanges to abort before x arrived
// would never abort it, and neither would the snapshot a peer loss takes
// ([Session.handlePeerLoss]) — an exchange added after it would hold a
// lost session open and wait out its own retransmissions on it. The check
// and the add are one step under s.mu, the lock closeWith sets closed
// under, handlePeerLoss sets peerLost under and [Manager.releaseInbound]
// marks a released session under: what came before the loss is in its
// snapshot, what comes after is refused.
//
// The refusal of a lost session follows connectedhomeip, which creates no
// exchange on a session that is not active (src/messaging/ExchangeMgr.cpp:115-129,
// NewContext; src/transport/SecureSession.h:121, IsActiveSession, at
// 043d5633). matter.js applies the same rule one layer up, in choosing
// the session (packages/protocol/src/session/SessionManager.ts:698 and
// peer/Peer.ts:578-580 at 2fc8945be skip a session closing or peer-lost),
// so the outcome through a peer is the same
// (BD-Matter-InitiateRefusedOnPeerLostSession). A session merely closing
// is not refused: the CloseSession [Manager.CloseSession] sends goes out
// on an exchange of the closing session, and so does the last exchange
// at a counter rollover.
func (s *Session) addExchange(x *Exchange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.released || s.peerLost {
		return false
	}
	s.exchanges[x] = struct{}{}
	return true
}

// addHandshake adds x, the exchange a Sigma1 opened, unless the session
// holds [maxInboundUnsecuredHandshakes] such exchanges already or is
// closed or released — in one step, so two Sigma1 received at once cannot
// both pass.
func (s *Session) addHandshake(x *Exchange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.released || s.handshakes >= maxInboundUnsecuredHandshakes {
		return false
	}
	x.handshake = true
	s.handshakes++
	s.exchanges[x] = struct{}{}
	return true
}

// heldHandshake is the exchange a Sigma1 opened that the session holds,
// nil for none ([Session.addHandshake]).
func (s *Session) heldHandshake() *Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	for x := range s.exchanges {
		if x.handshake {
			return x
		}
	}
	return nil
}

// releaseHandshakeOf gives up the handshake place x holds, x staying with
// the session as an ordinary exchange; false when x holds none.
func (s *Session) releaseHandshakeOf(x *Exchange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, held := s.exchanges[x]; !held || !x.handshake {
		return false
	}
	x.handshake = false
	s.handshakes--
	return true
}

func (s *Session) deleteExchange(x *Exchange) {
	s.mu.Lock()
	if _, held := s.exchanges[x]; held && x.handshake {
		s.handshakes--
	}
	delete(s.exchanges, x)
	s.mu.Unlock()
}

// liveExchanges is the session's exchanges.
func (s *Session) liveExchanges() []*Exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Exchange, 0, len(s.exchanges))
	for x := range s.exchanges {
		out = append(out, x)
	}
	return out
}

// Close drops the session without telling the peer: its exchanges are
// closed with [ErrSessionClosed], it leaves the manager's tables and its
// keys are dropped. [Manager.CloseSession] tells the peer first. It is
// idempotent.
func (s *Session) Close() { s.closeWith(ErrSessionClosed) }

// closeWith closes the session, its exchanges aborted with cause; the
// last session of a TCP connection closes the connection
// (ExchangeManager.ts:748-755).
func (s *Session) closeWith(cause error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.held = nil // what an establishing session held is never delivered
	s.mu.Unlock()
	s.markClosing()
	s.m.sessionClosing(s.m.lifetime, s, false)
	for _, x := range s.liveExchanges() {
		x.abort(cause)
	}
	s.m.forget(s)
	if s.secure != nil {
		s.secure.Close()
	}
	if s.channel != nil {
		s.m.closeChannelIfLast(s.channel)
	}
}

// holdFull reports that the session holds its messages and holds
// [maxHeldWhileEstablishing] already: the next one is dropped before it is
// decrypted.
func (s *Session) holdFull() bool {
	if s.secure == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.holding && len(s.held) >= maxHeldWhileEstablishing
}

// holdWhileEstablishing queues deliver while the session holds its
// messages and reports whether it did, or dropped the message: a duplicate
// (the original is queued and acknowledged when it is delivered), or one
// beyond [maxHeldWhileEstablishing] when datagrams of the session are
// handled on several goroutines and passed holdFull together. false means
// deliver it now.
func (s *Session) holdWhileEstablishing(duplicate bool, deliver func()) bool {
	if s.secure == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.holding {
		return false
	}
	if duplicate {
		s.m.log.Debug("matter.controller.drop", slog.String("reason", "session establishing, duplicate"), slog.Int("session_id", int(s.id)))
		return true
	}
	if len(s.held) >= maxHeldWhileEstablishing {
		s.m.log.Debug("matter.controller.drop", slog.String("reason", "session establishing, hold full"), slog.Int("session_id", int(s.id)))
		return true
	}
	s.held = append(s.held, deliver)
	return true
}

// completeEstablishment ends the establishment of a CASE responder
// session and reports whether the session is established: true when it
// was already (also when it is closing now), false when it is closing
// and so stays establishing — a session closed during its handshake is
// never established. Once established, the per-peer cap counts it and
// may evict another session of the peer for it. Mirrors matter.js
// NodeSession.ts:240-258 at 2fc8945be (completeEstablishment) and
// SessionManager.ts:765-777 (#sessionEstablished, its eviction).
func (s *Session) completeEstablishment() bool {
	return s.completeEstablishmentWith(nil)
}

// completeEstablishmentWith is [Session.completeEstablishment] that runs
// onEstablished, when not nil, in the call that establishes the session:
// after the session became established and before the per-peer cap's
// eviction it sets off, so whoever onEstablished hands the session to
// holds it before the establishment's eviction and before the
// establishing call returns — an order inside that call, not a state
// other goroutines can rely on: the session reads as established before
// onEstablished ran. matter.js's established event adds the session to
// the established set, whose added observer adopts it into its peer, and
// queues the eviction
// (packages/protocol/src/session/NodeSession.ts:248-258,
// packages/protocol/src/session/SessionManager.ts:772-776, :1274-1292,
// packages/protocol/src/peer/PeerSet.ts:104 at 2fc8945be).
func (s *Session) completeEstablishmentWith(onEstablished func()) bool {
	s.mu.Lock()
	if !s.establishing.Load() {
		s.mu.Unlock()
		return true
	}
	// isClosing (Session.ts:190-192): the closing flag or a deferred
	// close; a lost session is closing from the moment it is marked.
	if s.closed || s.peerLost || s.deferredClose || s.IsClosing() {
		s.mu.Unlock()
		return false
	}
	s.establishing.Store(false)
	s.mu.Unlock()
	if onEstablished != nil {
		onEstablished()
	}
	s.m.sessionEstablished(s)
	return true
}

// activate ends the session's establishment: it is listed from now on and
// the messages it held are delivered, in the order received, before any
// that follows. A no-op on a session that was not establishing.
func (s *Session) activate() {
	if s.establishing.Swap(false) {
		// Before the first held message is delivered: a request among them
		// finds the session known to the node ([SessionTable]).
		s.m.sessionEstablished(s)
	}
	for {
		s.mu.Lock()
		held := s.held
		s.held = nil
		if len(held) == 0 {
			s.holding = false
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		for _, deliver := range held {
			deliver()
		}
	}
}
