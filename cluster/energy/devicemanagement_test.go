// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// energyEvent is one emitted event.
type energyEvent struct {
	cluster datatype.ClusterID
	id      datatype.EventID
	data    any
}

// energyEvents records the emitted events.
type energyEvents struct {
	mu     sync.Mutex
	events []energyEvent
}

func (e *energyEvents) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, cluster datatype.ClusterID, id datatype.EventID, data any, _ contract.EventPriority) {
	e.mu.Lock()
	e.events = append(e.events, energyEvent{cluster, id, data})
	e.mu.Unlock()
}

func (e *energyEvents) take() []energyEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.events
	e.events = nil
	return out
}

// ids returns the event ids taken.
func (e *energyEvents) ids() []datatype.EventID {
	taken := e.take()
	out := make([]datatype.EventID, 0, len(taken))
	for _, ev := range taken {
		out = append(out, ev.id)
	}
	return out
}

// demHost is a DemManager that counts the hooks and fails on request.
type demHost struct {
	energy.NopDemManager
	mu       sync.Mutex
	calls    map[string]int
	fail     error
	energyUs int64
}

func (h *demHost) count(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.calls == nil {
		h.calls = map[string]int{}
	}
	h.calls[name]++
	return h.fail
}

func (h *demHost) ApproxEnergyDuringSession(_ context.Context) int64 { return h.energyUs }

func (h *demHost) PowerAdjust(context.Context, int64, uint32, dem.AdjustmentCauseEnum) error {
	return h.count("PowerAdjust")
}

func (h *demHost) Pause(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	return h.count("Pause")
}

func (h *demHost) StartTimeAdjust(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	return h.count("StartTimeAdjust")
}

func (h *demHost) RequestConstraintBasedForecast(context.Context, []dem.ConstraintsStruct, dem.AdjustmentCauseEnum) error {
	return h.count("RequestConstraintBasedForecast")
}

func (h *demHost) ModifyForecast(context.Context, uint32, []dem.SlotAdjustmentStruct, dem.AdjustmentCauseEnum) error {
	return h.count("ModifyForecast")
}

func demEpoch(t time.Time) uint32 { return uint32(t.Unix() - 946684800) } //nolint:gosec // test clock after 2000

func newDEM(t *testing.T, features dem.Feature, host *demHost) (*energy.DeviceEnergyManagementServer, *energyEvents) {
	t.Helper()
	srv, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{
		Version:  versiontest.Profile(),
		Features: features, EsaType: dem.ESATypeEvse, EsaState: dem.ESAStateOnline,
		AbsMinPower: 1200000, AbsMaxPower: 7600000, Manager: host,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := &energyEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(3)
	t.Cleanup(closing(srv))
	return srv, ev
}

// demWantStatus fails unless err carries status.
func demWantStatus(t *testing.T, what string, err error, status contract.Status) {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) || sce.MatterStatusCode() != status {
		t.Errorf("%s: %v, want status 0x%02X", what, err, status)
	}
}

func demInvoke(srv contract.ClusterServer, cmd datatype.CommandID, fields any) error {
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, fields)
	return err
}

// The trigger's capability (connectedhomeip
// SetTestEventTrigger_PowerAdjustment, DEMTestEventTriggers.cpp:137-155).
// It allows 5 kW to 30 kW for 10 s to 60 s.
func triggerCapability() *dem.PowerAdjustCapabilityStruct {
	return &dem.PowerAdjustCapabilityStruct{
		PowerAdjustCapability: spec.ValueOf([]dem.PowerAdjustStruct{{MinPower: 5000000, MaxPower: 30000000, MinDuration: 10, MaxDuration: 60}}),
		Cause:                 dem.PowerAdjustReasonNoAdjustment,
	}
}

