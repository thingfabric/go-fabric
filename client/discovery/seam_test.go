// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// The functions below are the only place in the package's tests that knows
// how the cache runs its work and which containers it keeps its state in;
// every other test goes through them or through the exported methods.

// inTurn runs fn as one turn of the cache — the unit in which one exported
// call, one received packet or one timer runs — and returns once fn and
// everything it caused have run.
func inTurn(t *testing.T, n *Names, fn func()) {
	t.Helper()
	if err := n.loop.call(fn); err != nil {
		t.Fatalf("turn: %v", err)
	}
}

// settled waits until the turns begun so far have ended; on a closed cache
// they have.
func settled(n *Names) { _ = n.loop.call(func() {}) }

// receiveNow processes one response as the cache's reader does; a closed
// cache takes none.
func receiveNow(n *Names, r mdns.QueryResponse) {
	n.loop.post(func() { n.handleMessage(r) })
}

// nameCount is how many names the cache holds, those without a record
// included.
func nameCount(t *testing.T, n *Names) (count int) {
	t.Helper()
	inTurn(t, n, func() { count = n.names.len() })
	return count
}

// deviceCount is how many devices the scanner keeps, those without an
// address included.
func deviceCount(t *testing.T, s *Scanner) (count int) {
	t.Helper()
	inTurn(t, s.names, func() { count = s.cache.len() })
	return count
}

// speculativeCount is how many pointed-to instances the scanner asks for.
func speculativeCount(t *testing.T, s *Scanner) (count int) {
	t.Helper()
	inTurn(t, s.names, func() { count = s.speculative.len() })
	return count
}

// newBrowse is a browse of service type st that has not started.
func newBrowse(n *Names, st string) *browse {
	return &browse{n: n, st: st, instances: newOmap[string, *browsed](), hosts: map[string]bool{}}
}

// instanceCount is how many instances the browse follows.
func instanceCount(t *testing.T, b *browse) (count int) {
	t.Helper()
	inTurn(t, b.n, func() { count = b.instances.len() })
	return count
}

// changeObservers is how many observers follow the changes of svc.
func changeObservers(t *testing.T, svc *Service) (count int) {
	t.Helper()
	inTurn(t, svc.names, func() { count = len(svc.changed) })
	return count
}

// TestSeam_ClosedCacheRunsNothing: a closed cache takes no more turns, and
// says so to its own code.
func TestSeam_ClosedCacheRunsNothing(t *testing.T) {
	t.Parallel()
	n, _, _ := testNames(t)
	_ = n.Close()
	if err := n.loop.call(func() { t.Error("ran") }); !errors.Is(err, ErrClosed) {
		t.Fatalf("a turn on a closed cache: %v", err)
	}
	if n.loop.post(func() { t.Error("ran") }) {
		t.Fatal("a closed cache accepted work")
	}
}
