// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/restticker"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// ackPumpInterval is how often the pump goroutine polls the
// AckTracker for due obligations. Roughly one quarter of
// [mrp.DefaultStandaloneAckDelay] so a max-delayed obligation fires
// no more than ~50 ms past its deadline. Lower bound on the deadline
// is the receive-loop's handler latency (sub-millisecond), so this
// is the operationally-relevant precision.
const ackPumpInterval = 50 * time.Millisecond

// pumpStopGrace is the bounded budget [Bridge.Stop] hands to the ACK
// pump goroutine to unwind once its context is cancelled. The pump
// blocks at most one [ackPumpInterval] inside its select; we add a
// generous safety margin for race-detector overhead. Independent of
// the caller-supplied ctx so a slow serve-loop teardown doesn't
// starve the pump's exit path.
const pumpStopGrace = 500 * time.Millisecond

// AttachAckTracker wires the [mrp.AckTracker] that holds the
// acknowledgements this node owes for the reliable messages it received,
// and the pump that sends a StandaloneAck for each one no reply carried.
// A pump goroutine spawns from [Bridge.Start] when this method has been
// called; without it the bridge falls back to noop ACK handling (useful
// for tests that do not need ACK emission).
//
// The tracker is not told of a peer's acknowledgement: a peer's
// acknowledgement of this node's message stops that message's
// retransmissions (the outbound
// reliability tracker, receive.go) and fulfils none of the
// acknowledgements this node owes — those end only with an
// acknowledgement this node sends. matter.js keeps the two apart: an
// acknowledgement the message carries stops the exchange's
// retransmission (packages/protocol/src/protocol/MessageExchange.ts:549-555
// at effbe2151), and a message that requires one is acknowledged in any
// case (:566-573). Wired as the AckHandler port before (removed, review
// #58), a failure StatusReport that ended a handshake and acknowledged the
// node's last reply was never acknowledged (review II, phase 3).
//
// [Bridge.Start] requires a tracker ([ErrAckTrackerMissing]) and fixes
// it: from Start on the call returns [ErrRequiredPortFixed] and changes
// nothing.
func (b *Bridge) AttachAckTracker(t *mrp.AckTracker) error {
	b.mu.Lock()
	if b.requiredPortFixedLocked() {
		b.mu.Unlock()
		return ErrRequiredPortFixed
	}
	b.ackTracker = t
	if b.outboundReliable == nil {
		b.outboundReliable = newOutboundReliableTracker(b.outboundBaseInterval, b.clk())
		b.outboundReliable.wake = b.wakeAckPump
		b.outboundReliable.evicted = b.unsecuredEntryEvicted
		b.outboundReliable.secureEvicted = b.secureEntryEvicted
		b.outboundReliable.fixedBackoff.Store(b.icd.fixedBackoff.Load())
	}
	b.mu.Unlock()
	return nil
}

// unsecuredEntryEvicted is the outbound tracker's report of an
// unsecured-session message that lost its place — and with it its
// retransmissions, nothing else — to a newer one ([unsecuredEntryLimit]).
// Sixteen handshake messages waiting for an acknowledgement at once is not
// what a home's controllers produce; a line of this kind per datagram is
// what a flood of handshake openers looks like.
func (b *Bridge) unsecuredEntryEvicted(exchangeID datatype.ExchangeID, counter datatype.MessageCounter) {
	b.logger.Warn("matter.tx.reliable.unsecured_evicted",
		slog.Int("exchange_id", int(exchangeID)),
		slog.Uint64("counter", uint64(counter)),
		slog.Int("max", unsecuredEntryLimit))
}

// secureEntryEvicted is the outbound tracker's report of a secure-session
// message that lost its retransmissions ([secureExchangeLimit]): to a newer
// message of its exchange, which an exchange that waits for one
// acknowledgement at a time does not produce, or to a newer exchange past
// thirty of the session's — what a peer that never acknowledges looks like.
func (b *Bridge) secureEntryEvicted(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, counter datatype.MessageCounter, superseded bool) {
	level := slog.LevelWarn
	if superseded {
		level = slog.LevelDebug
	}
	b.logger.Log(context.Background(), level, "matter.tx.reliable.secure_evicted",
		slog.Int("session_id", int(sessionID)),
		slog.Int("exchange_id", int(exchangeID)),
		slog.Uint64("counter", uint64(counter)),
		slog.Bool("superseded", superseded),
		slog.Int("max", secureExchangeLimit))
}

// outboundBaseInterval resolves the peer-appropriate MRP base
// interval for an outbound retransmission on sessionID. Delegates to
// the session lookup's optional
// [SessionRetransmitIntervalResolver] capability; a lookup without
// the capability or an unknown session returns 0 and the tracker falls
// back to the spec idle default. A responder's handshake reply on session
// 0 does not come here: it carries the initiator's own timing
// ([outboundReliableTracker.trackUnsecured]); the bridge's own handshakes
// as initiator stay on the idle default, as matter.js assumes an idle
// peer for them (UnsecuredSession.ts:36 at effbe2151).
func (b *Bridge) outboundBaseInterval(sessionID datatype.SessionID, now time.Time) time.Duration {
	b.mu.RLock()
	sessions := b.sessions
	b.mu.RUnlock()
	if r, ok := sessions.(SessionRetransmitIntervalResolver); ok {
		if d, ok := r.RetransmitBaseInterval(sessionID, now); ok && d > 0 {
			return d
		}
	}
	return 0
}

