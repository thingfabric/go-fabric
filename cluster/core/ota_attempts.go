// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts (matter.js) — pin lifts are followed function by function.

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

// OTAUpdateAttempt follows one requestor through one update, from its
// QueryImage over the provider's offer, which has one update token, to the
// end. It also begins with an ApplyUpdateRequest whose token no attempt has.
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

// Token identifies the offer in the requestor's apply and notify; it is nil
// before there is one (OtaUpdateAttempts.ts:36-39 at effbe2151, the getter of #token).
func (a *OTAUpdateAttempt) Token() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.token)
}

// Version is the software version on offer, with false before there is one
// (OtaUpdateAttempts.ts:41-44 at effbe2151, the getter of #version).
func (a *OTAUpdateAttempt) Version() (uint32, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.version, a.offered
}

// ApplyAllowed reports whether an apply of the offered version is admitted
// with the attempt's token (OtaUpdateAttempts.ts:46-49 at effbe2151).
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

// LastActivity is when the requestor was last seen to do something: its status
// moved, or a block of the image went out (OtaUpdateAttempts.ts:55-58 at effbe2151, lastActivity).
func (a *OTAUpdateAttempt) LastActivity() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity
}

// ApplyDelay is how long an applying requestor was told to hold the update back;
// it is zero in every other status (OtaUpdateAttempts.ts:60-63 at effbe2151, applyDelay).
func (a *OTAUpdateAttempt) ApplyDelay() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.applyDelay
}

// Answered reports whether the offer went out in the answer to the query.
// Until then the attempt does not move a queued update.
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

// makeOffer gives the attempt its offer, which it gets once, and with it the
// right to apply (OtaUpdateAttempts.ts:74-83 at effbe2151).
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

// answer notes that the offer is in the query's answer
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

// Touch keeps the attempt from going stale without a new status, as a running
// transfer does (OtaUpdateAttempts.ts:102-105 at effbe2151). The provider calls
// it from a transfer's progress observer.
func (a *OTAUpdateAttempt) Touch() {
	a.mu.Lock()
	a.lastActivity = a.now()
	a.mu.Unlock()
}

// IsStale reports whether the attempt has been silent for too long: the OTA
// progress timeout since [OTAUpdateAttempt.LastActivity], to which an apply
// adds its own delay.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/OtaUpdateAttempts.ts:107-110 at effbe2151
// (isStale).
func (a *OTAUpdateAttempt) IsStale(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastActivity.Add(a.applyDelay + otaProgressTimeout).Before(now)
}

// onEnd has fn run at the attempt's end, or now if that is past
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

// end marks the attempt ended and calls what onEnd collected; [OTAUpdateAttempts]
// alone calls it.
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
// requestor has at most one answered attempt (OtaUpdateAttempts.ts:139-143 at
// effbe2151).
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
// requestors hold; Begin ends the attempt active longest ago to make room, one of
// the asking requestor's if it has any, else one of the fabric's. The number is the module's (by_design
// BD-Matter-OTAProvider-InProgressPerFabric): matter.js keeps an attempt
// until the requestor's next query, the manager's queue or the requestor's
// removal ends it, without a bound.
const otaAttemptsPerFabric = 16

// Begin makes a new attempt: at a QueryImage, or at an apply whose token
// belongs to none.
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
		if own := s.Of(peer); len(own) > 0 {
			held = own
		}
		s.EndAttempt(slices.MinFunc(held, func(a, b *OTAUpdateAttempt) int { return a.LastActivity().Compare(b.LastActivity()) }))
	}
	a := &OTAUpdateAttempt{peer: peer, clock: s.clock, status: OTAUpdateQuerying}
	a.lastActivity = a.now()
	s.attempts = append(s.attempts, a)
	return a
}

// Find is the requestor's attempt whose offer has token and that has not
// ended, else nil (OtaUpdateAttempts.ts:160-165 at effbe2151).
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

// Of are the requestor's attempts that have not ended, with an offer or
// without, oldest first (OtaUpdateAttempts.ts:172-175 at effbe2151).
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

// AnswerAttempt sets the attempt answered and ends what it replaces, the
// requestor's other attempts that have an offer.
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

// EndQuery ends the attempt of a query whose answer carried no offer.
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

// OTATransfer is a requestor's running BDX transfer as the admission of a query
// reads it; *bdx.ServerSession is one.
type OTATransfer interface {
	Peer() bdx.Peer
	LastActivity() time.Time
}

