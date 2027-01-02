// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/icd/IcdPeerWakefulness.ts (matter.js) — pin lifts are followed function by function.

package icd

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/internal/outbox"
)

// AwaitResult is what ended an [PeerWakefulness.AwaitAwake].
type AwaitResult uint8

// The outcomes. matter.js has the first three and answers "awake" for the
// other two as well (IcdPeerWakefulness.ts:56-66;
// BD-Matter-ICDClient-HoldEndsWithRegistration).
const (
	// AwaitAwakeResult: the peer is awake.
	AwaitAwakeResult AwaitResult = iota
	// AwaitTimeout: the timeout passed first.
	AwaitTimeout
	// AwaitAborted: the context ended first.
	AwaitAborted
	// AwaitNotNeeded: the peer needs no awaiting any more, since it left the
	// LIT mode. It did not check in, but it can be reached now.
	AwaitNotNeeded
	// AwaitEnded: nobody awaits the peer any more, since its registration
	// ended, it was removed or its table was closed. It sleeps on, as far as
	// is known.
	AwaitEnded
)

// PeerWakefulness is what the controller knows of a LIT ICD peer's sleep. A
// sender asks Awake: the peer listens now, by [PeerSchedule]'s estimate. A
// user interface asks Available, false once a Check-In is overdue; under a
// subscription ([PeerWakefulness.HoldSubscription]) reports take the place of
// Check-Ins and it stays true. Before anything was heard both are false. For a
// peer that is no LIT (RequiresAwait false) both are true, and no timer runs.
// The two deadlines come from a [PeerSchedule] fed the clock's monotonic
// reading ([clock.MonotonicOf]), so a step of the wall clock moves neither:
// matter.js feeds its schedule Time.nowUs (IcdPeerWakefulness.ts:148, :154,
// :160) and compares on it (:100, :116, :226 at 2fc8945be). The timers run on
// the injected clock. Every callback runs outside the wakefulness's lock, on
// the goroutine of the change (a timer's for an expiry) — or, while the
// callbacks of an earlier change still run, on that change's goroutine after
// them: changes reach the observers one after the other, in the order they
// happened, so the value an observer saw last is the state's. A change's
// method may therefore return before its callbacks ran. Safe for concurrent
// use.
// Mirrors matter.js packages/protocol/src/icd/IcdPeerWakefulness.ts:35-272;
// its observables are the On… registrations and the signal channels.
type PeerWakefulness struct {
	clock clock.Clock

	// mu guards every field below; deliver runs the callbacks after it is
	// released, in the order the changes happened.
	mu            sync.Mutex
	awake         bool
	available     bool
	awakeEdge     *awakeEdge    // ends at the next awake emit
	modeEdge      chan struct{} // closed at the next operating-mode emit
	schedule      *PeerSchedule
	subscriptions map[uint64]struct{}
	nextHold      uint64
	requiresAwait bool
	suspended     bool
	closed        bool
	// lapsed is set where the registration ended while the peer slept, until
	// the next one: a wait that begins meanwhile ends as one that ran then.
	lapsed       bool
	awakeTimer   clock.Timer
	availTimer   clock.Timer
	gen          uint64
	observers    map[uint64]wakeObserver
	nextObserver uint64
	// outbox holds the changes not yet told, each with the observers
	// registered when it happened.
	outbox outbox.Queue
}

// awakeEdge is what a wait for the peer's wake waits on. by is set before
// done is closed and never after, so a waiter learns what ended its own wait,
// whatever happened to the peer since.
type awakeEdge struct {
	done chan struct{}
	by   AwaitResult
}

func newAwakeEdge() *awakeEdge { return &awakeEdge{done: make(chan struct{})} }

type wakeObserver struct {
	awake, available, mode func(bool)
	missed                 func()
}

// event is one emission, delivered after the lock is released.
type event struct {
	kind  uint8 // 0 awake, 1 available, 2 mode, 3 missed
	value bool
}

// NewPeerWakefulness returns the wakefulness of a peer that needs no
// awaiting: awake and available (IcdPeerWakefulness.ts:36-48). nil clock
// is the system clock.
func NewPeerWakefulness(c clock.Clock) *PeerWakefulness {
	return &PeerWakefulness{
		clock: clock.Or(c), awake: true, available: true,
		awakeEdge: newAwakeEdge(), modeEdge: make(chan struct{}),
		schedule: NewPeerSchedule(), subscriptions: map[uint64]struct{}{},
		observers: map[uint64]wakeObserver{},
	}
}

