// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"log/slog"
	"net"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// maxCaseHandshakes caps the CASE handshakes the responder holds state
// for at one time: the Sigma1 records of the router
// ([Bridge.markSigma1Replied]) and the adapters of a
// [PerExchangeCaseProvider]. Both are keyed by the initiator's
// unauthenticated node id and exchange id, so the key no longer bounds
// them (review II, R2-P3-dr-dev-03). Each handshake holds one unsecured
// duplicate window as long as it holds its record, so the bound is the
// windows' own, [maxUnsecuredWindows]; past it the oldest record and the
// least recently used adapter lose their place, as the unsecured session's
// oldest reliable message does ([unsecuredEntryLimit]).
const maxCaseHandshakes = maxUnsecuredWindows

// pasePairingTimeout bounds how long a single PASE handshake may hold
// the single-active-PASE claim. Mirrors matter.js PaseServer.ts:35 (at effbe2151)
// PASE_PAIRING_TIMEOUT (60 s) — an abandoned handshake (commissioner
// crashed between PBKDFParamRequest and Pake3) self-expires so pairing
// is not locked out for the rest of the window.
const pasePairingTimeout = 60 * time.Second

// paseClaim is the outcome of [Bridge.claimPase].
type paseClaim int

const (
	// paseClaimTaken: the slot was idle or its claim had run out; key
	// holds it now, for [pasePairingTimeout] from this request.
	paseClaimTaken paseClaim = iota
	// paseClaimBusy: another handshake holds the slot.
	paseClaimBusy
	// paseClaimRepeated: key holds the slot already — a further
	// PBKDFParamRequest of the handshake, not its retransmission (the
	// unsecured reception window drops that before dispatch).
	paseClaimRepeated
)

// claimPase attempts to claim the single-active-PASE slot for the
// handshake key, for a PBKDFParamRequest. The claim runs
// [pasePairingTimeout] from the request that took it and is not renewed: a
// further PBKDFParamRequest of the same handshake is reported as
// [paseClaimRepeated], which ends the pairing ([Bridge.endRepeatedPairing]),
// so whoever keeps asking cannot hold the slot past its time. A claim that
// ran out without its handshake ending
// counts one PASE failure when the slot is taken again — by anybody, the
// same initiator included — so twenty abandoned claims engage the lockout
// twenty failed passcode attempts engage ([Bridge.recordFailedAttempt]).
// matter.js runs the timer once per pairing (PaseServer.ts:129-138 at
// effbe2151), ignores every new exchange while it runs (:86-92), and counts
// every failed pairing it accepted against the open window (:98-120,
// DeviceCommissioner.ts:181-198, :251); review II,
// R2-P6-sec-0304.
//
// A claim taken begins the handshake's span (matter.pase, concept v16 §E),
// held with the claim; the span of a claim that ran out ends failed.
func (b *Bridge) claimPase(key HandshakeKey) paseClaim {
	var window uint64
	if w := b.gate.attemptWin(); w != nil {
		window, _ = w.windowGeneration()
	}
	claim, expired, held, old := b.sc.claimPase(key, b.clk().Now(), window)
	if claim != paseClaimTaken {
		return claim
	}
	old.end(errPASEExpired)
	if t := b.beginHandshakeTrace(contract.SpanPASE, "pase", contract.SpanEventPBKDFParamRequest); t != nil {
		if !b.sc.setPaseTrace(key, t, b.clk()) {
			t.end(errPASEEnded)
		}
	}
	if held {
		// The handshake that held the slot ran out and counts as a failed
		// pairing. What it sent is retransmitted no longer, whoever takes
		// the slot; the pump drops it at the claim's end already
		// ([Bridge.dropExpiredPaseReplies]), and this is for a claim taken
		// over before the pump's next tick. Outside the locks — the tracker
		// resolves a session's interval through the bridge.
		b.abandonHandshakeReplies(expired)
		if b.logger != nil {
			b.pairSignal(pairsignal.Event{Kind: pairsignal.PASEClaimExpired})
			b.logger.Info("matter.rx.sc.pase_claim_expired",
				slog.Int("exchange_id", int(expired.ExchangeID)),
				slog.Duration("timeout", pasePairingTimeout))
		}
		b.recordFailedAttempt(old.context(b.runValues()), attemptPASEPairing)
	}
	return paseClaimTaken
}

