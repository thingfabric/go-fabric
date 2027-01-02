// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors surfaced by the receive pipeline. They are not returned to
// callers (datagrams arrive on a UDP handler with no error channel)
// — they exist so the bridge can attach them to slog records via
// [slog.String]("err", err.Error()) for diagnostics.
var (
	// ErrUnknownProtocol is logged when ProtocolHeader.ProtocolID is
	// neither [im.InteractionModelProtocolID] nor
	// [mrp.SecureChannelProtocolID]. Per Matter §4.10.4 the bridge
	// silently drops these.
	ErrUnknownProtocol = errors.New("bridge: unknown protocol id")
	// ErrUnsupportedOpcode is logged when an IM datagram carries an
	// opcode the bridge does not service (responses, or opcodes it does
	// not serve).
	ErrUnsupportedOpcode = errors.New("bridge: unsupported IM opcode")
	// ErrSessionMissing is logged when an encrypted datagram references
	// a SessionID that the operational session manager does not know.
	// Per Matter §4.7.2 the bridge silently drops the datagram.
	ErrSessionMissing = errors.New("bridge: session not found")
	// ErrUnsecuredIM is logged when an Interaction Model message arrives
	// on the unsecured session 0. The Interaction Model requires a secure
	// session (matter.js InteractionServer.ts:161), so the datagram is
	// dropped without a reply.
	ErrUnsecuredIM = errors.New("bridge: interaction model message on the unsecured session")
)

// SessionLookup is what the bridge asks about the secure sessions it carries
// messages of, a port [Bridge.Start] requires. [OperationalSessionLookup] is
// the one over the module's session table; a program with a table of its own
// implements it all.
//
// Every method answers by one read of the session, and ok false for one it does
// not know. Session 0, the unsecured one, is never asked for: PASE and CASE run
// on it, and the receive pipeline routes it before.
type SessionLookup interface {
	// Lookup returns the session for sessionID.
	//
	// It returns the same *channel.Session for a session's whole life: the
	// pointer is the session's identity to the clusters
	// (core.WithInvokeSession) — a CSRRequest binds to it and AddNOC must
	// come on it — so a fresh object per call would leave a CSR that its
	// own session cannot consume.
	Lookup(sessionID datatype.SessionID) (sess *channel.Session, ok bool)
	// DescriptorFor answers a session's whole
	// [SessionDescriptor] from one read of the session, so the subject of a
	// request ([contract.Subject]) — and with it the ACL access check, the
	// fail-safe's owner, the fabric-scoped reads and Subscribe's per-fabric
	// quotas — reflects one state the session actually had. A session closed
	// or adopted onto a fabric by AddNOC between two separate reads could
	// otherwise yield a subject that no single state of it ever had. A request
	// on a session it does not know has no subject and is refused, never
	// treated as a session without a fabric.
	DescriptorFor(sessionID datatype.SessionID) (d SessionDescriptor, ok bool)
	// PeerMRPSchedule is the peer's MRP schedule of a session as it is now. The
	// bridge retransmits on its base interval
	// ([operational.PeerSchedule.BaseInterval]), and bounds the wait for a
	// chunk's StatusResponse by the whole of it, as matter.js's
	// maxResponseTimeOf does; ok false takes the specification's defaults for
	// both.
	PeerMRPSchedule(sessionID datatype.SessionID) (s operational.PeerSchedule, ok bool)
	// TransportParametersFor are the transport parameters the peer stated in
	// the handshake (SupportedTransports and MaxTcpMessageSize after the Matter
	// 1.5 gate, sessionparams); ok is false when it stated none, too.
	TransportParametersFor(sessionID datatype.SessionID) (transports uint16, maxTCPMessageSize uint32, ok bool)
	// MarkActiveRx and MarkActiveTx refresh a session's activity
	// timestamps: MarkActiveRx after every successfully decrypted and
	// authenticated inbound message, MarkActiveTx after every outbound
	// secure send. The operational manager's idle reaper reads the
	// timestamp to evict dead sessions; the Rx half additionally feeds the
	// MRP peer-active determination. Mirrors matter.js
	// packages/protocol/src/session/Session.ts:142-148
	// notifyActivity(messageReceived) — `timestamp` refreshes in both
	// directions, `activeTimestamp` (peer activity) only on receive —
	// invoked from ExchangeManager.ts:363 (receive, duplicates included) and
	// MessageExchange.ts:430 (sends) at 2fc8945be.
	MarkActiveRx(sessionID datatype.SessionID)
	MarkActiveTx(sessionID datatype.SessionID)
}

// noopSessionLookup is the detached state of the session lookup — before
// [Bridge.AttachSessionLookup] and after AttachSessionLookup(nil): it knows no
// session, so an encrypted datagram is dropped with
// [ErrSessionMissing] (fails closed). [Bridge.Start] refuses a bridge in
// this state ([ErrSessionLookupMissing]), and from Start on the lookup is
// fixed, so a running bridge never reaches it.
type noopSessionLookup struct{ *OperationalSessionLookup }

// AttachSessionLookup wires a session lookup into the bridge after
// construction, a port [Bridge.Start] requires ([ErrSessionLookupMissing]). An
// [OperationalSessionLookup] without a session table is none: the call returns
// that error and leaves the bridge without a lookup.
// Before Start a second call replaces the lookup and nil detaches it; from
// Start on the lookup is fixed: the call returns [ErrRequiredPortFixed]
// and changes nothing.
//
// Wiring is post-construction (rather than a New parameter) because
// the operational manager itself needs the bridge's UDP listener to
// drive its session-establishment flows — a chicken-and-egg
// resolution the daemon orchestrates by passing the bridge to the
// manager and the manager to the bridge after both exist.
func (b *Bridge) AttachSessionLookup(lookup SessionLookup) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.requiredPortFixedLocked() {
		return ErrRequiredPortFixed
	}
	b.sessions = noopSessionLookup{}
	if isNilPort(lookup) {
		return nil
	}
	if l, ok := lookup.(*OperationalSessionLookup); ok && l.sessions == nil {
		return fmt.Errorf("%w: an OperationalSessionLookup without a session table", ErrSessionLookupMissing)
	}
	b.sessions = lookup
	return nil
}

