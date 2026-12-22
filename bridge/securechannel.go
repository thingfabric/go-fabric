// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Errors surfaced by the Secure-Channel routing layer. As with the
// IM routing errors, these are logged inside the bridge and dropped
// — the commissioner retries per MRP.
var (
	// ErrPaseHandlerMissing is returned when a PASE opcode arrives
	// but no [PaseHandler] is wired. The bridge still drops the
	// datagram with a debug log so PASE traffic during pre-commissioner
	// boot does not flood the warn channel.
	ErrPaseHandlerMissing = errors.New("bridge: PASE handler not wired")
	// ErrCaseHandlerMissing is returned when a CASE (Sigma) opcode
	// arrives but no [CaseHandler] is wired.
	ErrCaseHandlerMissing = errors.New("bridge: CASE handler not wired")
)

// PaseHandler is the inbound PASE port — the Spake2+ verifier the
// `secure/spake2.Verifier` typically backs. Each method takes the
// inbound TLV payload (already stripped of message + protocol
// headers) and returns either the reply to send — an
// [mrp.HandshakeReply], its opcode and body (the router ships it back
// via [Bridge.sendReply]) — or an error. The zero reply with a nil error
// is "no reply needed" (e.g. Pake3 completes the exchange and the
// bridge's session manager picks up the new session in a separate
// hook).
//
// Method naming mirrors the spec opcode names. The bridge's router
// fans out by opcode → method, so adding a new PASE opcode is a
// one-line addition both here and in the router's switch.
type PaseHandler interface {
	// ProcessPBKDFParamRequest handles the commissioner's PBKDF param
	// request and produces a PBKDFParamResponse (opcode 0x21).
	ProcessPBKDFParamRequest(payload []byte) (mrp.HandshakeReply, error)
	// ProcessPake1 handles Pake1 and produces Pake2 (opcode 0x23).
	ProcessPake1(payload []byte) (mrp.HandshakeReply, error)
	// ProcessPake3 handles Pake3 and produces no reply (the bridge's
	// operational manager picks up the freshly-derived session keys
	// out-of-band). A non-nil response is allowed — the router ships
	// it if returned, useful for status acks.
	ProcessPake3(payload []byte) (mrp.HandshakeReply, error)
}

// CaseHandler is the inbound CASE (Sigma) port — typically backed
// by `secure/sigma.Responder`.
type CaseHandler interface {
	// ProcessSigma1 handles the commissioner's Sigma1 and produces
	// Sigma2 (opcode 0x31).
	ProcessSigma1(payload []byte) (mrp.HandshakeReply, error)
	// ProcessSigma3 handles Sigma3 and produces no reply on success
	// (the operational session is registered out-of-band). May
	// return a status ack.
	ProcessSigma3(payload []byte) (mrp.HandshakeReply, error)
	// ProcessSigma2Resume handles the resumption variant. Returns
	// either a Sigma2_Resume reply or an error rejecting the
	// resumption (commissioner falls back to full Sigma1). The bridge's
	// router does not call it: a Sigma2_Resume the responder receives
	// is acknowledged and not answered ([Bridge.dispatchSigma2Resume]).
	ProcessSigma2Resume(payload []byte) (mrp.HandshakeReply, error)
}

// noopPaseHandler is the default when no PASE handler is wired.
type noopPaseHandler struct{}

func (noopPaseHandler) ProcessPBKDFParamRequest([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrPaseHandlerMissing
}

func (noopPaseHandler) ProcessPake1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrPaseHandlerMissing
}

