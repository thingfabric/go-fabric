// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// scRouter is the state of the SecureChannel router, a state component of
// the Bridge (ADR 0005, amendment of 2026-12-11): the CASE responder's
// Sigma1 records, the single-active-PASE claim and the PASE acceptor slot.
// Its fields are touched only in this file and its test-access file
// (TestBridgeComponentStateIsPrivate); the Bridge's router
// ([Bridge.dispatchSecureChannel]) reaches them through its methods. The
// CASE provider stays a port slot of the Bridge.
//
// mu guards every field below. It is a leaf lock, taken alone or under
// the Bridge's mu (lock order b.mu → mu, never the reverse): nothing of the
// Bridge and no port is called under it. Under it the router arms and
// stops a record's deadline on the host's clock — whose expiry calls the
// host after mu is released — and reads whether a record's adapter is
// still held by its provider ([CaseAdapter.heldByProvider], the provider's
// own lock), as both ran under the Bridge's mu before. "Check a Sigma1 and
// make its record" ([scRouter.markSigma1]) and "check the PASE claim and
// take it" ([scRouter.claimPase]) are each one critical section.
//
// A handshake's span ([handshakeTrace]) lives in its state — the claim, the
// record — and leaves it with the state: whatever takes a claim or deletes a
// record hands its span back, and the caller ends it once mu is released.
// Under mu the router takes only a span's own lock, to arm its expiry
// ([scRouter.setPaseTrace]).
type scRouter struct {
	mu sync.Mutex
	// paseProvider is the PASE acceptor: optional; without one every PASE
	// opcode is refused. paseStanding: the host attached it standing, not the
	// commissioning window.
	paseProvider PaseHandlerProvider
	paseStanding bool
	// paseInFlight / paseInFlightSince implement the
	// single-active-PASE invariant (Matter §5.5): while one PASE
	// handshake is in progress the bridge accepts no other —
	// otherwise a second commissioner's PBKDFParamRequest silently
	// replaces the first one's in-flight verifier state. Guarded by
	// mu; zero key + zero time = idle. The claim names the handshake
	// — initiator and exchange — so a message of another initiator on the
	// same exchange id is not the claimed handshake. An abandoned handshake
	// self-expires after [pasePairingTimeout] so a crashed
	// commissioner cannot lock pairing out for the whole window.
	// Mirrors matter.js PaseServer.ts:82-93 onNewExchange (ignore a new
	// exchange while a PASE session, the pairing timer or a pairing
	// messenger is there) + :129 the 60 s pairing timer.
	paseInFlight      HandshakeKey
	paseInFlightSince time.Time
	// paseClaimID numbers the claims: a step ends the claim it began under,
	// never one the same handshake key took since. paseClaimStage is the
	// message the claimed pairing takes next, paseBusy while one is with its
	// handler ([scRouter.beginPaseStep]). paseClaimWindow is the
	// generation of the window the claim was taken in, paseSteps are the PASE messages in their handlers, and
	// paseEstablished are the PASE sessions established, each with its
	// window, the last of each window (pase_step.go). Guarded by mu.
	paseClaimID     uint64
	paseClaimStage  paseStage
	paseClaimWindow uint64
	paseSteps       []*paseStep
	paseEstablished []paseSessionOf
	// paseBusyRecorded is set once a PBKDFParamRequest refused for the
	// current claim was recorded into the diagnostics ring
	// ([Bridge.firstBusyOfClaim]); claimPase clears it when it hands the
	// slot to a new claim. Guarded by mu.
	paseBusyRecorded bool
	// paseTrace is the span of the handshake that holds the claim
	// ([handshakeTrace]), nil without a tracer or once it ended. Guarded by
	// mu.
	paseTrace *handshakeTrace
	// sigma1Replied tracks the SHA-256 hash of the Sigma1 payload we
	// already produced a Sigma2 reply for, keyed by the handshake
	// (initiator node id and exchange id, [HandshakeKey]). In this project's
	// pairing runs an iOS commissioner sent the same Sigma1 to the IPv4, IPv6
	// link-local and global IPv6 addresses at once, so one exchange received 5
	// identical Sigma1 datagrams (no log of the runs is in the repository). The
	// sigma.Responder's mutex and equality cache make every parallel handler
	// invocation return byte-identical Sigma2 bytes — but `sendReply` still
	// fires for every invocation, putting 5 Sigma2 datagrams on the wire. The
	// initiator processes the first, sends Sigma3, and refuses a Sigma2 that
	// arrives after it: connectedhomeip answers a message its state has no
	// handler for with CHIP_ERROR_INVALID_MESSAGE_TYPE, 0x2A
	// (src/protocols/secure_channel/CASESession.cpp:2650-2652,
	// src/lib/core/CHIPError.h:933 at 043d5633), which ended the commissioning.
	//
	// This map gates `sendReply` in the SC-router's Sigma1 branch: the
	// first Sigma1 arrival on an exchange records its payload hash and
	// fires the reply; subsequent arrivals on the same exchange with
	// matching hash log + drop. Sigma3 receive forgets the exchange so
	// re-use under the same exchange-id-after-rollover stays correct —
	// for a completed handshake, once its record ends
	// ([Bridge.sigma3Handled]).
	// The gate is this module's own: matter.js's CASE server has no
	// replay step (its entry points are onNewExchange and #handleSigma1,
	// packages/protocol/src/session/case/CaseServer.ts:62-65, :104-143 at
	// 2fc8945be). A retransmitted Sigma1 meets its exchange layer,
	// where a duplicate is acknowledged
	// (packages/protocol/src/protocol/MessageExchange.ts:514-524; the
	// retransmission sent in the acknowledgement's place is for BDX
	// alone, :593-596), and a message whose id the pending reply
	// acknowledges gets that reply again (:525-533).
	sigma1Replied map[HandshakeKey]sigma1Record
	// sigma1Seq numbers the Sigma1 records in the order they were made,
	// for the oldest to lose its place past [maxCaseHandshakes]; guarded
	// by mu.
	sigma1Seq uint64
}

