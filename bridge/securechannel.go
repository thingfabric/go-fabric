// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagevent"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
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
// The bridge hands a handler each message of a pairing once and in order:
// the PBKDFParamRequest that took the one slot for a pairing, then one Pake1,
// then one Pake3, the next only once the one before was answered. A message
// out of that order never reaches the handler; it ends the pairing, as an
// error the handler returns does (but [ErrPaseHandlerMissing]) and a failure
// report it answers with: one failed attempt is counted, and, unless the
// handler sent its own, a failure report goes out.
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

// AttachPaseHandlerProvider attaches p as the bridge's standing PASE acceptor,
// which answers every PASE opcode until the host detaches it. nil attaches
// none: every opcode then reaches the noop handler, which refuses
// ([ErrPaseHandlerMissing]). Either ends a pairing in progress: its next
// message begins nothing, what it sent is not retransmitted, and a session its
// last message establishes while the call runs is closed.
//
// It is for a bridge without a commissioning window, or whose window has no
// acceptor of its own. A window with a [PaseAcceptorSource] attaches and
// detaches its acceptor itself, and the call is refused there, nil included:
// it returns [ErrWindowPaseAcceptor] and changes nothing.
func (b *Bridge) AttachPaseHandlerProvider(p PaseHandlerProvider) error {
	after := func() {}
	attach := func() {
		after = b.attachPase(p, p != nil)
	}
	// Under b.mu, so no window is attached between the question and the
	// attach ([Bridge.AttachCommissioningWindow]).
	b.mu.RLock()
	if w := b.commissioningWindow; w == nil {
		attach()
	} else if err := w.attachStanding(attach); err != nil {
		b.mu.RUnlock()
		return err
	}
	b.mu.RUnlock()
	// A fresh acceptor has its own budget of failed attempts.
	b.resetPaseFailures()
	after()
	return nil
}

// setPaseAcceptor makes p the PASE acceptor of the commissioning window (nil:
// none); see [Bridge.attachPase].
func (b *Bridge) setPaseAcceptor(p PaseHandlerProvider) (after func()) {
	return b.attachPase(p, false)
}

