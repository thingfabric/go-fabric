// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// This file generalises the ADR 0008 CASE initiator (case_initiator.go) by
// exactly what a device-side server needs to reach a peer a controller
// named: a session to a node id on one of this node's fabrics, resolved as
// ADR 0008 resolves a former subscriber — and on it one Invoke at a time
// and one BDX exchange. It is still no controller role: the callers are
// cluster/core's OTA requestor (ADR 0019: a provider in DefaultOTAProviders
// or an AnnounceOTAProvider) and cluster/camera's WebRTC provider (the
// requestor that opened a session, issue #351), and no peer is reached
// that a controller did not name.
//
// Since ADR 0032 a node composes its peer path itself: a live session of
// this bridge is reused through [Bridge.LivePeerSession] (never a
// handshake), and a new one is established on the node's client stack.

// peerConnectTimeout bounds reaching a peer: matter.js
// PeerTimingParameters.defaultConnectionTimeout (packages/protocol/src/peer/
// PeerTimingParameters.ts:190, Seconds(90)), which Peer.connect applies
// when the caller names none (Peer.ts:467) — the OTA requestor's
// `peers.forAddress` names none.
const peerConnectTimeout = 90 * time.Second

// exchangeMaxPayloadSize is what one message on a UDP session carries:
// matter.js MAX_UDP_MESSAGE_SIZE (packages/general/src/net/udp/
// UdpSocket.ts:12, 1280 - 48) minus MATTER_MESSAGE_OVERHEAD
// (packages/protocol/src/protocol/MessageExchange.ts:189, 26 + 12 + the
// 16-byte MIC), as MessageExchange.maxPayloadSize computes it (:478-482),
// at effbe2151.
const exchangeMaxPayloadSize = (1280 - 48) - matterMessageOverhead

// matterMessageOverhead is matter.js MATTER_MESSAGE_OVERHEAD
// (MessageExchange.ts:189 at effbe2151, 26 + 12 + the 16-byte MIC).
const matterMessageOverhead = 26 + 12 + 16

// ErrExchangeClosed is a send or receive on an exchange already closed.
var ErrExchangeClosed = errors.New("bridge: exchange closed")

var (
	// errExchangeSessionGone is why an exchange ended when its session
	// did: the session closed ([Bridge.endSessionExchanges]), or its id
	// now names another session ([initiatedSecureExchange.boundTo]).
	errExchangeSessionGone = errors.New("bridge: the exchange's session is gone")
	// errExchangeEvicted is why an exchange ended when its session opened
	// more than [maxExchangesPerSession] ([Bridge.boundSessionExchanges]).
	errExchangeEvicted = errors.New("bridge: the exchange lost its place to a newer exchange of its session")
	// errExchangeIDsExhausted is an exchange this node cannot open: every
	// exchange id of the session is held by an open exchange it opened
	// ([Bridge.openInitiatedExchange]).
	errExchangeIDsExhausted = errors.New("bridge: every exchange id of the session is held by an open exchange")
)

// PeerSessionRequirement is what a session with a peer must offer to carry
// a request: the zero value is any live session.
type PeerSessionRequirement struct {
	// LargeMessage requires a session that carries Large Messages — one
	// bound to a TCP connection — for a command with the Large Message
	// quality (schema.CommandLargeMessage). A required transport is the
	// only one a session is taken from (matter.js
	// packages/protocol/src/peer/Peer.ts:374-381, :430-438 at effbe2151).
	LargeMessage bool
}

// LivePeerSession returns the live secure session with the node nodeID on
// the fabric fabricIndex that meets req — of any opener, this node's or the
// peer's — the one the peer sent on last; false when there is none. It
// never starts a handshake: a node establishes a missing session on its
// client stack (docs/adr/0032). Mirrors matter.js Peer.connect's reuse of
// newestSession (packages/protocol/src/peer/Peer.ts:430-450, :572-592 at
// effbe2151), whose peer holds every session of the fabric whoever opened it
// (packages/protocol/src/peer/PeerSet.ts:104, :108-110, :116-125).
func (b *Bridge) LivePeerSession(fabricIndex datatype.FabricIndex, nodeID datatype.NodeID, req PeerSessionRequirement) (*PeerSession, bool) {
	link, ok := b.livePeerLink(fabricIndex, nodeID, req)
	if !ok {
		return nil, false
	}
	return &PeerSession{b: b, link: link, req: req}, true
}

// PeerSession is a secure session with a peer of this node's server stack:
// one this node reached as the initiator or one [Bridge.LivePeerSession]
// found. It implements core.OTAProviderSession
// and camera.PeerSession.
type PeerSession struct {
	b    *Bridge
	link peerLink
	// req is what the session was selected for ([Bridge.LivePeerSession]).
	req PeerSessionRequirement
}

// PeerActivityReader is the optional [SessionRegistry] capability that
// reads a session's entry (secure/operational.Manager.Get).
type PeerActivityReader interface {
	Get(sessionID datatype.SessionID) (*operational.Entry, error)
}

// LastActivityMonotonic is when the peer last sent on the session, on the
// clock's monotonic reading (operational.Entry.LastPeerActivityMonotonic):
// the order [Bridge.LivePeerSession] selects by, comparable with another
// stack's reading on the same clock as a wall time is not across a
// wall-clock step. False when the session is gone or the registry does not
// keep it.
func (s *PeerSession) LastActivityMonotonic() (time.Duration, bool) {
	s.b.mu.RLock()
	reg := s.b.sessionRegistry
	s.b.mu.RUnlock()
	r, ok := reg.(PeerActivityReader)
	if !ok {
		return 0, false
	}
	e, err := r.Get(s.link.sessionID)
	if err != nil || e == nil {
		return 0, false
	}
	return e.LastPeerActivityMonotonic()
}