// scHost is what the router calls back into; the Bridge implements it.
// clk is read under the router's lock and takes none; a record's deadline
// calls sigma1DeadlineExpired from the clock's timer, with no lock held.
type scHost interface {
	clk() clock.Clock
	sigma1DeadlineExpired(key HandshakeKey, seq uint64)
}

// sigma1Entry is one record with its key, as the router hands a snapshot
// of its records out.
type sigma1Entry struct {
	key HandshakeKey
	rec sigma1Record
}

// init makes the empty record table; New calls it.
func (r *scRouter) init() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sigma1Replied = make(map[HandshakeKey]sigma1Record)
}

// hasStandingPase reports that the PASE acceptor is one the host attached
// standing ([Bridge.AttachPaseHandlerProvider]).
func (r *scRouter) hasStandingPase() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paseStanding
}

// attachPase installs p as the PASE acceptor (nil: none), standing or the
// commissioning window's, and frees the single-active-PASE claim
// ([Bridge.AttachPaseHandlerProvider]), which ends the handshake that held it,
// its messages in their handlers included. It returns that handshake, if there
// was one, and its span, for the caller to end.
func (r *scRouter) attachPase(p PaseHandlerProvider, standing bool) (ended HandshakeKey, held bool, _ *handshakeTrace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.paseSteps {
		s.aborted = true
	}
	ended, held = r.paseInFlight, !r.paseInFlightSince.IsZero()
	r.paseProvider, r.paseStanding = p, standing
	return ended, held, r.freeClaimLocked()
}

// paseHandlerProvider returns the PASE acceptor, nil when none is attached.
func (r *scRouter) paseHandlerProvider() PaseHandlerProvider {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paseProvider
}

// paseClaimLive reports whether the handshake key holds the
// single-active-PASE claim at now, within [pasePairingTimeout].
func (r *scRouter) paseClaimLive(key HandshakeKey, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.paseInFlightSince.IsZero() && r.paseInFlight == key &&
		now.Sub(r.paseInFlightSince) <= pasePairingTimeout
}

// paseClaimOfAnother reports whether a handshake other than key's holds
// the claim at now, within [pasePairingTimeout].
func (r *scRouter) paseClaimOfAnother(key HandshakeKey, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.paseInFlightSince.IsZero() && r.paseInFlight != key &&
		now.Sub(r.paseInFlightSince) <= pasePairingTimeout
}

