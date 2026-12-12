// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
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
// still held by its provider ([CaseAdapter.heldByProvider], the adapter's
// own lock), as both ran under the Bridge's mu before. "Check a Sigma1 and
// make its record" ([scRouter.markSigma1]) and "check the PASE claim and
// take it" ([scRouter.claimPase]) are each one critical section.
type scRouter struct {
	mu sync.Mutex
	// paseProvider is the PASE acceptor: optional; without one every PASE
	// opcode is refused.
	paseProvider PaseHandlerProvider
	// paseInFlight / paseInFlightSince implement the
	// single-active-PASE invariant (Matter §4.13.1): while one PASE
	// handshake is in progress the bridge SHALL NOT accept another —
	// otherwise a second commissioner's PBKDFParamRequest silently
	// replaces the first one's in-flight verifier state. Guarded by
	// mu; zero key + zero time = idle. The claim names the handshake
	// — initiator and exchange — so a message of another initiator on the
	// same exchange id is not the claimed handshake. An abandoned handshake
	// self-expires after [pasePairingTimeout] so a crashed
	// commissioner cannot lock pairing out for the whole window.
	// Mirrors matter.js PaseServer.ts:80-86 onNewExchange (reject
	// while a pairing messenger / timer is active) + :127 the 60 s
	// pairing timer.
	paseInFlight      HandshakeKey
	paseInFlightSince time.Time
	// paseBusyRecorded is set once a PBKDFParamRequest refused for the
	// current claim was recorded into the diagnostics ring
	// ([Bridge.firstBusyOfClaim]); claimPase clears it when it hands the
	// slot to a new claim. Guarded by mu. R3-bound-3451.
	paseBusyRecorded bool
	// sigma1Replied tracks the SHA-256 hash of the Sigma1 payload we
	// already produced a Sigma2 reply for, keyed by the handshake
	// (initiator node id and exchange id, [HandshakeKey]). Apple
	// iOS multicasts the same Sigma1 onto IPv4 + IPv6-LL + IPv6-Global
	// simultaneously, so the same exchange receives 5 identical Sigma1
	// datagrams in rapid succession. Bug A (sigma.Responder mutex +
	// equality cache) ensures every parallel handler invocation returns
	// byte-identical Sigma2 bytes — but `sendReply` still fires for
	// every invocation, putting 5 Sigma2 datagrams on the wire. Apple
	// processes the first, advances to AwaitingStatusReport, sends
	// Sigma3, and then receives our late Sigma2 copies in state 3 with
	// `CASESession.cpp:2507: CHIP Error 0x0000002A: Invalid message
	// type` → commissioning aborts with "General error: 42".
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
	// packages/protocol/src/session/case/CaseServer.ts:62-65, :104-148
	// at db91886c). A retransmitted Sigma1 meets its exchange layer,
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

// attachPase installs p as the PASE acceptor (nil: none) and frees the
// single-active-PASE claim ([Bridge.AttachPaseHandlerProvider]).
func (r *scRouter) attachPase(p PaseHandlerProvider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paseInFlight = HandshakeKey{}
	r.paseInFlightSince = time.Time{}
	r.paseProvider = p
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

// paseClaimNamed reports whether the claim names the handshake key,
// whatever its age.
func (r *scRouter) paseClaimNamed(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.paseInFlightSince.IsZero() && r.paseInFlight == key
}

// claimPase takes the claim for key at now unless a claim younger than
// [pasePairingTimeout] holds it — key's own ([paseClaimRepeated]) or
// another's ([paseClaimBusy]). Taken, it reports whether it took the place
// of a claim that ran out (held), and that claim's handshake (expired)
// ([Bridge.claimPase]).
func (r *scRouter) claimPase(key HandshakeKey, now time.Time) (claim paseClaim, expired HandshakeKey, held bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held = !r.paseInFlightSince.IsZero()
	if held && now.Sub(r.paseInFlightSince) <= pasePairingTimeout {
		if r.paseInFlight == key {
			return paseClaimRepeated, HandshakeKey{}, true
		}
		return paseClaimBusy, HandshakeKey{}, true
	}
	expired = r.paseInFlight
	r.paseInFlight = key
	r.paseInFlightSince = now
	r.paseBusyRecorded = false
	return paseClaimTaken, expired, held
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

// releasePase frees the claim if the handshake key holds it
// ([Bridge.releasePaseInFlight]).
func (r *scRouter) releasePase(key HandshakeKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paseInFlight == key {
		r.paseInFlight = HandshakeKey{}
		r.paseInFlightSince = time.Time{}
	}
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
	for key, rec := range r.sigma1Replied {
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
	for key, rec := range r.sigma1Replied {
		if !rec.completed && rec.adapter != nil {
			out = append(out, sigma1Entry{key, rec})
		}
	}
	return out
}

// markSigma1 checks a Sigma1 of hash on key against the records and makes
// its record, in one step ([Bridge.markSigma1Replied]).
func (r *scRouter) markSigma1(key HandshakeKey, hash [32]byte) (replay, overRecord bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.sigma1Replied[key]
	if ok && (existing.hash == hash || (existing.judged != nil && *existing.judged == hash)) {
		return true, false
	}
	for k, rec := range r.sigma1Replied {
		if k != key && (rec.hash == hash || (rec.judged != nil && *rec.judged == hash)) {
			return true, false
		}
	}
	if ok {
		existing.judged = &hash
		r.sigma1Replied[key] = existing
		return false, true
	}
	r.sigma1Seq++
	r.sigma1Replied[key] = sigma1Record{hash: hash, seq: r.sigma1Seq}
	return false, false
}

// beganHandshake records that a Sigma1 of hash began a handshake on key
// ([Bridge.sigma1BeganHandshake]); d is the deadline it arms when the
// record has none and is not completed. Reports whether a record holds the
// handshake.
func (r *scRouter) beganHandshake(h scHost, key HandshakeKey, hash [32]byte, overRecord bool, adapter *CaseAdapter, overConn bool, d time.Duration) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if overRecord {
		if old, ok := r.sigma1Replied[key]; ok {
			stopSigma1Deadline(&old)
		}
		r.sigma1Seq++
		r.sigma1Replied[key] = sigma1Record{hash: hash, seq: r.sigma1Seq}
	}
	rec, ok := r.sigma1Replied[key]
	if !ok {
		// Ended while the Sigma1 was judged: there is no record to hold.
		return false
	}
	rec.adapter, rec.overConn = adapter, overConn
	if rec.deadline == nil && !rec.completed {
		r.armLocked(h, key, &rec, d)
	}
	r.sigma1Replied[key] = rec
	return true
}

// unmarkJudged takes the mark of a Sigma1 of hash that began nothing off
// key's record ([Bridge.sigma1BeganNothingOverRecord]).
func (r *scRouter) unmarkJudged(key HandshakeKey, hash [32]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.sigma1Replied[key]; ok && rec.judged != nil && *rec.judged == hash {
		rec.judged = nil
		r.sigma1Replied[key] = rec
	}
}

// evictPast deletes the oldest records past limit, never except's, and
// returns their keys ([Bridge.boundSigma1Records]).
func (r *scRouter) evictPast(limit int, except HandshakeKey) []HandshakeKey {
	r.mu.Lock()
	defer r.mu.Unlock()
	var evicted []HandshakeKey
	for len(r.sigma1Replied) > limit {
		oldest, found := oldestSigma1Record(r.sigma1Replied, except)
		if !found {
			break
		}
		r.deleteRecordLocked(oldest)
		evicted = append(evicted, oldest)
	}
	return evicted
}

// sigma3Handled records a Sigma3's outcome on key's record
// ([Bridge.sigma3Handled]).
func (r *scRouter) sigma3Handled(h scHost, key HandshakeKey, outcome sigma3Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch outcome {
	case sigma3OfCompleted, sigma3OfEnded:
	case sigma3Established:
		if rec, ok := r.sigma1Replied[key]; ok {
			rec.completed = true
			r.armLocked(h, key, &rec, unsecuredEntryLifetime)
			r.sigma1Replied[key] = rec
		}
	default:
		r.deleteRecordLocked(key)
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

// deleteRecord deletes key's record and stops its deadline.
func (r *scRouter) deleteRecord(key HandshakeKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleteRecordLocked(key)
}

// deleteRecordLocked deletes key's record and stops its deadline: every
// site that deletes a record goes through here, so no deadline outlives its
// record. The caller holds mu.
func (r *scRouter) deleteRecordLocked(key HandshakeKey) {
	if rec, ok := r.sigma1Replied[key]; ok {
		stopSigma1Deadline(&rec)
		delete(r.sigma1Replied, key)
	}
}

// endIfUnchanged deletes rec, the record of key, unless it changed since
// it was read — replaced, or completed since — and returns the record it
// deleted ([Bridge.endSigma1Record]).
func (r *scRouter) endIfUnchanged(key HandshakeKey, rec sigma1Record) (cur sigma1Record, ended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, held := r.sigma1Replied[key]
	ended = held && cur.seq == rec.seq && cur.completed == rec.completed
	if ended {
		r.deleteRecordLocked(key)
	}
	return cur, ended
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
// its provider, and reports whether it did ([Bridge.ForgetSigma1Replied]).
func (r *scRouter) forgetUnlessHeld(key HandshakeKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec, ok := r.sigma1Replied[key]; ok && rec.adapter != nil && rec.adapter.heldByProvider() {
		return false
	}
	r.deleteRecordLocked(key)
	return true
}