// Awake is the estimate whether a message sent now reaches the peer
// (IcdPeerWakefulness.ts:51-53).
func (w *PeerWakefulness) Awake() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.awake
}

// AwakeSignal returns the awake state and a channel closed at its next
// emission — a change, or the forced emission of a peer that stops being
// awaited.
func (w *PeerWakefulness) AwakeSignal() (awake bool, next <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.awake, w.awakeEdge.done
}

// Available reports not-offline (IcdPeerWakefulness.ts:69-71).
func (w *PeerWakefulness) Available() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.available
}

// ModeSignal returns a channel closed at the next flip of RequiresAwait —
// a SIT⇄LIT change of the peer's operating mode, on which a sustained
// subscription recreates itself. Suspend and Resume do not close it
// (IcdPeerWakefulness.ts:73-80).
func (w *PeerWakefulness) ModeSignal() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.modeEdge
}

// AwaitAwake blocks a sender until the peer is reachable, for timeout at most
// by the wakefulness's clock (IcdPeerWakefulness.ts:56-66). The result is what
// ended the wait, as it was at that moment: a peer that changes again before
// the caller runs does not change it. A peer that slept when its registration
// ended is [AwaitEnded] also for a wait that begins after that, until the peer
// is registered again.
func (w *PeerWakefulness) AwaitAwake(ctx context.Context, timeout time.Duration) AwaitResult {
	w.mu.Lock()
	awake, lapsed, next := w.awake, w.lapsed, w.awakeEdge
	w.mu.Unlock()
	switch {
	case lapsed:
		return AwaitEnded
	case awake:
		return AwaitAwakeResult
	}
	t := w.clock.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-next.done:
		return next.by
	case <-t.C():
		return AwaitTimeout
	case <-ctx.Done():
		return AwaitAborted
	}
}

// Observer registrations. Each returns its unsubscribe function.

// OnAwakeChanged registers fn for every awake emission.
func (w *PeerWakefulness) OnAwakeChanged(fn func(awake bool)) (unsubscribe func()) {
	return w.observe(wakeObserver{awake: fn})
}

// OnAvailableChanged registers fn for every available emission.
func (w *PeerWakefulness) OnAvailableChanged(fn func(available bool)) (unsubscribe func()) {
	return w.observe(wakeObserver{available: fn})
}

// OnOperatingModeChanged registers fn for every RequiresAwait flip.
func (w *PeerWakefulness) OnOperatingModeChanged(fn func(requiresAwait bool)) (unsubscribe func()) {
	return w.observe(wakeObserver{mode: fn})
}

// OnCheckInMissed registers fn for the moment a peer becomes unavailable by
// silence, and by nothing else (IcdPeerWakefulness.ts:82-88).
func (w *PeerWakefulness) OnCheckInMissed(fn func()) (unsubscribe func()) {
	return w.observe(wakeObserver{missed: fn})
}

func (w *PeerWakefulness) observe(o wakeObserver) func() {
	w.mu.Lock()
	id := w.nextObserver
	w.nextObserver++
	w.observers[id] = o
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		delete(w.observers, id)
		w.mu.Unlock()
	}
}

// NextCheckInDue is the time to show a user, on the wall clock. ok is false if
// there is nothing to show, no Check-In being expected or one overdue already
// (IcdPeerWakefulness.ts:95-104). The deadline is kept on the
// monotonic reading and converted at the current wall-clock offset, like
// matter.js's IcdClient.nextExpectedCheckin
// (packages/node/src/behavior/system/icd/IcdClient.ts:83-87 at 2fc8945be).
func (w *PeerWakefulness) NextCheckInDue() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	due, ok := w.nextCheckInDueLocked()
	if !ok {
		return time.Time{}, false
	}
	return clock.WallOf(w.clock, due.Sub(monotonicEpoch)), true
}

// nextCheckInDueLocked is the deadline on the monotonic reading
// ([PeerWakefulness.now]).
func (w *PeerWakefulness) nextCheckInDueLocked() (time.Time, bool) {
	if !w.awaitingLocked() || len(w.subscriptions) > 0 {
		return time.Time{}, false
	}
	due, ok := w.schedule.NextCheckInDue()
	if !ok || !due.After(w.now()) {
		return time.Time{}, false
	}
	return due, true
}

