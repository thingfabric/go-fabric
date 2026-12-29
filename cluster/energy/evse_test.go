// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/datatype"
)

// evseHost is an EvseHost with a settable meter that records the changes
// and reads the server back from EvseChanged, as chip's app does.
type evseHost struct {
	mu      sync.Mutex
	meter   int64
	changes []energy.EvseChange
	srv     *energy.EvseServer
	seen    []int64
}

func (h *evseHost) EvseEnergyMeter(_ context.Context, discharging bool) int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if discharging {
		return 0
	}
	return h.meter
}

func (h *evseHost) EvseChanged(_ context.Context, c energy.EvseChange) {
	// Calls back into the server: safe, the lock is released.
	limit := h.srv.MaximumChargeCurrent()
	h.mu.Lock()
	h.changes = append(h.changes, c)
	h.seen = append(h.seen, limit)
	h.mu.Unlock()
}

func newEvse(t *testing.T, features evse.Feature) (*energy.EvseServer, *energyEvents, *evseHost) {
	t.Helper()
	host := &evseHost{}
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{
		Version:  versiontest.Profile(),
		Features: features, UserMaximumChargeCurrent: true, RandomizationDelayWindow: true,
		ApproximateEvEfficiency: true, StartDiagnostics: true, Host: host,
	})
	if err != nil {
		t.Fatal(err)
	}
	host.srv = srv
	ev := &energyEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(2)
	t.Cleanup(srv.Close)
	return srv, ev, host
}

