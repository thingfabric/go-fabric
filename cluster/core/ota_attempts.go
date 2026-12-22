// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
)

// OTAUpdateAttempt is one update flow of a requestor: a QueryImage, the
// offer the provider makes under one update token, and how far the
// requestor gets with that offer. An ApplyUpdateRequest under an unknown
// update token starts one too.
//
// This file is a port of matter.js
// packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts;
// this type is its :11-137 at effbe2151 (OtaUpdateAttempt).
//
// Whoever holds an attempt reads it and marks its progress ([OTAUpdateAttempt.Touch]);
// everything else that happens to it is a rule of the [OTAUpdateAttempts] it came
// from, which the owner, the [OTAUpdateManager], calls under its own lock. The
// attempt has a small lock of its own beside that, for the reads and the
// progress marks that arrive on BDX goroutines.
//
// An attempt comes from [OTAUpdateAttempts.Begin]. The zero value is an
// attempt of no requestor that never begins: its getters answer zero
// values and Touch is safe, on the system clock.
type OTAUpdateAttempt struct {
	peer  OTAPeer
	clock clock.Clock

	mu           sync.Mutex
	token        []byte
	version      uint32
	offered      bool
	applyAllowed bool
	status       OTAUpdateStatus
	lastActivity time.Time
	applyDelay   time.Duration
	answered     bool
	ended        bool
	disposers    []func()
}

// Peer is the requestor of the attempt.
func (a *OTAUpdateAttempt) Peer() OTAPeer { return a.peer }

// Token is the update token of the offer; nil while the query made no
// offer.
func (a *OTAUpdateAttempt) Token() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.token)
}

// Version is the offered version; false while the query made no offer.
func (a *OTAUpdateAttempt) Version() (uint32, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.version, a.offered
}

// ApplyAllowed reports whether the requestor may apply the offered version
// under the token (OtaUpdateAttempts.ts:46-49 at effbe2151).
func (a *OTAUpdateAttempt) ApplyAllowed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.applyAllowed
}

// Status is the attempt's last status; Querying when it begins.
func (a *OTAUpdateAttempt) Status() OTAUpdateStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// LastActivity is the time of the last status change or transfer progress.
func (a *OTAUpdateAttempt) LastActivity() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity
}

// ApplyDelay is, with Applying, the delay the requestor waits out before
// it applies; zero otherwise.
func (a *OTAUpdateAttempt) ApplyDelay() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.applyDelay
}

// Answered reports whether the provider answered the query with the
// offer; only an answered attempt moves a queued update.
func (a *OTAUpdateAttempt) Answered() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.answered
}

// Ended reports whether the attempt ended.
func (a *OTAUpdateAttempt) Ended() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ended
}

// now is the attempt's clock, the system clock for the zero value.
func (a *OTAUpdateAttempt) now() time.Time { return clock.Or(a.clock).Now() }

// makeOffer records the offer, once; it allows the apply
// (OtaUpdateAttempts.ts:74-83 at effbe2151).
func (a *OTAUpdateAttempt) makeOffer(token []byte, version uint32) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.offered {
		return fmt.Errorf("core: %s already made an offer", a.stringLocked())
	}
	a.token = slices.Clone(token)
	if a.token == nil {
		a.token = []byte{}
	}
	a.version = version
	a.offered = true
	a.applyAllowed = true
	a.lastActivity = a.now()
	return nil
}

// disallowApply takes the apply right of the offer, as its consent was removed
// (OtaUpdateAttempts.ts:85-88 at effbe2151).
func (a *OTAUpdateAttempt) disallowApply() {
	a.mu.Lock()
	a.applyAllowed = false
	a.mu.Unlock()
}

// answer records that the provider answered the query with the offer
// (OtaUpdateAttempts.ts:90-93 at effbe2151).
func (a *OTAUpdateAttempt) answer() {
	a.mu.Lock()
	a.answered = true
	a.mu.Unlock()
}

