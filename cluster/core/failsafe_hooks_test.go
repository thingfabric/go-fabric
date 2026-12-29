// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// rollbackInFlight expires gc's fail-safe through a session closer that
// names closed and blocks until release closes; it returns once the closer
// runs, the rollback in flight.
func rollbackInFlight(t *testing.T, gc *core.GeneralCommissioning, closed []datatype.SessionID) (release, done chan struct{}) {
	t.Helper()
	entered := make(chan struct{})
	release, done = make(chan struct{}), make(chan struct{})
	gc.SetFailSafeSessionCloserForTest(func(context.Context) []datatype.SessionID {
		close(entered)
		<-release
		return closed
	})
	if err := gc.Ctl().ArmFailSafeFor(t.Context(), 60, 0); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(done)
		gc.Ctl().ExpireFailSafe(context.Background())
	}()
	<-entered
	return release, done
}

// TestArmOnPaseSessionAfterTheRollbacksClose: a PASE arm that waits for a
// rollback whose session closer closed other sessions arms its own; one
// whose session the closer named is refused; an unnamed arm (session 0) is
// refused by any close.
func TestArmOnPaseSessionAfterTheRollbacksClose(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		arm     func(ctx context.Context, gc *core.GeneralCommissioning) error
		refused bool
	}{
		{"a session opened after the close", func(ctx context.Context, gc *core.GeneralCommissioning) error {
			return gc.Ctl().ArmOnPaseSession(ctx, 7)
		}, false},
		{"a session the close named", func(ctx context.Context, gc *core.GeneralCommissioning) error {
			return gc.Ctl().ArmOnPaseSession(ctx, 5)
		}, true},
		{"the unnamed arm", func(ctx context.Context, gc *core.GeneralCommissioning) error {
			return gc.Ctl().ArmOnPaseSession(ctx, 0)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
				release, done := rollbackInFlight(t, gc, []datatype.SessionID{5})
				armed := make(chan error, 1)
				go func() { armed <- c.arm(context.Background(), gc) }()
				// The arm waits for the rollback in flight.
				synctest.Wait()
				select {
				case err := <-armed:
					t.Fatalf("the arm returned (%v) while the rollback was in flight", err)
				default:
				}
				close(release)
				<-done
				err := <-armed
				if (err != nil) != c.refused {
					t.Fatalf("arm = %v, want refused %v", err, c.refused)
				}
				if gc.FailSafeArmed() == c.refused {
					t.Errorf("fail-safe armed %v after the arm, want %v", gc.FailSafeArmed(), !c.refused)
				}
				// The armed fail-safe's watch ends with it.
				gc.SetFailSafeSessionCloserForTest(nil)
				gc.Ctl().ExpireFailSafe(context.Background())
				synctest.Wait()
			})
		})
	}
}

// TestFailSafeExpiryNamesTheArmingAndTheAddedFabric: the expiry hook
// tells the fabric that armed the fail-safe from the one an AddNOC
// added, where the configured OnFailSafeExpired hook's one fabric is
// either.
func TestFailSafeExpiryNamesTheArmingAndTheAddedFabric(t *testing.T) {
	t.Parallel()
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	var got []core.FailSafeExpiry
	var old []uint8
	gc.SetOnFailSafeExpiryForTest(func(_ context.Context, e core.FailSafeExpiry) { got = append(got, e) })
	gc.SetOnFailSafeExpiredForTest(func(_ context.Context, f datatype.FabricIndex) { old = append(old, uint8(f)) })
	if err := gc.Ctl().ArmOnPaseSession(t.Context(), 9); err != nil {
		t.Fatal(err)
	}
	gc.Ctl().SetCurrentFabric(3) // AddNOC installed fabric 3
	gc.Ctl().ExpireFailSafe(t.Context())
	if len(got) != 1 || got[0] != (core.FailSafeExpiry{ArmedFabric: 0, AddedFabric: 3, OverPASE: true}) {
		t.Fatalf("SetOnFailSafeExpiry saw %+v, want armed over PASE, fabric 3 added", got)
	}
	if len(old) != 1 || old[0] != 3 {
		t.Errorf("the deprecated hook saw %v, want the one fabric 3", old)
	}

	if err := gc.Ctl().ArmFailSafeFor(t.Context(), 60, 2); err != nil {
		t.Fatal(err)
	}
	gc.Ctl().ExpireFailSafe(t.Context())
	if len(got) != 2 || got[1] != (core.FailSafeExpiry{ArmedFabric: 2}) {
		t.Errorf("an expiry armed over fabric 2's CASE session reported %+v, want ArmedFabric 2 only", got)
	}
}
