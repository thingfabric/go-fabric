// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge_test

import (
	"bytes"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"

	"thingfabric.dev/go-fabric/bridge"
)

// ─── RandomDiscriminator ─────────────────────────────────────────────────────

func TestRandomDiscriminator_HighBitsClear(t *testing.T) {
	t.Parallel()
	for i := range 100 {
		d, err := bridge.RandomDiscriminator()
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if d > 0x0FFF {
			t.Errorf("iteration %d: discriminator 0x%X exceeds 12-bit range (0x0FFF)", i, d)
		}
	}
}

// ─── RandomPasscode ───────────────────────────────────────────────────────────

func TestRandomPasscode_RangeAndInvalidSet(t *testing.T) {
	t.Parallel()
	invalid := map[uint32]struct{}{
		0:        {},
		11111111: {},
		22222222: {},
		33333333: {},
		44444444: {},
		55555555: {},
		66666666: {},
		77777777: {},
		88888888: {},
		99999999: {},
		12345678: {},
		87654321: {},
	}
	for i := range 200 {
		p, err := bridge.RandomPasscode()
		if err != nil {
			t.Fatalf("iteration %d: unexpected error: %v", i, err)
		}
		if p > 99999998 {
			t.Errorf("iteration %d: passcode %d exceeds 99999998", i, p)
		}
		if _, bad := invalid[p]; bad {
			t.Errorf("iteration %d: passcode %d is in the invalid set", i, p)
		}
	}
}

// ─── RandomSalt ───────────────────────────────────────────────────────────────

func TestRandomSalt_Length(t *testing.T) {
	t.Parallel()
	s1, err := bridge.RandomSalt()
	if err != nil {
		t.Fatalf("first RandomSalt: unexpected error: %v", err)
	}
	if len(s1) != 32 {
		t.Errorf("len(salt) = %d, want 32", len(s1))
	}

	s2, err := bridge.RandomSalt()
	if err != nil {
		t.Fatalf("second RandomSalt: unexpected error: %v", err)
	}
	if bytes.Equal(s1, s2) {
		t.Error("two RandomSalt calls returned identical values (probability 1/2^128 — almost certainly a bug)")
	}
}

// TestCommissioningWindow_TransitionNamesItsWindow: each callback is handed
// the state its own transition left, with the generation of its window — what
// a host that attaches the configured acceptor for an own or a basic window
// records — also when a callback before it already closed the window.
func TestCommissioningWindow_TransitionNamesItsWindow(t *testing.T) {
	t.Parallel()
	w := bridge.NewDisarmedWindowForTest()
	w.OnTransition(func(st bridge.WindowState) {
		if st.Open && st.Generation == 2 {
			w.CloseFor(bridge.WindowClosedByHost)
		}
	})
	type seen struct {
		open       bool
		generation uint64
	}
	var got []seen
	w.OnTransition(func(st bridge.WindowState) { got = append(got, seen{st.Open, st.Generation}) })
	if err := w.OpenOwnWindow(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.OpenWindow(t.Context(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600, Kind: core.WindowKindBasic}); err != nil {
		t.Fatal(err)
	}
	want := []seen{{true, 1}, {false, 1}, {false, 2}, {true, 2}}
	if !slices.Equal(got, want) {
		t.Fatalf("transitions %v, want %v", got, want)
	}
}
