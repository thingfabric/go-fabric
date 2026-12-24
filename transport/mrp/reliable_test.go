// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mrp

import "testing"

// TestUsesMRP is matter.js usesMrp, Session.ts:368-370, as a truth table.
func TestUsesMRP(t *testing.T) {
	cases := []struct {
		supports, reliable, want bool
	}{
		{true, false, true},   // unicast over UDP
		{true, true, false},   // unicast over TCP
		{false, false, false}, // group session
		{false, true, false},
	}
	for _, c := range cases {
		if got := UsesMRP(c.supports, c.reliable); got != c.want {
			t.Errorf("UsesMRP(%v, %v) = %v, want %v", c.supports, c.reliable, got, c.want)
		}
	}
}