// exchangeReplyTarget captures the per-exchange routing state the
// ack pump needs to ship a StandaloneAck back to a peer. Beyond the
// UDP address, we remember the peer's SourceNodeID so the synthesised
// reply can echo it as DestNodeID — chip-tool's commissioner sets
// HasSourceNodeID on inbound PASE traffic and rejects unsecured
// replies that don't echo the value (Matter §4.13.2.1). Same constraint
// as [Bridge.sendReply].
type exchangeReplyTarget struct {
	src                 net.Addr
	hasPeerSourceNodeID bool
	peerSourceNodeID    datatype.NodeID
	// hasPeerDestNodeID / peerDestNodeID is the node id the peer
	// addressed us by on an unsecured message — the responder's
	// messages of a CASE the bridge initiated carry only a destination
	// (bridge/case_initiator.go). An ack to such a message names that
	// id as our source: an unsecured message carries exactly one of
	// the two node ids (matter.js MessageCodec.ts:236-241 at effbe2151,
	// "The CHIP SDK drops these too").
	hasPeerDestNodeID bool
	peerDestNodeID    datatype.NodeID
	// sessionID is the SessionID of the inbound message that owed the
	// ACK. 0 means "unsecured" (PASE pre-fabric); non-zero means the
	// synthesised StandaloneAck must encrypt under that session.
	sessionID datatype.SessionID
	// owedCounter is the message counter of the latest obligation
	// recorded with this route.
	owedCounter datatype.MessageCounter
	// displaced reports that an obligation of the exchange was displaced
	// by a newer one ([mrp.AckTracker.Owe]) and waits for the pump's next
	// pass, which routes its standalone ack by this entry: a piggyback of
	// the newer counter must not release the route. The pump clears it
	// when it takes the displaced obligation ([Bridge.emitDueAcks]).
	displaced bool
}

// initiator is the node id of the initiator of the unsecured exchange the
// route belongs to, as [handshakeKeyOf] reads it off the message: the
// destination node id it named, else its source node id.
func (t exchangeReplyTarget) initiator() datatype.NodeID {
	switch {
	case t.hasPeerDestNodeID:
		return t.peerDestNodeID
	case t.hasPeerSourceNodeID:
		return t.peerSourceNodeID
	}
	return 0
}

// owedInboundAck registers an obligation for an inbound Reliable
// message. Caller is the receive pipeline; src plus the peer's
// SourceNodeID (when set) are captured per exchange-id so the pump
// can route the synthesised StandaloneAck back to the right peer with
// a header chip-tool's commissioner accepts.
//
// No-op when the bridge has no tracker wired — the receive pipeline
// then degrades to "no MRP". Peers retransmit until their max-retry
// cap, which is fine for unit tests but burns bandwidth in
// production; daemons should always wire a tracker.
func (b *Bridge) owedInboundAck(src net.Addr, hdr *message.Header, proto message.ProtocolHeader) {
	// Over a reliable connection the R flag is ignored and no
	// acknowledgement is owed (matter.js MessageExchange.ts:492-496 at
	// effbe2151; transport/mrp UsesMRP).
	if !routeUsesMRP(src) {
		return
	}
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return
	}
	// The route and the obligation are recorded in one step, so a release
	// of the route sees both or neither (exchangeRouting.ackRouteMu).
	//
	// Keyed on (session, exchange, our role): exchange IDs are only
	// unique per session AND per side, so two controllers sharing an
	// exchange ID — or a peer-opened exchange colliding with a
	// bridge-opened one — must not overwrite each other's reply
	// route. Mirrors matter.js ExchangeManager.ts:400 at effbe2151
	// (session-scoped resolution, `this.#exchanges.get(session)?.get(exchangeIndex)`)
	// and :397-399, :171 (role folded into the exchange key, `exchangeId | 0x10000`).
	key := mrp.ExchangeKey{SessionID: hdr.SessionID, ExchangeID: proto.ExchangeID, Initiator: !proto.Initiator}
	b.routing.ackRouteMu.Lock()
	if !isNilRoute(src) {
		target := exchangeReplyTarget{
			src:                 src,
			hasPeerSourceNodeID: hdr.HasSourceNodeID,
			peerSourceNodeID:    datatype.NodeID(hdr.SourceNodeID),
			hasPeerDestNodeID:   hdr.DestSize == message.DestNodeID,
			peerDestNodeID:      datatype.NodeID(hdr.DestNodeID),
			sessionID:           hdr.SessionID,
			owedCounter:         hdr.MessageCounter,
		}
		// An obligation still pending for another counter is displaced by
		// this one and keeps needing the route until the pump took it.
		displaced := false
		if prev, ok := b.replyRoute(key); ok {
			owes := tracker.Owes(key)
			if hdr.SessionID == 0 && prev.initiator() != target.initiator() && (prev.displaced || owes) {
				// The unsecured session's exchange ids are each
				// initiator's own: another initiator's message on an
				// exchange whose route still serves the first one's
				// acknowledgement neither takes that route nor displaces
				// that obligation. Its own acknowledgement goes to it at
				// once. matter.js keeps each initiator's exchanges in its
				// own unsecured session (ExchangeManager.ts:307-311 and
				// :400 at effbe2151); review II, R2-P3-lan-dev-07.
				b.routing.ackRouteMu.Unlock()
				b.emitStandaloneAck(mrp.AckObligation{
					AckCounter: hdr.MessageCounter,
					ExchangeID: proto.ExchangeID,
					Initiator:  !proto.Initiator,
				}, target)
				return
			}
			displaced = prev.displaced || (prev.owedCounter != hdr.MessageCounter && owes)
		}
		target.displaced = displaced
		b.routing.exchangeSrcs.Store(key, target)
	}
	// [mrp.AckObligation.Initiator] records OUR role on the exchange,
	// which is the inverse of the inbound message's flag: a peer-opened
	// exchange (proto.Initiator=true) makes us the responder, and a
	// message arriving with Initiator=false is the peer responding on an
	// exchange we opened — the ongoing-subscription case, where the
	// controller's IM StatusResponse answers a report we initiated. The
	// pump stamps the flag verbatim, and a StandaloneAck that does not
	// invert the peer's flag is discarded as unsolicited (chip
	// src/messaging/ExchangeContext.cpp:384 at 043d5633; matter.js states the
	// role rule at packages/protocol/src/protocol/MessageExchange.ts:218-233
	// at effbe2151), leaving the peer to retransmit until its cap fires.
	tracker.Owe(key, hdr.MessageCounter, b.clk().Now())
	b.routing.ackRouteMu.Unlock()
	b.wakeAckPump()
}

