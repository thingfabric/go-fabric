// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// syncBuffer is a buffer a logger writes while a test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// userBeyondCapacity is scheduledUser at an index a lock of ten users does
// not have.
func userBeyondCapacity() store.DoorLockUser {
	u := scheduledUser(lockdef.UserTypeUnrestrictedUser, nil)
	u.UserIndex = 11
	return u
}

// TestAUserBeyondTheCapacityHasNoAccess: a stored user above
// NumberOfTotalUsersSupported, whose index GetUser, SetUser and ClearUser
// refuse, neither locks nor unlocks. Its PIN is a wrong code, counted as one,
// and no event names the user. The record stays, and the start tells of it.
func TestAUserBeyondTheCapacityHasNoAccess(t *testing.T) {
	log := &syncBuffer{}
	f := setUpScheduledLock(t, func(c *lock.Config) {
		c.Logger = slog.New(slog.NewTextHandler(log, nil))
	}, userBeyondCapacity())
	if got := log.String(); !strings.Contains(got, "matter.doorlock.users_beyond_capacity") || !strings.Contains(got, "users=1") || !strings.Contains(got, "supported=10") {
		t.Errorf("the start does not tell of the user: %q", got)
	}
	if err := f.unlockScheduled(); err == nil {
		t.Fatal("the user beyond the capacity unlocked")
	}
	if calls := f.hw.snapshot(); len(calls) != 0 {
		t.Errorf("hardware calls %+v, want none", calls)
	}
	ev := f.events()
	if got := ev.operationErrors(); len(got) != 1 || got[0] != lockdef.OperationErrorInvalidCredential {
		t.Errorf("operation errors %v, want [InvalidCredential]", got)
	}
	f.refused(lockdef.CmdLockDoor, lockdef.LockDoorRequest{PinCode: pinPtr("1234")})
	if err := f.unlockScheduled(); err == nil {
		t.Fatal("the user beyond the capacity unlocked")
	}
	if alarms := f.alarmsSoFar(); len(alarms) != 1 || alarms[0] != lockdef.AlarmCodeWrongCodeEntryLimit {
		t.Errorf("alarms %v after three uses, want [WrongCodeEntryLimit]", alarms)
	}
	if _, ok := f.srv.User(11); !ok {
		t.Error("the record is gone")
	}
}

// TestTheLastUserOfTheCapacityHasAccess: the highest index the lock supports
// is inside, so a capacity raised again gives the user its access back.
func TestTheLastUserOfTheCapacityHasAccess(t *testing.T) {
	log := &syncBuffer{}
	f := setUpScheduledLock(t, func(c *lock.Config) {
		c.NumberOfTotalUsersSupported = 11
		c.Logger = slog.New(slog.NewTextHandler(log, nil))
	}, userBeyondCapacity())
	if err := f.unlockScheduled(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "users_beyond_capacity") {
		t.Errorf("the start tells of a user inside the capacity: %q", log.String())
	}
}

// storedStatus is the first user's status in the AuthStore.
func storedStatus(t *testing.T, auth lockdef.AuthStore) lockdef.UserStatusEnum {
	t.Helper()
	saved, ok, err := auth.LoadDoorLockAuth(context.Background(), "lock")
	if err != nil || !ok || len(saved.Users) == 0 {
		t.Fatalf("stored records %+v, %v, %v", saved, ok, err)
	}
	return lockdef.UserStatusEnum(saved.Users[0].UserStatus)
}

// TestADisposableUserIsSpentBeforeTheLockMoves: while the hardware still
// moves, the AuthStore already holds the user disabled, for each command that
// opens the door, so a stop in between does not give it a second use.
func TestADisposableUserIsSpentBeforeTheLockMoves(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(f *lockFixture) <-chan error
	}{
		{"UnlockDoor", func(f *lockFixture) <-chan error {
			return f.async(lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")})
		}},
		{"UnlockWithTimeout", func(f *lockFixture) <-chan error {
			return f.async(lockdef.CmdUnlockWithTimeout, lockdef.UnlockWithTimeoutRequest{Timeout: 10, PinCode: pinPtr("1234")})
		}},
		{"UnboltDoor", func(f *lockFixture) <-chan error {
			return f.async(lockdef.CmdUnboltDoor, lockdef.UnboltDoorRequest{PinCode: pinPtr("1234")})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := newMemoryAuth()
			f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" },
				scheduledUser(lockdef.UserTypeDisposableUser, nil))
			release := f.hw.hold()
			defer release()
			called := f.hw.nextCall()
			done := tc.run(f)
			select {
			case <-called:
			case err := <-done:
				t.Fatalf("the command ended before the hardware moved: %v", err)
			}
			if got := storedStatus(t, auth); got != lockdef.UserStatusOccupiedDisabled {
				t.Errorf("stored status %d while the lock moves, want OccupiedDisabled", got)
			}
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := storedStatus(t, auth); got != lockdef.UserStatusOccupiedDisabled {
				t.Errorf("stored status %d after the use, want OccupiedDisabled", got)
			}
			if changes := f.events().userChanges; len(changes) != 1 {
				t.Errorf("user changes %+v, want one", changes)
			}
		})
	}
}

