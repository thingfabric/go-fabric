// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package setup

import "testing"

// TestVerhoeffParityMatterJS mirrors
// packages/general/test/math/VerhoeffTest.ts:10-16 at effbe2151
// (computeChecksum "236" is 3): the check digit a manual pairing code
// closes with (verhoeffCheck).
func TestVerhoeffParityMatterJS(t *testing.T) {
	t.Parallel()
	if got, err := verhoeffCheck("236"); err != nil || got != 3 {
		t.Fatalf("verhoeffCheck(236) = %d, %v; want 3", got, err)
	}
}
