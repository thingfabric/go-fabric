// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package energy_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestDEMTimersKeepNoFinishedRequest: the power-adjustment and pause
// timers hold the arming request's context only while they run — an
// expiry and a cancel drop it, so the server keeps nothing of a finished
// request.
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

// completedProbe is a DemManager that keeps the ctx its expiry hooks get.
type completedProbe struct {
	energy.NopDemManager
	mu        sync.Mutex
	completed context.Context
}

func (p *completedProbe) PowerAdjustCompleted(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.completed = ctx
	return nil
}

type timerHostKey struct{}

// TestDEMExpiryRunsUnderTheArmingHostValues: the power-adjustment expiry
// runs under the arming call's host values, none of its request's — the
// subject is gone.
func TestDEMExpiryRunsUnderTheArmingHostValues(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		probe := &completedProbe{}
		srv, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{
			Version:  versiontest.Profile(),
			Features: dem.FeaturePowerAdjustment, EsaType: dem.ESATypeEvse, EsaState: dem.ESAStateOnline,
			AbsMinPower: 1200000, AbsMaxPower: 7600000, Manager: probe,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(closing(srv))
		if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
			t.Fatal(err)
		}
		request := contract.WithSubject(context.WithValue(context.Background(), timerHostKey{}, "host"),
			contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
		if _, err := srv.MatterInvoke(request, dem.CmdPowerAdjustRequest,
			dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(21 * time.Second)
		synctest.Wait()
		probe.mu.Lock()
		defer probe.mu.Unlock()
		if probe.completed == nil {
			t.Fatal("PowerAdjustCompleted not called")
		}
		if got := probe.completed.Value(timerHostKey{}); got != "host" {
			t.Errorf("host value %v, want the arming call's", got)
		}
		if s := contract.SubjectOf(probe.completed); s.AuthMode != datatype.AuthModeNone {
			t.Errorf("subject %+v, want none: the request ended", s)
		}
	})
}