// The ConfigureForecast(2) shape (DEMTestEventTriggers.cpp:51-135), for
// the PFR features: slot 0 pausable 10 s to 60 s, slot 1 not pausable.
func triggerForecast(now uint32) *dem.ForecastStruct {
	yes, no := true, false
	nominal, lo, hi := int64(2500000), int64(1200000), int64(7600000)
	energy0, energy1 := int64(2000), int64(4000)
	minP0, maxP0, minP1, maxP1 := uint32(10), uint32(60), uint32(2), uint32(120)
	earliest, latest := spec.ValueOf(now), now*3
	// Under FA and PFR each slot states its adjustment range, "FA & PFR"
	// and "FA".
	adjLo, adjHi, durLo, durHi := int64(1000000), int64(7600000), uint32(5), uint32(30)
	return &dem.ForecastStruct{
		StartTime: now + 60, EarliestStartTime: &earliest, EndTime: now * 3, LatestEndTime: &latest,
		IsPausable: true, ActiveSlotNumber: spec.ValueOf(uint16(0)),
		Slots: []dem.SlotStruct{
			{
				MinDuration: 10, MaxDuration: 20, DefaultDuration: 15, SlotIsPausable: &yes, MinPauseDuration: &minP0, MaxPauseDuration: &maxP0, NominalPower: &nominal, MinPower: &lo, MaxPower: &hi, NominalEnergy: &energy0,
				MinPowerAdjustment: &adjLo, MaxPowerAdjustment: &adjHi, MinDurationAdjustment: &durLo, MaxDurationAdjustment: &durHi,
			},
			{
				MinDuration: 20, MaxDuration: 40, DefaultDuration: 30, SlotIsPausable: &no, MinPauseDuration: &minP1, MaxPauseDuration: &maxP1, NominalPower: &nominal, MinPower: &lo, MaxPower: &hi, NominalEnergy: &energy1,
				MinPowerAdjustment: &adjLo, MaxPowerAdjustment: &adjHi, MinDurationAdjustment: &durLo, MaxDurationAdjustment: &durHi,
			},
		},
	}
}

const demPFRSet = dem.FeaturePowerAdjustment | dem.FeaturePowerForecastReporting | dem.FeatureStartTimeAdjustment |
	dem.FeaturePausable | dem.FeatureForecastAdjustment | dem.FeatureConstraintBasedAdjustment

// TestDEMPowerAdjustLifecycle follows connectedhomeip's
// HandlePowerAdjustRequest and HandleCancelPowerAdjustRequest
// (DeviceEnergyManagementCluster.cpp:336-426) with the delegate's
// PowerAdjustRequest, its timer and CancelPowerAdjustRequest
// (DeviceEnergyManagementDelegateImpl.cpp:100-298): no capability or out of
// range is CONSTRAINT_ERROR; a request starts the adjustment with
// PowerAdjustStart once, a second one restarts the timer without another; the
// timer ends it with PowerAdjustEnd NormalCompletion; a cancel ends it with
// Cancelled; a cancel without one is INVALID_IN_STATE.
func TestDEMPowerAdjustLifecycle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &demHost{energyUs: 300}
		srv, ev := newDEM(t, demPFRSet, host)
		req := dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
		demWantStatus(t, "no capability", demInvoke(srv, dem.CmdPowerAdjustRequest, req), contract.StatusConstraintError)
		if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
			t.Fatal(err)
		}
		demWantStatus(t, "out of range", demInvoke(srv, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 1, Duration: 20}), contract.StatusConstraintError)
		demWantStatus(t, "cancel idle", demInvoke(srv, dem.CmdCancelPowerAdjustRequest, dem.CancelPowerAdjustRequestRequest{}), contract.StatusInvalidInState)

		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, req); err != nil {
			t.Fatal(err)
		}
		if srv.EsaState() != dem.ESAStatePowerAdjustActive || srv.PowerAdjustmentCapability().Cause != dem.PowerAdjustReasonLocalOptimizationAdjustment {
			t.Errorf("after request: ESAState %d, cause %d", srv.EsaState(), srv.PowerAdjustmentCapability().Cause)
		}
		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, &req); err != nil {
			t.Fatal(err)
		}
		if got := ev.ids(); len(got) != 1 || got[0] != dem.EventPowerAdjustStart {
			t.Errorf("events %v, want one PowerAdjustStart", got)
		}
		time.Sleep(21 * time.Second)
		synctest.Wait()
		evs := ev.take()
		if len(evs) != 1 || evs[0].id != dem.EventPowerAdjustEnd {
			t.Fatalf("events %+v, want PowerAdjustEnd", evs)
		}
		if end := evs[0].data.(dem.PowerAdjustEndEvent); end.Cause != dem.CauseNormalCompletion || end.EnergyUse != 300 || end.Duration < 20 {
			t.Errorf("PowerAdjustEnd %+v", end)
		}
		if srv.EsaState() != dem.ESAStateOnline || srv.PowerAdjustmentCapability().Cause != dem.PowerAdjustReasonNoAdjustment {
			t.Errorf("after expiry: ESAState %d", srv.EsaState())
		}

		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, req); err != nil {
			t.Fatal(err)
		}
		if err := demInvoke(srv, dem.CmdCancelPowerAdjustRequest, dem.CancelPowerAdjustRequestRequest{}); err != nil {
			t.Fatal(err)
		}
		evs = ev.take()
		if len(evs) != 2 || evs[1].data.(dem.PowerAdjustEndEvent).Cause != dem.CauseCancelled {
			t.Errorf("events %+v, want Start then End(Cancelled)", evs)
		}

		host.fail = errors.New("refused")
		demWantStatus(t, "host refusal", demInvoke(srv, dem.CmdPowerAdjustRequest, req), contract.StatusFailure)
		// A refusal that names its status — a host's contract.StatusError
		// — answers it (docs/guides/ports.md).
		host.fail = contract.StatusError{Status: contract.StatusBusy, Message: "defrosting"}
		if err := demInvoke(srv, dem.CmdPowerAdjustRequest, req); specserver.StatusOf(err) != contract.StatusBusy {
			t.Errorf("PowerAdjustRequest refused with a host status answered %v, want BUSY", err)
		}
		if srv.EsaState() != dem.ESAStateOnline {
			t.Errorf("after refusal: ESAState %d", srv.EsaState())
		}
		if err := srv.SetEsaState(context.Background(), dem.ESAStateOffline); err != nil {
			t.Fatal(err)
		}
		host.fail = nil
		demWantStatus(t, "offline", demInvoke(srv, dem.CmdPowerAdjustRequest, req), contract.StatusInvalidInState)
	})
}