// claimPase takes the claim for key at now unless a claim younger than
// [pasePairingTimeout] holds it — key's own ([paseClaimRepeated]) or
// another's ([paseClaimBusy]). Taken, it reports whether it took the place
// of a claim that ran out (held), that claim's handshake (expired) and its
// span if it is still open (old), for the caller to end
// ([Bridge.claimPase]). window is the generation of the commissioning
// window read before the claim.
func (r *scRouter) claimPase(key HandshakeKey, now time.Time, window uint64) (claim paseClaim, expired HandshakeKey, held bool, old *handshakeTrace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held = !r.paseInFlightSince.IsZero()
	if held && now.Sub(r.paseInFlightSince) <= pasePairingTimeout {
		if r.paseInFlight == key {
			return paseClaimRepeated, HandshakeKey{}, true, nil
		}
		return paseClaimBusy, HandshakeKey{}, true, nil
	}
	expired = r.paseInFlight
	r.paseInFlight = key
	r.paseInFlightSince = now
	r.paseClaimID++
	r.paseClaimStage = paseAwaitRequest
	r.paseClaimWindow = window
	r.paseBusyRecorded = false
	old = r.paseTrace
	r.paseTrace = nil
	return paseClaimTaken, expired, held, old
}

// expiredPaseClaim returns the handshake whose claim ran out by now and that
// nobody took the slot from yet, and the time the claim ended.
func (r *scRouter) expiredPaseClaim(now time.Time) (key HandshakeKey, end time.Time, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlightSince.IsZero() || now.Sub(r.paseInFlightSince) <= pasePairingTimeout {
		return HandshakeKey{}, time.Time{}, false
	}
	return r.paseInFlight, r.paseInFlightSince.Add(pasePairingTimeout), true
}

// paseClaimEnd is the handshake the claim names and when it runs out or ran
// out; false without one.
func (r *scRouter) paseClaimEnd() (key HandshakeKey, end time.Time, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.paseInFlight, r.paseInFlightSince.Add(pasePairingTimeout), !r.paseInFlightSince.IsZero()
}

// setPaseTrace gives the claim key holds its span t and arms, on clk, the
// end of t at the claim's expiry: a PASE handshake is over once its claim
// ran out ([Bridge.resolvePaseContinuation]), though the claim itself is
// only taken over by the next PBKDFParamRequest. Reports false, and takes
// nothing, when key no longer holds the claim or it has a span already.
func (r *scRouter) setPaseTrace(key HandshakeKey, t *handshakeTrace, clk clock.Clock) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlightSince.IsZero() || r.paseInFlight != key || r.paseTrace != nil {
		return false
	}
	r.paseTrace = t
	d := pasePairingTimeout - clk.Now().Sub(r.paseInFlightSince)
	t.mu.Lock()
	t.timer = clk.AfterFunc(d, func() {
		if r.dropPaseTrace(t) {
			t.end(errPASEExpired)
		}
	})
	t.mu.Unlock()
	return true
}

// dropPaseTrace clears the claim's span if it is t, and reports whether it
// was.
func (r *scRouter) dropPaseTrace(t *handshakeTrace) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseTrace != t {
		return false
	}
	r.paseTrace = nil
	return true
}

// paseTraceOf returns the span of the claim key holds, nil when key holds
// none or the claim has no span.
func (r *scRouter) paseTraceOf(key HandshakeKey) *handshakeTrace {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlightSince.IsZero() || r.paseInFlight != key {
		return nil
	}
	return r.paseTrace
}

// takeAnyPaseTrace takes the claim's span, whichever handshake holds it
// ([Bridge.endSigma1RecordsForStop]).
func (r *scRouter) takeAnyPaseTrace() *handshakeTrace {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.paseTrace
	r.paseTrace = nil
	return t
}