// basicFunctionality is the EVSE Basic Functionality trigger
// (examples/evse-app/evse-common/src/EnergyEvseEventTriggers.cpp:53-70).
func basicFunctionality(t *testing.T, srv *energy.EvseServer) {
	t.Helper()
	for _, err := range []error{
		srv.SetMaxHardwareChargeCurrent(context.Background(), 32000), srv.SetMaxHardwareDischargeCurrent(context.Background(), 32000),
		srv.SetCircuitCapacity(context.Background(), 32000), srv.SetUserMaximumChargeCurrent(context.Background(), 32000),
		srv.SetHardwareState(context.Background(), evse.StateNotPluggedIn),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// pluggedIn is the EV Plugged-in trigger (EnergyEvseEventTriggers.cpp:84-93):
// a 63 A cable.
func pluggedIn(t *testing.T, srv *energy.EvseServer) {
	t.Helper()
	if err := srv.SetCableAssemblyLimit(context.Background(), 63000); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInNoDemand); err != nil {
		t.Fatal(err)
	}
}

func evseNow() uint32 { return demEpoch(time.Now()) }

func enableCharging(t *testing.T, srv *energy.EvseServer, until *uint32, lo, hi int64) {
	t.Helper()
	req := evse.EnableChargingRequest{ChargingEnabledUntil: spec.NullOf[uint32](), MinimumChargeCurrent: lo, MaximumChargeCurrent: hi}
	if until != nil {
		req.ChargingEnabledUntil = spec.ValueOf(*until)
	}
	if err := demInvoke(srv, evse.CmdEnableCharging, req); err != nil {
		t.Fatal(err)
	}
}

func wantEvse(t *testing.T, step string, srv *energy.EvseServer, st evse.StateEnum, sup evse.SupplyStateEnum) {
	t.Helper()
	if srv.State() != st || srv.SupplyState() != sup {
		t.Errorf("step %s: State %d SupplyState %d, want %d %d", step, srv.State(), srv.SupplyState(), st, sup)
	}
}

// TestEvseChargingSession replays steps 3-10 and 13-15 of
// connectedhomeip's TC_EEVSE_2_2.py against the server's state machine.
func TestEvseChargingSession(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, ev, host := newEvse(t, evse.FeatureChargingPreferences)
		basicFunctionality(t, srv)
		wantEvse(t, "3", srv, evse.StateNotPluggedIn, evse.SupplyStateDisabled)
		pluggedIn(t, srv)
		evs := ev.take()
		if len(evs) != 1 || evs[0].id != evse.EventEvConnected || evs[0].data.(evse.EvConnectedEvent).SessionId != 0 {
			t.Fatalf("step 4: events %+v, want EVConnected(0)", evs)
		}
		wantEvse(t, "4", srv, evse.StatePluggedInNoDemand, evse.SupplyStateDisabled)

		until := evseNow() + 5
		enableCharging(t, srv, &until, 6000, 60000)
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 1 || evs[0].data.(evse.EnergyTransferStartedEvent).MaximumCurrent != 32000 {
			t.Fatalf("step 6: events %+v, want EnergyTransferStarted(32000)", evs)
		}
		wantEvse(t, "6", srv, evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled)
		if srv.MaximumChargeCurrent() != 32000 {
			t.Errorf("step 6: MaximumChargeCurrent %d", srv.MaximumChargeCurrent())
		}

		time.Sleep(7 * time.Second) // ChargingEnabledUntil passes
		synctest.Wait()
		evs = ev.take()
		if len(evs) != 1 || evs[0].data.(evse.EnergyTransferStoppedEvent).Reason != evse.EnergyTransferStoppedReasonEvseStopped {
			t.Fatalf("step 7: events %+v, want EnergyTransferStopped(EVSEStopped)", evs)
		}
		wantEvse(t, "7", srv, evse.StatePluggedInDemand, evse.SupplyStateDisabled)

		enableCharging(t, srv, nil, 6000, 12000)
		if evs = ev.take(); len(evs) != 1 || evs[0].data.(evse.EnergyTransferStartedEvent).MaximumCurrent != 12000 {
			t.Fatalf("step 8: events %+v", evs)
		}
		if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrUserMaximumChargeCurrent, int64(6000)); err != nil {
			t.Fatal(err)
		}
		if srv.MaximumChargeCurrent() != 6000 {
			t.Errorf("step 9a: MaximumChargeCurrent %d, want 6000", srv.MaximumChargeCurrent())
		}
		host.mu.Lock()
		host.meter = 5000
		host.mu.Unlock()
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInNoDemand); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 1 || evs[0].data.(evse.EnergyTransferStoppedEvent).Reason != evse.EnergyTransferStoppedReasonEvStopped ||
			evs[0].data.(evse.EnergyTransferStoppedEvent).EnergyTransferred != 5000 {
			t.Fatalf("step 10: events %+v, want EnergyTransferStopped(EVStopped, 5000)", evs)
		}
		wantEvse(t, "10", srv, evse.StatePluggedInNoDemand, evse.SupplyStateChargingEnabled)

		if err := srv.SetHardwareState(context.Background(), evse.StateNotPluggedIn); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 1 || evs[0].id != evse.EventEvNotDetected {
			t.Fatalf("step 13: events %+v, want EVNotDetected", evs)
		}
		if nd := evs[0].data.(evse.EvNotDetectedEvent); nd.State != evse.StatePluggedInNoDemand || nd.SessionDuration < 7 {
			t.Errorf("step 13: EVNotDetected %+v", nd)
		}
		wantEvse(t, "13", srv, evse.StateNotPluggedIn, evse.SupplyStateChargingEnabled)

		pluggedIn(t, srv)
		if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
			t.Fatal(err)
		}
		if id := srv.SessionID(); id == nil || *id != 1 {
			t.Errorf("step 14: SessionID %v, want 1", id)
		}
		if got := ev.ids(); !slices.Equal(got, []datatype.EventID{evse.EventEvConnected, evse.EventEnergyTransferStarted}) {
			t.Errorf("step 14: events %v", got)
		}
		if err := demInvoke(srv, evse.CmdDisable, evse.DisableRequest{}); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 1 || evs[0].data.(evse.EnergyTransferStoppedEvent).Reason != evse.EnergyTransferStoppedReasonEvseStopped {
			t.Fatalf("step 15: events %+v", evs)
		}
		wantEvse(t, "15", srv, evse.StatePluggedInDemand, evse.SupplyStateDisabled)
		host.mu.Lock()
		defer host.mu.Unlock()
		if !slices.Contains(host.changes, energy.EvseStateChanged) || !slices.Contains(host.changes, energy.EvseChargeCurrentChanged) {
			t.Errorf("host changes %v", host.changes)
		}
	})
}