func (noopPaseHandler) ProcessPake3([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrPaseHandlerMissing
}

// noopCaseHandler is the default when no CASE handler is wired.
type noopCaseHandler struct{}

func (noopCaseHandler) ProcessSigma1([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrCaseHandlerMissing
}

func (noopCaseHandler) ProcessSigma3([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrCaseHandlerMissing
}

func (noopCaseHandler) ProcessSigma2Resume([]byte) (mrp.HandshakeReply, error) {
	return mrp.HandshakeReply{}, ErrCaseHandlerMissing
}

// HandshakeKey names one handshake on the unsecured session: the node id of
// its initiator and the exchange id that initiator chose. Exchange ids are
// the initiator's choice and only unique per initiator, so a handshake's
// state is found by both — a message from another initiator naming the same
// exchange id belongs to another handshake. Mirrors matter.js, which finds
// the unsecured session by the initiator's node id and the exchange inside
// that session (packages/protocol/src/protocol/ExchangeManager.ts:307-311 and
// :400 at effbe2151).
type HandshakeKey struct {
	// InitiatorNodeID is the initiator's (ephemeral) node id: the message's
	// destination node id when it carries one — a responder's message names
	// the initiator there — else its source node id
	// (ExchangeManager.ts:307, `packet.header.destNodeId ??
	// packet.header.sourceNodeId`). Zero for a message that carries neither.
	InitiatorNodeID datatype.NodeID
	// ExchangeID is the exchange the initiator opened the handshake on.
	ExchangeID datatype.ExchangeID
}

// handshakeKeyOf is the [HandshakeKey] of an unsecured message on
// exchangeID.
func handshakeKeyOf(hdr *message.Header, exchangeID datatype.ExchangeID) HandshakeKey {
	key := HandshakeKey{ExchangeID: exchangeID}
	switch {
	case hdr.DestSize == message.DestNodeID:
		key.InitiatorNodeID = datatype.NodeID(hdr.DestNodeID)
	case hdr.HasSourceNodeID:
		key.InitiatorNodeID = datatype.NodeID(hdr.SourceNodeID)
	}
	return key
}

// PaseHandlerProvider returns a [PaseHandler] scoped to a single
// PASE handshake — one initiator's exchange ([HandshakeKey]). The
// bridge's SecureChannel router calls the provider once per inbound
// PASE opcode (PBKDFParamRequest, Pake1, Pake3) and dispatches to the
// returned handler. Returning the same handler instance for the same
// key across the three opcode arrivals lets the underlying
// [PaseAdapter] track verifier state across Pake1 → Pake3; a message
// of another initiator on the same exchange id has another key and
// must not reach it.
//
// Returning nil drops the datagram with a debug log — the
// commissioner retries.
type PaseHandlerProvider func(key HandshakeKey) PaseHandler

// AttachPaseHandlerProvider wires a per-exchange PASE provider. When
// set, the provider answers every inbound PASE opcode. Pass nil to
// clear: every PASE opcode then reaches the noop handler, which refuses
// ([ErrPaseHandlerMissing]). Either ends a pairing in progress: its next
// message begins nothing, what it sent is not retransmitted, and a session
// its last message establishes while the call runs is closed.
func (b *Bridge) AttachPaseHandlerProvider(p PaseHandlerProvider) {
	// A fresh acceptor marks a commissioning-window boundary; give the new
	// window its own PASE brute-force budget and a free
	// single-active-PASE slot.
	b.resetPaseFailures()
	ended, held, tr := b.sc.attachPase(p)
	tr.end(errPASEEnded)
	if held {
		b.abandonHandshakeReplies(ended)
	}
}

// resolvePaseHandler picks the PaseHandler for an inbound handshake: the
// provider's for key; without a provider, or when it returns nil, the noop
// handler, which refuses ([ErrPaseHandlerMissing]).
func (b *Bridge) resolvePaseHandler(key HandshakeKey) PaseHandler {
	provider := b.sc.paseHandlerProvider()
	if provider != nil {
		if h := provider(key); h != nil {
			return h
		}
	}
	return noopPaseHandler{}
}

// CaseHandlerProvider gives each CASE handshake — one initiator's
// exchange ([HandshakeKey]) — its own [CaseHandler] and tells the bridge
// when it lets one go. [PerExchangeCaseProvider] is the module's.
type CaseHandlerProvider interface {
	// Resolve returns the handler of key's handshake. The bridge's
	// SecureChannel router calls it once per inbound CASE opcode (Sigma1,
	// Sigma3) and dispatches to the returned handler. Returning a fresh
	// handler per key is required because Apple Home opens parallel CASE
	// sessions from different IPs (iPhone over IPv6, HomePod over IPv4) —
	// a singleton CaseAdapter gets stuck in `Finished` after the first
	// successful Sigma3 and rejects every subsequent Sigma1 with
	// `ProcessSigma1 already called` — and a message of another initiator
	// on the same exchange id has another key and must not reach it.
	//
	// Returning nil drops the datagram with a debug log — the
	// commissioner retries.
	Resolve(key HandshakeKey) CaseHandler
	// OnEvict registers fn, called once for every handler the provider
	// lets go by itself (reaped, bounded out, forgotten, reset), and
	// returns the function that removes it.
	// [Bridge.AttachCaseHandlerProvider] registers
	// [Bridge.ForgetSigma1Replied] here, so the handshake's state in the
	// bridge goes with its handler.
	OnEvict(fn func(key HandshakeKey)) (stop func())
}

// AttachCaseHandlerProvider wires a per-exchange CASE provider, a port
// [Bridge.Start] requires ([ErrCaseHandlerProviderMissing]), and
// registers [Bridge.ForgetSigma1Replied] as its eviction observer
// ([CaseHandlerProvider.OnEvict]). When set, the provider answers every
// inbound CASE opcode. Before Start nil detaches it, and a detach or a
// replacing attach removes the bridge's observer from the provider it was
// registered with; [Bridge.Stop] does too. From Start on the provider is
// fixed: the call returns [ErrRequiredPortFixed] and changes nothing.
func (b *Bridge) AttachCaseHandlerProvider(p CaseHandlerProvider) error {
	b.mu.Lock()
	if b.requiredPortFixedLocked() {
		b.mu.Unlock()
		return ErrRequiredPortFixed
	}
	if isNilPort(p) {
		p = nil
	}
	prevStop := b.caseEvictStop
	b.caseEvictStop = nil
	b.caseProviderGen++
	gen := b.caseProviderGen
	b.caseProvider = p
	b.mu.Unlock()
	if prevStop != nil {
		prevStop()
	}
	if p == nil {
		return nil
	}
	stop := p.OnEvict(b.ForgetSigma1Replied)
	b.mu.Lock()
	current := b.caseProviderGen == gen
	if current {
		b.caseEvictStop = stop
	}
	b.mu.Unlock()
	if !current {
		stop()
	}
	return nil
}

// releaseCaseEvictObserver removes the bridge's eviction observer from the
// attached CASE provider; the provider stays attached. [Bridge.Stop] calls
// it.
func (b *Bridge) releaseCaseEvictObserver() {
	b.mu.Lock()
	stop := b.caseEvictStop
	b.caseEvictStop = nil
	b.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// resolveCaseHandler picks the CaseHandler for an inbound handshake: the
// provider's for key; without a provider, or when it returns nil, the noop
// handler, which refuses ([ErrCaseHandlerMissing]).
func (b *Bridge) resolveCaseHandler(key HandshakeKey) CaseHandler {
	b.mu.RLock()
	provider := b.caseProvider
	b.mu.RUnlock()
	if provider != nil {
		if h := provider.Resolve(key); h != nil {
			return h
		}
	}
	return noopCaseHandler{}
}

// errSigma1OverCompleted stands in for the outcome of a Sigma1 on the key of
// a handshake the router holds — in progress or completed — that began
// nothing ([Bridge.handleSigma1]): the handler's failure — an error or a
// failure report — is not sent. It is a state refusal
// ([sigma.ErrSessionState]): the handshake the record holds goes on, its
// hold on a connection included ([Bridge.settleHandshake]).
var errSigma1OverCompleted = fmt.Errorf("bridge: a Sigma1 on the key of a handshake in progress or completed began nothing: %w", sigma.ErrSessionState)

// resolveCaseContinuation is [Bridge.resolveCaseHandler] for a Sigma3: a
// handshake no Sigma1 began ([Bridge.markSigma1Replied])
// has no handler — begun is false — whatever the wiring: the provider is
// not asked, as it would build an adapter for a handshake that cannot
// start (review II, R2-P4-nw-01). matter.js routes only
// a Sigma1 that opens an exchange to its CASE server
// (packages/protocol/src/securechannel/SecureChannelProtocol.ts:132-133
// at effbe2151).
func (b *Bridge) resolveCaseContinuation(key HandshakeKey) (h CaseHandler, begun bool) {
	begun = b.sc.sigma1Held(key)
	if !begun {
		return nil, false
	}
	return b.resolveCaseHandler(key), true
}

// resolvePaseContinuation is [Bridge.resolvePaseHandler] for a Pake1 or
// Pake3: a handshake that does not hold the single-active-PASE claim — no
// PBKDFParamRequest began it — has no handler — begun is false — whatever the
// wiring: the provider is not asked (review II, N5-rw2-1). matter.js routes
// only a PbkdfParamRequest that opens an exchange to its PASE server
// (SecureChannelProtocol.ts:122-130 at effbe2151).
func (b *Bridge) resolvePaseContinuation(key HandshakeKey) (h PaseHandler, begun bool) {
	begun = b.sc.paseClaimLive(key, b.clk().Now())
	if !begun {
		return nil, false
	}
	return b.resolvePaseHandler(key), true
}

// dropHandshakeNotBegun ends the handling of a Pake1, Pake3, Sigma3 or
// Sigma2_Resume whose handshake no PBKDFParamRequest or Sigma1 began: the
// message is acknowledged — the MRP layer owes the acknowledgement already
// — and no more: no StatusReport, no counted PASE failure, nothing of
// another handshake touched (review II, R2-P4-cert-02, owner decision 70).
// A Sigma3 of a completed handshake ends here too ([Bridge.dispatchSigma3];
// review II, phase 7, decision 284), and so does a Sigma1 on a completed
// handshake's key that begins nothing ([Bridge.handleSigma1]).
// Mirrors matter.js
// packages/protocol/src/securechannel/SecureChannelProtocol.ts:138-139 and
// :36-51 at effbe2151 (any other opening message goes to the base handler,
// which throws StatusResponseError) with
// packages/protocol/src/protocol/ExchangeManager.ts:485-489 and :547-558
// (the error is logged; no report): the exchange took the message before
// the handler ran (:485), so the standalone acknowledgement follows from
// its ack timer (MessageExchange.ts:566-573, :274-283); connectedhomeip
// registers unsolicited handlers for PBKDFParamRequest and Sigma1 only
// (src/app/server/CommissioningWindowManager.cpp:323-324,
// src/protocols/secure_channel/CASEServer.cpp:54-55 at 043d5633) and for a
// message no handler takes sends the standalone acknowledgement only
// (src/messaging/ExchangeMgr.cpp:437).
func (b *Bridge) dropHandshakeNotBegun(src net.Addr, proto message.ProtocolHeader) error {
	b.logger.Debug("matter.rx.sc.handshake_not_begun",
		slog.String("src", srcString(src)),
		slog.Int("opcode", int(proto.Opcode)),
		slog.Int("exchange_id", int(proto.ExchangeID)))
	return nil
}

// dispatchSecureChannel is the inbound router for ProtocolID==0x0000
// datagrams, an opcode fan-out:
//
//   - 0x10 StandaloneAck         → absorbed (no reply); the outbound
//     reliability tracker took its acknowledgement in receive.go
//   - 0x20 PBKDFParamRequest     → PaseHandler.ProcessPBKDFParamRequest → 0x21 PBKDFParamResponse
//   - 0x22 Pake1                 → PaseHandler.ProcessPake1 → 0x23 Pake2
//   - 0x24 Pake3                 → PaseHandler.ProcessPake3 (no reply or status ack)
//   - 0x30 Sigma1                → CaseHandler.ProcessSigma1 → 0x31 Sigma2
//   - 0x32 Sigma3                → CaseHandler.ProcessSigma3 (no reply or status ack)
//   - 0x33 Sigma2Resume          → acknowledged, no handler, no reply
//   - 0x40 StatusReport          → CloseSession closes the session;
//     anything else logs (no reply)
//   - everything else (incl. 0x21/0x23/0x25/0x31 = bridge-initiated
//     responses we should never receive on the listener) → drop with
//     debug log.
//
// The router is logged at debug for happy paths and warn for handler
// errors so operators can tail the bridge during commissioner
// pairing without grepping noise.
func (b *Bridge) dispatchSecureChannel(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte) error {
	// Remember the authenticated peer address per secure session
	// (Secure-Channel datagrams reach this router only after the
	// decrypt in receive.go succeeds). [Bridge.dispatch] records the
	// same for every decrypted datagram, IM included; this store keeps
	// the router self-contained for callers that enter it directly.
	// matter.js keeps the association on the session itself via its
	// MessageChannel (packages/protocol/src/session/Session.ts,
	// `get channel()`).
	if requestHdr.SessionID != 0 && !isNilRoute(src) {
		b.bindSessionRoute(requestHdr.SessionID, src)
	}

	// The peer answering, as responder, a CASE handshake this node opened
	// to re-establish former subscriptions (case_initiator.go).
	if b.deliverInitiatedSecureChannel(requestHdr, proto, payload) {
		return nil
	}

	op := mrp.SCOpcode(proto.Opcode)
	if requestHdr.SessionID == 0 && endsAwaitedResume(op) {
		// A message other than the awaited StatusReport on the exchange of
		// a resumption fails it: matter.js's read of the initiator's
		// Success throws on another message type and force-closes the
		// session (SecureChannelMessenger.ts:94-98,
		// packages/protocol/src/session/case/CaseServer.ts:213-219 at
		// effbe2151).
		b.endAwaitedResume(handshakeKeyOf(requestHdr, proto.ExchangeID))
	}

	switch op {
	case mrp.StandaloneAckOpcode:
		// Pure StandaloneAck has no payload after the protocol header.
		// receive.go stopped the retransmission it acknowledges;
		// nothing more to do.
		b.logger.Debug("matter.rx.sc.ack",
			slog.String("src", srcString(src)),
			slog.Int("ack_counter", int(proto.AckCounter)))
		return nil

	case mrp.SCOpcodePBKDFParamRequest, mrp.SCOpcodePake1, mrp.SCOpcodePake3:
		if b.paseLockedOut() {
			if op == mrp.SCOpcodePBKDFParamRequest {
				b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "locked-out", Peer: srcString(src), Transport: transportOf(src)})
			}
			// Cap of failed commissioning attempts reached: stop
			// processing PASE entirely until the lockout cooldown expires
			// or a new commissioning window installs a fresh acceptor.
			// matter.js closes the window at
			// MAX_FAILED_COMMISSIONING_ATTEMPTS and removes its PASE
			// commissioner with it
			// (packages/protocol/src/protocol/DeviceCommissioner.ts:191-198,
			// :318-334 at effbe2151); ours can outlive every window, so the
			// refusal has to live on the receive path — and has to expire,
			// or the refusal itself becomes the denial of service
			// (BD-Matter-PASE-TimedLockout).
			b.warnPerDatagram(b.handlerContext(), "matter.rx.sc.pase_locked_out",
				slog.String("src", srcString(src)),
				slog.Int("opcode", int(proto.Opcode)),
				slog.String("hint", "too many failed pairing attempts; PASE re-enables after the lockout period, or immediately when a new pairing window is opened"))
			return nil
		}
		return b.dispatchPase(src, requestHdr, proto, payload)

	case mrp.SCOpcodeSigma1:
		// Apple iOS multicasts the same Sigma1 onto IPv4 + IPv6-LL +
		// IPv6-Global, so we observe 5 identical inbound Sigma1
		// datagrams on the same exchange in <1 ms. Bug A's responder-
		// mutex + equality cache makes every parallel ProcessSigma1
		// return byte-identical Sigma2 bytes, but `handleCase` still
		// calls `sendReply` 5 times — Apple processes the first, sends
		// Sigma3, and rejects our late copies with `CASESession.cpp:
		// 2507: CHIP Error 0x0000002A: Invalid message type` (state 3
		// no longer accepts Sigma2). Dedupe at the router by hashing
		// the Sigma1 payload and short-circuiting replays on the same
		// (exchangeID, sigma1Hash) tuple. The dedupe is this module's
		// own: matter.js's CASE server has no such step (its entry
		// points are onNewExchange and #handleSigma1,
		// packages/protocol/src/session/case/CaseServer.ts:62-65, :104-143 at
		// effbe2151); a retransmission meets its exchange
		// layer, where a duplicate is acknowledged
		// (packages/protocol/src/protocol/MessageExchange.ts:514-524;
		// the retransmission sent in the acknowledgement's place is
		// for BDX alone, :593-596), and a message whose id the pending
		// reply acknowledges gets that reply again (:525-533).
		key := handshakeKeyOf(requestHdr, proto.ExchangeID)
		h := sha256.Sum256(payload)
		replay, overRecord := b.markSigma1Replied(key, h)
		if replay {
			b.logger.Debug("matter.rx.sc.sigma1.replay_dropped",
				slog.String("src", srcString(src)),
				slog.Int("exchange_id", int(proto.ExchangeID)))
			return nil
		}
		// A Sigma1 that is not a copy of the one that began a resumption
		// fails that resumption's wait for the initiator's Success, before
		// it is judged: matter.js's read of the Success meets it as another
		// message type and force-closes the session
		// (SecureChannelMessenger.ts:94-98,
		// packages/protocol/src/session/case/CaseServer.ts:213-219 at
		// effbe2151); a copy is a duplicate there and never read
		// (ExchangeManager.ts:353-359, MessageExchange.ts:514-524).
		b.endAwaitedResume(key)
		b.pairSignal(pairsignal.Event{Kind: pairsignal.Sigma1Received, Peer: srcString(src), Transport: transportOf(src)})
		// The handshake holds a TCP connection it runs on open until it
		// ends (matter.js ExchangeManager.ts:634-648 counts the unsecured
		// session on the channel). Over the record of another handshake
		// the hold is taken once the Sigma1 began one ([Bridge.handleSigma1]).
		if !overRecord {
			b.holdHandshake(src, key, false)
		}
		return b.handleSigma1(src, requestHdr, proto, payload, key, h, overRecord)
	case mrp.SCOpcodeSigma3:
		return b.dispatchSigma3(src, requestHdr, proto, payload)
	case mrp.SCOpcodeSigma2Resume:
		return b.dispatchSigma2Resume(src, requestHdr, proto, payload)

	case mrp.SCOpcodeStatusReport:
		if requestHdr.SessionID == 0 {
			// The peer ended a handshake on this exchange with a failure:
			// it no longer holds a connection open.
			if r, ok := mrp.DecodeStatusReport(payload); ok && r.General != mrp.GeneralStatusSuccess {
				b.releaseHandshake(src, handshakeKeyOf(requestHdr, proto.ExchangeID))
			}
			// The initiator's answer to a Sigma2_Resume ends the wait of
			// the session the resumption installed.
			b.settleAwaitedResume(handshakeKeyOf(requestHdr, proto.ExchangeID), payload)
		}
		if b.abortPaseOnStatusReport(src, requestHdr, proto, payload) {
			return nil
		}
		return b.handleSecureChannelStatusReport(src, requestHdr, payload)

	default:
		b.logger.Debug("matter.rx.sc.unhandled",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Int("payload_bytes", len(payload)))
		return nil
	}
}

// dispatchSigma3 routes a Sigma3: to nothing but the acknowledgement when
// its handshake completed or no Sigma1 began it
// ([Bridge.dropHandshakeNotBegun]), else to the handler of its handshake.
//
// A Sigma3 of a completed handshake — the bytes and the route that
// completed it included — is acknowledged and not answered, and nothing
// about the established session changes: not its route, not the record of
// its establishment (review II, R2-P3-rr-dev-01, phase 7, decision 284).
// While the success report waits for its acknowledgement the initiator's
// retransmission of that Sigma3, which acknowledges the Sigma2 and not the
// report, is refused on receive, and the report's own retransmission
// serves the initiator whose report was lost (decision 277). In matter.js
// a Sigma3 again on the handshake's exchange is a duplicate, acknowledged
// and not handed to CASE again
// (packages/protocol/src/protocol/MessageExchange.ts:514-524 at effbe2151),
// an error of that exchange that is only logged (:535-547,
// ExchangeManager.ts:429-431 and :547-558), a new exchange of a closing
// session that is declined (ExchangeManager.ts:435-438), or an opening
// message SecureChannel does not take
// (packages/protocol/src/securechannel/SecureChannelProtocol.ts:138-139,
// :43-50; ExchangeManager.ts:485-488) — none hands it to CASE or builds a
// report for it; only while the report is still unacknowledged does a
// message that repeats the Sigma3's id without being flagged a duplicate
// get that pending report again (MessageExchange.ts:525-532), the span in
// which this node refuses it on receive and retransmits the report on its
// own timer (decision 277); connectedhomeip takes only Sigma1 unsolicited
// (src/protocols/secure_channel/CASEServer.cpp:54-55 at 043d5633) and
// acknowledges the rest (src/messaging/ExchangeMgr.cpp:437).
func (b *Bridge) dispatchSigma3(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte) error {
	// The initiator has moved past Sigma2: a Sigma2 still waiting for
	// its acknowledgement is done — its retransmissions are wasted
	// bandwidth at best and confuse Apple iOS's MRP layer at worst (it
	// drops a late Sigma2 with `Dropping message without piggyback ack
	// when we are waiting for an ack`, then aborts the handshake).
	// Once the handler established the session with the Sigma3 and
	// before its reply is sent
	// (processSigma3 below), so the reply to Sigma3 itself — the
	// StatusReport that ends the handshake — stays tracked and is
	// retransmitted until the initiator acknowledges it:
	// matter.js sends it as an ordinary reliable message and waits for
	// its acknowledgement (packages/protocol/src/session/case/CaseServer.ts:341,
	// packages/protocol/src/securechannel/SecureChannelMessenger.ts:222-249,
	// packages/protocol/src/protocol/MessageExchange.ts:706, :799-811
	// and :843-850 at effbe2151), connectedhomeip likewise
	// (src/protocols/secure_channel/PairingSession.h:157-190,
	// src/messaging/ExchangeMessageDispatch.cpp:54-75 at 043d5633).
	// Dropped after the handler, the report went out once: lost, it
	// left the initiator waiting out its timeout for a session this
	// node had already installed. A Sigma3 the handler did not take — one
	// that reached it after it established its session, a garbage one
	// racing the completing Sigma3 included — abandons nothing: the
	// success report it sent stays tracked (review II, N3-fixrrdev-1,
	// N4-rwsub-3). Nor does a Sigma3 that fails: an unacknowledged Sigma2
	// goes on being retransmitted (F-db021da0-7, owner decision 173).
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	if ok := b.handshakeCompleted(key); ok {
		return b.dropHandshakeNotBegun(src, proto)
	}
	ch, begun := b.resolveCaseContinuation(key)
	if !begun {
		return b.dropHandshakeNotBegun(src, proto)
	}
	str := b.caseTraceOf(key)
	str.event(contract.SpanEventSigma3)
	// The session's route is bound, and its establishment recorded,
	// for the one Sigma3 that established it ([sigma3Step]).
	step := &sigma3Step{handler: ch}
	processSigma3 := func(p []byte) (mrp.HandshakeReply, error) {
		reply, err := processSigma3With(ch, p, step)
		outcome := step.outcome
		// A Sigma3 that fails drops nothing: an unacknowledged Sigma2
		// goes on being retransmitted (owner decision 173).
		if outcome == sigma3Established {
			b.abandonHandshakeReplies(key)
		}
		if outcome == sigma3OfCompleted || outcome == sigma3OfEnded {
			// The handler had established a session before this Sigma3
			// reached it — another handshake's, which took over a
			// handler the provider shares between keys by resumption:
			// the route a completed handshake completed on is the
			// router's knowledge, not the handler's. The Sigma3 is
			// acknowledged and not answered, as one of a completed
			// handshake is (review II, R2-P4-nw-01, decision 284); its
			// record stays as it is ([Bridge.sigma3Handled]).
			return mrp.HandshakeReply{}, nil
		}
		return reply, err
	}
	str.beginStep()
	err := b.handleCase(src, requestHdr, proto, payload, "sigma3", processSigma3, step)
	if step.outcome == sigma3Failed {
		str.endStep(errOr(err, errHandshakeRefused))
	} else {
		str.endStep(nil)
	}
	// A handler's error fails the handshake as a failure report does — its
	// outcome is sigma3Failed — and ends the record with it (review II,
	// R2-P4-fr-sec-02); a Sigma3 that established the session is recorded
	// as completed even when its report could not be sent. The handshake's
	// span ends with it: established, or failed with the handler's error.
	tr := b.sigma3Handled(key, step.outcome)
	// A success report that is not waiting for its acknowledgement — sent
	// over TCP, or not sent at all — ends the completed handshake here
	// ([Bridge.endSigma1RecordIfOver]).
	b.endSigma1RecordIfOver(key)
	if step.outcome != sigma3Established {
		tr.end(errOr(err, errHandshakeRefused))
	} else {
		sid, _ := step.establishedSession()
		b.endCaseTraceEstablished(tr, sid)
	}
	if err != nil {
		return err
	}
	if step.outcome != sigma3Established {
		return nil
	}
	// A completed Sigma3 is the moment a secure session exists. An
	// operator reading the trace after a controller went quiet needs
	// the open as much as the close: "it never came back after 14:02"
	// is only readable when both ends of the session are recorded.
	b.diagRing().Record(tr.context(b.runValues()), diagevent.Event{
		Kind:     diagevent.KindSession,
		Severity: diagevent.SeverityInfo,
		Message:  "A controller completed a secure-session handshake with the bridge.",
		Detail:   b.establishedEventDetail(step, map[string]string{diagevent.DetailPeer: srcString(src)}),
	})
	return nil
}

// dispatchSigma2Resume ends the handling of a Sigma2_Resume this node
// receives as the responder: it is acknowledged and no more
// ([Bridge.dropHandshakeNotBegun]) — whether no Sigma1 began its handshake,
// the handshake is in progress or it completed. The responder sends
// Sigma2_Resume and never receives one (the bridge's own handshakes as
// initiator take theirs before this router, case_initiator.go), so it is no
// step of any handshake here: no handler is asked, no failure report is
// sent, and no reply that waits for its acknowledgement — a Sigma2 or the
// success report — is taken from the retransmission (review II,
// R2-P4-rr-sec-03, R2-P4-fr-sec-03). In matter.js a message on the
// handshake's live exchange that does not acknowledge the pending reply
// fails before the retransmission timer is touched
// (packages/protocol/src/protocol/MessageExchange.ts:534-547 at effbe2151),
// and a Sigma2_Resume opening an exchange is not taken
// (packages/protocol/src/securechannel/SecureChannelProtocol.ts:132-139).
func (b *Bridge) dispatchSigma2Resume(src net.Addr, _ *message.Header, proto message.ProtocolHeader, _ []byte) error {
	return b.dropHandshakeNotBegun(src, proto)
}

// dispatchPase routes one inbound PASE opcode to the handler resolved
// for its exchange. Split out of the Secure-Channel opcode switch so the
// single-active-PASE claim, the handler resolution and the post-Pake3
// release stay together while the switch keeps one entry per family.
func (b *Bridge) dispatchPase(
	src net.Addr,
	requestHdr *message.Header,
	proto message.ProtocolHeader,
	payload []byte,
) error {
	op := mrp.SCOpcode(proto.Opcode)
	if b.paseWindowAndSessionGates(src, requestHdr, proto) {
		return nil
	}
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	if op != mrp.SCOpcodePBKDFParamRequest && b.paseHandshakeOfAnother(key) {
		// A pairing is in progress and this Pake1 / Pake3 is not of it:
		// ignored before a handler is resolved and before anything is
		// counted, as matter.js ignores every new exchange while a pairing
		// is in progress (PaseServer.ts:86-92 at effbe2151) and counts only
		// the failures of the pairing it accepted (:102-103, :118-120
		// `pairingFailed`, counted by DeviceCommissioner.ts:251). The MRP
		// layer has already acknowledged the datagram.
		b.logger.Debug("matter.rx.sc.pase_other_handshake",
			slog.String("src", srcString(src)),
			slog.Int("opcode", int(proto.Opcode)),
			slog.Int("exchange_id", int(proto.ExchangeID)))
		return nil
	}
	switch op {
	case mrp.SCOpcodePBKDFParamRequest:
		// After the window, session and other-handshake gates and before
		// the claim: a request that would otherwise reach the fail-closed
		// noop because the window's open is visible before its hooks
		// attached the PASE acceptor waits for them (#721, #720). After a
		// wait the window and the PASE sessions are read again: the
		// window may have closed meanwhile, or a pairing completed on the
		// acceptor attached meanwhile.
		if b.awaitPaseAcceptorOfOpening() {
			if b.paseWindowAndSessionGates(src, requestHdr, proto) {
				return nil
			}
		}
		claim := b.claimPase(key)
		if claim == paseClaimRepeated {
			// The handshake asks again on its live claim: an error of
			// the pairing the claim accepted, which ends it and counts
			// — not answered, acknowledged by the MRP layer
			// ([Bridge.endRepeatedPairing]).
			b.endRepeatedPairing(src, requestHdr, proto)
			return nil
		}
		if claim == paseClaimBusy {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "busy", Peer: srcString(src), Transport: transportOf(src)})
			// Single-active-PASE (Matter §5.5): a second
			// commissioner's PBKDFParamRequest while a handshake is in
			// progress is IGNORED — matter.js PaseServer.ts:86-92 at effbe2151
			// (onNewExchange) logs it and ignores the exchange. The MRP layer
			// has already acked the datagram; the rejected commissioner times
			// out and retries after the active handshake finished or expired.
			b.logger.Info("matter.rx.sc.pase_busy",
				slog.String("src", srcString(src)),
				slog.Int("exchange_id", int(proto.ExchangeID)))
			if !b.firstBusyOfClaim() {
				// One ring event per claim: every unauthenticated
				// datagram would otherwise push one older event out of
				// the ring, the handshake, session and lockout history
				// the host and RetrieveLogs read (R3-bound-3451).
				return nil
			}
			b.diagRing().Record(b.runValues(), diagevent.Event{
				Kind:     diagevent.KindPairing,
				Severity: diagevent.SeverityWarning,
				Message: "A commissioner tried to pair while another pairing was already " +
					"in progress; its attempt was dropped and it will retry.",
				Detail: map[string]string{diagevent.DetailPeer: srcString(src)},
			})
			return nil
		}
		b.holdHandshake(src, key, true)
		h := b.resolvePaseHandler(key)
		return b.handlePase(src, requestHdr, proto, payload, "pbkdf_param_req",
			b.inPaseStep(key, h, h.ProcessPBKDFParamRequest), h)
	case mrp.SCOpcodePake1:
		h, begun := b.resolvePaseContinuation(key)
		if !begun {
			return b.dropHandshakeNotBegun(src, proto)
		}
		b.paseTraceOf(key).event(contract.SpanEventPake1)
		return b.handlePase(src, requestHdr, proto, payload, "pake1",
			b.inPaseStep(key, h, h.ProcessPake1), h)
	case mrp.SCOpcodePake3:
		h, begun := b.resolvePaseContinuation(key)
		if !begun {
			return b.dropHandshakeNotBegun(src, proto)
		}
		b.paseTraceOf(key).event(contract.SpanEventPake3)
		// A Pake3 the handler takes moves the commissioner past Pake2:
		// whatever of the handshake still waits for an acknowledgement is
		// done. After the handler and before its reply is sent, so the
		// reply to Pake3 itself stays tracked, and handlePase has read
		// whether the Pake2 was unacknowledged before (F-db021da0-7). A
		// Pake3 that fails drops nothing: an unacknowledged Pake2 goes on
		// being retransmitted (owner decision 173).
		processPake3 := func(p []byte) (mrp.HandshakeReply, error) {
			reply, err := h.ProcessPake3(p)
			if err == nil && !failureReport(reply) {
				b.abandonHandshakeReplies(key)
			}
			return reply, err
		}
		err := b.handlePase(src, requestHdr, proto, payload, "pake3",
			b.inPaseStep(key, h, processPake3), h)
		// Pake3 terminates the handshake either way (success installs
		// the session, failure aborts the attempt) — release the
		// single-active-PASE claim so the next commissioner can start.
		// matter.js clears #pairingMessenger in the finally block of
		// onNewExchange (PaseServer.ts:109-116 at effbe2151).
		b.releasePaseInFlight(key)
		return err
	default:
		return nil
	}
}

