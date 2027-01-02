// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// This file is the bridge's CASE *initiator*. It exists for one caller —
// re-establishing former subscriptions after a restart
// ([Bridge.ReestablishFormerSubscriptions], docs/adr/0008) — and reaches
// only a peer that already held a subscription here, on a fabric this node
// is on. It is not a controller role: there is no API that opens a session
// to an arbitrary node. A node establishes its other peer sessions on its client stack (docs/adr/0032).

// Errors of the initiator path.
var (
	// ErrCaseInitiatorMissing: no [CaseInitiatorProvider] is attached.
	ErrCaseInitiatorMissing = errors.New("bridge: no CASE initiator provider attached")
	// ErrOperationalResolverMissing: no [OperationalResolver] is attached.
	ErrOperationalResolverMissing = errors.New("bridge: no operational resolver attached")
	// ErrCaseRejected: the peer answered the handshake with a failure
	// StatusReport.
	ErrCaseRejected = errors.New("bridge: peer rejected the CASE handshake")
)

// CaseInitiation is one CASE handshake this node opens as the initiator,
// prepared by the host's [CaseInitiatorProvider].
type CaseInitiation struct {
	// Initiator is a fresh [sigma.NewPeerInitiator] for the peer, carrying
	// this node's identity on the peer's fabric, the local session id it
	// reserved, and — when the host holds one — the resumption record of
	// the peer (matter.js CaseClient offers resumption whenever
	// SessionManager has a record for the peer address).
	Initiator *sigma.Initiator
	// CompressedFabricID names the peer's operational DNS-SD instance.
	CompressedFabricID [8]byte
	// KnownPeerParameters, optional, is what the host last recorded of the
	// peer's session parameters — the node's resumption record of the
	// peer, set whether or not the record is offered for resumption. It
	// stands in for matter.js's PeerDescriptor.reportedSessionParameters
	// (packages/protocol/src/peer/PeerDescriptor.ts:66): its intervals come
	// first when the bridge composes the peer's timing
	// ([Bridge.initiateCASE]).
	KnownPeerParameters *sessionparams.Parameters
	// OnEstablished registers the session under Initiator.SessionID()
	// (secure/operational.Manager.OpenFromSigmaAsInitiator) and may
	// persist the new resumption record. ctx is the handshake's. known is
	// what the session falls back to for an interval, and on a resumption
	// for the Interaction Model revision, the peer's answer left out, decided by the bridge: on a resumption
	// KnownPeerParameters; after a full CASE whose Sigma2 stated no
	// SessionParameters the composed timing the handshake ran on; nil
	// after a Sigma2 that stated any. Returning an error abandons the
	// session.
	OnEstablished func(ctx context.Context, result sigma.InitiatorResult, known *sessionparams.Parameters) error
	// OnAbandoned, optional, releases what the provider reserved — the
	// local session id — when the handshake does not complete.
	OnAbandoned func()
}

// CaseInitiatorProvider prepares a CASE handshake towards peerNodeID on the
// fabric at fabricIndex. It is consulted to re-establish former
// subscriptions; ctx bounds the attempt.
type CaseInitiatorProvider func(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (*CaseInitiation, error)

// OperationalInstance is what one resolution of a peer's operational
// instance (`<CompressedFabricID>-<NodeID>._matter._tcp.local`) found.
type OperationalInstance struct {
	// Addresses are the instance's addresses, most desirable first.
	Addresses []*net.UDPAddr
	// Intervals are the MRP intervals its TXT record states (SII, SAI,
	// SAT); a zero field is not stated. They are the peer's timing where
	// no record of the peer states one ([Bridge.initiateCASE]).
	Intervals sessionparams.Intervals
}

// OperationalResolver resolves a peer's operational instance. node adapts
// client/discovery's DNS-SD cache (*discovery.Names), the module's one
// operational resolution, and attaches it at Start; the bridge stays off
// client/ (ADR 0032).
type OperationalResolver interface {
	ResolveOperational(ctx context.Context, compressedFabricID [8]byte, nodeID datatype.NodeID) (OperationalInstance, error)
}

// caseInitiations is the CASE initiator's side of the bridge: what it is given to
// open a session with a peer, and the initiations under way. Whoever needs a
// session to a peer uses it — the re-establishment of former subscriptions, an
// OTA provider's query, an ICD's Check-In.
type caseInitiations struct {
	// handshakes routes the Secure Channel replies on the exchanges this node
	// opened as CASE initiator, by its ephemeral node id and the exchange id.
	handshakes table[HandshakeKey, *initiatedExchange]

	// mu guards the fields below. It is a leaf.
	mu       sync.Mutex
	provider CaseInitiatorProvider
	resolver OperationalResolver
	// running are the initiations of [Bridge.connectPeer] that are not done, each
	// with its fabric, so a fabric update aborts the ones on its fabric
	// ([Bridge.abortFabricInitiations]).
	running map[*caseInitiating]struct{}
}

// caseInitiating is one CASE initiation of [Bridge.connectPeer]: its fabric
// and the cancel of its context.
type caseInitiating struct {
	fabricIndex datatype.FabricIndex
	cancel      context.CancelCauseFunc
}

// ports are the attached provider and resolver.
func (c *caseInitiations) ports() (CaseInitiatorProvider, OperationalResolver) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.provider, c.resolver
}