// TestEvseFaultAndDiagnostics follows HwSetFault, HandleFaultRaised /
// Cleared, StartDiagnostics and HwDiagnosticsComplete
// (EnergyEvseDelegateImpl.cpp:506-523, :881-920, :1009-1024, :1405-1503).
func TestEvseFaultAndDiagnostics(t *testing.T) {
	t.Parallel()
	srv, ev, _ := newEvse(t, evse.FeatureChargingPreferences)
	basicFunctionality(t, srv)
	pluggedIn(t, srv)
	ev.take()
	if err := srv.SetFault(context.Background(), evse.FaultStateGroundFault); err != nil {
		t.Fatal(err)
	}
	evs := ev.take()
	if len(evs) != 1 {
		t.Fatalf("events %+v", evs)
	}
	if f := evs[0].data.(evse.FaultEvent); f.State != evse.StatePluggedInNoDemand || f.FaultStatePreviousState != evse.FaultStateNoError ||
		f.FaultStateCurrentState != evse.FaultStateGroundFault || f.SessionId.Null {
		t.Errorf("Fault %+v", f)
	}
	wantEvse(t, "fault", srv, evse.StateFault, evse.SupplyStateDisabledError)
	demWantStatus(t, "same fault", srv.SetFault(context.Background(), evse.FaultStateGroundFault), contract.StatusFailure)
	demWantStatus(t, "charging while faulted", demInvoke(srv, evse.CmdEnableCharging, evse.EnableChargingRequest{ChargingEnabledUntil: spec.NullOf[uint32](), MaximumChargeCurrent: 6000}), contract.StatusFailure)
	if err := srv.SetFault(context.Background(), evse.FaultStateOverTemperature); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetFault(context.Background(), evse.FaultStateNoError); err != nil {
		t.Fatal(err)
	}
	wantEvse(t, "cleared", srv, evse.StatePluggedInNoDemand, evse.SupplyStateDisabled)

	if err := demInvoke(srv, evse.CmdStartDiagnostics, evse.StartDiagnosticsRequest{}); err != nil {
		t.Fatal(err)
	}
	wantEvse(t, "diagnostics", srv, evse.StatePluggedInNoDemand, evse.SupplyStateDisabledDiagnostics)
	demWantStatus(t, "diagnostics twice", demInvoke(srv, evse.CmdStartDiagnostics, nil), contract.StatusFailure)
	demWantStatus(t, "disable in diagnostics", demInvoke(srv, evse.CmdDisable, nil), contract.StatusFailure)
	if err := srv.DiagnosticsComplete(context.Background()); err != nil {
		t.Fatal(err)
	}
	demWantStatus(t, "complete twice", srv.DiagnosticsComplete(context.Background()), contract.StatusFailure)
	wantEvse(t, "done", srv, evse.StatePluggedInNoDemand, evse.SupplyStateDisabled)
}

