// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestGencomm_HookPanicLeavesTheLockFree: a hook an arm or
// CommissioningComplete runs while it holds the cluster's lock released —
// the fresh start (onFailSafeStarting) or the rollback of a due window
// (onFailSafeExpired) — panics, and the dispatcher recovers it, as
// transport/udp's safeDispatch does. The cluster's lock is free afterwards
// on every path: before, the PASE auto-arm left it locked after a starting
// hook's panic, and every later read of the cluster blocked.
func TestGencomm_HookPanicLeavesTheLockFree(t *testing.T) {
	t.Parallel()
	const fabric = 1
	for _, c := range []struct {
		name string
		// due arms a window for fabric and moves the clock past it; the
		// expiry hook panics. Without it the starting hook panics.
		due bool
		run func(ctx context.Context, gc *core.GeneralCommissioning)
	}{
		{"starting hook, PASE auto-arm", false, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_ = gc.Ctl().ArmOnPaseSession(ctx, 0)
		}},
		{"starting hook, ArmFailSafe", false, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_, _ = gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		}},
		{"starting hook, ArmFailSafeFor", false, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_ = gc.Ctl().ArmFailSafeFor(ctx, 60, fabric)
		}},
		{"expiry hook, PASE auto-arm", true, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_ = gc.Ctl().ArmOnPaseSession(ctx, 0)
		}},
		{"expiry hook, ArmFailSafe", true, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_, _ = gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		}},
		{"expiry hook, CommissioningComplete", true, func(ctx context.Context, gc *core.GeneralCommissioning) {
			_, _ = gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true}), 0x04, nil)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clk := clocktest.New(time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
			gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), FailSafeExpiryLengthSeconds: 900, Clock: clk})
			defer func() { _ = gc.Close(ctx) }()
			if c.due {
				if err := gc.Ctl().ArmFailSafeFor(ctx, 60, fabric); err != nil {
					t.Fatalf("ArmFailSafeFor: %v", err)
				}
				gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { panic("expiry hook") })
				clk.StepWall(61 * time.Second)
			} else {
				gc.SetOnFailSafeStartingForTest(func(context.Context) []datatype.FabricIndex { panic("starting hook") })
			}
			recovered := func() (p any) {
				defer func() { p = recover() }()
				c.run(ctx, gc)
				return nil
			}()
			if recovered == nil {
				t.Fatal("the hook did not panic: the path under test did not run it")
			}
			read := make(chan struct{})
			go func() {
				gc.FailSafeArmed()
				close(read)
			}()
			wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			select {
			case <-read:
			case <-wait.Done():
				t.Fatalf("FailSafeArmed still blocked after the recovered panic (%v): the cluster's lock stays held", recovered)
			}
		})
	}
}

// TestGencomm_CompleteHookPanicStillEndsTheWindowAndClosesPASE: the
// OnCommissioningComplete callbacks run after the fail-safe is disarmed,
// before the window's end and the PASE sessions' clearing. A callback
// that panics skips neither the next callback nor those two — they run,
// in that order — and the panic is logged instead of reaching the caller
// (ADR 0025 principle 10).
func TestGencomm_CompleteHookPanicStillEndsTheWindowAndClosesPASE(t *testing.T) {
	t.Parallel()
	ctx := overPASE(context.Background())
	st := memstore.New()
	var logged bytes.Buffer
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 900,
		Settings:                    st,
		Logger:                      slog.New(slog.NewTextHandler(&logged, nil)),
	})
	gc.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) { panic("complete hook") })
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:          versiontest.Profile(),
		Store:            st,
		SupportedFabrics: 5,
		FailSafe:         gc.Ctl(),
	})
	if err != nil {
		t.Fatal(err)
	}
	wireFailSafeRig(gc, oc)
	var order []string
	gc.OnCommissioningComplete(func(context.Context, datatype.FabricIndex) { order = append(order, "second") })
	gc.SetOnCommissionedForTest(func() { order = append(order, "window") })
	gc.SetCommissioningCompleteSessionCloserForTest(func() { order = append(order, "pase") })
	idx := failSafeRig{gc: gc, oc: oc}.armAndAddNOC(ctx, t)

	recovered := func() (p any) {
		defer func() { p = recover() }()
		_, _ = gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true}), 0x04, nil)
		return nil
	}()
	if recovered != nil {
		t.Fatalf("recovered %v, want the callback's panic contained", recovered)
	}
	if !strings.Contains(logged.String(), "panic=\"complete hook\"") {
		t.Fatalf("the contained panic was not logged: %q", logged.String())
	}
	if !slices.Equal(order, []string{"second", "window", "pase"}) {
		t.Fatalf("after the callback's panic ran %v, want [second window pase]", order)
	}
	if gc.FailSafeArmed() {
		t.Fatal("the fail-safe is armed after the completed CommissioningComplete")
	}
}
