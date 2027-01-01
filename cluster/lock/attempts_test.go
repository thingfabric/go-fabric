// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"slices"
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

func newCodeLock(t *testing.T, clk *clocktest.Fake, edit ...func(*lock.Config)) *codeLock {
	t.Helper()
	l := &codeLock{t: t, clk: clk}
	l.DoorLockServer, _ = newLocal(t, func(c *lock.Config) {
		c.WrongCodeEntryLimit, c.UserCodeTemporaryDisableTime, c.Clock = guessLimit, uint8(guessDisable/time.Second), clk
		for _, fn := range edit {
			fn(c)
		}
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
	other.lockout().Precede(l.t.Context(), l.lockout())
	return l
}

// lockout is the lock's kept lockout.
func (l *codeLock) lockout() contract.KeptState {
	for _, s := range l.MatterKeptStates() {
		if s.Kind() == contract.KeptLockout {
			return s
		}
	}
	l.t.Fatal("the lock keeps no lockout")
	return nil
}

// kept is the duration a store would have of the lockout.
func (l *codeLock) kept() time.Duration {
	l.t.Helper()
	v := l.lockout().Value()
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.t.Fatal(err)
	}
	return d
}

func (l *codeLock) resume(d time.Duration) {
	l.t.Helper()
	if err := l.lockout().Restore(l.t.Context(), d.String()); (err == nil) != (d > 0) {
		l.t.Fatalf("restoring %v: %v", d, err)
	}
}

// opens unlocks with the code and wants it taken or not.
func (l *codeLock) opens(code string, want bool) *codeLock {
	l.t.Helper()
	p := []byte(code)
	_, st := invokeStatus(l.t, l.DoorLockServer, asFabric(1), lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: &p})
	if (st == contract.StatusSuccess) != want {
		l.t.Errorf("unlock with %s: %v, want it taken: %t", code, st, want)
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

// guess has fabric 2 set the code of fabric 1 and wants the response's status.
func (l *codeLock) guess(want contract.Status) {
	l.t.Helper()
	res, _ := invokeStatus(l.t, l.DoorLockServer, asFabric(2), lockdef.CmdSetCredential, lockdef.SetCredentialRequest{
		OperationType: lockdef.DataOperationTypeAdd, Credential: credential(lockdef.CredentialTypePin, 5), CredentialData: pin("1234"),
		UserIndex: noUser, UserStatus: spec.NullOf[lockdef.UserStatusEnum](), UserType: spec.NullOf[lockdef.UserTypeEnum](),
	})
	if got := res.(lockdef.SetCredentialResponse).Status; got != want {
		l.t.Errorf("SetCredential: %v, want %v", got, want)
	}
}

func (l *codeLock) wantKept(want time.Duration) {
	l.t.Helper()
	if got := l.kept(); got != want {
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
	next.lockout().OnChange(nil)()
	unsubscribe := next.lockout().OnChange(func(context.Context) { told <- next.kept() })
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
		l.resume(time.Minute)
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
		l.resume(0)
		l.opens("1234", true)
		l.resume(time.Minute)
		l.opens("1234", false)
		l.clk.Advance(time.Minute)
		l.opens("1234", true)
	})
	t.Run("beside its own", func(t *testing.T) {
		t.Parallel()
		l := newCodeLock(t, timedClock()).start().wrong(3)
		l.resume(time.Minute)
		l.wantKept(guessDisable)
	})
}

// otherLockout is the lockout of a host's own lock.
type otherLockout struct {
	contract.KeptState
	restored []string
}

func (o *otherLockout) Restore(_ context.Context, value string) error {
	o.restored = append(o.restored, value)
	return nil
}

// TestSharedRecordsRefused: a record beside a lockout of the server's own changes
// nothing, a lock of another implementation is locked out for the whole time, and with
// nobody in its place the record is emptied.
func TestSharedRecordsRefused(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	l := newCodeLock(t, clk).start().wrong(3)
	other := &otherLockout{}
	l.lockout().HandOver(t.Context(), func() (contract.KeptState, bool) { return other, true })
	if !slices.Equal(other.restored, []string{guessDisable.String()}) {
		t.Errorf("another lock was given %q", other.restored)
	}
	l.share(l).share(newCodeLock(t, clk)).opens("1234", false)
	l.lockout().HandOver(t.Context(), contract.NoKeptStateSuccessor)
	l.wantKept(0)
	l.opens("1234", true)
}

// TestGuessesOutliveAReplacement: the limit of SetCredential attempts is the lock's.
func TestGuessesOutliveAReplacement(t *testing.T) {
	t.Parallel()
	clk := timedClock()
	first := newCodeLock(t, clk).start()
	for range guessLimit {
		first.guess(statusDuplicate)
	}
	next := newCodeLock(t, clk).share(first).start()
	next.guess(contract.StatusFailure)
	clk.Advance(guessDisable)
	next.guess(statusDuplicate)
}

// trialCipher runs hook in the next comparison of a code.
type trialCipher struct{ hook func() }

func (*trialCipher) Encrypt(plain []byte) ([]byte, error) { return slices.Clone(plain), nil }

func (c *trialCipher) Decrypt(data []byte) ([]byte, error) {
	if hook := c.hook; hook != nil {
		c.hook = nil
		hook()
	}
	return slices.Clone(data), nil
}

// TestTwoServersOneAttempt: of two servers that are given a code at the same time,
// one attempt short of the limit, the second finds the lockout of the first.
func TestTwoServersOneAttempt(t *testing.T) {
	t.Parallel()
	trial := func(t *testing.T) (first, second *codeLock, cipher *trialCipher) {
		t.Helper()
		clk := timedClock()
		cipher = &trialCipher{}
		first = newCodeLock(t, clk, func(c *lock.Config) { c.Cipher = cipher }).start()
		return first, newCodeLock(t, clk).share(first).start(), cipher
	}
	// beside runs fn of the second server while the first compares a code.
	beside := func(clk *clocktest.Fake, cipher *trialCipher, fn func()) (done chan struct{}) {
		done = make(chan struct{})
		cipher.hook = func() {
			go func() { defer close(done); fn() }()
			for range 50 {
				clk.Yield()
			}
		}
		return done
	}
	t.Run("a wrong code beside a right one", func(t *testing.T) {
		t.Parallel()
		first, second, cipher := trial(t)
		second.wrong(guessLimit - 1)
		done := beside(first.clk, cipher, func() { second.opens("1234", false) })
		first.wrong(1)
		<-done
	})
	t.Run("SetCredential", func(t *testing.T) {
		t.Parallel()
		first, second, cipher := trial(t)
		for range guessLimit - 1 {
			second.guess(statusDuplicate)
		}
		done := beside(first.clk, cipher, func() { second.guess(contract.StatusFailure) })
		first.guess(statusDuplicate)
		<-done
	})
}
