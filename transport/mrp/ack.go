// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package mrp

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// Secure Channel protocol constants per Matter Core Spec §4.10
// Table 16 (Secure Channel Protocol Opcodes) + §4.12.7 (Standalone
// ACK timing). These opcodes and the protocol id ride under
// ProtocolHeader.ProtocolID == [SecureChannelProtocolID]; the bridge's
// receive pipeline uses them to fan out to PASE / CASE / MRP-ack
// handlers.
const (
	// SecureChannelProtocolID is the Matter "Secure Channel" protocol
	// identifier under which standalone ACKs, PASE, CASE and status
	// reports travel (Spec §4.4.1.4 Table 4 — Protocol IDs).
	SecureChannelProtocolID uint16 = 0x0000

	// SCOpcodeMsgCounterSyncReq / Rsp — counter-sync (group-only;
	// not used for unicast).
	SCOpcodeMsgCounterSyncReq SCOpcode = 0x00
	SCOpcodeMsgCounterSyncRsp SCOpcode = 0x01

	// StandaloneAckOpcode is the Secure Channel opcode that carries
	// nothing but an acknowledgement.
	StandaloneAckOpcode SCOpcode = 0x10

	// PBKDF param + PASE Spake2+ exchange opcodes (Spec §4.13).
	SCOpcodePBKDFParamRequest  SCOpcode = 0x20
	SCOpcodePBKDFParamResponse SCOpcode = 0x21
	SCOpcodePake1              SCOpcode = 0x22
	SCOpcodePake2              SCOpcode = 0x23
	SCOpcodePake3              SCOpcode = 0x24

	// CASE Sigma exchange opcodes (Spec §4.14).
	SCOpcodeSigma1       SCOpcode = 0x30
	SCOpcodeSigma2       SCOpcode = 0x31
	SCOpcodeSigma3       SCOpcode = 0x32
	SCOpcodeSigma2Resume SCOpcode = 0x33

	// StatusReport carries protocol-level errors / warnings outside
	// the IM status surface (Spec §4.10.4).
	SCOpcodeStatusReport SCOpcode = 0x40

	// SCOpcodeIcdCheckIn is the ICD Check-In message an intermittently
	// connected device sends unsecured and unreliably to a registered
	// client (Spec §4.22.3; matter.js SecureMessageType.IcdCheckInMessage,
	// IcdCheckInSender.ts:64).
	SCOpcodeIcdCheckIn SCOpcode = 0x50

	// DefaultStandaloneAckDelay is the typical piggyback grace window
	// before a sender must emit a standalone ACK. Matter §4.12.7 leaves
	// the exact delay implementation-defined but recommends ~200 ms so
	// short interactive command bursts can ride a single packet. Drop
	// to 0 in tests for deterministic timing. It is matter.js's
	// STANDALONE_ACK_TIMEOUT (packages/protocol/src/protocol/MRP.ts:48,
	// 200 ms, at db91886c) and the one name of that delay: client/exchange
	// waits it for a piggyback too (#722).
	DefaultStandaloneAckDelay = 200 * time.Millisecond
)

// AckObligation captures the bookkeeping for one outstanding ACK that
// the local side owes a peer. The caller (typically the message
// dispatcher above MRP) drains due obligations via [AckTracker.Due]
// and builds a Secure-Channel StandaloneAck per Matter §4.12.7:
//
//   - ProtocolHeader.ProtocolID = [SecureChannelProtocolID]
//   - ProtocolHeader.Opcode     = [StandaloneAckOpcode]
//   - ProtocolHeader.HasAck     = true
//   - ProtocolHeader.AckCounter = AckCounter
//   - ProtocolHeader.ExchangeID = ExchangeID
//   - ProtocolHeader.Initiator  = Initiator (our own role on the exchange)
//   - ProtocolHeader.NeedsAck   = false (ACKs are never themselves Reliable)
//
// MRP itself stays protocol-shape-free; building the message bytes is
// the caller's job.
type AckObligation struct {
	// AckCounter is the message counter we must acknowledge.
	AckCounter datatype.MessageCounter
	// SessionID is the session the original Reliable message arrived
	// on. Exchange IDs are only unique per session (peers pick them
	// independently), so the obligation carries both halves of the key.
	SessionID datatype.SessionID
	// ExchangeID is the exchange the original Reliable message
	// belonged to. The standalone ACK rides the same exchange so the
	// peer's MRP layer correlates it with the in-flight message.
	ExchangeID datatype.ExchangeID
	// Initiator is true when the local side opened the exchange, so it
	// is the inverse of the flag on the message that created the
	// obligation. The emitted standalone ACK carries it verbatim: the
	// I flag always describes the sender's own role, and a peer drops
	// an ACK whose flag does not invert its own.
	Initiator bool
	// DueAt is the wall-clock time after which the obligation MUST be
	// emitted as a standalone ACK if it hasn't been piggybacked yet.
	DueAt time.Time
}

