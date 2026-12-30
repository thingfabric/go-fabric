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

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
)

// TestGencomm_ReArmKeepsOneExpiryWatcher pins the fail-safe's expiry
// watcher: one per armed window, replaced on a re-arm and stopped on a
// disarm. Before, every arm and re-arm started a goroutine with a timer
// of its own that slept to its own deadline — a commissioner that
// re-arms every few seconds left one parked per re-arm. The fake clock
// counts the armed timers; the expiry fires once, at the last deadline.
//
// It runs in a synctest bubble: "fired once" and "not fired" are
// statements about what the watcher goroutines have done and will not do,
// and synctest.Wait returns only when every one of them has ended or
// waits for its timer — where a fixed number of yields gave them a span
// of wall time and asserted whatever had happened by then.
func TestGencomm_ReArmKeepsOneExpiryWatcher(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
		gc := newGencomm(t, core.GeneralCommissioningConfig{
			Version:                     versiontest.Profile(),
			LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
			FailSafeExpiryLengthSeconds: 900,
			Clock:                       clk,
		})
		var fired atomic.Int32
		gc.SetOnFailSafeExpiredForTest(func(context.Context, datatype.FabricIndex) { fired.Add(1) })

		arm := func(seconds uint16) {
			t.Helper()
			resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: seconds})
			if err != nil {
				t.Fatalf("ArmFailSafe: %v", err)
			}
			if r := resp.(gencommdef.ArmFailSafeResponse); r.ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("ArmFailSafe ErrorCode = %d, want OK", r.ErrorCode)
			}
		}
		const rearms = 100
		for range rearms {
			arm(60)
			clk.Advance(time.Second)
		}
		// Every watcher a re-arm replaced has ended; the last one waits.
		synctest.Wait()
		if n := clk.Pending(); n != 1 {
			t.Fatalf("%d expiry timers armed after %d re-arms, want 1", n, rearms)
		}
		if n := fired.Load(); n != 0 {
			t.Fatalf("the expiry fired %d time(s) while the window was re-armed", n)
		}

		// The last arm was one second ago: 58 s on the window stands, 60 s
		// on it has expired.
		clk.Advance(58 * time.Second)
		synctest.Wait()
		if n := fired.Load(); n != 0 || !gc.FailSafeArmed() {
			t.Fatalf("one second before the last deadline: fired %d, armed %v — want 0, true", n, gc.FailSafeArmed())
		}
		clk.Advance(2 * time.Second)
		synctest.Wait()
		if n := fired.Load(); n != 1 || gc.FailSafeArmed() {
			t.Fatalf("at the last deadline: fired %d, armed %v — want 1, false", n, gc.FailSafeArmed())
		}
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after the expiry, want 0", n)
		}
		// Nothing is left to fire a second time.
		clk.Advance(time.Hour)
		synctest.Wait()
		if n := fired.Load(); n != 1 {
			t.Fatalf("the expiry fired %d time(s), want once", n)
		}

		// A disarm stops the watcher of the window it ends.
		arm(60)
		arm(0)
		if n := clk.Pending(); n != 0 {
			t.Errorf("%d timers armed after a disarm, want 0", n)
		}
	})
}