// TestDEMOptOut follows CheckOptOutAllowsRequest
// (DeviceEnergyManagementCluster.cpp:288-334) and SetOptOutState
// (DeviceEnergyManagementDelegateImpl.cpp:1274-1377).
func TestDEMOptOut(t *testing.T) {
	t.Parallel()
	srv, ev := newDEM(t, demPFRSet, &demHost{})
	if err := srv.SetPowerAdjustmentCapability(context.Background(), triggerCapability()); err != nil {
		t.Fatal(err)
	}
	local := dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
	grid := local
	grid.Cause = dem.AdjustmentCauseGridOptimization
	demWantStatus(t, "unknown cause", demInvoke(srv, dem.CmdPowerAdjustRequest, dem.PowerAdjustRequestRequest{Power: 10000000, Duration: 20, Cause: 7}), contract.StatusConstraintError)

	if err := demInvoke(srv, dem.CmdPowerAdjustRequest, local); err != nil {
		t.Fatal(err)
	}
	ev.take()
	// A Local opt-out cancels the running Local adjustment.
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateLocalOptOut); err != nil {
		t.Fatal(err)
	}
	evs := ev.take()
	if len(evs) != 1 || evs[0].data.(dem.PowerAdjustEndEvent).Cause != dem.CauseUserOptOut {
		t.Errorf("events %+v, want PowerAdjustEnd(UserOptOut)", evs)
	}
	demWantStatus(t, "local opted out", demInvoke(srv, dem.CmdPowerAdjustRequest, local), contract.StatusConstraintError)
	if err := demInvoke(srv, dem.CmdPowerAdjustRequest, grid); err != nil {
		t.Errorf("grid while local opted out: %v", err)
	}
	// Grid over Local is OptOut.
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateGridOptOut); err != nil {
		t.Fatal(err)
	}
	if srv.OptOutState() != dem.OptOutStateOptOut {
		t.Errorf("OptOutState %d, want OptOut", srv.OptOutState())
	}
	demWantStatus(t, "all opted out", demInvoke(srv, dem.CmdPowerAdjustRequest, grid), contract.StatusConstraintError)
	if err := srv.SetOptOutState(context.Background(), dem.OptOutStateNoOptOut); err != nil {
		t.Fatal(err)
	}
	if err := demInvoke(srv, dem.CmdPowerAdjustRequest, local); err != nil {
		t.Errorf("after clearing: %v", err)
	}
}

