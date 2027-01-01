// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
)

// codeLock is a lock with the PIN 1234, three wrong codes and a lockout of 10 s.
type codeLock struct {
	*lock.DoorLockServer
	t   *testing.T
	clk *clocktest.Fake
}

func newCodeLock(t *testing.T, clk *clocktest.Fake) *codeLock {
	t.Helper()
	l := &codeLock{t: t, clk: clk}
	l.DoorLockServer, _ = newLocal(t, func(c *lock.Config) {
		c.WrongCodeEntryLimit, c.UserCodeTemporaryDisableTime, c.Clock = guessLimit, uint8(guessDisable/time.Second), clk
	})
	return l
}

func (l *codeLock) start() *codeLock {
	l.t.Helper()
	if err := l.MatterStart(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *codeLock) close() *codeLock {
	l.t.Helper()
	if err := l.MatterClose(l.t.Context()); err != nil {
		l.t.Fatal(err)
	}
	return l
}

func (l *codeLock) share(other *codeLock) *codeLock {
	l.MatterShareLockoutRecord(l.t.Context(), other.MatterLockoutRecord())
	return l
}

// opens unlocks with the code and wants it taken or not.
func (l *codeLock) opens(code string, want bool) *codeLock {
	l.t.Helper()
	p := []byte(code)
	_, st := invokeStatus(l.t, l.DoorLockServer, asFabric(1), lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: &p})
	if (st == contract.StatusSuccess) != want {
		l.t.Fatalf("unlock with %s: %v, want it taken: %t", code, st, want)
	}
	return l
}

func (l *codeLock) wrong(n int) *codeLock {
	l.t.Helper()
	for range n {
		l.opens("9999", false)
	}
	return l
}

func (l *codeLock) wantKept(want time.Duration) {
	l.t.Helper()
	if got := l.MatterKeptLockout(); got != want {
		l.t.Fatalf("%v kept, want %v", got, want)
	}
}

// TestOneRecordOfTwoServers: a server and the one in its place count together, also
// while the first still answers.
func TestOneRecordOfTwoServers(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	first := newCodeLock(t, clk).start().wrong(1)
	next := newCodeLock(t, clk).share(first).wrong(1)
	first.wrong(1)
	next.opens("1234", false).start()
	first.close()
	clk.Advance(guessDisable)
	next.opens("1234", true).wrong(2).opens("1234", true).wrong(2).opens("1234", true)
}

// TestALockoutIsToldByTheServerInPlace: one that the closed server's last command
// began is stored and ended by the one that serves.
func TestALockoutIsToldByTheServerInPlace(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	first := newCodeLock(t, clk).start().wrong(2)
	next := newCodeLock(t, clk).share(first).start()
	told := make(chan time.Duration, 8)
	next.OnMatterKeptLockout(nil)()
	unsubscribe := next.OnMatterKeptLockout(func(context.Context) { told <- next.MatterKeptLockout() })
	first.close().wrong(1)
	if got := <-told; got != guessDisable {
		t.Fatalf("%v told, want the lockout", got)
	}
	clk.Advance(guessDisable)
	for end := time.Now().Add(10 * time.Second); len(told) == 0 && time.Now().Before(end); {
		clk.Yield()
	}
	if len(told) != 1 || <-told != 0 {
		t.Fatal("the end of the lockout was not told")
	}
	unsubscribe()
	next.wrong(3)
	if len(told) != 0 {
		t.Error("told after the unsubscribe")
	}
	next.close()
	if armed := clk.Armed(); len(armed) != 0 {
		t.Errorf("timers after the close: %v", armed)
	}
	next.wantKept(guessDisable)
}

// TestALockoutOverACloseEnds: a lockout goes on by the clock while its server is
// closed.
func TestALockoutOverACloseEnds(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	l := newCodeLock(t, clk).start().wrong(3).close()
	clk.Advance(4 * time.Second)
	l.start().opens("1234", false).close()
	clk.Advance(6 * time.Second)
	l.wantKept(0)
	l.start().opens("1234", true)
}

// TestResumedLockout: it refuses from the moment it is given and lasts its whole
// time from the start; a running server begins it at once.
func TestResumedLockout(t *testing.T) {
	t.Parallel()
	t.Run("before the start", func(t *testing.T) {
		t.Parallel()
		l := newCodeLock(t, timedClock())
		l.MatterResumeLockout(t.Context(), time.Minute)
		l.clk.Advance(time.Hour)
		l.opens("1234", false).start()
		l.clk.Advance(59 * time.Second)
		l.opens("1234", false)
		l.clk.Advance(time.Second)
		l.opens("1234", true)
	})
	t.Run("after it", func(t *testing.T) {
		t.Parallel()
		l := newCodeLock(t, timedClock()).start()
		l.MatterResumeLockout(t.Context(), 0)
		l.opens("1234", true)
		l.MatterResumeLockout(t.Context(), time.Minute)
		l.opens("1234", false)
		l.clk.Advance(time.Minute)
		l.opens("1234", true)
	})
	t.Run("beside its own", func(t *testing.T) {
		t.Parallel()
		l := newCodeLock(t, timedClock()).start().wrong(3)
		l.MatterResumeLockout(t.Context(), time.Minute)
		l.wantKept(guessDisable)
	})
}

// TestSharedRecordsRefused: a record of another kind changes nothing, nor does one
// beside a lockout of the server's own; nil empties the record.
func TestSharedRecordsRefused(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	l := newCodeLock(t, clk).start().wrong(3)
	l.MatterShareLockoutRecord(t.Context(), "another server's")
	l.share(l).share(newCodeLock(t, clk)).opens("1234", false)
	l.MatterShareLockoutRecord(t.Context(), nil)
	l.wantKept(0)
	l.opens("1234", true)
}

// TestGuessesOutliveAReplacement: the limit of SetCredential attempts is the lock's.
func TestGuessesOutliveAReplacement(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	first := newCodeLock(t, clk).start()
	set := func(l *codeLock) contract.Status {
		t.Helper()
		res, _ := invokeStatus(t, l.DoorLockServer, asFabric(2), lockdef.CmdSetCredential, lockdef.SetCredentialRequest{
			OperationType: lockdef.DataOperationTypeAdd, Credential: credential(lockdef.CredentialTypePin, 5), CredentialData: pin("1234"),
			UserIndex: noUser, UserStatus: spec.NullOf[lockdef.UserStatusEnum](), UserType: spec.NullOf[lockdef.UserTypeEnum](),
		})
		return res.(lockdef.SetCredentialResponse).Status
	}
	for range guessLimit {
		if got := set(first); got != statusDuplicate {
			t.Fatalf("SetCredential: %v, want Duplicate", got)
		}
	}
	next := newCodeLock(t, clk).share(first).start()
	if got := set(next); got != contract.StatusFailure {
		t.Errorf("SetCredential on the next server: %v, want FAILURE", got)
	}
	clk.Advance(guessDisable)
	if got := set(next); got != statusDuplicate {
		t.Errorf("SetCredential after the time: %v, want Duplicate", got)
	}
}