// setStatus records a status; applyDelay counts only with Applying
// (OtaUpdateAttempts.ts:95-100 at effbe2151).
func (a *OTAUpdateAttempt) setStatus(status OTAUpdateStatus, applyDelay time.Duration) {
	a.mu.Lock()
	a.status = status
	a.applyDelay = 0
	if status == OTAUpdateApplying {
		a.applyDelay = applyDelay
	}
	a.lastActivity = a.now()
	a.mu.Unlock()
}

// Touch records activity that is no status change, such as BDX transfer
// progress (OtaUpdateAttempts.ts:102-105 at effbe2151). The provider calls
// it from a transfer's progress observer.
func (a *OTAUpdateAttempt) Touch() {
	a.mu.Lock()
	a.lastActivity = a.now()
	a.mu.Unlock()
}

// IsStale reports whether the requestor showed no activity for the OTA
// progress timeout, plus the delay of an apply.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts:107-110 at effbe2151
// (isStale).
func (a *OTAUpdateAttempt) IsStale(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity.Add(a.applyDelay + otaProgressTimeout).Before(now)
}

// onEnd runs fn when the attempt ends, at once when it already ended
// (OtaUpdateAttempts.ts:112-119 at effbe2151). fn runs where the end runs —
// under the owner's lock — so it must not call back into the owner.
func (a *OTAUpdateAttempt) onEnd(fn func()) {
	a.mu.Lock()
	if a.ended {
		a.mu.Unlock()
		fn()
		return
	}
	a.disposers = append(a.disposers, fn)
	a.mu.Unlock()
}

// end ends the attempt and runs its disposers; [OTAUpdateAttempts] alone calls it.
func (a *OTAUpdateAttempt) end() {
	a.mu.Lock()
	if a.ended {
		a.mu.Unlock()
		return
	}
	a.ended = true
	disposers := a.disposers
	a.disposers = nil
	a.mu.Unlock()
	for _, fn := range disposers {
		fn()
	}
}

// String names the attempt: version, node and fabric, and the update
// token's length. The token itself is a capability — it authorises
// ApplyUpdateRequest for the offered version — so, unlike matter.js's
// OtaUpdateAttempt.toString (OtaUpdateAttempts.ts:132-135 at effbe2151),
// which prints it in hex, it is never printed: the string is logged.
func (a *OTAUpdateAttempt) String() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stringLocked()
}

func (a *OTAUpdateAttempt) stringLocked() string {
	s := "OTA update"
	if a.offered {
		s += fmt.Sprintf(" to version %d", a.version)
	}
	s += fmt.Sprintf(" of node %d on fabric %d", a.peer.NodeID, a.peer.FabricIndex)
	if a.offered {
		s += fmt.Sprintf(" (token of %d bytes)", len(a.token))
	}
	return s
}

// OTAUpdateAttempts is the set of running [OTAUpdateAttempt]s of all
// requestors, with the rules matter.js's SoftwareUpdateManager decides on
// attempts alone: offer, answer and replace, the staleness of an attempt,
// the admission of a new query (rows 0, 1, 3, 4 and 5 of
// SoftwareUpdateManager.admitQuery) and the apply table
// (applyUpdate, #applyAllowed). It holds no queue: an owner with one —
// controller/softwareupdate's Manager — adds the queue's half around
// these calls, and the owner without one is [NewOTAStandaloneManager].
//
// It has no lock: every method is called with its owner's lock held, so a
// rule and the owner's queue change in one step, as matter.js changes both
// in one #mutate (SoftwareUpdateManager.ts:539-561 at effbe2151). A
// requestor has at most one answered
// attempt (OtaUpdateAttempts.ts:139-143 at effbe2151).
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts:139-181 at effbe2151
// (OtaUpdateAttempts).
type OTAUpdateAttempts struct {
	clock    clock.Clock
	attempts []*OTAUpdateAttempt
	// ended are the attempts a rule ended (EndAttempt) that the owner
	// has not taken yet (TakeEnded); none are kept with keepsNone, for an
	// owner without a queue to reset.
	ended     []*OTAUpdateAttempt
	keepsNone bool
}

// OTAUpdateAttemptsConfig is an [OTAUpdateAttempts] set's configuration.
type OTAUpdateAttemptsConfig struct {
	// Clock is the clock the attempts are timed on; nil is [clock.System].
	Clock clock.Clock
}