// TestEvseCommandChecks: the field checks of HandleEnableCharging
// /EnableDischarging (EnergyEvseCluster.cpp:473-512), the
// UserMaximumChargeCurrent write (:136-144, :357-362) and the Hw* inputs'
// limits.
func TestEvseCommandChecks(t *testing.T) {
	t.Parallel()
	srv, ev, _ := newEvse(t, evse.FeatureChargingPreferences|evse.FeatureV2X|evse.FeatureRfid|evse.FeaturePlugAndCharge|evse.FeatureSoCReporting)
	null := spec.NullOf[uint32]()
	for name, req := range map[string]evse.EnableChargingRequest{
		"min above max": {ChargingEnabledUntil: null, MinimumChargeCurrent: 7000, MaximumChargeCurrent: 6000},
		"negative min":  {ChargingEnabledUntil: null, MinimumChargeCurrent: -1, MaximumChargeCurrent: 6000},
		"negative max":  {ChargingEnabledUntil: null, MaximumChargeCurrent: -1},
	} {
		demWantStatus(t, name, demInvoke(srv, evse.CmdEnableCharging, req), contract.StatusConstraintError)
	}
	demWantStatus(t, "negative discharge", demInvoke(srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: null, MaximumDischargeCurrent: -1}), contract.StatusConstraintError)
	demWantStatus(t, "negative user max", func() error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrUserMaximumChargeCurrent, int64(-1))
		return err
	}(), contract.StatusConstraintError)
	demWantStatus(t, "malformed", demInvoke(srv, evse.CmdEnableCharging, 3), contract.StatusInvalidCommand)
	for name, err := range map[string]error{
		"hw charge": srv.SetMaxHardwareChargeCurrent(context.Background(), -1), "hw discharge": srv.SetMaxHardwareDischargeCurrent(context.Background(), -1),
		"circuit": srv.SetCircuitCapacity(context.Background(), -1), "cable": srv.SetCableAssemblyLimit(context.Background(), -1),
		"voltage": srv.SetNominalMainsVoltage(context.Background(), 99999), "user": srv.SetUserMaximumChargeCurrent(context.Background(), -1),
	} {
		demWantStatus(t, name, err, contract.StatusConstraintError)
	}
	demWantStatus(t, "hw state", srv.SetHardwareState(context.Background(), evse.StatePluggedInCharging), contract.StatusFailure)

	// V2X: discharging, then charging, is Enabled.
	basicFunctionality(t, srv)
	if err := demInvoke(srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: null, MaximumDischargeCurrent: 16000}); err != nil {
		t.Fatal(err)
	}
	if srv.SupplyState() != evse.SupplyStateDischargingEnabled {
		t.Errorf("SupplyState %d after EnableDischarging", srv.SupplyState())
	}
	enableCharging(t, srv, nil, 6000, 16000)
	if srv.SupplyState() != evse.SupplyStateEnabled {
		t.Errorf("SupplyState %d after both", srv.SupplyState())
	}
	pluggedIn(t, srv)
	if err := srv.SetHardwareState(context.Background(), evse.StatePluggedInDemand); err != nil {
		t.Fatal(err)
	}
	if srv.MaximumDischargeCurrent() != 16000 || srv.State() != evse.StatePluggedInCharging {
		t.Errorf("discharge limit %d state %d", srv.MaximumDischargeCurrent(), srv.State())
	}

	// RFID, vehicle id, SoC.
	ev.take()
	if err := srv.ReportRFID(context.Background(), []byte{0, 0x11}); err != nil {
		t.Fatal(err)
	}
	if evs := ev.take(); len(evs) != 1 || evs[0].id != evse.EventRfid {
		t.Errorf("RFID events %+v", evs)
	}
	if err := srv.SetVehicleID(context.Background(), "Test-Vehicle-ID-012345789-ABCDEF"); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrVehicleId); v != "Test-Vehicle-ID-012345789-ABCDEF" {
		t.Errorf("VehicleID %v", v)
	}
	demWantStatus(t, "long vehicle id", srv.SetVehicleID(context.Background(), "Test-Vehicle-ID-012345789-ABCDEFG"), contract.StatusFailure)
	if err := srv.SetVehicleID(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	soc, capacity := uint8(20), int64(70000000)
	if err := srv.SetStateOfCharge(context.Background(), &soc); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetBatteryCapacity(context.Background(), &capacity); err != nil {
		t.Fatal(err)
	}
	if *srv.StateOfCharge() != 20 || *srv.BatteryCapacity() != 70000000 {
		t.Error("SoC readback")
	}
}

