// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestDEMRefusals walks the remaining refusals of chip's DEM cluster and
// delegate (DeviceEnergyManagementCluster.cpp,
// DeviceEnergyManagementDelegateImpl.cpp), each with the status chip
// answers.
func TestDEMRefusals(t *testing.T) {
	t.Parallel()
	host := &demHost{}
	srv, ev := newDEM(t, demPFRSet, host)
	if srv.MatterDataVersion() == 0 {
		t.Error("data version not started")
	}
	changed := 0
	unsub := srv.OnAttributeChange(func(context.Context, contract.Change) { changed++ })
	defer unsub()
	demWantStatus(t, "write", func() error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), dem.AttrEsaState, uint64(1))
		return err
	}(), contract.StatusUnsupportedWrite)
	now := demEpoch(time.Now())

	// Null forecast.
	demWantStatus(t, "start time, no forecast", demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{}), contract.StatusFailure)
	demWantStatus(t, "cancel, no forecast", demInvoke(srv, dem.CmdCancelRequest, nil), contract.StatusFailure)
	demWantStatus(t, "modify, no forecast", demInvoke(srv, dem.CmdModifyForecastRequest, dem.ModifyForecastRequestRequest{}), contract.StatusFailure)
	demWantStatus(t, "constraints, no forecast", demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{}), contract.StatusFailure)

	// A forecast without EarliestStartTime / LatestEndTime: under STA both
	// are "STA" and the store refuses it, so chip's "no window" refusal
	// (DeviceEnergyManagementCluster.cpp:448-452) has no way in.
	f := triggerForecast(now)
	f.EarliestStartTime, f.LatestEndTime = nil, nil
	if err := srv.SetForecast(context.Background(), f); !errors.Is(err, specserver.ErrConformance) {
		t.Fatalf("a forecast without its STA fields: %v, want ErrConformance", err)
	}
	// A null EarliestStartTime means now
	// (DeviceEnergyManagementCluster.cpp:458-468).
	null, latest := spec.NullOf[uint32](), f.EndTime+600
	f.EarliestStartTime, f.LatestEndTime = &null, &latest
	if err := srv.SetForecast(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "start time, before now", demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{RequestedStartTime: now - 100}), contract.StatusConstraintError)
	host.fail = errors.New("refused")
	before := srv.Forecast()
	demWantStatus(t, "start time, host refusal", demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{RequestedStartTime: now + 10}), contract.StatusFailure)
	if after := srv.Forecast(); after.StartTime != before.StartTime || after.ForecastId != before.ForecastId+1 ||
		after.ForecastUpdateReason != dem.ForecastUpdateReasonInternalOptimization {
		t.Errorf("after a refused start-time adjustment: %+v", after)
	}
	demWantStatus(t, "constraints, host refusal", demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{}), contract.StatusFailure)
	demWantStatus(t, "pause, host refusal", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20}), contract.StatusFailure)
	if srv.EsaState() != dem.ESAStateOnline {
		t.Errorf("ESAState %d after a refused pause", srv.EsaState())
	}
	host.fail = nil

	// Grid opt-out: Grid refused, Local taken; the forecast adjusted for
	// Grid returns to InternalOptimization.
	if err := demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{Cause: dem.AdjustmentCauseGridOptimization}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateGridOptOut); err != nil {
		t.Fatal(err)
	}
	if srv.Forecast().ForecastUpdateReason != dem.ForecastUpdateReasonInternalOptimization {
		t.Error("the grid opt-out left the forecast's Grid reason")
	}
	demWantStatus(t, "grid opted out", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseGridOptimization}), contract.StatusConstraintError)
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateNoOptOut); err != nil {
		t.Fatal(err)
	}

	// A running Local pause ends with UserOptOut on a Local opt-out.
	if err := demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}); err != nil {
		t.Fatal(err)
	}
	ev.take()
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateLocalOptOut); err != nil {
		t.Fatal(err)
	}
	evs := ev.take()
	if len(evs) != 1 || evs[0].data.(dem.ResumedEvent).Cause != dem.CauseUserOptOut {
		t.Errorf("events %+v, want Resumed(UserOptOut)", evs)
	}
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateNoOptOut); err != nil {
		t.Fatal(err)
	}

	// Pause preconditions.
	g := srv.Forecast()
	g.ActiveSlotNumber = spec.NullOf[uint16]()
	_ = srv.SetForecast(context.Background(), g)
	demWantStatus(t, "pause, no active slot", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20}), contract.StatusFailure)
	g.ActiveSlotNumber = spec.ValueOf(uint16(7))
	_ = srv.SetForecast(context.Background(), g)
	demWantStatus(t, "pause, active slot beyond", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20}), contract.StatusFailure)
	g.ActiveSlotNumber = spec.ValueOf(uint16(0))
	// A slot without SlotIsPausable, chip's "pause fields" refusal
	// (DeviceEnergyManagementCluster.cpp:574-590), cannot be stored under
	// PAU, whose field it is.
	g.Slots[0].SlotIsPausable = nil
	if err := srv.SetForecast(context.Background(), g); !errors.Is(err, specserver.ErrConformance) {
		t.Fatalf("a slot without SlotIsPausable under PAU: %v, want ErrConformance", err)
	}
	if err := srv.SetEsaState(context.Background(), dem.ESAStateFault); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "pause, faulted", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 20}), contract.StatusConstraintError)
	demWantStatus(t, "resume, not paused", demInvoke(srv, dem.CmdResumeRequest, nil), contract.StatusInvalidInState)
	if err := srv.SetEsaState(context.Background(), dem.ESAStatePaused); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "resume, no pause running", demInvoke(srv, dem.CmdResumeRequest, nil), contract.StatusFailure)
	if err := srv.SetEsaState(context.Background(), dem.ESAStateOnline); err != nil {
		t.Fatal(err)
	}

	// Cancel refused by the host.
	if err := demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{Cause: dem.AdjustmentCauseLocalOptimization}); err != nil {
		t.Fatal(err)
	}
	cancelHost := &failingCancel{}
	srv3, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{Version: versiontest.Profile(), Features: demPFRSet, EsaState: dem.ESAStateOnline, Manager: cancelHost})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv3.Close(context.Background()) }()
	_ = srv3.SetForecast(context.Background(), triggerForecast(now))
	_ = srv3.SetPowerAdjustmentCapability(context.Background(), triggerCapability())
	if err := demInvoke(srv3, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{Cause: dem.AdjustmentCauseLocalOptimization}); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "cancel, host refusal", demInvoke(srv3, dem.CmdCancelRequest, nil), contract.StatusFailure)
	if err := demInvoke(srv3, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20}); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "cancel adjustment, host refusal", demInvoke(srv3, dem.CmdCancelPowerAdjustRequest, nil), contract.StatusFailure)
	if changed == 0 {
		t.Error("no change reported")
	}
}