// NewOTAUpdateAttempts returns an empty set on cfg.Clock; the zero value
// is an empty set on the system clock too.
func NewOTAUpdateAttempts(cfg OTAUpdateAttemptsConfig) *OTAUpdateAttempts {
	return &OTAUpdateAttempts{clock: clock.Or(cfg.Clock)}
}

// otaAttemptsPerFabric is the share of running attempts one fabric's
// requestors hold; Begin ends the attempt of the fabric active longest ago
// to make room. The number is the module's (decision 134, by_design
// BD-Matter-OTAProvider-InProgressPerFabric): matter.js keeps an attempt
// until the requestor's next query, the manager's queue or the requestor's
// removal ends it, without a bound.
const otaAttemptsPerFabric = 16

// Begin starts an attempt, for a QueryImage that just arrived or an apply
// under an unknown update token.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts:146-152 at effbe2151
// (begin); the per-fabric share is the module's.
func (s *OTAUpdateAttempts) Begin(peer OTAPeer) *OTAUpdateAttempt {
	var held []*OTAUpdateAttempt
	for _, a := range s.attempts {
		if a.peer.FabricIndex == peer.FabricIndex {
			held = append(held, a)
		}
	}
	if len(held) >= otaAttemptsPerFabric {
		victim := held[0]
		for _, a := range held[1:] {
			if a.LastActivity().Before(victim.LastActivity()) {
				victim = a
			}
		}
		s.EndAttempt(victim)
	}
	a := &OTAUpdateAttempt{peer: peer, clock: s.clock, status: OTAUpdateQuerying}
	a.lastActivity = a.now()
	s.attempts = append(s.attempts, a)
	return a
}

// Find is the requestor's running attempt with an offer under token, nil
// when none (OtaUpdateAttempts.ts:160-165 at effbe2151).
func (s *OTAUpdateAttempts) Find(peer OTAPeer, token []byte) *OTAUpdateAttempt {
	for _, a := range s.Of(peer) {
		a.mu.Lock()
		match := a.offered && bytes.Equal(a.token, token)
		a.mu.Unlock()
		if match {
			return a
		}
	}
	return nil
}

// Offered are the requestor's running attempts with an offer, oldest first
// (OtaUpdateAttempts.ts:167-170 at effbe2151).
func (s *OTAUpdateAttempts) Offered(peer OTAPeer) []*OTAUpdateAttempt {
	return slices.DeleteFunc(s.Of(peer), func(a *OTAUpdateAttempt) bool {
		_, offered := a.Version()
		return !offered
	})
}

// Of are the requestor's running attempts, also those whose query made no
// offer yet, oldest first (OtaUpdateAttempts.ts:172-175 at effbe2151).
func (s *OTAUpdateAttempts) Of(peer OTAPeer) []*OTAUpdateAttempt {
	var out []*OTAUpdateAttempt
	for _, a := range s.attempts {
		if a.peer == peer {
			out = append(out, a)
		}
	}
	return out
}

// All are the running attempts, oldest first (OtaUpdateAttempts.ts:177-180 at effbe2151).
func (s *OTAUpdateAttempts) All() []*OTAUpdateAttempt { return slices.Clone(s.attempts) }

// end takes a out of the running attempts and ends it, which runs what waits for
// its end. No queue learns of it: a queued update linked to a stays as it is.
// [OTAUpdateAttempts.EndAttempt] is the end the owner's queue learns of.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts:121-130 at effbe2151
// (end).
func (s *OTAUpdateAttempts) end(a *OTAUpdateAttempt) {
	s.attempts = slices.DeleteFunc(s.attempts, func(x *OTAUpdateAttempt) bool { return x == a })
	a.end()
}

// EndAll ends every attempt, as the owner goes offline; none is kept for
// [OTAUpdateAttempts.TakeEnded], so a queued update keeps following its own.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1229-1237 at effbe2151
// (#endAllAttempts).
func (s *OTAUpdateAttempts) EndAll() {
	for _, a := range s.All() {
		s.end(a)
	}
}