// attachPase makes p the PASE acceptor, standing or the window's, and ends the
// pairing in progress: its next message begins nothing. It returns what is left
// to do of that pairing — its span ends, its replies are no longer retransmitted
// — for the caller to run without a lock; it takes the router's lock alone.
func (b *Bridge) attachPase(p PaseHandlerProvider, standing bool) (after func()) {
	ended, held, span := b.sc.attachPase(p, standing)
	return func() {
		span.end(errPASEEnded)
		if held {
			b.abandonHandshakeReplies(ended)
		}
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
	// handler per key is required because Apple Home was observed to open
	// parallel CASE sessions (docs/matter-ecosystem-observations.md) — a
	// singleton CaseAdapter gets stuck in `Finished` after the first successful
	// Sigma3 and rejects every subsequent Sigma1 with `ProcessSigma1 already
	// called` — and a message of another initiator on the same exchange id has
	// another key and must not reach it.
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
func (b *Bridge) dropHandshakeNotBegun(rx inbound) error {
	b.logger.Debug("matter.rx.sc.handshake_not_begun",
		slog.String("src", srcString(rx.src)),
		slog.Int("opcode", int(rx.proto.Opcode)),
		slog.Int("exchange_id", int(rx.proto.ExchangeID)))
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
func (b *Bridge) dispatchSecureChannel(rx inbound, payload []byte) error {
	// Remember the authenticated peer address per secure session
	// (Secure-Channel datagrams reach this router only after the
	// decrypt in receive.go succeeds). [Bridge.dispatch] records the
	// same for every decrypted datagram, IM included; this store keeps
	// the router self-contained for callers that enter it directly.
	// matter.js keeps the association on the session itself via its
	// MessageChannel (packages/protocol/src/session/Session.ts,
	// `get channel()`).
	if rx.hdr.SessionID != 0 && rx.src != nil {
		b.bindSessionRoute(rx.hdr.SessionID, rx.src)
	}

	// The peer answering, as responder, a CASE handshake this node opened
	// to re-establish former subscriptions (case_initiator.go).
	if b.deliverInitiatedSecureChannel(rx.hdr, rx.proto, payload) {
		return nil
	}

	op := mrp.SCOpcode(rx.proto.Opcode)
	if rx.hdr.SessionID == 0 && endsAwaitedResume(op) {
		// A message other than the awaited StatusReport on the exchange of
		// a resumption fails it: matter.js's read of the initiator's
		// Success throws on another message type and force-closes the
		// session (SecureChannelMessenger.ts:94-98,
		// packages/protocol/src/session/case/CaseServer.ts:213-219 at
		// effbe2151).
		b.endAwaitedResume(handshakeKeyOf(rx.hdr, rx.proto.ExchangeID))
	}

	switch op {
	case mrp.StandaloneAckOpcode:
		// Pure StandaloneAck has no payload after the protocol header.
		// receive.go stopped the retransmission it acknowledges;
		// nothing more to do.
		b.logger.Debug("matter.rx.sc.ack",
			slog.String("src", srcString(rx.src)),
			slog.Int("ack_counter", int(rx.proto.AckCounter)))
		return nil

	case mrp.SCOpcodePBKDFParamRequest, mrp.SCOpcodePake1, mrp.SCOpcodePake3:
		if b.paseLockedOut() {
			if op == mrp.SCOpcodePBKDFParamRequest {
				b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "locked-out", Peer: srcString(rx.src), Transport: transportOf(rx.src)})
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
				slog.String("src", srcString(rx.src)),
				slog.Int("opcode", int(rx.proto.Opcode)),
				slog.String("hint", "too many failed pairing attempts; PASE re-enables after the lockout period, or immediately when a new pairing window is opened"))
			return nil
		}
		return b.dispatchPase(rx, payload)

	case mrp.SCOpcodeSigma1:
		// An iOS commissioner was observed to send the same Sigma1 to several
		// addresses at once, 5 identical datagrams on the same exchange in <1
		// ms (sigma1Replied has the record). The responder's mutex + equality
		// cache makes every parallel ProcessSigma1 return byte-identical Sigma2
		// bytes, but the router still calls `sendReply` 5 times — the initiator
		// processes the first, sends Sigma3, and refuses the late copies
		// (connectedhomeip
		// src/protocols/secure_channel/CASESession.cpp:2650-2652 at 043d5633).
		// Dedupe at the router by hashing the Sigma1 payload and
		// short-circuiting replays on the same (exchangeID, sigma1Hash) tuple.
		// The dedupe is this module's
		// own: matter.js's CASE server has no such step (its entry
		// points are onNewExchange and #handleSigma1,
		// packages/protocol/src/session/case/CaseServer.ts:62-65, :104-143 at
		// effbe2151); a retransmission meets its exchange
		// layer, where a duplicate is acknowledged
		// (packages/protocol/src/protocol/MessageExchange.ts:514-524;
		// the retransmission sent in the acknowledgement's place is
		// for BDX alone, :593-596), and a message whose id the pending
		// reply acknowledges gets that reply again (:525-533).
		key := handshakeKeyOf(rx.hdr, rx.proto.ExchangeID)
		h := sha256.Sum256(payload)
		replay, overRecord := b.markSigma1Replied(key, h)
		if replay {
			b.logger.Debug("matter.rx.sc.sigma1.replay_dropped",
				slog.String("src", srcString(rx.src)),
				slog.Int("exchange_id", int(rx.proto.ExchangeID)))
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
		b.pairSignal(pairsignal.Event{Kind: pairsignal.Sigma1Received, Peer: srcString(rx.src), Transport: transportOf(rx.src)})
		// The handshake holds a TCP connection it runs on open until it
		// ends (matter.js ExchangeManager.ts:708-722 counts the unsecured
		// session on the channel). Over the record of another handshake
		// the hold is taken once the Sigma1 began one ([Bridge.handleSigma1]).
		if !overRecord {
			b.holdHandshake(rx.src, key, false)
		}
		return b.handleSigma1(rx, payload, h, overRecord)
	case mrp.SCOpcodeSigma3:
		return b.dispatchSigma3(rx, payload)
	case mrp.SCOpcodeSigma2Resume:
		// The responder sends Sigma2_Resume and never receives one (the
		// bridge's own handshakes as initiator take theirs before this
		// router, case_initiator.go): it is no step of any handshake here. No
		// handler is asked, no failure report is sent, and no reply that
		// waits for its acknowledgement — a Sigma2 or the success report — is
		// taken from the retransmission (review II, R2-P4-rr-sec-03,
		// R2-P4-fr-sec-03). In matter.js a message on the handshake's live
		// exchange that does not acknowledge the pending reply fails before
		// the retransmission timer is touched
		// (packages/protocol/src/protocol/MessageExchange.ts:534-547 at
		// effbe2151), and a Sigma2_Resume opening an exchange is not taken
		// (packages/protocol/src/securechannel/SecureChannelProtocol.ts:132-139,
		// the refusal SecureChannelProtocol.ts:43-49).
		return b.dropHandshakeNotBegun(rx)

	case mrp.SCOpcodeStatusReport:
		if rx.hdr.SessionID == 0 {
			// The peer ended a handshake on this exchange with a failure:
			// it no longer holds a connection open.
			if r, ok := mrp.DecodeStatusReport(payload); ok && r.General != mrp.GeneralStatusSuccess {
				b.releaseHandshake(rx.src, handshakeKeyOf(rx.hdr, rx.proto.ExchangeID))
			}
			// The initiator's answer to a Sigma2_Resume ends the wait of
			// the session the resumption installed.
			b.settleAwaitedResume(handshakeKeyOf(rx.hdr, rx.proto.ExchangeID), payload)
		}
		if b.abortPaseOnStatusReport(rx, payload) {
			return nil
		}
		return b.handleSecureChannelStatusReport(rx, payload)

	default:
		b.logger.Debug("matter.rx.sc.unhandled",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)),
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
func (b *Bridge) dispatchSigma3(rx inbound, payload []byte) error {
	// The initiator has moved past Sigma2: a Sigma2 still waiting for
	// its acknowledgement is done — its retransmissions are wasted
	// bandwidth at best, and connectedhomeip drops a late Sigma2 with `Dropping
	// message without piggyback ack when we are waiting for an ack`
	// (src/messaging/ExchangeContext.cpp:585-594 at 043d5633).
	// Once the handler established the session with the Sigma3 and
	// before its reply is sent
	// (the step below), so the reply to Sigma3 itself — the
	// StatusReport that ends the handshake — stays tracked and is
	// retransmitted until the initiator acknowledges it:
	// matter.js sends it as an ordinary reliable message and waits for
	// its acknowledgement (packages/protocol/src/session/case/CaseServer.ts:341,
	// packages/protocol/src/securechannel/SecureChannelMessenger.ts:222-249,
	// packages/protocol/src/protocol/MessageExchange.ts:706, :799-811
	// and :844-852 at effbe2151), connectedhomeip likewise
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
	m := b.handshakeRequestOf(rx)
	key := m.key
	if ok := b.handshakeCompleted(key); ok {
		return b.dropHandshakeNotBegun(rx)
	}
	ch, begun := b.resolveCaseContinuation(key)
	if !begun {
		return b.dropHandshakeNotBegun(rx)
	}
	str := b.caseTraceOf(key)
	str.event(contract.SpanEventSigma3)
	str.beginStep()
	res, err := caseStepperOf(ch).step(caseAwaitSigma3, payload)
	// A Sigma3 that fails drops nothing: an unacknowledged Sigma2
	// goes on being retransmitted (owner decision 173).
	if res.outcome == stepEstablished {
		b.abandonHandshakeReplies(key)
	}
	err = b.answerCase(m, caseAwaitSigma3, res, err)
	if res.outcome == stepRefused {
		str.endStep(errOr(err, errHandshakeRefused))
	} else {
		str.endStep(nil)
	}
	// A handler's error fails the handshake as a failure report does — its
	// outcome is stepRefused — and ends the record with it (review II,
	// R2-P4-fr-sec-02); a Sigma3 that established the session is recorded
	// as completed even when its report could not be sent. The handshake's
	// span ends with it: established, or failed with the handler's error.
	tr := b.sigma3Handled(key, res.outcome)
	// A success report that is not waiting for its acknowledgement — sent
	// over TCP, or not sent at all — ends the completed handshake here
	// ([Bridge.endSigma1RecordIfOver]).
	b.endSigma1RecordIfOver(key)
	if res.outcome != stepEstablished {
		tr.end(errOr(err, errHandshakeRefused))
	} else {
		b.endCaseTraceEstablished(tr, res.session)
	}
	if err != nil {
		return err
	}
	if res.outcome != stepEstablished {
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
		Detail:   b.establishedEventDetail(res.session, map[string]string{diagevent.DetailPeer: srcString(rx.src)}),
	})
	return nil
}

// dispatchPase routes one inbound PASE opcode to the handler resolved
// for its exchange. Split out of the Secure-Channel opcode switch so the
// single-active-PASE claim, the handler resolution and the post-Pake3
// release stay together while the switch keeps one entry per family.
func (b *Bridge) dispatchPase(rx inbound, payload []byte) error {
	op := mrp.SCOpcode(rx.proto.Opcode)
	if b.paseWindowAndSessionGates(rx) {
		return nil
	}
	key := handshakeKeyOf(rx.hdr, rx.proto.ExchangeID)
	if op != mrp.SCOpcodePBKDFParamRequest && b.paseHandshakeOfAnother(key) {
		// A pairing is in progress and this Pake1 / Pake3 is not of it:
		// ignored before a handler is resolved and before anything is
		// counted, as matter.js ignores every new exchange while a pairing
		// is in progress (PaseServer.ts:86-92 at effbe2151) and counts only
		// the failures of the pairing it accepted (:102-103, :118-120
		// `pairingFailed`, counted by DeviceCommissioner.ts:251). The MRP
		// layer has already acknowledged the datagram.
		b.logger.Debug("matter.rx.sc.pase_other_handshake",
			slog.String("src", srcString(rx.src)),
			slog.Int("opcode", int(rx.proto.Opcode)),
			slog.Int("exchange_id", int(rx.proto.ExchangeID)))
		return nil
	}
	switch op {
	case mrp.SCOpcodePBKDFParamRequest:
		claim := b.claimPase(key)
		if claim == paseClaimRepeated {
			// The handshake asks again on its live claim: an error of
			// the pairing the claim accepted, which ends it and counts
			// — not answered, acknowledged by the MRP layer
			// ([Bridge.endRepeatedPairing]).
			b.endRepeatedPairing(rx)
			return nil
		}
		if claim == paseClaimBusy {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASERefused, Cause: "busy", Peer: srcString(rx.src), Transport: transportOf(rx.src)})
			// Single-active-PASE (Matter §5.5): a second
			// commissioner's PBKDFParamRequest while a handshake is in
			// progress is IGNORED — matter.js PaseServer.ts:86-92 at effbe2151
			// (onNewExchange) logs it and ignores the exchange. The MRP layer
			// has already acked the datagram; the rejected commissioner times
			// out and retries after the active handshake finished or expired.
			b.logger.Info("matter.rx.sc.pase_busy",
				slog.String("src", srcString(rx.src)),
				slog.Int("exchange_id", int(rx.proto.ExchangeID)))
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
				Detail: map[string]string{diagevent.DetailPeer: srcString(rx.src)},
			})
			return nil
		}
		b.holdHandshake(rx.src, key, true)
		return b.runPase(rx, payload, paseAwaitRequest, b.resolvePaseHandler(key))
	case mrp.SCOpcodePake1:
		h, begun := b.resolvePaseContinuation(key)
		if !begun {
			return b.dropHandshakeNotBegun(rx)
		}
		b.paseTraceOf(key).event(contract.SpanEventPake1)
		return b.runPase(rx, payload, paseAwaitPake1, h)
	case mrp.SCOpcodePake3:
		h, begun := b.resolvePaseContinuation(key)
		if !begun {
			return b.dropHandshakeNotBegun(rx)
		}
		b.paseTraceOf(key).event(contract.SpanEventPake3)
		return b.runPase(rx, payload, paseAwaitPake3, h)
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
// new source is treated as fresh, and a message it sends again as one more
// message of its handshake.
const maxUnsecuredWindows = 256