// ExchangeKey identifies an exchange scoped to its session AND to the
// local side's role on it. Exchange IDs are picked independently by
// every peer, so two concurrent controllers (or an old and a new CASE
// session of the same controller) can carry the same 16-bit exchange ID
// — matter.js treats an exchange whose session no longer matches as a
// different exchange (ExchangeManager.ts:340 invalidates the lookup when
// `exchange.session.id !== session.id`).
//
// Initiator is the same distinction matter.js encodes by ORing 0x10000
// into its exchange-index key (ExchangeManager.ts:138: "the exchangeID
// can be the same" for an exchange we initiated and one we received).
// Both kinds are live at once here: an ongoing subscription report runs
// on a bridge-opened exchange while the controller drives its own
// requests on peer-opened ones, and without the role in the key the two
// collide in a single obligation slot — one peer's reliable message
// then never gets its StandaloneAck and retransmits to its cap.
type ExchangeKey struct {
	SessionID  datatype.SessionID
	ExchangeID datatype.ExchangeID
	// Initiator is true when the LOCAL side opened the exchange. It
	// matches [AckObligation.Initiator], which the pump stamps onto the
	// standalone ACK it emits.
	Initiator bool
}

// AckTracker bookkeeps outstanding ACK obligations across exchanges.
// It is concurrency-safe and I/O-free; the message dispatcher pumps it
// via [Owe] / [Discharge] / [Due]. One obligation per (session,
// exchange, role) is pending at any time. An MRP ack acknowledges one
// message counter, not every earlier one, so an obligation displaced by
// a newer message's is not dropped: it is due at once, for the next
// [Due] to hand out as a standalone ack.
type AckTracker struct {
	// mu guards pending and displaced.
	mu      sync.Mutex
	pending map[ExchangeKey]AckObligation
	// displaced holds obligations a later [AckTracker.Owe] on the same
	// exchange replaced; [AckTracker.Due] returns them first, whatever
	// the time.
	displaced []AckObligation
	delay     time.Duration
}

// NewAckTracker returns a tracker with the given piggyback grace
// delay. Pass 0 in tests for deterministic "every Owe is immediately
// due" semantics; pass [DefaultStandaloneAckDelay] in production.
func NewAckTracker(delay time.Duration) *AckTracker {
	if delay < 0 {
		delay = 0
	}
	return &AckTracker{
		pending: make(map[ExchangeKey]AckObligation),
		delay:   delay,
	}
}

// Owe records an obligation to ACK ackCounter on the (session,
// exchange) pair. An obligation already pending for the same counter is
// kept with its DueAt, so a duplicate does not slide the deadline. One
// pending for a different counter is not covered by the new ack — an MRP
// ack names a single counter (chip ReliableMessageMgr.cpp:339-342
// CheckAndRemRetransTable, matter.js MessageExchange.ts:521-526 at db021da0
// compares `ackedMessageId !== sentMessageIdToAck`) — so it is made due at
// once for the next [AckTracker.Due] to emit as a standalone ack, and the
// new counter becomes the pending one. Mirrors chip
// ReliableMessageContext.cpp:158-171 ("forcing tx of solitary ack") and
// matter.js MessageExchange.ts:555-559 at db021da0, which send the
// pending ack standalone before taking the new one.
func (t *AckTracker) Owe(ackCounter datatype.MessageCounter, sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, now time.Time) {
	key := ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, ok := t.pending[key]
	if ok && prev.AckCounter == ackCounter {
		return
	}
	if ok {
		prev.DueAt = time.Time{}
		t.displaced = append(t.displaced, prev)
	}
	t.pending[key] = AckObligation{
		AckCounter: ackCounter,
		SessionID:  sessionID,
		ExchangeID: exchangeID,
		Initiator:  initiator,
		DueAt:      now.Add(t.delay),
	}
}