// OTAAdmission is the decision on a QueryImage of a requestor that may have an
// offer or a transfer already.
type OTAAdmission struct {
	// Admitted: the query is admitted as it stands.
	Admitted bool
	// CancelTransfer: the query is admitted once the requestor's transfer is
	// cancelled, and answered Busy when it cannot be. With neither set the
	// answer is Busy.
	CancelTransfer bool
	// Running is the requestor's first offered attempt the decision read, nil
	// when it has none. It has ended when the query is Admitted, and ends with
	// the transfer under CancelTransfer.
	Running *OTAUpdateAttempt
	// NodeRestarted is set with CancelTransfer when the transfer's session was
	// last active before the query's: the requestor restarted.
	NodeRestarted bool
}

// OTAQueryAdmission is what [OTAUpdateAttempts.AdmitQuery] needs of the owner of
// the attempts. Lock, Unlock, Transfer and Cancel are required.
type OTAQueryAdmission struct {
	// Lock and Unlock are the owner's lock, which guards the attempts; the
	// caller of AdmitQuery does not hold it.
	Lock, Unlock func()
	// Transfer is the requestor's running "ota" transfer, nil for none. It runs
	// under the lock.
	Transfer func() OTATransfer
	// SessionActivity reports when the peer last sent on a session, false for
	// one it does not know. nil, or a session it does not know: the transfer's
	// last block stands in for its session's activity, and the query's session is
	// active now.
	SessionActivity func(sessionID datatype.SessionID) (time.Time, bool)
	// Cancel withdraws the requestor's transfer scope and ends its transfer. It
	// runs without the lock.
	Cancel func() error
	// Decided, when set, hears the decision, and Cancelled the one whose
	// transfer was cancelled, once Running has ended; both run under the lock. An
	// owner with a queue settles its queued update there.
	Decided, Cancelled func(OTAAdmission)
}

// AdmitQuery reports whether a QueryImage of peer that arrived on sessionID may get
// an offer. A requestor never gets one while a transfer of it stays open: false is
// answered Busy. The decision ([OTAUpdateAttempts.decideQuery]) is made under
// the owner's lock, the transfer cancelled outside it, and the attempt ended
// under it again.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1802-1897 at effbe2151
// (admitQuery).
func (s *OTAUpdateAttempts) AdmitQuery(peer OTAPeer, sessionID datatype.SessionID, owner OTAQueryAdmission) bool {
	owner.Lock()
	d := s.decideQuery(peer, sessionID, owner.Transfer(), owner.SessionActivity, clock.Or(s.clock).Now())
	if owner.Decided != nil {
		owner.Decided(d)
	}
	owner.Unlock()
	if !d.CancelTransfer {
		return d.Admitted
	}
	if owner.Cancel() != nil {
		return false
	}
	owner.Lock()
	defer owner.Unlock()
	if d.Running != nil {
		s.EndAttempt(d.Running)
	}
	if owner.Cancelled != nil {
		owner.Cancelled(d)
	}
	return true
}

// decideQuery is the table of the admission. The requestor's stale offers end
// first. Then:
//
//   - no transfer: its first offered attempt ends, if there is one, and the
//     query is admitted;
//   - a transfer, and a query that names no session (0): Busy. Whether the
//     requestor restarted cannot be told;
//   - a transfer and no offer: the transfer is orphaned and is cancelled;
//   - a transfer on the query's session, or on one active as recently: Busy;
//   - a transfer on a session older than the query's: the requestor
//     restarted, and the transfer is cancelled.
//
// Mirrors matter.js packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1826-1869 at effbe2151
// (admitQuery, its first #mutate), whose query always has a session.
func (s *OTAUpdateAttempts) decideQuery(peer OTAPeer, sessionID datatype.SessionID, transfer OTATransfer, activity func(datatype.SessionID) (time.Time, bool), now time.Time) OTAAdmission {
	for _, a := range s.Offered(peer) {
		if a.IsStale(now) {
			s.EndAttempt(a)
		}
	}
	var d OTAAdmission
	if offered := s.Offered(peer); len(offered) > 0 {
		d.Running = offered[0]
	}
	if transfer == nil {
		if d.Running != nil {
			s.EndAttempt(d.Running)
		}
		d.Admitted = true
		return d
	}
	if sessionID == 0 {
		return d
	}
	// A transfer of the query's own session is as recent as the query.
	d.NodeRestarted = transfer.Peer().SessionID != sessionID && transferOlder(transfer, sessionID, activity, now)
	d.CancelTransfer = d.NodeRestarted || d.Running == nil
	return d
}

// transferOlder reports whether the transfer's session was last active
// before the query's session.
func transferOlder(transfer OTATransfer, querySessionID datatype.SessionID, activity func(datatype.SessionID) (time.Time, bool), now time.Time) bool {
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
// none of them. matter.js ends nothing at a fabric's removal.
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