// TestADisposableUserWhoseUseIsNotSavedOpensNothing: the AuthStore refuses the
// spent user, so the door stays shut and the user keeps its use.
func TestADisposableUserWhoseUseIsNotSavedOpensNothing(t *testing.T) {
	auth := &failingAuth{memoryAuth: newMemoryAuth()}
	f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" },
		scheduledUser(lockdef.UserTypeDisposableUser, nil))
	auth.setFail(true)
	err := f.unlockScheduled()
	var se *interaction.StatusError
	if !errors.As(err, &se) || se.Status != contract.StatusFailure {
		t.Fatalf("unlock with a use not saved: %v, want FAILURE", err)
	}
	if calls := f.hw.snapshot(); len(calls) != 0 {
		t.Errorf("hardware calls %+v, want none", calls)
	}
	ev := f.events()
	if got := ev.operationErrors(); len(got) != 1 || got[0] != lockdef.OperationErrorUnspecified {
		t.Errorf("operation errors %v, want [Unspecified]", got)
	}
	if len(ev.userChanges) != 0 {
		t.Errorf("user changes %+v, want none", ev.userChanges)
	}
	auth.setFail(false)
	if err := f.unlockScheduled(); err != nil {
		t.Errorf("the use is gone although the door never opened: %v", err)
	}
}

// TestADisposableUserKeepsItsUseWhenTheLockDoesNotMove: the hardware refuses,
// so the user is enabled again, in the AuthStore too, and no change is told.
func TestADisposableUserKeepsItsUseWhenTheLockDoesNotMove(t *testing.T) {
	auth := newMemoryAuth()
	f := setUpScheduledLock(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" },
		scheduledUser(lockdef.UserTypeDisposableUser, nil))
	f.hw.fail(errors.New("jammed"))
	if err := f.unlockScheduled(); err == nil {
		t.Fatal("the jammed lock unlocked")
	}
	if got := storedStatus(t, auth); got != lockdef.UserStatusOccupiedEnabled {
		t.Errorf("stored status %d after the failed move, want OccupiedEnabled", got)
	}
	if changes := f.events().userChanges; len(changes) != 0 {
		t.Errorf("user changes %+v, want none", changes)
	}
	f.hw.fail(nil)
	if err := f.unlockScheduled(); err != nil {
		t.Errorf("unlock after the failed move: %v", err)
	}
}

// cancellingAuth refuses a save under a context that has ended, as a store
// that honours its context does.
type cancellingAuth struct{ *memoryAuth }

func (a cancellingAuth) SaveDoorLockAuth(ctx context.Context, key string, d store.DoorLockAuth) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.memoryAuth.SaveDoorLockAuth(ctx, key, d)
}

// cancellingHardware ends the command's request while it moves, and fails.
type cancellingHardware struct{ cancel context.CancelFunc }

func (h cancellingHardware) HandleLockOperation(context.Context, lock.LockOperation) error {
	h.cancel()
	return errors.New("jammed")
}

// TestADisposableUserKeepsItsUseWhenTheRequestEnds: a request that ends while
// the hardware fails does not keep the user from being enabled again.
func TestADisposableUserKeepsItsUseWhenTheRequestEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(withPairFabric())
	defer cancel()
	auth := cancellingAuth{newMemoryAuth()}
	cfg := scheduledLockState(scheduledUser(lockdef.UserTypeDisposableUser, nil))
	cfg.Version = versiontest.Profile()
	cfg.Auth, cfg.AuthKey, cfg.Hardware = auth, "lock", cancellingHardware{cancel}
	srv, err := lock.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")}); statusOf(err) != contract.StatusFailure {
		t.Fatalf("unlock of a jammed lock: %v, want FAILURE", err)
	}
	if got := storedStatus(t, auth); got != lockdef.UserStatusOccupiedEnabled {
		t.Errorf("stored status %d after the request ended, want OccupiedEnabled", got)
	}
}
