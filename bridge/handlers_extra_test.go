// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// White-box tests for the CaseAdapter and OperationalSessionLookup methods
// not covered by the existing handlers_test.go: SetResponder, snapshotResponder
// (the descriptor resolver: session_descriptor_test.go).
// Lives in package bridge to access unexported types.

import (
	"testing"

	"thingfabric.dev/go-fabric/secure/sigma"
)

// ─── CaseAdapter.SetResponder / snapshotResponder ────────────────────────────

func TestCaseAdapter_SetResponder_Nil(t *testing.T) {
	t.Parallel()
	a := NewCaseAdapter(nil)
	a.SetResponder(nil)
	if a.snapshotResponder() != nil {
		t.Error("snapshotResponder: expected nil after SetResponder(nil)")
	}
}

func TestCaseAdapter_SetResponder_RoundTrip(t *testing.T) {
	t.Parallel()
	r := &sigma.Responder{}
	a := NewCaseAdapter(nil)
	a.SetResponder(r)
	if got := a.snapshotResponder(); got != r {
		t.Errorf("snapshotResponder: want %p, got %p", r, got)
	}
}

func TestCaseAdapter_SetResponder_Replaces(t *testing.T) {
	t.Parallel()
	r1 := &sigma.Responder{}
	r2 := &sigma.Responder{}
	a := NewCaseAdapter(r1)
	a.SetResponder(r2)
	if got := a.snapshotResponder(); got != r2 {
		t.Errorf("snapshotResponder after replace: want r2, got %p", got)
	}
}

// ─── randPBKDFRandom ─────────────────────────────────────────────────────────

// TestRandPBKDFRandom_NonZero verifies that randPBKDFRandom returns a
// fixed-size array of crypto/rand bytes (in practice non-zero on any sane OS).
func TestRandPBKDFRandom_NonZero(t *testing.T) {
	t.Parallel()
	r := randPBKDFRandom()
	// The returned value must be exactly spake2.PBKDFRandomSize bytes (the
	// function returns a fixed-size array, so len is always correct by type).
	allZero := true
	for _, b := range r {
		if b != 0 {
			allZero = false
			break
		}
	}
	// crypto/rand on Linux virtually never produces all-zero output.
	// Call it 3 times so a fluke zero-array becomes astronomically unlikely.
	if allZero {
		r2 := randPBKDFRandom()
		r3 := randPBKDFRandom()
		allZero = true
		for _, b := range r2 {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			allZero = true
			for _, b := range r3 {
				if b != 0 {
					allZero = false
					break
				}
			}
		}
	}
	if allZero {
		t.Error("randPBKDFRandom: all three results were all-zero (crypto/rand broken?)")
	}
}
