// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/store"
)

// failingAuth is a memoryAuth whose saves fail while fail is set.
type failingAuth struct {
	*memoryAuth
	mu   sync.Mutex
	fail bool
	// panics: a save that fails panics.
	panics bool
}

func (a *failingAuth) setFail(v bool) {
	a.mu.Lock()
	a.fail = v
	a.mu.Unlock()
}

func (a *failingAuth) SaveDoorLockAuth(ctx context.Context, key string, d store.DoorLockAuth) error {
	a.mu.Lock()
	fail, panics := a.fail, a.panics
	a.mu.Unlock()
	if fail {
		if panics {
			panic("the store is broken")
		}
		return errors.New("store unavailable")
	}
	return a.memoryAuth.SaveDoorLockAuth(ctx, key, d)
}

// withExpiringUsers serves ExpiringUserTimeout, so an ExpiringUser's first use
// sets its deadline: the record an unlock changes after the lock moved.
func withExpiringUsers(c *lock.Config) {
	minutes := uint16(5)
	c.ExpiringUserTimeout = &minutes
}

// TestUnlockWhoseRecordsAreNotSavedKeepsThePhysicalOutcome: the hardware
// unlocked, then the AuthStore refused the records. The command answers
// FAILURE, as matter.js answers a failed commit; the physical outcome
// stands — the ExpiringUser that opened the door keeps its deadline, and the
// auto-relock locks the door again.
func TestUnlockWhoseRecordsAreNotSavedKeepsThePhysicalOutcome(t *testing.T) {
	auth := &failingAuth{memoryAuth: newMemoryAuth()}
	f := setUpScheduledLock(t, func(c *lock.Config) {
		autoRelockTime(5)(c)
		withExpiringUsers(c)
		c.Auth, c.AuthKey = auth, "lock"
	}, scheduledUser(lockdef.UserTypeExpiringUser, nil))
	auth.setFail(true)

	err := f.unlockScheduled()
	var se *interaction.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusFailure {
		t.Fatalf("unlock with records not saved: %v, want FAILURE", err)
	}
	if u, _ := f.srv.User(1); u.ExpiringUserExpiresAt == nil {
		t.Error("the ExpiringUser that opened the door has no deadline")
	}
	if got := f.lockStateNow(); got != stateUnlocked {
		t.Fatalf("lockState %v, want Unlocked: the hardware moved", got)
	}
	f.advance(6 * time.Second)
	f.settle()
	if got := f.lockStateNow(); got != stateLocked {
		t.Errorf("lockState %v 6 s after the unlock, want Locked: the auto-relock was not armed", got)
	}
}

// TestRecordsNotSavedAreSavedByTheNextCommit: records the store refused
// stay dirty, so the next commit that saves — here a LockDoor that
// changes no record — writes the ExpiringUser's deadline, and a restart does
// not start it anew.
func TestRecordsNotSavedAreSavedByTheNextCommit(t *testing.T) {
	for name, panics := range map[string]bool{"refused": false, "a panic of the store": true} {
		t.Run(name, func(t *testing.T) {
			auth := &failingAuth{memoryAuth: newMemoryAuth(), panics: panics}
			f := setUpScheduledLock(t, func(c *lock.Config) {
				withExpiringUsers(c)
				c.Auth, c.AuthKey = auth, "lock"
			}, scheduledUser(lockdef.UserTypeExpiringUser, nil))
			auth.setFail(true)
			if err := f.unlockScheduled(); err == nil {
				t.Fatal("unlock with records not saved answered SUCCESS")
			}
			auth.setFail(false)
			f.must(lockdef.CmdLockDoor, lockdef.LockDoorRequest{})
			saved, ok, _ := auth.LoadDoorLockAuth(context.Background(), "lock")
			if !ok || len(saved.Users) == 0 || saved.Users[0].ExpiringUserExpiresAt == nil {
				t.Errorf("the store holds %+v after the next commit, want the ExpiringUser's deadline", saved.Users)
			}
		})
	}
}

// TestACommandWhoseRecordsAreNotSavedChangesNone: the user a ClearUser removed is there
// again once the store did not save that, by a refusal or a panic.
func TestACommandWhoseRecordsAreNotSavedChangesNone(t *testing.T) {
	for name, panics := range map[string]bool{"refused": false, "a panic of the store": true} {
		t.Run(name, func(t *testing.T) {
			auth := &failingAuth{memoryAuth: newMemoryAuth(), panics: panics}
			f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" }, scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
			auth.setFail(true)
			if se := f.refused(lockdef.CmdClearUser, lockdef.ClearUserRequest{UserIndex: 1}); se.Status != contract.StatusFailure {
				t.Errorf("answered %v, want FAILURE", se)
			}
			if _, held := f.srv.User(1); !held {
				t.Error("the user is gone, though the store holds it")
			}
		})
	}
}

// takenAuth is a memoryAuth that takes a save and then fails it.
type takenAuth struct {
	*memoryAuth
	after atomic.Pointer[func() error]
}

func (a *takenAuth) SaveDoorLockAuth(ctx context.Context, key string, d store.DoorLockAuth) error {
	if err := a.memoryAuth.SaveDoorLockAuth(ctx, key, d); err != nil {
		return err
	}
	if after := a.after.Load(); after != nil {
		return (*after)()
	}
	return nil
}

// TestARefusedCredentialLeavesTheStoreWithTheNextSave: a store that took the records and
// then failed holds a credential whose command was refused. The lock knows none, and the
// next commit that saves takes it out of the store, so no restart after it brings it back.
func TestARefusedCredentialLeavesTheStoreWithTheNextSave(t *testing.T) {
	for name, after := range map[string]func() error{
		"an error": func() error { return errors.New("the connection is gone") },
		"a panic":  func() error { panic("the store is broken") },
	} {
		t.Run(name, func(t *testing.T) {
			auth := &takenAuth{memoryAuth: newMemoryAuth()}
			f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" }, scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
			auth.after.Store(&after)
			if se := f.refused(lockdef.CmdSetCredential, addPin(2, "9876", user1)); se.Status != contract.StatusFailure {
				t.Errorf("answered %v, want FAILURE", se)
			}
			held := func() int {
				saved, _, _ := auth.LoadDoorLockAuth(t.Context(), "lock")
				return len(saved.Credentials)
			}
			before := held()
			if f.unlock("9876") == nil {
				t.Error("the refused credential opens the door")
			}
			auth.after.Store(nil)
			f.must(lockdef.CmdLockDoor, lockdef.LockDoorRequest{})
			if after := held(); before == 0 || after != before-1 {
				t.Errorf("the store holds %d credentials, after the next save %d; want the refused one gone", before, after)
			}
		})
	}
}