// dispatch is the actual receive pipeline, broken out of
// [Bridge.handleDatagram] so tests can drive it without spinning up
// a real UDP listener. Returns the first error encountered for
// observability; the UDP handler discards it after logging.
func (b *Bridge) dispatch(ctx context.Context, buf []byte, src peerRoute) error { //nolint:funlen // one sequential receive pipeline; the initiated-exchange hook and the protocol switch read as one
	// A group message is authenticated under an operational group key,
	// not a session: it takes its own path before any unicast handling
	// (matter.js ExchangeManager #receiveMessage branches on the session
	// type the same way). refuseUnicastPrivacy below therefore only ever
	// sees unicast frames, where it drops one carrying the P bit.
	if isGroupDatagram(buf) {
		// One group datagram at a time, in arrival order: the listener
		// keeps the group messages in one stream (message.SessionOrderKey,
		// transport/udp ServeOrdered), the only way a group message gets
		// here — a connection's is dropped in [Bridge.receive] — and
		// nothing below releases that stream's turn. A controller that sends
		// a group message on each of its interfaces (chip SessionManager
		// under CHIP_SYSTEM_CONFIG_MULTICAST_HOMING) delivers two copies
		// microseconds apart, and run concurrently the copy that lost the
		// replay check would report MessageReplay while the winner is still
		// dispatching — the GroupcastTesting events would come out as
		// MessageReplay before Success (TC-ACE-1.6 steps 20a / 20g). The
		// second copy IS a replay and is reported as one, as matter.js
		// (ExchangeManager #receiveMessage, DuplicateMessageError →
		// MessageReplay) and chip (SessionManager VerifyOrTrustFirstGroup)
		// report it; what they also do is check the first copy's counter
		// before they look at the second — matter.js because nothing
		// suspends before its updateMessageCounter, chip on its single
		// device loop. Group messages get no response and no
		// MRP traffic, so a group handler waits for no later datagram; a
		// unicast one read after it waits for it, within the listener's
		// bound.
		return b.dispatchGroupMessage(ctx, buf, src)
	}
	// A unicast frame carrying the P bit is dropped before its header is
	// read ([refuseUnicastPrivacy]).
	if err := refuseUnicastPrivacy(buf); err != nil {
		b.logger.DebugContext(ctx, "matter.rx.privacy_unmask",
			slog.String("src", srcString(src)),
			slog.Any("err", err))
		return err
	}
	hdr, hdrLen, err := message.UnmarshalHeader(buf)
	if err != nil {
		b.logPerDatagram(ctx, slog.LevelWarn, "matter.rx.header",
			slog.String("src", srcString(src)),
			slog.Int("bytes", len(buf)),
			slog.Any("err", err))
		return err
	}
	if hdrLen > len(buf) {
		// Defensive — UnmarshalHeader should already fail in this
		// case, but the dispatch loop must never index past the slice.
		err := fmt.Errorf("bridge: header consumed %d > %d bytes", hdrLen, len(buf))
		b.logger.WarnContext(ctx, "matter.rx.header_overflow", slog.Any("err", err))
		return err
	}
	body := buf[hdrLen:]

	plain, duplicate, err := b.decryptIfNeeded(&hdr, body)
	// An unsecured source's window lives on past this message only if a
	// handshake holds its exchange ([unsecuredWindowTable]).
	defer b.releaseUnsecuredWindow(&hdr)
	if err != nil {
		return err
	}
	// Remember where the peer of this secure session speaks from:
	// subscription reports, BDX and OTA exchanges and the CloseSession
	// farewell route on it. Only a message with a new counter may move
	// it. Authentication alone does not make src the peer's address — a
	// captured datagram decrypts again from anywhere and is reported as
	// a duplicate for the session's lifetime, so binding a duplicate
	// would let a third party choose where this session's traffic goes.
	// connectedhomeip src/transport/SessionManager.cpp:1072-1085 at 043d5633
	// sets the peer address only inside `if (isDuplicate ==
	// SessionMessageDelegate::DuplicateMessage::No)`; matter.js
	// packages/protocol/src/protocol/ExchangeManager.ts:456-480 at
	// 2fc8945be adopts the address ("the new message wins") only for a
	// non-duplicate initiator message that opens a new exchange. This
	// follows connectedhomeip's rule — every new message — so a peer
	// whose address changed is reached again by its next message on any
	// exchange (by_design BD-chip-SessionRouteByNewCounter).
	if !duplicate && hdr.SessionID != 0 && src != nil {
		b.bindSessionRoute(hdr.SessionID, src)
	}
	if len(plain) == 0 {
		// No body after decrypt — every well-formed datagram carries
		// at least a protocol header, so an empty plaintext means the
		// frame was truncated en route or the decrypt accepted a
		// zero-length ciphertext. Drop silently; counterparts will
		// retransmit per MRP if they care.
		return nil
	}

	proto, _, err := message.UnmarshalProtocolHeader(plain)
	if err != nil {
		b.logPerDatagram(ctx, slog.LevelWarn, "matter.rx.protocol_header",
			slog.String("src", srcString(src)),
			slog.Any("err", err))
		return err
	}
	if !duplicate {
		b.bindUnsecuredWindow(&hdr, proto.ExchangeID)
	}
	// A message on an exchange this node opened is the peer heard on it,
	// before any rule below refuses or drops it: its give-up then reports
	// no peer loss ([Bridge.noteInitiatedReceived]).
	b.noteInitiatedReceived(&hdr, proto)

	// A new message on an exchange whose earlier reliable message from this
	// node still waits for its acknowledgement must acknowledge it, or it
	// is refused here: not acknowledged, not processed, the exchange and
	// the outstanding message left as they were
	// ([Bridge.refuseUnacknowledging]).
	//
	// A new exchange on a PASE session whose graceful close is deferred
	// gets nothing either — no ack owed, no handling — and the
	// commissioning channel's implicit Administer serves no request on it
	// ([Bridge.refuseOnClosingPASE]). A duplicate passes: its ack is sent
	// below.
	//
	// The message is a handler turn on its session from here on, counted
	// before the closing-session check: a revoke that marks the session
	// after the check finds the turn and defers, rather than closing the
	// session under a message it then handles.
	if !duplicate {
		turn := b.enterSessionTurn(hdr.SessionID)
		defer b.exitSessionTurn(hdr.SessionID, turn)
		if err := b.refuseNewMessage(inbound{src: src, hdr: &hdr, proto: proto}); err != nil {
			return err
		}
	}

	// Reliable inbound traffic: register an ACK obligation. The
	// pump goroutine fires a StandaloneAck if no piggyback opportunity
	// arises within the grace window; sendReply paths discharge the
	// obligation directly when they fire.
	if proto.NeedsAck {
		b.owedInboundAck(inbound{src: b.inboundAckRoute(inbound{src: src, hdr: &hdr, proto: proto}, duplicate), hdr: &hdr, proto: proto})
	}

	// Authentic duplicate (MRP retransmit): we already ran the IM
	// handler when the original arrived. Re-running would corrupt
	// fabric-scoped state (e.g. AddNOC twice) — but the peer is
	// retransmitting because it never saw our previous ack, so we
	// must send a fresh StandaloneAck for THIS counter, and
	// immediately: the obligation owedInboundAck registered above
	// carries the piggyback grace window, behind which a duplicate
	// ack must not hide (the peer would retransmit again meanwhile).
	// Expedite it to due-now, flush the pump, drop processing — unless
	// the liveness kick retransmitted the exchange's outstanding message,
	// which acknowledges the duplicate itself ([Bridge.kickForLiveness]).
	// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:514-523 at 2fc8945be
	// (duplicate + requiresAck: sendStandaloneAckForMessage without delay
	// unless #kickRetransmissionForLiveness re-sent the pending message).
	if duplicate {
		if proto.NeedsAck && b.kickForLiveness(&hdr, proto) {
			b.dischargeOwedAck(exchangeOf(&hdr, proto))
			b.logger.DebugContext(ctx, "matter.rx.duplicate_kicked",
				slog.String("src", srcString(src)),
				slog.Int("session_id", int(hdr.SessionID)),
				slog.Int("exchange_id", int(proto.ExchangeID)),
				slog.Uint64("counter", uint64(hdr.MessageCounter)))
			return nil
		}
		b.expediteDuplicateAck(exchangeOf(&hdr, proto))
		b.runAckPumpOnce(b.clk().Now())
		b.logger.DebugContext(ctx, "matter.rx.duplicate_acked",
			slog.String("src", srcString(src)),
			slog.Int("session_id", int(hdr.SessionID)),
			slog.Int("exchange_id", int(proto.ExchangeID)),
			slog.Uint64("counter", uint64(hdr.MessageCounter)))
		return nil
	}

	// Inbound piggyback ACK: clear the reliable outbound message of this
	// exchange whose MessageCounter matches AckCounter (Matter §4.12.3) —
	// of this exchange only, on a secure session as on the unsecured one
	// ([outboundReliableTracker.AckOnExchange]).
	// Applies to both IM and SC datagrams. Successful
	// ACK also releases the counter→subscription mapping so the
	// auto-close path can't fire on a since-completed report.
	if proto.HasAck {
		b.mu.RLock()
		outbound := b.outboundReliable
		b.mu.RUnlock()
		switch {
		case outbound == nil:
		case hdr.SessionID == 0:
			// On the unsecured session an acknowledgement is its
			// handshake's: the initiator and the exchange it names
			// ([Bridge.unsecuredReplyAcknowledged]).
			hk := handshakeKeyOf(&hdr, proto.ExchangeID)
			if outbound.AckUnsecured(hk, proto.AckCounter) {
				b.unsecuredReplyAcknowledged(hk)
			}
		case outbound.AckOnExchange(exchangeOf(&hdr, proto), proto.AckCounter):
			b.releaseReportCounter(hdr.SessionID, proto.ExchangeID, proto.AckCounter)
		}
	}

	// Strip the protocol header so the per-protocol handler gets the
	// payload only.
	bodyOffset := protocolHeaderSize(proto)
	if bodyOffset > len(plain) {
		err := fmt.Errorf("bridge: protocol header consumed %d > %d bytes", bodyOffset, len(plain))
		b.logger.WarnContext(ctx, "matter.rx.protocol_overflow", slog.Any("err", err))
		return err
	}
	payload := plain[bodyOffset:]

	// Interaction Model (0x0001) and Secure Channel (0x0000) are
	// Common-vendor protocols. A datagram that carries a vendor id (the
	// exchange V flag, VendorID != Common 0x0000) belongs to a
	// vendor-specific protocol the bridge does not implement — even if its
	// low 16-bit protocol id collides with IM/SC. matter.js keys dispatch on
	// the full 32-bit id (vendorId*0x10000 + protocolId,
	// MessageCodec.ts:468-469 at 2fc8945be), so a vendor-qualified protocol
	// never routes into the common handlers; reject it before the switch
	// rather than feeding a forged frame into the PASE/IM machinery.
	if proto.HasVendorID && proto.VendorID != 0 {
		err := fmt.Errorf("%w: vendor=0x%04X protocol=0x%04X", ErrUnknownProtocol, proto.VendorID, proto.ProtocolID)
		b.logger.DebugContext(ctx, "matter.rx.vendor_protocol",
			slog.String("src", srcString(src)),
			slog.Int("vendor_id", int(proto.VendorID)),
			slog.Int("protocol_id", int(proto.ProtocolID)))
		return err
	}

	// A message the peer sends as the responder on an exchange this node
	// opened on a secure session (the OTA requestor's Invoke and BDX
	// transfer, ota_provider_link.go) belongs to that exchange.
	if b.deliverInitiatedSecure(&hdr, proto, payload) {
		return nil
	}
	// A message the peer sends as the initiator of a BDX exchange goes to
	// the attached BDX responder (bdx_responder.go).
	if b.deliverRespondedBDX(ctx, &hdr, proto, payload) {
		return nil
	}

	switch proto.ProtocolID {
	case im.InteractionModelProtocolID:
		return b.handleIMOpcode(ctx, inbound{src: src, hdr: &hdr, proto: proto}, payload)
	case mrp.SecureChannelProtocolID:
		//nolint:contextcheck // secure-channel handshake (PASE/CASE) runs on the bridge handler context internally; the per-datagram dispatch + test harness keep a ctx-free signature
		return b.dispatchSecureChannel(inbound{src: src, hdr: &hdr, proto: proto}, payload)
	default:
		err := fmt.Errorf("%w: 0x%04X", ErrUnknownProtocol, proto.ProtocolID)
		b.logger.DebugContext(ctx, "matter.rx.unknown_protocol",
			slog.String("src", srcString(src)),
			slog.Int("protocol_id", int(proto.ProtocolID)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Any("err", err))
		return err
	}
}

// unsecuredWindowTable is the per-source duplicate-detection state of the
// unsecured session, and its lifetime is the handshake's: matter.js keeps
// the reception state in the UnsecuredSession, which it drops with the last
// exchange a PASE or CASE handshake holds on it, or at once when the message
// started none
// (packages/protocol/src/protocol/ExchangeManager.ts:244-255,
// packages/protocol/src/session/UnsecuredSession.ts:94-102 at 2fc8945be).
//
// Here a window is bound to the exchanges of its source's new messages and
// is dropped at the end of a message once none of them holds handshake
// state ([Bridge.unsecuredExchangeLive]), and by the next new source once
// its handshakes' state is gone. So a source whose datagram starts nothing
// leaves nothing behind, and a handshake's window stays while a
// retransmission of its last message can still arrive — until its reply is
// acknowledged or given up — whatever exchange another datagram claiming
// the same source node id names.
//
// Creation stays capped at [maxUnsecuredWindows]: past the cap a new source
// is treated as fresh. The cap counts windows that are in use by a message
// being dispatched or bound to a live handshake, so only sources whose
// messages name the exchange of a live handshake can fill it.
type unsecuredWindowTable struct {
	mu      sync.Mutex
	entries map[datatype.NodeID]*unsecuredWindowEntry
}

// unsecuredWindowEntry is one source's window and what holds it.
type unsecuredWindowEntry struct {
	window *mrp.Window
	// exchanges are the exchange ids of the source's new messages whose
	// exchange held handshake state at the end of a message, plus those of
	// the messages in dispatch; empty until the first message's protocol
	// header was read (and for a window the bridgetest seam anchored).
	// A message's end prunes those that hold no state any more, so the
	// set stays within the live handshakes and the messages in dispatch,
	// and it never holds more than [maxUnsecuredWindowExchanges].
	exchanges []datatype.ExchangeID
	// inUse counts the source's messages between their window lookup and
	// the end of their dispatch; such a window is never swept.
	inUse int
}

// len reports the number of windows held.
func (t *unsecuredWindowTable) len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// acquireUnsecuredWindow returns the window for id, creating one on first
// use, and with use set counts one more message of id in dispatch
// ([Bridge.releaseUnsecuredWindow] ends it). Before it creates a window it
// sweeps those whose handshake is over; past [maxUnsecuredWindows] it
// returns nil and the message is treated as fresh.
func (b *Bridge) acquireUnsecuredWindow(id datatype.NodeID, use bool) *mrp.Window {
	t := &b.unsecuredWindows
	t.mu.Lock()
	if e, ok := t.entries[id]; ok {
		if use {
			e.inUse++
		}
		t.mu.Unlock()
		return e.window
	}
	t.mu.Unlock()
	b.sweepUnsecuredWindows()
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[id]; ok {
		if use {
			e.inUse++
		}
		return e.window
	}
	if len(t.entries) >= maxUnsecuredWindows {
		return nil
	}
	if t.entries == nil {
		t.entries = make(map[datatype.NodeID]*unsecuredWindowEntry)
	}
	e := &unsecuredWindowEntry{window: mrp.NewWindow()}
	if use {
		e.inUse = 1
	}
	t.entries[id] = e
	return e.window
}

// unsecuredSource returns the source node id an unsecured message's window
// is keyed by, and false for a message that has none.
func unsecuredSource(hdr *message.Header) (uint64, bool) {
	if hdr.SessionID != 0 || !hdr.HasSourceNodeID || hdr.SourceNodeID == 0 {
		return 0, false
	}
	return hdr.SourceNodeID, true
}

// maxUnsecuredWindowExchanges caps the exchanges one unsecured source's
// window is bound to, as [maxUnsecuredWindows] caps the windows: the source
// node id and the exchange id are the sender's unauthenticated choice, and
// while one message of a source is in dispatch its set is not pruned, so a
// source rotating exchange ids grew it to every exchange id, each further
// message scanning and cloning it under the table's lock. Past the cap a
// new exchange is not bound: its window lives on only while an exchange
// bound before holds handshake state, and once the window goes the
// handshake handler's own state-replay guard rejects a genuine replay, as
// past [maxUnsecuredWindows].
const maxUnsecuredWindowExchanges = 4

// bindUnsecuredWindow adds exchangeID to the exchanges of hdr's unsecured
// source, up to [maxUnsecuredWindowExchanges]; the caller binds new
// messages only, so a replayed datagram moves nothing.
func (b *Bridge) bindUnsecuredWindow(hdr *message.Header, exchangeID datatype.ExchangeID) {
	id, ok := unsecuredSource(hdr)
	if !ok {
		return
	}
	t := &b.unsecuredWindows
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[datatype.NodeID(id)]; ok && len(e.exchanges) < maxUnsecuredWindowExchanges && !slices.Contains(e.exchanges, exchangeID) {
		e.exchanges = append(e.exchanges, exchangeID)
	}
}

// liveUnsecuredExchanges returns those of source id's exchanges that hold
// handshake state of that source. The caller must not hold the window
// table's lock.
func (b *Bridge) liveUnsecuredExchanges(id datatype.NodeID, exchanges []datatype.ExchangeID) []datatype.ExchangeID {
	var live []datatype.ExchangeID
	for _, exchange := range exchanges {
		if b.unsecuredExchangeLive(HandshakeKey{InitiatorNodeID: id, ExchangeID: exchange}) {
			live = append(live, exchange)
		}
	}
	return live
}

// releaseUnsecuredWindow ends one message of hdr's unsecured source in
// dispatch and drops the window when no message of that source is in
// dispatch and none of its exchanges holds handshake state — the message
// was not adopted by a handshake, or ended it. A window that stays keeps
// only its live exchanges.
func (b *Bridge) releaseUnsecuredWindow(hdr *message.Header) {
	id, ok := unsecuredSource(hdr)
	if !ok {
		return
	}
	t := &b.unsecuredWindows
	t.mu.Lock()
	e, ok := t.entries[datatype.NodeID(id)]
	if !ok {
		t.mu.Unlock()
		return
	}
	if e.inUse > 0 {
		e.inUse--
	}
	idle, exchanges := e.inUse == 0, slices.Clone(e.exchanges)
	t.mu.Unlock()
	if !idle {
		return
	}
	live := b.liveUnsecuredExchanges(datatype.NodeID(id), exchanges)
	t.mu.Lock()
	defer t.mu.Unlock()
	if cur, ok := t.entries[datatype.NodeID(id)]; !ok || cur != e || e.inUse != 0 || !slices.Equal(e.exchanges, exchanges) {
		return
	}
	if len(exchanges) > 0 && len(live) > 0 {
		e.exchanges = live
		return
	}
	delete(t.entries, datatype.NodeID(id))
}

// sweepUnsecuredWindows drops every window that no message is in dispatch
// for and whose handshake holds no state any more: a handshake whose last
// reply was acknowledged, given up or evicted after its source's last
// message. The liveness of each exchange is read outside the table's lock.
func (b *Bridge) sweepUnsecuredWindows() {
	t := &b.unsecuredWindows
	t.mu.Lock()
	idle := make(map[HandshakeKey]bool)
	for id, e := range t.entries {
		if e.inUse == 0 {
			for _, exchange := range e.exchanges {
				idle[HandshakeKey{InitiatorNodeID: id, ExchangeID: exchange}] = false
			}
		}
	}
	t.mu.Unlock()
	if len(idle) == 0 {
		return
	}
	for key := range idle {
		idle[key] = b.unsecuredExchangeLive(key)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, e := range t.entries {
		if e.inUse != 0 || len(e.exchanges) == 0 {
			continue
		}
		held := false
		for _, exchange := range e.exchanges {
			if live, seen := idle[HandshakeKey{InitiatorNodeID: id, ExchangeID: exchange}]; !seen || live {
				held = true
				break
			}
		}
		if !held {
			delete(t.entries, id)
		}
	}
}

// unsecuredExchangeLive reports whether the bridge still holds state of the
// handshake key names on the unsecured session — that initiator's, on that
// exchange: a reply that waits for its acknowledgement, the
// single-active-PASE claim within [pasePairingTimeout], or the CASE
// responder's Sigma1 record, which ends with a failed Sigma3, by the
// handshake's own events ([Bridge.endSigma1Record]) or at the host's
// eviction of its adapter ([Bridge.ForgetSigma1Replied]).
func (b *Bridge) unsecuredExchangeLive(key HandshakeKey) bool {
	if b.sigma1RecordHeld(key) {
		return true
	}
	pase := b.sc.paseClaimLive(key, b.clk().Now())
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if pase {
		return true
	}
	return tracker != nil && tracker.holdsUnsecuredExchange(key)
}

// inboundAckRoute is the route the acknowledgement of an inbound message
// goes by: where it came from, unless it is a secure session's duplicate.
// A duplicate does not move the exchange's acknowledgement route, the rule
// the session route follows (by_design BD-chip-SessionRouteByNewCounter): a
// captured datagram decrypts again from anywhere, so it is answered at the
// route the exchange already has, else the session's route (bound by new
// messages only), else none — the obligation is then dropped by the pump,
// and the peer's next new message repairs the route.
func (b *Bridge) inboundAckRoute(rx inbound, duplicate bool) peerRoute {
	if !duplicate || rx.hdr.SessionID == 0 || !usesMRP(rx.src) {
		return rx.src
	}
	key := rx.exchange()
	if target, ok := b.replyRoute(key); ok && target.src != nil {
		return target.src
	}
	if addr, ok := b.routes.peerAddr(rx.hdr.SessionID); ok && addr != nil {
		return addr
	}
	return nil
}

// decryptIfNeeded returns the plaintext body for the datagram. For
// SessionID==0 the body is already plaintext. For non-zero SessionID
// we look up the session and decrypt; misses surface
// [ErrSessionMissing] and the caller drops the datagram.
// decryptIfNeeded returns plain, duplicate, err.
// duplicate=true means the frame authenticated successfully but its
// counter has already been seen (MRP retransmit). Caller must
// extract the ProtocolHeader from `plain` and ack the duplicate to
// stop the peer's retransmit storm — but skip handler dispatch.
func (b *Bridge) decryptIfNeeded(hdr *message.Header, body []byte) (plaintext []byte, duplicate bool, err error) {
	if hdr.SessionID == 0 {
		// Unsecured (PASE / pre-fabric) traffic. Detect MRP retransmits per
		// source node id so a duplicate Pake1/Pake3 is acked without
		// re-invoking the handshake handler, mirroring matter.js
		// UnsecuredSession's MessageReceptionState
		// (packages/protocol/src/session/UnsecuredSession.ts). Without a
		// source node id there is nothing stable to key on — treat as fresh.
		if hdr.HasSourceNodeID && hdr.SourceNodeID != 0 {
			if w := b.acquireUnsecuredWindow(datatype.NodeID(hdr.SourceNodeID), true); w != nil && !w.Accept(hdr.MessageCounter) {
				return body, true, nil
			}
		}
		return body, false, nil
	}
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if lookup == nil {
		lookup = noopSessionLookup{}
	}
	sess, ok := lookup.Lookup(hdr.SessionID)
	if !ok {
		err := fmt.Errorf("%w: id=%d", ErrSessionMissing, hdr.SessionID)
		b.logger.Debug("matter.rx.session_miss",
			slog.Int("session_id", int(hdr.SessionID)),
			slog.Any("err", err))
		// Burst-detector emits a single INFO row when the same session-id
		// arrives repeatedly within a short window: a controller that keeps
		// sending on a session this node closed, after a RemoveFabric for
		// instance. No further wire action of this node clears what the
		// controller holds; that restarting the controller does is assumed.
		// matter.js and chip behave identically on the wire (silent drop); only
		// the diagnostic differs.
		if b.sessionMissTracker.record(hdr.SessionID, b.clk().Now()) {
			b.logger.Info("matter.rx.session_miss.burst",
				slog.Int("session_id", int(hdr.SessionID)),
				slog.String("hint", "a controller keeps sending on a session id the bridge no longer holds, after a removed fabric for instance; if it does not stop, restarting the controller app or device may help"))
		}
		return nil, false, err
	}
	plain, duplicate, err := sess.Decrypt(hdr, body)
	if err != nil {
		// Log at DEBUG when the failure looks like a stale-session retry (a
		// controller's MRP retransmissions on a session-id it knew before).
		// Spec-compliant response is a Secure-Channel CLOSE_SESSION
		// StatusReport, but the authenticated exchange ID lives inside the body
		// we can no longer decrypt — we cannot answer cleanly. Downgrading the
		// log keeps the operator focused on real failures while the MRP retries
		// fade out naturally.
		b.logger.Debug("matter.rx.decrypt",
			slog.Int("session_id", int(hdr.SessionID)),
			slog.Any("err", err))
		return nil, false, err
	}
	// Single inbound-activity chokepoint: every message that decrypted
	// and authenticated — MRP retransmits (duplicate=true) included —
	// refreshes the session's Rx activity so the idle reaper never
	// evicts a session whose peer is demonstrably alive. Mirrors
	// matter.js packages/protocol/src/protocol/ExchangeManager.ts:361-363 at
	// 2fc8945be, where session.notifyActivity(true) runs after the duplicate
	// check, for a duplicate too.
	b.notifySessionActivity(hdr.SessionID, true)
	return plain, duplicate, nil
}

// notifySessionActivity refreshes the operational session's activity
// timestamps through the attached lookup. rx=true marks an authenticated
// inbound decrypt (idle-reaper timestamp + peer-activity timestamp),
// rx=false marks an outbound secure send (idle-reaper timestamp only).
// Mirrors matter.js Session.ts:142-148 notifyActivity.
func (b *Bridge) notifySessionActivity(sessionID datatype.SessionID, rx bool) {
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	if rx {
		lookup.MarkActiveRx(sessionID)
		b.noteInboundActivity()
		return
	}
	lookup.MarkActiveTx(sessionID)
}

// handleIMOpcode fans out by opcode into the IM Handle* surfaces and
// ships the structured response back via [Bridge.sendReply]. Errors
// at any stage are logged and the datagram is dropped; the
// commissioner retries per MRP.
//
// The mapping from request opcode → response opcode follows Matter
// §10.2.1:
//   - ReadRequest      → ReportData
//   - WriteRequest     → WriteResponse
//   - InvokeRequest    → InvokeResponse
//   - SubscribeRequest → the priming ReportData, in as many chunks as
//     it needs, each answered by the peer's StatusResponse, then the
//     SubscribeResponse ([Bridge.handleSubscribeRequest]); the ongoing
//     reports follow from the subscription engine on exchanges the
//     bridge opens.
//   - TimedRequest     → StatusResponse(Success); a per-exchange
//     deadline is stamped into `exchangeRouting.timedDeadlines` and the
//     matching follow-up Write/Invoke is gated against it via
//     `Bridge.checkTimedGate` per Matter §8.7.
func (b *Bridge) handleIMOpcode(ctx context.Context, rx inbound, payload []byte) error {
	b.load.imReceived.Add(1)
	b.countIM(ctx, contract.MetricIMReceived, rx.hdr.SessionID, rx.hdr.SessionType == message.SessionGroup)
	switch classifyIMOpcode(rx.proto.Opcode, rx.hdr.SessionType, rx.hdr.SessionID) {
	case imGateProceed:
		if b.unsolicitedRequest(rx) {
			return nil
		}
		// fall through to decode + dispatch below
	case imGateAbsorbStatusResp:
		return b.absorbStatusResponse(rx, payload)
	case imGateRejectUnsupported:
		return b.rejectUnsupportedOpcode(rx)
	case imGateRejectGroupSession:
		// Dropped without a reply, as the live group path does
		// ([Bridge.dispatchGroupMessage] — group datagrams leave the
		// receive path before this function, so this arm only keeps the
		// two from diverging). matter.js throws InvalidAction and sends
		// the status only `if (!isGroupSession)`
		// (packages/protocol/src/interaction/InteractionMessenger.ts
		// :368-372, :472-474 at 2fc8945be); chip returns without one
		// (src/app/InteractionModelEngine.cpp:1085-1092 at 043d5633).
		b.logger.DebugContext(ctx, "matter.rx.im.group_reject",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)))
		return nil
	case imGateDropUnsecured:
		err := fmt.Errorf("%w: opcode=0x%02X", ErrUnsecuredIM, rx.proto.Opcode)
		b.logger.DebugContext(ctx, "matter.rx.im.unsecured",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)),
			slog.Any("err", err))
		return err
	}

	dispatcher := b.requestDispatcher()
	if dispatcher == nil {
		b.logger.DebugContext(ctx, "matter.rx.im.no_dispatcher",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)))
		return nil
	}
	// A request served is a server span, begun before the decode; without a
	// tracer this is a nil check.
	if b.obs.tracer.Load() != nil {
		if name, ok := imServerSpanName(rx.proto.Opcode); ok {
			return b.serveIMContained(ctx, rx, payload, func(rx inbound) error { return b.serveIMTraced(ctx, name, rx, payload, dispatcher) })
		}
	}
	return b.serveIMContained(ctx, rx, payload, func(rx inbound) error { return b.serveIMRequest(ctx, rx, payload, dispatcher) })
}