// TestDEMPauseResume follows HandlePauseRequest
// (DeviceEnergyManagementCluster.cpp:534-606), PauseRequest, ResumeRequest
// and the pause timer (DeviceEnergyManagementDelegateImpl.cpp:425-646).
func TestDEMPauseResume(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		srv, ev := newDEM(t, demPFRSet, &demHost{})
		pause := dem.PauseRequestRequest{Duration: 20, Cause: dem.AdjustmentCauseLocalOptimization}
		demWantStatus(t, "no forecast", demInvoke(srv, dem.CmdPauseRequest, pause), contract.StatusFailure)
		if err := srv.SetForecast(context.Background(), triggerForecast(demEpoch(time.Now()))); err != nil {
			t.Fatal(err)
		}
		demWantStatus(t, "too short", demInvoke(srv, dem.CmdPauseRequest, dem.PauseRequestRequest{Duration: 5}), contract.StatusConstraintError)
		demWantStatus(t, "resume unpaused", demInvoke(srv, dem.CmdResumeRequest, dem.ResumeRequestRequest{}), contract.StatusInvalidInState)
		if err := demInvoke(srv, dem.CmdPauseRequest, pause); err != nil {
			t.Fatal(err)
		}
		if srv.EsaState() != dem.ESAStatePaused || srv.Forecast().ForecastUpdateReason != dem.ForecastUpdateReasonLocalOptimization {
			t.Errorf("paused: ESAState %d, reason %d", srv.EsaState(), srv.Forecast().ForecastUpdateReason)
		}
		if err := demInvoke(srv, dem.CmdResumeRequest, dem.ResumeRequestRequest{}); err != nil {
			t.Fatal(err)
		}
		evs := ev.take()
		if len(evs) != 2 || evs[0].id != dem.EventPaused || evs[1].data.(dem.ResumedEvent).Cause != dem.CauseCancelled {
			t.Errorf("events %+v, want Paused, Resumed(Cancelled)", evs)
		}
		if srv.EsaState() != dem.ESAStateOnline || srv.Forecast().ForecastUpdateReason != dem.ForecastUpdateReasonInternalOptimization {
			t.Errorf("resumed: ESAState %d", srv.EsaState())
		}
		// The pause timer resumes with NormalCompletion.
		if err := demInvoke(srv, dem.CmdPauseRequest, pause); err != nil {
			t.Fatal(err)
		}
		time.Sleep(21 * time.Second)
		synctest.Wait()
		evs = ev.take()
		if len(evs) != 2 || evs[1].data.(dem.ResumedEvent).Cause != dem.CauseNormalCompletion {
			t.Errorf("events %+v, want Paused, Resumed(NormalCompletion)", evs)
		}
		// Slot 1 is not pausable (DEMTestEventTriggers.cpp:112-113).
		f := srv.Forecast()
		f.ActiveSlotNumber = spec.ValueOf(uint16(1))
		if err := srv.SetForecast(context.Background(), f); err != nil {
			t.Fatal(err)
		}
		demWantStatus(t, "unpausable slot", demInvoke(srv, dem.CmdPauseRequest, pause), contract.StatusFailure)
	})
}