// abandonHandshakeReplies drops the replies of the handshake key names
// that still wait for their acknowledgement on the unsecured session: the
// handshake ended, or moved past them
// ([outboundReliableTracker.abandonUnsecuredExchange]). A handshake that
// fails on a message does not call it: what it sent goes on being
// retransmitted until it is acknowledged or its retransmissions are spent
// ([Bridge.sendHandshakeFailureReport], owner decision 173). The replies
// of another initiator's handshake on the same exchange id stay.
//
// A reply that installed a secure session the peer has not acknowledged
// yet — a Sigma2_Resume — ends with its handshake, so the session is
// closed ([Bridge.closeUnacknowledgedResume]).
func (b *Bridge) abandonHandshakeReplies(key HandshakeKey) {
	b.endAwaitedResume(key)
	for _, id := range b.dropHandshakeReplies(key) {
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
// (bridge/reply.go:247-248 and bridge/reply.go:274). It is kept as the stated second line (owner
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

// handshakeRequest is a message of a handshake on its way through the router.
type handshakeRequest struct {
	inbound
	key HandshakeKey
	// at is when it was received: the initiator counts as active from then.
	at time.Time
	// replyUnacked: a reply of the handshake still waited for its
	// acknowledgement then. The message's step may drop that one.
	replyUnacked bool
}

// handshakeRequestOf reads what the answer to rx goes by, before its handler
// runs.
func (b *Bridge) handshakeRequestOf(rx inbound) handshakeRequest {
	key := handshakeKeyOf(rx.hdr, rx.proto.ExchangeID)
	return handshakeRequest{inbound: rx, key: key, at: b.clk().Now(), replyUnacked: b.handshakeReplyUnacknowledged(key)}
}

// answerFailed ends the handshake m failed in stage with the failure report
// code, sent reliably, or unreported while a reply of it still waits for its
// acknowledgement: that one goes on being retransmitted
// ([Bridge.endHandshakeUnreported], owner decision 173).
func (b *Bridge) answerFailed(m handshakeRequest, stage string, code mrp.SecureChannelStatusCode, peer *sessionparams.Parameters) {
	if m.replyUnacked {
		b.endHandshakeUnreported(m.key, stage)
		return
	}
	body := secureChannelReport(mrp.GeneralStatusFailure, code)
	if err := b.sendHandshakeFailureReport(m.inbound, body, handshakePeerTimingOf(peer, m.at)); err != nil {
		b.logger.Debug("matter.rx.sc.handshake_failure_report.send_failed",
			slog.String("stage", stage),
			slog.Any("err", err))
	}
}

// answerStep sends the reply of the step res to m, and reports whether it went
// out. There may be none, and a failure report is left out as in
// [Bridge.answerFailed].
//
// The reply is reliable: a PBKDFParamResponse, Pake2 or Sigma2 that is lost
// aborts the handshake, as the initiator waits for a reply the bridge would
// otherwise never send again. matter.js sends these replies reliably
// (MessageExchange.ts:706 at effbe2151); the acknowledgement on the next
// message, or a standalone one, stops the retransmission (receive.go).
//
// tracked is the session the retransmission's end closes by id
// ([Bridge.closeUnacknowledgedResume]), 0 for none.
func (b *Bridge) answerStep(m handshakeRequest, stage string, res stepResult, tracked datatype.SessionID) (sent bool, err error) {
	if res.reply.Payload == nil {
		return false, nil
	}
	if m.replyUnacked && failureReport(res.reply) {
		b.endHandshakeUnreported(m.key, stage)
		return false, nil
	}
	if err := b.sendHandshakeReplyReliable(m.inbound, res.reply.Opcode, res.reply.Payload, handshakePeerTimingOf(res.peer, m.at), tracked); err != nil {
		debugReplyError(b.logger, "send_"+stage, m.src, err)
		return false, err
	}
	b.dischargeOwedReplyAck(m.hdr, m.proto)
	return true, nil
}

// runPase hands the message rx of stage to its pairing's handler h and answers
// it.
func (b *Bridge) runPase(rx inbound, payload []byte, stage paseStage, h PaseHandler) error {
	m := b.paseReceived(rx, stage)
	res, err := b.takePaseStep(m.src, m.key, stage, h, payload)
	if stage == paseAwaitPake3 && res.outcome == stepEstablished {
		// A Pake3 the handler takes moves the commissioner past Pake2:
		// whatever of the handshake still waits for an acknowledgement is
		// done. Before the reply to Pake3 is sent, so that one stays tracked
		// (F-db021da0-7). A Pake3 that fails drops nothing: an
		// unacknowledged Pake2 goes on being retransmitted (owner decision
		// 173).
		b.abandonHandshakeReplies(m.key)
	}
	return b.answerPase(m, stage, res, err)
}

// paseReceived notes the PASE message rx of stage before its handler runs: a
// stage log with no follow-up — no reply, no pase_err — pins a stall inside the
// handler itself rather than in the dispatch or send path.
func (b *Bridge) paseReceived(rx inbound, stage paseStage) handshakeRequest {
	b.logger.Debug("matter.rx.sc.pase",
		slog.String("stage", stage.String()),
		slog.String("src", srcString(rx.src)),
		slog.Int("exchange_id", int(rx.proto.ExchangeID)))
	m := b.handshakeRequestOf(rx)
	b.pairSignal(pairsignal.Event{At: m.at, Kind: pairsignal.PASEReceived, Stage: stage.String(), Peer: srcString(m.src), Transport: transportOf(m.src)})
	return m
}

// answerPase settles the PASE message m by its step's result, res or err, and
// answers it.
//
// The step ended the pairing or left it in progress; its slot is free
// already ([Bridge.takePaseStep]), before any reply goes out. A commissioner
// that reads the reply may close the session and open the next pairing at
// once, whose PBKDFParamRequest must not find the slot held. matter.js
// clears #pairingMessenger before its event loop handles the next exchange
// (PaseServer.ts:109-116 at effbe2151).
func (b *Bridge) answerPase(m handshakeRequest, stage paseStage, res stepResult, err error) error {
	if errors.Is(err, errPairingAborted) {
		b.pairingAborted(m.src, m.key, stage)
		return nil
	}
	if res.outcome == stepEstablished {
		res.span.end(nil)
	}
	b.settleHandshake(m.src, m.key, res, err)
	if err != nil {
		b.paseFailed(m, stage, res, err)
		return err
	}
	sent, err := b.answerStep(m, stage.String(), res, 0)
	if sent {
		b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEReplied, Stage: stage.String(), Opcode: uint8(res.reply.Opcode), Peer: srcString(m.src), Transport: transportOf(m.src)})
	}
	if res.outcome == stepRefused && res.reply.Payload != nil {
		// A host's own handler refused with a report of its own instead of an
		// error: the pairing ended, and counts, all the same.
		b.recordFailedAttempt(res.span.context(b.runValues()), attemptPASEPairing)
		res.span.end(errHandshakeRefused)
	}
	return err
}