// serveIMContained is serve, with a panic outside the dispatcher's own recovery — a
// host's cluster server describing itself to the access check, its access control —
// ended here: logged, counted, and the message answered FAILURE as a whole, or
// acknowledged when it suppresses its response. Dropping it would leave the peer to
// its timeout. A message of which an answer went out before the panic gets no second one.
func (b *Bridge) serveIMContained(ctx context.Context, rx inbound, payload []byte, serve func(rx inbound) error) error {
	rx.replied = new(atomic.Bool)
	err := observe.Caught(func() error { return serve(rx) })
	p := observe.PanicIn(err)
	if p == nil {
		return err
	}
	p.Log(b.logger, "matter.bridge.panic", "im_request")
	b.panicRecovered()
	if rx.replied.Load() {
		return err
	}
	suppress := rx.proto.Opcode != im.OpcodeReadRequest && rx.proto.Opcode != im.OpcodeSubscribeRequest && im.SuppressResponseOf(payload)
	if rerr := b.replyStatusUnlessSuppressed(ctx, suppress, rx, "panic", contract.StatusFailure); rerr != nil {
		return rerr
	}
	return err
}

// serveIMRequest decodes an IM request that passed handleIMOpcode's gates
// and dispatches it to its arm against dispatcher.
func (b *Bridge) serveIMRequest(ctx context.Context, rx inbound, payload []byte, dispatcher im.Dispatcher) error {
	t := b.imTraceOf(ctx)
	dec := tlv.NewDecoder(payload)
	switch rx.proto.Opcode {
	case im.OpcodeReadRequest:
		req, err := im.UnmarshalReadRequestTLV(dec)
		if err != nil {
			b.logger.WarnContext(ctx, "matter.rx.im.read_decode", slog.Any("err", err))
			t.noteDecodeError(err)
			return b.replyDecodeError(rx, "read", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.AttributeRequests)),
				slog.Int(contract.TraceEventPaths, len(req.EventRequests)),
				slog.Bool(contract.TraceFabricFiltered, req.FabricFiltered))
		}
		return b.dispatchReadRequest(ctx, rx, dispatcher, req)
	case im.OpcodeWriteRequest:
		req, err := im.UnmarshalWriteRequestTLV(dec, attributeValueReader(b.definitions()))
		if err != nil {
			b.logger.WarnContext(ctx, "matter.rx.im.write_decode", slog.Any("err", err))
			if im.SuppressResponseOf(payload) {
				t.noteDecodeErrorStatus(contract.StatusInvalidAction)
				b.suppressStatus(rx, "write_decode", contract.StatusInvalidAction)
				return err
			}
			t.noteDecodeError(err)
			return b.replyDecodeError(rx, "write", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Writes)),
				slog.Bool(contract.TraceTimed, req.TimedRequest),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse))
		}
		return b.dispatchWriteRequest(ctx, rx, dispatcher, req)
	case im.OpcodeInvokeRequest:
		req, err := im.UnmarshalInvokeRequestTLV(dec, commandFieldsReader(b.definitions()))
		if err != nil {
			b.logger.WarnContext(ctx, "matter.rx.im.invoke_decode", slog.Any("err", err))
			if im.SuppressResponseOf(payload) {
				t.noteDecodeErrorStatus(contract.StatusInvalidAction)
				b.suppressStatus(rx, "invoke_decode", contract.StatusInvalidAction)
				return err
			}
			t.noteDecodeError(err)
			return b.replyDecodeError(rx, "invoke", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.Invokes)),
				slog.Bool(contract.TraceTimed, req.TimedRequest),
				slog.Bool(contract.TraceSuppressResponse, req.SuppressResponse))
		}
		return b.dispatchInvokeRequest(ctx, rx, dispatcher, req)
	case im.OpcodeSubscribeRequest:
		req, err := im.UnmarshalSubscribeRequestTLV(dec)
		if err != nil {
			b.logger.WarnContext(ctx, "matter.rx.im.subscribe_decode", slog.Any("err", err))
			t.noteDecodeError(err)
			return b.replyDecodeError(rx, "subscribe", err)
		}
		if t.recording() {
			t.span.SetAttributes(
				slog.Int(contract.TracePaths, len(req.AttributeRequests)),
				slog.Int(contract.TraceEventPaths, len(req.EventRequests)),
				slog.Bool(contract.TraceFabricFiltered, req.FabricFiltered))
		}
		return b.handleSubscribeRequest(ctx, rx, req)
	case im.OpcodeTimedRequest:
		req, err := im.UnmarshalTimedRequestTLV(dec)
		if err != nil {
			b.logger.WarnContext(ctx, "matter.rx.im.timed_decode", slog.Any("err", err))
			return b.replyDecodeError(rx, "timed", err)
		}
		return b.dispatchTimedRequest(rx, req)
	}
	return nil
}