// NextCheckInWithin is the timeout to give [PeerWakefulness.AwaitAwake]
// without a better idea. It covers one whole IdleWindow, more if the next
// Check-In is due later (IcdPeerWakefulness.ts:110-117).
func (w *PeerWakefulness) NextCheckInWithin() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	idle := w.schedule.IdleWindow()
	due, ok := w.nextCheckInDueLocked()
	if !ok {
		return idle
	}
	return max(due.Sub(w.now()), idle)
}

// RequiresAwait reports a peer the controller awaits: a LIT peer
// (IcdPeerWakefulness.ts:119-121).
func (w *PeerWakefulness) RequiresAwait() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requiresAwait
}

// SetRequiresAwait flips the peer between awaited (LIT) and not. Awaited,
// the timers re-arm from the observed activity without counting a passed
// deadline as missed; not awaited, the timers stop and awake and available
// are emitted true, releasing a consumer parked on either edge. Every flip
// emits the operating-mode change. Mirrors IcdPeerWakefulness.ts:123-138.
func (w *PeerWakefulness) SetRequiresAwait(v bool) {
	w.mu.Lock()
	w.deliver(w.setRequiresAwaitLocked(v))
}

// SetOperatingMode is SetRequiresAwait and, when active is true, NoteActive in
// one step. A peer that reports its flip into LIT is awake at that moment.
// matter.js makes both changes without an await in between, so its sustained
// subscription, which the flip wakes, finds the peer awake and recreates at
// once. With two calls here a recreation could run between them and wait for a
// peer that seems asleep.
// Observers get the events in matter.js's order: the flip's, the mode
// change, then the activity's. In Go they are delivered after both
// changes, so an observer of the mode change already reads the activity
// (Awake reports true for a peer flipped into LIT with active true).
//
// Mirrors matter.js, at 2fc8945be, requiresAwait then noteActive in one synchronous step:
// packages/node/src/behavior/system/icd/IcdClient.ts:166-178 (#onOperatingModeChanged, LIT and online)
// packages/node/src/behavior/system/icd/IcdClient.ts:747-806 (#feedFabricIcd, on seed)
func (w *PeerWakefulness) SetOperatingMode(requiresAwait, active bool) {
	w.mu.Lock()
	evs := w.setRequiresAwaitLocked(requiresAwait)
	if active {
		w.schedule.NoteActive(w.now())
		evs = append(evs, w.refreshLocked(true)...)
	}
	w.deliver(evs)
}

// setRequiresAwaitLocked is SetRequiresAwait's change under w.mu; it
// returns the events to deliver, none for a no-op set
// (IcdPeerWakefulness.ts:124-126).
func (w *PeerWakefulness) setRequiresAwaitLocked(v bool) []event {
	if v == w.requiresAwait {
		return nil
	}
	w.requiresAwait = v
	var evs []event
	if v {
		evs = w.refreshLocked(false)
	} else {
		w.cancelTimersLocked()
		evs = append(evs, w.emitAwakeLocked(true, AwaitNotNeeded), w.emitAvailableLocked(true))
	}
	close(w.modeEdge)
	w.modeEdge = make(chan struct{})
	return append(evs, event{kind: 2, value: v})
}

// SetTimings replaces the peer's timings (IcdPeerWakefulness.ts:141-144).
func (w *PeerWakefulness) SetTimings(t Timings) {
	w.mu.Lock()
	w.schedule.SetTimings(t)
	w.deliver(w.refreshLocked(true))
}

// NoteCheckIn records a Check-In with the threshold it carried, nil for
// the configured one (IcdPeerWakefulness.ts:147-150).
func (w *PeerWakefulness) NoteCheckIn(threshold *time.Duration) {
	w.mu.Lock()
	w.schedule.NoteCheckIn(w.now(), threshold)
	w.deliver(w.refreshLocked(true))
}

// NoteActive is called for a message from the peer
// (IcdPeerWakefulness.ts:153-156).
func (w *PeerWakefulness) NoteActive() {
	w.mu.Lock()
	w.schedule.NoteActive(w.now())
	w.deliver(w.refreshLocked(true))
}

