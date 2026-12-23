// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package sessionparams_test

import (
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// TestIntervalsDefaultsParityMatterJS holds the defaults to matter.js
// SessionIntervals.ts:45-49 at effbe2151 (500 ms, 300 ms, 4 s) and the
// resolution of an unstated field to them (:36-42).
func TestIntervalsDefaultsParityMatterJS(t *testing.T) {
	t.Parallel()
	want := sessionparams.Intervals{Idle: 500 * time.Millisecond, Active: 300 * time.Millisecond, ActiveThreshold: 4000 * time.Millisecond}
	if got := (sessionparams.Intervals{}).Resolved(); got != want {
		t.Errorf("zero Resolved = %+v, want %+v", got, want)
	}
	stated := sessionparams.Intervals{Idle: time.Second}
	if got := stated.Resolved(); got.Idle != time.Second || got.Active != want.Active || got.ActiveThreshold != want.ActiveThreshold {
		t.Errorf("partly stated Resolved = %+v", got)
	}
	var p sessionparams.Parameters
	sessionparams.Intervals{}.Apply(&p)
	if p.SessionIdleInterval != 500 || p.SessionActiveInterval != 300 || p.SessionActiveThreshold != 4000 {
		t.Errorf("Apply wrote %d/%d/%d", p.SessionIdleInterval, p.SessionActiveInterval, p.SessionActiveThreshold)
	}
}

// TestIntervalsActiveThresholdBoundParityMatterJS holds the one bound
// matter.js checks: an active threshold above 65535 ms
// (SessionIntervals.ts:63, maxActiveThreshold) is refused
// (SessionManager.ts:63-69, assertActiveThreshold); 65535 ms itself passes.
func TestIntervalsActiveThresholdBoundParityMatterJS(t *testing.T) {
	t.Parallel()
	if sessionparams.MaxActiveThreshold != 65535*time.Millisecond {
		t.Errorf("MaxActiveThreshold = %v", sessionparams.MaxActiveThreshold)
	}
	if err := (sessionparams.Intervals{ActiveThreshold: 65535 * time.Millisecond}).Validate(); err != nil {
		t.Errorf("65535 ms: %v", err)
	}
	err := sessionparams.Intervals{ActiveThreshold: 65536 * time.Millisecond}.Validate()
	if !errors.Is(err, sessionparams.ErrActiveThresholdTooLarge) || errors.Is(err, sessionparams.ErrIntervalNotRepresentable) {
		t.Errorf("65536 ms: %v, want ErrActiveThresholdTooLarge alone", err)
	}
}

// TestIntervalsUnboundedParityMatterJS holds the idle and active intervals
// to matter.js's absence of a bound (SessionManager.ts:59-62): a large
// whole-millisecond interval passes.
func TestIntervalsUnboundedParityMatterJS(t *testing.T) {
	t.Parallel()
	if err := (sessionparams.Intervals{Idle: 24 * time.Hour, Active: 24 * time.Hour}).Validate(); err != nil {
		t.Errorf("a day: %v", err)
	}
}

// TestIntervalsRepresentable holds this module's own bounds, which are no
// mirror: the wire carries whole milliseconds in a uint32, so a negative
// value, a fraction of a millisecond and an interval above the uint32
// range are refused — each with its own error, joined.
func TestIntervalsRepresentable(t *testing.T) {
	t.Parallel()
	for _, c := range []sessionparams.Intervals{
		{Idle: -time.Millisecond},
		{Active: time.Millisecond + time.Microsecond},
		{Idle: time.Duration(1<<32) * time.Millisecond},
		{ActiveThreshold: -time.Millisecond},
	} {
		if err := c.Validate(); !errors.Is(err, sessionparams.ErrIntervalNotRepresentable) {
			t.Errorf("%+v: %v, want ErrIntervalNotRepresentable", c, err)
		}
	}
	err := sessionparams.Intervals{Idle: -1, Active: -1}.Validate()
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) || len(joined.Unwrap()) != 2 {
		t.Errorf("two bad fields: %v, want two joined errors", err)
	}
}