// unsolicitedRequest reports, and logs, an IM request that is not an
// initiator message. Such a request reaches handleIMOpcode only on an
// exchange this node did not open ([Bridge.deliverInitiatedSecure] claims
// the others): it is acknowledged at once — the ack owed since receipt
// ([Bridge.ackUnansweredRequest]) — and not served. Mirrors matter.js
// packages/protocol/src/protocol/ExchangeManager.ts:456-461 at 2fc8945be (an
// exchange for a protocol handler only for
// `message.payloadHeader.isInitiatorMessage`) and :490-500 (an unsolicited
// message that requires an ack is acknowledged and ignored; :497 sends the
// standalone acknowledgement before the exchange closes, not after a
// piggyback window).
func (b *Bridge) unsolicitedRequest(rx inbound) bool {
	if rx.proto.Initiator {
		return false
	}
	b.ackUnansweredRequest(rx)
	b.logger.Debug("matter.rx.im.unsolicited",
		slog.String("src", srcString(rx.src)),
		slog.Int("opcode", int(rx.proto.Opcode)),
		slog.Int("exchange_id", int(rx.proto.ExchangeID)))
	return true
}

// checkTimedGate enforces the Matter §8.7 timed-interaction rules on
// a Write / Invoke. It returns (status, true) when the request must
// be rejected — caller emits StatusResponse(status) instead of
// processing — or (0, false) when the request can proceed. The
// exchange's deadline, if any, is consumed either way, so a duplicate
// Write/Invoke re-tests as "no prior TimedRequest".
//
//   - a window that expired             → TIMEOUT (0x94), whatever the
//     request's Timed flag says;
//   - Timed flag set, no window         → TIMED_REQUEST_MISMATCH (0xC9);
//   - Timed flag clear, a running window → TIMED_REQUEST_MISMATCH (0xC9);
//   - otherwise                          → proceed.
//
// Mirrors matter.js packages/node/src/node/server/InteractionServer.ts at
// 2fc8945be: `exchange.hasExpiredTimedInteraction()` → Status.Timeout
// first (:431-434 write, :999-1002 invoke), then `timedRequest !==
// exchange.hasTimedInteraction()` → Status.TimedRequestMismatch in both
// directions (:436-441, :1004-1009); connectedhomeip
// src/app/TimedHandler.cpp:61-72 at 043d5633 answers Timeout before it
// looks at the message. TC-IDM-1.2 step 8 sends a set flag without a window.
func (b *Bridge) checkTimedGate(timedFlag bool, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) (contract.Status, bool) {
	status, gated, _ := b.checkTimedGateLate(timedFlag, sessionID, exchangeID)
	return status, gated
}