// beginPaseStep enters the step of stage of the handshake key; nil when that
// handshake does not hold the claim, which an acceptor's end takes from it
// ([scRouter.attachPase]).
//
// This is where a pairing's order is kept, for every handler: the claim takes
// the message its stage names and no other, and none while one is with its
// handler. A message it does not take ends the pairing here —
// [errPaseStepOutOfOrder], with the pairing's span for the caller to end —
// and reaches no handler.
func (r *scRouter) beginPaseStep(key HandshakeKey, stage paseStage) (step *paseStep, span *handshakeTrace, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlightSince.IsZero() || r.paseInFlight != key {
		return nil, nil, errPairingAborted
	}
	if r.paseClaimStage != stage {
		return nil, r.freeClaimLocked(), fmt.Errorf("%w: %s", errPaseStepOutOfOrder, stage)
	}
	r.paseClaimStage = paseBusy
	step = &paseStep{claim: r.paseClaimID, stage: stage, window: r.paseClaimWindow}
	r.paseSteps = append(r.paseSteps, step)
	return step, nil, nil
}

// endPaseStep leaves step, which established the session id (0: none), and
// reports whether its pairing was over by then: its acceptor went, another
// message ended it, or its time ran out and another pairing took the slot. A
// step that ends its pairing (ends) — refused, or established — ends it here,
// so one of several messages in their handlers does, and gets the pairing's
// span to end.
//
// The session of a pairing that was not over is recorded for a revoke of its
// window ([Bridge.closePASESessionsOf]): whichever of the acceptor's end and
// the step's end comes first, one of the two closes a session that outlived
// its window's revoke. open names the PASE sessions open now; the record of
// any other is dropped.
func (r *scRouter) endPaseStep(step *paseStep, id datatype.SessionID, ends bool, open []datatype.SessionID) (span *handshakeTrace, over bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paseSteps = slices.DeleteFunc(r.paseSteps, func(s *paseStep) bool { return s == step })
	if step.aborted || r.paseInFlightSince.IsZero() || r.paseClaimID != step.claim {
		return nil, true
	}
	if id != 0 {
		r.paseEstablished = slices.DeleteFunc(r.paseEstablished, func(s paseSessionOf) bool {
			return s.id == id || s.window == step.window || !slices.Contains(open, s.id)
		})
		r.paseEstablished = append(r.paseEstablished, paseSessionOf{id: id, window: step.window})
	}
	if ends {
		return r.freeClaimLocked(), false
	}
	r.paseClaimStage = step.stage + 1
	return nil, false
}

// paseSessionRecorded reports whether id is a session a step established
// that was not aborted ([scRouter.endPaseStep]).
func (r *scRouter) paseSessionRecorded(id datatype.SessionID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.paseEstablished, func(s paseSessionOf) bool { return s.id == id })
}

// takePaseSessions removes the PASE sessions of the window through names and
// of every window before it from the record and returns them, for the caller to
// close.
func (r *scRouter) takePaseSessions(through uint64) (taken []paseSessionOf) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paseEstablished = slices.DeleteFunc(r.paseEstablished, func(s paseSessionOf) bool {
		if s.window > through {
			return false
		}
		taken = append(taken, s)
		return true
	})
	return taken
}

// firstBusyOfClaim reports whether a refused PBKDFParamRequest is the
// first of the current claim to be recorded, and marks it so
// ([Bridge.firstBusyOfClaim]).
func (r *scRouter) firstBusyOfClaim() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseBusyRecorded {
		return false
	}
	r.paseBusyRecorded = true
	return true
}

// releasePase frees the claim if the handshake key holds it, reports whether
// it did, and returns the claim's span for the caller to end.
func (r *scRouter) releasePase(key HandshakeKey) (span *handshakeTrace, held bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlightSince.IsZero() || r.paseInFlight != key {
		return nil, false
	}
	return r.freeClaimLocked(), true
}

// freeClaimLocked frees the claim and returns its span. The caller holds
// r.mu.
func (r *scRouter) freeClaimLocked() *handshakeTrace {
	t := r.paseTrace
	r.paseInFlight, r.paseInFlightSince, r.paseTrace = HandshakeKey{}, time.Time{}, nil
	return t
}

// resumeWait is the wait of a resumed session, which the host installed
// establishing ([CaseAdapter.completesEstablishment]), for the initiator's
// Success on the exchange its Sigma2_Resume went out on. It is part of the
// handshake's record ([sigma1Record].resume): it ends with the Success or
// another message, at its deadline ([Bridge.awaitResume]) or with the record.
// The router's mu guards timer and acked.
type resumeWait struct {
	// adapter is the one whose step installed session.
	adapter *CaseAdapter
	session datatype.SessionID
	// timer ends the wait at its deadline, once armed.
	timer clock.Timer
	// acked is set once the Sigma2_Resume was acknowledged.
	acked bool
}