// transport is the network of the session's route as [net.Addr.Network]
// names it: "udp" for a session over the bridge's UDP socket, "tcp" for one
// bound to a TCP connection — the one transport that carries Large
// Messages.
func (s *PeerSession) transport() string {
	if s.link.addr == nil {
		return ""
	}
	if r, ok := s.link.addr.(*connRoute); ok {
		if r == nil {
			return ""
		}
		return connNetwork(r.conn)
	}
	return s.link.addr.Network()
}

// invokeStatusError is a command the peer answered with a status other
// than Success.
type invokeStatusError struct {
	status  im.StatusIB
	command datatype.CommandID
}

func (e *invokeStatusError) Error() string {
	if e.status.HasClusterStatus {
		return fmt.Sprintf("bridge: command 0x%02x answered %s (cluster status %d)", e.command, e.status.Status, e.status.ClusterStatus)
	}
	return fmt.Sprintf("bridge: command 0x%02x answered %s", e.command, e.status.Status)
}

// MatterStatusCode implements [im.StatusCodeError].
func (e *invokeStatusError) MatterStatusCode() contract.Status { return e.status.Status }

// Invoke implements [core.OTAProviderSession]: one InvokeRequest on a new
// exchange, the InvokeResponse awaited for as long as matter.js's exchange
// waits for a peer's response ([Bridge.chunkStatusResponseTimeout]); a
// response missing at that deadline reports the peer lost while it sent
// nothing on the exchange ([initiatedSecureExchange.Receive]).
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:899-908 at effbe2151
// (#nextMessage: the default timeout, calculateMaximumPeerResponseTime).
// A command answered with data returns its fields; one answered with
// Success returns nil; any other status is an error carrying it
// ([im.StatusCodeError]). A request larger than one message of the
// session is [camera.ErrPayloadTooLarge] and is not sent: over UDP a
// request beyond [exchangeMaxPayloadSize], over a TCP connection one beyond
// the connection's largest message, bounded by the MaxTcpMessageSize the
// session's peer stated ([initiatedSecureExchange.MaxPayloadSize]); and a
// request for a session that carries large messages
// ([PeerSessionRequirement]) on one that does not. A node's peer path
// selects a TCP session for a Large Message command (docs/adr/0032). The
// sentinel has one home, cluster/camera, where a camera host — which
// signals through camera.Provider — recognises it with that package alone
// (#722).
func (s *PeerSession) Invoke(ctx context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, commandID datatype.CommandID, fields spec.Encodable) (*spec.Node, error) {
	if s.req.LargeMessage && !routeCarriesLargeMessages(s.link.addr) {
		return nil, fmt.Errorf("%w: command 0x%02x needs a session that carries large messages", camera.ErrPayloadTooLarge, commandID)
	}
	ex, err := s.b.openInitiatedExchange(s.link)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ex.Close() }()

	enc := tlv.NewEncoder()
	im.MarshalInvokeRequestTLV(enc, im.InvokeRequest{Invokes: []im.CommandInvocation{{
		Path:   im.ConcreteCommandPath{Endpoint: endpoint, Cluster: clusterID, Command: commandID},
		Fields: fields,
	}}}, func(enc *tlv.Encoder, tag tlv.Tag, v any) {
		if f, ok := v.(spec.Encodable); ok && f != nil {
			f.EncodeTLV(enc, tag)
			return
		}
		enc.StartStruct(tag)
		_ = enc.EndContainer()
	})
	payload, err := enc.Bytes()
	if err != nil {
		return nil, err
	}
	if limit := ex.MaxPayloadSize(); len(payload) > limit {
		return nil, fmt.Errorf("%w: command 0x%02x of %d bytes, the session carries %d", camera.ErrPayloadTooLarge, commandID, len(payload), limit)
	}
	if err := ex.Send(ctx, im.InteractionModelProtocolID, im.OpcodeInvokeRequest, payload); err != nil {
		return nil, err
	}
	// The response time is the receive's own timer: only it reports the
	// peer lost (bdx.ErrPeerMessageMissing, review #113).
	waitCtx, cancel := clock.WithTimeoutCause(ctx, s.b.clk(), s.b.chunkStatusResponseTimeout(ex.route(), s.link.sessionID), bdx.ErrPeerMessageMissing)
	defer cancel()
	for {
		msg, err := ex.Receive(waitCtx)
		if err != nil {
			return nil, err
		}
		if msg.ProtocolID != im.InteractionModelProtocolID {
			continue
		}
		switch msg.Opcode {
		case im.OpcodeStatusResponse:
			sr, err := im.UnmarshalStatusResponseTLV(tlv.NewDecoder(msg.Payload))
			if err != nil {
				return nil, err
			}
			return nil, &invokeStatusError{status: im.StatusIB{Status: sr.Status}, command: commandID}
		case im.OpcodeInvokeResponse:
			return decodeInvokeResult(msg.Payload, commandID)
		}
	}
}

