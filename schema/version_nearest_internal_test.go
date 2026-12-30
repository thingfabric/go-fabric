// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

import (
	"strings"
	"testing"
)

// TestNearestProfile: a peer is described in its own line, whatever its
// patch, else in the older of the lines beside it, never below the oldest
// nor above the newest.
func TestNearestProfile(t *testing.T) {
	t.Parallel()
	older := &VersionProfile{line: "1.6", specificationVersion: 0x0106_0100}
	newer := &VersionProfile{line: "1.8", specificationVersion: 0x0108_0000}
	for peer, want := range map[uint32]*VersionProfile{
		0:           older, // states none
		0x0103_0000: older,
		0x0106_0000: older, // an older patch
		0x0106_0200: older,
		0x0107_0000: older, // between the two
		0x0108_0000: newer,
		0x0108_0100: newer,
		0x0109_0000: newer,
		0x0200_0000: newer,
	} {
		if got := nearestProfile([]*VersionProfile{older, newer}, peer); got != want {
			t.Errorf("a peer at 0x%08X is described in %s, want %s", peer, got.line, want.line)
		}
	}
	for _, p := range versionProfiles {
		if got := VersionProfileNearest(p.specificationVersion); got != p {
			t.Errorf("a peer at %s is described in %s", p.line, got.line)
		}
	}
}

// TestHolds: only the profile itself is a version's own; another and a
// missing one are named.
func TestHolds(t *testing.T) {
	t.Parallel()
	own, other := &VersionProfile{line: "1.6"}, &VersionProfile{line: "1.8"}
	if err := own.Holds(own); err != nil {
		t.Errorf("its own: %v", err)
	}
	if err := own.Holds(other); err == nil || !strings.Contains(err.Error(), "schema: Matter 1.8, not 1.6") {
		t.Errorf("another: %v", err)
	}
	if err := own.Holds(nil); err == nil || !strings.Contains(err.Error(), "no Matter version") {
		t.Errorf("none: %v", err)
	}
}