// dropExpiredPaseReplies drops the replies of the pairing whose claim ran
// out by now: the pairing is over ([Bridge.resolvePaseContinuation]), and
// what it sent goes with it, whether or not another takes the slot. The ACK
// pump asks before it retransmits. Mirrors matter.js
// packages/protocol/src/session/pase/PaseServer.ts:129-138 at effbe2151: the
// pairing timer closes the exchange with a TimeoutError, and a close with a
// cause stops the retransmission timer at once
// (packages/protocol/src/protocol/MessageExchange.ts:1187-1190, :1229).
//
// A pairing that ended before its claim ran out holds no claim: what a
// failing message left unacknowledged stays (owner decision 173).
func (b *Bridge) dropExpiredPaseReplies(tracker *outboundReliableTracker, now time.Time) {
	key, end, ok := b.sc.expiredPaseClaim(now)
	if !ok {
		return
	}
	if n := tracker.dropUnsecuredTrackedBy(key, end); n > 0 {
		b.logger.Debug("matter.tx.reliable.pase_expired",
			slog.Int("exchange_id", int(key.ExchangeID)),
			slog.Int("entries", n))
	}
}

// firstBusyOfClaim reports whether a PBKDFParamRequest refused as
// [paseClaimBusy] is the first of the current claim to reach the
// diagnostics ring, and marks it so: the ring records one busy event per
// claim, whatever the rate of the refused requests. R3-bound-3451.
func (b *Bridge) firstBusyOfClaim() bool {
	return b.sc.firstBusyOfClaim()
}

// endRepeatedPairing ends the PASE pairing after a further
// PBKDFParamRequest arrived on it: one PASE failure is counted, the claim is
// released, the handshake's replies are no longer retransmitted and its
// hold on a connection ends. The request is answered with a StatusReport
// InvalidParameter when the pairing's last reply was acknowledged, and only
// acknowledged while that reply still waits for its acknowledgement — as
// matter.js's cancelPairing sends its error unless the exchange's last
// message is unacknowledged (PaseServer.ts:107-108, :218 at effbe2151).
// matter.js's PASE server ignores a NEW exchange while a
// pairing runs (PaseServer.ts:86-92 at effbe2151), but a further
// PBKDFParamRequest on the accepted exchange reaches its typed read of the
// next message, is an unexpected message (SecureChannelMessenger.ts:95-98),
// the pairing's catch cancels the pairing (PaseServer.ts:102-108) and the
// failure is counted against the window (:118-120,
// DeviceCommissioner.ts:251); review II, R2-P6-sec-0304 (decision 65).
func (b *Bridge) endRepeatedPairing(src net.Addr, requestHdr *message.Header, proto message.ProtocolHeader) {
	key := handshakeKeyOf(requestHdr, proto.ExchangeID)
	b.logger.Info("matter.rx.sc.pase_request_repeated",
		slog.String("src", srcString(src)),
		slog.Int("exchange_id", int(key.ExchangeID)))
	// Unreported while the pairing's last reply waits for its
	// acknowledgement ([Bridge.sendHandshakeFailureReport]).
	body := secureChannelReport(mrp.GeneralStatusFailure, mrp.SecureChannelStatusInvalidParam)
	if err := b.sendHandshakeFailureReport(src, requestHdr, proto, body, handshakePeerTimingOf(nil, b.clk().Now())); err != nil {
		b.logger.Debug("matter.rx.sc.pase_request_repeated.status_report_send_failed", slog.Any("err", err))
	}
	t := b.sc.takePaseTrace(key)
	b.recordFailedAttempt(t.context(b.runValues()), attemptPASEPairing)
	t.end(errPASERepeated)
	b.releasePaseInFlight(key)
	b.releaseHandshake(src, key)
}

// paseHandshakeOfAnother reports whether the single-active-PASE slot is
// held, within [pasePairingTimeout], by a handshake other than key's.
func (b *Bridge) paseHandshakeOfAnother(key HandshakeKey) bool {
	return b.sc.paseClaimOfAnother(key, b.clk().Now())
}

// releasePaseInFlight clears the single-active-PASE claim held by the
// handshake key. A claim held by a DIFFERENT handshake — another exchange,
// or another initiator on the same exchange id — stays untouched. A span
// the claim still holds ends failed: an established handshake or a failed
// step ended it before ([Bridge.endPaseTrace]).
func (b *Bridge) releasePaseInFlight(key HandshakeKey) {
	b.sc.releasePase(key).end(errPASEEnded)
}

