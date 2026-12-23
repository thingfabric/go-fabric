// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestTableHandsAnEntryToOneTaker: what [exchangeRouting] builds on — a value
// stored under one session's exchange is no other session's, a swap returns the
// one before, and of the callers that take an entry one gets it.
func TestTableHandsAnEntryToOneTaker(t *testing.T) {
	t.Parallel()
	var waits table[mrp.ExchangeKey, chan statusAnswer]
	key, beside := mrp.ExchangeKey{SessionID: 1, ExchangeID: 42}, mrp.ExchangeKey{SessionID: 2, ExchangeID: 42}
	first, second := make(chan statusAnswer, 1), make(chan statusAnswer, 1)
	if _, held := waits.Swap(key, first); held {
		t.Error("the first swap returned an entry")
	}
	if _, held := waits.Load(beside); held {
		t.Error("another session finds the entry under the same exchange id")
	}
	if previous, held := waits.Swap(key, second); !held || previous != first {
		t.Error("the second swap did not return the first entry")
	}
	var took atomic.Int32
	var takers sync.WaitGroup
	for range 8 {
		takers.Go(func() {
			if ch, held := waits.LoadAndDelete(key); held && ch == second {
				took.Add(1)
			}
		})
	}
	takers.Wait()
	if took.Load() != 1 {
		t.Errorf("%d callers took the entry, want 1", took.Load())
	}
	for range onSession(&waits, 1) {
		t.Error("an entry is left")
	}
}