// replyRoute returns the reply route recorded for key.
func (b *Bridge) replyRoute(key mrp.ExchangeKey) (exchangeReplyTarget, bool) {
	raw, ok := b.routing.exchangeSrcs.Load(key)
	if !ok {
		return exchangeReplyTarget{}, false
	}
	target, ok := raw.(exchangeReplyTarget)
	return target, ok
}

// releaseReplyRouteLocked drops the reply route of an exchange once
// nothing needs it: no obligation is pending on the exchange and none that
// a newer one displaced waits for the pump. The caller holds
// exchangeRouting.ackRouteMu, so an arriving obligation is either seen
// whole or stores its route afterwards.
func (b *Bridge) releaseReplyRouteLocked(tracker *mrp.AckTracker, key mrp.ExchangeKey) {
	if tracker.Owes(key) {
		return
	}
	if target, ok := b.replyRoute(key); ok && target.displaced {
		return
	}
	b.routing.exchangeSrcs.Delete(key)
}

// refreshAckCounter rewrites requestHdr.MessageCounter to the latest
// pending inbound ack-counter for exchangeID, so a subsequent
// sendReplyReliable's `AckCounter: requestHdr.MessageCounter`
// piggybacks the most-recent peer-sent counter rather than the
// stale original-request counter. Atomically discharges the
// obligation so the ack pump does not also emit a StandaloneAck for
// the same counter — the chunk we are about to send carries it.
//
// Needed on every mid-stream chunk in a multi-chunk ReportData burst
// (Subscribe-Initial AND chunked Read-Response): after the peer
// IM:StatusResponse-acks chunk N, chunk N+1 must piggyback that
// StatusResponse counter, otherwise python-matter-server drops the
// chunk with "Dropping message without piggyback ack when we are
// waiting for an ack" (connectedhomeip src/messaging/ExchangeContext.cpp:593
// at 043d5633) and the commissioning interview times out after 5
// retries.
//
// Mirrors the SubscribeResponse fix in subscribe.go's send-response
// branch but generalises it for every chunk in the burst. No-op when
// the tracker is not wired (test paths) or when no obligation exists
// (e.g. before the peer has acked any chunk yet).
func (b *Bridge) refreshAckCounter(requestHdr *message.Header, exchangeID datatype.ExchangeID, initiator bool) {
	if counter, ok := b.takeOwedAck(requestHdr.SessionID, exchangeID, initiator); ok {
		requestHdr.MessageCounter = counter
	}
}

// takeOwedAck returns the ack counter the bridge owes on the (session,
// exchange, role) triple and discharges the obligation, for a message
// that is about to piggyback it ([mrp.AckTracker.Discharge]).
// The exchange's reply route goes with the obligation — it exists for
// the pump's standalone ack and nothing is owed any more — unless a
// newer obligation arrived in between, or an older one this one displaced
// still waits for the pump: both are routed by it
// ([Bridge.releaseReplyRouteLocked]). A later reliable message on the
// exchange stores the route again ([Bridge.owedInboundAck]). (0, false)
// when nothing is owed or no tracker is wired.
//
// Before, only [Bridge.dischargeOwedAck] and the pump released the
// route: every path that took the ack here left it behind until its
// session was evicted (review II, W1-conc-08).
func (b *Bridge) takeOwedAck(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) (datatype.MessageCounter, bool) {
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return 0, false
	}
	b.routing.ackRouteMu.Lock()
	defer b.routing.ackRouteMu.Unlock()
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	counter, ok := tracker.Discharge(key)
	b.releaseReplyRouteLocked(tracker, key)
	return counter, ok
}