// markSigma1Replied records that we have produced a Sigma2 reply for
// `(key, hash)`. Returns true when an earlier Sigma1 arrival of the
// same handshake (initiator and exchange) with the SAME hash was
// already replied to — caller drops the duplicate. Returns false when
// the entry is fresh or the previous hash for the handshake differs
// (new Sigma1 round).
//
// Hash comparison ensures a Sigma1 retry after a state reset (e.g.
// Apple cancelled the first attempt and started a new one with a
// fresh ephemeral) is not mistaken for a replay.
//
// The record is made before the Sigma1 is judged, so concurrent copies of
// it are dropped; past [maxCaseHandshakes] records the oldest one loses
// its place only once the Sigma1 began a handshake
// ([Bridge.boundSigma1Records]), so a Sigma1 that begins nothing takes no
// handshake's place (review II, R2-P3-rr-dev-04). Until then the records
// exceed the bound by at most the Sigma1s being judged.
//
// The record of a handshake the router holds already — in progress or
// completed — stays while a Sigma1 of other bytes is judged: overRecord
// reports it, and the record is replaced only once that Sigma1 began a
// handshake ([Bridge.handleSigma1]). A Sigma1 that begins nothing ends no
// handshake: a completed one's record keeps a Sigma3 of it from a handler
// ([Bridge.dispatchSigma3]; review II, R2-P4-rr-sec-04, decision 284),
// and one in progress still takes its initiator's Sigma3 (R2-P4-fr-sec-03).
// The Sigma1 being judged is marked on the record, so its concurrent copies
// are dropped as those of a first Sigma1 are.
//
// A Sigma1 is held once across keys: bytes a record carries — answered, or
// being judged — under another key are a replay too. A Sigma1 travels in
// the clear and nothing in it binds it to the header's source node id or
// exchange id, so without this a node on the link that captured one could
// send it again under [maxCaseHandshakes] other keys, begin a handshake
// with each copy and take the place of every handshake in progress, the one
// it was captured from included. Copies of one initiator's Sigma1 arrive
// under its one key (Apple's multicast above) and stay a replay of that key
// (review II, R2-P6-sec-0301).
func (b *Bridge) markSigma1Replied(key HandshakeKey, hash [32]byte) (replay, overRecord bool) {
	return b.sc.markSigma1(key, hash)
}

// sigma1BeganHandshake follows a Sigma1 of hash that began a handshake on
// key: over the record of another handshake ([Bridge.markSigma1Replied]) its
// record is made now, replacing that one, whose deadline stops; otherwise
// [Bridge.markSigma1Replied] made it already. The record takes the adapter
// the Sigma1's own step ran on (adapter, nil for another handler) — its end
// acts on that one, never on what the provider answers then
// ([Bridge.endSigma1Record]) — and its deadline: the Sigma3 wait counted
// from the Sigma2's send, which over UDP first covers the Sigma2's whole
// time on the unsecured session ([unsecuredEntryLifetime]), so a Sigma2
// evicted from the retransmission table, which tells nothing, still ends
// the handshake ([scRouter.arm]). A deadline armed already
// — at the Sigma2's acknowledgement, which can overtake this — stays.
// Reports whether a record holds the handshake: none does when its record
// ended while the Sigma1 was judged, and the caller ends the handshake
// then ([Bridge.endUnrecordedHandshake]).
//
// Over the record of another handshake the new record takes t, the
// Sigma1's span, and the span of the handshake it replaces ends failed.
func (b *Bridge) sigma1BeganHandshake(key HandshakeKey, hash [32]byte, overRecord bool, adapter *CaseAdapter, overConn bool, t *handshakeTrace) bool {
	d := b.caseSigma3Wait(overConn)
	if !overConn {
		d += unsecuredEntryLifetime
	}
	held, replaced := b.sc.beganHandshake(b, key, hash, overRecord, adapter, overConn, d, t)
	replaced.end(errCASEReplaced)
	return held
}

// endUnrecordedHandshake ends a handshake a Sigma1 began on key whose
// record ended while the Sigma1 was judged — an eviction of the key's
// adapter that reached the record the Sigma1 had made — as an ended record
// ends one ([Bridge.endSigma1Record]): its hold and the replies it still
// retransmits go, and its adapter ends and leaves its provider, returning
// its staked id unless the handshake established its session (established).
// Without it an adapter its provider resolved after the eviction would
// stay, with no record to end it, until the reaper.
func (b *Bridge) endUnrecordedHandshake(key HandshakeKey, adapter *CaseAdapter, established bool) {
	b.releaseCASEHandshakeEverywhere(key)
	b.abandonHandshakeReplies(key)
	if adapter != nil {
		adapter.endHandshake(established)
	}
	b.sweepUnsecuredWindows()
}