// begin records in as running, and done ends that.
func (c *caseInitiations) begin(in *caseInitiating) (done func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running == nil {
		c.running = make(map[*caseInitiating]struct{})
	}
	c.running[in] = struct{}{}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.running, in)
	}
}

// AttachCaseInitiatorProvider wires the CASE initiator the re-establishment
// of former subscriptions uses. Unattached (the default), every former
// subscription is dropped at [Bridge.ReestablishFormerSubscriptions] —
// silently: each controller recovers through its own liveness timeout.
func (b *Bridge) AttachCaseInitiatorProvider(p CaseInitiatorProvider) {
	b.initiations.mu.Lock()
	b.initiations.provider = p
	b.initiations.mu.Unlock()
}

// AttachOperationalResolver wires the operational address resolution the
// re-establishment of former subscriptions uses. Unattached (the
// default), every former subscription is dropped, as with no initiator.
func (b *Bridge) AttachOperationalResolver(r OperationalResolver) {
	b.initiations.mu.Lock()
	b.initiations.resolver = r
	b.initiations.mu.Unlock()
}

// OperationalResolverAttached reports whether an operational resolver is
// attached ([Bridge.AttachOperationalResolver]). A host that attaches its
// own resolver at Start only when none is reads it first, so a resolver
// attached earlier stays.
func (b *Bridge) OperationalResolverAttached() bool {
	_, resolver := b.initiations.ports()
	return resolver != nil
}

// peerLink is a secure session to a peer, ready to carry reports.
type peerLink struct {
	sessionID datatype.SessionID
	// addr is the session's route: the peer's UDP address, or the
	// *connRoute of the TCP connection the session is bound to.
	addr peerRoute
}

// PeerSessionLister is the optional [SessionRegistry] capability that
// names the live sessions of a peer (secure/operational.Manager has it).
type PeerSessionLister interface {
	SessionIDsForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) []datatype.SessionID
}