// NoteStayActive records a StayActive promise (IcdPeerWakefulness.ts:159-162).
func (w *PeerWakefulness) NoteStayActive(promised time.Duration) {
	w.mu.Lock()
	w.schedule.NoteStayActive(w.now(), promised)
	w.deliver(w.refreshLocked(true))
}

// HoldSubscription is called for the life of a subscription to the peer. The
// subscription itself notices when the peer is gone, so the Check-In deadline
// is off meanwhile. release may be called twice
// (IcdPeerWakefulness.ts:168-179).
func (w *PeerWakefulness) HoldSubscription() (release func()) {
	w.mu.Lock()
	h := w.nextHold
	w.nextHold++
	w.subscriptions[h] = struct{}{}
	w.deliver(w.refreshLocked(true))
	return func() {
		w.mu.Lock()
		if _, ok := w.subscriptions[h]; !ok {
			w.mu.Unlock()
			return
		}
		delete(w.subscriptions, h)
		w.deliver(w.refreshLocked(true))
	}
}

// Suspend is for a peer whose registration ended. Its Check-Ins mean nothing
// now, so whoever waits for one is released, by awake and available emitted
// true; an [PeerWakefulness.AwaitAwake] ends with [AwaitEnded]. The schedule
// stays for Resume (IcdPeerWakefulness.ts:185-191).
func (w *PeerWakefulness) Suspend() {
	w.suspend()
	w.tell()
}

// suspend is Suspend without its callbacks, which [PeerWakefulness.tell] runs.
func (w *PeerWakefulness) suspend() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.noteLocked(w.suspendLocked())
}

func (w *PeerWakefulness) suspendLocked() []event {
	w.suspended = true
	w.lapsed = w.lapsed || !w.awake
	w.cancelTimersLocked()
	return []event{w.emitAwakeLocked(true, AwaitEnded), w.emitAvailableLocked(true)}
}

// Resume awaits the peer again after Suspend; a deadline that passed
// meanwhile makes it unavailable without a missed Check-In
// (IcdPeerWakefulness.ts:194-200).
func (w *PeerWakefulness) Resume() {
	w.resume()
	w.tell()
}

// resume is Resume without its callbacks.
func (w *PeerWakefulness) resume() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.suspended || w.closed {
		return
	}
	w.suspended, w.lapsed = false, false
	w.noteLocked(w.refreshLocked(false))
}

// Close suspends for good; nothing arms a timer again
// (IcdPeerWakefulness.ts:203-207).
func (w *PeerWakefulness) Close() {
	w.close()
	w.tell()
}

// close is Close without its callbacks.
func (w *PeerWakefulness) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	clear(w.subscriptions)
	w.noteLocked(w.suspendLocked())
}

// monotonicEpoch anchors the schedule's times: a time.Time the monotonic
// reading is an offset from.
var monotonicEpoch = time.Unix(0, 0)

// now is the clock's monotonic reading as a time on [monotonicEpoch] — the
// schedule's clock, matter.js's Time.nowUs. For a clock without a
// monotonic reading it is the wall reading ([clock.MonotonicOf]).
func (w *PeerWakefulness) now() time.Time { return monotonicEpoch.Add(clock.MonotonicOf(w.clock)) }

func (w *PeerWakefulness) awaitingLocked() bool { return w.requiresAwait && !w.suspended }

// refreshLocked follows every change of the schedule: it compares both
// deadlines with the clock and arms timers for those ahead
// (IcdPeerWakefulness.ts:221-244). reportMissed is false where awaiting
// begins; OnCheckInMissed is for a Check-In somebody waited for.
func (w *PeerWakefulness) refreshLocked(reportMissed bool) []event {
	if !w.awaitingLocked() {
		return nil
	}
	now := w.now()
	activeUntil, active := w.schedule.ActiveUntil()
	due, hasDue := w.schedule.NextCheckInDue()
	if len(w.subscriptions) > 0 {
		hasDue = false
	}
	w.gen++
	gen := w.gen
	w.awakeTimer = w.rearmLocked(w.awakeTimer, activeUntil, active, now, func() { w.expired(gen, false) })
	w.availTimer = w.rearmLocked(w.availTimer, due, hasDue, now, func() { w.expired(gen, true) })
	var evs []event
	evs = appendEvent(evs, w.setAwakeLocked(active && activeUntil.After(now)))
	available := len(w.subscriptions) > 0 || (hasDue && due.After(now))
	missed := reportMissed && !available && hasDue && w.available
	evs = appendEvent(evs, w.setAvailableLocked(available))
	if missed {
		evs = append(evs, event{kind: 3})
	}
	return evs
}