// paseFailed ends the pairing the message m failed with err.
func (b *Bridge) paseFailed(m handshakeRequest, stage paseStage, res stepResult, err error) {
	// Missing-handler is a routine pre-PASE-wiring condition
	// (commissioner pings before the daemon's PASE port is up);
	// log at debug so the warn channel stays clean. Real handler
	// errors (decode failures, crypto rejection) come through at
	// warn.
	missing := errors.Is(err, ErrPaseHandlerMissing)
	level := slog.LevelWarn
	if missing {
		level = slog.LevelDebug
	}
	b.logger.Log(b.handlerContext(), level, "matter.rx.sc.pase_err",
		slog.String("stage", stage.String()),
		slog.String("src", srcString(m.src)),
		slog.Any("err", err))
	if missing {
		// Nobody is left to answer: nothing is reported or counted, and the
		// replies of the handshake go.
		res.span.end(err)
		b.abandonHandshakeReplies(m.key)
		return
	}
	// The commissioner learns that the exchange is rejected rather than
	// waiting through full MRP retransmission timeouts.
	// matter.js answers a PASE pairing failure — a wrong-passcode
	// key-confirmation mismatch included — with
	// SecureChannelStatusCode.InvalidParam, unless the peer reported
	// it or a message sent to it is still unacknowledged.
	// NoSharedTrustRoots is a CASE-only code (no fabric in common) and
	// never rides a PASE failure. Mirrors matter.js
	// packages/protocol/src/session/pase/PaseServer.ts:106-108,
	// :215-220 at effbe2151 (cancelPairing → sendError(InvalidParam)).
	b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEFailed, Stage: stage.String(), Cause: stage.failureCause(), Peer: srcString(m.src), Transport: transportOf(m.src)})
	b.answerFailed(m, stage.String(), mrp.SecureChannelStatusInvalidParam, res.peer)
	// One failed attempt of the pairing, under its span: the cap
	// closes the window and refuses PASE for a while.
	b.recordFailedAttempt(res.span.context(b.runValues()), attemptPASEPairing)
	res.span.end(err)
}

