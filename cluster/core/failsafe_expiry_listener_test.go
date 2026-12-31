// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// newArmedGencomm is a server whose fail-safe is armed and whose Breadcrumb an
// expiry resets.
func newArmedGencomm(t *testing.T) *core.GeneralCommissioning {
	t.Helper()
	gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), LocationCapability: gencommdef.RegulatoryLocationTypeIndoor})
	t.Cleanup(func() { _ = gc.Close(context.Background()) })
	if err := gc.Ctl().ArmFailSafeFor(t.Context(), 60, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := gc.MatterWrite(caseCtx(), gencommdef.AttrBreadcrumb, uint64(5)); err != nil {
		t.Fatal(err)
	}
	return gc
}

// TestABlockedListenerDoesNotHoldUpTheRollback: the role's expiry runs to its end
// and the PASE sessions close although a listener of the expiry's change blocks,
// also when the rollback removes the node's last fabric, which has the server
// store in between.
func TestABlockedListenerDoesNotHoldUpTheRollback(t *testing.T) {
	t.Parallel()
	for name, lastFabric := range map[string]bool{"a fabric stays": false, "the last fabric goes": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gc := newArmedGencomm(t)
				rolledBack, closed, told := false, false, 0
				gc.SetOnFailSafeExpiredForTest(func(ctx context.Context, _ datatype.FabricIndex) {
					if lastFabric {
						if err := gc.Ctl().LastFabricRemoved(ctx); err != nil {
							t.Error(err)
						}
					}
					rolledBack = true
				})
				gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { closed = true }))
				release := make(chan struct{})
				gc.OnAttributeChange(func(context.Context, contract.Change) {
					<-release
					told++
				})
				go gc.Ctl().ExpireFailSafe(t.Context())
				synctest.Wait()
				if !rolledBack || !closed {
					t.Errorf("while a listener blocks: rolled back %v, PASE sessions closed %v, want both", rolledBack, closed)
				}
				close(release)
				synctest.Wait()
				if told != 1 {
					t.Errorf("told %d changes once the listener is free, want the Breadcrumb's", told)
				}
			})
		})
	}
}

// TestAListenerArmsFromTheExpirysChange: a listener that arms a fail-safe when it
// hears the expiry's change finds no rollback in flight that would wait for it.
func TestAListenerArmsFromTheExpirysChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gc := newArmedGencomm(t)
		armed := 0
		gc.OnAttributeChange(func(ctx context.Context, _ contract.Change) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := gc.Ctl().ArmFailSafeFor(ctx, 60, 1); err != nil {
				t.Errorf("the listener's arm: %v", err)
				return
			}
			armed++
		})
		gc.Ctl().ExpireFailSafe(t.Context())
		if armed != 1 || !gc.FailSafeArmed() {
			t.Errorf("armed %d times, the fail-safe armed %v, want once and true", armed, gc.FailSafeArmed())
		}
	})
}

// TestAPanickingRollbackIsTold: the reset Breadcrumb is told although the role's
// expiry panics.
func TestAPanickingRollbackIsTold(t *testing.T) {
	t.Parallel()
	gc := newArmedGencomm(t)
	told := 0
	gc.OnAttributeChange(func(context.Context, contract.Change) { told++ })
	gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { panic("the role") })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the role's panic was swallowed")
			}
		}()
		gc.Ctl().ExpireFailSafe(t.Context())
	}()
	if told != 1 {
		t.Errorf("told %d changes, want the Breadcrumb's", told)
	}
	if _, err := gc.MatterWrite(caseCtx(), gencommdef.AttrBreadcrumb, uint64(6)); err != nil || told != 2 {
		t.Errorf("the next change: %v, told %d, want it told too", err, told)
	}
}