// dischargeOwedAck cancels an obligation because the bridge just
// piggybacked an ACK on an outbound reply for the same (session,
// exchange). Caller invokes this from the IM / SC handler paths
// immediately after [Bridge.sendReply] succeeds.
//
// Safe to call when no obligation exists for the pair — the tracker
// silently no-ops.
func (b *Bridge) dischargeOwedAck(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) {
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return
	}
	b.routing.ackRouteMu.Lock()
	defer b.routing.ackRouteMu.Unlock()
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	tracker.Discharge(key)
	b.releaseReplyRouteLocked(tracker, key)
}

// dischargeOwedHandshakeAck is [Bridge.dischargeOwedAck] for a handshake
// reply on the unsecured session: the obligation of the exchange is
// discharged only when its route belongs to the handshake's initiator, so
// a reply to one initiator does not take the acknowledgement another
// initiator is owed on the same exchange id ([Bridge.owedInboundAck]).
func (b *Bridge) dischargeOwedHandshakeAck(key HandshakeKey, initiator bool) {
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return
	}
	route := mrp.ExchangeKey{SessionID: 0, ExchangeID: key.ExchangeID, Initiator: initiator}
	b.routing.ackRouteMu.Lock()
	defer b.routing.ackRouteMu.Unlock()
	if target, ok := b.replyRoute(route); ok && target.initiator() != key.InitiatorNodeID {
		return
	}
	tracker.Discharge(route)
	b.releaseReplyRouteLocked(tracker, route)
}

// dischargeOwedReplyAck discharges what the reply to requestHdr's message
// carried the acknowledgement of: [Bridge.dischargeOwedHandshakeAck] on the
// unsecured session, [Bridge.dischargeOwedAck] on a secure one.
func (b *Bridge) dischargeOwedReplyAck(requestHdr *message.Header, proto message.ProtocolHeader) {
	if requestHdr.SessionID == 0 {
		b.dischargeOwedHandshakeAck(handshakeKeyOf(requestHdr, proto.ExchangeID), !proto.Initiator)
		return
	}
	b.dischargeOwedAck(requestHdr.SessionID, proto.ExchangeID, !proto.Initiator)
}

// expediteDuplicateAck rewrites the just-registered obligation for a
// duplicate to due-now so the caller's immediate pump pass emits the
// StandaloneAck without waiting out the piggyback grace window. No-op
// when no tracker is wired or no obligation exists.
func (b *Bridge) expediteDuplicateAck(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) {
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return
	}
	tracker.ExpediteDue(mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator})
	b.wakeAckPump()
}

// kickForLiveness runs the liveness kick for a duplicate the peer sent on
// a secure exchange ([outboundReliableTracker.kickForLiveness]) and
// reports whether it retransmitted the exchange's outstanding message. The
// peer's active interval and threshold are the session's
// ([Bridge.peerSchedule]), the defaults where it states none — as
// matter.js reads session.parameters
// (packages/protocol/src/protocol/MessageExchange.ts:615 at effbe2151).
// MRP runs over UDP only, so the retransmission goes out through the
// listener as the tracker's own do ([Bridge.tickOutboundReliable]).
func (b *Bridge) kickForLiveness(hdr *message.Header, proto message.ProtocolHeader) bool {
	if hdr.SessionID == 0 {
		return false
	}
	b.mu.RLock()
	listener := b.listener
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if listener == nil || tracker == nil {
		return false
	}
	_, active, threshold, _, ok := b.peerSchedule(hdr.SessionID)
	if !ok {
		active = mrp.SessionActiveIntervalDefault
	}
	if !ok || threshold <= 0 {
		threshold = mrp.SessionActiveThresholdDefault
	}
	kicked := tracker.kickForLiveness(hdr.SessionID, proto.ExchangeID, !proto.Initiator, hdr.MessageCounter, b.clk().Now(), active, threshold,
		func(dest net.Addr, datagram []byte) error { return sendVia(listener, dest, datagram) })
	if kicked {
		// The message has a new schedule, which may be the earlier one.
		b.wakeAckPump()
		b.countRetransmit(hdr.SessionID)
	}
	return kicked
}

