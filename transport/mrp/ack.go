// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mrp

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// Secure Channel protocol constants per Matter Core Spec §4.11.1
// Table 16 (Secure Channel Protocol Opcodes) + §4.12.7.1 (Standalone
// ACK timing). These opcodes and the protocol id ride under
// ProtocolHeader.ProtocolID == [SecureChannelProtocolID]; the bridge's
// receive pipeline uses them to fan out to PASE / CASE / MRP-ack
// handlers.
const (
	// SecureChannelProtocolID is the Matter "Secure Channel" protocol
	// identifier under which standalone ACKs, PASE, CASE and status
	// reports travel (Spec §4.4.3.4 — Protocol IDs).
	SecureChannelProtocolID uint16 = 0x0000

	// SCOpcodeMsgCounterSyncReq / Rsp — counter-sync (group-only;
	// not used for unicast).
	SCOpcodeMsgCounterSyncReq SCOpcode = 0x00
	SCOpcodeMsgCounterSyncRsp SCOpcode = 0x01

	// StandaloneAckOpcode is the Secure Channel opcode that carries
	// nothing but an acknowledgement.
	StandaloneAckOpcode SCOpcode = 0x10

	// PBKDF param + PASE Spake2+ exchange opcodes (Spec §4.14.1).
	SCOpcodePBKDFParamRequest  SCOpcode = 0x20
	SCOpcodePBKDFParamResponse SCOpcode = 0x21
	SCOpcodePake1              SCOpcode = 0x22
	SCOpcodePake2              SCOpcode = 0x23
	SCOpcodePake3              SCOpcode = 0x24

	// CASE Sigma exchange opcodes (Spec §4.14.2.3).
	SCOpcodeSigma1       SCOpcode = 0x30
	SCOpcodeSigma2       SCOpcode = 0x31
	SCOpcodeSigma3       SCOpcode = 0x32
	SCOpcodeSigma2Resume SCOpcode = 0x33

	// StatusReport carries protocol-level errors / warnings outside
	// the IM status surface (Spec §4.11.1.2).
	SCOpcodeStatusReport SCOpcode = 0x40

	// SCOpcodeIcdCheckIn is the ICD Check-In message an intermittently
	// connected device sends unsecured and unreliably to a registered
	// client (Spec §4.22; matter.js SecureMessageType.IcdCheckInMessage,
	// IcdCheckInSender.ts:64).
	SCOpcodeIcdCheckIn SCOpcode = 0x50

	// DefaultStandaloneAckDelay is the typical piggyback grace window
	// before a sender must emit a standalone ACK. Matter §4.12.8 leaves
	// the exact delay implementation-defined but recommends ~200 ms so
	// short interactive command bursts can ride a single packet. Drop
	// to 0 in tests for deterministic timing. It is matter.js's
	// STANDALONE_ACK_TIMEOUT (packages/protocol/src/protocol/MRP.ts:48,
	// 200 ms, at effbe2151) and the one name of that delay: client/exchange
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
	// DueAt is the wall-clock time after which the obligation must be
	// emitted as a standalone ACK if it hasn't been piggybacked yet.
	DueAt time.Time
}

// ExchangeKey identifies an exchange scoped to its session AND to the
// local side's role on it. Exchange IDs are picked independently by
// every peer, so two concurrent controllers (or an old and a new CASE
// session of the same controller) can carry the same 16-bit exchange ID
// — matter.js keeps one exchange map per session and looks an exchange up
// inside the map of its message's session (ExchangeManager.ts:397-400 at
// effbe2151).
//
// Initiator is the same distinction matter.js encodes by ORing 0x10000
// into its exchange-index key (ExchangeManager.ts:171, :397-399 at
// effbe2151): an exchange we initiated and one we received can share an id.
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

// Owe records an obligation to ACK ackCounter on the exchange key. An
// obligation already pending for the same counter is
// kept with its DueAt, so a duplicate does not slide the deadline. One
// pending for a different counter is not covered by the new ack — an MRP
// ack names a single counter (chip ReliableMessageMgr.cpp:339-342
// CheckAndRemRetransTable, matter.js MessageExchange.ts:534-539 at effbe2151
// compares `ackedMessageId !== sentMessageIdToAck`) — so it is made due at
// once for the next [AckTracker.Due] to emit as a standalone ack, and the
// new counter becomes the pending one. Mirrors chip
// ReliableMessageContext.cpp:158-171 ("forcing tx of solitary ack") and
// matter.js MessageExchange.ts:568-572 at effbe2151, which send the
// pending ack standalone before taking the new one.
func (t *AckTracker) Owe(key ExchangeKey, ackCounter datatype.MessageCounter, now time.Time) {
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
		SessionID:  key.SessionID,
		ExchangeID: key.ExchangeID,
		Initiator:  key.Initiator,
		DueAt:      now.Add(t.delay),
	}
}

// Discharge removes the pending obligation for the exchange key and
// returns the ack counter it held, in one atomic step: (counter, true)
// when an obligation existed, (0, false) otherwise. key.Initiator is the
// LOCAL side's role on the exchange — the same value [AckTracker.Owe] was
// given. An obligation a newer one displaced is not pending any more and
// stays with [AckTracker.Due].
//
// Called when an outbound message piggybacks the ACK, when the exchange
// is torn down, and by reply-construction paths that want to piggyback
// the most recent inbound counter — not just the trigger message's. The
// Subscribe-Initial flow registers an obligation on the
// SubscribeRequest counter, but chip-tool's commissioner then sends
// an IM:StatusResponse acking the initial-report mid-flow; the
// follow-up SubscribeResponse should piggyback the StatusResponse
// counter rather than the stale SubscribeRequest counter, otherwise
// chip-tool's ReliableMessaging drops the reply with
// `Dropping message without piggyback ack when we are waiting for
// an ack` and the subscription times out.
func (t *AckTracker) Discharge(key ExchangeKey) (datatype.MessageCounter, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	obl, ok := t.pending[key]
	if !ok {
		return 0, false
	}
	delete(t.pending, key)
	return obl.AckCounter, true
}

// ExpediteDue makes the pending obligation for the exchange key
// immediately due, so the next pump pass emits its StandaloneAck
// without waiting out the piggyback grace window. Used on authentic
// duplicates: the peer is retransmitting precisely because it never
// saw an ack, so delaying the fresh ack by the grace window invites
// further retransmits. Mirrors matter.js
// packages/protocol/src/protocol/MessageExchange.ts:514-523 at effbe2151
// (duplicate + requiresAck → sendStandaloneAckForMessage without delay,
// :520, unless #kickRetransmissionForLiveness re-sent the pending
// message, :519 — the caller's part, Bridge.kickForLiveness in bridge).
// Returns whether an obligation existed.
func (t *AckTracker) ExpediteDue(key ExchangeKey) bool {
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

// Owes reports whether an obligation is pending for the exchange key —
// a displaced one handed out by [AckTracker.Due]
// leaves the newer one it gave way to pending.
func (t *AckTracker) Owes(key ExchangeKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.pending[key]
	return ok
}

// Pending reports the count of in-flight obligations, displaced ones
// awaiting their standalone ack included.
func (t *AckTracker) Pending() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending) + len(t.displaced)
}

// NextDue is when [AckTracker.Due] has an obligation to hand out: the zero
// time for one due at once; false when none is owed.
func (t *AckTracker) NextDue() (at time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.displaced) > 0 {
		return time.Time{}, true
	}
	for _, obl := range t.pending {
		if !ok || obl.DueAt.Before(at) {
			at, ok = obl.DueAt, true
		}
	}
	return at, ok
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