// answerCase settles the CASE message m by its step's result, res or err, and
// answers it.
func (b *Bridge) answerCase(m handshakeRequest, stage caseStage, res stepResult, err error) error {
	b.settleHandshake(m.src, m.key, res, err)
	if err != nil {
		b.caseFailed(m, stage, res, err)
		return err
	}
	if r, ok := mrp.DecodeStatusReport(res.reply.Payload); ok && failureReport(res.reply) && !m.replyUnacked {
		b.pairSignal(pairsignal.Event{Kind: pairsignal.CASEFailed, Stage: stage.String(), General: uint16(r.General), Code: r.Protocol, Peer: srcString(m.src), Transport: transportOf(m.src)})
	}
	if res.adapter != nil && res.reply.Payload != nil {
		switch {
		case res.resumed:
			return b.answerResume(m, stage, res)
		case stage == caseAwaitSigma3 && res.outcome == stepEstablished:
			return b.answerEstablished(m, stage, res)
		}
	}
	_, err = b.answerStep(m, stage.String(), res, 0)
	return err
}

// caseFailed ends the handshake the message m failed with err, if it did.
func (b *Bridge) caseFailed(m handshakeRequest, stage caseStage, res stepResult, err error) {
	// Most "case_err"s on a healthy pair are MRP retransmissions of
	// an already-processed sigma message: the per-exchange responder
	// rejects them with `ErrSessionState` ("ProcessSigma1 already
	// called" / "ProcessSigma1 must run first"), which is by-design
	// — the original sigma was processed, this duplicate is just
	// redundant reliability traffic from the commissioner. Logging
	// those at WARN drowns out genuine failures (payload decode error,
	// signature verify mismatch). They, a missing handler (nothing is wired
	// yet) and a Sigma1 that began nothing on the key of a
	// handshake in progress or completed ([Bridge.handleSigma1],
	// [errSigma1OverCompleted], a state refusal too) are logged at DEBUG and
	// not answered.
	quiet := errors.Is(err, sigma.ErrSessionState) || errors.Is(err, ErrCaseHandlerMissing)
	level := slog.LevelWarn
	if quiet {
		level = slog.LevelDebug
	}
	b.logger.Log(b.handlerContext(), level, "matter.rx.sc.case_err",
		slog.String("stage", stage.String()),
		slog.String("src", srcString(m.src)),
		slog.Any("err", err))
	if quiet {
		return
	}
	// The peer learns that the exchange is rejected rather than waiting
	// through MRP retransmission timeouts, as chip's CASESession.cpp
	// reports on its error paths. A Sigma1 addressing no fabric this node
	// holds is NoSharedTrustRoots, every other failure (decode error,
	// bad ephemeral key, signature verify) InvalidParameter —
	// matter.js CaseServer.ts:90-96 at effbe2151.
	code := caseFailureProtocolCode(err)
	b.pairSignal(pairsignal.Event{Kind: pairsignal.CASEFailed, Stage: stage.String(), Code: uint16(code), DebugText: err.Error(), Peer: srcString(m.src), Transport: transportOf(m.src)})
	b.answerFailed(m, stage.String(), code, res.peer)
}

