// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// codeBook keeps a lock's codes over the restarts of a test.
type codeBook struct {
	*memstore.Store
	mu    sync.Mutex
	saved map[string]store.DoorLockAuth
}

func (b *codeBook) LoadDoorLockAuth(_ context.Context, key string) (store.DoorLockAuth, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	auth, ok := b.saved[key]
	return auth, ok, nil
}

func (b *codeBook) SaveDoorLockAuth(_ context.Context, key string, auth store.DoorLockAuth) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.saved[key] = auth
	return nil
}

// codeKind is a lock that asks for a PIN and allows limit wrong codes within
// disable seconds, its codes in book.
func codeKind(book *codeBook, limit, disable uint8) timedKind {
	return timedKind{
		cluster: lockdef.ClusterID,
		build: func(t *testing.T, h *timedHardware) node.Endpoint {
			t.Helper()
			initial := lockdef.Patch{
				RequirePinForRemoteOperation: new(true), MinPinCodeLength: new(uint8(4)), MaxPinCodeLength: new(uint8(8)),
				NumberOfTotalUsersSupported: new(uint16(5)), NumberOfPinUsersSupported: new(uint16(5)), NumberOfCredentialsSupportedPerUser: new(uint8(5)),
				WrongCodeEntryLimit: &limit, UserCodeTemporaryDisableTime: &disable,
			}
			d, err := device.NewDoorLock(t.Context(), timedOptions(), lockdef.Declare{
				StateSource: h, AuthStore: book, Initial: initial,
				Features: lockdef.FeaturePinCredential | lockdef.FeatureUser | lockdef.FeatureCredentialOverTheAirAccess,
			})
			if err != nil {
				t.Fatal(err)
			}
			return d
		},
	}
}

// codeRig is a timedRig whose lock knows the code 1234.
type codeRig struct {
	*timedRig
	book *codeBook
}

func newCodeRig(t *testing.T) codeRig {
	t.Helper()
	book := &codeBook{Store: memstore.New(), saved: map[string]store.DoorLockAuth{}}
	r := codeRig{newTimedRig(t, codeKind(book, 3, 30)), book}
	ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	res, err := r.server().MatterInvoke(ctx, lockdef.CmdSetCredential, lockdef.SetCredentialRequest{
		OperationType: lockdef.DataOperationTypeAdd, CredentialData: []byte("1234"),
		Credential: lockdef.CredentialStruct{CredentialType: lockdef.CredentialTypePin, CredentialIndex: 1},
		UserIndex:  spec.NullOf[uint16](), UserStatus: spec.NullOf[lockdef.UserStatusEnum](), UserType: spec.NullOf[lockdef.UserTypeEnum](),
	})
	if got, ok := res.(lockdef.SetCredentialResponse); err != nil || !ok || got.Status != contract.StatusSuccess {
		t.Fatalf("SetCredential: %+v, %v", res, err)
	}
	r.opens("1234", true)
	return r
}

// opens unlocks with the code and wants the lock to take it or not.
func (r codeRig) opens(code string, want bool) {
	r.t.Helper()
	pin := []byte(code)
	ctx := contract.WithSubject(r.t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	_, err := r.server().MatterInvoke(ctx, lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: &pin})
	if (err == nil) != want {
		r.t.Fatalf("unlock with %q: %v, want it taken: %t", code, err, want)
	}
}

func (r codeRig) wrong(n int) {
	r.t.Helper()
	for range n {
		r.opens("9999", false)
	}
}

func (r codeRig) replace() {
	r.t.Helper()
	if err := r.n.Aggregator().Replace(r.t.Context(), endpoint.StringKey(timedKey), r.kind.build(r.t, r.hw)); err != nil {
		r.t.Fatal(err)
	}
}

// keptLockout is the stored duration of the lockout.
func (r codeRig) keptLockout() string {
	r.t.Helper()
	v, _, err := r.st.GetSetting(r.t.Context(), store.Setting(fmt.Sprintf("nonvolatile.%s.%04x.lockout", timedKey, lockdef.ClusterID)))
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

// wantKept wants the stored lockout to become want.
func (r codeRig) wantKept(want string) {
	r.t.Helper()
	r.until(fmt.Sprintf("the stored lockout to be %q", want), func() bool { return r.keptLockout() == want })
}

// lockedOutFor wants the right code refused for d and taken then.
func (r codeRig) lockedOutFor(d time.Duration) {
	r.t.Helper()
	r.opens("1234", false)
	r.clk.Advance(d - time.Second)
	r.opens("1234", false)
	r.clk.Advance(time.Second)
	r.opens("1234", true)
	r.wantKept("")
}

// TestLockoutIsStoredWhileItRuns: the store learns when a lockout begins and when
// it ends, and nothing of an attempt.
func TestLockoutIsStoredWhileItRuns(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.wrong(2)
	r.wantKept("")
	r.wrong(1)
	if got := r.keptLockout(); got != "30s" {
		t.Fatalf("kept %q once the command was answered, want the lockout", got)
	}
	r.clk.Advance(30 * time.Second)
	r.wantKept("")
	r.opens("1234", true)
}

// TestLockoutRunsAnewAfterARestart: whole, whatever was left of it, and the count
// is zero afterwards.
func TestLockoutRunsAnewAfterARestart(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ before, downtime time.Duration }{
		"at once":                   {0, 0},
		"late, and down for longer": {20 * time.Second, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodeRig(t)
			r.wrong(3)
			r.clk.Advance(c.before)
			r.restart(c.downtime, true, false)
			r.lockedOutFor(30 * time.Second)
			r.wrong(2)
			r.opens("1234", true)
		})
	}
}