// abortFabricHandshakes ends every CASE handshake this node answers whose
// responder resolved fabricIndex and that no Sigma3 completed yet: its
// record goes, what it still retransmits is dropped, and a provider's
// adapter leaves its provider and returns its staked id. A later Sigma3 of
// it is acknowledged and not answered ([Bridge.dropHandshakeNotBegun]).
// connectedhomeip aborts a pending establishment on the updated fabric
// (src/protocols/secure_channel/CASESession.h:149-153,
// CASESession.cpp:454-464 at 043d5633); matter.js has no listener that
// ends a handshake in flight: FabricManager.ts:430 at effbe2151 emits
// `replaced`, and its listeners are OperationalCredentialsServer.ts:597
// (the Fabrics attribute and the commissioning state) and
// DeviceAdvertiser.ts:80 (the operational advertisement).
// Returns how many it ended. Review II, R2-P6-sec-2412.
func (b *Bridge) abortFabricHandshakes(fabricIndex datatype.FabricIndex) int {
	candidates := b.sc.pendingWithAdapter()
	ended := 0
	for _, c := range candidates {
		// The adapter the record's Sigma1 ran on, never what the provider
		// answers for the key now — a lookup that would make a fresh
		// adapter for a key whose adapter is gone.
		if !c.rec.adapter.pendingOnFabric(fabricIndex) {
			continue
		}
		if !b.endSigma1RecordFor(c.key, c.rec, errCASEFabricUpdated) {
			continue
		}
		ended++
		b.logger.Info("matter.rx.sc.case_aborted_fabric_updated",
			slog.Int("fabric_index", int(fabricIndex)),
			slog.Int("exchange_id", int(c.key.ExchangeID)))
	}
	return ended
}

// sigma1BeganNothingOverRecord follows a Sigma1 of hash that began nothing
// over the record of another handshake: the record stays as it was, without
// the mark of that Sigma1 ([Bridge.markSigma1Replied]).
func (b *Bridge) sigma1BeganNothingOverRecord(key HandshakeKey, hash [32]byte) {
	b.sc.unmarkJudged(key, hash)
}

// boundSigma1Records takes their place from the oldest records past
// [maxCaseHandshakes], never key's — the handshake a Sigma1 just began —
// and ends their handshakes as evicted ones end
// ([Bridge.ForgetSigma1Replied]).
func (b *Bridge) boundSigma1Records(key HandshakeKey) {
	evicted, traces := b.sc.evictPast(maxCaseHandshakes, key)
	for _, t := range traces {
		t.end(errHandshakeEvicted)
	}
	for _, k := range evicted {
		b.releaseCASEHandshakeEverywhere(k)
		b.abandonHandshakeReplies(k)
	}
}

// sigma1Record is the router's record of a Sigma1 it answered: the
// payload's hash, and its place in the order the records were made.
type sigma1Record struct {
	hash [32]byte
	seq  uint64
	// completed is set once a Sigma3 completed the handshake
	// ([Bridge.sigma3Handled]).
	completed bool
	// judged is the hash of a Sigma1 of other bytes while it is judged
	// over this record ([Bridge.markSigma1Replied]), else nil.
	judged *[32]byte
	// adapter is the [CaseAdapter] the Sigma1 that began the handshake ran
	// on, as its step took it ([Bridge.sigma1BeganHandshake]); nil for
	// another handler and while the Sigma1 is judged.
	adapter *CaseAdapter
	// overConn is set when that Sigma1 arrived over a connection.
	overConn bool
	// trace is the span of the handshake in progress ([handshakeTrace]):
	// nil without a tracer and once the handshake completed; every end of
	// the record ends it ([scRouter.deleteRecordLocked]).
	trace *handshakeTrace
	// sigma2Acked is set once the Sigma2's acknowledgement re-armed the
	// deadline ([Bridge.unsecuredReplyAcknowledged]), which happens once.
	sigma2Acked bool
	// deadline is the record's one armed deadline
	// ([scRouter.arm]); nil until the Sigma1 began a
	// handshake or its Sigma2 was acknowledged. It stops with the record
	// ([scRouter.deleteRecord]).
	deadline clock.Timer
}

// oldestSigma1Record returns the key of the record made first, other than
// except's.
func oldestSigma1Record(records map[HandshakeKey]sigma1Record, except HandshakeKey) (HandshakeKey, bool) {
	var (
		oldest HandshakeKey
		seq    uint64
		found  bool
	)
	for k, r := range records {
		if k == except {
			continue
		}
		if !found || r.seq < seq {
			oldest, seq, found = k, r.seq, true
		}
	}
	return oldest, found
}