// armStatusResponseWait registers a per-exchange rendezvous channel
// the caller can <-receive on to block until the peer's next
// IM:StatusResponse arrives on this exchange (Matter §10.2.3). Used by
// the Subscribe-Initial chunk-streaming loop in [bridge/subscribe.go]
// to synchronise with Apple's ReadClient between chunks — see
// [exchangeRouting.statusResponseWaits] for the full rationale. The caller
// MUST [Bridge.disarmStatusResponseWait] the same exchange on the
// exit path so a delayed StatusResponse cannot panic on a closed
// channel.
//
// Returns a freshly-allocated channel that receives the peer's answer
// ([statusAnswer]) and is then closed exactly once by
// [Bridge.signalStatusResponseRX] or
// [Bridge.signalUndecodableStatusResponseRX] when the StatusResponse
// lands; a receive that yields the zero value on a closed channel means
// the wait was disarmed without an answer. Keyed on (session, exchange) so
// a StatusResponse from another controller sharing the exchange ID
// cannot release this waiter.
func (b *Bridge) armStatusResponseWait(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) <-chan statusAnswer {
	ch := make(chan statusAnswer, 1)
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	if prev, loaded := b.routing.statusResponseWaits.Swap(key, ch); loaded {
		// Pathological: caller armed a second waiter on the same
		// exchange without disarming the first. Close the orphan
		// channel so a goroutine blocked on it unblocks (interpreting
		// the close as "moved on"); the new wait wins.
		if prevCh, ok := prev.(chan statusAnswer); ok {
			safeClose(prevCh)
		}
	}
	return ch
}

// disarmStatusResponseWait removes any pending rendezvous channel
// for the (session, exchange) pair. Safe to call when no wait is
// registered — no-op. Always paired with
// [Bridge.armStatusResponseWait] on the caller's exit path (success
// or timeout) so a late StatusResponse arrival cannot panic on a
// closed channel that a goroutine has already abandoned.
func (b *Bridge) disarmStatusResponseWait(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) {
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	if v, loaded := b.routing.statusResponseWaits.LoadAndDelete(key); loaded {
		if ch, ok := v.(chan statusAnswer); ok {
			safeClose(ch)
		}
	}
}

// signalStatusResponseRX is the IM-dispatcher hook into the wait
// machinery: when handleIMOpcode sees an inbound IM:StatusResponse
// for the (session, exchange) pair, it calls this so any goroutine
// inside the chunk-streaming loop unblocks and learns the status the
// peer answered with. Safe to call when no wait is registered — no-op.
// waited reports whether a waiter took the status: a chunk loop that
// sends the exchange's next message, which piggybacks the ack.
func (b *Bridge) signalStatusResponseRX(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, status contract.Status) (waited bool) {
	return b.signalStatusAnswer(sessionID, exchangeID, initiator, statusAnswer{status: status})
}

// signalUndecodableStatusResponseRX is [Bridge.signalStatusResponseRX] for
// a StatusResponse whose Status could not be decoded: the waiter learns
// that the peer answered, but not with a status it can act on (review
// II, R2-P6-wire-0503, owner decision 176; [errChunkAnswerUndecodable]).
func (b *Bridge) signalUndecodableStatusResponseRX(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool) (waited bool) {
	return b.signalStatusAnswer(sessionID, exchangeID, initiator, statusAnswer{status: contract.StatusFailure, undecodable: true})
}

// signalStatusAnswer hands answer to the wait armed on the exchange, if
// any, and reports whether one took it.
func (b *Bridge) signalStatusAnswer(sessionID datatype.SessionID, exchangeID datatype.ExchangeID, initiator bool, answer statusAnswer) (waited bool) {
	key := mrp.ExchangeKey{SessionID: sessionID, ExchangeID: exchangeID, Initiator: initiator}
	if v, loaded := b.routing.statusResponseWaits.LoadAndDelete(key); loaded {
		if ch, ok := v.(chan statusAnswer); ok {
			safeSendAndClose(ch, answer)
			return true
		}
	}
	return false
}

// statusAnswer is what a StatusResponse wait receives: the status the
// peer answered with, or, with undecodable, that its StatusResponse
// carried no Status this node could decode — status is then FAILURE, the
// value an earlier reader of the field took for it.
type statusAnswer struct {
	status      contract.Status
	undecodable bool
}

// safeSendAndClose hands status to the waiter and closes the channel,
// recovering from "send on closed channel" / "close of closed channel"
// panics. Belt-and-suspenders for the rendezvous channel lifecycle
// when arm/disarm/signal races.
func safeSendAndClose(ch chan statusAnswer, answer statusAnswer) {
	defer func() { _ = recover() }()
	select {
	case ch <- answer:
	default:
	}
	close(ch)
}

// safeClose closes a channel and recovers from "close of closed
// channel" / "close of nil channel" panics.
func safeClose(ch chan statusAnswer) {
	defer func() { _ = recover() }()
	close(ch)
}

// runAckPump is the goroutine that fires StandaloneAck datagrams for
// obligations that have not been piggybacked within the grace
// window AND retransmits reliable outbound messages whose
// MessageCounter has not been ACKed by the peer. Stops when ctx is
// cancelled.
func (b *Bridge) runAckPump(ctx context.Context) {
	b.mu.RLock()
	tracker := b.ackTracker
	outbound := b.outboundReliable
	b.mu.RUnlock()
	if tracker == nil {
		return
	}
	ticker := restticker.New(b.clk(), ackPumpInterval)
	b.ackPump.Store(ticker)
	defer func() {
		b.ackPump.CompareAndSwap(ticker, nil)
		ticker.Stop()
	}()
	work := inflight.Of(b.clk())
	for {
		// The pump rests until the first acknowledgement, retransmission or
		// sweep is due, and stops while there is none: an idle node does not
		// wake every ackPumpInterval, and a fake clock moves to its next real
		// deadline rather than in ackPumpInterval steps (brief FP2 §2).
		// matter.js arms a timer per exchange instead of polling — the ack
		// receipt timer and the retransmission timer
		// (packages/protocol/src/protocol/MessageExchange.ts:274, :810 at
		// effbe2151) — so its idle exchange layer holds no timer.
		seen := ticker.Wakes()
		due, ok := b.ackPumpDue(tracker, outbound, b.clk().Now())
		ticker.Rest(seen, due, ok)
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C():
			work.Enter(inflight.AckPump)
			b.ackPumpTick(tracker, outbound, now)
			work.Leave(inflight.AckPump)
		}
	}
}

