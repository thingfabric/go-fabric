// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sessionparams

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Intervals are the MRP intervals a node reports in its session
// parameters, in either role: SESSION_IDLE_INTERVAL, SESSION_ACTIVE_INTERVAL
// and SESSION_ACTIVE_THRESHOLD. A zero field is the Matter default
// ([Intervals.Resolved]). Mirrors matter.js's one type for both roles,
// SessionIntervals (packages/protocol/src/session/SessionIntervals.ts:11-34),
// which SessionParameters extends (SessionParameters.ts:25).
type Intervals struct {
	// Idle is SESSION_IDLE_INTERVAL; 0 is [DefaultIdleInterval].
	Idle time.Duration
	// Active is SESSION_ACTIVE_INTERVAL; 0 is [DefaultActiveInterval].
	Active time.Duration
	// ActiveThreshold is SESSION_ACTIVE_THRESHOLD; 0 is
	// [DefaultActiveThreshold]. At most [MaxActiveThreshold].
	ActiveThreshold time.Duration
}

// The Matter defaults, as matter.js SessionIntervals.ts:45-49 states them.
const (
	DefaultIdleInterval    = 500 * time.Millisecond
	DefaultActiveInterval  = 300 * time.Millisecond
	DefaultActiveThreshold = 4 * time.Second
)

// MaxActiveThreshold is the largest active threshold a node may state:
// matter.js SessionIntervals.ts:63 (maxActiveThreshold = Millis(65535)),
// the width of the uint16 field.
const MaxActiveThreshold = 65535 * time.Millisecond

// maxInterval is the largest idle or active interval the uint32
// milliseconds of the wire carry.
const maxInterval = time.Duration(math.MaxUint32) * time.Millisecond

// ErrActiveThresholdTooLarge is the refusal of an active threshold above
// [MaxActiveThreshold]. Mirrors matter.js SessionManager.ts:63-69
// (assertActiveThreshold throws an ImplementationError), which the
// constructor (:305) and the sessionParameters setter (:454-456) call.
var ErrActiveThresholdTooLarge = errors.New("sessionparams: active threshold above 65535 ms")

// ErrIntervalNotRepresentable is the refusal of an interval the session
// parameters cannot carry: negative, not whole milliseconds, or above the
// uint32 milliseconds of the field. This module's own rule — matter.js
// leaves the idle and active intervals unbounded (SessionManager.ts:59-62)
// and checks only the active threshold.
var ErrIntervalNotRepresentable = errors.New("sessionparams: interval not representable")

// Validate returns every reason the session parameters cannot carry i,
// joined; nil when they can.
func (i Intervals) Validate() error {
	var errs []error
	for _, f := range []struct {
		name  string
		v     time.Duration
		upper time.Duration
	}{
		{"Idle", i.Idle, maxInterval},
		{"Active", i.Active, maxInterval},
		{"ActiveThreshold", i.ActiveThreshold, maxInterval},
	} {
		if f.v < 0 || f.v > f.upper || f.v%time.Millisecond != 0 {
			errs = append(errs, fmt.Errorf("%w: %s %v is not whole milliseconds from 0 to %v", ErrIntervalNotRepresentable, f.name, f.v, f.upper))
		}
	}
	if i.ActiveThreshold > MaxActiveThreshold {
		errs = append(errs, fmt.Errorf("%w: ActiveThreshold %v", ErrActiveThresholdTooLarge, i.ActiveThreshold))
	}
	return errors.Join(errs...)
}

// Resolved is i with each zero field at its default. Mirrors matter.js
// SessionIntervals.ts:36-42.
func (i Intervals) Resolved() Intervals {
	if i.Idle == 0 {
		i.Idle = DefaultIdleInterval
	}
	if i.Active == 0 {
		i.Active = DefaultActiveInterval
	}
	if i.ActiveThreshold == 0 {
		i.ActiveThreshold = DefaultActiveThreshold
	}
	return i
}

// Apply writes the resolved i into p's three interval fields. A value
// [Intervals.Validate] refuses is clamped to the field.
func (i Intervals) Apply(p *Parameters) {
	r := i.Resolved()
	p.SessionIdleInterval = uint32(clampMillis(r.Idle, maxInterval))                      //nolint:gosec // clamped to the uint32 range
	p.SessionActiveInterval = uint32(clampMillis(r.Active, maxInterval))                  //nolint:gosec // clamped to the uint32 range
	p.SessionActiveThreshold = uint16(clampMillis(r.ActiveThreshold, MaxActiveThreshold)) //nolint:gosec // clamped to the uint16 range
}

// clampMillis is d in whole milliseconds, bounded to 0..upper.
func clampMillis(d, upper time.Duration) int64 {
	d = min(max(d, 0), upper)
	return int64(d / time.Millisecond)
}