// decodeInvokeResult takes the one response of a single-command invoke,
// whatever path it names: the response is attributed to the one request,
// as matter.js attributes the response of a single command by its
// singleCommandRef and only logs its path
// (packages/protocol/src/action/client/ClientInteraction.ts:532, :557-558
// at effbe2151). Comparing the path would be ahead of matter.js (review
// II, R2-P6-err-0313).
func decodeInvokeResult(payload []byte, commandID datatype.CommandID) (*spec.Node, error) {
	resp, err := im.UnmarshalInvokeResponseTLV(tlv.NewDecoder(payload), func(_ im.CommandPath, dec *tlv.Decoder, el tlv.Element) (any, error) {
		if !el.IsContainer {
			return nil, errors.New("bridge: command response fields are not a structure")
		}
		n, err := spec.ReadContainer(dec, el)
		if err != nil {
			return nil, err
		}
		return &n, nil
	})
	if err != nil {
		return nil, err
	}
	if len(resp.Responses) == 0 {
		return nil, errors.New("bridge: InvokeResponse without a response")
	}
	r := resp.Responses[0]
	if r.IsStatus {
		if r.Status.Status.IsSuccess() {
			return nil, nil
		}
		return nil, &invokeStatusError{status: r.Status, command: commandID}
	}
	n, ok := r.Response.(*spec.Node)
	if !ok {
		return nil, errors.New("bridge: command response without fields")
	}
	return n, nil
}

// OpenExchange implements [core.OTAProviderSession]: a new exchange this
// node initiates on the session, for BDX (matter.js
// ClientNodeInteraction.initBdx → BdxMessenger over a fresh exchange).
func (s *PeerSession) OpenExchange(context.Context) (bdx.Exchange, error) {
	return s.b.openInitiatedExchange(s.link)
}

// secureExchangeKey keys an exchange this node opened on a secure session
// in resumptionState.initiated; the CASE handshake's unsecured exchanges
// are keyed by their bare exchange id there, so the two never collide.
type secureExchangeKey struct {
	sessionID  datatype.SessionID
	exchangeID datatype.ExchangeID
}

// initiatedSecureExchange is an exchange this node opened on a secure
// session; it implements [bdx.Exchange]. The receive path hands it every
// message the peer sends on it ([Bridge.deliverInitiatedSecure]).
type initiatedSecureExchange struct {
	b          *Bridge
	sessionID  datatype.SessionID
	addr       net.Addr
	exchangeID datatype.ExchangeID
	// session is the session the exchange was opened on. A session id is
	// handed out again once its session closed, so the id alone does not
	// name it: a message or a send under the id finds another session
	// object once the session closed, and the exchange ends instead of
	// passing to that session ([initiatedSecureExchange.boundTo]). nil on
	// an exchange built without a session lookup (tests).
	session *channel.Session
	// lastActive orders the exchanges of a session by their latest
	// message, in or out ([Bridge.boundSessionExchanges]): a value of
	// bdxRouting.activity.
	lastActive atomic.Uint64
	// registeredBefore bounds the peer-loss sweep this exchange may
	// trigger: the session registry's registration count read when the
	// exchange was opened, after its session was looked up — the
	// exchange's own session registered before it, a session the peer
	// established since did not and is not what went unanswered
	// ([Bridge.closeLostPeer]). counted reports that the registry gave
	// one ([PeerLossOrder]).
	// Mirrors matter.js packages/protocol/src/protocol/ExchangeManager.ts:623 at effbe2151
	// (registeredBefore = registrationCount at the exchange context's creation).
	registeredBefore uint64
	counted          bool
	// createdAt is the exchange's creation on the wall clock.
	createdAt time.Time
	// responder is set on an exchange the peer opened (bdx_responder.go):
	// this node answers on it with the I flag clear.
	responder bool
	// turn tracks how far the responder consumed what was delivered to it
	// (bdx_responder.go, responderTurn); nil on an exchange this node
	// opened.
	turn      *responderTurn
	in        chan bdx.Message
	done      chan struct{}
	closeOnce sync.Once
	// cause is why the exchange ended when it did not end by Close: the
	// reliable tracker gave up on a message it sent (fail).
	cause atomic.Pointer[error]
	// lastTracked is the message counter of the exchange's last reliable
	// message plus one, zero before the first: a send after that message was
	// given up ends unsent, also before the exchange is ended
	// ([initiatedSecureExchange.Send]).
	lastTracked atomic.Uint64
	// peerMargin (nanoseconds) is the additional MRP delay of every
	// message this exchange sends ([initiatedSecureExchange.SetPeerAdditionalMrpDelay]).
	peerMargin atomic.Int64
	// notify is the [bdx.ReceiveNotifier] callback the outbound flow
	// installs; the receive path calls it before it queues a message.
	notify atomic.Pointer[func(bdx.Message)]
	// protocol is the exchange's protocol id plus one, 0 before it has
	// one: the protocol of its first message — the first this node sent
	// on an exchange it opened ([initiatedSecureExchange.Send]), the
	// peer's *Init on one the peer opened (bdx_responder.go). The liveness
	// kick runs on a BDX exchange only (matter.js #protocolId,
	// MessageExchange.ts:594 at effbe2151).
	protocol atomic.Uint32
	// received counts the messages the peer sent on the exchange — every
	// authenticated one, a standalone acknowledgement and a duplicate
	// included ([Bridge.noteInitiatedReceived]). While it is zero, a
	// message given up reports the peer lost
	// ([Bridge.handleInitiatedPeerLoss]). Mirrors matter.js
	// packages/protocol/src/protocol/MessageExchange.ts:490 at effbe2151
	// (onMessageReceived: #messageReceivedCounter++ first).
	received atomic.Uint64
}

