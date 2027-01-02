// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package lock_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/observe"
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

// TestPendingRecordsDoNotFailTheNextCommands: after a credential the failing store
// refused, the door locks and unlocks with SUCCESS though the earlier records are still
// not saved. The first save the store takes writes them, without the refused credential.
func TestPendingRecordsDoNotFailTheNextCommands(t *testing.T) {
	for name, panics := range map[string]bool{"refused": false, "a panic of the store": true} {
		t.Run(name, func(t *testing.T) {
			auth := &failingAuth{memoryAuth: newMemoryAuth(), panics: panics}
			f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" }, scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
			auth.setFail(true)
			if se := f.refused(lockdef.CmdSetCredential, addPin(2, "9876", user1)); se.Status != contract.StatusFailure {
				t.Fatalf("the credential answered %v, want FAILURE", se)
			}
			for range 2 {
				if err := f.unlock("1234"); err != nil || f.lockStateNow() != stateUnlocked {
					t.Fatalf("UnlockDoor: %v, lockState %v; want SUCCESS and Unlocked", err, f.lockStateNow())
				}
				if _, err := f.invoke(lockdef.CmdLockDoor, lockdef.LockDoorRequest{}); err != nil || f.lockStateNow() != stateLocked {
					t.Fatalf("LockDoor: %v, lockState %v; want SUCCESS and Locked", err, f.lockStateNow())
				}
			}
			if f.unlock("9876") == nil {
				t.Error("the refused credential opens the door")
			}
			auth.setFail(false)
			f.must(lockdef.CmdLockDoor, lockdef.LockDoorRequest{})
			saved, ok, _ := auth.LoadDoorLockAuth(t.Context(), "lock")
			if !ok || len(saved.Users) != 1 || len(saved.Credentials) != 1 {
				t.Errorf("the store holds %+v, want the one user with the one credential", saved)
			}
		})
	}
}

// panickingCipher is the default cipher, whose comparison panics while broken is set.
type panickingCipher struct {
	lock.Cipher
	broken atomic.Bool
}

func (c *panickingCipher) Decrypt(data []byte) ([]byte, error) {
	if c.broken.Load() {
		panic("the secure element is gone")
	}
	return c.Cipher.Decrypt(data)
}

// TestACipherThatPanicsLeavesTheLockUsable: the command that asked the host's cipher
// fails, the door stays, and the next command is carried out.
func TestACipherThatPanicsLeavesTheLockUsable(t *testing.T) {
	inner, err := lock.NewCredentialCipher(make([]byte, 16))
	if err != nil {
		t.Fatal(err)
	}
	cipher := &panickingCipher{Cipher: inner}
	f := setUpScheduledLock(t, func(c *lock.Config) { c.Cipher = cipher }, scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
	before := f.lockStateNow()
	cipher.broken.Store(true)
	var se *interaction.StatusError
	if err := f.unlock("1234"); !errors.As(err, &se) || se.Status != contract.StatusFailure {
		t.Errorf("unlock with a cipher that panics: %v, want FAILURE", err)
	}
	if got := f.lockStateNow(); got != before {
		t.Errorf("lockState %v, want it as before, %v", got, before)
	}
	cipher.broken.Store(false)
	if err := f.unlock("1234"); err != nil {
		t.Errorf("the next unlock: %v", err)
	}
}

// TestAFabricRemovedWhileTheStoreFails: the removal reports the save that failed and the
// lock goes on holding the fabric, so a later removal asks again. Once the store takes
// the save, neither the lock nor the store names the fabric.
func TestAFabricRemovedWhileTheStoreFails(t *testing.T) {
	t.Parallel()
	for name, panics := range map[string]bool{"refused": false, "a panic of the store": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			auth := &failingAuth{memoryAuth: newMemoryAuth(), panics: panics}
			srv, _ := newLocal(t, func(c *lock.Config) {
				fabricRecords(auth.memoryAuth)(c)
				c.Auth = auth
			})
			auth.setFail(true)
			err := observe.Caught(func() error { return srv.MatterDropFabric(t.Context(), removedFabric) })
			if err == nil || observe.Panicked(err) != panics {
				t.Fatalf("the removal answered %v, want what the store did", err)
			}
			if got := srv.MatterHeldFabrics(); !slices.Contains(got, removedFabric) {
				t.Fatalf("held %v after a removal that was not saved, want the fabric among them", got)
			}
			auth.setFail(false)
			if err := srv.MatterDropFabric(t.Context(), removedFabric); err != nil {
				t.Fatal(err)
			}
			if got := srv.MatterHeldFabrics(); slices.Contains(got, removedFabric) {
				t.Errorf("held %v after the removal, want the fabric gone", got)
			}
			saved, _, _ := auth.LoadDoorLockAuth(t.Context(), "lock")
			if len(saved.Users) != 4 {
				t.Fatalf("the store holds %d users, want 4", len(saved.Users))
			}
			for _, u := range saved.Users {
				if u.UserIndex != 4 && (u.CreatorFabricIndex == removedFabric || u.LastModifiedFabricIndex == removedFabric) {
					t.Errorf("the store's user %d still names the fabric: %+v", u.UserIndex, u)
				}
			}
		})
	}
}

// brokenTimer is a clock that panics when the next timer is armed while broken is set.
type brokenTimer struct {
	clock.Clock
	broken atomic.Bool
}

func (c *brokenTimer) AfterFunc(d time.Duration, f func()) clock.Timer {
	if c.broken.Swap(false) {
		panic("the host's clock")
	}
	return c.Clock.AfterFunc(d, f)
}

// TestAClockThatPanicsAfterTheLockMoved: the lock moved, then arming the user's expiry
// timer panics. The command fails, the door is open, the deadline is saved, the
// auto-relock locks the door again, and the next command finds the server free.
func TestAClockThatPanicsAfterTheLockMoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, clockThatPanicsAfterTheLockMoved)
}

func clockThatPanicsAfterTheLockMoved(t *testing.T) {
	auth := newMemoryAuth()
	clk := &brokenTimer{Clock: clock.Or(nil)}
	srv, _ := newLocal(t, func(c *lock.Config) {
		*c = scheduledLockState(scheduledUser(lockdef.UserTypeExpiringUser, nil))
		withExpiringUsers(c)
		autoRelockTime(5)(c)
		c.Auth, c.AuthKey, c.Clock = auth, "lock", clk
	})
	t.Cleanup(func() { _ = srv.MatterClose(context.Background()) })
	unlock := func() error {
		return observe.Caught(func() error {
			_, err := wireInvoke(withPairFabric(), srv, lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")})
			return err
		})
	}
	lockState := func() any {
		v, _ := srv.MatterRead(withPairFabric(), lockdef.AttrLockState)
		return v
	}
	clk.broken.Store(true)
	if err := unlock(); !observe.Panicked(err) {
		t.Errorf("unlock with a clock that panics: %v, want its panic", err)
	}
	if got := lockState(); got != stateUnlocked {
		t.Errorf("lockState %v, want Unlocked: the hardware moved", got)
	}
	saved, _, err := auth.LoadDoorLockAuth(t.Context(), "lock")
	if err != nil || len(saved.Users) == 0 || saved.Users[0].ExpiringUserExpiresAt == nil {
		t.Errorf("saved %+v, %v; want the user's deadline", saved.Users, err)
	}
	time.Sleep(6 * time.Second)
	synctest.Wait()
	if got := lockState(); got != stateLocked {
		t.Errorf("lockState %v after the auto-relock time, want Locked", got)
	}
	if err := unlock(); err != nil {
		t.Errorf("the next unlock: %v", err)
	}
}
