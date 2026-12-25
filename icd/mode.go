// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/icd-management/IcdMode.ts (matter.js) — pin lifts are followed function by function.

package icd

import (
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
)

// Mode is the device's logical idle/active mode — distinct from the ICD
// operating mode SIT/LIT. Mirrors matter.js IcdMode.ts:9-12 (IcdMode).
type Mode uint8

// The two modes.
const (
	// ModeIdle is the mode before Start, after Stop and after EnterIdle.
	ModeIdle Mode = iota
	// ModeActive is the mode Start, NoteActivity on an idle device and
	// RequestActive enter.
	ModeActive
)

// String is the mode's matter.js name.
func (m Mode) String() string {
	if m == ModeActive {
		return "active"
	}
	return "idle"
}

// ModeOptions configures a [ModeState] (IcdModeStateOptions,
// IcdMode.ts:14-25).
type ModeOptions struct {
	// ActiveModeDuration is the shortest active window after entering
	// active mode (Core §9.16.6.2).
	ActiveModeDuration time.Duration
	// ActiveModeThreshold is the extension of the active window each
	// network activity grants (Core §9.16.6.3).
	ActiveModeThreshold time.Duration
	// OnActiveEntered is where the device sends its Check-Ins. It runs at each
	// wake, and once at power-up.
	OnActiveEntered func()
	// OnIdleEntered runs on every active→idle transition.
	OnIdleEntered func()
	// OnMayEnterIdle tells the host that nothing keeps the device awake any
	// more. The mode stays active until the host acts on it.
	OnMayEnterIdle func()
	// Clock times the active window; nil is the system clock.
	Clock clock.Clock
}

// ModeState is the device's ICD idle/active mode, driven from outside: it
// never cycles on its own. Its one timer, the active window, only signals
// OnMayEnterIdle; every transition comes from Start, Stop, EnterIdle,
// RequestActive or NoteActivity. A window is never shortened. A module node
// never truly sleeps and stays reachable; the mode models the logical state
// for the specification, a controller's view and the host's power hooks
// (Core §9.15.1, §9.16).
//
// The callbacks run on the goroutine of the call that caused them (the
// window's timer for OnMayEnterIdle), after the state's lock is released.
//
// Mirrors matter.js node/src/behaviors/icd-management/IcdMode.ts:37-152
// (IcdModeState).
type ModeState struct {
	opts  ModeOptions
	clock clock.Clock

	// mu guards mode, running, activeUntil, timer and gen.
	mu          sync.Mutex
	mode        Mode
	running     bool
	activeUntil time.Duration // the [clock.MonotonicOf] reading the window ends at
	timer       clock.Timer
	gen         uint64 // the armed window's generation; a stale timer fire checks it
}

// NewModeState returns an idle, stopped mode machine.
func NewModeState(opts ModeOptions) *ModeState {
	return &ModeState{opts: opts, clock: clock.Or(opts.Clock)}
}

// Mode is the current mode (IcdMode.ts:57-59).
func (s *ModeState) Mode() Mode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// IsActive reports active mode (IcdMode.ts:61-63).
func (s *ModeState) IsActive() bool { return s.Mode() == ModeActive }

// Start is called when the node goes online. The device is active first, for
// ActiveModeDuration; a second call does nothing. Mirrors IcdMode.ts:66-72
// (start).
func (s *ModeState) Start() {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.enterActiveLocked(s.opts.ActiveModeDuration, clock.MonotonicOf(s.clock))
	s.mu.Unlock()
	s.call(s.opts.OnActiveEntered)
}

// Stop is called when the node goes offline. The host hears nothing of it: no
// OnIdleEntered, although the mode is idle afterwards. Mirrors
// IcdMode.ts:75-79 (stop).
func (s *ModeState) Stop() {
	s.mu.Lock()
	s.running = false
	s.stopTimerLocked()
	s.mode = ModeIdle
	s.mu.Unlock()
}