// OnReceive implements [bdx.ReceiveNotifier]: fn is called with every
// message the receive path queues for Receive, just before it is queued
// ([initiatedSecureExchange.enqueue]) — so a transfer finished by its
// final BlockAckEof is finished before the session's next datagram is
// dispatched.
func (e *initiatedSecureExchange) OnReceive(fn func(bdx.Message)) { e.notify.Store(&fn) }

// ended reports whether the exchange ended (Close, or fail).
func (e *initiatedSecureExchange) ended() bool {
	select {
	case <-e.done:
		return true
	default:
		return false
	}
}

// enqueue queues msg for Receive and reports whether it did. The receive
// notifier hears of msg first, so the flow acts on it before Receive can
// return it — but only when it is queued: a full queue, or an ended
// exchange, drops msg without telling the notifier ([bdx.ReceiveNotifier]).
// A session's messages arrive one at a time on its ordered turn
// (ServeOrdered, message.SessionOrderKey), so the room checked before the
// notifier is the room the send finds.
func (e *initiatedSecureExchange) enqueue(msg bdx.Message) bool {
	if e.ended() || len(e.in) == cap(e.in) {
		return false
	}
	e.touch()
	if fn := e.notify.Load(); fn != nil {
		(*fn)(msg)
	}
	select {
	case e.in <- msg:
		return true
	default:
		return false
	}
}

// SetPeerAdditionalMrpDelay sets the margin every later message of the
// exchange adds to the peer's MRP base interval before the backoff
// amplifies it. Mirrors matter.js MessageExchange.peerAdditionalMrpDelay
// (MessageExchange.ts:390-392 at effbe2151), the setter for an exchange the
// peer initiated, which the BDX responder calls on an inbound init
// (BdxProtocol.ts:227-229). It implements [bdx.MrpDelayExchange].
func (e *initiatedSecureExchange) SetPeerAdditionalMrpDelay(d time.Duration) {
	e.peerMargin.Store(int64(max(d, 0)))
}

var (
	_ bdx.Exchange         = (*initiatedSecureExchange)(nil)
	_ bdx.MrpDelayExchange = (*initiatedSecureExchange)(nil)
	_ bdx.ReceiveNotifier  = (*initiatedSecureExchange)(nil)
)

// fail ends the exchange because a message it sent was never
// acknowledged: a pending Receive and every later Send return err.
// Mirrors matter.js MessageExchange.send (MessageExchange.ts:604-624),
// whose await of the reliable send throws once the retransmissions are
// exhausted — a BDX transfer whose peer went away fails within the MRP
// backoff instead of waiting out the 5-minute transfer idle timeout
// (BdxMessenger.ts:55).
func (e *initiatedSecureExchange) fail(err error) {
	e.cause.CompareAndSwap(nil, &err)
	_ = e.Close()
}

// closedErr is what an operation on the ended exchange returns.
func (e *initiatedSecureExchange) closedErr() error {
	if c := e.cause.Load(); c != nil {
		return fmt.Errorf("%w: %w", ErrExchangeClosed, *c)
	}
	return ErrExchangeClosed
}

// touch records activity on the exchange ([Bridge.boundSessionExchanges]).
func (e *initiatedSecureExchange) touch() {
	if e.b != nil {
		e.lastActive.Store(e.b.bdx.activity.Add(1))
	}
}

// boundTo reports whether sess — what the session lookup holds under the
// exchange's session id now — is the session the exchange was opened on.
// When it is not, the session closed and its id went to another session:
// the exchange ends ([errExchangeSessionGone]) rather than take that
// session's messages or seal its own under that session's keys (review II,
// R2-P6-sec-0302).
func (e *initiatedSecureExchange) boundTo(sess *channel.Session, live bool) bool {
	if e.session == nil || (live && sess == e.session) {
		return true
	}
	e.fail(errExchangeSessionGone)
	return false
}

// sessionNow is the session the lookup holds under the exchange's session
// id, and whether it holds one.
func (b *Bridge) sessionNow(sessionID datatype.SessionID) (*channel.Session, bool) {
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if sessions == nil {
		return nil, false
	}
	return sessions.Lookup(sessionID)
}

func (b *Bridge) openInitiatedExchange(link peerLink) (*initiatedSecureExchange, error) {
	b.mu.RLock()
	sessions := b.sessions
	registry := b.sessionRegistry
	b.mu.RUnlock()
	if sessions == nil {
		return nil, ErrUnsolicitedSessionMissing
	}
	sess, ok := sessions.Lookup(link.sessionID)
	if !ok {
		return nil, ErrUnsolicitedSessionMissing
	}
	ex := &initiatedSecureExchange{
		b: b, sessionID: link.sessionID, addr: link.addr, session: sess,
		createdAt: b.clk().Now(), in: make(chan bdx.Message, 16), done: make(chan struct{}),
	}
	// The count is read after the lookup: the session found is below it.
	if order, ok := registry.(PeerLossOrder); ok {
		ex.registeredBefore, ex.counted = order.RegistrationCount(), true
	}
	ex.touch()
	// The id skips one an open exchange this node opened on the session
	// holds, so the counter coming round never gives two open exchanges
	// one key (review II, R2-P2-ctr-03). Every id held means 65536 open
	// exchanges on one session, past any bound; the open fails.
	for range 1 << 16 {
		ex.exchangeID = b.nextOutboundExchangeID()
		if _, held := b.resumption.initiated.LoadOrStore(secureExchangeKey{sessionID: ex.sessionID, exchangeID: ex.exchangeID}, ex); !held {
			b.boundSessionExchanges(ex.sessionID, ex)
			return ex, nil
		}
	}
	return nil, errExchangeIDsExhausted
}