// sigma3Handled follows a Sigma3 the handler of the handshake key names
// answered: a Sigma3 that failed the handshake ends the handshake's Sigma1
// record, as Sigma3 closes the CASE handshake on the wire. A completed one
// keeps its record, marked completed: a Sigma3 of it
// that arrives again is acknowledged by the router and reaches no handler
// ([Bridge.dispatchSigma3]; review II, R2-P4-nw-01, phase 7, decision 284).
// The record ends by the handshake's own events
// ([Bridge.endSigma1RecordIfOver]): once its success report was
// acknowledged or given up, at once when that report is not waiting for an
// acknowledgement (sent over TCP, or not sent), and for a report evicted
// from the retransmission table, which tells nothing, at the deadline armed
// here, [unsecuredEntryLifetime] — the longest the table would have kept
// it. It ends too when the provider lets its adapter go
// ([Bridge.ForgetSigma1Replied]), when another Sigma1 on the key begins a
// handshake and replaces it ([Bridge.markSigma1Replied]; one that begins
// nothing leaves it), and when it loses its place past [maxCaseHandshakes]
// ([Bridge.boundSigma1Records]). A Sigma3 of a handshake that had completed
// already, or whose handshake the router had ended, leaves the record as it
// is. A resumption completes a handshake at its Sigma1
// ([Bridge.handleSigma1]) and records it here too.
//
// It returns the handshake's span when the outcome ended the handshake —
// established, or failed — for the caller to end with what it knows of the
// outcome ([Bridge.endCaseTraceEstablished]); nil otherwise.
func (b *Bridge) sigma3Handled(key HandshakeKey, outcome sigma3Outcome) *handshakeTrace {
	return b.sc.sigma3Handled(b, key, outcome)
}

// sigma1RecordHeld reports whether the router holds a Sigma1 record of the
// handshake key names, which holds that handshake's state on the unsecured
// session ([Bridge.unsecuredExchangeLive]). The record ends with a failed
// Sigma3 ([Bridge.sigma3Handled]), by the handshake's own events
// ([Bridge.endSigma1RecordIfOver], [Bridge.sigma1DeadlineExpired]), at the
// provider's eviction of its adapter ([Bridge.ForgetSigma1Replied]), and
// past [maxCaseHandshakes] ([Bridge.boundSigma1Records]).
func (b *Bridge) sigma1RecordHeld(key HandshakeKey) bool {
	return b.sc.sigma1Held(key)
}

// unsecuredReplyGivenUp follows the give-up of a reply of the handshake key
// names — its retransmissions spent, or its [unsecuredEntryLifetime] over —
// in the sweep of the retransmission table that gave it up
// ([Bridge.tickOutboundReliable]); lastInterval is the interval the last
// retransmission waited, zero for an expired reply. A resumed session whose
// Sigma2_Resume was given up never establishes; it is closed by entry, and
// the record goes with the wait ([Bridge.endAwaitedResume]). A Sigma2 given
// up does not end its handshake here: the record's deadline becomes the
// final wait, the Sigma3 wait less lastInterval, and a Sigma3 inside it
// still completes the handshake. Mirrors matter.js: after the last
// retransmission the exchange waits the peer's maximum response time less
// the interval it already waited, and a Sigma3 or an acknowledgement inside
// that wait still completes the send; only then does the send fail and the
// CASE server's run end (packages/protocol/src/protocol/MessageExchange.ts:965-992,
// :549-555, packages/protocol/src/session/case/CaseServer.ts:275, :97-100
// at effbe2151). An expired Sigma2 waits the whole Sigma3 wait. A completed
// handshake's record ends once nothing of it waits
// ([Bridge.endSigma1RecordIfOver]).
func (b *Bridge) unsecuredReplyGivenUp(key HandshakeKey, lastInterval time.Duration) {
	b.endAwaitedResume(key)
	wait := b.caseSigma3Wait(false) - lastInterval
	rec, end := b.sc.replyGivenUp(b, key, wait)
	if end {
		b.endSigma1RecordFor(key, rec, errCASETimeout)
		return
	}
	b.endSigma1RecordIfOver(key)
}