// Close is Stop (IcdMode.ts:120-122, Symbol.dispose).
func (s *ModeState) Close() { s.Stop() }

// NoteActivity is called for every message. It gives the device another
// ActiveModeThreshold from now, and does nothing while stopped. Mirrors
// IcdMode.ts:82-91 (noteActivity).
func (s *ModeState) NoteActivity() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	now := clock.MonotonicOf(s.clock)
	woke := s.mode == ModeIdle
	if woke {
		s.enterActiveLocked(s.opts.ActiveModeThreshold, now)
	} else {
		s.scheduleActiveForLocked(s.opts.ActiveModeThreshold, now)
	}
	s.mu.Unlock()
	if woke {
		s.call(s.opts.OnActiveEntered)
	}
}

// RequestActive serves StayActiveRequest and the host. The result is what the
// device can promise, d or what was left if that is more, in whole
// milliseconds; zero while stopped. Mirrors IcdMode.ts:97-108 (requestActive).
func (s *ModeState) RequestActive(d time.Duration) time.Duration {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return 0
	}
	now := clock.MonotonicOf(s.clock) // one reading: the promise and the window share it
	woke := s.mode == ModeIdle
	if woke {
		s.enterActiveLocked(d, now)
	} else {
		s.scheduleActiveForLocked(d, now)
	}
	remaining := s.remainingLocked(now).Truncate(time.Millisecond) // Millis.floor
	s.mu.Unlock()
	if woke {
		s.call(s.opts.OnActiveEntered)
	}
	return remaining
}

// EnterIdle ends the active window at once, for the host or a test harness.
// Mirrors IcdMode.ts:111-118 (enterIdle).
func (s *ModeState) EnterIdle() {
	s.mu.Lock()
	if !s.running || s.mode == ModeIdle {
		s.mu.Unlock()
		return
	}
	s.stopTimerLocked()
	s.mode = ModeIdle
	s.mu.Unlock()
	s.call(s.opts.OnIdleEntered)
}

// remainingLocked is the active window left at now, never negative
// (IcdMode.ts:124-126, #remainingActive).
func (s *ModeState) remainingLocked(now time.Duration) time.Duration {
	return max(s.activeUntil-now, 0)
}

// enterActiveLocked enters active mode for at least max(ActiveModeDuration,
// forAtLeast) from now; the caller reports OnActiveEntered after unlocking
// (IcdMode.ts:128-133, #enterActive).
func (s *ModeState) enterActiveLocked(forAtLeast time.Duration, now time.Duration) {
	s.mode = ModeActive
	s.activeUntil = -1 // so that the call below starts from now
	s.scheduleActiveForLocked(max(s.opts.ActiveModeDuration, forAtLeast), now)
}

// scheduleActiveForLocked sets activeUntil and its timer; a call that would
// bring the end forward changes nothing (IcdMode.ts:136-146,
// #scheduleActiveFor).
func (s *ModeState) scheduleActiveForLocked(fromNow time.Duration, now time.Duration) {
	candidate := now + fromNow
	if candidate <= s.activeUntil {
		return
	}
	s.activeUntil = candidate
	s.stopTimerLocked()
	s.gen++
	gen := s.gen
	s.timer = s.clock.AfterFunc(s.remainingLocked(now), func() { s.windowExpired(gen) })
}

func (s *ModeState) stopTimerLocked() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.gen++
}

// windowExpired signals OnMayEnterIdle and changes nothing else
// (IcdMode.ts:148-151, #onWindowExpired).
func (s *ModeState) windowExpired(gen uint64) {
	s.mu.Lock()
	if gen != s.gen {
		s.mu.Unlock()
		return
	}
	s.timer = nil
	s.mu.Unlock()
	s.call(s.opts.OnMayEnterIdle)
}

func (*ModeState) call(fn func()) {
	if fn != nil {
		fn()
	}
}