// PeerLossOrder is the optional [SessionRegistry] capability that cuts a
// lost peer's sessions by registration order: the count an exchange takes
// when it opens, and the sweep that force-closes every session of the peer
// registered before it (secure/operational.Manager.RegistrationCount,
// Manager.ClosePeerLostBefore). [Bridge.closeLostPeer] prefers it; a
// registry without it loses only the lost exchange's session on a peer
// loss, the peer's other sessions stay open.
type PeerLossOrder interface {
	RegistrationCount() uint64
	ClosePeerLostBefore(fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, registeredBefore uint64) int
}

// handleInitiatedPeerLoss is the outbound-reliable tracker giving up on a
// message of an exchange this node opened. The exchange ends; and when
// the peer never sent a message on it, the peer is lost: every session
// with that peer is force-closed — the next connection to the peer
// then runs a fresh CASE instead of reusing a session the peer no longer
// knows (a provider restarted under the same node id answers nothing on
// the old keys). An exchange the peer answered — an acknowledgement is
// enough — was reachable, and its give-up closes no session (the
// exchange's received count, [Bridge.noteInitiatedReceived]). Mirrors
// matter.js packages/protocol/src/protocol/MessageExchange.ts:656-666 at
// effbe2151 (send: a peer communication error → context.peerLost, only
// when #reportsPeerLoss) and :670-681 (#reportsPeerLoss: only while
// #messageReceivedCounter === 0, "Only if we never heard from it on this
// exchange") → ExchangeManager.ts:630-652 (a commissioned peer:
// SessionManager.handlePeerLoss for the peer address; otherwise the
// session alone) → SessionManager.ts:742-748, :812-838: the sessions
// registered after the exchange context was created are kept
// (registeredBefore, ExchangeManager.ts:623; [Bridge.closeLostPeer]).
// An exhausted counter of a subscription report is no peer loss
// ([Bridge.noteReportUndelivered]).
func (b *Bridge) handleInitiatedPeerLoss(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) {
	raw, ok := b.resumption.initiated.Load(secureExchangeKey{sessionID: sessionID, exchangeID: exchangeID})
	if !ok {
		return
	}
	ex, ok := raw.(*initiatedSecureExchange)
	if !ok {
		return
	}
	// The exhaustion is the exchange's cause, recorded before the peer's
	// sessions close: their close reaches [Bridge.SessionClosed], which
	// ends the session's exchanges as gone, and the first cause recorded
	// is the one the exchange reports.
	exhausted := mrp.ErrMaxRetransmissionsReached
	ex.cause.CompareAndSwap(nil, &exhausted)
	if ex.received.Load() == 0 {
		b.closeLostPeer(ex, "max retransmissions reached on an exchange this node opened")
	} else if b.logger != nil {
		b.logger.Debug("matter.exchange.initiated.given_up",
			slog.Int("session_id", int(sessionID)),
			slog.Int("exchange_id", int(exchangeID)),
			slog.String("hint", "the peer answered on this exchange; no peer loss"))
	}
	ex.fail(mrp.ErrMaxRetransmissionsReached)
}

// noteInitiatedReceived counts a message the peer sent as the responder on
// a secure exchange this node opened ([initiatedSecureExchange.received]):
// every authenticated one, before any rule of the exchange looks at it —
// a standalone acknowledgement, a duplicate and a message the receive
// rules refuse count too, as matter.js increments the counter before its
// protocol check and its ack rules
// (packages/protocol/src/protocol/MessageExchange.ts:490, :505-509,
// :534-548 at effbe2151). A message on an exchange whose session was
// replaced under the same id is not counted: boundTo fails that stale
// exchange here with errExchangeSessionGone, as any other path that
// finds it would.
func (b *Bridge) noteInitiatedReceived(hdr *message.Header, proto message.ProtocolHeader) {
	if hdr.SessionID == 0 || proto.Initiator {
		return
	}
	raw, ok := b.resumption.initiated.Load(secureExchangeKey{sessionID: hdr.SessionID, exchangeID: proto.ExchangeID})
	if !ok {
		return
	}
	ex, ok := raw.(*initiatedSecureExchange)
	if !ok || !ex.boundTo(b.sessionNow(hdr.SessionID)) {
		return
	}
	ex.received.Add(1)
}

