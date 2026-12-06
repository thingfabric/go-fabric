// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/secure/channel"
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
	// [mrp.SecureChannelProtocolID]. Per Matter §4.10 the bridge
	// silently drops these.
	ErrUnknownProtocol = errors.New("bridge: unknown protocol id")
	// ErrUnsupportedOpcode is logged when an IM datagram carries an
	// opcode the bridge does not service (responses, or opcodes it does
	// not serve).
	ErrUnsupportedOpcode = errors.New("bridge: unsupported IM opcode")
	// ErrSessionMissing is logged when an encrypted datagram references
	// a SessionID that the operational session manager does not know.
	// Per Matter §4.6 the bridge silently drops the datagram.
	ErrSessionMissing = errors.New("bridge: session not found")
	// ErrUnsecuredIM is logged when an Interaction Model message arrives
	// on the unsecured session 0. The Interaction Model requires a secure
	// session (matter.js InteractionServer.ts:161), so the datagram is
	// dropped without a reply.
	ErrUnsecuredIM = errors.New("bridge: interaction model message on the unsecured session")
)

// SessionLookup is the narrow operational-session port the receive
// pipeline depends on. Backed by `secure/operational.Manager` in the
// production daemon; tests substitute an in-memory fake.
//
// SessionID==0 always returns (nil, false) by convention — the
// unsecured "session 0" is reserved by Matter for PASE / commissioning
// traffic, which the receive pipeline routes to the unsecured path
// before consulting SessionLookup.
type SessionLookup interface {
	// Lookup returns the session for sessionID. The second return is
	// false when no session is registered.
	//
	// It returns the same *channel.Session for a session's whole life: the
	// pointer is the session's identity to the clusters
	// (core.WithInvokeSession) — a CSRRequest binds to it and AddNOC must
	// come on it — so a fresh object per call would leave a CSR that its
	// own session cannot consume (review II, Fable R3-1b).
	Lookup(sessionID datatype.SessionID) (*channel.Session, bool)
}

// noopSessionLookup is the default when the bridge starts without a
// session manager — every Lookup misses, so encrypted datagrams are
// dropped with [ErrSessionMissing]. Sufficient for a listener-only
// smoke test (no commissioner can complete CASE without the
// operational manager).
type noopSessionLookup struct{}

func (noopSessionLookup) Lookup(datatype.SessionID) (*channel.Session, bool) { return nil, false }

// AttachSessionLookup wires a session lookup into the bridge after
// construction. Calling this twice replaces the previous lookup.
// Pass nil to revert to the no-op.
//
// Wiring is post-construction (rather than a New parameter) because
// the operational manager itself needs the bridge's UDP listener to
// drive its session-establishment flows — a chicken-and-egg
// resolution the daemon orchestrates by passing the bridge to the
// manager and the manager to the bridge after both exist.
func (b *Bridge) AttachSessionLookup(lookup SessionLookup) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if lookup == nil {
		b.sessions = noopSessionLookup{}
		return
	}
	b.sessions = lookup
}