// TestDEMStartTimeAndCancel follows HandleStartTimeAdjustRequest
// (DeviceEnergyManagementCluster.cpp:428-532) and HandleCancelRequest
// (:810-838).
func TestDEMStartTimeAndCancel(t *testing.T) {
	t.Parallel()
	srv, _ := newDEM(t, demPFRSet, &demHost{})
	now := demEpoch(time.Now())
	f := triggerForecast(now)
	// The times of the trigger
	// (SetTestEventTrigger_StartTimeAdjustment,
	// DEMTestEventTriggers.cpp:179-208).
	earliest, latest := spec.ValueOf(now-60), now*3+60
	f.StartTime, f.EarliestStartTime, f.EndTime, f.LatestEndTime = now, &earliest, now*3, &latest
	if err := srv.SetForecast(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	duration := f.EndTime - f.StartTime
	demWantStatus(t, "before earliest", demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{RequestedStartTime: now - 61}), contract.StatusConstraintError)
	demWantStatus(t, "after latest", demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{RequestedStartTime: now + 61}), contract.StatusConstraintError)
	demWantStatus(t, "cancel unadjusted", demInvoke(srv, dem.CmdCancelRequest, dem.CancelRequestRequest{}), contract.StatusInvalidInState)
	if err := demInvoke(srv, dem.CmdStartTimeAdjustRequest, dem.StartTimeAdjustRequestRequest{RequestedStartTime: now + 30, Cause: dem.AdjustmentCauseGridOptimization}); err != nil {
		t.Fatal(err)
	}
	if g := srv.Forecast(); g.StartTime != now+30 || g.EndTime != now+30+duration || g.ForecastId != 1 || g.ForecastUpdateReason != dem.ForecastUpdateReasonGridOptimization {
		t.Errorf("adjusted forecast %+v", g)
	}
	if err := demInvoke(srv, dem.CmdCancelRequest, dem.CancelRequestRequest{}); err != nil {
		t.Fatal(err)
	}
	if srv.Forecast().ForecastUpdateReason != dem.ForecastUpdateReasonInternalOptimization {
		t.Error("CancelRequest left the reason")
	}
}

// TestDEMModifyAndConstraints follows HandleModifyForecastRequest
// (DeviceEnergyManagementCluster.cpp:630-696) and
// HandleRequestConstraintBasedForecast (:699-808).
func TestDEMModifyAndConstraints(t *testing.T) {
	t.Parallel()
	host := &demHost{}
	srv, _ := newDEM(t, demPFRSet, host)
	now := demEpoch(time.Now())
	f := triggerForecast(now)
	// Slot 0 of the trigger
	// (SetTestEventTrigger_ForecastAdjustment,
	// DEMTestEventTriggers.cpp:261-275).
	minPA, maxPA, minDA, maxDA := int64(20), int64(2000), uint32(120), uint32(240)
	f.Slots[0].MinPowerAdjustment, f.Slots[0].MaxPowerAdjustment = &minPA, &maxPA
	f.Slots[0].MinDurationAdjustment, f.Slots[0].MaxDurationAdjustment = &minDA, &maxDA
	if err := srv.SetForecast(context.Background(), f); err != nil {
		t.Fatal(err)
	}
	power := int64(1000)
	ok := dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 0, NominalPower: &power, Duration: 180}}, Cause: dem.AdjustmentCauseLocalOptimization}
	bad := power * 10
	for name, c := range map[string]struct {
		req    dem.ModifyForecastRequestRequest
		status contract.Status
	}{
		"slot index":   {dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 5, NominalPower: &power, Duration: 180}}}, contract.StatusFailure},
		"power":        {dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 0, NominalPower: &bad, Duration: 180}}}, contract.StatusConstraintError},
		"no power":     {dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 0, Duration: 180}}}, contract.StatusConstraintError},
		"duration":     {dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 0, NominalPower: &power, Duration: 60}}}, contract.StatusConstraintError},
		"unadjustable": {dem.ModifyForecastRequestRequest{SlotAdjustments: []dem.SlotAdjustmentStruct{{SlotIndex: 1, NominalPower: &power, Duration: 180}}}, contract.StatusConstraintError},
		"forecast id":  {dem.ModifyForecastRequestRequest{ForecastId: 9, SlotAdjustments: ok.SlotAdjustments}, contract.StatusFailure},
	} {
		demWantStatus(t, name, demInvoke(srv, dem.CmdModifyForecastRequest, c.req), c.status)
	}
	if err := demInvoke(srv, dem.CmdModifyForecastRequest, ok); err != nil {
		t.Fatal(err)
	}
	if g := srv.Forecast(); g.ForecastId != 1 || g.ForecastUpdateReason != dem.ForecastUpdateReasonLocalOptimization {
		t.Errorf("modified forecast id %d reason %d", g.ForecastId, g.ForecastUpdateReason)
	}

	nominal, maxEnergy := int64(2000000), int64(1000)
	good := dem.ConstraintsStruct{StartTime: now + 120, Duration: 60, NominalPower: &nominal, MaximumEnergy: &maxEnergy}
	tooLow := int64(1)
	for name, c := range map[string]struct {
		cons   []dem.ConstraintsStruct
		status contract.Status
	}{
		"past":        {[]dem.ConstraintsStruct{{StartTime: now - 10, Duration: 60, NominalPower: &nominal, MaximumEnergy: &maxEnergy}}, contract.StatusConstraintError},
		"no power":    {[]dem.ConstraintsStruct{{StartTime: now + 120, Duration: 60, MaximumEnergy: &maxEnergy}}, contract.StatusInvalidCommand},
		"power range": {[]dem.ConstraintsStruct{{StartTime: now + 120, Duration: 60, NominalPower: &tooLow, MaximumEnergy: &maxEnergy}}, contract.StatusConstraintError},
		"no energy":   {[]dem.ConstraintsStruct{{StartTime: now + 120, Duration: 60, NominalPower: &nominal}}, contract.StatusInvalidCommand},
		"overlap":     {[]dem.ConstraintsStruct{good, {StartTime: now + 150, Duration: 60}}, contract.StatusConstraintError},
	} {
		demWantStatus(t, name, demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{Constraints: c.cons}), c.status)
	}
	if err := demInvoke(srv, dem.CmdRequestConstraintBasedForecast, dem.RequestConstraintBasedForecastRequest{
		Constraints: []dem.ConstraintsStruct{good, {StartTime: now + 300, Duration: 60}}, Cause: dem.AdjustmentCauseGridOptimization,
	}); err != nil {
		t.Fatal(err)
	}
	if g := srv.Forecast(); g.ForecastId != 2 || g.ForecastUpdateReason != dem.ForecastUpdateReasonGridOptimization {
		t.Errorf("constrained forecast id %d reason %d", g.ForecastId, g.ForecastUpdateReason)
	}
	host.fail = errors.New("refused")
	demWantStatus(t, "host refusal", demInvoke(srv, dem.CmdModifyForecastRequest, dem.ModifyForecastRequestRequest{ForecastId: 2, SlotAdjustments: ok.SlotAdjustments}), contract.StatusFailure)
	demWantStatus(t, "malformed", demInvoke(srv, dem.CmdModifyForecastRequest, "x"), contract.StatusInvalidCommand)
}

