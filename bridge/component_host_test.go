// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"sync"
	"testing"
)

// underWriterPressure runs drive while another goroutine keeps taking and
// releasing the Bridge's write lock; a drive that stalls hangs the test
// until the test binary's timeout, which dumps every goroutine. It is the frame of each component's host-callback test (ADR
// 0005, amendment of 2026-12-11): sync.RWMutex is not reentrant and a
// waiting writer blocks new readers, so a component that held its own
// lock across a host callback taking b.mu, or took b.mu under its own
// lock, would stall here; the component tests also assert that their
// lock is free inside every callback.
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