// checkTimedGateLate is [Bridge.checkTimedGate] with how late an expired
// window's action came, for the device side's command report.
func (b *Bridge) checkTimedGateLate(timedFlag bool, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) (status contract.Status, gated bool, lateBy time.Duration) {
	deadline, window := b.routing.timedDeadlines.LoadAndDelete(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID})
	if now := b.clk().Now(); window && now.After(deadline) {
		return contract.StatusTimeout, true, now.Sub(deadline)
	}
	if timedFlag != window {
		return contract.StatusTimedRequestMismatch, true, 0
	}
	return 0, false, 0
}

// timedWindowRunning reports whether the exchange has a timed window that
// has not expired, without consuming it — matter.js
// exchange.hasActiveTimedInteraction()
// (packages/protocol/src/protocol/MessageExchange.ts:1123-1125 at 2fc8945be).
func (b *Bridge) timedWindowRunning(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) bool {
	deadline, ok := b.routing.timedDeadlines.Load(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID})
	return ok && !b.clk().Now().After(deadline)
}

// NotifyEndpointNodeLabel sets the BridgedDeviceBasicInformation NodeLabel
// of the bridged endpoint with id endpointID to label — the host's rename,
// stored before it is served as a controller's write is
// (endpoint.Endpoint.SetNodeLabel). The cluster's server reports the change
// (contract.AttributeChangeNotifier): the bridge advances its DataVersion
// and marks the attribute for the subscriptions. It reports false when no
// bridged endpoint has the id; a refused store serves nothing, reports
// nothing and is returned. ctx is the host's, entered as every host setter
// enters it (not abortable, module request values masked); the store and
// the change's listeners see it.
func (b *Bridge) NotifyEndpointNodeLabel(ctx context.Context, endpointID datatype.EndpointNumber, label string) (bool, error) {
	ep := b.bridgedEndpoint(endpointID)
	if ep == nil {
		return false, nil
	}
	return true, ep.SetNodeLabel(ctx, label)
}