// TestLockoutEndsByItselfAfterARestart: nobody has to ask for the store to forget
// it, so the start after the next one finds none.
func TestLockoutEndsByItselfAfterARestart(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.wrong(3)
	r.restart(time.Minute, true, false)
	r.wantKept("30s")
	r.clk.Advance(30 * time.Second)
	r.wantKept("")
	r.restart(0, true, false)
	r.opens("1234", true)
}

// TestNoLockoutAfterARestartWithoutOne: a count below the limit, and a lockout that
// was over, leave nothing.
func TestNoLockoutAfterARestartWithoutOne(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.wrong(2)
	r.restart(0, true, false)
	r.wrong(2)
	r.opens("1234", true)
	r.wrong(3)
	r.clk.Advance(30 * time.Second)
	r.wantKept("")
	r.restart(0, true, false)
	r.opens("1234", true)
}

// TestTheSameLockOnTheNextNode: a server that lived through the node's end knows
// what was left.
func TestTheSameLockOnTheNextNode(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]time.Duration{"within": 10 * time.Second, "after": time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodeRig(t)
			r.wrong(3)
			r.stop()
			r.clk.Advance(down)
			r.start()
			if name == "within" {
				r.lockedOutFor(20 * time.Second)
				return
			}
			r.opens("1234", true)
			r.wantKept("")
		})
	}
}

// TestAttemptsOutliveAReplacement: the lock put in the place of another one goes on
// with its count, and with what is left of its lockout.
func TestAttemptsOutliveAReplacement(t *testing.T) {
	t.Parallel()
	t.Run("the count", func(t *testing.T) {
		t.Parallel()
		r := newCodeRig(t)
		r.wrong(2)
		r.replace()
		r.wrong(1)
		r.lockedOutFor(30 * time.Second)
	})
	t.Run("the lockout", func(t *testing.T) {
		t.Parallel()
		r := newCodeRig(t)
		r.wrong(3)
		for range 2 {
			r.clk.Advance(5 * time.Second)
			r.replace()
			if got := r.keptLockout(); got != "30s" {
				t.Fatalf("kept %q after the replacement", got)
			}
		}
		r.lockedOutFor(20 * time.Second)
	})
	t.Run("a restart after it", func(t *testing.T) {
		t.Parallel()
		r := newCodeRig(t)
		r.wrong(3)
		r.replace()
		r.restart(0, true, false)
		r.lockedOutFor(30 * time.Second)
	})
}

// TestTheNextLockKnowsOfTheAttemptsAtOnce: while the replacement still waits for a
// command of the lock before, the one in place counts on.
func TestTheNextLockKnowsOfTheAttemptsAtOnce(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.wrong(2)
	code := []byte("1234")
	r.kind.cmd, r.kind.fields = lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{PinCode: &code}
	before := r.server()
	release, answered := r.beginHeld()
	next := r.kind.build(t, r.hw)
	replaced := make(chan error, 1)
	go func() { replaced <- r.n.Aggregator().Replace(t.Context(), endpoint.StringKey(timedKey), next) }()
	r.until("the new server", func() bool { return r.server() != before })
	r.wrong(1)
	r.opens("1234", false)
	release()
	<-answered
	if err := <-replaced; err != nil {
		t.Fatal(err)
	}
	r.wantKept("30s")
	r.lockedOutFor(30 * time.Second)
}

// TestLockoutOfARefusingStore: the lockout holds without the store, and is stored
// once it takes writes again.
func TestLockoutOfARefusingStore(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.st.refuse(true)
	r.wrong(3)
	r.opens("1234", false)
	if got := r.keptLockout(); got != "" {
		t.Fatalf("kept %q by a store that refuses", got)
	}
	r.st.refuse(false)
	r.restart(0, true, false)
	r.lockedOutFor(30 * time.Second)
}