func appendEvent(evs []event, e *event) []event {
	if e != nil {
		evs = append(evs, *e)
	}
	return evs
}

// expired is a timer's fire: awake ends, or the Check-In is missed.
func (w *PeerWakefulness) expired(gen uint64, availability bool) {
	w.mu.Lock()
	if gen != w.gen || !w.awaitingLocked() {
		w.mu.Unlock()
		return
	}
	var evs []event
	if availability {
		w.availTimer = nil
		evs = appendEvent(evs, w.setAvailableLocked(false))
		evs = append(evs, event{kind: 3})
	} else {
		w.awakeTimer = nil
		evs = appendEvent(evs, w.setAwakeLocked(false))
	}
	w.deliver(evs)
}

func (w *PeerWakefulness) rearmLocked(t clock.Timer, at time.Time, ok bool, now time.Time, fire func()) clock.Timer {
	if t != nil {
		t.Stop()
	}
	if !ok || !at.After(now) {
		return nil
	}
	return w.clock.AfterFunc(at.Sub(now), fire)
}

func (w *PeerWakefulness) cancelTimersLocked() {
	w.gen++
	if w.awakeTimer != nil {
		w.awakeTimer.Stop()
		w.awakeTimer = nil
	}
	if w.availTimer != nil {
		w.availTimer.Stop()
		w.availTimer = nil
	}
}

// setAwakeLocked emits only a change (IcdPeerWakefulness.ts:261-265).
func (w *PeerWakefulness) setAwakeLocked(v bool) *event {
	if w.awake == v {
		return nil
	}
	e := w.emitAwakeLocked(v, AwaitAwakeResult)
	return &e
}

func (w *PeerWakefulness) setAvailableLocked(v bool) *event {
	if w.available == v {
		return nil
	}
	e := w.emitAvailableLocked(v)
	return &e
}

// emitAwakeLocked emits even an unchanged value — the force-emit that
// releases a parked consumer. by is the answer to a wait it ends: a wait runs
// while the peer sleeps, and then the next emission is of true.
func (w *PeerWakefulness) emitAwakeLocked(v bool, by AwaitResult) event {
	w.awake = v
	w.awakeEdge.by = by
	close(w.awakeEdge.done)
	w.awakeEdge = newAwakeEdge()
	return event{kind: 0, value: v}
}

func (w *PeerWakefulness) emitAvailableLocked(v bool) event {
	w.available = v
	return event{kind: 1, value: v}
}

// deliver releases the lock the caller holds and runs the callbacks of evs
// — after those of every earlier change, in the order the changes happened;
// a callback that changes the state again has its change told behind its
// own. A callback that panics keeps the rest of its change from being told;
// the next change's delivery tells what waited behind it.
func (w *PeerWakefulness) deliver(evs []event) {
	w.noteLocked(evs)
	w.mu.Unlock()
	w.tell()
}

// tell runs the callbacks of the changes noted. The caller holds no lock.
func (w *PeerWakefulness) tell() { w.outbox.Deliver(false) }

// noteLocked puts a change's events in the order they are told in.
func (w *PeerWakefulness) noteLocked(evs []event) {
	if len(evs) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(w.observers))
	obs := make([]wakeObserver, len(ids))
	for i, id := range ids {
		obs[i] = w.observers[id]
	}
	w.outbox.Add(func() { runCallbacks(evs, obs) })
}

// runCallbacks runs one change's callbacks in order: per event, every
// observer.
func runCallbacks(evs []event, obs []wakeObserver) {
	for _, e := range evs {
		for _, o := range obs {
			switch {
			case e.kind == 0 && o.awake != nil:
				o.awake(e.value)
			case e.kind == 1 && o.available != nil:
				o.available(e.value)
			case e.kind == 2 && o.mode != nil:
				o.mode(e.value)
			case e.kind == 3 && o.missed != nil:
				o.missed()
			}
		}
	}
}