// stopLocked stops the wait's deadline; a nil wait has none.
func (w *resumeWait) stopLocked() {
	if w != nil && w.timer != nil {
		w.timer.Stop()
	}
}

// endedSigma1 is what a deleted record held, for whoever had it deleted to end
// once the router's mu is released.
type endedSigma1 struct {
	trace  *handshakeTrace
	resume *resumeWait
}

// end ends the span of the handshake with cause and closes the resumed session
// that still waited.
func (e endedSigma1) end(cause error) {
	e.trace.end(cause)
	e.resume.fail()
}

// awaitSuccess makes w the wait of the handshake key and returns the one it
// replaces, nil for none. held is false, and nothing waits, when the record of
// the handshake ended.
func (r *scRouter) awaitSuccess(key HandshakeKey, w *resumeWait) (replaced *resumeWait, held bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, held := r.sigma1Replied[key]
	if !held {
		return nil, false
	}
	replaced = rec.resume
	replaced.stopLocked()
	rec.resume = w
	r.sigma1Replied[key] = rec
	return replaced, true
}

// takeResume ends the wait of the handshake key and returns it, once; nil for
// none. With only set, it ends that one alone.
func (r *scRouter) takeResume(key HandshakeKey, only *resumeWait) *resumeWait {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.sigma1Replied[key]
	w := rec.resume
	if w == nil || (only != nil && w != only) {
		return nil
	}
	w.stopLocked()
	rec.resume = nil
	r.sigma1Replied[key] = rec
	return w
}

// resumeAcked is the wait of the handshake key at the first acknowledgement of
// its Sigma2_Resume, nil for none and for every further one.
func (r *scRouter) resumeAcked(key HandshakeKey) *resumeWait {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.sigma1Replied[key].resume
	if w == nil || w.acked {
		return nil
	}
	w.acked = true
	return w
}

// awaitsSuccess reports whether a resumed session of the handshake key waits
// for the initiator's Success.
func (r *scRouter) awaitsSuccess(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sigma1Replied[key].resume != nil
}

// armResume (re)starts the deadline of the wait w of the handshake key: once d
// passed on clk the wait ends, and expire runs.
func (r *scRouter) armResume(key HandshakeKey, w *resumeWait, clk clock.Clock, d time.Duration, expire func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sigma1Replied[key].resume != w {
		return
	}
	w.stopLocked()
	w.timer = clk.AfterFunc(d, func() {
		if r.takeResume(key, w) != nil {
			expire()
		}
	})
}

// sigma1Held reports whether a record of the handshake key is held.
func (r *scRouter) sigma1Held(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.sigma1Replied[key]
	return ok
}

// record returns the record of the handshake key.
func (r *scRouter) record(key HandshakeKey) (sigma1Record, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	return rec, ok
}

// completed reports whether the record of the handshake key says it
// completed.
func (r *scRouter) completed(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	return ok && rec.completed
}

// records returns every record with its key.
func (r *scRouter) records() []sigma1Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]sigma1Entry, 0, len(r.sigma1Replied))
	for key := range r.sigma1Replied {
		rec := r.sigma1Replied[key]
		out = append(out, sigma1Entry{key, rec})
	}
	return out
}

// pendingWithAdapter returns the records of the handshakes in progress
// that carry their adapter ([Bridge.abortFabricHandshakes]).
func (r *scRouter) pendingWithAdapter() []sigma1Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []sigma1Entry
	for key := range r.sigma1Replied {
		rec := r.sigma1Replied[key]
		if !rec.completed && rec.adapter != nil {
			out = append(out, sigma1Entry{key, rec})
		}
	}
	return out
}

// setCaseTrace gives the record of key, which a Sigma1 of mark made
// ([scRouter.markSigma1]), the handshake's span t, so every end of the
// record ends it. Reports false, and takes nothing, when the record is gone,
// another Sigma1's, or has a span already.
func (r *scRouter) setCaseTrace(key HandshakeKey, mark sigma1Mark, t *handshakeTrace) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	if !ok || rec.mark != mark || rec.trace != nil {
		return false
	}
	rec.trace = t
	r.sigma1Replied[key] = rec
	return true
}

