// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2026 Project CHIP Authors, Apache-2.0.

// The EVSE's faults and deadlines: a port of connectedhomeip
// examples/evse-app/evse-common/tests/TestEnergyEvseDelegate.cpp at
// 043d5633, by meaning; each step names its case. The cases on the
// persisted values are chip's store, which the host's is here.
package energy_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// evseBench is an EVSE of 32 A on a clock the test moves, a vehicle not
// plugged in.
type evseBench struct {
	t    *testing.T
	srv  *energy.EvseServer
	ev   *energyEvents
	host *evseHost
	clk  *clocktest.Fake
}

func newEvseBench(t *testing.T) *evseBench {
	t.Helper()
	b := &evseBench{t: t, ev: &energyEvents{}, host: &evseHost{}, clk: clocktest.New(time.Unix(1700000000, 0))}
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{
		Version:  versiontest.Profile(),
		Features: evse.FeatureChargingPreferences | evse.FeatureV2X, UserMaximumChargeCurrent: true, StartDiagnostics: true, Host: b.host, Clock: b.clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	b.srv, b.host.srv = srv, srv
	srv.SetMatterEventEmitter(b.ev)
	srv.SetEndpoint(2)
	t.Cleanup(srv.Close)
	basicFunctionality(t, srv)
	b.ok(srv.SetCableAssemblyLimit(context.Background(), 63000))
	return b
}

func (b *evseBench) ok(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

// in is the epoch-s time d from now, nil for no end.
func (b *evseBench) in(d time.Duration) *uint32 {
	if d == 0 {
		return nil
	}
	return new(demEpoch(b.clk.Now().Add(d)))
}

func (b *evseBench) charge(until time.Duration) {
	b.t.Helper()
	enableCharging(b.t, b.srv, b.in(until), 6000, 16000)
}

func (b *evseBench) discharge(until time.Duration) {
	b.t.Helper()
	req := evse.EnableDischargingRequest{DischargingEnabledUntil: spec.NullOf[uint32](), MaximumDischargeCurrent: 16000}
	if u := b.in(until); u != nil {
		req.DischargingEnabledUntil = spec.ValueOf(*u)
	}
	b.ok(demInvoke(b.srv, evse.CmdEnableDischarging, req))
}

func (b *evseBench) hardware(st evse.StateEnum) {
	b.t.Helper()
	b.ok(b.srv.SetHardwareState(context.Background(), st))
}

func (b *evseBench) fault(f evse.FaultStateEnum) {
	b.t.Helper()
	b.ok(b.srv.SetFault(context.Background(), f))
}

func (b *evseBench) pass(d time.Duration) { b.clk.Advance(d) }

// transfers are the EnergyTransferStarted and Stopped events since the last
// call: the state each names, negative for a stop.
func (b *evseBench) transfers() []int {
	var out []int
	for _, e := range b.ev.take() {
		switch d := e.data.(type) {
		case evse.EnergyTransferStartedEvent:
			out = append(out, int(d.State))
		case evse.EnergyTransferStoppedEvent:
			out = append(out, -int(d.State))
		}
	}
	return out
}

func (b *evseBench) want(when string, st evse.StateEnum, sup evse.SupplyStateEnum, transfers ...int) {
	b.t.Helper()
	wantEvse(b.t, when, b.srv, st, sup)
	if got := b.transfers(); !slices.Equal(got, transfers) {
		b.t.Errorf("%s: transfers %v, want %v", when, got, transfers)
	}
}

const (
	charging    = int(evse.StatePluggedInCharging)
	discharging = int(evse.StatePluggedInDischarging)
)

func TestEvseFaultRecovery(t *testing.T) {
	t.Parallel()
	const (
		unplugged, noDemand, demand = evse.StateNotPluggedIn, evse.StatePluggedInNoDemand, evse.StatePluggedInDemand
		faulted, other, none        = evse.StateFault, evse.FaultStateOther, evse.FaultStateNoError
	)
	// Each case charges, unless it says otherwise, and then runs.
	for name, run := range map[string]func(b *evseBench){
		"FaultRecoveryResumesCharging": func(b *evseBench) {
			b.fault(other)
			b.want("fault", faulted, evse.SupplyStateDisabledError)
			b.fault(none)
			b.want("cleared", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled)
		},
		"DisableDuringFaultCompletesAndRecoversDisabled": func(b *evseBench) {
			b.fault(other)
			b.ok(demInvoke(b.srv, evse.CmdDisable, nil))
			b.want("disabled", faulted, evse.SupplyStateDisabledError, -charging)
			b.fault(none)
			b.want("cleared", demand, evse.SupplyStateDisabled)
		},
		"FaultRecoveryDoesNotResumeChargingAfterDeadlineExpiredDuringFault": func(b *evseBench) {
			b.charge(60 * time.Second)
			b.fault(other)
			b.pass(2 * time.Minute)
			b.want("expired behind the fault", faulted, evse.SupplyStateDisabledError)
			b.host.mu.Lock()
			b.host.changes = nil
			b.host.mu.Unlock()
			b.fault(none)
			b.want("cleared", demand, evse.SupplyStateDisabled, -charging)
		},
		"EVUnpluggedDuringFaultEndsPausedTransfer": func(b *evseBench) {
			b.fault(other)
			b.hardware(unplugged)
			b.want("unplugged", faulted, evse.SupplyStateDisabledError, -charging)
			b.fault(none)
			b.want("cleared", unplugged, evse.SupplyStateChargingEnabled)
		},
		"FaultRecoveryForNewSessionStartsNewTransfer": func(b *evseBench) {
			b.fault(other)
			b.hardware(unplugged)
			b.hardware(demand)
			b.want("another vehicle", faulted, evse.SupplyStateDisabledError, -charging)
			b.fault(none)
			b.want("cleared", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled, charging)
			if id := b.srv.SessionID(); id == nil || *id != 1 {
				b.t.Errorf("SessionID %v, want the second", id)
			}
		},
		"a second fault keeps what the first one saved": func(b *evseBench) {
			b.fault(other)
			b.hardware(noDemand)
			b.fault(evse.FaultStateGroundFault)
			b.hardware(demand)
			b.want("faults", faulted, evse.SupplyStateDisabledError, -charging)
			b.fault(none)
			b.want("cleared", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled, charging)
		},
		"InvalidFaultIsRejectedWithoutChangingState": func(b *evseBench) {
			demWantStatus(b.t, "an unknown fault", b.srv.SetFault(context.Background(), 0x20), contract.StatusConstraintError)
			b.want("after it", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled)
		},
		"FaultRecoveryDoesNotStartDischargeThatWasNeverRequested": func(b *evseBench) {
			b.ok(demInvoke(b.srv, evse.CmdDisable, nil))
			b.discharge(0)
			b.want("enabled", demand, evse.SupplyStateDischargingEnabled, -charging)
			b.fault(other)
			b.fault(none)
			b.want("cleared", demand, evse.SupplyStateDischargingEnabled)
		},
		"DisableDuringFaultDoesNotAbortDiagnostics": func(b *evseBench) {
			b.ok(demInvoke(b.srv, evse.CmdDisable, nil))
			b.ok(demInvoke(b.srv, evse.CmdStartDiagnostics, nil))
			b.fault(other)
			demWantStatus(b.t, "Disable", demInvoke(b.srv, evse.CmdDisable, nil), contract.StatusFailure)
			b.fault(none)
			b.want("cleared", demand, evse.SupplyStateDisabledDiagnostics, -charging)
		},
		"DisableDuringFaultCancelsPendingDeadline": func(b *evseBench) {
			b.charge(time.Minute)
			b.fault(other)
			b.ok(demInvoke(b.srv, evse.CmdDisable, nil))
			if n := b.clk.Pending(); n != 0 {
				b.t.Errorf("%d timers pending", n)
			}
			b.fault(none)
			b.want("cleared", demand, evse.SupplyStateDisabled, -charging)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newEvseBench(t)
			b.charge(0)
			b.hardware(demand)
			b.want("charging", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled, charging)
			run(b)
		})
	}
}

// dischargingBench discharges with charging enabled too, as after DEM's
// request.
func dischargingBench(t *testing.T, until time.Duration) *evseBench {
	t.Helper()
	b := newEvseBench(t)
	b.discharge(until)
	b.hardware(evse.StatePluggedInDemand)
	b.charge(0)
	b.want("discharging", evse.StatePluggedInDischarging, evse.SupplyStateEnabled, discharging)
	return b
}

// TestEvseDischargeRecovery is FaultRecoveryAfterDemandRestartedStartsNewTransfer,
// FaultRecoveryAfterDischargingExpiredStartsCharging and the resumed
// discharge.
func TestEvseDischargeRecovery(t *testing.T) {
	t.Parallel()
	b := dischargingBench(t, 0)
	b.fault(evse.FaultStateOther)
	b.fault(evse.FaultStateNoError)
	b.want("resumed", evse.StatePluggedInDischarging, evse.SupplyStateEnabled)
	b.fault(evse.FaultStateOther)
	b.hardware(evse.StatePluggedInNoDemand)
	b.hardware(evse.StatePluggedInDemand)
	b.fault(evse.FaultStateNoError)
	b.want("the vehicle asked anew", evse.StatePluggedInCharging, evse.SupplyStateEnabled, -discharging, charging)

	b = dischargingBench(t, time.Minute)
	b.fault(evse.FaultStateOther)
	b.pass(2 * time.Minute)
	b.fault(evse.FaultStateNoError)
	b.want("the discharge expired behind the fault", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled, -discharging, charging)
}

// TestEvseExpiryOfOneDirection is ChargingExpiryStopsActiveChargingTransfer,
// DischargingExpiryWithDemandStartsCharging,
// ExpiryOfOneDeadlineKeepsTheOtherModeEnabled and
// ExpiredDeadlineCancelsPendingTimer.
func TestEvseExpiryOfOneDirection(t *testing.T) {
	t.Parallel()
	b := newEvseBench(t)
	b.charge(time.Minute)
	b.discharge(0)
	b.hardware(evse.StatePluggedInDemand)
	b.want("charging", evse.StatePluggedInCharging, evse.SupplyStateEnabled, charging)
	b.pass(time.Minute)
	b.want("charging expired", evse.StatePluggedInDemand, evse.SupplyStateDischargingEnabled, -charging)
	if n := b.clk.Pending(); n != 0 || b.srv.MaximumChargeCurrent() != 0 {
		t.Errorf("%d timers pending, MaximumChargeCurrent %d", n, b.srv.MaximumChargeCurrent())
	}

	b = dischargingBench(t, time.Minute)
	b.pass(time.Minute)
	b.want("discharging expired", evse.StatePluggedInCharging, evse.SupplyStateChargingEnabled, -discharging, charging)

	b = newEvseBench(t)
	b.charge(time.Minute)
	b.discharge(time.Minute)
	b.hardware(evse.StatePluggedInDemand)
	b.pass(time.Minute)
	b.want("both expired", evse.StatePluggedInDemand, evse.SupplyStateDisabled, charging, -charging)

	b = newEvseBench(t)
	b.charge(time.Minute)
	b.ok(demInvoke(b.srv, evse.CmdDisable, nil)) // DisableCancelsPendingDeadline
	if n := b.clk.Pending(); n != 0 {
		t.Errorf("%d timers pending after Disable", n)
	}
	b.charge(time.Minute)
	b.charge(0) // now without an end
	if n := b.clk.Pending(); n != 0 {
		t.Errorf("%d timers pending without a deadline", n)
	}
}

// TestEvseRefusedEnableChangesNothing: EnableCharging and EnableDischarging
// on a faulted EVSE or one in diagnostics
// (RejectIfFaultOrDiagnosticsActive, EnergyEvseCluster.cpp:487-490, and the same
// RejectIfFaultOrDiagnosticsActive, EnergyEvseCluster.cpp:506-509, at
// 043d5633).
func TestEvseRefusedEnableChangesNothing(t *testing.T) {
	t.Parallel()
	b := newEvseBench(t)
	b.charge(0)
	attrs := []datatype.AttributeID{evse.AttrChargingEnabledUntil, evse.AttrDischargingEnabledUntil, evse.AttrMinimumChargeCurrent, evse.AttrMaximumChargeCurrent, evse.AttrMaximumDischargeCurrent}
	read := func() (out []any) {
		for _, a := range attrs {
			v, _ := b.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), a)
			out = append(out, v)
		}
		return out
	}
	refused := func(when string) {
		t.Helper()
		before := read()
		demWantStatus(t, when+", charging", demInvoke(b.srv, evse.CmdEnableCharging, evse.EnableChargingRequest{ChargingEnabledUntil: spec.ValueOf(*b.in(time.Hour)), MinimumChargeCurrent: 7000, MaximumChargeCurrent: 10000}), contract.StatusFailure)
		demWantStatus(t, when+", discharging", demInvoke(b.srv, evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: spec.ValueOf(*b.in(time.Hour)), MaximumDischargeCurrent: 10000}), contract.StatusFailure)
		if after := read(); !slices.Equal(before, after) {
			t.Errorf("%s: a refused command changed %v to %v", when, before, after)
		}
	}
	b.fault(evse.FaultStateOther)
	refused("faulted")
	b.fault(evse.FaultStateNoError)
	b.ok(demInvoke(b.srv, evse.CmdDisable, nil))
	b.ok(demInvoke(b.srv, evse.CmdStartDiagnostics, nil))
	refused("in diagnostics")
}