// dispatch is the actual receive pipeline, broken out of
// [Bridge.handleDatagram] so tests can drive it without spinning up
// a real UDP listener. Returns the first error encountered for
// observability; the UDP handler discards it after logging.
func (b *Bridge) dispatch(ctx context.Context, buf []byte, src net.Addr) error { //nolint:funlen // one sequential receive pipeline; the initiated-exchange hook and the protocol switch read as one
	// A group message is authenticated under an operational group key,
	// not a session: it takes its own path before any unicast handling
	// (matter.js ExchangeManager #receiveMessage branches on the session
	// type the same way). refuseUnicastPrivacy below therefore only ever
	// sees unicast frames, where it drops one carrying the P bit.
	if isGroupDatagram(buf) {
		// One group datagram at a time, in arrival order. The listener
		// hands every datagram its own goroutine; a controller that sends
		// a group message on each of its interfaces (chip SessionManager
		// under CHIP_SYSTEM_CONFIG_MULTICAST_HOMING) delivers two copies
		// microseconds apart, and run concurrently the copy that lost the
		// replay check reported MessageReplay while the winner was still
		// dispatching — the GroupcastTesting events came out as
		// MessageReplay before Success (TC-ACE-1.6 steps 20a / 20g). The
		// second copy IS a replay and is reported as one, as matter.js
		// (ExchangeManager #receiveMessage, DuplicateMessageError →
		// MessageReplay) and chip (SessionManager VerifyOrTrustFirstGroup)
		// report it; what they also do is finish the first copy before
		// looking at the second — matter.js on its single event loop, chip
		// on its single device loop. Group messages get no response and no
		// MRP traffic, so holding the line here cannot stall an exchange
		// the way serialising unicast receive did (transport/udp Serve).
		b.groupRx.Lock()
		defer b.groupRx.Unlock()
		return b.dispatchGroupMessage(ctx, buf, udpAddrOf(src))
	}
	// A unicast frame carrying the P bit is dropped before its header is
	// read ([refuseUnicastPrivacy]).
	if err := refuseUnicastPrivacy(buf); err != nil {
		b.logger.Debug("matter.rx.privacy_unmask",
			slog.String("src", srcString(src)),
			slog.Any("err", err))
		return err
	}
	hdr, hdrLen, err := message.UnmarshalHeader(buf)
	if err != nil {
		b.warnPerDatagram(ctx, "matter.rx.header",
			slog.String("src", srcString(src)),
			slog.Int("bytes", len(buf)),
			slog.Any("err", err))
		return err
	}
	if hdrLen > len(buf) {
		// Defensive — UnmarshalHeader should already fail in this
		// case, but the dispatch loop must never index past the slice.
		err := fmt.Errorf("bridge: header consumed %d > %d bytes", hdrLen, len(buf))
		b.logger.Warn("matter.rx.header_overflow", slog.Any("err", err))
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
	// connectedhomeip src/transport/SessionManager.cpp:1054-1068 at
	// 6170af84 sets the peer address only inside `if (isDuplicate ==
	// SessionMessageDelegate::DuplicateMessage::No)`; matter.js
	// packages/protocol/src/protocol/ExchangeManager.ts:462-486 at
	// db021da0 adopts the address ("the new message wins") only for a
	// non-duplicate initiator message that opens a new exchange. This
	// follows connectedhomeip's rule — every new message — so a peer
	// whose address changed is reached again by its next message on any
	// exchange (by_design BD-chip-SessionRouteByNewCounter).
	if !duplicate && hdr.SessionID != 0 && !isNilRoute(src) {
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
		b.warnPerDatagram(ctx, "matter.rx.protocol_header",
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
		if err := b.refuseNewMessage(src, &hdr, proto); err != nil {
			return err
		}
	}

	// Reliable inbound traffic: register an ACK obligation. The
	// pump goroutine fires a StandaloneAck if no piggyback opportunity
	// arises within the grace window; sendReply paths discharge the
	// obligation directly when they fire.
	if proto.NeedsAck {
		b.owedInboundAck(b.inboundAckRoute(src, &hdr, proto, duplicate), &hdr, proto)
	}

	// Authentic duplicate (MRP retransmit): we already ran the IM
	// handler when the original arrived. Re-running would corrupt
	// fabric-scoped state (e.g. AddNOC twice) — but the peer is
	// retransmitting because it never saw our previous ack, so we
	// MUST send a fresh StandaloneAck for THIS counter, and
	// immediately: the obligation owedInboundAck registered above
	// carries the piggyback grace window, behind which a duplicate
	// ack must not hide (the peer would retransmit again meanwhile).
	// Expedite it to due-now, flush the pump, drop processing — unless
	// the liveness kick retransmitted the exchange's outstanding message,
	// which acknowledges the duplicate itself ([Bridge.kickForLiveness]).
	// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:514-523 at db91886c
	// (duplicate + requiresAck: sendStandaloneAckForMessage without delay
	// unless #kickRetransmissionForLiveness re-sent the pending message).
	if duplicate {
		if proto.NeedsAck && b.kickForLiveness(&hdr, proto) {
			b.dischargeOwedAck(hdr.SessionID, proto.ExchangeID, !proto.Initiator)
			b.logger.Debug("matter.rx.duplicate_kicked",
				slog.String("src", srcString(src)),
				slog.Int("session_id", int(hdr.SessionID)),
				slog.Int("exchange_id", int(proto.ExchangeID)),
				slog.Uint64("counter", uint64(hdr.MessageCounter)))
			return nil
		}
		b.expediteDuplicateAck(hdr.SessionID, proto.ExchangeID, !proto.Initiator)
		b.RunAckPumpOnce(b.clk().Now())
		b.logger.Debug("matter.rx.duplicate_acked",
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
	// Applies to both IM and SC datagrams; the SC dispatch also
	// runs an exchange-id-keyed Discharge for the legacy AckHandler
	// (those two layers track different obligations). Successful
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
		case outbound.AckOnExchange(hdr.SessionID, proto.ExchangeID, roleOf(!proto.Initiator), proto.AckCounter):
			b.releaseReportCounter(hdr.SessionID, proto.AckCounter)
		}
	}

	// Strip the protocol header so the per-protocol handler gets the
	// payload only.
	bodyOffset := protocolHeaderSize(proto)
	if bodyOffset > len(plain) {
		err := fmt.Errorf("bridge: protocol header consumed %d > %d bytes", bodyOffset, len(plain))
		b.logger.Warn("matter.rx.protocol_overflow", slog.Any("err", err))
		return err
	}
	payload := plain[bodyOffset:]

	// Interaction Model (0x0001) and Secure Channel (0x0000) are
	// Common-vendor protocols. A datagram that carries a vendor id (the
	// exchange V flag, VendorID != Common 0x0000) belongs to a
	// vendor-specific protocol the bridge does not implement — even if its
	// low 16-bit protocol id collides with IM/SC. matter.js keys dispatch on
	// the full 32-bit id (vendorId*0x10000 + protocolId,
	// MessageCodec.ts:466-467 at db021da0), so a vendor-qualified protocol
	// never routes into the common handlers; reject it before the switch
	// rather than feeding a forged frame into the PASE/IM machinery.
	if proto.HasVendorID && proto.VendorID != 0 {
		err := fmt.Errorf("%w: vendor=0x%04X protocol=0x%04X", ErrUnknownProtocol, proto.VendorID, proto.ProtocolID)
		b.logger.Debug("matter.rx.vendor_protocol",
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
		return b.handleIMOpcode(ctx, src, &hdr, proto, payload)
	case mrp.SecureChannelProtocolID:
		//nolint:contextcheck // secure-channel handshake (PASE/CASE) runs on the bridge handler context internally; the per-datagram dispatch + test harness keep a ctx-free signature
		return b.dispatchSecureChannel(src, &hdr, proto, payload)
	default:
		err := fmt.Errorf("%w: 0x%04X", ErrUnknownProtocol, proto.ProtocolID)
		b.logger.Debug("matter.rx.unknown_protocol",
			slog.String("src", srcString(src)),
			slog.Int("protocol_id", int(proto.ProtocolID)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Any("err", err))
		return err
	}
}

// unsecuredWindowTable is the per-source duplicate-detection state of the
// unsecured session, and its lifetime is the handshake's: matter.js keeps
// the reception state in the UnsecuredSession, and an unsecured session
// created for an inbound message does not outlive that message unless a
// protocol handler adopts it — PASE and CASE do, until their exchange ends
// (packages/protocol/src/protocol/ExchangeManager.ts:244-256,
// packages/protocol/src/session/UnsecuredSession.ts:94-102 at db021da0).
//
// Here a window is bound to the exchanges of its source's new messages and
// is dropped at the end of a message once none of them holds handshake
// state ([Bridge.unsecuredExchangeLive]), and by the next new source once
// its handshakes' state is gone. So a source whose datagram starts nothing
// leaves nothing behind, and a handshake's window stays while a
// retransmission of its last message can still arrive — until its reply is
// acknowledged or given up — whatever exchange another datagram claiming
// the same source node id names (review II, R2-P2-dr-req-02).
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
// message scanning and cloning it under the table's lock (review II,
// R2-P2-rr-dev-02). Past the cap a new exchange is not bound: its window
// lives on only while an exchange bound before holds handshake state, and
// once the window goes the handshake handler's own state-replay guard
// rejects a genuine replay, as past [maxUnsecuredWindows].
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
	b.mu.RLock()
	tracker := b.outboundReliable
	pase := !b.paseInFlightSince.IsZero() && b.paseInFlight == key &&
		b.clk().Now().Sub(b.paseInFlightSince) <= pasePairingTimeout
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
func (b *Bridge) inboundAckRoute(src net.Addr, hdr *message.Header, proto message.ProtocolHeader, duplicate bool) net.Addr {
	if !duplicate || hdr.SessionID == 0 || !routeUsesMRP(src) {
		return src
	}
	key := mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: proto.ExchangeID, Initiator: !proto.Initiator}
	if target, ok := b.replyRoute(key); ok && !isNilRoute(target.src) {
		return target.src
	}
	if raw, ok := b.sessionPeerAddrs.Load(hdr.SessionID); ok {
		if addr, ok := raw.(net.Addr); ok && !isNilRoute(addr) {
			return addr
		}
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
		// source node id there is nothing stable to key on — treat as fresh
		// (the handshake handler's own state-replay guard still catches it).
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
		// Burst-detector emits a single INFO row when the same
		// session-id arrives repeatedly within a short window — the
		// classic fingerprint of an iPhone holding a stale
		// MTRDeviceController SecureSession after a RemoveFabric. The
		// remediation is operator-visible (reboot the iPhone) because
		// the daemon already closed the session as part of
		// RemoveFabric; there is no further wire action that can clear
		// Apple's local cache. matter.js and chip behave identically on
		// the wire (silent drop); only the diagnostic differs.
		if b.sessionMissTracker.record(hdr.SessionID, b.clk().Now()) {
			b.logger.Info("matter.rx.session_miss.burst",
				slog.Int("session_id", int(hdr.SessionID)),
				slog.String("hint", "controller is retransmitting on a session-id the bridge no longer holds — typical fingerprint of Apple iPhone stale-session cache after RemoveFabric; remediation is to reboot the iPhone"))
		}
		return nil, false, err
	}
	plain, duplicate, err := sess.Decrypt(hdr, securityFlagsByte(hdr), body)
	if err != nil {
		// Log at DEBUG when the failure looks like a stale-session
		// retry (Apple Home re-emits old MRP retransmissions on a
		// previously-known session-id for ~30 s after the controller
		// clears the bridge from iCloud-Heim). Spec-compliant response
		// is a Secure-Channel CLOSE_SESSION StatusReport, but the
		// authenticated exchange ID lives inside the body we can no
		// longer decrypt — we cannot answer cleanly. Downgrading the
		// log keeps the operator focused on real failures while the
		// MRP retries fade out naturally.
		b.logger.Debug("matter.rx.decrypt",
			slog.Int("session_id", int(hdr.SessionID)),
			slog.Any("err", err))
		return nil, false, err
	}
	// Single inbound-activity chokepoint: every message that decrypted
	// and authenticated — MRP retransmits (duplicate=true) included —
	// refreshes the session's Rx activity so the idle reaper never
	// evicts a session whose peer is demonstrably alive. Mirrors
	// matter.js packages/protocol/src/protocol/ExchangeManager.ts:362-364 at
	// db021da0, where session.notifyActivity(true) runs after the duplicate
	// check, for a duplicate too.
	b.notifySessionActivity(hdr.SessionID, true)
	return plain, duplicate, nil
}

// notifySessionActivity refreshes the operational session's activity
// timestamps through the attached lookup's optional
// [SessionActivityMarker] capability. rx=true marks an authenticated
// inbound decrypt (idle-reaper timestamp + peer-activity timestamp),
// rx=false marks an outbound secure send (idle-reaper timestamp only).
// The Go translation of matter.js Session.ts:127 notifyActivity — a
// lookup without the capability (test fakes) degrades to a no-op.
func (b *Bridge) notifySessionActivity(sessionID datatype.SessionID, rx bool) {
	b.mu.RLock()
	lookup := b.sessions
	b.mu.RUnlock()
	marker, ok := lookup.(SessionActivityMarker)
	if !ok {
		return
	}
	if rx {
		marker.MarkActiveRx(sessionID)
		b.noteInboundActivity()
		return
	}
	marker.MarkActiveTx(sessionID)
}

// handleIMOpcode fans out by opcode into the IM Handle* surfaces and
// ships the structured response back via [Bridge.sendReply]. Errors
// at any stage are logged and the datagram is dropped; the
// commissioner retries per MRP.
//
// The mapping from request opcode → response opcode follows Matter
// §10.5 Table 18:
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
func (b *Bridge) handleIMOpcode(ctx context.Context, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte) error {
	b.load.imReceived.Add(1)
	b.count(contract.MetricIMReceived)
	switch classifyIMOpcode(proto.Opcode, requestHdr.SessionType, requestHdr.SessionID) {
	case imGateProceed:
		if b.unsolicitedRequest(src, requestHdr, proto) {
			return nil
		}
		// fall through to decode + dispatch below
	case imGateAbsorbStatusResp:
		return b.absorbStatusResponse(src, requestHdr, proto, payload)
	case imGateRejectUnsupported:
		return b.rejectUnsupportedOpcode(src, requestHdr, proto)
	case imGateRejectGroupSession:
		// Dropped without a reply, as the live group path does
		// ([Bridge.dispatchGroupMessage] — group datagrams leave the
		// receive path before this function, so this arm only keeps the
		// two from diverging). matter.js throws InvalidAction and sends
		// the status only `if (!isGroupSession)`
		// (packages/protocol/src/interaction/InteractionMessenger.ts
		// :354-358, :458-460 at db021da0); chip returns without one
		// (src/app/InteractionModelEngine.cpp:1059-1066 at 6170af84).
		b.logger.Debug("matter.rx.im.group_reject",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)))
		return nil
	case imGateDropUnsecured:
		err := fmt.Errorf("%w: opcode=0x%02X", ErrUnsecuredIM, proto.Opcode)
		b.logger.Debug("matter.rx.im.unsecured",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Any("err", err))
		return err
	}

	dispatcher := b.Dispatcher()
	if dispatcher == nil {
		b.logger.Debug("matter.rx.im.no_dispatcher",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)))
		return nil
	}

	dec := tlv.NewDecoder(payload)
	switch proto.Opcode {
	case im.OpcodeReadRequest:
		req, err := im.UnmarshalReadRequestTLV(dec)
		if err != nil {
			b.logger.Warn("matter.rx.im.read_decode", slog.Any("err", err))
			return b.replyDecodeError(src, requestHdr, proto, "read", err)
		}
		return b.dispatchReadRequest(ctx, src, requestHdr, proto, dispatcher, req)
	case im.OpcodeWriteRequest:
		req, err := im.UnmarshalWriteRequestTLV(dec, attributeValueReader)
		if err != nil {
			b.logger.Warn("matter.rx.im.write_decode", slog.Any("err", err))
			if im.SuppressResponseOf(payload) {
				b.suppressStatus(src, requestHdr, proto, "write_decode", im.StatusInvalidAction)
				return err
			}
			return b.replyDecodeError(src, requestHdr, proto, "write", err)
		}
		return b.dispatchWriteRequest(ctx, src, requestHdr, proto, dispatcher, req)
	case im.OpcodeInvokeRequest:
		req, err := im.UnmarshalInvokeRequestTLV(dec, commandFieldsReader)
		if err != nil {
			b.logger.Warn("matter.rx.im.invoke_decode", slog.Any("err", err))
			if im.SuppressResponseOf(payload) {
				b.suppressStatus(src, requestHdr, proto, "invoke_decode", im.StatusInvalidAction)
				return err
			}
			return b.replyDecodeError(src, requestHdr, proto, "invoke", err)
		}
		return b.dispatchInvokeRequest(ctx, src, requestHdr, proto, dispatcher, req)
	case im.OpcodeSubscribeRequest:
		req, err := im.UnmarshalSubscribeRequestTLV(dec)
		if err != nil {
			b.logger.Warn("matter.rx.im.subscribe_decode", slog.Any("err", err))
			return b.replyDecodeError(src, requestHdr, proto, "subscribe", err)
		}
		return b.handleSubscribeRequest(ctx, src, requestHdr, proto, req)
	case im.OpcodeTimedRequest:
		req, err := im.UnmarshalTimedRequestTLV(dec)
		if err != nil {
			b.logger.Warn("matter.rx.im.timed_decode", slog.Any("err", err))
			return b.replyDecodeError(src, requestHdr, proto, "timed", err)
		}
		return b.dispatchTimedRequest(src, requestHdr, proto, req)
	}
	return nil
}