// TestLockoutWaitsForTheDevice: a lock that was taken out of the topology comes back
// with its lockout, or with the count of wrong codes, whether as the same device or
// declared anew. The time goes on by the clock meanwhile; after a restart the lockout
// lasts its whole time.
func TestLockoutWaitsForTheDevice(t *testing.T) {
	t.Parallel()
	remove := func(r codeRig) {
		r.t.Helper()
		if err := r.n.Aggregator().Remove(r.t.Context(), endpoint.StringKey(timedKey)); err != nil {
			r.t.Fatal(err)
		}
	}
	back := func(r codeRig) {
		r.t.Helper()
		if err := r.n.Aggregator().Add(r.t.Context(), r.kind.build(r.t, r.hw)); err != nil {
			r.t.Fatal(err)
		}
	}
	for name, run := range map[string]func(r codeRig){
		"declared anew": func(r codeRig) {
			r.wrong(3)
			remove(r)
			r.clk.Advance(10 * time.Second)
			back(r)
			r.lockedOutFor(20 * time.Second)
			r.wantKept("")
		},
		"after its end": func(r codeRig) {
			r.wrong(3)
			remove(r)
			r.clk.Advance(30 * time.Second)
			back(r)
			r.opens("1234", true)
			r.wantKept("")
		},
		"the count": func(r codeRig) {
			r.wrong(2)
			remove(r)
			back(r)
			r.wrong(1)
			r.wantKept("30s")
		},
		"a restart meanwhile": func(r codeRig) {
			r.wrong(3)
			remove(r)
			r.restart(time.Hour, true, false)
			r.lockedOutFor(30 * time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(newCodeRig(t))
		})
	}
}

// TestLockoutGoesWithTheDevice: a forgotten endpoint and a factory reset leave no
// lockout, in the store or in a device that comes back.
func TestLockoutGoesWithTheDevice(t *testing.T) {
	t.Parallel()
	for name, drop := range map[string]func(r codeRig) error{
		"forgotten": func(r codeRig) error { return r.n.Aggregator().Forget(r.t.Context(), endpoint.StringKey(timedKey)) },
		"reset":     func(r codeRig) error { return r.n.FactoryReset(r.t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newCodeRig(t)
			r.wrong(3)
			if got := r.keptLockout(); got != "30s" {
				t.Fatalf("kept %q, want the lockout", got)
			}
			if err := drop(r); err != nil {
				t.Fatal(err)
			}
			r.wantKept("")
			r.stop()
			r.start()
			// The limit counts from zero, so the third code is the first to lock out.
			r.wrong(2)
			r.wantKept("")
			r.wrong(1)
			r.wantKept("30s")
		})
	}
}

// TestLockoutAndChangedSettings: a lockout lasts as long as it was given, whatever
// the two attributes say at the next start, or if the lock serves them no more.
func TestLockoutAndChangedSettings(t *testing.T) {
	t.Parallel()
	t.Run("changed", func(t *testing.T) {
		t.Parallel()
		r := newCodeRig(t)
		r.wrong(3)
		r.kind = codeKind(r.book, 5, 200)
		r.restart(0, true, false)
		r.lockedOutFor(30 * time.Second)
		r.wrong(4)
		r.opens("1234", true)
	})
	t.Run("unset", func(t *testing.T) {
		t.Parallel()
		r := newCodeRig(t)
		r.wrong(3)
		r.kind = timedKinds["UnlockWithTimeout"] // takes no codes
		r.restart(0, true, false)
		ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
		if _, err := r.server().MatterInvoke(ctx, lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{}); err == nil {
			t.Fatal("the lockout ended with the attributes")
		}
		r.clk.Advance(30 * time.Second)
		r.invoke(lockdef.CmdUnlockDoor, lockdef.UnlockDoorRequest{})
		r.wantKept("")
	})
}

// TestAStoredLockoutIsBounded: a value the attribute could not state is its
// maximum, and one that is no duration is none.
func TestAStoredLockoutIsBounded(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]time.Duration{"10000h0m0s": 255 * time.Second, "soon": 0} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			r := newCodeRig(t)
			r.stop()
			key := store.Setting(fmt.Sprintf("nonvolatile.%s.%04x.lockout", timedKey, lockdef.ClusterID))
			if err := r.st.SetSetting(t.Context(), key, value); err != nil {
				t.Fatal(err)
			}
			r.dev = r.kind.build(t, r.hw)
			r.start()
			if want == 0 {
				r.opens("1234", true)
				return
			}
			r.lockedOutFor(want)
		})
	}
}

// TestLockoutLeavesTheHandAlone: what the host reports of the lock counts as
// before, and a relock that is due runs.
func TestLockoutLeavesTheHandAlone(t *testing.T) {
	t.Parallel()
	r := newCodeRig(t)
	r.wrong(3)
	r.restart(0, true, false)
	for _, open := range []bool{true, false, true} {
		r.hw.state(true, open)
		v, _ := r.server().MatterRead(t.Context(), lockdef.AttrLockState)
		if locked := v == uint8(lockdef.LockStateLocked); locked == open {
			t.Fatalf("LockState %v, the lock is open: %t", v, open)
		}
	}
	r.opens("1234", false)
}