func target(minutes uint16, soc *uint8, added *int64) evse.ChargingTargetStruct {
	return evse.ChargingTargetStruct{TargetTimeMinutesPastMidnight: minutes, TargetSoC: soc, AddedEnergy: added}
}

// TestEvseTargets follows ValidateTargets (EnergyEvseCluster.cpp:578-641)
// and the store's merge (EnergyEvseTargetsStore.cpp:245-389), with the
// refusals of TC_EEVSE_2_3.py's steps 18 (the same day twice,
// CONSTRAINT_ERROR) and 19 (eleven targets, RESOURCE_EXHAUSTED).
func TestEvseTargets(t *testing.T) {
	t.Parallel()
	srv, _, host := newEvse(t, evse.FeatureChargingPreferences)
	hundred, fifty, energyMWh, neg := uint8(100), uint8(50), int64(25000000), int64(-1)
	set := func(s ...evse.ChargingTargetScheduleStruct) error {
		return demInvoke(srv, evse.CmdSetTargets, evse.SetTargetsRequest{ChargingTargetSchedules: s})
	}
	for name, c := range map[string]struct {
		s      []evse.ChargingTargetScheduleStruct
		status contract.Status
	}{
		"no days":   {[]evse.ChargingTargetScheduleStruct{{ChargingTargets: []evse.ChargingTargetStruct{target(60, nil, &energyMWh)}}}, contract.StatusConstraintError},
		"same day":  {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(60, &hundred, &energyMWh)}}, {DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(60, &hundred, &energyMWh)}}}, contract.StatusConstraintError},
		"minutes":   {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(1440, nil, &energyMWh)}}}, contract.StatusConstraintError},
		"soc":       {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(60, &fifty, nil)}}}, contract.StatusConstraintError},
		"neither":   {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(60, nil, nil)}}}, contract.StatusFailure},
		"negative":  {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 1, ChargingTargets: []evse.ChargingTargetStruct{target(60, nil, &neg)}}}, contract.StatusConstraintError},
		"too many":  {[]evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: 0x40, ChargingTargets: slices.Repeat([]evse.ChargingTargetStruct{target(60, nil, &energyMWh)}, 11)}}, contract.StatusResourceExhausted},
		"malformed": {nil, contract.StatusSuccess},
	} {
		err := set(c.s...)
		if c.status == contract.StatusSuccess {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		demWantStatus(t, name, err, c.status)
	}

	// Mon-Fri at 23:40, then Sat and Sun take theirs.
	if err := set(evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: 0x3E, ChargingTargets: []evse.ChargingTargetStruct{target(1420, nil, &energyMWh)}}); err != nil {
		t.Fatal(err)
	}
	if err := set(
		evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: 0x40, ChargingTargets: []evse.ChargingTargetStruct{target(540, nil, &energyMWh)}},
		evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: 0x01, ChargingTargets: []evse.ChargingTargetStruct{target(540, nil, &energyMWh)}},
	); err != nil {
		t.Fatal(err)
	}
	got, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.CmdGetTargets, evse.GetTargetsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var days []evse.TargetDayOfWeekBitmap
	for _, s := range got.(evse.GetTargetsResponse).ChargingTargetSchedules {
		days = append(days, s.DayOfWeekForSequence)
	}
	if !slices.Equal(days, []evse.TargetDayOfWeekBitmap{0x3E, 0x40, 0x01}) {
		t.Errorf("schedules %v", days)
	}
	// Monday alone replaces Mon-Fri's targets? No: Mon-Fri is not inside
	// Monday, so it loses Monday and Monday is appended.
	if err := set(evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: 0x02, ChargingTargets: []evse.ChargingTargetStruct{target(60, nil, &energyMWh)}}); err != nil {
		t.Fatal(err)
	}
	days = days[:0]
	for _, s := range srv.Targets() {
		days = append(days, s.DayOfWeekForSequence)
	}
	if !slices.Equal(days, []evse.TargetDayOfWeekBitmap{0x3C, 0x40, 0x01, 0x02}) {
		t.Errorf("after Monday: %v", days)
	}
	if err := demInvoke(srv, evse.CmdClearTargets, evse.ClearTargetsRequest{}); err != nil {
		t.Fatal(err)
	}
	if len(srv.Targets()) != 0 {
		t.Error("ClearTargets left targets")
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if !slices.Contains(host.changes, energy.EvseChargingPreferencesChanged) {
		t.Errorf("host changes %v", host.changes)
	}
}