// ForgetPeer ends the attempts of a requestor that is gone, its queued update
// with it; none is kept for [OTAUpdateAttempts.TakeEnded].
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:333-335 at effbe2151
// (#forgetPeer, the attempts).
func (s *OTAUpdateAttempts) ForgetPeer(peer OTAPeer) {
	for _, a := range s.Of(peer) {
		s.end(a)
	}
}

// Fail ends the attempt of an update that failed, Cancelled when it was
// Applying and with its last status otherwise. The owner's queue, which found
// the failure, settles the update itself: the attempt is not kept for
// [OTAUpdateAttempts.TakeEnded].
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1152-1157 at effbe2151
// (#failUpdate, the attempt).
func (s *OTAUpdateAttempts) Fail(a *OTAUpdateAttempt) {
	if a.Status() == OTAUpdateApplying {
		a.setStatus(OTAUpdateCancelled, 0)
	}
	s.end(a)
}

// ReportStatus records a status the provider reports of a and returns the one
// before it; recorded is false, and nothing changes, for an attempt that ended
// or whose status is one of unless. Applying is not reported here:
// [OTAUpdateAttempts.ApplyUpdate] records it with its delay.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2022-2042 at effbe2151
// (reportAttemptStatus, the attempt).
func (s *OTAUpdateAttempts) ReportStatus(a *OTAUpdateAttempt, status OTAUpdateStatus, unless ...OTAUpdateStatus) (previous OTAUpdateStatus, recorded bool) {
	previous = a.Status()
	if a.Ended() || slices.Contains(unless, previous) {
		return previous, false
	}
	a.setStatus(status, 0)
	return previous, true
}

// EndAttempt ends the attempt as a rule does, and keeps it for the owner's
// TakeEnded: matter.js's #endAttempt ends it and resets the queued update
// linked to it, which is the owner's half.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1216-1227 at effbe2151
// (#endAttempt), without the queue.
func (s *OTAUpdateAttempts) EndAttempt(a *OTAUpdateAttempt) {
	if a.Ended() {
		return
	}
	s.end(a)
	if !s.keepsNone {
		s.ended = append(s.ended, a)
	}
}

// TakeEnded returns the attempts the rules ended since the last call, in
// the order they ended, for the owner to reset the queued updates linked
// to them.
func (s *OTAUpdateAttempts) TakeEnded() []*OTAUpdateAttempt {
	out := s.ended
	s.ended = nil
	return out
}

// AnswerAttempt marks the attempt answered and ends the requestor's
// attempts it replaces.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:2068-2073 at effbe2151
// (#answerAttempt) with OtaUpdateAttempts.ts:154-158 (answer).
func (s *OTAUpdateAttempts) AnswerAttempt(a *OTAUpdateAttempt) {
	a.answer()
	for _, other := range s.Offered(a.peer) {
		if other != a {
			s.EndAttempt(other)
		}
	}
}

// EndQuery ends the query's attempt unless the provider answered the query
// with its offer.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1782-1791 at effbe2151
// (endQuery).
func (s *OTAUpdateAttempts) EndQuery(a *OTAUpdateAttempt) {
	if !a.Answered() {
		s.EndAttempt(a)
	}
}

// OfferUpdate records the offer of the query, false when the attempt
// ended meanwhile — the provider then answers NotAvailable.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1743-1761 at effbe2151
// (offerUpdate).
func (s *OTAUpdateAttempts) OfferUpdate(a *OTAUpdateAttempt, token []byte, version uint32) bool {
	if a.Ended() {
		return false
	}
	return a.makeOffer(token, version) == nil
}

// AppliedVersionOf is the version an ApplyUpdateRequest under token is about:
// newVersion, or for 0 the one offered under the token; ok is false when
// neither names one.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1899-1911 at effbe2151
// (appliedVersionOf).
func (s *OTAUpdateAttempts) AppliedVersionOf(peer OTAPeer, token []byte, newVersion uint32) (version uint32, ok bool) {
	if newVersion != 0 {
		return newVersion, true
	}
	if a := s.Find(peer, token); a != nil {
		return a.Version()
	}
	return 0, false
}

