// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
)

// operationSource is a StateSource that records which operation ran and
// holds the bolt where the last one left it.
type operationSource struct {
	mu     sync.Mutex
	locked bool
	ops    []string
}

func (s *operationSource) IsJammed(_ context.Context) bool { return false }

func (s *operationSource) IsLocked(_ context.Context) (locked, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.locked, true
}

func (s *operationSource) run(op string, locked bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops, s.locked = append(s.ops, op), locked
	return nil
}

func (s *operationSource) LockDoor(context.Context) error   { return s.run("LockDoor", true) }
func (s *operationSource) UnlockDoor(context.Context) error { return s.run("UnlockDoor", false) }
func (s *operationSource) UnboltDoor(context.Context) error { return s.run("UnboltDoor", false) }

func (s *operationSource) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ops)
}

// TestStateSourceOperationsOfTimedUnlocks: UnlockWithTimeout reaches the
// StateSource as UnlockDoor and its relock as LockDoor; an auto-relock
// after UnlockDoor is LockDoor too. The source has one method per
// operation, no command id.
func TestStateSourceOperationsOfTimedUnlocks(t *testing.T) {
	src := &operationSource{locked: true}
	f := setUpScheduledLock(t, func(c *lock.Config) {
		autoRelockTime(5)(c)
		c.Source = src
	}, scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))

	if _, err := f.invoke(lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 2, PinCode: pinPtr("1234")}); err != nil {
		t.Fatal(err)
	}
	if got := src.calls(); !slices.Equal(got, []string{"UnlockDoor"}) {
		t.Fatalf("UnlockWithTimeout ran %v, want UnlockDoor", got)
	}
	f.advance(3 * time.Second)
	f.settle()
	if got := src.calls(); !slices.Equal(got, []string{"UnlockDoor", "LockDoor"}) {
		t.Fatalf("after the timeout: %v, want UnlockDoor then LockDoor", got)
	}

	if err := f.unlockScheduled(); err != nil {
		t.Fatal(err)
	}
	f.advance(6 * time.Second)
	f.settle()
	if got := src.calls(); !slices.Equal(got, []string{"UnlockDoor", "LockDoor", "UnlockDoor", "LockDoor"}) {
		t.Fatalf("after the auto-relock: %v, want UnlockDoor then LockDoor again", got)
	}
}
