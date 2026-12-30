// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// clearFailingStore is a memstore whose commit of a pending fabric row
// fails while fail is set — exactly that write, every other one lands.
type clearFailingStore struct {
	*memstore.Store
	fail atomic.Bool
}

func (s *clearFailingStore) CommitFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	if s.fail.Load() {
		return errCrashed
	}
	return s.Store.CommitFabric(ctx, fabricIndex)
}

// failSafeRig is the node's wiring of the two clusters (node/root.go):
// one store for both, AddNOC re-stamping the fail-safe, a fresh arm and
// CommissioningComplete clearing OperationalCredentials' pending state,
// the expiry rolling it back. expired, when set, runs in place of
// OnFailSafeExpiry and calls it itself.
type failSafeRig struct {
	gc *core.GeneralCommissioning
	oc *core.OperationalCredentials
}

func newFailSafeRig(t *testing.T, st core.StoreFacade, settings mstore.Settings, clk clock.Clock,
	expired func(oc *core.OperationalCredentials) func(context.Context, datatype.FabricIndex),
) failSafeRig {
	t.Helper()
	gc := newGencomm(t, core.GeneralCommissioningConfig{
		Version:                     versiontest.Profile(),
		LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
		FailSafeExpiryLengthSeconds: 900,
		Settings:                    settings,
		Clock:                       clk,
	})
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
	if expired != nil {
		gc.SetOnFailSafeExpiredForTest(expired(oc))
	}
	return failSafeRig{gc: gc, oc: oc}
}

// armAndAddNOC arms the fail-safe over PASE and runs the commissioner's
// AddNOC sequence; it returns the new fabric's index.
func (r failSafeRig) armAndAddNOC(ctx context.Context, t *testing.T) datatype.FabricIndex {
	t.Helper()
	ctx = overPASE(ctx)
	resp, err := r.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
	if err != nil {
		t.Fatalf("ArmFailSafe: %v", err)
	}
	if code := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; code != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe ErrorCode = %d", code)
	}
	_, _, idx := commissionTestFabric(ctx, t, r.oc)
	return idx
}

// commissioningComplete sends CommissioningComplete over a CASE session
// of fabric idx and reports whether it answered success.
func (r failSafeRig) commissioningComplete(ctx context.Context, t *testing.T, idx datatype.FabricIndex) bool {
	t.Helper()
	resp, err := r.gc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true}), 0x04, nil)
	if err != nil {
		return false
	}
	return resp.(gencommdef.CommissioningCompleteResponse).ErrorCode == gencommdef.CommissioningErrorOk
}

// TestGencomm_CommissioningCompleteCommitsThePendingNOCOrFails pins core2
// item 1a on the row: CommissioningComplete does not answer success while
// the fabric row stays pending. When its commit fails, it answers FAILURE
// (a store error, as the terms commit's) with the fail-safe still armed;
// a restart then rolls the fabric back, and a retried
// CommissioningComplete over a healthy store commits it — every outcome
// consistent with the answer the commissioner got.
func TestGencomm_CommissioningCompleteCommitsThePendingNOCOrFails(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		name := "restart after the failure"
		if retry {
			name = "retry after the failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := overPASE(context.Background())
			st := &clearFailingStore{Store: memstore.New()}
			r := newFailSafeRig(t, st, st, nil, nil)
			idx := r.armAndAddNOC(ctx, t)

			st.fail.Store(true)
			ok := r.commissioningComplete(ctx, t, idx)
			if ok {
				restartOpcreds(t, st.Store)
				_, err := st.GetFabric(ctx, idx)
				t.Fatalf("CommissioningComplete answered success while the fabric row could not be committed; the fabric after a restart: %v", err)
			}
			if !r.gc.FailSafeArmed() {
				t.Fatal("the failed CommissioningComplete disarmed the fail-safe")
			}
			if retry {
				st.fail.Store(false)
				if !r.commissioningComplete(ctx, t, idx) {
					t.Fatal("the retried CommissioningComplete over a healthy store failed")
				}
				restartOpcreds(t, st.Store)
				if _, err := st.GetFabric(ctx, idx); err != nil {
					t.Fatalf("a fabric CommissioningComplete committed did not survive the restart: %v", err)
				}
				return
			}
			restartOpcreds(t, st.Store)
			if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
				t.Fatalf("%d fabric(s) survived a restart after CommissioningComplete answered FAILURE", len(fabrics))
			}
		})
	}
}