// unsecuredReplyAcknowledged follows the acknowledgement of a reply of the
// handshake key names, at the message that carried it ([Bridge.dispatch]).
// The Sigma2's acknowledgement re-arms its record's deadline, once, to the
// Sigma3 wait from now ([Bridge.caseSigma3Wait]): matter.js's CASE server
// reads Sigma3 once sendSigma2 returned, at the acknowledgement, and that
// read times out after the peer's maximum response time, which ends the
// run without a report (packages/protocol/src/session/case/CaseServer.ts:275,
// :287, :94, packages/protocol/src/protocol/MessageExchange.ts:895-917 at
// effbe2151). A completed handshake's record ends here once nothing of it
// waits ([Bridge.endSigma1RecordIfOver]).
func (b *Bridge) unsecuredReplyAcknowledged(key HandshakeKey) {
	// A resumed session's wait for the initiator's Success runs from its
	// Sigma2_Resume's acknowledgement ([Bridge.armResumeDeadline]).
	if a := b.awaitingResumeAdapter(key); a != nil {
		b.armResumeDeadline(a, key, false, false)
	}
	d := b.caseSigma3Wait(false)
	b.sc.sigma2Acked(b, key, d)
	b.endSigma1RecordIfOver(key)
}

// sigma1RecordRecheck is how often a completed record whose deadline found
// a reply of it still awaiting its acknowledgement looks again
// ([Bridge.sigma1DeadlineExpired]). The module's own: the reply's give-up
// ends the record first unless the retransmission table lost the reply,
// which tells nothing.
const sigma1RecordRecheck = time.Second

// rearmSigma1Deadline arms the deadline of key's record seq again, d from
// now, unless the record changed since.
func (b *Bridge) rearmSigma1Deadline(key HandshakeKey, seq uint64, d time.Duration) {
	b.sc.rearm(b, key, seq, d)
}

// stopSigma1Deadline stops rec's deadline, if one is armed.
func stopSigma1Deadline(rec *sigma1Record) {
	if rec.deadline != nil {
		rec.deadline.Stop()
		rec.deadline = nil
	}
}

// sigma1DeadlineExpired follows the deadline of the record seq of key. A
// handshake in progress ends: its Sigma3 wait ran out, and it ends as
// matter.js's run ends on that timeout — without a report
// (packages/protocol/src/session/case/CaseServer.ts:94, :97-100 at
// effbe2151). A completed one's deadline is the bound for a success report
// or Sigma2_Resume the retransmission table evicted, which tells nothing: it
// ends unless a reply of it still waits for its acknowledgement — whose own
// give-up follows — or a resumed session still waits for the initiator's
// Success, whose own deadline ends that wait and the record with it
// ([Bridge.armResumeDeadline]).
func (b *Bridge) sigma1DeadlineExpired(key HandshakeKey, seq uint64) {
	rec, ok := b.sc.record(key)
	if !ok || rec.seq != seq {
		return
	}
	if rec.completed {
		b.mu.RLock()
		tracker := b.outboundReliable
		b.mu.RUnlock()
		if tracker != nil && tracker.holdsUnsecuredExchange(key) {
			// A reply of it still waits for its acknowledgement. Its
			// give-up ends the record; should the retransmission table
			// lose it without one, this recheck does.
			b.rearmSigma1Deadline(key, seq, sigma1RecordRecheck)
			return
		}
		b.endSigma1RecordIfOver(key)
		return
	}
	if b.endSigma1RecordFor(key, rec, errCASETimeout) {
		b.logger.Debug("matter.rx.sc.case_sigma3_timeout",
			slog.Int("exchange_id", int(key.ExchangeID)))
	}
}

// endSigma1RecordIfOver ends key's record when its handshake completed and
// nothing of it waits any more: no reply of it waits for its
// acknowledgement ([outboundReliableTracker.holdsUnsecuredExchange]), and
// no resumed session waits on it for the initiator's Success
// ([CaseAdapter.awaitsResume]; a host that installs established has no such
// wait). A handshake in progress ends only at its deadline
// ([Bridge.sigma1DeadlineExpired]). Mirrors matter.js: the CASE server's
// run ends when the success report was acknowledged or its wait given up —
// over a channel without MRP at the send — and for a resumption once the
// initiator's Success was read, the read timed out or failed; its finally
// then closes the handshake's unsecured session
// (packages/protocol/src/session/case/CaseServer.ts:342-353, :366, :206-225,
// :97-100, packages/protocol/src/protocol/MessageExchange.ts:706, :799,
// packages/protocol/src/session/Session.ts:368-370 at effbe2151).
func (b *Bridge) endSigma1RecordIfOver(key HandshakeKey) {
	rec, ok := b.sc.record(key)
	b.mu.RLock()
	tracker := b.outboundReliable
	b.mu.RUnlock()
	if !ok || !rec.completed {
		return
	}
	if tracker != nil && tracker.holdsUnsecuredExchange(key) {
		return
	}
	if rec.adapter != nil && rec.adapter.awaitsResume(key) {
		return
	}
	b.endSigma1Record(key, rec)
}

