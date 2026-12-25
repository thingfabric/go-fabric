// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import "testing"

// TestRandomInitialSessionID_InRangeAndVaries asserts the allocator
// seed is drawn from [1, 0xFFFF] and is not a fixed constant, as matter.js
// seeds (SessionManager.ts:306 at
// effbe2151, crypto.randomUint16 % ID_SPACE_UPPER_BOUND + 1;
// ID_SPACE_UPPER_BOUND = 0xffff, SessionManager.ts:200).
func TestRandomInitialSessionID_InRangeAndVaries(t *testing.T) {
	t.Parallel()
	seen := make(map[uint16]bool)
	for range 256 {
		id := randomInitialSessionID()
		if id == 0 {
			t.Fatalf("randomInitialSessionID() = %d, want in [1, 0xFFFF]", id)
		}
		seen[uint16(id)] = true
	}
	if len(seen) < 2 {
		t.Fatalf("randomInitialSessionID() produced %d distinct values over 256 draws; want a randomized seed", len(seen))
	}
}

// TestNewManager_SeedsRandomInitialSessionID asserts a fresh manager
// does not deterministically begin allocating session ids at 1 — it
// seeds a random start like matter.js SessionManager.ts:306 at effbe2151.
func TestNewManager_SeedsRandomInitialSessionID(t *testing.T) {
	t.Parallel()
	seen := make(map[uint16]bool)
	for range 64 {
		m := NewManager()
		if m.nextID == 0 {
			t.Fatalf("NewManager nextID = %d, want in [1, 0xFFFF]", m.nextID)
		}
		seen[uint16(m.nextID)] = true
	}
	if len(seen) < 2 {
		t.Fatalf("NewManager seeded the same nextID across 64 constructions; want randomized")
	}
}
