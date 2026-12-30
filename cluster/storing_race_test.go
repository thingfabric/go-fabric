// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build race

package cluster_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestAFreeLockIsNoHold: the race detector's build refuses a hold of a lock
// nobody holds, and a change told in one after its lock was released.
func TestAFreeLockIsNoHold(t *testing.T) {
	t.Parallel()
	var c counter
	refused := func(name string, use func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: no panic", name)
			}
		}()
		use()
	}
	refused("Locked with a free lock", func() { c.Locked(&c.mu) })
	c.mu.Lock()
	st := c.Locked(&c.mu)
	c.mu.Unlock()
	refused("told after the release", func() { st.NotifyValues(t.Context(), contract.OriginHostSet, nil, 1) })
	st.Unlock()
}