// endSigma1Record ends rec, the record of key, unless it changed since it
// was read — replaced by another Sigma1's, or completed since — and reports
// whether it did. The shape of [Bridge.abortFabricHandshakes]: a handshake
// that did not complete releases its hold on a connection and drops what it
// still retransmits; the adapter its Sigma1 ran on ends with it and leaves
// its provider ([CaseAdapter.endHandshake]) — returning its staked id unless
// the handshake completed — so a Sigma1 again on the key begins afresh, as
// matter.js begins a fresh run once the last one ended
// (packages/protocol/src/protocol/ExchangeManager.ts:311-326, :455-489 at
// effbe2151); and the source's duplicate window goes once no other exchange
// of it holds state ([Bridge.sweepUnsecuredWindows]). The adapter leaves
// its provider without the provider's eviction hook
// ([Bridge.ForgetSigma1Replied]): the record is gone, and a by-key forget
// could reach the record a fresh adapter of the key began since.
func (b *Bridge) endSigma1Record(key HandshakeKey, rec sigma1Record) bool {
	return b.endSigma1RecordFor(key, rec, errCASEEnded)
}

// endSigma1RecordFor is [Bridge.endSigma1Record] whose cause, the reason
// the handshake ends, fails the span of a handshake still in progress.
func (b *Bridge) endSigma1RecordFor(key HandshakeKey, rec sigma1Record, cause error) bool {
	cur, ended := b.sc.endIfUnchanged(key, rec)
	if !ended {
		return false
	}
	cur.trace.end(cause)
	if !cur.completed {
		b.releaseCASEHandshakeEverywhere(key)
		b.abandonHandshakeReplies(key)
	}
	if cur.adapter != nil {
		cur.adapter.endHandshake(cur.completed)
	}
	b.sweepUnsecuredWindows()
	return true
}

// endSigma1RecordsForStop ends every record as [Bridge.endSigma1Record]
// does, so no record's deadline stays armed on the clock after
// [Bridge.Stop] — but the record of a resumption whose session still waits
// for the initiator's Success: that wait outlives Stop and fails the
// session at its own deadline, which ends the record then
// ([Bridge.armResumeDeadline]); only the record's deadline stops. The span
// of a handshake in progress ends failed, the PASE one's too, whose claim
// stays (concept v16 §E).
func (b *Bridge) endSigma1RecordsForStop() {
	b.sc.takeAnyPaseTrace().end(errHandshakeStopped)
	candidates := b.sc.records()
	for _, c := range candidates {
		if !c.rec.completed || c.rec.adapter == nil || !c.rec.adapter.awaitsResume(c.key) {
			b.endSigma1RecordFor(c.key, c.rec, errHandshakeStopped)
			continue
		}
		b.sc.stopDeadline(c.key, c.rec.seq)
	}
}

// CaseHandshakeLifetime is the longest a CASE handshake's record lives by
// its own events, counted from the Sigma1 that began it: in progress, the
// deadline at the Sigma2's send — the Sigma3 wait after the Sigma2's whole
// time on the unsecured session ([Bridge.sigma1BeganHandshake]), which no
// acknowledgement, give-up or expiry of that Sigma2 outlasts — then,
// completed by a Sigma3 that arrives at its last instant, the bound of its
// success report ([Bridge.sigma3Handled]). A resumption's record ends with
// its wait for the initiator's Success, within the first term: the bridge
// ends the handshake and its provider's adapter by then. A host's reaper
// of the adapters is a backstop above it, so it never ends a handshake
// the events still hold.
func (b *Bridge) CaseHandshakeLifetime() time.Duration {
	return b.caseSigma3Wait(false) + 2*unsecuredEntryLifetime
}

// caseExpectedCryptoProcessingTime, caseReliablePeerResponseTime and
// casePeerResponseTimeBuffer are the fixed terms of [Bridge.caseSigma3Wait]:
// matter.js's EXPECTED_CRYPTO_PROCESSING_TIME, the Secure Channel messenger's
// default (packages/protocol/src/securechannel/SecureChannelMessenger.ts:55,
// :65 at effbe2151), the 30 s base of a channel without MRP (MRP.ts:90-92) and
// PEER_RESPONSE_TIME_BUFFER (MRP.ts:61).
const (
	caseExpectedCryptoProcessingTime = 35 * time.Second
	caseReliablePeerResponseTime     = 30 * time.Second
	casePeerResponseTimeBuffer       = 5 * time.Second
)