// ackPumpDue is how long from now the pump has nothing to do; false with no
// acknowledgement owed, no reliable message awaiting its ack and no timed
// deadline left to sweep. A PASE claim that ends takes its pairing's replies
// with it, so its end counts while there are any. A producer records its work before it wakes the pump
// (wakeAckPump).
func (b *Bridge) ackPumpDue(tracker *mrp.AckTracker, outbound *outboundReliableTracker, now time.Time) (due time.Duration, ok bool) {
	due, ok = b.routing.nextTimedSweep(clock.MonotonicOf(b.clk()))
	earlier := func(at time.Time, has bool) {
		if d := at.Sub(now); has && (!ok || d < due) {
			due, ok = d, true
		}
	}
	earlier(tracker.NextDue())
	if outbound != nil {
		earlier(outbound.nextDue())
		// The end of a PASE claim ends what its pairing sent
		// (dropExpiredPaseReplies), and is no due time once that is gone.
		if key, end, held := b.sc.paseClaimEnd(); held && outbound.tracksUnsecuredBy(key, end) {
			earlier(end.Add(1), true) // the claim still holds at its end
		}
	}
	return due, ok
}

// wakeAckPump brings the pump's next tick within ackPumpInterval, in the
// producer's own call, not on the pump goroutine: the tick is armed whatever
// the scheduler does, on the system clock as on a fake one — a pump goroutine
// scheduled late would otherwise let a fake site clock pass an owed
// acknowledgement for a later deadline before the ticker existed.
func (b *Bridge) wakeAckPump() {
	if p := b.ackPump.Load(); p != nil {
		p.Wake()
	}
}

// ackPumpTick performs the work of one pump iteration and reports how many
// StandaloneAck datagrams it emitted. The trackers are parameters rather
// than fields read here so [Bridge.runAckPump] keeps resolving them once at
// pump start, while a caller that resolves them per call gets identical
// behaviour from the same code — the alternative, a second copy of this
// body for out-of-band callers, is exactly the copy that drifts.
func (b *Bridge) ackPumpTick(tracker *mrp.AckTracker, outbound *outboundReliableTracker, now time.Time) int {
	emitted := 0
	if tracker != nil {
		emitted = b.emitDueAcks(tracker, now)
	}
	if outbound != nil {
		b.tickOutboundReliable(outbound, now)
	}
	// A peer that abandons its timed interaction and then goes quiet never
	// reaches the registration-site sweep, so the pump owns the idle case.
	// Amortised to one Range per [timedSweepInterval], not one per tick.
	if n := b.routing.maybeSweepExpiredTimedDeadlines(now, clock.MonotonicOf(b.clk())); n > 0 {
		b.logger.Debug("matter.im.timed.deadlines_reclaimed",
			slog.Int("entries", n))
	}
	return emitted
}