// TestEvseLimits is CableAssemblyLimitAppliesToDischarging,
// PendingDefaultAppliedWhenCircuitCapacityArrives and
// UserMaximumChargeCurrentWriteCancelsPendingDefault of chip's
// TestEnergyEvseDelegate.cpp.
func TestEvseLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := newEvseBench(t)
	b.discharge(0)
	b.ok(b.srv.SetCableAssemblyLimit(ctx, 10000))
	if got := b.srv.MaximumDischargeCurrent(); got != 10000 {
		t.Errorf("MaximumDischargeCurrent %d under a 10 A cable", got)
	}
	b.ok(b.srv.SetCircuitCapacity(ctx, 8000))
	if got := b.srv.MaximumDischargeCurrent(); got != 8000 {
		t.Errorf("MaximumDischargeCurrent %d on an 8 A circuit", got)
	}
	for _, c := range []struct {
		set  bool
		want int64
	}{{false, 32000}, {true, 16000}} {
		srv, _, _ := newEvse(t, evse.FeatureChargingPreferences)
		if c.set {
			b.ok(srv.SetUserMaximumChargeCurrent(ctx, 16000))
		}
		b.ok(srv.SetCircuitCapacity(ctx, 32000))
		b.ok(srv.SetCircuitCapacity(ctx, 20000)) // the first capacity alone is the default
		if got := srv.UserMaximumChargeCurrent(); got != c.want {
			t.Errorf("UserMaximumChargeCurrent %d, want %d (set by the user: %v)", got, c.want, c.set)
		}
	}
}
