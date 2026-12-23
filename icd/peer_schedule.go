// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/icd/IcdPeerSchedule.ts (matter.js) — pin lifts are followed function by function.

package icd

import "time"

// CheckInMargin is how late a Check-In may be before it counts as missed. The
// device wakes with some jitter; a lost Check-In is not sent again, so there
// is nothing else to wait for. Mirrors matter.js IcdPeerSchedule.ts:28
// (CHECK_IN_MARGIN).
const CheckInMargin = 10 * time.Second

// Timings are what the schedule calculates with, all three attributes of ICD
// Management (IcdPeerSchedule.ts:92-96).
type Timings struct {
	ActiveModeThreshold time.Duration
	ActiveModeDuration  time.Duration
	IdleModeDuration    time.Duration
}

// DefaultTimings are the timings of a peer whose ICD Management state is
// not known (IcdPeerSchedule.ts:30-34, DEFAULT_TIMINGS).
var DefaultTimings = Timings{ActiveModeThreshold: 5 * time.Second, IdleModeDuration: 30 * time.Second}

// PeerSchedule estimates a LIT ICD peer's rhythm from outside: until when it
// can be reached, and by when it has to be heard of again. Its input is what
// the controller sees of the peer (the Note methods) and the peer's timings.
// Each note keeps the peer active for some time and none cuts that short. No
// back-off is assumed, as chip's default strategy has none; a peer with one
// looks late.
//
// Callers pass the time — readings of whichever clock they keep it on, as
// matter.js's Timestamp: [PeerWakefulness] passes the monotonic reading, so a
// step of the wall clock moves no deadline; the schedule holds no timer. Not
// safe for concurrent use; [PeerWakefulness] guards it.
//
// Mirrors matter.js packages/protocol/src/icd/IcdPeerSchedule.ts:23-88
// (Core §9.15.1.3.2.3, §9.16.6.2-3).
type PeerSchedule struct {
	timings     Timings
	activeUntil time.Time // zero before any activity
	set         bool
}

// NewPeerSchedule returns a schedule with [DefaultTimings].
func NewPeerSchedule() *PeerSchedule { return &PeerSchedule{timings: DefaultTimings} }

// Timings are the schedule's timings (IcdPeerSchedule.ts:39-41).
func (s *PeerSchedule) Timings() Timings { return s.timings }

// SetTimings replaces them (IcdPeerSchedule.ts:43-45).
func (s *PeerSchedule) SetTimings(t Timings) { s.timings = t }

// ActiveUntil is an estimate, from the timings and what was last heard of the
// peer. Without the latter ok is false (IcdPeerSchedule.ts:48-50).
func (s *PeerSchedule) ActiveUntil() (t time.Time, ok bool) { return s.activeUntil, s.set }

// NextCheckInDue is ActiveUntil plus the IdleWindow
// (IcdPeerSchedule.ts:53-58).
func (s *PeerSchedule) NextCheckInDue() (t time.Time, ok bool) {
	if !s.set {
		return time.Time{}, false
	}
	return s.activeUntil.Add(s.IdleWindow()), true
}

// IdleWindow bounds the peer's silence: IdleModeDuration and the margin
// (IcdPeerSchedule.ts:61-63).
func (s *PeerSchedule) IdleWindow() time.Duration { return s.timings.IdleModeDuration + CheckInMargin }

// NoteCheckIn is for a Check-In, the sign that the peer has just woken: it is
// active for ActiveModeDuration, or for its threshold if that is longer. chip
// does not add the two up, though the specification could be read so. The
// threshold is the Check-In's own if it had one. Mirrors
// IcdPeerSchedule.ts:66-70.
func (s *PeerSchedule) NoteCheckIn(now time.Time, threshold *time.Duration) {
	t := s.timings.ActiveModeThreshold
	if threshold != nil {
		t = *threshold
	}
	s.extendActive(now, max(s.timings.ActiveModeDuration, t))
}

// NoteActive counts ActiveModeThreshold from now (IcdPeerSchedule.ts:73-75).
func (s *PeerSchedule) NoteActive(now time.Time) { s.extendActive(now, s.timings.ActiveModeThreshold) }

// NoteStayActive records a StayActive promise (IcdPeerSchedule.ts:78-80).
func (s *PeerSchedule) NoteStayActive(now time.Time, promised time.Duration) {
	s.extendActive(now, promised)
}

// extendActive never shortens active mode (IcdPeerSchedule.ts:82-87).
func (s *PeerSchedule) extendActive(now time.Time, d time.Duration) {
	until := now.Add(d)
	if !s.set || until.After(s.activeUntil) {
		s.activeUntil, s.set = until, true
	}
}