// closeLostPeer force-closes the sessions of the peer of ex's session that
// registered before ex opened — every one with a commissioned peer, the
// session alone without a fabric or node id. The sessions' subscriptions
// fall with them through the registry's close hook. The registry's
// registration order cuts them ([PeerLossOrder]) when ex took a count from
// it; one without closes ex's session alone. why is the cause, for the log.
// Mirrors matter.js packages/protocol/src/protocol/ExchangeManager.ts:635-645 at effbe2151
// (no fabric or node id: the session alone),
// packages/protocol/src/protocol/ExchangeManager.ts:648-652 at effbe2151
// (else SessionManager.handlePeerLoss with registeredBefore),
// packages/protocol/src/session/SessionManager.ts:812-838 at effbe2151
// (#handlePeerLoss: the cutoff, the loop over the registered sessions).
func (b *Bridge) closeLostPeer(ex *initiatedSecureExchange, why string) {
	sessionID, exchangeID := ex.sessionID, ex.exchangeID
	b.mu.RLock()
	sessions := b.sessions
	registry := b.sessionRegistry
	b.mu.RUnlock()
	if sessions == nil || registry == nil {
		return
	}
	sess, live := sessions.Lookup(sessionID)
	if !live {
		return
	}
	peerNodeID := sess.PeerNodeID()
	// The fabric comes from the session's descriptor; the peer node from
	// the session itself, which fixes it when the session is built. An
	// unknown session has fabric 0.
	d, _ := describeSessionWith(sessions, sessionID)
	fabricIndex := d.Fabric
	closed := 0
	order, ordered := registry.(PeerLossOrder)
	commissioned := fabricIndex != 0 && peerNodeID != 0
	switch {
	case commissioned && ordered && ex.counted:
		closed = order.ClosePeerLostBefore(fabricIndex, peerNodeID, ex.registeredBefore)
	default:
		if err := registry.Close(sessionID); err == nil {
			closed = 1
		}
	}
	if b.logger != nil {
		b.logger.Info("matter.session.peer_lost",
			slog.Int("session_id", int(sessionID)),
			slog.Int("exchange_id", int(exchangeID)),
			slog.Int("fabric_index", int(fabricIndex)),
			slog.Uint64("node_id", uint64(peerNodeID)),
			slog.Int("closed", closed),
			slog.String("hint", why+"; the peer's sessions are force-closed"))
	}
}

// deliverInitiatedSecure hands a message the peer sent as the responder on
// a secure exchange this node opened to that exchange. Returns false when
// no such exchange is open, leaving the message to the ordinary dispatch.
// Acknowledgements are handled before this point and are not handed on.
func (b *Bridge) deliverInitiatedSecure(hdr *message.Header, proto message.ProtocolHeader, payload []byte) bool {
	if hdr.SessionID == 0 || proto.Initiator {
		return false
	}
	if isStandaloneAck(proto) {
		return false
	}
	raw, ok := b.resumption.initiated.Load(secureExchangeKey{sessionID: hdr.SessionID, exchangeID: proto.ExchangeID})
	if !ok {
		return false
	}
	ex, ok := raw.(*initiatedSecureExchange)
	if !ok {
		return false
	}
	if !ex.boundTo(b.sessionNow(hdr.SessionID)) {
		// The exchange's session closed and its id names another
		// session now: the message is that session's, for the ordinary
		// dispatch.
		return false
	}
	msg := bdx.Message{ProtocolID: proto.ProtocolID, Opcode: proto.Opcode, Payload: append([]byte(nil), payload...)}
	if !ex.enqueue(msg) && !ex.ended() {
		b.logger.Debug("matter.exchange.initiated.overflow",
			slog.Int("session_id", int(hdr.SessionID)), slog.Int("exchange_id", int(proto.ExchangeID)))
	}
	return true
}

// route is where the exchange's messages go: the session's current route
// (a TCP connection it is bound to, or its newest UDP address), the
// link's address otherwise.
func (e *initiatedSecureExchange) route() net.Addr {
	return e.b.currentPeerAddr(e.sessionID, e.addr)
}

// Reliable reports whether the exchange runs over a reliable connection
// (TCP) — the Go form of matter.js's `messenger.channel.type === "tcp"`,
// on which the OTA requestor picks its BDX block size
// (OtaSoftwareUpdateRequestorServer.ts:975-976). A session never moves
// between transports (bindSessionRoute), so the answer holds for the
// exchange's life.
func (e *initiatedSecureExchange) Reliable() bool {
	r, ok := e.route().(*connRoute)
	return ok && r != nil && r.conn != nil && r.conn.Reliable()
}

