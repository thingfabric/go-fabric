// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// rangeHost is a demHost that keeps a power range.
type rangeHost struct{ demHost }

func (h *rangeHost) PowerRangeAdjust(context.Context, *int64, *int64, uint32, dem.AdjustmentCauseEnum) error {
	return h.count("PowerRangeAdjust")
}

func (h *rangeHost) PowerRangeAdjustCompleted(context.Context) error {
	return h.count("PowerRangeAdjustCompleted")
}

func (h *rangeHost) CancelPowerRangeAdjust(context.Context, dem.CauseEnum) error {
	return h.count("CancelPowerRangeAdjust")
}

// refuse makes the hooks answer err, nil to accept; a timer's hook may run
// beside it.
func (h *rangeHost) refuse(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fail = err
}

func rangeConfig(manager dem.DemManager) energy.DeviceEnergyConfig {
	return energy.DeviceEnergyConfig{
		Version: versiontest.Of("1.7"), Features: dem.FeaturePowerRangeAdjustment, EsaType: dem.ESATypeEvse, EsaState: dem.ESAStateOnline,
		AbsMinPower: 1000, AbsMaxPower: 5000, Manager: manager,
	}
}

func newRangeDEM(t *testing.T, host *rangeHost) (*energy.DeviceEnergyManagementServer, *energyEvents) {
	t.Helper()
	srv, err := energy.NewDeviceEnergyManagement(rangeConfig(host))
	if err != nil {
		t.Fatal(err)
	}
	ev := &energyEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(3)
	t.Cleanup(srv.Close)
	return srv, ev
}

func rangeRequest(lo, hi *int64) dem.PowerRangeAdjustRequestRequest {
	return dem.PowerRangeAdjustRequestRequest{MinPower: lo, MaxPower: hi, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
}

// TestDEMPowerRangeSelection: the feature is one of Matter 1.7, excludes the
// power adjustment, brings OptOutState and needs a manager with its hooks.
func TestDEMPowerRangeSelection(t *testing.T) {
	t.Parallel()
	srv, _ := newRangeDEM(t, &rangeHost{})
	if v, ok := srv.MatterRead(t.Context(), dem.AttrOptOutState); !ok || v != uint8(dem.OptOutStateNoOptOut) {
		t.Errorf("OptOutState = %v, %v", v, ok)
	}
	if v, ok := srv.MatterRead(t.Context(), dem.AttrPowerRangeAdjustment); !ok || v != nil {
		t.Errorf("PowerRangeAdjustment = %v, %v, want null", v, ok)
	}
	for name, set := range map[string]func(*energy.DeviceEnergyConfig){
		"with PA":        func(c *energy.DeviceEnergyConfig) { c.Features |= dem.FeaturePowerAdjustment },
		"at Matter 1.6":  func(c *energy.DeviceEnergyConfig) { c.Version = versiontest.Profile() },
		"without a port": func(c *energy.DeviceEnergyConfig) { c.Manager = &demHost{} },
	} {
		cfg := rangeConfig(&rangeHost{})
		set(&cfg)
		_, err := energy.NewDeviceEnergyManagement(cfg)
		if err == nil || errors.Is(err, energy.ErrNoPowerRangeManager) != (name == "without a port") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestDEMPowerRangeChecks follows HandlePowerRangeAdjustRequest and
// HandleCancelPowerRangeAdjustRequest (DeviceEnergyManagementCluster.cpp:838-934).
func TestDEMPowerRangeChecks(t *testing.T) {
	t.Parallel()
	host := &rangeHost{}
	srv, ev := newRangeDEM(t, host)
	low, mid, high := new(int64(999)), new(int64(2000)), new(int64(5001))
	long, never := rangeRequest(mid, nil), rangeRequest(mid, nil)
	long.Duration, never.Duration = 86401, 0
	for name, req := range map[string]dem.PowerRangeAdjustRequestRequest{
		"no bound": rangeRequest(nil, nil), "no duration": never, "more than a day": long,
		"min below": rangeRequest(low, nil), "min above": rangeRequest(high, nil),
		"max below": rangeRequest(nil, low), "max above": rangeRequest(nil, high),
		"min above max": rangeRequest(new(int64(3000)), mid),
	} {
		demWantStatus(t, name, demInvoke(srv, dem.CmdPowerRangeAdjustRequest, req), contract.StatusConstraintError)
	}
	demWantStatus(t, "cancel idle", demInvoke(srv, dem.CmdCancelPowerRangeAdjustRequest, dem.CancelPowerRangeAdjustRequestRequest{}), contract.StatusInvalidInState)
	if err := srv.SetOptOutState(t.Context(), dem.OptOutStateLocalOptOut); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "opted out", demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(mid, nil)), contract.StatusConstraintError)
	if err := srv.SetOptOutState(t.Context(), dem.OptOutStateNoOptOut); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetEsaState(t.Context(), dem.ESAStateFault); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "fault", demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(mid, nil)), contract.StatusInvalidInState)
	if len(host.calls) != 0 || len(ev.take()) != 0 || srv.PowerRangeAdjustment() != nil {
		t.Errorf("a refused request reached the host: %v", host.calls)
	}
}

