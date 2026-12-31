// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build race

package changetx_test

import (
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// TestAStoreWithoutItsLockPanics: the race run names a server that tells a change
// in no hold of the lock its stores are ordered by — one that never took it, and one
// that released it before it was done.
func TestAStoreWithoutItsLockPanics(t *testing.T) {
	t.Parallel()
	var c changetx.Changes
	var l sync.Mutex
	if !panics(func() { changetx.Locked(&c, &l) }) {
		t.Error("a hold of a free lock passed")
	}
	l.Lock()
	st := changetx.Locked(&c, &l)
	l.Unlock()
	if !panics(func() { st.NotifyValues(t.Context(), byHost, []contract.AttributeValue{from(1, 0, 1)}) }) {
		t.Error("a change after the lock was released passed")
	}
	if !l.TryLock() {
		t.Error("the check left the lock taken")
	}
}