// maxUnsecuredWindows caps the number of per-SourceNodeID duplicate-detection
// windows held for unsecured traffic at one time. SourceNodeID is
// attacker-controlled and unauthenticated at this stage. A window lives only
// as long as the handshake it serves ([unsecuredWindowTable]), so the windows
// held are those of the handful of live handshakes; only sources whose
// messages name the exchange of a live handshake can reach the cap. Past it a
// new source is treated as fresh — the PASE handshake handler's own
// state-replay guard still rejects a genuine replay.
const maxUnsecuredWindows = 256

// abandonHandshakeReplies drops the replies of the handshake key names
// that still wait for their acknowledgement on the unsecured session: the
// handshake ended, or moved past them
// ([outboundReliableTracker.AbandonUnsecuredExchange]). A handshake that
// fails on a message does not call it: what it sent goes on being
// retransmitted until it is acknowledged or its retransmissions are spent
// ([Bridge.sendHandshakeFailureReport], owner decision 173). The replies
// of another initiator's handshake on the same exchange id stay.
//
// A reply that installed a secure session the peer has not acknowledged
// yet — a Sigma2_Resume — ends with its handshake, so the session is
// closed ([Bridge.closeUnacknowledgedResume]).
func (b *Bridge) abandonHandshakeReplies(key HandshakeKey) {
	ended, byEntry := b.endAwaitedResume(key)
	for _, id := range b.dropHandshakeReplies(key) {
		if byEntry && id == ended {
			continue
		}
		b.closeUnacknowledgedResume(id)
	}
}

