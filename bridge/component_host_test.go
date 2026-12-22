// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"sync"
	"testing"
)

// underWriterPressure runs drive while another goroutine keeps taking and
// releasing the Bridge's write lock; a drive that stalls hangs the test
// until the test binary's timeout, which dumps every goroutine. It is the
// frame of each component's host-callback test (ADR 0005, amendment of
// 2026-12-11). What it catches is a re-entry of b.mu: sync.RWMutex is not
// reentrant and a waiting writer blocks new readers, so a path that takes
// b.mu again while it already holds it stalls here. It does not catch a
// lock-order inversion between b.mu and a component's own lock — the
// writer holds no component lock — so the component tests assert that
// lock directly: free inside every host callback, or free after every
// step for a component that makes none.
func underWriterPressure(t *testing.T, b *Bridge, drive func()) {
	t.Helper()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var turns int
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			b.mu.Lock()
			turns++ // under the write lock, as a writer would
			b.mu.Unlock()
		}
	})
	drive()
	close(stop)
	wg.Wait()
	if turns == 0 {
		t.Log("the writer never got the lock while the component ran")
	}
}