// OTAApply is what [OTAUpdateAttempts.ApplyUpdate] decided.
type OTAApply struct {
	// Allowed is Proceed, else Discontinue.
	Allowed bool
	// Attempt is the attempt the request concerns: nil for version 0 under an
	// unknown token alone.
	Attempt *OTAUpdateAttempt
	// Previous is the attempt's status before the one the decision recorded:
	// Applying for an allowed apply, Cancelled for a refused one.
	Previous OTAUpdateStatus
}

// ApplyUpdate decides an ApplyUpdateRequest and records the outcome on the
// attempt: Applying with applyDelay, or Cancelled.
//
//   - An unknown token names no offer. Version 0 is then refused; a version
//     above 0 begins an answered attempt that offers it, and is allowed.
//   - Under a known token, version 0 is the offered one. Another version than
//     the offered is refused. An attempt already Applying is allowed, as the
//     request was resent; else the offer's apply right decides, which a removed
//     consent takes.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1913-1972 at effbe2151
// (applyUpdate, #applyAllowed).
func (s *OTAUpdateAttempts) ApplyUpdate(peer OTAPeer, token []byte, newVersion uint32, applyDelay time.Duration) OTAApply {
	version, ok := s.AppliedVersionOf(peer, token, newVersion)
	if !ok {
		return OTAApply{}
	}
	a := s.Find(peer, token)
	allowed := true
	if a == nil {
		a = s.Begin(peer)
		_ = a.makeOffer(token, version) // a fresh attempt has no offer yet
		s.AnswerAttempt(a)
	} else {
		offered, _ := a.Version()
		allowed = version == offered && (a.Status() == OTAUpdateApplying || a.ApplyAllowed())
	}
	d := OTAApply{Allowed: allowed, Attempt: a, Previous: a.Status()}
	if allowed {
		a.setStatus(OTAUpdateApplying, applyDelay)
	} else {
		a.setStatus(OTAUpdateCancelled, 0)
	}
	return d
}

// OTAAdmission is what [OTAUpdateAttempts.AdmitQuery] decided.
type OTAAdmission struct {
	// Admitted is the query admitted as it stands. When CancelTransfer is
	// set it is false: the query is admitted once the owner cancelled the
	// transfer, Busy when the cancel fails.
	Admitted bool
	// Running is the requestor's first offered attempt the decision read,
	// nil when it has none.
	Running *OTAUpdateAttempt
	// CancelTransfer asks the owner to cancel the requestor's transfer
	// outside its lock — the restart row (then it ends Running with
	// EndAttempt) and the orphaned row (no attempt is left) — and then to
	// admit the query.
	CancelTransfer bool
	// NodeRestarted is set with CancelTransfer when the transfer's session
	// was last active before the query's: the requestor restarted, and an
	// owner with a queue suppresses the startUp of that restart while the
	// node has a queued update.
	NodeRestarted bool
}

// AdmitQuery decides whether a QueryImage that arrived on sessionID may
// get an offer while the requestor has an attempt with an offer or a BDX
// transfer, by the rows of matter.js's admission table that read attempts
// alone — a node never gets an offer while one of its transfers stays
// open:
//
//   - row 0: every offered attempt that is stale ends;
//   - row 1: with none left and no transfer, the query is admitted;
//   - row 1a: with none left and a transfer still open (orphaned), the
//     owner cancels the transfer and admits the query; NodeRestarted is
//     set when the transfer was last active before the query's session;
//   - rows 2 and 3: without a running transfer, the first offered attempt
//     ends and the query is admitted — returned as Running, so an owner
//     with a queue judges row 2 (an Applying attempt linked to its queued
//     update that the requestor queries below the update's target) on it;
//   - row 4: a transfer on the query's session, or one active as recently
//     as the query's session, keeps the attempt and refuses (Busy);
//   - row 5: a transfer on another session active before the query's is
//     the requestor's restart: CancelTransfer and NodeRestarted, and the
//     owner cancels the transfer outside its lock, then ends Running with
//     EndAttempt (or answers Busy when the cancel fails).
//
// transfer is the requestor's running "ota" transfer, nil when none;
// activity, when set, reports when the peer last sent on a session
// (matter.js compares the two sessions' activeTimestamp), else the
// transfer's last block stands in for its session and the query's session
// is active at now.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1801-1869 at effbe2151
// (admitQuery, the decision in its first #mutate).
func (s *OTAUpdateAttempts) AdmitQuery(peer OTAPeer, sessionID datatype.SessionID, transfer interface {
	Peer() bdx.Peer
	LastActivity() time.Time
}, activity func(sessionID datatype.SessionID) (time.Time, bool), now time.Time,
) OTAAdmission {
	for _, a := range s.Offered(peer) {
		if a.IsStale(now) {
			s.EndAttempt(a)
		}
	}
	offered := s.Offered(peer)
	if len(offered) == 0 {
		if transfer == nil {
			return OTAAdmission{Admitted: true}
		}
		// The orphaned row (:1840-1846): the transfer of the same session
		// is as recent as the query's, never older.
		restarted := transfer.Peer().SessionID != sessionID && transferOlder(transfer, sessionID, activity, now)
		return OTAAdmission{CancelTransfer: true, NodeRestarted: restarted}
	}
	running := offered[0]
	if transfer == nil {
		s.EndAttempt(running)
		return OTAAdmission{Admitted: true, Running: running}
	}
	if transfer.Peer().SessionID == sessionID || !transferOlder(transfer, sessionID, activity, now) {
		return OTAAdmission{Running: running}
	}
	return OTAAdmission{Running: running, CancelTransfer: true, NodeRestarted: true}
}