// connectPeer obtains a secure session with the peer, establishing one as
// necessary — matter.js Peer.connect: reuse the newest session, otherwise
// discover the peer and run CASE (PeerConnection → CaseClient.pair). ctx
// bounds the whole attempt (matter.js `connectionTimeout`).
func (b *Bridge) connectPeer(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (peerLink, error) {
	if link, ok := b.existingPeerSession(fabricIndex, peerNodeID); ok {
		return link, nil
	}
	return b.dialPeer(ctx, fabricIndex, peerNodeID)
}

// dialPeer is [Bridge.connectPeer] with a new session, whatever others there are.
func (b *Bridge) dialPeer(ctx context.Context, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (peerLink, error) {
	provider, resolver := b.initiations.ports()
	if provider == nil {
		return peerLink{}, ErrCaseInitiatorMissing
	}
	if resolver == nil {
		return peerLink{}, ErrOperationalResolverMissing
	}
	ctx, done := b.beginInitiation(ctx, fabricIndex)
	defer done()
	link, err := b.initiateCASE(ctx, provider, resolver, fabricIndex, peerNodeID)
	if err != nil && errors.Is(context.Cause(ctx), errFabricUpdated) {
		return peerLink{}, fmt.Errorf("%w: %w", errFabricUpdated, err)
	}
	return link, err
}

// initiateCASE is [Bridge.connectPeer]'s handshake: prepare, resolve, and
// run CASE to each address until one completes.
func (b *Bridge) initiateCASE(ctx context.Context, provider CaseInitiatorProvider, resolver OperationalResolver, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (peerLink, error) {
	init, err := provider(ctx, fabricIndex, peerNodeID)
	if err != nil {
		return peerLink{}, fmt.Errorf("bridge: prepare CASE: %w", err)
	}
	if init == nil || init.Initiator == nil {
		abandon(init)
		return peerLink{}, errors.New("bridge: CASE initiator provider returned no initiator")
	}
	// The resolution has no other trace: a query that waits on it until
	// ctx ends leaves a log that stops at the caller's last line
	// (TC-SU-2.4 in CI, 2026-10-31: Querying reported, no Sigma1 sent in
	// 60 s), so its start and outcome are logged here.
	started := b.clk().Now()
	b.logger.DebugContext(ctx, "matter.case.initiator.resolving", slog.Int("fabric_index", int(fabricIndex)), slog.Uint64("node_id", uint64(peerNodeID)))
	inst, err := resolver.ResolveOperational(ctx, init.CompressedFabricID, peerNodeID)
	addrs := inst.Addresses
	if err != nil {
		b.logger.DebugContext(ctx, "matter.case.initiator.resolve_failed", slog.Uint64("node_id", uint64(peerNodeID)), slog.Duration("took", b.clk().Now().Sub(started)), slog.Any("err", err))
		abandon(init)
		return peerLink{}, err
	}
	b.logger.DebugContext(ctx, "matter.case.initiator.resolved", slog.Uint64("node_id", uint64(peerNodeID)), slog.Int("addresses", len(addrs)), slog.Duration("took", b.clk().Now().Sub(started)))
	var lastErr error
	for i, addr := range addrs {
		if i > 0 {
			// An initiator runs one handshake; each further address gets
			// a fresh one.
			if init, err = provider(ctx, fabricIndex, peerNodeID); err != nil {
				break
			}
			if init == nil || init.Initiator == nil {
				abandon(init)
				break
			}
		}
		sessionID, err := b.runCASEInitiator(ctx, addr, init, inst.Intervals)
		if err == nil {
			return peerLink{sessionID: sessionID, addr: routeOf(addr)}, nil
		}
		abandon(init)
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("bridge: no operational address for peer")
	}
	return peerLink{}, lastErr
}

// errFabricUpdated ends a CASE initiation whose fabric an UpdateNOC
// replaced ([Bridge.abortFabricInitiations]).
var errFabricUpdated = errors.New("bridge: the fabric of the CASE initiation was updated")

// beginInitiation registers a CASE initiation on fabricIndex: the returned
// context ends with errFabricUpdated when the fabric is updated before the
// initiation is done; done deregisters it.
func (b *Bridge) beginInitiation(ctx context.Context, fabricIndex datatype.FabricIndex) (initCtx context.Context, done func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	ended := b.initiations.begin(&caseInitiating{fabricIndex: fabricIndex, cancel: cancel})
	return ctx, func() {
		ended()
		cancel(nil)
	}
}

// abortFabricInitiations ends every CASE initiation this node runs on
// fabricIndex: its handshake stops at its next wait and is abandoned, its
// caller sees errFabricUpdated. connectedhomeip aborts a pending
// establishment on the updated fabric in either role — the initiator's
// CASESession registers for the fabric's events as the responder's does
// (src/protocols/secure_channel/CASESession.cpp:507, :560, the abort
// :454-464 at 043d5633); matter.js's initiator has no such abort: the
// fabric is read once per attempt and the handshake's only abort is the
// caller's signal (packages/protocol/src/peer/PeerConnection.ts:612,
// packages/protocol/src/session/case/CaseClient.ts:67 at 2fc8945be). The
// session admission's identity compare stays the backstop for a handshake
// that completes before its abort is seen. Returns how many it ended.
func (b *Bridge) abortFabricInitiations(fabricIndex datatype.FabricIndex) int {
	b.initiations.mu.Lock()
	defer b.initiations.mu.Unlock()
	ended := 0
	for in := range b.initiations.running {
		if in.fabricIndex == fabricIndex {
			in.cancel(errFabricUpdated)
			ended++
		}
	}
	return ended
}

func abandon(init *CaseInitiation) {
	if init != nil && init.OnAbandoned != nil {
		init.OnAbandoned()
	}
}

// NewestPeerSessionFinder is the optional [SessionRegistry] capability
// that names the live session of a peer the peer sent on last
// (secure/operational.Manager.NewestSessionForPeer has it). Its contract,
// which livePeerLink relies on: usable is asked newest first and not
// again after its first true, whose id is the one returned.
type NewestPeerSessionFinder interface {
	NewestSessionForPeer(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, usable func(id datatype.SessionID) bool) (datatype.SessionID, bool)
}

// existingPeerSession returns the newest live session with the peer whose
// address is known, of any transport — matter.js Peer.connect returns
// `newestSession()` before it considers a new handshake.
func (b *Bridge) existingPeerSession(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID) (peerLink, bool) {
	return b.livePeerLink(fabricIndex, peerNodeID, PeerSessionRequirement{})
}

// livePeerLink returns the live session with the peer that meets req and
// whose route is known, the one the peer sent on last — matter.js
// newestSession, the highest activeTimestamp among the sessions neither
// closing nor peer-lost, optionally of one channel type
// (packages/protocol/src/peer/Peer.ts:572-592 at 2fc8945be), the
// requirement being that channel type: a required transport is the only
// one considered (:374-381, :430-438). A registry without the activity
// order falls back to the highest live id.
func (b *Bridge) livePeerLink(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, req PeerSessionRequirement) (peerLink, bool) {
	b.mu.RLock()
	reg := b.sessionRegistry
	lookup := b.sessions
	b.mu.RUnlock()
	if lookup == nil {
		return peerLink{}, false
	}
	var link peerLink
	usable := func(id datatype.SessionID) bool {
		if _, live := lookup.Lookup(id); !live {
			return false
		}
		addr, known := b.routes.peerAddr(id)
		if !known || addr == nil {
			return false
		}
		// A Large Message request needs a session that carries it: one
		// bound to a TCP connection (connectedhomeip attaches only to a
		// session with the wanted payload capability,
		// src/app/OperationalSessionSetup.cpp:75-94 at 043d5633).
		if req.LargeMessage && !carriesLargeMessages(addr) {
			return false
		}
		link = peerLink{sessionID: id, addr: addr}
		return true
	}
	if f, ok := reg.(NewestPeerSessionFinder); ok {
		if _, found := f.NewestSessionForPeer(fabricIndex, peerNodeID, usable); found {
			return link, true
		}
		return peerLink{}, false
	}
	lister, ok := reg.(PeerSessionLister)
	if !ok {
		return peerLink{}, false
	}
	ids := lister.SessionIDsForPeer(fabricIndex, peerNodeID)
	for i := len(ids) - 1; i >= 0; i-- {
		if usable(ids[i]) {
			return link, true
		}
	}
	return peerLink{}, false
}

// initiatedMessage is one Secure-Channel message the peer sent on an
// exchange this node opened.
type initiatedMessage struct {
	opcode  mrp.SCOpcode
	counter datatype.MessageCounter
	payload []byte
}

// initiatedExchange is the rendezvous of one initiated CASE exchange.
type initiatedExchange struct {
	ch chan initiatedMessage
}

// deliverInitiatedSecureChannel hands an unsecured Secure-Channel message
// the peer sent as the *responder* on an exchange this node initiated to
// the waiting handshake. Returns false when no handshake owns the exchange.
//
// The handshake is found by its [HandshakeKey]: the exchange id and the
// ephemeral node id this node chose as the initiator, which a response
// names as its destination. A message on the exchange id that names another
// initiator is not this handshake's — matter.js finds the unsecured session
// of a response by that destination node id
// (packages/protocol/src/protocol/ExchangeManager.ts:305-311 at 2fc8945be) and
// the exchange inside it (:397-400), as the responder side does here.
func (b *Bridge) deliverInitiatedSecureChannel(hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
	op := mrp.SCOpcode(proto.Opcode)
	if proto.Initiator || hdr.SessionID != 0 || op == mrp.StandaloneAckOpcode {
		return false
	}
	ex, ok := b.initiations.handshakes.Load(handshakeKeyOf(hdr, proto.ExchangeID))
	if !ok {
		return false
	}
	select {
	case ex.ch <- initiatedMessage{opcode: op, counter: hdr.MessageCounter, payload: append([]byte(nil), payload...)}:
	default: // a retransmitted duplicate while the handshake is busy; MRP re-sends it
	}
	return true
}

// runCASEInitiator drives one CASE handshake to addr over the bridge's UDP
// socket and returns the local session id. Mirrors matter.js
// CaseClient.ts:pair on an unsecured exchange: Sigma1 → Sigma2 → Sigma3 →
// StatusReport(Success), or Sigma1 → Sigma2_Resume → StatusReport(Success)
// sent by the initiator.
func (b *Bridge) runCASEInitiator(ctx context.Context, addr *net.UDPAddr, init *CaseInitiation, discovered sessionparams.Intervals) (datatype.SessionID, error) {
	exchangeID := b.nextOutboundExchangeID()
	peer := composePeerTiming(init.KnownPeerParameters, discovered)
	// Sigma1 is paced on the peer's composed timing with the peer assumed
	// idle (zero activeAt): matter.js's initiator creates its unsecured
	// session with the peer's sessionParameters
	// (packages/protocol/src/peer/PeerConnection.ts:582-586) and
	// `setActiveTimestamp: !isInitiator` (session/UnsecuredSession.ts:36),
	// and MRP paces on its idle interval (protocol/MRP.ts:172-181). The
	// peer has not authenticated, so the intervals are clamped to
	// [sessionparams.MaxUnauthenticatedInterval] for the handshake, as the
	// responder side clamps the initiator's ([handshakePeerTimingOf]).
	clampedPeer := sessionparams.ClampUnauthenticated(peer)
	timing := newHandshakePeerTiming(&clampedPeer, time.Time{})
	// The unsecured session of the initiator is identified by an
	// ephemeral source node id (Matter §4.13.2.1 / chip
	// UnauthenticatedSession); the responder addresses its replies to it,
	// and the handshake takes only replies addressed so.
	ephemeral, err := randomEphemeralNodeID()
	if err != nil {
		return 0, err
	}
	key := HandshakeKey{InitiatorNodeID: ephemeral, ExchangeID: exchangeID}
	ex := &initiatedExchange{ch: make(chan initiatedMessage, 4)}
	b.initiations.handshakes.Store(key, ex)
	defer b.initiations.handshakes.Delete(key)
	// A handshake that completes takes what it sent and the peer has not
	// acknowledged with it, before its own last message goes out. One that
	// fails drops nothing: a Sigma1 or Sigma3 still unacknowledged goes on
	// being retransmitted until it is acknowledged, its retries are spent or
	// [unsecuredEntryLifetime] is over, as on the responder side
	// ([Bridge.sendHandshakeFailureReport]), and so does the StatusReport
	// that reports the failure. The unsecured session's entries of this
	// handshake only: exchange ids are per initiator, and a secure session's
	// peer or another initiator may have picked the same one.
	abandon := func() { b.abandonHandshakeReplies(key) }

	sigma1, err := init.Initiator.GenerateSigma1()
	if err != nil {
		return 0, err
	}
	if err := b.sendInitiatedUnsecured(addr, exchangeID, ephemeral, mrp.SCOpcodeSigma1, sigma1, nil, timing); err != nil {
		return 0, err
	}

	reply, err := awaitInitiated(ctx, ex, mrp.SCOpcodeSigma2, mrp.SCOpcodeSigma2Resume)
	if err != nil {
		return 0, err
	}
	// Everything sent after the peer's reply is paced with the peer active
	// from that reply's receipt: matter.js marks the unsecured session
	// active on every message it decodes (protocol/ExchangeManager.ts:302-363
	// → session/Session.ts:142-148 notifyActivity; isPeerActive :150-152,
	// MRP.ts:181), and the CASE error report goes on the same unsecured
	// exchange (session/case/CaseClient.ts:85-94,
	// securechannel/SecureChannelMessenger.ts:170-171, :222-249).
	rxAt := b.clk().Now()
	answered := newHandshakePeerTiming(&clampedPeer, rxAt)
	switch reply.opcode {
	case mrp.SCOpcodeSigma2:
		sigma3, perr := init.Initiator.ProcessSigma2Bytes(reply.payload)
		if perr != nil {
			b.sendCASEError(addr, exchangeID, ephemeral, reply.counter, b.handshakeReplyUnacknowledged(key), answered)
			return 0, perr
		}
		answered = sigma2Timing(init.Initiator.PeerSessionParameters(), answered)
		if err := b.sendInitiatedUnsecured(addr, exchangeID, ephemeral, mrp.SCOpcodeSigma3, sigma3, &reply.counter, answered); err != nil {
			return 0, err
		}
		status, err := awaitInitiated(ctx, ex)
		if err != nil {
			return 0, err
		}
		if err := statusReportSuccess(status.payload); err != nil {
			return 0, err
		}
		abandon()
		// The responder sent its StatusReport reliably and the exchange
		// ends here, so it is acknowledged now — matter.js
		// MessageExchange sends the standalone ack of the last received
		// message when an exchange is destroyed (MessageExchange.ts destroy).
		// Unacknowledged, the responder retransmitted it until its MRP
		// budget ran out (seen against matter.js's controller).
		b.sendInitiatedAck(addr, exchangeID, ephemeral, status.counter)
	case mrp.SCOpcodeSigma2Resume:
		if perr := init.Initiator.ProcessSigma2Resume(reply.payload); perr != nil {
			b.sendCASEError(addr, exchangeID, ephemeral, reply.counter, b.handshakeReplyUnacknowledged(key), answered)
			return 0, perr
		}
		abandon()
		ok := secureChannelReport(mrp.GeneralStatusSuccess, mrp.SecureChannelStatusSuccess)
		// matter.js CaseClient: "Error sending Sigma2Resume-Success,
		// assume session still valid" — a send failure is not fatal.
		if err := b.sendInitiatedUnsecured(addr, exchangeID, ephemeral, mrp.SCOpcodeStatusReport, ok, &reply.counter, answered); err != nil {
			b.logger.DebugContext(ctx, "matter.case.initiator.resume_success_send", slog.Any("err", err))
		}
	default:
		// A Success StatusReport ended the wait; the result check below
		// decides.
	}

	result, ok := init.Initiator.Result()
	if !ok {
		return 0, errors.New("bridge: CASE initiator finished without a result")
	}
	if init.OnEstablished != nil {
		if err := init.OnEstablished(ctx, result, knownAfterHandshake(result, init.KnownPeerParameters, peer)); err != nil {
			return 0, fmt.Errorf("bridge: register initiated session: %w", err)
		}
	}
	sessionID := init.Initiator.SessionID()
	// Bound as every session is bound, its owner recorded, so it never
	// moves between transports.
	b.bindSessionRoute(sessionID, routeOf(addr))
	b.recordSessionsOpen(ctx)
	b.logger.InfoContext(ctx, "matter.case.initiator.established",
		slog.String("peer", addr.String()),
		slog.Int("session_id", int(sessionID)),
		slog.Bool("resumed", result.Resumed))
	return sessionID, nil
}

// sigma2Timing is the peer timing after a Sigma2 that verified: a Sigma2
// that states SessionParameters replaces the unsecured session's three
// intervals, each stated or the spec default, before the Sigma3 goes out
// (packages/protocol/src/session/case/CaseClient.ts:246-248, :335;
// session/Session.ts:261-266, session/SessionIntervals.ts:36-42), clamped
// for the handshake as the composed ones; without one composed stays. The
// peer stays active from the Sigma2's receipt.
func sigma2Timing(stated *sessionparams.Parameters, composed *handshakePeerTiming) *handshakePeerTiming {
	if stated == nil {
		return composed
	}
	clamped := sessionparams.ClampUnauthenticated(*stated)
	return newHandshakePeerTiming(&clamped, composed.activeAt)
}

// composePeerTiming is the peer's MRP timing as this node's initiator
// knows it before the peer answers: per interval, what the host recorded of
// the peer (known, the resumption record's parameters), else what the
// peer's operational TXT record states (discovered), else nothing — a zero
// field, which every reader takes as the spec default. Mirrors the
// interval half of matter.js's getter of the peer's session parameters
// (packages/protocol/src/peer/Peer.ts:287, the intervals :303-305:
// reported, then DNS-SD SII / SAI / SAT, then the fallback). The LIT rule of that getter (:312-320,
// idle raised to 5 s for a peer that is long-idle-time operating) is not
// applied: its input is the peer's physical properties, which the node's
// initiator does not have (notes/parity/by_design.md
// BD-Matter-InitiatorPeerTimingFromRecord).
func composePeerTiming(known *sessionparams.Parameters, discovered sessionparams.Intervals) sessionparams.Parameters {
	var p sessionparams.Parameters
	if known != nil {
		p.SessionIdleInterval = known.SessionIdleInterval
		p.SessionActiveInterval = known.SessionActiveInterval
		p.SessionActiveThreshold = known.SessionActiveThreshold
	}
	if p.SessionIdleInterval == 0 {
		p.SessionIdleInterval = durationMs32(discovered.Idle)
	}
	if p.SessionActiveInterval == 0 {
		p.SessionActiveInterval = durationMs32(discovered.Active)
	}
	if p.SessionActiveThreshold == 0 {
		p.SessionActiveThreshold = durationMs16(discovered.ActiveThreshold)
	}
	return p
}

// knownAfterHandshake is what a session the initiator opened falls back to
// for what the peer's answer left out ([CaseInitiation].OnEstablished
// known). On a resumption it is the record (matter.js overlays the record
// only there, packages/protocol/src/session/case/CaseClient.ts:185-189).
// After a full CASE it is the composed timing the handshake ran on when
// Sigma2 stated no SessionParameters (:252-255 spreads the unsecured
// session's parameters), and nothing when it stated any: matter.js then
// replaces all three intervals of the unsecured session, each stated or
// the spec default (:246-248, session/Session.ts:261-266,
// session/SessionIntervals.ts:36-42), so a struct that omits one resets it
// to the default rather than keeping the discovered value.
func knownAfterHandshake(res sigma.InitiatorResult, record *sessionparams.Parameters, composed sessionparams.Parameters) *sessionparams.Parameters {
	switch {
	case res.Resumed:
		return record
	case res.PeerSessionParams != nil:
		return nil
	default:
		return &composed
	}
}

// durationMs32 and durationMs16 are d in whole milliseconds, saturated at
// the field's width; zero stays zero (not stated).
func durationMs32(d time.Duration) uint32 {
	if d <= 0 {
		return 0
	}
	return uint32(min(d.Milliseconds(), math.MaxUint32)) //nolint:gosec // bounded by the min
}

func durationMs16(d time.Duration) uint16 {
	if d <= 0 {
		return 0
	}
	return uint16(min(d.Milliseconds(), math.MaxUint16)) //nolint:gosec // bounded by the min
}

// awaitInitiated waits for the next message on the exchange. A
// StatusReport always ends the wait; with opcodes given, any other opcode
// is skipped as a stray retransmission.
func awaitInitiated(ctx context.Context, ex *initiatedExchange, opcodes ...mrp.SCOpcode) (initiatedMessage, error) {
	for {
		select {
		case <-ctx.Done():
			return initiatedMessage{}, ctx.Err()
		case msg := <-ex.ch:
			if msg.opcode == mrp.SCOpcodeStatusReport {
				if len(opcodes) == 0 {
					return msg, nil
				}
				return msg, statusReportSuccessOr(msg.payload, ErrCaseRejected)
			}
			for _, op := range opcodes {
				if msg.opcode == op {
					return msg, nil
				}
			}
		}
	}
}

// statusReportSuccess decodes a CASE StatusReport and returns nil only for
// SessionEstablishmentSuccess.
func statusReportSuccess(payload []byte) error {
	return statusReportSuccessOr(payload, ErrCaseRejected)
}

func statusReportSuccessOr(payload []byte, failure error) error {
	r, ok := mrp.DecodeStatusReport(payload)
	if ok && r.General == mrp.GeneralStatusSuccess && onSecureChannel(r) && r.Protocol == uint16(mrp.SecureChannelStatusSuccess) {
		return nil
	}
	return fmt.Errorf("%w: general=%d protocol=%#x code=%d", failure, r.General, uint32(r.VendorID)<<16|uint32(r.ProtocolID), r.Protocol)
}

// sendCASEError reports a failed handshake to the peer, best effort —
// matter.js CaseClient.pair sends StatusReport(InvalidParam) unless the
// failure was a transport one. The report is tracked like the rest. Nothing is
// sent when sigma1Unacked: the Sigma1 still waits for its acknowledgement,
// and the handshake ends unreported ([Bridge.endHandshakeUnreported] on the
// responder side, which also says where the guard is still reached: a reply
// that does not acknowledge the Sigma1 is refused on receive).
func (b *Bridge) sendCASEError(addr *net.UDPAddr, exchangeID datatype.ExchangeID, ephemeral datatype.NodeID, ackCounter datatype.MessageCounter, sigma1Unacked bool, peer *handshakePeerTiming) {
	if sigma1Unacked {
		b.logger.Debug("matter.sc.handshake.failure_report_skipped",
			slog.String("stage", "case_initiator"),
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("reason", "reply_unacknowledged"))
		return
	}
	report := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
	if err := b.sendInitiatedUnsecured(addr, exchangeID, ephemeral, mrp.SCOpcodeStatusReport, report, &ackCounter, peer); err != nil {
		b.logger.Debug("matter.case.initiator.error_send", slog.Any("err", err))
	}
}

// sendInitiatedUnsecured ships one unsecured Secure-Channel message on an
// exchange this node initiated, reliably when the MRP tracker is wired —
// and then always tracked: it shares the unsecured session's table with
// the replies to peers' handshakes, where a full table gives up its oldest
// entry and never leaves a new message untracked ([unsecuredEntryLimit]).
// ackCounter, when non-nil, piggybacks the acknowledgement of the peer's
// last message and discharges the pump's standalone-ack obligation for it.
func (b *Bridge) sendInitiatedUnsecured(addr *net.UDPAddr, exchangeID datatype.ExchangeID, ephemeral datatype.NodeID, opcode mrp.SCOpcode, payload []byte, ackCounter *datatype.MessageCounter, peer *handshakePeerTiming) error {
	b.mu.RLock()
	listener := b.listener
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if listener == nil {
		return ErrUnsolicitedListenerMissing
	}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     uint8(opcode),
		ExchangeID: exchangeID,
		ProtocolID: mrp.SecureChannelProtocolID,
		NeedsAck:   tracker != nil,
	}
	if ackCounter != nil {
		proto.HasAck = true
		proto.AckCounter = *ackCounter
	}
	hdr := message.Header{
		SessionID:       0,
		MessageCounter:  b.nextUnsecuredCounter(),
		HasSourceNodeID: true,
		SourceNodeID:    uint64(ephemeral),
	}
	body, err := payloadBytes(proto, payload)
	if err != nil {
		return err
	}
	datagram, err := packetBytes(hdr, body)
	if err != nil {
		return err
	}
	// Tracked before it is sent, so an ack handled before Send returns is
	// not lost (bridge/reply.go sendReplyReliable).
	if tracker != nil {
		// Never refused on the unsecured session.
		_ = tracker.track(handshakeMessage(HandshakeKey{InitiatorNodeID: ephemeral, ExchangeID: exchangeID}, hdr.MessageCounter, datagram, routeOf(addr), peer), b.clk().Now())
	}
	if err := listener.Send(addr, datagram); err != nil {
		if tracker != nil {
			tracker.Untrack(0, hdr.MessageCounter)
		}
		return err
	}
	if ackCounter != nil {
		b.dischargeOwedHandshakeAck(HandshakeKey{InitiatorNodeID: ephemeral, ExchangeID: exchangeID}, true)
	}
	return nil
}

// sendInitiatedAck sends the standalone acknowledgement of counter on an
// unsecured exchange this node initiated. Best effort: a lost ack makes the
// peer retransmit, which the unsecured handler answers by nothing worse.
func (b *Bridge) sendInitiatedAck(addr *net.UDPAddr, exchangeID datatype.ExchangeID, ephemeral datatype.NodeID, counter datatype.MessageCounter) {
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	if listener == nil {
		return
	}
	proto := message.ProtocolHeader{
		Initiator:  true,
		Opcode:     uint8(mrp.StandaloneAckOpcode),
		ExchangeID: exchangeID,
		ProtocolID: mrp.SecureChannelProtocolID,
		HasAck:     true,
		AckCounter: counter,
	}
	hdr := message.Header{
		SessionID:       0,
		MessageCounter:  b.nextUnsecuredCounter(),
		HasSourceNodeID: true,
		SourceNodeID:    uint64(ephemeral),
	}
	body, err := payloadBytes(proto, nil)
	if err == nil {
		var datagram []byte
		if datagram, err = packetBytes(hdr, body); err == nil {
			err = listener.Send(addr, datagram)
		}
	}
	if err != nil {
		b.logger.Debug("matter.case.initiator.ack_send", slog.Any("err", err))
	}
	b.dischargeOwedHandshakeAck(HandshakeKey{InitiatorNodeID: ephemeral, ExchangeID: exchangeID}, true)
}

// randomEphemeralNodeID draws the initiator's ephemeral node id for the
// unsecured session: random, non-zero.
func randomEphemeralNodeID() (datatype.NodeID, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("bridge: ephemeral node id: %w", err)
		}
		if id := binary.LittleEndian.Uint64(b[:]); id != 0 {
			return datatype.NodeID(id), nil
		}
	}
}