// failingCancel refuses the cancel hooks.
type failingCancel struct{ energy.NopDemManager }

func (failingCancel) CancelRequest(context.Context) error { return errors.New("refused") }
func (failingCancel) CancelPowerAdjust(context.Context, dem.CauseEnum) error {
	return errors.New("refused")
}

// TestEvseTransitions covers the state machine's remaining transitions
// (EnergyEvseDelegateImpl.cpp:794-1396) and the enabled-until expiry of
// both directions (:296-377).
func TestEvseTransitions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, ev, _ := newEvse(t, evse.FeatureChargingPreferences|evse.FeatureV2X)
		if srv.MatterDataVersion() == 0 {
			t.Error("data version not started")
		}
		unsub := srv.OnAttributeChange(func(context.Context, contract.Change) {})
		defer unsub()
		if srv.IsPluggedIn() || srv.BatteryCapacity() != nil || srv.StateOfCharge() != nil {
			t.Error("initial readings")
		}
		basicFunctionality(t, srv)
		// Plug-in and demand at once: EVConnected, then PluggedInDemand.
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
			t.Fatal(err)
		}
		wantEvse(t, "demand", srv, evse.StatePluggedInDemand, evse.SupplyStateDisabled)
		// Discharging enabled while demanding: Discharging supply, the limit
		// computed, State unchanged (EnergyEvseDelegateImpl.cpp:1310-1364).
		now := evseNow()
		dUntil := now + 10
		if err := demInvoke(srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: spec.ValueOf(dUntil), MaximumDischargeCurrent: 16000}); err != nil {
			t.Fatal(err)
		}
		wantEvse(t, "discharging", srv, evse.StatePluggedInDemand, evse.SupplyStateDischargingEnabled)
		// Demand again with DischargingEnabled: PluggedInDischarging.
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInNoDemand); err != nil {
			t.Fatal(err)
		}
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
			t.Fatal(err)
		}
		wantEvse(t, "discharging demand", srv, evse.StatePluggedInDischarging, evse.SupplyStateDischargingEnabled)
		cUntil := now + 5
		enableCharging(t, srv, &cUntil, 6000, 16000)
		wantEvse(t, "both", srv, evse.StatePluggedInDischarging, evse.SupplyStateEnabled)
		// Charging expires first: back to DischargingEnabled; then
		// discharging expires: Disabled.
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if srv.SupplyState() != evse.SupplyStateDischargingEnabled {
			t.Errorf("after the charging expiry: SupplyState %d", srv.SupplyState())
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		wantEvse(t, "expired", srv, evse.StatePluggedInDemand, evse.SupplyStateDisabled)
		evs := ev.take()
		if last := evs[len(evs)-1]; last.id != evse.EventEnergyTransferStopped || last.data.(evse.EnergyTransferStoppedEvent).EnergyDischarged == nil {
			t.Errorf("last event %+v, want EnergyTransferStopped with EnergyDischarged", last)
		}
		// Discharging expiring first: back to ChargingEnabled
		// (HandleEnabledStateExpiration, EnergyEvseDelegateImpl.cpp:296-377).
		now = evseNow()
		cUntil, dUntil = now+10, now+5
		enableCharging(t, srv, &cUntil, 6000, 16000)
		if err := demInvoke(srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: spec.ValueOf(dUntil), MaximumDischargeCurrent: 16000}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(6 * time.Second)
		synctest.Wait()
		if srv.SupplyState() != evse.SupplyStateChargingEnabled {
			t.Errorf("after the discharging expiry: SupplyState %d", srv.SupplyState())
		}
		if err := demInvoke(srv, evse.CmdDisable, nil); err != nil {
			t.Fatal(err)
		}
		// Enabled with demand: charging
		// (EnergyEvseDelegateImpl.cpp:1176-1190).
		enableCharging(t, srv, nil, 6000, 16000)
		if err := demInvoke(srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: spec.NullOf[uint32](), MaximumDischargeCurrent: 16000}); err != nil {
			t.Fatal(err)
		}
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInNoDemand); err != nil {
			t.Fatal(err)
		}
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
			t.Fatal(err)
		}
		wantEvse(t, "enabled demand", srv, evse.StatePluggedInCharging, evse.SupplyStateEnabled)
		// Unplugging while charging stops the transfer with Other.
		ev.take()
		if err := srv.SetHardwareState(context.Background(), evse.StateNotPluggedIn); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 2 || evs[0].data.(evse.EnergyTransferStoppedEvent).Reason != evse.EnergyTransferStoppedReasonOther || evs[1].id != evse.EventEvNotDetected {
			t.Errorf("unplug events %+v", evs)
		}
		// Repeated inputs change nothing.
		for _, st := range []evse.StateEnum{evse.StateNotPluggedIn, evse.StatePluggedInNoDemand, evse.StatePluggedInNoDemand, evse.StatePluggedInDemand, evse.StatePluggedInDemand} {
			if err := srv.SetHardwareState(context.Background(), st); err != nil {
				t.Fatal(err)
			}
		}
		// A charging window already passed disables at once
		// (ScheduleCheckOnEnabledTimeout,
		// EnergyEvseDelegateImpl.cpp:389-467).
		past := evseNow() - 1
		if err := demInvoke(srv, evse.CmdDisable, nil); err != nil {
			t.Fatal(err)
		}
		enableCharging(t, srv, &past, 6000, 16000)
		if srv.SupplyState() != evse.SupplyStateDisabled {
			t.Errorf("SupplyState %d after a past ChargingEnabledUntil", srv.SupplyState())
		}
		demWantStatus(t, "malformed discharging", demInvoke(srv, evse.CmdEnableDischarging, 1), contract.StatusInvalidCommand)
		demWantStatus(t, "malformed targets", demInvoke(srv, evse.CmdSetTargets, 1), contract.StatusInvalidCommand)
		// A write to another writable attribute, and an unchanged user limit.
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrRandomizationDelayWindow, uint64(60)); err != nil {
			t.Error(err)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrUserMaximumChargeCurrent, int64(32000)); err != nil {
			t.Error(err)
		}
		if err := srv.SetUserMaximumChargeCurrent(context.Background(), 32000); err != nil {
			t.Error(err)
		}
	})
}

// TestEvseSoCTargets: with SoCReporting a target needs a TargetSoC of at
// most 100 (EnergyEvseCluster.cpp:609-616).
func TestEvseSoCTargets(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEvse(t, evse.FeatureChargingPreferences|evse.FeatureSoCReporting)
	added, over := int64(1000), uint8(101)
	set := func(tg evse.ChargingTargetStruct) error {
		return demInvoke(srv, evse.CmdSetTargets, evse.SetTargetsRequest{ChargingTargetSchedules: []evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{tg}}}})
	}
	demWantStatus(t, "no SoC", set(target(60, nil, &added)), contract.StatusInvalidCommand)
	demWantStatus(t, "SoC above 100", set(target(60, &over, nil)), contract.StatusConstraintError)
	fifty := uint8(50)
	if err := set(target(60, &fifty, nil)); err != nil {
		t.Fatal(err)
	}
	if got := srv.Targets(); len(got) != 1 || !reflect.DeepEqual(got[0].ChargingTargets, []evse.ChargingTargetStruct{target(60, &fifty, nil)}) {
		t.Errorf("targets %+v", got)
	}
}