// TestEvseTargetsSevenDays: a schedule per day fills the store; a
// schedule over two days replaces both (`currentBitmask == bitmaskA`,
// EnergyEvseTargetsStore.cpp:298-314).
func TestEvseTargetsSevenDays(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEvse(t, evse.FeatureChargingPreferences)
	added := int64(1000)
	for day := range 7 {
		if err := demInvoke(srv, evse.CmdSetTargets, evse.SetTargetsRequest{ChargingTargetSchedules: []evse.ChargingTargetScheduleStruct{
			{DayOfWeekForSequence: evse.TargetDayOfWeekBitmap(1 << day), ChargingTargets: []evse.ChargingTargetStruct{target(60, nil, &added)}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	// Sunday and Monday each lie inside the new days: both take its targets.
	if err := demInvoke(srv, evse.CmdSetTargets, evse.SetTargetsRequest{ChargingTargetSchedules: []evse.ChargingTargetScheduleStruct{
		{DayOfWeekForSequence: 0x03, ChargingTargets: []evse.ChargingTargetStruct{target(120, nil, &added)}},
	}}); err != nil {
		t.Fatal(err)
	}
	if n := len(srv.Targets()); n != 7 {
		t.Errorf("%d schedules, want 7", n)
	}
	// The stored schedules stay pairwise disjoint and non-empty, so the merge
	// never reaches an eighth: chip's RESOURCE_EXHAUSTED for it
	// (EnergyEvseTargetsStore.cpp:345) cannot be provoked through SetTargets.
}

// TestEvseScheduleAndConfig covers the device-side schedule setter and the
// construction defaults (mMinimumChargeCurrent, mRandomizationDelayWindow,
// EnergyEvseCluster.h:207-224).
func TestEvseScheduleAndConfig(t *testing.T) {
	t.Parallel()
	srv, _, _ := newEvse(t, evse.FeatureChargingPreferences)
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrMinimumChargeCurrent); v != int64(6000) {
		t.Errorf("MinimumChargeCurrent %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrRandomizationDelayWindow); v != uint32(600) {
		t.Errorf("RandomizationDelayWindow %v", v)
	}
	start, target, soc := uint32(100), uint32(200), uint8(100)
	if err := srv.SetChargeSchedule(context.Background(), energy.ChargeSchedule{StartTime: &start, TargetTime: &target, TargetSoC: &soc}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrNextChargeTargetTime); v != uint32(200) {
		t.Errorf("NextChargeTargetTime %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), evse.AttrNextChargeRequiredEnergy); v != nil {
		t.Errorf("NextChargeRequiredEnergy %v", v)
	}
	if err := srv.SetNominalMainsVoltage(context.Background(), 230000); err != nil || srv.NominalMainsVoltage() != 230000 {
		t.Errorf("voltage %v", err)
	}
	basicFunctionality(t, srv)
	pluggedIn(t, srv)
	if srv.HardwareState() != evse.StatePluggedInNoDemand || srv.CableAssemblyLimit() != 63000 || srv.MaxHardwareChargeCurrent() != 32000 ||
		srv.MaxHardwareDischargeCurrent() != 32000 || srv.UserMaximumChargeCurrent() != 32000 || srv.CircuitCapacity() != 32000 || !srv.IsPluggedIn() {
		t.Error("readback")
	}
	if srv.FaultState() != evse.FaultStateNoError {
		t.Error("FaultState")
	}
}
