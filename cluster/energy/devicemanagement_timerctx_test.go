// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package energy_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
)

// TestDEMTimersKeepNoFinishedRequest: the power-adjustment and pause
// timers hold the arming request's context only while they run — an
// expiry and a cancel drop it, so the server keeps nothing of a finished
// request (concept v15 A15; review #811 LOW-1).
func TestDEMTimersKeepNoFinishedRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, _ := newDEM(t, demPFRSet, &demHost{})
		if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
			t.Fatal(err)
		}
		if err := srv.SetForecast(context.Background(), triggerForecast(demEpoch(time.Now()))); err != nil {
			t.Fatal(err)
		}
		held := func(what string, wantPA, wantPause bool) {
			t.Helper()
			pa, pause := energy.HeldTimerContexts(srv)
			if (pa != nil) != wantPA || (pause != nil) != wantPause {
				t.Errorf("%s: power-adjust ctx held %t, pause ctx held %t; want %t, %t", what, pa != nil, pause != nil, wantPA, wantPause)
			}
		}
		adjust := dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
		pause := dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}

		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, adjust); err != nil {
			t.Fatal(err)
		}
		held("adjusting", true, false)
		time.Sleep(21 * time.Second)
		synctest.Wait()
		held("after the adjustment's expiry", false, false)

		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, adjust); err != nil {
			t.Fatal(err)
		}
		if err := demInvoke(srv, dem.CmdCancelPowerAdjustRequest, dem.CancelPowerAdjustRequestRequest{}); err != nil {
			t.Fatal(err)
		}
		held("after the adjustment's cancel", false, false)

		if err := demInvoke(srv, dem.CmdPauseRequest, pause); err != nil {
			t.Fatal(err)
		}
		held("paused", false, true)
		time.Sleep(21 * time.Second)
		synctest.Wait()
		held("after the pause's expiry", false, false)

		if err := demInvoke(srv, dem.CmdPauseRequest, pause); err != nil {
			t.Fatal(err)
		}
		if err := demInvoke(srv, dem.CmdResumeRequest, dem.ResumeRequestRequest{}); err != nil {
			t.Fatal(err)
		}
		held("after the resume", false, false)
	})
}
