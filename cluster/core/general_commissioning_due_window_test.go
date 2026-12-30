// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestGencomm_ArmOverADueWindowArmsNothingForAnEndedSession: an arm that
// finds the window armed but past its deadline runs that window's rollback
// itself. When the rollback ends the arming session — every PASE session,
// closed by onFailSafeRolledBack (the bridge's PASE close), or a CASE
// session of the fabric the window's AddNOC added, which it removes — the
// arm leaves no fail-safe armed for nobody; an arm from a session the
// rollback leaves standing arms as before. The fake's wall step moves Now
// past the deadline without firing the watcher.
func TestGencomm_ArmOverADueWindowArmsNothingForAnEndedSession(t *testing.T) {
	t.Parallel()
	arm := func(ctx context.Context, r failSafeRig) error {
		_, err := r.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		return err
	}
	for _, c := range []struct {
		name string
		// arm runs the arm in the gap over the rig whose window AddNOC
		// re-stamped with fabric idx; wantErr: the wire arm's answer.
		arm     func(ctx context.Context, r failSafeRig, idx uint8) error
		wantErr bool
	}{
		{"PASE auto-arm", func(ctx context.Context, r failSafeRig, _ uint8) error {
			_ = r.gc.Ctl().ArmOnPaseSession(ctx, 0)
			return nil
		}, false},
		{"ArmFailSafe over PASE", func(ctx context.Context, r failSafeRig, _ uint8) error {
			return arm(ctx, r)
		}, true},
		{"ArmFailSafe over CASE of the added fabric", func(ctx context.Context, r failSafeRig, idx uint8) error {
			return arm(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: datatype.FabricIndex(idx), FabricFiltered: true}), r)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
			clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
			st := memstore.New()
			r := newFailSafeRig(t, st, st, clk, nil)
			var pasesClosed atomic.Int32
			r.gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) { pasesClosed.Add(1) }))
			idx := r.armAndAddNOC(ctx, t)
			defer func() { _ = r.gc.Close(ctx) }()

			clk.StepWall(61 * time.Second)
			err := c.arm(ctx, r, uint8(idx))
			if c.wantErr && specserver.StatusOf(err) != contract.StatusFailure {
				t.Fatalf("the arm: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusFailure)
			}
			if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
				t.Fatalf("%d fabric(s) survived an arm over the due window: its rollback never ran", len(fabrics))
			}
			if pasesClosed.Load() != 1 {
				t.Fatalf("the rollback closed the PASE sessions %d times, want 1", pasesClosed.Load())
			}
			if r.gc.FailSafeArmed() {
				t.Fatal("the arm left a fail-safe armed for a session its own rollback ended")
			}
		})
	}
}

// TestGencomm_ArmOverADueWindowFromASurvivingSessionArms is the control:
// a committed fabric's CASE arm over a due window that its rollback leaves
// standing — the window was armed over PASE and no AddNOC re-stamped it —
// arms a fresh fail-safe for that fabric.
func TestGencomm_ArmOverADueWindowFromASurvivingSessionArms(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	st := memstore.New()
	r := newFailSafeRig(t, st, st, clk, nil)
	r.gc.SetFailSafeSessionCloserForTest(closeNamingNone(func(context.Context) {}))
	idx := r.armAndAddNOC(ctx, t)
	if !r.commissioningComplete(ctx, t, idx) {
		t.Fatal("CommissioningComplete failed")
	}
	defer func() { _ = r.gc.Close(ctx) }()
	if resp, err := r.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe over PASE: %+v, %v", resp, err)
	}

	clk.StepWall(61 * time.Second)
	resp, err := r.gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe over CASE of the committed fabric: %+v, %v; want OK", resp, err)
	}
	if fabric, armed := r.gc.FailSafeFabric(); !armed || fabric != idx {
		t.Fatalf("FailSafeFabric = %d, %v; want %d, armed", fabric, armed, idx)
	}
}

// TestGencomm_CommissioningCompleteOnADueWindowCommitsNothing: a
// CommissioningComplete that arrives once the window is past its deadline,
// before the watcher ran, answers NoFailSafe and the window's AddNOC is
// rolled back.
func TestGencomm_CommissioningCompleteOnADueWindowCommitsNothing(t *testing.T) {
	t.Parallel()
	ctx := overPASE(context.Background())
	clk := clocktest.New(time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
	st := memstore.New()
	r := newFailSafeRig(t, st, st, clk, nil)
	idx := r.armAndAddNOC(ctx, t)
	defer func() { _ = r.gc.Close(ctx) }()
	clk.StepWall(61 * time.Second)
	resp, err := r.gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true}), 0x04, nil)
	if err != nil {
		t.Fatalf("CommissioningComplete: %v", err)
	}
	if code := resp.(gencommdef.CommissioningCompleteResponse).ErrorCode; code != gencommdef.CommissioningErrorNoFailSafe {
		t.Fatalf("CommissioningComplete on a due window: ErrorCode %d, want NoFailSafe (%d)", code, gencommdef.CommissioningErrorNoFailSafe)
	}
	if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
		t.Fatalf("%d fabric(s) after a CommissioningComplete on a due window, want the AddNOC rolled back", len(fabrics))
	}
}

// TestGencomm_PASEAutoArmReArmsThePASEFailSafe: every new PASE session
// arms the fail-safe for 60 s — a fresh one when none is armed, and the
// one a PASE session armed is re-armed to 60 s from now (matter.js
// GeneralCommissioningServer.ts #handleAddedPaseSessions → #armFailSafe →
// failsafeContext.extend at 2fc8945be) — while a fail-safe an
// administrator armed over CASE is left as it is (extend refuses another
// fabric). Check and arm are one step. The re-arm keeps the Breadcrumb, as
// matter.js re-arms with the current one
// (GeneralCommissioningServer.ts:66, :118-120 at 2fc8945be).
func TestGencomm_PASEAutoArmReArmsThePASEFailSafe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		ctx        context.Context
		wantArmed  bool
		wantFabric uint8
	}{
		{"armed over PASE", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), false, 0},
		{"armed over CASE", contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true}), true, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
			gc := newGencomm(t, core.GeneralCommissioningConfig{Version: versiontest.Profile(), Clock: clk})
			if resp, err := gc.MatterInvoke(c.ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 900, Breadcrumb: 7}); err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("ArmFailSafe: %+v, %v", resp, err)
			}
			defer func() { _ = gc.Close(context.Background()) }()
			_ = gc.Ctl().ArmOnPaseSession(context.Background(), 0)
			if v, _ := gc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); v.(uint64) != 7 {
				t.Fatalf("Breadcrumb after a new PASE session's arm = %v, want 7 (kept)", v)
			}
			clk.StepWall(61 * time.Second)
			fabric, armed := gc.FailSafeFabric()
			if armed != c.wantArmed || fabric != datatype.FabricIndex(c.wantFabric) {
				t.Fatalf("61 s after a new PASE session: FailSafeFabric = %d, %v; want %d, %v", fabric, armed, c.wantFabric, c.wantArmed)
			}
		})
	}
}