// NotifyEndpointHostName gives the bridged endpoint with id endpointID the
// host's current name (endpoint.Endpoint.SetHostName): a host statement,
// persisted nowhere, served as the NodeLabel while no label is written.
// When it is served, the cluster's server reports the change, as for a
// rename; a written label keeps winning and nothing is reported. It
// reports false when no bridged endpoint has the id. ctx is the host's,
// entered as every host setter enters it; the change's listeners see it.
func (b *Bridge) NotifyEndpointHostName(ctx context.Context, endpointID datatype.EndpointNumber, name string) bool {
	ep := b.bridgedEndpoint(endpointID)
	if ep == nil {
		return false
	}
	ep.SetHostName(ctx, name)
	return true
}

// bridgedEndpoint is the bridged endpoint with id endpointID of the
// running topology, nil when there is none.
func (b *Bridge) bridgedEndpoint(endpointID datatype.EndpointNumber) *endpoint.Endpoint {
	if b == nil {
		return nil
	}
	topo := b.Topology()
	if topo == nil {
		return nil
	}
	for _, ep := range topo.Bridged() {
		if ep != nil && ep.ID == endpointID {
			return ep
		}
	}
	return nil
}

// replyStatusUnlessSuppressed answers a Write or Invoke request that fails
// before it is dispatched with a StatusResponse — unless the request set
// SuppressResponse. Then the transaction ends silently: only the owed MRP
// acknowledgement goes out. Mirrors matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:325-356 at
// 2fc8945be (InteractionServerMessenger): #decodeRequest records the
// request's SuppressResponse and the sendStatus override sends nothing while
// it is set, so every error status handleRequest's catch raises (:439-474)
// for a suppressed Write or Invoke — timed mismatch or timeout, a chunked or
// batch InvalidAction, a decode failure — is suppressed. connectedhomeip
// holds back both as well (src/app/WriteHandler.cpp:147-157,
// src/app/CommandResponseSender.h:182-189 at 043d5633). Read, Subscribe and
// Timed requests have no such field.
//
// The status is the request's outcome on its span.
func (b *Bridge) replyStatusUnlessSuppressed(ctx context.Context, suppress bool, rx inbound, stage string, status contract.Status) error {
	b.imTraceOf(ctx).noteStatus(status)
	if suppress {
		b.suppressStatus(rx, stage, status)
		return nil
	}
	return b.replyStatus(rx, stage, status)
}