// Discharge removes the pending obligation for the (session, exchange,
// role) triple. Returns true when an obligation existed (so the caller
// can decide whether to skip a redundant standalone-ACK emission).
// Called by the dispatcher when an outbound message piggybacks the ACK
// or when the exchange is torn down. initiator is the LOCAL side's role
// on the exchange — the same value [AckTracker.Owe] was given.
func (t *AckTracker) Discharge(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) bool {
	key := ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.pending[key]
	if !ok {
		return false
	}
	delete(t.pending, key)
	return true
}

// LookupAndDischarge returns the latest pending ack-counter for the
// (session, exchange) pair and clears the obligation in one atomic
// step. Returns (counter, true) when an obligation existed;
// (0, false) otherwise.
//
// Used by reply-construction paths that want to piggyback the most
// recent inbound counter — not just the trigger message's. The
// Subscribe-Initial flow registers an obligation on the
// SubscribeRequest counter, but chip-tool's commissioner then sends
// an IM:StatusResponse acking the initial-report mid-flow; the
// follow-up SubscribeResponse SHOULD piggyback the StatusResponse
// counter rather than the stale SubscribeRequest counter, otherwise
// chip-tool's ReliableMessaging drops the reply with
// `Dropping message without piggyback ack when we are waiting for
// an ack` and the subscription times out.
func (t *AckTracker) LookupAndDischarge(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) (datatype.MessageCounter, bool) {
	key := ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	t.mu.Lock()
	defer t.mu.Unlock()
	obl, ok := t.pending[key]
	if !ok {
		return 0, false
	}
	delete(t.pending, key)
	return obl.AckCounter, true
}

// ExpediteDue makes the pending obligation for the (session, exchange)
// pair immediately due, so the next pump pass emits its StandaloneAck
// without waiting out the piggyback grace window. Used on authentic
// duplicates: the peer is retransmitting precisely because it never
// saw an ack, so delaying the fresh ack by the grace window invites
// further retransmits. Mirrors matter.js MessageExchange.ts:428-433
// (duplicate + requiresAck → sendStandaloneAckForMessage immediately).
// Returns whether an obligation existed.
func (t *AckTracker) ExpediteDue(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) bool {
	key := ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	t.mu.Lock()
	defer t.mu.Unlock()
	obl, ok := t.pending[key]
	if !ok {
		return false
	}
	obl.DueAt = time.Time{}
	t.pending[key] = obl
	return true
}

// Owes reports whether an obligation is pending for the (session,
// exchange, role) triple — a displaced one handed out by [AckTracker.Due]
// leaves the newer one it gave way to pending.
func (t *AckTracker) Owes(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.pending[ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}]
	return ok
}

// Pending reports the count of in-flight obligations, displaced ones
// awaiting their standalone ack included.
func (t *AckTracker) Pending() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending) + len(t.displaced)
}

// Due returns every obligation whose DueAt has elapsed and removes
// them from the tracker. The caller is expected to emit a standalone
// ACK for each (see [AckObligation] doc for the message shape). The
// order of the returned slice is unspecified — callers that need
// stability sort by ExchangeID themselves.
func (t *AckTracker) Due(now time.Time) []AckObligation {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pending) == 0 && len(t.displaced) == 0 {
		return nil
	}
	out := t.displaced
	t.displaced = nil
	for id, obl := range t.pending {
		if now.Before(obl.DueAt) {
			continue
		}
		out = append(out, obl)
		delete(t.pending, id)
	}
	return out
}
