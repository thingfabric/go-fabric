// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

//go:build race

package changetx

import "sync"

// tryLocker is a lock that says whether it is free, as [sync.Mutex] and
// [sync.RWMutex] do; another one passes assertHeld.
type tryLocker interface {
	sync.Locker
	TryLock() bool
}

// assertHeld panics when l is certainly not held: a change told in no hold of
// the lock that orders its store has no place in the order. A lock another
// goroutine holds passes, so a missing panic proves nothing.
func assertHeld(l sync.Locker) {
	if t, ok := l.(tryLocker); ok && t.TryLock() {
		l.Unlock()
		panic("changetx: the lock of the hold is not held")
	}
}