// TestDEMPowerRangeLifecycle: a request sets the attribute and ESAState and
// tells the start, its duration or a cancel ends it, and a refusal of the host
// leaves what runs.
func TestDEMPowerRangeLifecycle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &rangeHost{demHost{energyUs: 300}}
		srv, ev := newRangeDEM(t, host)
		lo, hi := new(int64(2000)), new(int64(3000))
		request := func(req dem.PowerRangeAdjustRequestRequest) dem.PowerRangeAdjustStruct {
			t.Helper()
			want := dem.PowerRangeAdjustStruct{
				MinPower: spec.NullableOf(req.MinPower), MaxPower: spec.NullableOf(req.MaxPower),
				Cause: dem.PowerAdjustReasonLocalOptimizationAdjustment, EndTime: demEpoch(time.Now()) + req.Duration,
			}
			if err := demInvoke(srv, dem.CmdPowerRangeAdjustRequest, req); err != nil {
				t.Fatal(err)
			}
			if got := srv.PowerRangeAdjustment(); got == nil || *got != want || srv.EsaState() != dem.ESAStatePowerAdjustActive {
				t.Errorf("PowerRangeAdjustment %+v, ESAState %d, want %+v, PowerAdjustActive", got, srv.EsaState(), want)
			}
			if evs := ev.take(); len(evs) != 1 || evs[0].data != (dem.PowerRangeAdjustStartEvent{Adjustment: want, Duration: req.Duration}) {
				t.Errorf("events %+v, want PowerRangeAdjustStart of %+v", evs, want)
			}
			return want
		}
		ended := func(cause dem.CauseEnum, after uint32) {
			t.Helper()
			evs := ev.take()
			if len(evs) != 1 || evs[0].data != (dem.PowerRangeAdjustEndEvent{Cause: cause, Duration: after, EnergyUse: 300}) {
				t.Errorf("events %+v, want PowerRangeAdjustEnd with cause %d after %d s", evs, cause, after)
			}
			if srv.PowerRangeAdjustment() != nil || srv.EsaState() != dem.ESAStateOnline {
				t.Errorf("after the end: %+v, ESAState %d", srv.PowerRangeAdjustment(), srv.EsaState())
			}
		}

		// The second request replaces the first, its timer with it.
		request(rangeRequest(lo, nil))
		time.Sleep(15 * time.Second)
		second := request(rangeRequest(nil, hi))
		time.Sleep(10 * time.Second)
		synctest.Wait()
		// What the host refuses changes nothing.
		host.refuse(contract.StatusError{Status: contract.StatusBusy})
		if err := demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(lo, hi)); specserver.StatusOf(err) != contract.StatusBusy {
			t.Errorf("refused: %v, want BUSY", err)
		}
		if err := demInvoke(srv, dem.CmdCancelPowerRangeAdjustRequest, dem.CancelPowerRangeAdjustRequestRequest{}); specserver.StatusOf(err) != contract.StatusBusy {
			t.Errorf("a refused cancel: %v, want BUSY", err)
		}
		if got := srv.PowerRangeAdjustment(); got == nil || *got != second || len(ev.take()) != 0 {
			t.Errorf("after the refusals: %+v, want %+v", got, second)
		}
		host.refuse(nil)
		time.Sleep(11 * time.Second)
		synctest.Wait()
		ended(dem.CauseNormalCompletion, 20)
		host.mu.Lock()
		if host.calls["PowerRangeAdjustCompleted"] != 1 {
			t.Errorf("the host was called %v", host.calls)
		}
		host.mu.Unlock()

		request(rangeRequest(lo, hi))
		time.Sleep(5 * time.Second)
		if err := demInvoke(srv, dem.CmdCancelPowerRangeAdjustRequest, dem.CancelPowerRangeAdjustRequestRequest{}); err != nil {
			t.Fatal(err)
		}
		ended(dem.CauseCancelled, 5)

		// The user's opt-out ends it whatever the host says; one of the other
		// cause does not.
		request(rangeRequest(lo, hi))
		if err := srv.SetOptOutState(t.Context(), dem.OptOutStateGridOptOut); err != nil || srv.PowerRangeAdjustment() == nil {
			t.Errorf("GridOptOut: %v, %+v", err, srv.PowerRangeAdjustment())
		}
		refusal := errors.New("refused")
		host.refuse(refusal)
		if err := srv.SetOptOutState(t.Context(), dem.OptOutStateOptOut); !errors.Is(err, refusal) {
			t.Errorf("OptOut: %v, want the host's error", err)
		}
		ended(dem.CauseUserOptOut, 0)
	})
}

// TestDEMPowerRangeOverAReassembly: MatterClose holds the timer, SetEndpoint
// runs it on.
func TestDEMPowerRangeOverAReassembly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, ev := newRangeDEM(t, &rangeHost{})
		if err := demInvoke(srv, dem.CmdPowerRangeAdjustRequest, rangeRequest(new(int64(2000)), nil)); err != nil {
			t.Fatal(err)
		}
		if err := srv.MatterClose(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if srv.PowerRangeAdjustment() == nil {
			t.Error("the adjustment ended on a closed server")
		}
		srv.SetEndpoint(4)
		time.Sleep(time.Second)
		synctest.Wait()
		if ids := ev.ids(); srv.PowerRangeAdjustment() != nil || !slices.Contains(ids, dem.EventPowerRangeAdjustEnd) {
			t.Errorf("after the reassembly: %+v, events %v", srv.PowerRangeAdjustment(), ids)
		}
	})
}