// TestGencomm_ArmInTheExpiryGapWaitsForTheRollback: the
// expiry watcher disarms and releases its lock before it runs the
// rollback hook. An arm in that gap — here the PASE auto-arm — waits for
// the hook: taken as fresh, it would drop the pending AddNOC
// (ClearPendingState) before OnFailSafeExpiry reads it, and the
// uncommitted fabric would stay. The
// expiry hook is held at the gap; synctest.Wait lets the arm run as far
// as it gets before the hook goes on.
func TestGencomm_ArmInTheExpiryGapWaitsForTheRollback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := overPASE(context.Background())
		clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
		st := memstore.New()
		atGap, release := make(chan struct{}), make(chan struct{})
		r := newFailSafeRig(t, st, st, clk, func(oc *core.OperationalCredentials) func(context.Context, datatype.FabricIndex) {
			return func(ctx context.Context, fi datatype.FabricIndex) {
				close(atGap)
				<-release
				oc.OnFailSafeExpiry(ctx, fi)
			}
		})
		r.armAndAddNOC(ctx, t)
		// Stop the new window's watcher however the test ends, so the bubble
		// has no goroutine left waiting on the fake clock.
		defer func() { _ = r.gc.Close(ctx) }()

		clk.Advance(61 * time.Second)
		<-atGap
		armed := make(chan struct{})
		go func() {
			defer close(armed)
			_ = r.gc.Ctl().ArmOnPaseSession(ctx, 0)
		}()
		synctest.Wait()
		close(release)
		<-armed
		synctest.Wait()
		if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
			t.Fatalf("%d fabric(s) survived the expiry: the arm in the gap dropped the pending AddNOC before the rollback read it", len(fabrics))
		}
		if !r.gc.FailSafeArmed() {
			t.Fatal("the PASE auto-arm armed nothing")
		}
	})
}

// TestGencomm_ArmOverADueWindowRollsItBack is the other half of item 1b:
// a window whose deadline has passed but whose watcher has not run yet
// counted as fresh for ArmFailSafeFor, which dropped the pending AddNOC
// and replaced the watcher — the window's rollback never ran. The fake's
// wall step moves Now past the deadline without firing the timer. The rig
// wires no PASE close, so the auto-arm's session survives the rollback and
// is armed for (the session it ends: general_commissioning_due_window_test.go).
func TestGencomm_ArmOverADueWindowRollsItBack(t *testing.T) {
	t.Parallel()
	ctx := overPASE(context.Background())
	clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
	st := memstore.New()
	r := newFailSafeRig(t, st, st, clk, nil)
	r.armAndAddNOC(ctx, t)

	clk.StepWall(61 * time.Second)
	_ = r.gc.Ctl().ArmOnPaseSession(ctx, 0)
	if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 0 {
		t.Fatalf("%d fabric(s) survived an arm over the due window: its rollback never ran", len(fabrics))
	}
	if !r.gc.FailSafeArmed() {
		t.Fatal("the PASE auto-arm armed nothing")
	}
	_ = r.gc.Close(ctx)
}

// TestGencomm_AGroupSubjectHoldsNoFailSafe: a group subject on the
// fail-safe's fabric neither commits the commissioning —
// CommissioningComplete answers InvalidAuthentication and the row stays
// pending — nor arms, disarms or matches the fail-safe. The IM gate keeps
// a group from these commands on the wire (they need Administer); this
// holds for a host that calls the server directly.
func TestGencomm_AGroupSubjectHoldsNoFailSafe(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := newRowStore(memstore.New())
	r := newRowRig(t, st, nil)
	if resp, err := r.gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60}); err != nil || resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("ArmFailSafe: %+v, %v", resp, err)
	}
	_, _, idx := commissionTestFabric(ctx, t, r.oc)
	group := contract.Subject{AuthMode: datatype.AuthModeGroup, Fabric: idx}
	resp, err := r.gc.MatterInvoke(contract.WithSubject(ctx, group), 0x04, nil)
	if err != nil || resp.(gencommdef.CommissioningCompleteResponse).ErrorCode != gencommdef.CommissioningErrorInvalidAuthentication {
		t.Fatalf("CommissioningComplete from a group = %+v, %v; want InvalidAuthentication", resp, err)
	}
	if fabrics, _ := st.ListFabrics(ctx); len(fabrics) != 1 || fabrics[0].Pending == mstore.FabricCommitted {
		t.Fatalf("fabrics = %+v after a group's CommissioningComplete, want fabric %d pending", fabrics, idx)
	}
	for _, seconds := range []uint16{0, 60} {
		if resp, err := r.gc.MatterInvoke(contract.WithSubject(ctx, group), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds}); specserver.StatusOf(err) != contract.StatusUnsupportedAccess {
			t.Fatalf("ArmFailSafe(%d) from a group = %+v, %v; want UnsupportedAccess", seconds, resp, err)
		}
	}
	if fabric, armed := r.gc.FailSafeFabric(); !armed || fabric != idx {
		t.Fatalf("FailSafeFabric = %d, %v after the group's arms; want armed for %d", fabric, armed, idx)
	}
	if core.FailSafeArmedFor(r.gc.FailSafeFabric, group) {
		t.Fatal("FailSafeArmedFor answered true for a group subject")
	}
	if !r.commissioningComplete(ctx, t, idx) {
		t.Fatalf("CommissioningComplete over CASE of fabric %d failed", idx)
	}
}
