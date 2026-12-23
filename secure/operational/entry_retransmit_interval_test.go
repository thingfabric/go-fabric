// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package operational_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// The peer of a new Entry counts as active, though nothing came from it yet:
// in matter.js every secure session has an active timestamp from the start
// (NodeSession.ts:130 at effbe2151), and chip's mLastPeerActivityTime starts
// at now (SecureSession.h:349 at 043d5633). So without advertised hints the
// base is the spec SESSION_ACTIVE_INTERVAL default (300ms), and the idle
// default (500ms) once the active threshold is over.
func TestEntry_RetransmitBaseInterval_FreshCountsThePeerActive(t *testing.T) {
	t.Parallel()
	m := operational.NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m.SetClock(clk)
	e, err := openSigmaFresh(m, 1, 10, 20, testKeys())
	if err != nil {
		t.Fatalf("OpenFromSigma: %v", err)
	}
	if got := e.PeerMRPSchedule().BaseInterval(); got != 300*time.Millisecond {
		t.Errorf("RetransmitBaseInterval (fresh entry) = %v, want 300ms (SessionActiveIntervalDefault)", got)
	}
	// The threshold is judged on the clock's elapsed reading, not on the
	// caller's time argument.
	clk.Advance(5 * time.Second)
	if got := e.PeerMRPSchedule().BaseInterval(); got != 500*time.Millisecond {
		t.Errorf("RetransmitBaseInterval (past the 4s threshold) = %v, want 500ms (SessionIdleIntervalDefault)", got)
	}
}

// TestEntry_RetransmitBaseInterval_ActiveAfterMarkActiveRx verifies
// that once the peer's MRP hints are recorded at open AND the peer has sent a
// message (MarkActiveRx), RetransmitBaseInterval switches to the
// peer's advertised active interval.
func TestEntry_RetransmitBaseInterval_ActiveAfterMarkActiveRx(t *testing.T) {
	t.Parallel()
	m := operational.NewManager()
	e, err := openSigmaAdvertised(m, 1, 10, 20, testKeys(), &sessionparams.Parameters{SessionIdleInterval: 5000, SessionActiveInterval: 1000, SessionActiveThreshold: 2000})
	if err != nil {
		t.Fatalf("OpenEstablishing: %v", err)
	}
	e.MarkActiveRx()
	got := e.PeerMRPSchedule().BaseInterval()
	if got != 1000*time.Millisecond {
		t.Errorf("RetransmitBaseInterval (active peer) = %v, want 1000ms (peer active interval)", got)
	}
}

// TestEntry_RetransmitBaseInterval_IdleWithoutRx verifies that without
// inbound activity the peer turns idle once its active threshold has
// passed since the session's creation.
func TestEntry_RetransmitBaseInterval_IdleWithoutRx(t *testing.T) {
	t.Parallel()
	m := operational.NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m.SetClock(clk)
	e, err := openSigmaAdvertised(m, 1, 10, 20, testKeys(), &sessionparams.Parameters{SessionIdleInterval: 5000, SessionActiveInterval: 1000, SessionActiveThreshold: 2000})
	if err != nil {
		t.Fatalf("OpenEstablishing: %v", err)
	}
	// No MarkActiveRx call; the 2s threshold has passed since creation.
	clk.Advance(3 * time.Second)
	got := e.PeerMRPSchedule().BaseInterval()
	if got != 5000*time.Millisecond {
		t.Errorf("RetransmitBaseInterval (no peer rx yet) = %v, want 5000ms (peer idle interval)", got)
	}
}

// TestEntry_RetransmitBaseInterval_MarkActiveTxDoesNotFlipToActive
// verifies that outbound-only traffic (MarkActiveTx) does NOT count
// as peer activity for the active/idle determination — only inbound
// decrypts (MarkActiveRx) do. Mirrors chip SecureSession's distinct
// GetLastPeerActivityTime (Rx-only) vs the general last-activity
// timestamp (Rx+Tx) used for idle-session eviction.
func TestEntry_RetransmitBaseInterval_MarkActiveTxDoesNotFlipToActive(t *testing.T) {
	t.Parallel()
	m := operational.NewManager()
	clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
	m.SetClock(clk)
	e, err := openSigmaAdvertised(m, 1, 10, 20, testKeys(), &sessionparams.Parameters{SessionIdleInterval: 5000, SessionActiveInterval: 1000, SessionActiveThreshold: 2000})
	if err != nil {
		t.Fatalf("OpenEstablishing: %v", err)
	}
	clk.Set(clk.Now().Add(3 * time.Second)) // past the 2s threshold since creation
	e.MarkActiveTx()
	got := e.PeerMRPSchedule().BaseInterval()
	if got != 5000*time.Millisecond {
		t.Errorf("RetransmitBaseInterval (Tx-only entry) = %v, want 5000ms (idle) — MarkActiveTx must not flip peer-active state", got)
	}
}