// suppressStatus ends a suppressed request's transaction without a
// StatusResponse; the acknowledgement it owes goes out
// ([Bridge.ackUnansweredRequest]).
func (b *Bridge) suppressStatus(rx inbound, stage string, status contract.Status) {
	b.ackUnansweredRequest(rx)
	b.logger.Debug("matter.rx.im.status_suppressed",
		slog.String("src", srcString(rx.src)),
		slog.String("stage", stage),
		slog.String("status", status.String()))
}

// ackUnansweredRequest sends now the acknowledgement owed for a request
// whose exchange ends without a reply to carry it — a Write or Invoke whose
// SuppressResponse elides the answer. Mirrors matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:476 at
// 2fc8945be (the exchange closed after the handler) and
// packages/protocol/src/protocol/MessageExchange.ts:1172-1178 (close sends
// the standalone acknowledgement of the message still owed one, at once).
// Left to the pump's grace window instead, the peer retransmits first;
// discharged, it is never sent and the peer retransmits until the
// duplicate is acknowledged. No-op when nothing is owed or no tracker is
// wired.
func (b *Bridge) ackUnansweredRequest(rx inbound) {
	b.expediteDuplicateAck(rx.exchange())
	b.runAckPumpOnce(b.clk().Now())
}

// replyStatus answers rx with a StatusResponse of status, which carries the
// acknowledgement owed. op names what is refused, for the log.
func (b *Bridge) replyStatus(rx inbound, op string, status contract.Status) error {
	body, err := EncodeStatusResponse(b.imRevision(), im.StatusResponse{Status: status})
	if err != nil {
		debugReplyError(b.logger, "encode_status_"+op, rx.src, err)
		return err
	}
	if err := b.sendReply(rx, im.OpcodeStatusResponse, body); err != nil {
		debugReplyError(b.logger, "send_status_"+op, rx.src, err)
		return err
	}
	b.dischargeOwedAck(rx.exchange())
	b.logger.Debug("matter.rx.im.status_reply",
		slog.String("src", srcString(rx.src)),
		slog.String("op", op),
		slog.String("status", status.String()))
	return nil
}

// protocolHeaderSize returns the wire size of a decoded
// ProtocolHeader. Matches the encode-side layout in
// [message.ProtocolHeader.MarshalPayload].
func protocolHeaderSize(p message.ProtocolHeader) int {
	size := 6 // flags + opcode + exchange-id + protocol-id
	if p.HasVendorID {
		size += 2
	}
	if p.HasAck {
		size += 4
	}
	if p.HasSecuredExt {
		size += 2 + len(p.SecuredExtension) // uint16 length prefix + block
	}
	return size
}

// srcString defends against nil src — the udp.Handler signature
// allows it on certain error paths.
func srcString(src net.Addr) string {
	if src == nil {
		return "<nil>"
	}
	return src.String()
}

// ConfigurationVersions is what an increase produced: the node's
// BasicInformation ConfigurationVersion and the BridgedDeviceBasicInformation
// one of each bridged endpoint that was raised, for the host to persist
// (BasicInformationConfig.ConfigurationVersion, endpoint.Spec.ConfigurationVersion).
// A version may never decrease, so a host that raises one keeps it.
type ConfigurationVersions struct {
	Node    uint32
	Bridged map[datatype.EndpointNumber]uint32
}

// requestDispatcher is the dispatcher of one request: one materialisation
// per endpoint, so the ACL verdict, the privilege checks and the answer come
// from the same cluster servers, and none outlives the request
// (endpoint.TopologyDispatcher.ForRequest). A subscription's priming report
// (handleSubscribeRequest, establishFormerSubscription) and each later
// report pass (reportSubscription, reportEventsWith,
// reportSubscriptionFlush) are a request each. nil when the bridge has no
// dispatcher.
func (b *Bridge) requestDispatcher() im.Dispatcher {
	dispatcher := b.Dispatcher()
	if td, ok := dispatcher.(*endpoint.TopologyDispatcher); ok {
		return td.ForRequest()
	}
	return dispatcher
}

// ErrUnknownDevice is the refusal of a ConfigurationVersion raise whose
// [endpoint.DeviceKey] no bridged endpoint of the running topology has.
var ErrUnknownDevice = errors.New("bridge: no bridged endpoint has the device key")

// IncreaseConfigurationVersion raises the BridgedDeviceBasicInformation
// ConfigurationVersion of every bridged endpoint of the physical device
// with key device and, once, the node's BasicInformation
// ConfigurationVersion — a bridged node's configuration change is the
// bridge's — and returns every version raised for the host to persist.
// Call it when the device's functionality changes (a thermostat rewired to
// support a new mode). A key no bridged endpoint has is [ErrUnknownDevice],
// and an endpoint of the device whose ConfigurationVersion is not enabled
// ([endpoint.Spec.ConfigurationVersion]) refuses with
// core.ErrConfigurationVersionNotEnabled; either is checked before
// anything is raised. Mirrors matter.js
// BridgedDeviceBasicInformationServer.increaseConfigurationVersion called
// standalone: not enabled is an error before the change
// (BridgedDeviceBasicInformationServer.ts:65-70 at 2fc8945be), and the
// bridge's version is raised too (:79-88) — TC-BRBINFO-3.2. ctx is the
// host's, entered as every host setter enters it (not abortable, module
// request values masked); the changes' listeners see it.
func (b *Bridge) IncreaseConfigurationVersion(ctx context.Context, device endpoint.DeviceKey) (ConfigurationVersions, error) {
	ctx = hostcall.Enter(ctx)
	return b.IncreaseNodeConfigurationVersionWith(ctx, func(c *ConfigurationChange) error {
		_, err := c.IncreaseConfigurationVersion(ctx, device)
		return err
	})
}

// ConfigurationChange is the shared change
// [Bridge.IncreaseNodeConfigurationVersionWith] hands its callback: the
// bridged devices raised through it raise their own ConfigurationVersion
// and leave the node's to the enclosing call, which raises it once.
type ConfigurationChange struct {
	b       *Bridge
	bridged map[datatype.EndpointNumber]uint32
}

// IncreaseConfigurationVersion raises the BridgedDeviceBasicInformation
// ConfigurationVersion of every bridged endpoint of the device with key
// device, as [Bridge.IncreaseConfigurationVersion] does, but not the
// node's, and returns the endpoints it raised with their new versions. It
// refuses as [Bridge.IncreaseConfigurationVersion] does, before anything is
// raised. Mirrors matter.js BridgedDeviceBasicInformationServer.ts:72-79
// at 2fc8945be (the change first, one increment; no root increment under a
// shared context). ctx is the host's, entered as every host setter
// enters it; the changes' listeners see it.
func (c *ConfigurationChange) IncreaseConfigurationVersion(ctx context.Context, device endpoint.DeviceKey) (map[datatype.EndpointNumber]uint32, error) {
	ctx = hostcall.Enter(ctx)
	var eps []*endpoint.Endpoint
	if topo := c.b.Topology(); topo != nil && !device.IsZero() {
		eps = topo.Device(device)
	}
	if len(eps) == 0 {
		return nil, ErrUnknownDevice
	}
	for _, ep := range eps {
		if ep.ConfigurationVersion() == 0 {
			return nil, fmt.Errorf("bridge: endpoint %d: %w", ep.ID, core.ErrConfigurationVersionNotEnabled)
		}
	}
	raised := make(map[datatype.EndpointNumber]uint32, len(eps))
	for _, ep := range eps {
		// The server reports the change: the bridge advances the
		// cluster's DataVersion and marks the attribute
		// (wireAttributeNotifiers).
		v, err := ep.IncreaseConfigurationVersion(ctx)
		if err != nil {
			return raised, fmt.Errorf("bridge: endpoint %d: %w", ep.ID, err)
		}
		raised[ep.ID] = v
		c.bridged[ep.ID] = v
	}
	return raised, nil
}