// dropHandshakeReplies drops the replies of the handshake key names and
// returns the sessions they installed unacknowledged.
func (b *Bridge) dropHandshakeReplies(key HandshakeKey) []datatype.SessionID {
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if tracker == nil {
		return nil
	}
	cleared, installed := tracker.abandonUnsecuredExchange(key)
	if cleared > 0 {
		b.logger.Debug("matter.sc.handshake.abandon_replies",
			slog.Int("exchange_id", int(key.ExchangeID)),
			slog.Int("cleared", cleared))
	}
	return installed
}

// handshakeReplyUnacknowledged reports whether a message of the handshake
// key names still waits for its acknowledgement on the unsecured session.
func (b *Bridge) handshakeReplyUnacknowledged(key HandshakeKey) bool {
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	return tracker != nil && tracker.holdsUnsecuredExchange(key)
}

// endHandshakeUnreported ends a failed handshake without its failure
// StatusReport, because a message the handshake sent still waits for its
// acknowledgement: nothing is sent, and that message is not dropped — it
// goes on being retransmitted until the peer acknowledges it or its
// retransmissions are spent ([Bridge.sendHandshakeFailureReport]); the
// failing message's own acknowledgement is left to the ACK pump. Review II,
// F-db021da0-7 and owner decision 173: before, the unacknowledged messages
// were dropped and the report sent as a reliable message.
//
// Since review II, phase 7 (decision 277) a failing message that does not
// acknowledge the waiting reply is refused on receive over UDP and never
// reaches the handshake, and one that acknowledges it clears it first; the
// guard ([Bridge.handshakeReplyUnacknowledged]) is reached over UDP only in
// a residue — two waiting messages on one handshake, or two dispatches of
// it that overlap — and never over TCP, where nothing is tracked
// (bridge/reply.go:262-263). It is kept as the stated second line (owner
// decision 282): matter.js keeps the same guard although its receive rules
// shield it the same way (packages/protocol/src/session/case/CaseServer.ts:84-88,
// packages/protocol/src/session/pase/PaseServer.ts:215-218 at effbe2151),
// where it is reached by a give-up: the send threw and #sentMessageToAck is
// still set.
func (b *Bridge) endHandshakeUnreported(key HandshakeKey, stage string) {
	b.logger.Debug("matter.sc.handshake.failure_report_skipped",
		slog.String("stage", stage),
		slog.Int("exchange_id", int(key.ExchangeID)),
		slog.String("reason", "reply_unacknowledged"))
}

