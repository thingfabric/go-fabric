// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// Test access to the changeWiring component's state: the only test file
// that may touch its fields (TestBridgeComponentStateIsPrivate).

// commitTable and holdTable hand a test the command-commit and
// write-hold tables, which lock themselves.
func (w *changeWiring) commitTable() *invokeCommitTable { return &w.invokeCommits }
func (w *changeWiring) holdTable() *writeHoldTable      { return &w.writeHolds }

// setRewireQueuedHook installs the hook a wiring calls when it waits for
// another.
func (w *changeWiring) setRewireQueuedHook(hook func()) { w.rewireQueuedForTest = hook }

// setListenerGeneration and setMeasurementUnsubscribers seed the state of
// an installed wiring.
func (w *changeWiring) setListenerGeneration(g uint64) {
	w.mu.Lock()
	w.listenerGeneration = g
	w.mu.Unlock()
}

func (w *changeWiring) setMeasurementUnsubscribers(unsubs []func()) {
	w.mu.Lock()
	w.measurementUnsubscribers = unsubs
	w.mu.Unlock()
}

// lockFree reports whether the wiring's lock is free at this moment.
func (w *changeWiring) lockFree() bool {
	if !w.mu.TryLock() {
		return false
	}
	w.mu.Unlock()
	return true
}