// markSigma1 checks a Sigma1 of mark on key against the records and makes
// its record, in one step ([Bridge.markSigma1Replied]).
func (r *scRouter) markSigma1(key HandshakeKey, mark sigma1Mark) (replay, overRecord bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.sigma1Replied[key]
	if ok && (existing.mark.hash == mark.hash || (existing.judged != nil && existing.judged.hash == mark.hash)) {
		return true, false
	}
	for k := range r.sigma1Replied {
		rec := r.sigma1Replied[k]
		if k != key && (rec.mark.once == mark.once || (rec.judged != nil && rec.judged.once == mark.once)) {
			return true, false
		}
	}
	if ok {
		existing.judged = &mark
		r.sigma1Replied[key] = existing
		return false, true
	}
	r.sigma1Seq++
	r.sigma1Replied[key] = sigma1Record{mark: mark, seq: r.sigma1Seq}
	return false, false
}

// beganHandshake records that a Sigma1 of mark began a handshake on key
// ([Bridge.sigma1BeganHandshake]); d is the deadline it arms when the
// record has none and is not completed. Over the record of another
// handshake the new record takes t, the Sigma1's span, and the span of the
// record it replaces is returned (replaced) for the caller to end; a wait for
// the initiator's Success goes over with it, since the one of the handshake
// before ended when this Sigma1 came ([Bridge.dispatchSecureChannel]) and what
// waits is this one's. Reports whether a record holds the handshake.
func (r *scRouter) beganHandshake(h scHost, key HandshakeKey, mark sigma1Mark, overRecord bool, adapter *CaseAdapter, overConn bool, d time.Duration, t *handshakeTrace) (held bool, replaced *handshakeTrace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if overRecord {
		old := r.sigma1Replied[key]
		stopSigma1Deadline(&old)
		replaced = old.trace
		r.sigma1Seq++
		r.sigma1Replied[key] = sigma1Record{mark: mark, seq: r.sigma1Seq, trace: t, resume: old.resume}
	}
	rec, ok := r.sigma1Replied[key]
	if !ok {
		// Ended while the Sigma1 was judged: there is no record to hold.
		return false, replaced
	}
	rec.adapter, rec.overConn = adapter, overConn
	if rec.deadline == nil && !rec.completed {
		r.armLocked(h, key, &rec, d)
	}
	r.sigma1Replied[key] = rec
	return true, replaced
}

// unmarkJudged takes the mark of a Sigma1 that began nothing off key's
// record ([Bridge.sigma1BeganNothingOverRecord]).
func (r *scRouter) unmarkJudged(key HandshakeKey, mark sigma1Mark) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.sigma1Replied[key]; ok && rec.judged != nil && *rec.judged == mark {
		rec.judged = nil
		r.sigma1Replied[key] = rec
	}
}

// evictPast deletes the oldest records past limit, never except's, and
// returns their keys with what each held ([Bridge.boundSigma1Records]).
func (r *scRouter) evictPast(limit int, except HandshakeKey) (evicted []HandshakeKey, held []endedSigma1) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.sigma1Replied) > limit {
		oldest, found := oldestSigma1Record(r.sigma1Replied, except)
		if !found {
			break
		}
		held = append(held, r.deleteRecordLocked(oldest))
		evicted = append(evicted, oldest)
	}
	return evicted, held
}

// sigma3Handled records a Sigma3's outcome on key's record
// ([Bridge.sigma3Handled]) and returns what the record held when the
// outcome ended the handshake — the span of one established, all of one that
// failed — for the caller to end; a completed record holds no span.
func (r *scRouter) sigma3Handled(h scHost, key HandshakeKey, outcome stepOutcome) endedSigma1 {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch outcome {
	case stepOfCompleted, stepOfEnded:
		return endedSigma1{}
	case stepEstablished:
		rec, ok := r.sigma1Replied[key]
		if !ok {
			return endedSigma1{}
		}
		t := rec.trace
		rec.completed = true
		rec.trace = nil
		r.armLocked(h, key, &rec, unsecuredEntryLifetime)
		r.sigma1Replied[key] = rec
		return endedSigma1{trace: t}
	default:
		return r.deleteRecordLocked(key)
	}
}