// failureReport reports whether a handshake reply is a failure
// StatusReport.
func failureReport(reply mrp.HandshakeReply) bool {
	if reply.Opcode != mrp.SCOpcodeStatusReport {
		return false
	}
	r, ok := mrp.DecodeStatusReport(reply.Payload)
	return ok && r.General != mrp.GeneralStatusSuccess
}

// handlePase + handleCase share the handler-invocation + reply-send
// pattern. Pulled into helpers so the opcode switch stays a flat
// table and the reply-path bookkeeping (errors, log scoping) lives
// in one place per family.
func (b *Bridge) handlePase(
	src net.Addr,
	requestHdr *message.Header,
	proto message.ProtocolHeader,
	payload []byte,
	stage string,
	process func([]byte) (mrp.HandshakeReply, error),
	handler any,
) error {
	// Entry marker BEFORE the handler runs: a stage log with no
	// follow-up (no reply, no pase_err) pins a stall inside the
	// handler itself rather than in the dispatch or send path.
	b.logger.Debug("matter.rx.sc.pase",
		slog.String("stage", stage),
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(proto.ExchangeID)))
	rxAt := b.clk().Now()
	b.pairSignal(pairsignal.Event{At: rxAt, Kind: pairsignal.PASEReceived, Stage: stage, Peer: srcString(src), Transport: transportOf(src)})
	// Read before the handler runs: a step may drop what came before it.
	replyUnacked := b.handshakeReplyUnacknowledged(handshakeKeyOf(requestHdr, proto.ExchangeID))
	reply, err := process(payload)
	if errors.Is(err, errPairingAborted) {
		b.pairingAborted(src, handshakeKeyOf(requestHdr, proto.ExchangeID), stage)
		return nil
	}
	if stage == "pake3" && err == nil {
		// The session is established: free the single-active-PASE slot
		// before the reply goes out. A commissioner that reads the reply
		// may close the session and open the next PASE at once (PASE, then
		// a fresh one to commission); released only after the send, the
		// slot was still held when that PBKDFParamRequest arrived on
		// another dispatch goroutine, which answered it pase_busy — dropped
		// after the MRP ack, so the commissioner waited out its whole
		// timeout. matter.js clears #pairingMessenger when the pairing
		// completes (PaseServer.ts:109-116 at effbe2151), before its event
		// loop handles the next exchange. The handshake's span ends with it:
		// established, unless the handler answered with a failure report.
		key := handshakeKeyOf(requestHdr, proto.ExchangeID)
		if failureReport(reply) {
			b.endPaseTrace(key, errHandshakeRefused)
		} else {
			b.endPaseTrace(key, nil)
		}
		b.releasePaseInFlight(key)
	}
	b.settleHandshake(src, handshakeKeyOf(requestHdr, proto.ExchangeID), handler, reply, err)
	if err != nil {
		// Missing-handler is a routine pre-PASE-wiring condition
		// (commissioner pings before the daemon's PASE port is up);
		// log at debug so the warn channel stays clean. Real handler
		// errors (decode failures, crypto rejection) come through at
		// warn.
		level := slog.LevelWarn
		isMissing := errors.Is(err, ErrPaseHandlerMissing)
		isStateReplay := errors.Is(err, spake2.ErrSessionState)
		if isMissing {
			level = slog.LevelDebug
		}
		b.logger.Log(b.handlerContext(), level, "matter.rx.sc.pase_err",
			slog.String("stage", stage),
			slog.String("src", srcString(src)),
			slog.Any("err", err))

		// Send a StatusReport on genuine PASE failures so the
		// commissioner learns the exchange is rejected rather than
		// waiting through full MRP retransmission timeouts. Skip for
		// the missing-handler condition (nothing wired yet) and for
		// state-machine replays (the original message was already
		// handled and replied to). Mirrors chip PASESession.cpp
		// error-path StatusReport emission.
		if !isMissing && !isStateReplay {
			// matter.js answers a PASE pairing failure — a wrong-passcode
			// key-confirmation mismatch included — with
			// SecureChannelStatusCode.InvalidParam, unless the peer reported
			// it or a message sent to it is still unacknowledged.
			// NoSharedTrustRoots is a CASE-only code (no fabric in common) and
			// never rides a PASE failure. Mirrors matter.js
			// packages/protocol/src/session/pase/PaseServer.ts:106-108,
			// :215-220 at effbe2151 (cancelPairing → sendError(InvalidParam)).
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEFailed, Stage: stage, Cause: paseFailureCause(stage), Peer: srcString(src), Transport: transportOf(src)})
			body := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
			if replyUnacked {
				b.endHandshakeUnreported(handshakeKeyOf(requestHdr, proto.ExchangeID), stage)
			} else if sendErr := b.sendHandshakeFailureReport(src, requestHdr, proto, body, handshakePeerTimingOf(handler, rxAt)); sendErr != nil {
				b.logger.Debug("matter.rx.sc.pase_err.status_report_send_failed",
					slog.String("stage", stage),
					slog.Any("err", sendErr))
			}
			// Brute-force protection: a genuine pairing failure (bad Pake1
			// decode, confirmation mismatch, …). Count it and lock PASE
			// once too many accumulate — under the handshake's span.
			b.recordFailedAttempt(b.paseTraceOf(handshakeKeyOf(requestHdr, proto.ExchangeID)).context(b.runValues()), attemptPASEPairing)
		}
		// The handshake is over: it died before Pake3, so the Pake3
		// branch's release never runs and the single-active-PASE slot
		// would stay held for the full pasePairingTimeout — an operator
		// retrying immediately after a failed attempt would be refused
		// with pase_busy for up to a minute. A state-machine replay is
		// the exception: the original handshake still owns the slot and
		// is still progressing. Mirrors matter.js PaseServer.ts:109-116 at
		// effbe2151, where the finally block clears #pairingMessenger on every
		// termination, not only on success.
		if !isStateReplay {
			key := handshakeKeyOf(requestHdr, proto.ExchangeID)
			b.endPaseTrace(key, err)
			b.releasePaseInFlight(key)
			// Its replies go on waiting for their acknowledgement (owner
			// decision 173); only a failure for want of a handler drops
			// them — nobody is left to answer.
			if isMissing {
				b.abandonHandshakeReplies(key)
			}
		}
		return err
	}
	if reply.Payload == nil {
		// Handler completed without producing a wire reply (Pake3
		// happy-path, for instance). Nothing more to do.
		return nil
	}
	if replyUnacked && failureReport(reply) {
		b.endHandshakeUnreported(handshakeKeyOf(requestHdr, proto.ExchangeID), stage)
		return nil
	}
	// Reliable: PASE continuation messages (PBKDFParamResponse, Pake2)
	// are part of the reliable Secure-Channel exchange. A dropped Pake2
	// aborts commissioning — the commissioner waits for a reply that the
	// bridge, absent MRP tracking, would never rebroadcast. matter.js sends
	// these replies reliably (MessageExchange.ts:706 at effbe2151);
	// the Sigma3/Pake3 piggyback ack (or a standalone ack) stops the
	// retransmit via the universal inbound Ack path (receive.go).
	if err := b.sendHandshakeReplyReliable(src, requestHdr, proto, reply.Opcode, reply.Payload, handshakePeerTimingOf(handler, rxAt), 0); err != nil {
		debugReplyError(b.logger, "send_"+stage, src, err)
		return err
	}
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEReplied, Stage: stage, Opcode: uint8(reply.Opcode), Peer: srcString(src), Transport: transportOf(src)})
	b.dischargeOwedReplyAck(requestHdr, proto)
	return nil
}