// errResumeUnrecorded is the outcome of a Sigma1 that resumed a session whose
// handshake's record ended meanwhile ([Bridge.answerResume]).
var errResumeUnrecorded = errors.New("bridge: the resumption's record ended while its Sigma1 was judged")

// answerResume sends the Sigma2_Resume of the step res, which installed a
// session. One installed establishing waits for the initiator's Success from
// before the send ([Bridge.awaitResume]), and is closed by entry on every
// path — the give-up and the abandonment end its wait
// ([Bridge.endAwaitedResume]), a failed send here, silence its
// deadline — never by an id another session may hold by then
// (F-b25ed960-38). matter.js closes the session object, never an id
// (packages/protocol/src/session/case/CaseServer.ts:186-199, :201-220 at
// effbe2151).
//
// One a host installed established has nothing to wait for
// ([CaseAdapter.completesEstablishment]). The retransmit entry names it: its
// give-up, expiry or abandonment closes the session by id
// ([Bridge.closeUnacknowledgedResume]), as a failed send does here.
//
// It sends nothing and answers [errResumeUnrecorded] when the handshake's record
// ended while the Sigma1 was judged: the session is closed.
func (b *Bridge) answerResume(m handshakeRequest, stage caseStage, res stepResult) error {
	if !res.adapter.completesEstablishment() {
		_, err := b.answerStep(m, stage.String(), res, res.session)
		if err != nil {
			b.closeUnacknowledgedResume(res.session)
		}
		return err
	}
	w := b.awaitResume(m.key, res.adapter, res.session, connectionOf(m.src) != nil)
	if w == nil {
		return errResumeUnrecorded
	}
	_, err := b.answerStep(m, stage.String(), res, 0)
	if err != nil {
		// matter.js closes the session when the Sigma2_Resume cannot
		// be sent (CaseServer.ts:216-219 at effbe2151).
		b.sc.takeResume(m.key, w).fail()
	}
	return err
}