// replyGivenUp follows the give-up of a reply of key's handshake in
// progress whose Sigma2 was not acknowledged ([Bridge.unsecuredReplyGivenUp]):
// a positive wait re-arms the record's deadline; otherwise it reports the
// record for the caller to end (end).
func (r *scRouter) replyGivenUp(h scHost, key HandshakeKey, wait time.Duration) (rec sigma1Record, end bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	if !ok || rec.completed || rec.sigma2Acked {
		return sigma1Record{}, false
	}
	if wait > 0 {
		r.armLocked(h, key, &rec, wait)
		r.sigma1Replied[key] = rec
		return sigma1Record{}, false
	}
	return rec, true
}

// sigma2Acked re-arms the deadline of key's handshake in progress to d,
// once, at its Sigma2's acknowledgement ([Bridge.unsecuredReplyAcknowledged]).
func (r *scRouter) sigma2Acked(h scHost, key HandshakeKey, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.sigma1Replied[key]; ok && !rec.completed && !rec.sigma2Acked {
		rec.sigma2Acked = true
		r.armLocked(h, key, &rec, d)
		r.sigma1Replied[key] = rec
	}
}

// armLocked (re)arms rec's one deadline, d from now on the host's clock: a
// deadline armed before stops. The expiry names the record by key and
// seq, so it ends nothing once the record was replaced or ended
// ([Bridge.sigma1DeadlineExpired]). The caller holds mu and writes rec
// back.
func (r *scRouter) armLocked(h scHost, key HandshakeKey, rec *sigma1Record, d time.Duration) {
	stopSigma1Deadline(rec)
	seq := rec.seq
	rec.deadline = h.clk().AfterFunc(d, func() { h.sigma1DeadlineExpired(key, seq) })
}

// rearm arms the deadline of key's record seq again, d from now, unless
// the record changed since.
func (r *scRouter) rearm(h scHost, key HandshakeKey, seq uint64, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.sigma1Replied[key]
	if !ok || rec.seq != seq {
		return
	}
	stopSigma1Deadline(&rec)
	r.armLocked(h, key, &rec, d)
	r.sigma1Replied[key] = rec
}

// deleteRecord deletes key's record; it returns what the record held, for the
// caller to end.
func (r *scRouter) deleteRecord(key HandshakeKey) endedSigma1 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deleteRecordLocked(key)
}

// deleteRecordLocked deletes key's record and stops its deadlines: every
// site that deletes a record goes through here, so no deadline outlives its
// record. It returns the span and the wait the record held, which the
// caller ends once mu is released, so neither outlives its record.
// The caller holds mu.
func (r *scRouter) deleteRecordLocked(key HandshakeKey) endedSigma1 {
	rec, ok := r.sigma1Replied[key]
	if !ok {
		return endedSigma1{}
	}
	stopSigma1Deadline(&rec)
	rec.resume.stopLocked()
	delete(r.sigma1Replied, key)
	return endedSigma1{rec.trace, rec.resume}
}

// endIfUnchanged deletes rec, the record of key, unless it changed since
// it was read — replaced, or completed since — and returns the record it
// deleted with what that held ([Bridge.endSigma1Record]).
func (r *scRouter) endIfUnchanged(key HandshakeKey, rec sigma1Record) (cur sigma1Record, held endedSigma1, ended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.sigma1Replied[key]
	ended = ok && cur.seq == rec.seq && cur.completed == rec.completed
	if ended {
		held = r.deleteRecordLocked(key)
	}
	return cur, held, ended
}

// stopDeadline stops the deadline of key's record seq, which stays
// ([Bridge.endSigma1RecordsForStop]).
func (r *scRouter) stopDeadline(key HandshakeKey, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.sigma1Replied[key]; ok && cur.seq == seq {
		stopSigma1Deadline(&cur)
		r.sigma1Replied[key] = cur
	}
}

// forgetUnlessHeld deletes key's record unless its adapter is still held by
// its provider, and reports whether it did ([Bridge.ForgetSigma1Replied]),
// with what the record held.
func (r *scRouter) forgetUnlessHeld(key HandshakeKey) (bool, endedSigma1) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.sigma1Replied[key]; ok && rec.adapter != nil && rec.adapter.heldByProvider() {
		return false, endedSigma1{}
	}
	return true, r.deleteRecordLocked(key)
}