// paseFailureCause is the pairing report's name for a PASE message the
// responder refused: a PBKDFParamRequest it could not read (or that named
// another passcode id), a Pake3 whose key confirmation did not verify.
func paseFailureCause(stage string) string {
	switch stage {
	case "pbkdf_param_req":
		return "malformed"
	case "pake3":
		return "confirmation"
	}
	return "invalid"
}

func (b *Bridge) handleCase(
	src net.Addr,
	requestHdr *message.Header,
	proto message.ProtocolHeader,
	payload []byte,
	stage string,
	process func([]byte) (mrp.HandshakeReply, error),
	handler any,
) error {
	rxAt := b.clk().Now()
	// Read before the handler runs: a Sigma3 drops the Sigma2 before its
	// reply goes out (dispatchCase).
	replyUnacked := b.handshakeReplyUnacknowledged(handshakeKeyOf(requestHdr, proto.ExchangeID))
	reply, err := process(payload)
	b.settleHandshake(src, handshakeKeyOf(requestHdr, proto.ExchangeID), handler, reply, err)
	if err != nil {
		// Most "case_err"s on a healthy pair are MRP retransmissions of
		// an already-processed sigma message: the per-exchange responder
		// rejects them with `ErrSessionState` ("ProcessSigma1 already
		// called" / "ProcessSigma1 must run first"), which is by-design
		// — the original sigma was processed, this duplicate is just
		// redundant reliability traffic from the commissioner. Logging
		// those at WARN drowns out genuine failures (handler unwired,
		// payload decode error, signature verify mismatch). Keep WARN
		// for unexpected errors; downgrade the expected-state-rejects
		// and the missing-handler case to DEBUG.
		level := slog.LevelWarn
		isStateReject := errors.Is(err, sigma.ErrSessionState)
		switch {
		case errors.Is(err, ErrCaseHandlerMissing),
			errors.Is(err, errSigma1OverCompleted),
			isStateReject:
			level = slog.LevelDebug
		}
		b.logger.Log(b.handlerContext(), level, "matter.rx.sc.case_err",
			slog.String("stage", stage),
			slog.String("src", srcString(src)),
			slog.Any("err", err))

		// Send a StatusReport so the peer learns the exchange is rejected
		// rather than waiting through MRP retransmission timeouts. Skip
		// for state-machine replays (the original Sigma was processed and
		// replied to), for the missing-handler case (nothing is wired
		// yet) and for a Sigma1 that began nothing on the key of a
		// handshake in progress or completed ([Bridge.handleSigma1]).
		// Mirrors chip CASESession.cpp error-path StatusReport emission
		// on Sigma-reject paths.
		if !isStateReject && !errors.Is(err, ErrCaseHandlerMissing) && !errors.Is(err, errSigma1OverCompleted) {
			// Map the error to the Secure-Channel protocol code: a
			// Sigma1 addressing no fabric this node holds is
			// NoSharedTrustRoots, every other failure (decode error,
			// bad ephemeral key, signature verify) InvalidParameter —
			// matter.js CaseServer.ts:90-96 at effbe2151.
			b.pairSignal(pairsignal.Event{Kind: pairsignal.CASEFailed, Stage: stage, Code: uint16(caseFailureProtocolCode(err)), DebugText: err.Error(), Peer: srcString(src), Transport: transportOf(src)})
			body := secureChannelReport(mrp.GeneralStatusFailure, caseFailureProtocolCode(err))
			// The handshake is over. While the Sigma2 still waits for its
			// acknowledgement no report is sent and the Sigma2 goes on
			// being retransmitted (owner decision 173); otherwise the
			// report is sent reliably.
			if replyUnacked {
				b.endHandshakeUnreported(handshakeKeyOf(requestHdr, proto.ExchangeID), stage)
			} else if sendErr := b.sendHandshakeFailureReport(src, requestHdr, proto, body, handshakePeerTimingOf(handler, rxAt)); sendErr != nil {
				b.logger.Debug("matter.rx.sc.case_err.status_report_send_failed",
					slog.String("stage", stage),
					slog.Any("err", sendErr))
			}
		}
		return err
	}
	if reply.Payload == nil {
		return nil
	}
	if replyUnacked && failureReport(reply) {
		b.endHandshakeUnreported(handshakeKeyOf(requestHdr, proto.ExchangeID), stage)
		return nil
	}
	// Reliable: Sigma2 is a CASE continuation message on the reliable
	// Secure-Channel exchange. A dropped Sigma2 aborts CASE — the
	// commissioner waits for a reply the bridge would otherwise never
	// rebroadcast. matter.js sends it reliably (MessageExchange.ts:706 at
	// effbe2151); the Sigma3 piggyback ack stops
	// the retransmit via the universal inbound Ack path (receive.go).
	//
	// A resumed session waits for the initiator's Success from before its
	// Sigma2_Resume goes out, so a Success that overtakes this send's
	// return finds it ([Bridge.settleAwaitedResume]).
	//
	// The retransmit entry names the installed session (tracked) only for a
	// host that installs it established: its give-up, expiry or abandonment
	// closes that session by id ([Bridge.closeUnacknowledgedResume]). A
	// session a host installed establishing is closed by entry on every
	// path — the give-up and the abandonment end its wait
	// ([Bridge.endAwaitedResume]), a failed send below, silence its
	// deadline — never by an id another session may hold by then
	// (F-b25ed960-38). installed itself stays set: the send-failure close
	// reads it. matter.js closes the session object, never an id
	// (packages/protocol/src/session/case/CaseServer.ts:186-199, :201-220 at
	// effbe2151).
	if failureReport(reply) {
		if r, ok := mrp.DecodeStatusReport(reply.Payload); ok {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.CASEFailed, Stage: stage, General: uint16(r.General), Code: r.Protocol, Peer: srcString(src), Transport: transportOf(src)})
		}
	}
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	var installed, tracked datatype.SessionID
	resumer := caseAdapterOf(handler)
	if step, ok := handler.(*sigma1Step); ok && resumer != nil && reply.Opcode == mrp.SCOpcodeSigma2Resume {
		if installed = step.resumeInstalled; installed != 0 {
			if !resumer.completesEstablishment() {
				tracked = installed
			}
			if prev, ok := resumer.awaitResumeSuccess(key, installed); ok {
				// A wait the Sigma1 dispatch did not end — another
				// exchange's on a handler the provider shares between
				// keys — is not orphaned.
				b.failResume(resumer, prev)
			}
			b.armResumeDeadline(resumer, key, isConnRoute(src), true)
		}
	}
	establisher, establishing := sigma3EstablisherOf(handler)
	if err := b.sendHandshakeReplyReliable(src, requestHdr, proto, reply.Opcode, reply.Payload, handshakePeerTimingOf(handler, rxAt), tracked); err != nil {
		debugReplyError(b.logger, "send_"+stage, src, err)
		if installed != 0 {
			// matter.js closes the session when the Sigma2_Resume cannot
			// be sent (CaseServer.ts:216-219 at effbe2151).
			if id, ok := resumer.takeAwaitedResume(key); ok && !b.failResume(resumer, id) {
				b.closeUnacknowledgedResume(id)
			}
		}
		if establisher != nil {
			// The Success did not go out: the session, still
			// establishing, is closed and the handshake fails (matter.js
			// CaseServer.ts:342-346 at effbe2151).
			establisher.completeEstablishment(establishing, false)
		}
		return err
	}
	if establisher != nil {
		// The Success went out for the first time: the session is
		// established, before its acknowledgement is awaited — the
		// initiator may use it from now on (matter.js CaseServer.ts:339-341
		// at effbe2151, the send's onTransmitted hook). A session closed
		// meanwhile stays closed (:354, :377-386).
		if !establisher.completeEstablishment(establishing, true) {
			b.logger.Debug("matter.rx.sc.case_closed_before_established",
				slog.String("src", srcString(src)),
				slog.Int("session_id", int(establishing)))
		}
	}
	b.dischargeOwedReplyAck(requestHdr, proto)
	return nil
}