func TestDEMConfig(t *testing.T) {
	t.Parallel()
	if _, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{Version: versiontest.Profile(), Features: demPFRSet}); !errors.Is(err, energy.ErrNoDemManager) {
		t.Errorf("without a manager: %v", err)
	}
	// SFR and PFR are exclusive without PA ("[!PA].a").
	if _, err := energy.NewDeviceEnergyManagement(energy.DeviceEnergyConfig{
		Version:  versiontest.Profile(),
		Features: dem.FeaturePowerForecastReporting | dem.FeatureStateForecastReporting, Manager: energy.NopDemManager{},
	}); err == nil {
		t.Error("PFR and SFR without PA was built")
	}
	srv, _ := newDEM(t, demPFRSet, &demHost{})
	if srv.AbsMinPower() != 1200000 || srv.AbsMaxPower() != 7600000 || srv.Forecast() != nil || srv.PowerAdjustmentCapability() != nil {
		t.Error("initial state")
	}
	if err := srv.SetAbsMinPower(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetAbsMaxPower(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetForecast(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetPowerAdjustmentCapability(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	var n energy.NopDemManager
	ctx := context.Background()
	if n.ApproxEnergyDuringSession(context.Background()) != 0 || n.PowerAdjust(ctx, 0, 0, 0) != nil || n.PowerAdjustCompleted(context.Background()) != nil ||
		n.CancelPowerAdjust(context.Background(), 0) != nil || n.StartTimeAdjust(ctx, 0, 0) != nil || n.Pause(ctx, 0, 0) != nil ||
		n.PauseCompleted(context.Background()) != nil || n.CancelPause(context.Background(), 0) != nil || n.CancelRequest(ctx) != nil ||
		n.ModifyForecast(ctx, 0, nil, 0) != nil || n.RequestConstraintBasedForecast(ctx, nil, 0) != nil {
		t.Error("NopDemManager hook failed")
	}
}