// transferOlder reports whether the transfer's session was last active
// before the query's session.
func transferOlder(transfer interface {
	Peer() bdx.Peer
	LastActivity() time.Time
}, querySessionID datatype.SessionID, activity func(datatype.SessionID) (time.Time, bool), now time.Time,
) bool {
	if activity != nil {
		t, okT := activity(transfer.Peer().SessionID)
		q, okQ := activity(querySessionID)
		if okT && okQ {
			return t.Before(q)
		}
	}
	return transfer.LastActivity().Before(now)
}

// UpdateApplied records the NotifyUpdateApplied under token: the attempt
// of the token, when one runs, is Done and ends. It returns that attempt,
// nil when the token is unknown; an owner with a queue links it before it
// judges its queued update.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1986-1996 at effbe2151
// (#updateApplied, the attempt).
func (s *OTAUpdateAttempts) UpdateApplied(peer OTAPeer, token []byte) *OTAUpdateAttempt {
	a := s.Find(peer, token)
	if a == nil {
		return nil
	}
	a.setStatus(OTAUpdateDone, 0)
	s.end(a)
	return a
}

// RemoveConsent applies the removal of the requestor's consent to its
// attempts: an attempt without an offer ends (its query then answers
// NotAvailable), and an offer of version — of any version when all is
// set — loses its apply right.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1670-1692 at effbe2151
// (removeConsent, the attempts).
func (s *OTAUpdateAttempts) RemoveConsent(peer OTAPeer, version uint32, all bool) {
	for _, a := range s.Of(peer) {
		v, offered := a.Version()
		switch {
		case !offered:
			s.end(a)
		case all || v == version:
			a.disallowApply()
		}
	}
}

// DropFabric ends the attempts of a removed fabric's requestors and
// returns those requestors, ascending by node id, so the owner withdraws
// their transfer scope: a later fabric that receives the index inherits
// none of them (decision 167). matter.js ends nothing at a fabric's
// removal.
func (s *OTAUpdateAttempts) DropFabric(fabricIndex datatype.FabricIndex) []OTAPeer {
	var peers []OTAPeer
	for _, a := range s.All() {
		if a.peer.FabricIndex == fabricIndex {
			peers = append(peers, a.peer)
			s.EndAttempt(a)
		}
	}
	slices.SortFunc(peers, func(a, b OTAPeer) int {
		switch {
		case a.NodeID < b.NodeID:
			return -1
		case a.NodeID > b.NodeID:
			return 1
		}
		return 0
	})
	return slices.Compact(peers)
}

// Fabrics are the fabrics of the running attempts, ascending.
func (s *OTAUpdateAttempts) Fabrics() []datatype.FabricIndex {
	out := make([]datatype.FabricIndex, 0, len(s.attempts))
	for _, a := range s.attempts {
		out = append(out, a.peer.FabricIndex)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