// sendHandshakeFailureReport ends the handshake on the request's exchange
// with the failure StatusReport body, as a reliable message retransmitted
// until the peer acknowledges it. While a message the handshake sent still
// waits for its acknowledgement no report is sent: the handshake ends
// unreported ([Bridge.endHandshakeUnreported]; review II, F-db021da0-7),
// and that message is not dropped but goes on being retransmitted until it
// is acknowledged or its retransmissions are spent (owner decision 173) —
// in both references the message that fails here does not reach the
// handshake, which goes on and keeps its reply in retransmission (matter.js
// packages/protocol/src/protocol/MessageExchange.ts:534-538 at effbe2151;
// connectedhomeip src/messaging/ExchangeContext.cpp:585-595 at 043d5633),
// and since review II, phase 7 (decision 277) it does not here either: it
// is refused on receive, so over UDP the guard is reached only in a residue
// and over TCP never, nothing being tracked there (bridge/reply.go,
// routeUsesMRP); it stays as matter.js's own guard stays (CaseServer.ts:84-88,
// PaseServer.ts:215-218; owner decision 282, [Bridge.endHandshakeUnreported]),
// and matter.js goes on retransmitting a message whose send still waits for
// its acknowledgement when its exchange is closed without a cause
// (MessageExchange.ts:1187-1215, :959-965), and connectedhomeip leaves it in the retransmit table
// unless the exchange is aborted (src/messaging/ExchangeContext.cpp:219-252,
// :261-270, src/messaging/ExchangeHolder.h:122-139 at 043d5633). The ACK
// pump's ticks are what retransmit, so it ends with [Bridge.Stop] too. A
// caller reads the state before its handler runs and calls
// endHandshakeUnreported itself ([Bridge.handlePase],
// [Bridge.handleCase]). Both references send the
// report that way: matter.js `sendError` is `exchange.send` without
// `suppressAck`, which sets the R flag, starts the retransmission timer and
// waits for the acknowledgement
// (packages/protocol/src/securechannel/SecureChannelMessenger.ts:170-172
// and :222-249, packages/protocol/src/protocol/MessageExchange.ts:706,
// :799-811 and :843-850 at effbe2151; an exchange that is then closed keeps
// retransmitting, :1187-1212); connectedhomeip's `SendStatusReport` is a
// plain `SendMessage`, reliable on a session that uses MRP
// (src/protocols/secure_channel/PairingSession.h:157-190,
// src/messaging/ExchangeContext.cpp:111-114 at 043d5633), and releasing
// the pairing session afterwards aborts the exchange only while it still
// waits on a response (src/protocols/secure_channel/PairingSession.cpp:285-290,
// src/messaging/ExchangeHolder.h:122-139). Before review II the report was
// sent without the R flag, once (R2-P0-rv-A04).
func (b *Bridge) sendHandshakeFailureReport(
	src net.Addr,
	requestHdr *message.Header,
	proto message.ProtocolHeader,
	body []byte,
	peer *handshakePeerTiming,
) error {
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	if b.handshakeReplyUnacknowledged(key) {
		b.endHandshakeUnreported(key, "failure_report")
		return nil
	}
	if err := b.sendHandshakeReplyReliable(src, requestHdr, proto, mrp.SCOpcodeStatusReport, body, peer, 0); err != nil {
		return err
	}
	// The report carried the acknowledgement of the request.
	b.dischargeOwedReplyAck(requestHdr, proto)
	return nil
}

// PeerSessionParamsSource is the optional capability of a PASE or CASE
// handler that kept the initiator's SessionParameters from its
// PBKDFParamRequest / Sigma1 ([PaseAdapter.PeerSessionParams],
// [CaseAdapter.PeerSessionParams]).
type PeerSessionParamsSource interface {
	PeerSessionParams() *sessionparams.Parameters
}

// handshakePeerTimingOf is the initiator's MRP timing for the reply to the
// request received at rxAt: the intervals the handler kept from the
// request (the spec defaults when it kept none or lacks the capability),
// the peer counted active from rxAt. matter.js creates the responder's
// unsecured session with the peer active (UnsecuredSession.ts:36,
// `setActiveTimestamp: !isInitiator`) and adopts the initiator's parameters
// before it replies (PaseServer.ts:160-163,
// CaseServer.ts:#adoptPeerTimingParameters, :145-155 at effbe2151, only
// once the Sigma1 was accepted), so its PBKDFParamResponse, Pake2 and
// Sigma2 retransmit at the peer's active interval (MRP.ts:181). A refused
// Sigma1 states no timing here ([CaseAdapter.processSigma1]), so its
// StatusReport keeps the defaults.
//
// The initiator has not authenticated yet, so its intervals are clamped to
// [sessionparams.MaxUnauthenticatedInterval] here, where the bridge adopts
// them for the handshake's own replies (review II, owner decision 45; the
// controller side clamps at the same point, client/exchange). The secure
// session the handshake establishes keeps them as stated.
func handshakePeerTimingOf(handler any, rxAt time.Time) *handshakePeerTiming {
	var params *sessionparams.Parameters
	if s, ok := handler.(PeerSessionParamsSource); ok {
		if stated := s.PeerSessionParams(); stated != nil {
			clamped := sessionparams.ClampUnauthenticated(*stated)
			params = &clamped
		}
	}
	return newHandshakePeerTiming(params, rxAt)
}

