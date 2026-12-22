// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"
)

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