// unsolicitedRequest reports, and logs, an IM request that is not an
// initiator message. Such a request reaches handleIMOpcode only on an
// exchange this node did not open ([Bridge.deliverInitiatedSecure] claims
// the others): it is acknowledged at once — the ack owed since receipt
// ([Bridge.ackUnansweredRequest]) — and not served. Mirrors matter.js
// packages/protocol/src/protocol/ExchangeManager.ts:462-467 at db021da0 (an
// exchange for a protocol handler only for
// `message.payloadHeader.isInitiatorMessage`) and :496-507 (an unsolicited
// message that requires an ack is acknowledged and ignored; :502 sends the
// standalone acknowledgement before the exchange closes, not after a
// piggyback window).
func (b *Bridge) unsolicitedRequest(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader) bool {
	if proto.Initiator {
		return false
	}
	b.ackUnansweredRequest(requestHdr, proto)
	b.logger.Debug("matter.rx.im.unsolicited",
		slog.String("src", srcString(src)),
		slog.Int("opcode", int(proto.Opcode)),
		slog.Int("exchange_id", int(proto.ExchangeID)))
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
// db021da0: `exchange.hasExpiredTimedInteraction()` → Status.Timeout
// first (:426-429 write, :994-997 invoke), then `timedRequest !==
// exchange.hasTimedInteraction()` → Status.TimedRequestMismatch in both
// directions (:431-436, :999-1004); connectedhomeip
// src/app/TimedHandler.cpp:61-72 at 6170af84 answers Timeout before it
// looks at the message. The mismatch for a set flag without a window was
// found by the CHIP Python harness (TC-IDM-1.2 step 8).
func (b *Bridge) checkTimedGate(timedFlag bool, sessionID datatype.SessionID, exchangeID datatype.ExchangeID) (im.StatusCode, bool) {
	raw, window := b.routing.timedDeadlines.LoadAndDelete(timedKey{sessionID: sessionID, exchangeID: exchangeID})
	if window {
		if deadline, isTime := raw.(time.Time); !isTime || b.clk().Now().After(deadline) {
			return im.StatusTimeout, true
		}
	}
	if timedFlag != window {
		return im.StatusTimedRequestMismatch, true
	}
	return 0, false
}

// timedWindowRunning reports whether the exchange has a timed window that
// has not expired, without consuming it — matter.js
// exchange.hasActiveTimedInteraction()
// (packages/protocol/src/protocol/MessageExchange.ts:1101-1103 at db021da0).
func (b *Bridge) timedWindowRunning(sessionID datatype.SessionID, exchangeID datatype.ExchangeID) bool {
	raw, ok := b.routing.timedDeadlines.Load(timedKey{sessionID: sessionID, exchangeID: exchangeID})
	if !ok {
		return false
	}
	deadline, isTime := raw.(time.Time)
	return isTime && !b.clk().Now().After(deadline)
}

// NotifyDeviceReachable fires the §9.13.6 BridgedDeviceBasicInformation
// ReachableChanged event for every bridged endpoint backed by the given
// physical device (scope + deviceAddress) when its availability flips.
// Both coordinates are the owner's own — see [endpoint.Snapshot.Scope]
// and [endpoint.Spec.DeviceAddress] — so one device's several endpoints
// are addressed together without this package knowing what a device is.
//
// The attribute itself self-heals — cluster servers are reconstructed
// per dispatch and read dev.Available() live (see endpoint/materialize.go)
// — but a Read alone does not push the change to an active subscription.
// This method supplies the event half: the daemon subscribes to the
// central's device-availability lifecycle signal and calls in here so
// subscribed commissioners (Apple Home, Google Home) learn about a CCU
// device dropping offline without polling.
//
// Mirrors matter.js BridgedDeviceBasicInformationServer, where mutating
// `reachable` triggers `events.reachableChanged.emit({ reachableNewValue })`.
// We route the same event through the bridge's MatterEmitEvent pipeline,
// addressed to each matching bridged endpoint.
func (b *Bridge) NotifyDeviceReachable(scope, deviceAddress string, reachable bool) {
	if b == nil {
		return
	}
	topo := b.Topology()
	if topo == nil {
		return
	}
	for _, ep := range topo.Bridged() {
		if ep == nil {
			continue
		}
		if ep.Scope != scope || ep.DeviceAddress != deviceAddress {
			continue
		}
		b.notifyReachable(ep, reachable)
	}
}

// NotifyEndpointReachable is [Bridge.NotifyDeviceReachable] for the one
// bridged endpoint with id endpointID: the ReachableChanged event, the
// DataVersion bump and the Reachable attribute marked dirty — what
// device.Device.SetReachable reaches through the node. It reports false
// when no bridged endpoint has the id. Mirrors matter.js
// BridgedDeviceBasicInformationServer, which reacts to a change of its
// Reachable with the event (BridgedDeviceBasicInformationServer.ts:37
// reactTo, #emitReachableChange at :100-102).
func (b *Bridge) NotifyEndpointReachable(endpointID datatype.EndpointNumber, reachable bool) bool {
	if b == nil {
		return false
	}
	topo := b.Topology()
	if topo == nil {
		return false
	}
	for _, ep := range topo.Bridged() {
		if ep != nil && ep.ID == endpointID {
			b.notifyReachable(ep, reachable)
			return true
		}
	}
	return false
}

// NotifyEndpointNodeLabel sets the BridgedDeviceBasicInformation NodeLabel
// of the bridged endpoint with id endpointID to label — the host's rename,
// stored before it is served as a controller's write is
// (endpoint.Endpoint.SetNodeLabel) — bumps the cluster's DataVersion and
// marks the attribute dirty, so a subscribed controller reads the new
// name. It reports false when no bridged endpoint has the id; a refused
// store serves nothing, reports nothing and is returned
// (R2-P5-apidev-16, decision 226).
func (b *Bridge) NotifyEndpointNodeLabel(endpointID datatype.EndpointNumber, label string) (bool, error) {
	ep := b.bridgedEndpoint(endpointID)
	if ep == nil {
		return false, nil
	}
	if err := ep.SetNodeLabel(label); err != nil {
		return true, err
	}
	b.nodeLabelChanged(ep)
	return true, nil
}

// NotifyEndpointHostName gives the bridged endpoint with id endpointID the
// host's current name (endpoint.Endpoint.SetHostName): a host statement,
// persisted nowhere, served as the NodeLabel while no label is written.
// When it is served, the cluster's DataVersion is bumped and the attribute
// marked dirty, as for a rename; a written label keeps winning and nothing
// is reported. It reports false when no bridged endpoint has the id.
func (b *Bridge) NotifyEndpointHostName(endpointID datatype.EndpointNumber, name string) bool {
	ep := b.bridgedEndpoint(endpointID)
	if ep == nil {
		return false
	}
	if ep.SetHostName(name) {
		b.nodeLabelChanged(ep)
	}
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

// nodeLabelChanged bumps ep's BridgedDeviceBasicInformation DataVersion
// and marks its NodeLabel dirty for the subscriptions.
func (b *Bridge) nodeLabelChanged(ep *endpoint.Endpoint) {
	ep.BumpClusterDataVersion(core.BridgedDeviceBasicInformationClusterID)
	if mgr := b.subscriptionManagerLocked(); mgr != nil {
		mgr.OnAttributeChanged(im.ConcreteAttributePath{
			Endpoint:     ep.ID,
			Cluster:      core.BridgedDeviceBasicInformationClusterID,
			Attribute:    bdbidef.AttrNodeLabel,
			HasEndpoint:  true,
			HasCluster:   true,
			HasAttribute: true,
		})
	}
}

// notifyReachable is the reachability flip of one bridged endpoint.
func (b *Bridge) notifyReachable(ep *endpoint.Endpoint, reachable bool) {
	mgr := b.subscriptionManagerLocked()
	// Priority INFO, matching the cluster-side emitter and matter.js
	// HEAD bridged-device-basic-information.element.ts:55.
	b.MatterEmitEvent(ep.ID,
		core.BridgedDeviceBasicInformationClusterID,
		core.EventReachableChanged,
		core.ReachableChangedEvent{ReachableNewValue: reachable},
		contract.EventPriorityInfo)
	// Advance the endpoint-hosted BDBI DataVersion — the reachability
	// flip is a cluster state change, so DataVersionFilters must miss
	// afterwards (matter.js Datasource.ts:1456-1457 at db021da0: a
	// commit that changed a property advances the version).
	ep.BumpClusterDataVersion(core.BridgedDeviceBasicInformationClusterID)
	// Also dirty the Reachable ATTRIBUTE (BDBI 0x0039 / 0x0011), not
	// just fire the event: a controller subscribed to the attribute
	// (Google Home tracks it) otherwise shows stale reachability until
	// it re-subscribes. matter.js's reactive state marks the attribute
	// dirty on the same change. Mirrors the Descriptor.PartsList
	// dirty-mark pattern in bridge.go.
	if mgr != nil {
		mgr.OnAttributeChanged(im.ConcreteAttributePath{
			Endpoint:     ep.ID,
			Cluster:      core.BridgedDeviceBasicInformationClusterID,
			Attribute:    0x0011, // Reachable (§9.13.5)
			HasEndpoint:  true,
			HasCluster:   true,
			HasAttribute: true,
		})
	}
	b.logger.Debug("matter.bridge.reachable_changed",
		slog.Int("endpoint", int(ep.ID)),
		slog.String("scope", ep.Scope),
		slog.String("address", ep.DeviceAddress),
		slog.Bool("reachable", reachable))
}

// replyTimedStatus is the rejection path for a checkTimedGate hit. It
// emits a StatusResponse with the supplied code and discharges the
// owed ACK so the commissioner doesn't retransmit.
// replyStatusUnlessSuppressed answers a Write or Invoke request that fails
// before it is dispatched with a StatusResponse — unless the request set
// SuppressResponse. Then the transaction ends silently: only the owed MRP
// acknowledgement goes out. Mirrors matter.js InteractionMessenger.ts
// InteractionServerMessenger (4bf21e80, #4570): #decodeRequest records the
// request's SuppressResponse and the sendStatus override sends nothing while
// it is set, so every error status handleRequest's catch raises for a
// suppressed Write or Invoke — timed mismatch or timeout, a chunked or
// batch InvalidAction, a decode failure — is suppressed, as the CHIP SDK
// 1.6.1 does. Read, Subscribe and Timed requests have no such field.
func (b *Bridge) replyStatusUnlessSuppressed(suppress bool, src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, stage string, status im.StatusCode) error {
	if suppress {
		b.suppressStatus(src, requestHdr, proto, stage, status)
		return nil
	}
	return b.replyTimedStatus(src, requestHdr, proto, stage, status)
}

// suppressStatus ends a suppressed request's transaction without a
// StatusResponse; the acknowledgement it owes goes out
// ([Bridge.ackUnansweredRequest]).
func (b *Bridge) suppressStatus(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, stage string, status im.StatusCode) {
	b.ackUnansweredRequest(requestHdr, proto)
	b.logger.Debug("matter.rx.im.status_suppressed",
		slog.String("src", srcString(src)),
		slog.String("stage", stage),
		slog.String("status", status.String()))
}

// ackUnansweredRequest sends now the acknowledgement owed for a request
// whose exchange ends without a reply to carry it — a Write or Invoke whose
// SuppressResponse elides the answer. Mirrors matter.js
// packages/protocol/src/interaction/InteractionMessenger.ts:462 at
// db021da0 (the exchange closed after the handler) and
// packages/protocol/src/protocol/MessageExchange.ts:1150-1156 (close sends
// the standalone acknowledgement of the message still owed one, at once).
// Left to the pump's grace window instead, the peer retransmits first;
// discharged, it is never sent and the peer retransmits until the
// duplicate is acknowledged. No-op when nothing is owed or no tracker is
// wired.
func (b *Bridge) ackUnansweredRequest(requestHdr *message.Header, proto message.ProtocolHeader) {
	b.expediteDuplicateAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	b.RunAckPumpOnce(b.clk().Now())
}

func (b *Bridge) replyTimedStatus(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, stage string, status im.StatusCode) error {
	body, err := EncodeStatusResponse(im.StatusResponse{Status: status})
	if err != nil {
		debugReplyError(b.logger, "encode_timed_"+stage, src, err)
		return err
	}
	if err := b.sendReply(src, requestHdr, proto, im.OpcodeStatusResponse, body); err != nil {
		debugReplyError(b.logger, "send_timed_"+stage, src, err)
		return err
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	b.logger.Debug("matter.rx.im.timed_reject",
		slog.String("src", srcString(src)),
		slog.String("stage", stage),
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

// securityFlagsByte returns the Security Flags byte the AEAD nonce is
// built from: the byte as received for a decoded header, the byte
// Marshal writes for one built in memory (see
// [message.Header.NonceSecurityFlags]). The encoder itself lives next
// to the decoder in the message package, so the byte fed to the nonce
// and the byte written to the wire cannot drift apart.
func securityFlagsByte(hdr *message.Header) uint8 {
	return hdr.NonceSecurityFlags()
}

// srcString defends against nil src — the udp.Handler signature
// allows it on certain error paths.
func srcString(src net.Addr) string {
	if isNilRoute(src) {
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

// IncreaseConfigurationVersion raises the BridgedDeviceBasicInformation
// ConfigurationVersion of every bridged endpoint backed by the given
// physical device (scope + deviceAddress, as for [Bridge.NotifyDeviceReachable])
// and, once, the node's BasicInformation ConfigurationVersion — a bridged
// node's configuration change is the bridge's too — and reports the changes
// to subscribers. Call it when the device's functionality changes (a
// thermostat rewired to support a new mode). Mirrors matter.js
// BridgedDeviceBasicInformationServer.increaseConfigurationVersion, which
// raises the root's BasicInformationServer version when called standalone
// (TC-BRBINFO-3.2).
func (b *Bridge) IncreaseConfigurationVersion(scope, deviceAddress string) ConfigurationVersions {
	out := ConfigurationVersions{Bridged: map[datatype.EndpointNumber]uint32{}}
	if b.increaseBridgedConfigurationVersion(scope, deviceAddress, out.Bridged) > 0 {
		out.Node = b.IncreaseNodeConfigurationVersion()
	}
	return out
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
// ConfigurationVersion of every bridged endpoint backed by the device, as
// [Bridge.IncreaseConfigurationVersion] does, but not the node's, and
// returns the endpoints it raised with their new versions.
// Mirrors matter.js BridgedDeviceBasicInformationServer.ts:79 (no root
// increment under a shared context).
func (c *ConfigurationChange) IncreaseConfigurationVersion(scope, deviceAddress string) map[datatype.EndpointNumber]uint32 {
	raised := map[datatype.EndpointNumber]uint32{}
	c.b.increaseBridgedConfigurationVersion(scope, deviceAddress, raised)
	for id, v := range raised {
		c.bridged[id] = v
	}
	return raised
}

// IncreaseEndpointConfigurationVersion raises the BridgedDeviceBasicInformation
// ConfigurationVersion of the one bridged endpoint with number id — not the
// other endpoints of its physical device, and not the node's, which the
// enclosing call raises once — marks it dirty and returns its new version;
// false when no bridged endpoint has that number (the root, the Aggregator
// and a part carry no BridgedDeviceBasicInformation). The node raises it
// for an endpoint whose served surface changed (node.Node, ADR 0030
// decision 6).
func (c *ConfigurationChange) IncreaseEndpointConfigurationVersion(id datatype.EndpointNumber) (uint32, bool) {
	topo := c.b.Topology()
	if topo == nil {
		return 0, false
	}
	for _, ep := range topo.Bridged() {
		if ep == nil || ep.ID != id {
			continue
		}
		v := ep.IncreaseConfigurationVersion()
		markConfigurationVersionDirty(c.b.subscriptionManagerLocked(), id, core.BridgedDeviceBasicInformationClusterID)
		c.bridged[id] = v
		return v, true
	}
	return 0, false
}

// IncreaseNodeConfigurationVersionWith runs change, then raises the node's
// BasicInformation ConfigurationVersion once, however many bridged devices
// change raised through its [ConfigurationChange] — one logical change of
// the bridge, one increment — and returns every version raised for the
// host to persist. A nil change raises the node's version alone. Mirrors
// matter.js BasicInformationServer.increaseConfigurationVersion
// (BasicInformationServer.ts:132-138: the callback first, the increment
// afterwards) and BridgedDeviceBasicInformationServer.increaseConfigurationVersion
// with the shared context (BridgedDeviceBasicInformationServer.ts:72-90).
func (b *Bridge) IncreaseNodeConfigurationVersionWith(change func(*ConfigurationChange)) ConfigurationVersions {
	out := ConfigurationVersions{Bridged: map[datatype.EndpointNumber]uint32{}}
	if b == nil {
		return out
	}
	if change != nil {
		change(&ConfigurationChange{b: b, bridged: out.Bridged})
	}
	out.Node = b.IncreaseNodeConfigurationVersion()
	return out
}

// increaseBridgedConfigurationVersion raises the device's bridged
// endpoints into raised, marks each dirty and returns how many it raised.
func (b *Bridge) increaseBridgedConfigurationVersion(scope, deviceAddress string, raised map[datatype.EndpointNumber]uint32) int {
	if b == nil {
		return 0
	}
	topo := b.Topology()
	if topo == nil {
		return 0
	}
	mgr := b.subscriptionManagerLocked()
	n := 0
	for _, ep := range topo.Bridged() {
		if ep == nil || ep.Scope != scope || ep.DeviceAddress != deviceAddress {
			continue
		}
		raised[ep.ID] = ep.IncreaseConfigurationVersion()
		markConfigurationVersionDirty(mgr, ep.ID, core.BridgedDeviceBasicInformationClusterID)
		n++
	}
	return n
}

// IncreaseNodeConfigurationVersion raises the root BasicInformation
// ConfigurationVersion — call it when the node's functionality changes in a
// way controllers should detect — reports it to subscribers and returns the
// new value for the host to persist. Zero when no BasicInformation server is
// attached to the root endpoint. Mirrors matter.js
// BasicInformationServer.increaseConfigurationVersion.
func (b *Bridge) IncreaseNodeConfigurationVersion() uint32 {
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
		if bi, ok := srv.(*core.BasicInformation); ok {
			v := bi.IncreaseConfigurationVersion()
			markConfigurationVersionDirty(b.subscriptionManagerLocked(), 0, 0x0028) // BasicInformation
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

// wireAdminEntryEvents connects the root's OperationalCredentials to its
// AccessControl: the default Administer entry AddNOC installs is an ACL
// change the AccessControl cluster reports (DataVersion and
// AccessControlEntryChanged), as matter.js's AccessControlServer does for
// the entry it adds on fabric creation.
func wireAdminEntryEvents(servers []contract.ClusterServer) {
	var opcreds *core.OperationalCredentials
	var acl *core.AccessControl
	for _, s := range servers {
		switch v := s.(type) {
		case *core.OperationalCredentials:
			opcreds = v
		case *core.AccessControl:
			acl = v
		}
	}
	if opcreds != nil && acl != nil {
		opcreds.SetOnAdminEntryInstalled(acl.NotifyAdminEntryInstalled)
	}
}

// wireCommissioned has the root's GeneralCommissioning end the
// commissioning window after a successful CommissioningComplete, as matter.js
// DeviceCommissioner does on failsafeContext.commissioned. Wired from
// whichever of AttachRootClusters / AttachCommissioningWindow comes second.
func wireCommissioned(servers []contract.ClusterServer, w *CommissioningWindow) {
	if w == nil {
		return
	}
	for _, s := range servers {
		if gc, ok := s.(*core.GeneralCommissioning); ok {
			gc.SetOnCommissioned(w.EndCommissioning)
			// ArmFailSafe over CASE answers BusyWithOtherAdmin while a
			// window is open and the fail-safe is not armed: matter.js
			// GeneralCommissioningServer.#armFailSafe consults
			// commissioner.windowStatus (9397828d, #4602). The predicate
			// existed in GeneralCommissioning but was never wired, so the
			// check never ran outside its unit tests.
			gc.SetIsCommissioningWindowOpen(w.IsOpen)
		}
	}
}

// replyDecodeError answers an IM request that does not decode with a
// StatusResponse instead of leaving the controller to time out: the
// status a typed decode error carries ([im.StatusCodeError]), FAILURE
// otherwise — matter.js InteractionMessenger.handleRequest sends
// StatusResponseError.of(error)?.code ?? Status.Failure for any error the
// handling of a request throws. Found by the CHIP harness (TC-ACL-2.3 waited
// ten seconds for a WriteResponse to a write it could not decode).
func (b *Bridge) replyDecodeError(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, op string, decodeErr error) error {
	status := im.StatusFailure
	var sce im.StatusCodeError
	if errors.As(decodeErr, &sce) {
		status = sce.MatterStatusCode()
	}
	body, err := EncodeStatusResponse(im.StatusResponse{Status: status})
	if err != nil {
		return err
	}
	if err := b.sendReply(src, requestHdr, proto, im.OpcodeStatusResponse, body); err != nil {
		debugReplyError(b.logger, "send_"+op+"_decode_status", src, err)
		return err
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
	return decodeErr
}

// refuseUnacknowledging applies the two receive rules of an exchange that
// holds a message from this node awaiting its acknowledgement
// ([Bridge.outstandingOn]), for every exchange — a secure session's
// interaction and BDX exchanges and the unsecured session's handshakes
// alike (review II, phase 7, decisions 276, 277):
//
//   - a message that carries no acknowledgement is refused with
//     [errPreviousAckMissing];
//   - a message whose acknowledgement names another counter is refused
//     with [errIncorrectAck], unless it is a standalone acknowledgement,
//     which passes on and clears nothing ([outboundReliableTracker.AckOnExchange]).
//
// Mirrors matter.js packages/protocol/src/protocol/MessageExchange.ts:521-534
// at db021da0 (onMessageReceived: with #sentMessageToAck set, no
// ackedMessageId throws "Previous message ack is missing", :523-525;
// another ackedMessageId throws "Incorrect ack received", :526-533, except
// for a standalone ack, :528-529). The rules sit after the duplicate check
// and before the acknowledgement is registered and the message delivered
// (:553-562); the throw is caught and logged by ExchangeManager.ts:435-437
// and :538-549, so a refused message is not acknowledged, not processed,
// and its exchange and the outstanding message stay — the peer's
// retransmissions of it are duplicates, acknowledged and never processed.
// Called before [Bridge.owedInboundAck] and before the acknowledgement is
// applied, so a refused message's acknowledgement clears nothing.
func (b *Bridge) refuseUnacknowledging(src net.Addr, hdr *message.Header, proto message.ProtocolHeader) error {
	expected := b.outstandingOn(hdr, proto)
	if len(expected) == 0 {
		return nil
	}
	attrs := []any{
		slog.String("src", srcString(src)),
		slog.Int("session_id", int(hdr.SessionID)),
		slog.Int("exchange_id", int(proto.ExchangeID)),
		slog.Uint64("counter", uint64(hdr.MessageCounter)),
	}
	switch {
	case !proto.HasAck:
		b.logger.Debug("matter.rx.previous_ack_missing", attrs...)
		return fmt.Errorf("%w: session=%d exchange=%d", errPreviousAckMissing, hdr.SessionID, proto.ExchangeID)
	case slices.Contains(expected, proto.AckCounter):
		return nil
	case isStandaloneAck(proto):
		return nil
	default:
		attrs = append(attrs,
			slog.Uint64("expected", uint64(expected[len(expected)-1])),
			slog.Uint64("ack_counter", uint64(proto.AckCounter)))
		b.logger.Debug("matter.rx.incorrect_ack", attrs...)
		return fmt.Errorf("%w: session=%d exchange=%d expected=%d received=%d", errIncorrectAck, hdr.SessionID, proto.ExchangeID, expected[len(expected)-1], proto.AckCounter)
	}
}

// isStandaloneAck reports whether proto names a Secure Channel standalone
// ack: the one place the header's opcode byte meets
// [mrp.StandaloneAckOpcode] outside the Secure Channel dispatcher.
func isStandaloneAck(proto message.ProtocolHeader) bool {
	return proto.ProtocolID == mrp.SecureChannelProtocolID && mrp.SCOpcode(proto.Opcode) == mrp.StandaloneAckOpcode
}
