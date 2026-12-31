// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

const (
	guessLimit   = 3
	guessDisable = 10 * time.Second
)

// guessedLock is a lock with the PIN 1234 of the pair's fabric at index 1,
// used by two fabrics.
type guessedLock struct {
	t     *testing.T
	srv   *lock.DoorLockServer
	clock *clocktest.Fake
	log   bytes.Buffer
}

func newGuessedLock(t *testing.T) *guessedLock {
	t.Helper()
	l := &guessedLock{t: t, clock: clocktest.New(time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC))}
	l.srv, _ = newLocal(t, func(c *lock.Config) {
		c.WrongCodeEntryLimit, c.UserCodeTemporaryDisableTime = guessLimit, uint8(guessDisable/time.Second)
		c.Clock, c.Logger = l.clock, slog.New(slog.NewTextHandler(&l.log, nil))
	})
	return l
}

func asFabric(f datatype.FabricIndex) context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: f, NodeID: 0x7700 + datatype.NodeID(f)})
}

// set adds a PIN with a new user, or changes that of user 2, the first a
// command creates here, and returns the response's status.
func (l *guessedLock) set(f datatype.FabricIndex, op lockdef.DataOperationTypeEnum, index uint16, code string) contract.Status {
	l.t.Helper()
	user := noUser
	if op == lockdef.DataOperationTypeModify {
		user = spec.ValueOf[uint16](2)
	}
	res, st := invokeStatus(l.t, l.srv, asFabric(f), lockdef.CmdSetCredential, lockdef.SetCredentialRequest{
		OperationType: op, Credential: credential(lockdef.CredentialTypePin, index), CredentialData: pin(code),
		UserIndex: user, UserStatus: spec.NullOf[lockdef.UserStatusEnum](), UserType: spec.NullOf[lockdef.UserTypeEnum](),
	})
	if st != contract.StatusSuccess {
		l.t.Fatalf("SetCredential: %v", st)
	}
	return res.(lockdef.SetCredentialResponse).Status
}

func (l *guessedLock) want(what string, got, want contract.Status) {
	l.t.Helper()
	if got != want {
		l.t.Fatalf("%s: %v, want %v", what, got, want)
	}
}

// TestSetCredentialAttemptsAreLimited: a fabric that repeats another fabric's
// code gets Duplicate up to WrongCodeEntryLimit, then FAILURE whatever the
// code until UserCodeTemporaryDisableTime passed. The door and the other
// fabric go on meanwhile; the log names fabric and node, not the code.
func TestSetCredentialAttemptsAreLimited(t *testing.T) {
	t.Parallel()
	l := newGuessedLock(t)
	add := lockdef.DataOperationTypeAdd
	for range guessLimit {
		l.want("the code of another fabric", l.set(2, add, 5, "1234"), statusDuplicate)
	}
	l.want("the code again", l.set(2, add, 5, "1234"), contract.StatusFailure)
	l.want("a free code", l.set(2, add, 5, "8888"), contract.StatusFailure)

	l.want("the other fabric's new code", l.set(pairFabric, add, 6, "7777"), contract.StatusSuccess)
	if _, st := invokeStatus(t, l.srv, asFabric(pairFabric), lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")}); st != contract.StatusSuccess {
		t.Errorf("unlock while a fabric has no attempts: %v", st)
	}
	log := l.log.String()
	for _, s := range []string{"fabric_index=2", "node_id=30466", "set_credential_disabled", "credential_of_another_fabric_repeated"} {
		if !strings.Contains(log, s) {
			t.Errorf("the log lacks %q: %s", s, log)
		}
	}
	if strings.Contains(log, "1234") || strings.Contains(log, "8888") {
		t.Errorf("the log names a code: %s", log)
	}

	l.clock.Advance(guessDisable)
	l.want("a free code after the time", l.set(2, add, 5, "8888"), contract.StatusSuccess)
}

// TestSetCredentialCountsWhatTheLockDoesNotHold: replacing one's own code over
// and over, and a request that would store nothing, tell as much as a
// Duplicate and count alike.
func TestSetCredentialCountsWhatTheLockDoesNotHold(t *testing.T) {
	t.Parallel()
	l := newGuessedLock(t)
	l.want("the first code", l.set(2, lockdef.DataOperationTypeAdd, 5, "0000"), contract.StatusSuccess)
	l.want("a change", l.set(2, lockdef.DataOperationTypeModify, 5, "0001"), contract.StatusSuccess)
	l.want("a change", l.set(2, lockdef.DataOperationTypeModify, 5, "0002"), contract.StatusSuccess)
	l.want("an empty index", l.set(2, lockdef.DataOperationTypeModify, 8, "0003"), contract.StatusInvalidCommand)
	l.want("the next", l.set(2, lockdef.DataOperationTypeModify, 5, "0004"), contract.StatusFailure)
}