// handleSigma1 runs a Sigma1 the router recorded through the handler of
// its handshake; a Sigma1 that left no handshake state leaves no record
// either (review II, R2-P3-dr-dev-03). On the key of a handshake the router
// holds — in progress or completed (overRecord, [Bridge.markSigma1Replied])
// — its record stays unless the Sigma1 began a handshake (review II,
// R2-P4-rr-sec-04, R2-P4-fr-sec-03), and a Sigma1 that began nothing there
// is acknowledged and not answered ([Bridge.dropHandshakeNotBegun]): the
// handler's failure report is not sent, and the reply waiting for the
// initiator's acknowledgement — the Sigma2, or the success report — stays
// the exchange's one reply. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:534-547 at effbe2151: on
// the handshake's live exchange a message that does not acknowledge the
// pending reply throws a flow error before it reaches the CASE server,
// and nothing answers it — the exchange manager catches the error and
// logs it (ExchangeManager.ts:429-432, :547-558). matter.js throws before
// it takes up the message's acknowledgement
// (MessageExchange.ts:553-561); this module acknowledges it, as it
// acknowledges a Sigma3 or Sigma2_Resume no handshake takes (owner
// decision 70).
//
// The Sigma1 begins the handshake's span (matter.case, concept v16 §E). A
// Sigma1 on a key of its own hands the span to its record at once, so
// every end of the record ends it, a Sigma3 that overtakes this handling
// included; over the record of another handshake the span joins the record
// the Sigma1 makes once it began a handshake ([Bridge.sigma1BeganHandshake]).
// A Sigma1 that began nothing fails the span.
func (b *Bridge) handleSigma1(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader, payload []byte, key HandshakeKey, hash [32]byte, overRecord bool) error {
	tr := b.beginHandshakeTrace(contract.SpanCASE, "case", contract.SpanEventSigma1)
	stored := tr != nil && !overRecord && b.sc.setCaseTrace(key, hash, tr)
	ch := b.resolveCaseHandler(key)
	begun, established := true, false
	// A resumed session's route is bound, and the reply paced, by what
	// this Sigma1's own step took ([sigma1Step]).
	step := &sigma1Step{handler: ch}
	processSigma1 := func(p []byte) (mrp.HandshakeReply, error) {
		reply, err := processSigma1With(ch, p, step)
		if step.fabric != 0 {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.Sigma1Resolved, FabricIndex: uint8(step.fabric), Peer: srcString(src)})
		}
		begun = sigma1Began(reply, err)
		established = err == nil && establishedBy(reply)
		if !begun && overRecord {
			return mrp.HandshakeReply{}, errSigma1OverCompleted
		}
		return reply, err
	}
	tr.beginStep()
	err := b.handleCase(src, requestHdr, proto, payload, "sigma1", processSigma1, step)
	var stepErr error
	switch {
	case !begun && overRecord:
		stepErr = errOr(err, errSigma1OverCompleted)
	case !begun:
		stepErr = errOr(err, errHandshakeRefused)
	}
	tr.endStep(stepErr)
	switch {
	case !begun && overRecord:
		tr.end(stepErr)
		b.sigma1BeganNothingOverRecord(key, hash)
		return b.dropHandshakeNotBegun(src, proto)
	case !begun:
		tr.end(stepErr)
		b.forgetSigma1Replied(key)
		return err
	}
	if err == nil {
		tr.event(contract.SpanEventSigma2)
	}
	caseTraceSigma1(tr, step.fabric, established)
	if overRecord {
		b.holdHandshake(src, key, false)
	}
	if !b.sigma1BeganHandshake(key, hash, overRecord, caseAdapterOf(step), isConnRoute(src), tr) {
		b.endUnrecordedHandshake(key, caseAdapterOf(step), established)
		if established {
			b.endCaseTraceEstablished(tr, sigma1Session(step))
		} else {
			tr.end(errHandshakeEvicted)
		}
		return err
	}
	if !stored && !overRecord {
		// The record the Sigma1 made was gone or another's when the span
		// would have joined it: nothing of the record ends the span.
		if established {
			b.endCaseTraceEstablished(tr, sigma1Session(step))
		} else {
			tr.end(errCASEEnded)
		}
	}
	if established {
		// The reply established the session — a Sigma2_Resume: the
		// handshake is complete, and its record is kept as a
		// Sigma3-completed one is ([Bridge.sigma3Handled]; review II,
		// R2-P4-fr-sec-02), until no reply of it waits for its
		// acknowledgement and no session for the initiator's Success
		// ([Bridge.endSigma1RecordIfOver]) — at once when the
		// Sigma2_Resume could not be sent.
		b.endCaseTraceEstablished(b.sigma3Handled(key, sigma3Established), sigma1Session(step))
		b.endSigma1RecordIfOver(key)
	}
	b.boundSigma1Records(key)
	return err
}

// sigma1Session is the session a Sigma1 established by resumption, as its
// step took it; zero for none.
func sigma1Session(step *sigma1Step) datatype.SessionID {
	if sid, ok := step.establishedSession(); ok && sid != 0 {
		return sid
	}
	return step.resumeInstalled
}

// sigma1Began reports whether a Sigma1's handling left a handshake in
// progress: not when the handler failed it — unless its state refused a
// repeated Sigma1, which leaves the handshake it already runs — nor when
// it answered with a failure report.
func sigma1Began(reply mrp.HandshakeReply, err error) bool {
	if err != nil {
		return errors.Is(err, sigma.ErrSessionState)
	}
	if reply.Opcode == mrp.SCOpcodeStatusReport {
		r, ok := mrp.DecodeStatusReport(reply.Payload)
		return ok && r.General == mrp.GeneralStatusSuccess
	}
	return true
}

// statedSigma1Params returns the initiator's SessionParameters a Sigma1
// states, nil when it states none or does not decode.
func statedSigma1Params(payload []byte) *sessionparams.Parameters {
	s1, err := sigma.UnmarshalSigma1(payload)
	if err != nil || s1.InitiatorSessionParams == nil {
		return nil
	}
	p := *s1.InitiatorSessionParams
	return &p
}

// caseStepTaken is what one CASE step took from its handler at the step
// itself: the session it established (sessionID, when named) and the
// initiator's SessionParameters the reply is paced by (peer, nil for none).
// The bridge settles the step by these values, never by reading the handler
// back afterwards: on a handler the provider shares between keys another
// peer's Sigma1 or Sigma3 may have run on it by then, and the route binding,
// the diagnostics event, the establishment's completion and the reply's
// timing would follow that handshake (R3-sec-3404, R4-sec-4401, R4-sec-4402).
type caseStepTaken struct {
	sessionID datatype.SessionID
	named     bool
	peer      *sessionparams.Parameters
	// resumeInstalled is the session this Sigma1 installed by resumption
	// (the established-callback took it), zero for none: the router ties
	// it to the Sigma2_Resume's retransmission entry ([Bridge.handleCase];
	// R5-sec-5103).
	resumeInstalled datatype.SessionID
	// fabric is the fabric the responder resolved a Sigma1's destination
	// identifier to, zero when it resolved none or the handler is not a
	// [CaseAdapter]: the reachability record attributes the Sigma1 to it
	// (no identifier of the destination is kept, only the index).
	fabric datatype.FabricIndex
}

// establishedSession implements [establishedSessionReporter].
func (t *caseStepTaken) establishedSession() (datatype.SessionID, bool) {
	if !t.named {
		return 0, false
	}
	return t.sessionID, true
}

// PeerSessionParams implements [PeerSessionParamsSource].
func (t *caseStepTaken) PeerSessionParams() *sessionparams.Parameters {
	return t.peer
}

// takeFrom fills t from a handler that is not a [CaseAdapter], asked once,
// at once after its step: the session it names when the step established
// one, and its SessionParameters.
func (t *caseStepTaken) takeFrom(h CaseHandler, established bool) {
	if established {
		if rep, ok := h.(establishedSessionReporter); ok {
			t.sessionID, t.named = rep.establishedSession()
		}
	}
	if p, ok := h.(PeerSessionParamsSource); ok {
		t.peer = p.PeerSessionParams()
	}
}

// sigma1Step is the handler a Sigma1 is settled with
// ([Bridge.settleHandshake], [Bridge.handleCase]): it names the session
// this Sigma1 established by resumption and the SessionParameters it
// stated, as the step took them ([processSigma1With]).
type sigma1Step struct {
	handler CaseHandler
	caseStepTaken
}

// processSigma1With runs a Sigma1 through h and takes into step what it
// established and stated: a [CaseAdapter] returns them from its own step;
// any other handler is asked once, at once after its step (R4-sec-4401).
func processSigma1With(h CaseHandler, payload []byte, step *sigma1Step) (reply mrp.HandshakeReply, err error) {
	if a, ok := h.(*CaseAdapter); ok {
		reply, step.caseStepTaken, err = a.processSigma1(payload)
		if err == nil && reply.Opcode != mrp.SCOpcodeStatusReport {
			step.fabric = a.resolvedFabric()
		}
		return reply, err
	}
	reply, err = h.ProcessSigma1(payload)
	step.takeFrom(h, err == nil && establishedBy(reply))
	return reply, err
}

// sigma3Step is the handler a Sigma3 is settled with
// ([Bridge.settleHandshake]): it names the established session only when
// this Sigma3 established it, so a Sigma3 of a handshake that had
// completed already — the accepted one again included — binds no route.
// The session and the SessionParameters are the ones the step itself took
// ([caseStepTaken], set by [processSigma3With]).
type sigma3Step struct {
	handler CaseHandler
	outcome sigma3Outcome
	caseStepTaken
}

// establishedSession implements [establishedSessionReporter].
func (s *sigma3Step) establishedSession() (datatype.SessionID, bool) {
	if s.outcome != sigma3Established {
		return 0, false
	}
	return s.caseStepTaken.establishedSession()
}

// processSigma3With runs a Sigma3 through h and reports what it did to the
// handshake: a [CaseAdapter] says so itself; for any other handler a
// success report is an establishment and everything else a failure — a
// refusal comes back as a failure StatusReport reply, not as an error.
// The outcome goes into step, and an establishment names its session there
// as the step set it, beside the SessionParameters the reply is paced by: a
// [CaseAdapter] returns them from its own step; another handler
// ([establishedSessionReporter], [PeerSessionParamsSource]) is asked once,
// at once after its step (R3-sec-3404, R4-sec-4401).
func processSigma3With(h CaseHandler, payload []byte, step *sigma3Step) (reply mrp.HandshakeReply, err error) {
	if a, ok := h.(*CaseAdapter); ok {
		reply, step.outcome, step.caseStepTaken, err = a.processSigma3(payload)
		return reply, err
	}
	reply, err = h.ProcessSigma3(payload)
	established := err == nil && establishedBy(reply)
	step.takeFrom(h, established)
	if established {
		step.outcome = sigma3Established
		return reply, nil
	}
	step.outcome = sigma3Failed
	return reply, err
}