// caseSigma3Wait is the timeout of the responder's read of Sigma3 once its
// Sigma2 was acknowledged — over TCP (overConn) once it was sent: the
// deadline of a handshake's record ([Bridge.unsecuredReplyAcknowledged],
// [Bridge.sigma1BeganHandshake]) and the wait for a resumed session's
// Success ([Bridge.armResumeDeadline]), which runs for the same timeout. Mirrors matter.js
// MRP.maxPeerResponseTimeOf (packages/protocol/src/protocol/MRP.ts:79-120 at
// effbe2151) as MessageExchange.nextMessage calls it for the CASE server's
// read of Sigma3 (MessageExchange.ts:894-908 at effbe2151, MessageChannel.ts:231-249,
// with expectedProcessingTime EXPECTED_CRYPTO_PROCESSING_TIME,
// SecureChannelMessenger.ts:83-89): over UDP this node's own worst-case
// retransmission time on its own intervals, counted active
// (maxResponseTimeOf, MRP.ts:198-224, [maxScheduleTime]) with its fixed
// backoff, plus the expected processing time and the buffer — the peer's
// direction is left out (includeMaximumSendingTime undefined,
// MessageChannel.ts:240), and the additional delay is zero as the
// unsecured session's replies are tracked without a margin
// ([outboundReliableTracker.trackUnsecured]); over TCP the 30 s base or the
// expected processing time, whichever is longer, plus the buffer
// (MRP.ts:90-92).
func (b *Bridge) caseSigma3Wait(overConn bool) time.Duration {
	if overConn {
		return max(caseReliablePeerResponseTime, caseExpectedCryptoProcessingTime) + casePeerResponseTimeBuffer
	}
	local := b.cfg.SessionIntervals
	if local.Idle <= 0 {
		local.Idle = mrp.SessionIdleIntervalDefault
	}
	if local.Active <= 0 {
		local.Active = mrp.SessionActiveIntervalDefault
	}
	if local.ActiveThreshold <= 0 {
		local.ActiveThreshold = mrp.SessionActiveThresholdDefault
	}
	own := maxScheduleTime(local.Idle, local.Active, local.ActiveThreshold, true, b.LocalFixedMRPBackoff())
	return own + caseExpectedCryptoProcessingTime + casePeerResponseTimeBuffer
}

// handshakeCompleted reports whether the record of the handshake key names
// says it completed.
func (b *Bridge) handshakeCompleted(key HandshakeKey) bool {
	return b.sc.completed(key)
}

// forgetSigma1Replied removes the dedupe entry for a handshake. Called
// from the Sigma3 receive path: the CASE handshake is done, and a later
// exchange-id rollover (uint16 wraps in long-lived daemons) must not see
// a stale hash.
func (b *Bridge) forgetSigma1Replied(key HandshakeKey) {
	b.sc.deleteRecord(key).end(errCASEEnded)
}

// ForgetSigma1Replied is the exported entry point the daemon wires into
// [PerExchangeCaseProvider.OnEvict]: when the provider lets a
// handshake's adapter go — its reaper, Forget, Reset, its bound — the
// handshake's record ends with it, by key. The record ends by the
// handshake's own events before that ([Bridge.endSigma1RecordIfOver],
// [Bridge.sigma1DeadlineExpired]), and an adapter that leaves its provider
// at that end runs no eviction hook ([CaseAdapter.endHandshake]); the
// reaper is the backstop for adapters no event reaches.
//
// The eviction also ends the handshake's hold on a TCP connection it ran
// on ([Bridge.holdHandshake]): the handshake can no longer complete.
//
// A record whose adapter its provider still holds is left alone, its hold
// and replies with it: it is the handshake of an adapter the provider
// resolved for key after it let the evicted one go, which this eviction
// does not end.
func (b *Bridge) ForgetSigma1Replied(key HandshakeKey) {
	forgotten, t := b.sc.forgetUnlessHeld(key)
	if !forgotten {
		return
	}
	t.end(errHandshakeEvicted)
	b.releaseCASEHandshakeEverywhere(key)
	// A Sigma2 or StatusReport still waiting for its acknowledgement
	// goes with the responder it came from.
	b.abandonHandshakeReplies(key)
}
