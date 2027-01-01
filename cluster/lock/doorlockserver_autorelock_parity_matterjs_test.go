// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/door-lock/DoorLockServerTest.ts
// at 2fc8945be: describe("auto relock (spec § 5.2.9.22)") (:1062-1082) and
// describe("auto relock with the largest AutoRelockTime") (:1084-1097), on
// setUpScheduledLock (doorlockserver_harness_test.go). matter.js has no case for a
// start with the lock unlocked; connectedhomeip's is
// TestStartRelocksAnUnlockedLock.

package lock_test

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/internal/timedstate"
)

var (
	stateLocked   = uint8(lockdef.LockStateLocked)
	stateUnlocked = uint8(lockdef.LockStateUnlocked)
)

func autoRelockTime(seconds uint32) func(*lock.Config) {
	return func(c *lock.Config) { c.AutoRelockTime = &seconds }
}

func TestDoorLockServerAutoRelockParity(t *testing.T) {
	t.Run("relocks once AutoRelockTime has passed since the latest unlock", func(t *testing.T) {
		f := setUpScheduledLock(t, autoRelockTime(5), scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
		if err := f.unlockScheduled(); err != nil {
			t.Fatal(err)
		}
		if got := f.lockStateNow(); got != stateUnlocked {
			t.Fatalf("lockState %v, want Unlocked", got)
		}

		f.advance(3 * time.Second)
		if err := f.unlockScheduled(); err != nil {
			t.Fatal(err)
		}

		f.advance(3 * time.Second)
		f.settle()
		if got := f.lockStateNow(); got != stateUnlocked {
			t.Fatalf("lockState %v 3 s after the second unlock, want Unlocked", got)
		}

		f.advance(3 * time.Second)
		f.settle()
		if got := f.lockStateNow(); got != stateLocked {
			t.Fatalf("lockState %v 6 s after the second unlock, want Locked", got)
		}
	})
}

func TestDoorLockServerAutoRelockLargestTimeParity(t *testing.T) {
	t.Run("unlocks and stays unlocked", func(t *testing.T) {
		f := setUpScheduledLock(t, autoRelockTime(0xFFFFFFFF), scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
		if err := f.unlockScheduled(); err != nil {
			t.Fatal(err)
		}
		if got := f.lockStateNow(); got != stateUnlocked {
			t.Fatalf("lockState %v, want Unlocked", got)
		}
		f.advance(time.Hour)
		f.settle()
		if got := f.lockStateNow(); got != stateUnlocked {
			t.Fatalf("lockState %v an hour later, want Unlocked", got)
		}
	})
}

// TestStartRelocksAnUnlockedLock: a lock that is unlocked when it starts, with a
// relock an earlier run left, is locked after the whole time. By
// connectedhomeip src/app/clusters/door-lock-server/tests/TestDoorLockCluster.cpp:1387-1421
// at 043d5633, whose time is AutoRelockTime.
func TestStartRelocksAnUnlockedLock(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]lockdef.LockStateEnum{
		"unlocked": lockdef.LockStateUnlocked, "jammed": lockdef.LockStateNotFullyLocked, "unlatched": lockdef.LockStateUnlatched,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newTimedLock(t, timedClock(), &state)
			timedOf(l.srv).Continue(t.Context(), timedstate.Taken{Duration: 30 * time.Second})
			l.relocks(time.Hour, 0) // not before it is served
			l.start()
			l.relocks(29*time.Second, 0)
			l.start() // as every reassembly calls it
			l.relocks(time.Second, 1)
			if d := timedOf(l.srv).State.Duration(); d != 0 {
				t.Errorf("%v kept after the relock", d)
			}
		})
	}
}