// Send implements [bdx.Exchange]: one message on the exchange, reliable
// when the MRP tracker is wired and the route is not a reliable
// connection (MRP is off over TCP, [routeUsesMRP]), piggybacking the
// acknowledgement owed on the exchange.
//
// A reliable send first waits until the exchange's previous message is
// acknowledged: an exchange has one message in flight, and the newer one
// never takes the older one's retransmissions (a ReceiveAccept lost before
// the first Block of a sender-driven transfer is retransmitted). A give-up
// of the previous message ends the send unsent with
// [mrp.ErrMaxRetransmissionsReached] (or the ended exchange's error), and so
// do the exchange's end and ctx's. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:800 and :844-852 at
// effbe2151 (send sets #sentMessageToAck and does not return before its
// acknowledgement; a send while one is set throws, :715-719, which the
// tracker's refusal keeps for a concurrent send —
// [outboundReliableTracker.trackKickable]; the give-up rejects the
// ack wait and leaves #sentMessageToAck set, :995-1000); review II, phase 7,
// decisions 276, 283. While it waits, the responder counts as waiting for the
// peer ([responderTurn]), so the session's next message — the
// acknowledgement — is dispatched.
func (e *initiatedSecureExchange) Send(ctx context.Context, protocolID uint16, opcode uint8, payload []byte) error {
	select {
	case <-e.done:
		return e.closedErr()
	default:
	}
	b := e.b
	b.mu.RLock()
	listener := b.listener
	sessions := b.sessions
	tracker := b.outboundReliable
	b.mu.RUnlock()
	dest := e.route()
	if !routeUsesMRP(dest) {
		tracker = nil
	}
	if tracker != nil {
		// A give-up of the exchange's last message ends every later send,
		// also one that begins between the tracker's drop and the
		// exchange's end, where there is nothing left to wait on.
		if last := e.lastTracked.Load(); last != 0 && tracker.Abandoned(e.sessionID, datatype.MessageCounter(last-1)) { //nolint:gosec // last-1 is a counter stored from a uint32
			if e.ended() {
				return e.closedErr()
			}
			return mrp.ErrMaxRetransmissionsReached
		}
		// The counter is taken after the wait: the encryption below
		// allocates it.
		if err := tracker.waitExchangeFree(ctx, e.sessionID, e.exchangeID, roleOf(!e.responder), e.done, e.turn.waiting); err != nil {
			if e.ended() {
				return e.closedErr()
			}
			return err
		}
		dest = e.route()
	}
	if listener == nil && !isConnRoute(dest) {
		return ErrUnsolicitedListenerMissing
	}
	if sessions == nil {
		return ErrUnsolicitedSessionMissing
	}
	sess, ok := sessions.Lookup(e.sessionID)
	if !e.boundTo(sess, ok) {
		return e.closedErr()
	}
	if !ok {
		return ErrUnsolicitedSessionMissing
	}
	e.touch()
	proto := message.ProtocolHeader{
		Initiator:  !e.responder,
		Opcode:     opcode,
		ExchangeID: e.exchangeID,
		ProtocolID: protocolID,
		NeedsAck:   tracker != nil,
	}
	if counter, owed := b.takeOwedAck(e.sessionID, e.exchangeID, !e.responder); owed {
		proto.HasAck, proto.AckCounter = true, counter
	}
	e.protocol.CompareAndSwap(0, uint32(protocolID)+1)
	body, err := payloadBytes(proto, payload)
	if err != nil {
		return err
	}
	hdr := secureHeader(sess, e.sessionID)
	enc, err := b.encryptSecureOutbound(sess, e.sessionID, &hdr, body)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnsolicitedEncrypt, err)
	}
	datagram, err := packetBytes(hdr, enc.Ciphertext)
	if err != nil {
		return err
	}
	sentAt := e.b.clk().Now()
	if tracker != nil {
		if err := e.track(tracker, proto, hdr.MessageCounter, datagram, dest, sentAt); err != nil {
			return err
		}
	}
	if err := e.b.sendRouted(listener, dest, e.sessionID, datagram); err != nil {
		if tracker != nil {
			tracker.Untrack(e.sessionID, hdr.MessageCounter)
		}
		if isConnRoute(dest) {
			// A send on a connection that is gone is the reliable
			// transport's "retransmissions exhausted": the peer is lost
			// on that session when the exchange never heard from it, as
			// matter.js's send reports peerLost on a failed send
			// (MessageExchange.ts:656-666, :674-681 at effbe2151) — the
			// next connection to the peer runs a fresh CASE.
			b.handleInitiatedPeerLoss(e.sessionID, e.exchangeID)
		}
		return err
	}
	if tracker != nil {
		tracker.markSent(e.sessionID, hdr.MessageCounter, sentAt)
	}
	return nil
}

// track records the reliable message counter of the exchange, sent with
// proto, for retransmission ([initiatedSecureExchange.Send]), with what the
// liveness kick reads of the exchange ([exchangeKick]).
func (e *initiatedSecureExchange) track(tracker *outboundReliableTracker, proto message.ProtocolHeader, counter datatype.MessageCounter, datagram []byte, dest net.Addr, at time.Time) error {
	kick := &exchangeKick{bdx: e.isBDX(), hasAck: proto.HasAck, ackCounter: proto.AckCounter, ended: e.ended}
	if err := tracker.trackKickable(counter, e.sessionID, e.exchangeID, !e.responder, datagram, dest, at, time.Duration(e.peerMargin.Load()), kick); err != nil {
		// A concurrent send on the exchange took its place since the
		// wait: this message is not sent.
		return err
	}
	e.lastTracked.Store(uint64(counter) + 1)
	// The session may have closed since the check above, its entries
	// dropped by the purge before this one was tracked: the entry is
	// taken back and the exchange ends, so none of a closed session
	// stays under its bare id (R2-P6-sec-0302).
	if now, live := e.b.sessionNow(e.sessionID); e.session != nil && (!live || now != e.session) {
		tracker.Untrack(e.sessionID, counter)
		e.fail(errExchangeSessionGone)
		return e.closedErr()
	}
	return nil
}

// isBDX reports whether the exchange's protocol is BDX
// ([initiatedSecureExchange.protocol]).
func (e *initiatedSecureExchange) isBDX() bool {
	return e.protocol.Load() == uint32(bdx.ProtocolID)+1
}

