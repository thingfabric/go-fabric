// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package store_test

import (
	"testing"

	"thingfabric.dev/go-fabric/store"
)

// TestFabricPendingString: each state's name, and a value outside them
// named by its number rather than as one of them.
func TestFabricPendingString(t *testing.T) {
	for p, want := range map[store.FabricPending]string{
		store.FabricCommitted:     "committed",
		store.FabricPendingAdd:    "pending add",
		store.FabricPendingUpdate: "pending update",
		store.FabricPending(9):    "FabricPending(9)",
	} {
		if got := p.String(); got != want {
			t.Errorf("%d: %q, want %q", int(p), got, want)
		}
	}
}