// tickOutboundReliable drives one Tick of the outbound-reliable
// retransmit tracker, sending due datagrams via the bridge's
// listener and logging abandoned entries. Listener races with Stop
// fall through silently — the next tick (if any) re-checks.
//
// When a counter hits [mrp.MaxRetransmissions] the tracker reports
// `mrp.ErrMaxRetransmissionsReached`. A subscription report's message is
// one failed update of its subscription ([Bridge.noteReportUndelivered]),
// never peer loss; the first message of an OTA / BDX exchange this node
// opened is peer loss ([Bridge.handleInitiatedPeerLoss]).
func (b *Bridge) tickOutboundReliable(outbound *outboundReliableTracker, now time.Time) {
	b.mu.RLock()
	listener := b.listener
	b.mu.RUnlock()
	if listener == nil {
		return
	}
	b.dropExpiredPaseReplies(outbound, now)
	// A retransmission repeats a message its first send let through, and
	// MRP does not run over a connection (routeUsesMRP).
	results := outbound.Tick(now, func(dest net.Addr, datagram []byte) error {
		return sendVia(listener, dest, datagram)
	})
	var retransmitted []datatype.FabricIndex // the distinct fabrics of the re-sent sessions
	var gaveUpOn []datatype.SessionID        // the sessions of the messages given up
	defer func() {
		for _, sid := range gaveUpOn {
			b.recheckPASEClose(sid)
		}
	}()
	for _, r := range results {
		if r.Err == nil {
			// A retransmission sent.
			b.countRetransmit(r.SessionID)
			if r.SessionID != 0 {
				fabricIndex := b.resolveSessionFabric(r.SessionID)
				if fabricIndex != 0 && fabricIndex != endpointpkg.FabricIndexUnresolvable && !slices.Contains(retransmitted, fabricIndex) {
					retransmitted = append(retransmitted, fabricIndex)
				}
			}
			continue
		}
		givenUp := errors.Is(r.Err, mrp.ErrMaxRetransmissionsReached)
		if r.SessionID == 0 && (givenUp || errors.Is(r.Err, errUnsecuredEntryExpired)) {
			// A handshake reply given up, or dropped after
			// [unsecuredEntryLifetime]: a resumed session waiting for
			// its Success fails here, and a Sigma2's final wait begins
			// ([Bridge.unsecuredReplyGivenUp]).
			b.unsecuredReplyGivenUp(HandshakeKey{InitiatorNodeID: r.Initiator, ExchangeID: r.ExchangeID}, r.LastInterval)
			if r.Installed != 0 {
				b.closeUnacknowledgedResume(r.Installed)
			}
		}
		if givenUp {
			// The message's exchange closes with it: a revoked PASE
			// session waiting for it may be idle now (matter.js
			// MessageExchange.ts:995-1006 at effbe2151, the budget spent
			// while closing).
			gaveUpOn = append(gaveUpOn, r.SessionID)
			b.noteReportUndelivered(r.SessionID, r.ExchangeID, r.Counter)
			// Exchange ids are the initiator's: a message given up ends
			// the exchange of its role only; one tracked without a role
			// is looked for in both.
			if r.Role != exchangeResponder {
				b.handleInitiatedPeerLoss(r.SessionID, r.ExchangeID)
			}
			if r.Role != exchangeInitiator {
				b.failRespondedExchange(r.SessionID, r.ExchangeID)
			}
			continue
		}
		// What is left is a failed send or an unsecured-session entry
		// dropped after [unsecuredEntryLifetime]. Neither is told to
		// anybody else: the entry's handshake ends on its own clock — the
		// PASE slot's timeout, the CASE responder's reaper or record
		// (above), the context of a handshake this node opened.
		b.logger.Debug("matter.tx.reliable.retransmit",
			slog.Int("counter", int(r.Counter)),
			slog.Any("err", r.Err))
	}
	if len(retransmitted) > 0 {
		b.retransmissionBroadcast(retransmitted)
	}
}

// retransmissionBroadcast is matter.js's "retransmit" broadcast event: each
// retransmission on a secure session with a fabric triggers one broadcast
// of that fabric's operational advertisement, unless it is broadcasting
// already (packages/protocol/src/protocol/DeviceAdvertiser.ts:164-172,
// MdnsAdvertiser.ts:234-242 at effbe2151). fabrics are the
// distinct fabrics of one tick's re-sent sessions; each fabric's announced
// service takes the event once, a fabric without one is skipped.
// mdns.Noop's ServiceRetransmission is empty.
func (b *Bridge) retransmissionBroadcast(fabrics []datatype.FabricIndex) {
	b.mu.RLock()
	advertiser := b.advertiser
	b.mu.RUnlock()
	if advertiser == nil {
		return
	}
	for _, fabricIndex := range fabrics {
		if instance, ok := b.operationalInstanceFor(fabricIndex); ok {
			advertiser.ServiceRetransmission(instance, mdns.ServiceTypeOperational)
		}
	}
}

// runAckPumpOnce drains the tracker's Due(now) once and emits a
// StandaloneAck for each, returning the number emitted. The receive path
// calls it to send an ack that is due now — a duplicate's, a flush before
// a reply goes out — without waiting for the next pass of
// [Bridge.runAckPump]; it is the first of the pump tick's three steps, and
// bridgetest.AckPumpTick is the tests' entry to the whole tick
// (review #57).
func (b *Bridge) runAckPumpOnce(now time.Time) int {
	b.mu.RLock()
	tracker := b.ackTracker
	b.mu.RUnlock()
	if tracker == nil {
		return 0
	}
	return b.emitDueAcks(tracker, now)
}

// emitDueAcks is one pass of the pump over the tracker: a standalone ack
// for every obligation that is due, the displaced ones included. The
// obligations and the routes they go by are taken in one step
// (exchangeRouting.ackRouteMu): a route goes with the pass unless a newer
// obligation of its exchange is still pending — that one is emitted over
// it later — and the displaced mark goes with the obligations it stood
// for. Two displaced obligations of one exchange in the same pass are
// both routed; before, the first took the route with it.
func (b *Bridge) emitDueAcks(tracker *mrp.AckTracker, now time.Time) int {
	b.routing.ackRouteMu.Lock()
	due := tracker.Due(now)
	targets := make([]exchangeReplyTarget, len(due))
	routed := make([]bool, len(due))
	for i, obl := range due {
		key := mrp.ExchangeKey{SessionID: obl.SessionID, ExchangeID: obl.ExchangeID, Initiator: obl.Initiator}
		targets[i], routed[i] = b.replyRoute(key)
	}
	for i, obl := range due {
		if !routed[i] {
			continue
		}
		key := mrp.ExchangeKey{SessionID: obl.SessionID, ExchangeID: obl.ExchangeID, Initiator: obl.Initiator}
		if !tracker.Owes(key) {
			b.routing.exchangeSrcs.Delete(key)
			continue
		}
		if current, ok := b.replyRoute(key); ok && current.displaced {
			current.displaced = false
			b.routing.exchangeSrcs.Store(key, current)
		}
	}
	b.routing.ackRouteMu.Unlock()
	for i, obl := range due {
		if !routed[i] {
			b.logger.Debug("matter.tx.ack_pump.no_src",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Int("session_id", int(obl.SessionID)))
			continue
		}
		b.emitStandaloneAck(obl, targets[i])
	}
	return len(due)
}