// Receive implements [bdx.Exchange]. When the receive's own response timer
// ends ctx — its cause is [bdx.ErrPeerMessageMissing] — before a message
// arrived on an exchange this node opened, and the peer never sent one on
// it, the peer is lost as on a give-up of a message the exchange sent
// ([Bridge.handleInitiatedPeerLoss]) — over MRP an acknowledged send has
// counted the acknowledgement, so this reports where no MRP runs. The own
// timer is the one the receiver starts for the wait: the response time of
// a command ([PeerSession.Invoke]), the BDX idle timeout
// (bdx.Messenger.Next). A deadline ctx inherits from further up, and a
// cancelled ctx, are no evidence of the peer and report nothing, nor does
// an exchange the peer opened (responder) — review #113. matter.js reports
// peer loss by the class of the abort's cause (MessageExchange.ts:886-887
// at effbe2151, causedBy TransientPeerCommunicationError), and its own
// timer is the one source of that class in nextMessage (:914-916,
// PeerMessageMissingError); a caller's abort rejects with its own reason
// and reports nothing unless that reason is of that class or carries
// one in its cause chain (causedBy, packages/general/src/util/Error.ts:58-81
// at effbe2151: instanceof :63-67, the cause chain :69).
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:882-892 at effbe2151
// (nextMessage: peerLost on a TransientPeerCommunicationError under #reportsPeerLoss),
// packages/protocol/src/protocol/MessageExchange.ts:670-681 at effbe2151
// (#reportsPeerLoss: only while #messageReceivedCounter === 0).
func (e *initiatedSecureExchange) Receive(ctx context.Context) (bdx.Message, error) {
	e.turn.waiting()
	select {
	case msg := <-e.in:
		e.turn.took()
		return msg, nil
	case <-e.done:
		return bdx.Message{}, e.closedErr()
	case <-ctx.Done():
		if errors.Is(context.Cause(ctx), bdx.ErrPeerMessageMissing) && !e.responder && e.received.Load() == 0 {
			e.b.receiveTimedOut(e)
		}
		return bdx.Message{}, ctx.Err()
	}
}

// receiveTimedOut is the peer loss of a receive on ex that timed out
// ([initiatedSecureExchange.Receive]): ex is looked up as an exchange this
// node opened, so one already ended and dropped reports nothing. Unlike a
// give-up, the exchange itself is not ended here: matter.js's nextMessage
// rethrows and leaves the exchange to its session's close.
func (b *Bridge) receiveTimedOut(ex *initiatedSecureExchange) {
	raw, ok := b.resumption.initiated.Load(secureExchangeKey{sessionID: ex.sessionID, exchangeID: ex.exchangeID})
	if !ok || raw != ex || !ex.boundTo(b.sessionNow(ex.sessionID)) {
		return
	}
	b.closeLostPeer(ex, "no response before the receive deadline on an exchange this node opened")
}

// MaxPayloadSize implements [bdx.Exchange]: the channel's maximum less the
// message overhead, as matter.js MessageExchange.maxPayloadSize computes
// it (packages/protocol/src/protocol/MessageExchange.ts:478-482 at
// effbe2151) — over UDP [exchangeMaxPayloadSize], over a TCP connection the
// connection's largest message (tcp.Conn.MaxMessageSize,
// MAX_TCP_MESSAGE_SIZE without the length prefix, TcpChannel.ts:37-41)
// capped at the MaxTcpMessageSize the session's peer stated, less the same
// overhead: matter.js's MessageChannel.maxPayloadSize caps a TCP channel at
// Session.peerMaxTcpMessageSize (MessageChannel.ts:86-92), never below the
// UDP size (Session.ts:237-239). [Bridge.invokeMaxPayloadSize] computes
// it, the bound a reply on the session keeps too ([Bridge.chunkLimitsFor]).
func (e *initiatedSecureExchange) MaxPayloadSize() int {
	return e.b.invokeMaxPayloadSize(e.route(), e.sessionID)
}

// invokeMaxPayloadSize is the largest payload one message of a request's
// exchange carries, for the invoke subject ([contract.Subject.MaxPayload]) and
// for an exchange of the session this node opens or answers on
// ([initiatedSecureExchange.MaxPayloadSize]): the route's message limit
// ([Bridge.connMessageLimit] — over TCP the connection's maximum bounded
// by the peer's, matter.js MessageChannel.maxPayloadSize) less
// MATTER_MESSAGE_OVERHEAD (packages/protocol/src/protocol/MessageExchange.ts:478-482
// at effbe2151), and [exchangeMaxPayloadSize] over UDP; never below that.
func (b *Bridge) invokeMaxPayloadSize(route net.Addr, sessionID datatype.SessionID) int {
	if r, ok := route.(*foreignRoute); ok {
		if !r.session.LargeMessages() {
			return exchangeMaxPayloadSize
		}
		return max(r.session.MaxPayload(), exchangeMaxPayloadSize)
	}
	size, ok := b.connMessageLimit(route, sessionID)
	if !ok {
		return exchangeMaxPayloadSize
	}
	return max(size-matterMessageOverhead, exchangeMaxPayloadSize)
}

// Close implements [bdx.Exchange]: the exchange stops receiving, and an
// acknowledgement still owed on it goes out now — matter.js
// MessageExchange sends the standalone ack of the last received message
// when an exchange is destroyed, as the CASE initiator does
// (case_initiator.go). A reliable message still unacknowledged keeps its
// retransmissions.
func (e *initiatedSecureExchange) Close() error {
	e.closeOnce.Do(func() {
		close(e.done)
		// Its own entry only: the key may name a newer exchange by now.
		key := secureExchangeKey{sessionID: e.sessionID, exchangeID: e.exchangeID}
		if e.responder {
			e.b.bdx.exchanges.CompareAndDelete(key, e)
		} else {
			e.b.resumption.initiated.CompareAndDelete(key, e)
		}
		e.b.expediteDuplicateAck(e.sessionID, e.exchangeID, !e.responder)
		e.b.runAckPumpOnce(e.b.clk().Now())
	})
	return nil
}