// TestSetCredentialEntersCodesInARow: codes at different indexes are no
// attempts, nor is anything a fabric does on a lock with its codes alone.
func TestSetCredentialEntersCodesInARow(t *testing.T) {
	t.Parallel()
	l := newGuessedLock(t)
	for i := range uint16(6) {
		l.want("a code", l.set(2, lockdef.DataOperationTypeAdd, 2+i, "555"+string(rune('0'+i))), contract.StatusSuccess)
	}
	own := newGuessedLock(t)
	for range 3 * guessLimit {
		own.want("an own code", own.set(pairFabric, lockdef.DataOperationTypeAdd, 5, "1234"), statusDuplicate)
		own.want("an occupied index", own.set(pairFabric, lockdef.DataOperationTypeAdd, 1, "4321"), contract.Status(lockdef.StatusCodeOccupied))
	}
}

// TestAttemptLimitIsNotLoosenedByTheAttributes: an administrator who writes
// WrongCodeEntryLimit and UserCodeTemporaryDisableTime gets no more attempts
// than the host configured.
func TestAttemptLimitIsNotLoosenedByTheAttributes(t *testing.T) {
	t.Parallel()
	l := newGuessedLock(t)
	for _, attr := range []datatype.AttributeID{lockdef.AttrWrongCodeEntryLimit, lockdef.AttrUserCodeTemporaryDisableTime} {
		v := uint8(255)
		if attr == lockdef.AttrUserCodeTemporaryDisableTime {
			v = 1
		}
		if _, err := l.srv.MatterWrite(asFabric(2), attr, v); err != nil {
			t.Fatal(err)
		}
	}
	for range guessLimit {
		l.want("the code of another fabric", l.set(2, lockdef.DataOperationTypeAdd, 5, "1234"), statusDuplicate)
	}
	l.clock.Advance(2 * time.Second)
	l.want("past the limit", l.set(2, lockdef.DataOperationTypeAdd, 5, "1234"), contract.StatusFailure)
}

// TestAWaitingCommandEndsWithItsRequest: a command that waits behind an
// operation the hardware holds answers when its request ends, and does nothing
// once the operation is over.
func TestAWaitingCommandEndsWithItsRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hw := &blockedHardware{entered: make(chan struct{}, 1), release: make(chan struct{})}
		srv, _ := newLocal(t, func(c *lock.Config) {
			relock := uint32(5)
			c.AutoRelockTime, c.Hardware = &relock, hw
		})
		unlock := lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")}
		if _, st := invokeStatus(t, srv, withPairFabric(), lockdef.CmdUnlockDoor, unlock); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		<-hw.entered // the auto-relock holds at the hardware
		moves := hw.moves.Load()
		ctx, cancel := context.WithTimeout(withPairFabric(), time.Second)
		defer cancel()
		for name, c := range map[string]struct {
			cmd datatype.CommandID
			req any
		}{
			"UnlockDoor": {lockdef.CmdUnlockDoor, unlock},
			"SetUser":    {lockdef.CmdSetUser, setUserReq(lockdef.DataOperationTypeAdd, 2)},
			"GetUser":    {lockdef.CmdGetUser, lockdef.GetUserRequest{UserIndex: 1}},
		} {
			if _, err := srv.MatterInvoke(ctx, c.cmd, c.req); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s = %v, want the request's end", name, err)
			}
		}
		if err := srv.MatterDropFabric(ctx, 2); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("MatterDropFabric = %v, want the context's end", err)
		}
		close(hw.release)
		synctest.Wait()
		if n := hw.moves.Load(); n != moves || len(srv.Users()) != 1 {
			t.Errorf("after the relock: %d moves, %d users; want %d, 1", n, len(srv.Users()), moves)
		}
	})
}

// TestCloseEndsWithItsContext: MatterClose waits for a running auto-relock
// until its context ends.
func TestCloseEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		hw := &blockedHardware{entered: make(chan struct{}, 1), release: make(chan struct{})}
		srv, _ := newLocal(t, func(c *lock.Config) {
			relock := uint32(5)
			c.AutoRelockTime, c.Hardware = &relock, hw
		})
		if _, st := invokeStatus(t, srv, withPairFabric(), lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: pinPtr("1234")}); st != contract.StatusSuccess {
			t.Fatal(st)
		}
		<-hw.entered // the auto-relock holds at the hardware
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := srv.MatterClose(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("MatterClose = %v, want the context's end", err)
		}
		close(hw.release)
		if err := srv.MatterClose(t.Context()); err != nil {
			t.Errorf("MatterClose after the relock: %v", err)
		}
	})
}

// blockedHardware holds a lock operation until release.
type blockedHardware struct {
	entered, release chan struct{}
	moves            atomic.Int32
}

func (h *blockedHardware) HandleLockOperation(_ context.Context, op lock.LockOperation) error {
	h.moves.Add(1)
	if op.Source == lockdef.OperationSourceAuto {
		h.entered <- struct{}{}
		<-h.release
	}
	return nil
}