// IncreaseNodeConfigurationVersionWith runs change, then raises the node's
// BasicInformation ConfigurationVersion once, however many bridged devices
// change raised through its [ConfigurationChange] — one logical change of
// the bridge, one increment — and returns every version raised for the
// host to persist. A change that returns an error raises the node's
// version not at all; the versions it raised before are returned with the
// error. A nil change raises the node's version alone. Mirrors matter.js
// BasicInformationServer.increaseConfigurationVersion
// (BasicInformationServer.ts:132-138 at 2fc8945be: the callback first, the
// increment afterwards). ctx is the host's, entered as every host setter
// enters it (not abortable, module request values masked): the node's
// raise and its listeners see it; change raises the devices' versions
// under the context it hands [ConfigurationChange.IncreaseConfigurationVersion].
func (b *Bridge) IncreaseNodeConfigurationVersionWith(ctx context.Context, change func(*ConfigurationChange) error) (ConfigurationVersions, error) {
	ctx = hostcall.Enter(ctx)
	out := ConfigurationVersions{Bridged: map[datatype.EndpointNumber]uint32{}}
	if b == nil {
		return out, nil
	}
	if change != nil {
		if err := change(&ConfigurationChange{b: b, bridged: out.Bridged}); err != nil {
			return out, err
		}
	}
	out.Node = b.IncreaseNodeConfigurationVersion(ctx)
	return out, nil
}

// IncreaseNodeConfigurationVersion raises the root BasicInformation
// ConfigurationVersion — call it when the node's functionality changes in a
// way controllers should detect — reports it to subscribers and returns the
// new value for the host to persist. Zero when no BasicInformation server is
// attached to the root endpoint. Mirrors matter.js
// BasicInformationServer.increaseConfigurationVersion. ctx is the host's,
// entered as every host setter enters it; the change's listeners see it.
func (b *Bridge) IncreaseNodeConfigurationVersion(ctx context.Context) uint32 {
	ctx = hostcall.Enter(ctx)
	if b == nil {
		return 0
	}
	topo := b.Topology()
	if topo == nil {
		return 0
	}
	root := topo.FindByID(0)
	if root == nil {
		return 0
	}
	for _, srv := range endpoint.ClusterServers(root) {
		if bi, ok := srv.(contract.ConfigurationVersionServer); ok && srv.MatterDescribe().ID == bidef.ClusterID {
			v := bi.IncreaseConfigurationVersion(ctx)
			markConfigurationVersionDirty(b.subscriptionManagerLocked(), 0, bidef.ClusterID)
			return v
		}
	}
	return 0
}

func markConfigurationVersionDirty(mgr *subscription.Manager, ep datatype.EndpointNumber, clusterID datatype.ClusterID) {
	if mgr == nil {
		return
	}
	mgr.OnAttributeChanged(im.ConcreteAttributePath{
		Endpoint: ep, Cluster: clusterID, Attribute: 0x0018, // ConfigurationVersion
		HasEndpoint: true, HasCluster: true, HasAttribute: true,
	})
}

// replyDecodeError answers an IM request that does not decode with a
// StatusResponse instead of leaving the controller to time out: the
// status a typed decode error carries ([im.StatusCodeError]), FAILURE
// otherwise — matter.js InteractionMessenger.handleRequest sends
// StatusResponseError.of(error)?.code ?? Status.Failure for any error the
// handling of a request throws. Found by the CHIP harness (TC-ACL-2.3 waited
// ten seconds for a WriteResponse to a write it could not decode).
func (b *Bridge) replyDecodeError(rx inbound, op string, decodeErr error) error {
	status := im.StatusOf(decodeErr)
	body, err := EncodeStatusResponse(b.imRevision(), im.StatusResponse{Status: status})
	if err != nil {
		return err
	}
	if err := b.sendReply(rx, im.OpcodeStatusResponse, body); err != nil {
		debugReplyError(b.logger, "send_"+op+"_decode_status", rx.src, err)
		return err
	}
	b.dischargeOwedAck(rx.exchange())
	return decodeErr
}

// refuseUnacknowledging applies the two receive rules of an exchange that
// holds a message from this node awaiting its acknowledgement
// ([Bridge.outstandingOn]), for every exchange — a secure session's
// interaction and BDX exchanges and the unsecured session's handshakes
// alike:
//
//   - a message that carries no acknowledgement is refused with
//     [errPreviousAckMissing];
//   - a message whose acknowledgement names another counter is refused
//     with [errIncorrectAck], unless it is a standalone acknowledgement,
//     which passes on and clears nothing ([outboundReliableTracker.AckOnExchange]).
//
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:534-547
// at 2fc8945be (onMessageReceived: with #sentMessageToAck set, no
// ackedMessageId throws "Previous message ack is missing", :536-538;
// another ackedMessageId throws "Incorrect ack received", :539-546, except
// for a standalone ack, :541-542). The rules sit after the duplicate check
// and before the acknowledgement is registered and the message delivered
// (:566-575); the throw is caught and logged by ExchangeManager.ts:429-431
// and :547-558, so a refused message is not acknowledged, not processed,
// and its exchange and the outstanding message stay — the peer's
// retransmissions of it are duplicates, acknowledged and never processed.
// Called before [Bridge.owedInboundAck] and before the acknowledgement is
// applied, so a refused message's acknowledgement clears nothing.
func (b *Bridge) refuseUnacknowledging(rx inbound) error {
	expected := b.outstandingOn(rx)
	if len(expected) == 0 {
		return nil
	}
	attrs := []any{
		slog.String("src", srcString(rx.src)),
		slog.Int("session_id", int(rx.hdr.SessionID)),
		slog.Int("exchange_id", int(rx.proto.ExchangeID)),
		slog.Uint64("counter", uint64(rx.hdr.MessageCounter)),
	}
	switch {
	case !rx.proto.HasAck:
		b.logger.Debug("matter.rx.previous_ack_missing", attrs...)
		return fmt.Errorf("%w: session=%d exchange=%d", errPreviousAckMissing, rx.hdr.SessionID, rx.proto.ExchangeID)
	case slices.Contains(expected, rx.proto.AckCounter):
		return nil
	case isStandaloneAck(rx.proto):
		return nil
	default:
		attrs = append(attrs,
			slog.Uint64("expected", uint64(expected[len(expected)-1])),
			slog.Uint64("ack_counter", uint64(rx.proto.AckCounter)))
		b.logger.Debug("matter.rx.incorrect_ack", attrs...)
		return fmt.Errorf("%w: session=%d exchange=%d expected=%d received=%d", errIncorrectAck, rx.hdr.SessionID, rx.proto.ExchangeID, expected[len(expected)-1], rx.proto.AckCounter)
	}
}

// isStandaloneAck reports whether proto names a Secure Channel standalone
// ack: the one place the header's opcode byte meets
// [mrp.StandaloneAckOpcode] outside the Secure Channel dispatcher.
func isStandaloneAck(proto message.ProtocolHeader) bool {
	return proto.ProtocolID == mrp.SecureChannelProtocolID && mrp.SCOpcode(proto.Opcode) == mrp.StandaloneAckOpcode
}