// answerEstablished sends the success report of the Sigma3 whose step res
// installed a new session. Once it went out for the first time the session is
// established, before its acknowledgement is awaited — the
// initiator may use it from now on (matter.js CaseServer.ts:339-341
// at effbe2151, the send's onTransmitted hook); one closed
// meanwhile stays closed (:354, :377-386). When it could not be sent the
// session, still establishing, is closed and the handshake fails (:342-346).
func (b *Bridge) answerEstablished(m handshakeRequest, stage caseStage, res stepResult) error {
	_, err := b.answerStep(m, stage.String(), res, 0)
	if established := res.adapter.completeEstablishment(res.session, err == nil); !established && err == nil {
		b.logger.Debug("matter.rx.sc.case_closed_before_established",
			slog.String("src", srcString(m.src)),
			slog.Int("session_id", int(res.session)))
	}
	return err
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
// usesMRP); it stays as matter.js's own guard stays (CaseServer.ts:84-88,
// PaseServer.ts:215-218; owner decision 282, [Bridge.endHandshakeUnreported]),
// and matter.js goes on retransmitting a message whose send still waits for
// its acknowledgement when its exchange is closed without a cause
// (MessageExchange.ts:1187-1215, :959-965), and connectedhomeip leaves it in the retransmit table
// unless the exchange is aborted (src/messaging/ExchangeContext.cpp:219-252,
// :261-270, src/messaging/ExchangeHolder.h:122-139 at 043d5633). The ACK
// pump's ticks are what retransmit, so it ends with [Bridge.Stop] too. A
// caller reads the state before its handler runs and calls
// endHandshakeUnreported itself ([Bridge.answerFailed],
// [Bridge.answerStep]). Both references send the
// report that way: matter.js `sendError` is `exchange.send` without
// `suppressAck`, which sets the R flag, starts the retransmission timer and
// waits for the acknowledgement
// (packages/protocol/src/securechannel/SecureChannelMessenger.ts:170-172
// and :222-249, packages/protocol/src/protocol/MessageExchange.ts:706,
// :799-811 and :844-852 at effbe2151; an exchange that is then closed keeps
// retransmitting, :1187-1212); connectedhomeip's `SendStatusReport` is a
// plain `SendMessage`, reliable on a session that uses MRP
// (src/protocols/secure_channel/PairingSession.h:157-190,
// src/messaging/ExchangeContext.cpp:111-114 at 043d5633), and releasing
// the pairing session afterwards aborts the exchange only while it still
// waits on a response (src/protocols/secure_channel/PairingSession.cpp:285-290,
// src/messaging/ExchangeHolder.h:122-139). Before review II the report was
// sent without the R flag, once (R2-P0-rv-A04).
func (b *Bridge) sendHandshakeFailureReport(rx inbound, body []byte, peer *handshakePeerTiming) error {
	key := handshakeKeyOf(rx.hdr, rx.proto.ExchangeID)
	if b.handshakeReplyUnacknowledged(key) {
		b.endHandshakeUnreported(key, "failure_report")
		return nil
	}
	if err := b.sendHandshakeReplyReliable(rx, mrp.SCOpcodeStatusReport, body, peer, 0); err != nil {
		return err
	}
	// The report carried the acknowledgement of the request.
	b.dischargeOwedReplyAck(rx.hdr, rx.proto)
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
// request received at rxAt: the intervals the initiator stated ([stepResult];
// the defaults when it stated none),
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
func handshakePeerTimingOf(stated *sessionparams.Parameters, rxAt time.Time) *handshakePeerTiming {
	if stated == nil {
		return newHandshakePeerTiming(nil, rxAt)
	}
	clamped := sessionparams.ClampUnauthenticated(*stated)
	return newHandshakePeerTiming(&clamped, rxAt)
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
// it registers the acknowledgement the message asks for
// (MessageExchange.ts:566-574); this module acknowledges it, as it
// acknowledges a Sigma3 or Sigma2_Resume no handshake takes (owner
// decision 70).
//
// The Sigma1 begins the handshake's span (matter.case, concept v16 §E). A
// Sigma1 on a key of its own hands the span to its record at once, so
// every end of the record ends it, a Sigma3 that overtakes this handling
// included; over the record of another handshake the span joins the record
// the Sigma1 makes once it began a handshake ([Bridge.sigma1BeganHandshake]).
// A Sigma1 that began nothing fails the span.
func (b *Bridge) handleSigma1(rx inbound, payload []byte, hash [32]byte, overRecord bool) error {
	m := b.handshakeRequestOf(rx)
	src, key := m.src, m.key
	tr := b.beginHandshakeTrace(contract.SpanCASE, "case", contract.SpanEventSigma1)
	stored := tr != nil && !overRecord && b.sc.setCaseTrace(key, hash, tr)
	ch := b.resolveCaseHandler(key)
	tr.beginStep()
	res, err := caseStepperOf(ch).step(caseAwaitSigma1, payload)
	if res.fabric != 0 {
		b.pairSignal(pairsignal.Event{Kind: pairsignal.Sigma1Resolved, FabricIndex: uint8(res.fabric), Peer: srcString(src)})
	}
	begun := res.began(err)
	if !begun && overRecord {
		err = b.answerCase(m, caseAwaitSigma1, stepResult{}, errSigma1OverCompleted)
	} else {
		err = b.answerCase(m, caseAwaitSigma1, res, err)
	}
	if errors.Is(err, errResumeUnrecorded) {
		// Its session is closed: there is no handshake to record, and the
		// Sigma1 is acknowledged and no more.
		tr.endStep(err)
		tr.end(err)
		b.endUnrecordedHandshake(key, res.adapter, true)
		return b.dropHandshakeNotBegun(m.inbound)
	}
	established := res.outcome == stepEstablished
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
		return b.dropHandshakeNotBegun(m.inbound)
	case !begun:
		tr.end(stepErr)
		b.forgetSigma1Replied(key)
		return err
	}
	if err == nil {
		tr.event(contract.SpanEventSigma2)
	}
	caseTraceSigma1(tr, res.fabric, established)
	if overRecord {
		b.holdHandshake(src, key, false)
	}
	if !b.sigma1BeganHandshake(key, hash, overRecord, res.adapter, connectionOf(src) != nil, tr) {
		b.endUnrecordedHandshake(key, res.adapter, established)
		if established {
			b.endCaseTraceEstablished(tr, res.session)
		} else {
			tr.end(errHandshakeEvicted)
		}
		return err
	}
	if !stored && !overRecord {
		// The record the Sigma1 made was gone or another's when the span
		// would have joined it: nothing of the record ends the span.
		if established {
			b.endCaseTraceEstablished(tr, res.session)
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
		b.endCaseTraceEstablished(b.sigma3Handled(key, stepEstablished), res.session)
		b.endSigma1RecordIfOver(key)
	}
	b.boundSigma1Records(key)
	return err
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