// emitStandaloneAck synthesises a StandaloneAck datagram for obl and
// ships it via the bridge's listener to target, the reply route
// [Bridge.owedInboundAck] recorded for the exchange. An obligation
// without a route — added out-of-band (tests), or its session evicted —
// is logged and dropped by the caller.
func (b *Bridge) emitStandaloneAck(obl mrp.AckObligation, target exchangeReplyTarget) {
	if isNilRoute(target.src) {
		return
	}

	b.mu.RLock()
	listener := b.listener
	sessions := b.sessions
	b.mu.RUnlock()
	if listener == nil {
		return
	}

	proto := message.ProtocolHeader{
		Initiator:  obl.Initiator,
		HasAck:     true,
		AckCounter: obl.AckCounter,
		Opcode:     uint8(mrp.StandaloneAckOpcode),
		ExchangeID: obl.ExchangeID,
		ProtocolID: mrp.SecureChannelProtocolID,
	}
	hdr := message.Header{}
	// Echo the peer's SourceNodeID as our DestNodeID so chip-tool's
	// commissioner accepts the unsecured StandaloneAck (same rule as
	// [Bridge.sendReply], Matter §4.4.1.2). For peers that don't set
	// SourceNodeID the ack names the destination it addressed as our
	// source (exchangeReplyTarget). Skip on encrypted sessions —
	// chip-tool's secure-receive validator does not expect it there.
	if target.sessionID == 0 && target.hasPeerSourceNodeID {
		hdr.DestSize = message.DestNodeID
		hdr.DestNodeID = uint64(target.peerSourceNodeID)
	}
	if target.sessionID == 0 && !target.hasPeerSourceNodeID && target.hasPeerDestNodeID {
		// The peer addressed us by node id and named no source: the ack
		// goes out as that node, so it carries exactly one node id.
		hdr.HasSourceNodeID = true
		hdr.SourceNodeID = uint64(target.peerDestNodeID)
	}

	var datagram []byte
	if target.sessionID == 0 {
		// PASE pre-fabric — counter from the bridge's unsecured pool,
		// no encryption.
		hdr.SessionID = 0
		hdr.MessageCounter = b.nextUnsecuredCounter()
		body, err := payloadBytes(proto, nil)
		if err == nil {
			datagram, err = packetBytes(hdr, body)
		}
		if err != nil {
			b.logger.Warn("matter.tx.ack_pump.encode",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Any("err", err))
			return
		}
	} else {
		if sessions == nil {
			b.logger.Debug("matter.tx.ack_pump.no_sessions",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Int("session_id", int(target.sessionID)))
			return
		}
		sess, ok := sessions.Lookup(target.sessionID)
		if !ok {
			// Session torn down between OWE and emit (rare; usually
			// only on fabric removal). Drop the synthesised ACK — the
			// peer either reaches its retransmit cap or notices the
			// session vanish via its own keepalive.
			b.logger.Debug("matter.tx.ack_pump.session_gone",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Int("session_id", int(target.sessionID)))
			return
		}
		// Stamp the peer's view of the SessionID so their inbound
		// dispatcher resolves the right session — same rule as
		// [Bridge.sendReply] / [Bridge.sendUnsolicitedIM].
		if peerID := sess.PeerSessionID(); peerID != 0 {
			hdr.SessionID = peerID
		} else {
			hdr.SessionID = target.sessionID
		}
		body, err := payloadBytes(proto, nil)
		if err != nil {
			b.logger.Warn("matter.tx.ack_pump.encode",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Any("err", err))
			return
		}
		enc, err := b.encryptSecureOutbound(sess, target.sessionID, &hdr, body)
		if err != nil {
			b.logger.Warn("matter.tx.ack_pump.encrypt",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Int("session_id", int(target.sessionID)),
				slog.Any("err", err))
			return
		}
		datagram, err = packetBytes(hdr, enc.Ciphertext)
		if err != nil {
			b.logger.Warn("matter.tx.ack_pump.encode",
				slog.Int("exchange_id", int(obl.ExchangeID)),
				slog.Any("err", err))
			return
		}
	}

	if err := b.sendRouted(listener, target.src, target.sessionID, datagram); err != nil {
		b.logger.Warn("matter.tx.ack_pump.send",
			slog.Int("exchange_id", int(obl.ExchangeID)),
			slog.String("src", target.src.String()),
			slog.Any("err", err))
		return
	}
	b.logger.Debug("matter.tx.ack_pump.emitted",
		slog.Int("exchange_id", int(obl.ExchangeID)),
		slog.Int("ack_counter", int(obl.AckCounter)),
		slog.Int("session_id", int(target.sessionID)))
}
