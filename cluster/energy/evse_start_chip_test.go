// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2024 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// keptEvse is a charger of 32 A whose node may have no time.
type keptEvse struct {
	*energy.EvseServer
	t     *testing.T
	clk   *clocktest.Fake
	timed bool
	host  *evseHost
	ev    *energyEvents
	told  []string // the kept states it told
}

func newKeptEvse(t *testing.T, clk *clocktest.Fake, timed bool) *keptEvse {
	t.Helper()
	k := &keptEvse{t: t, clk: clk, timed: timed, host: &evseHost{}, ev: &energyEvents{}}
	srv, err := energy.NewEnergyEvse(energy.EvseConfig{
		Version: versiontest.Profile(), Features: evse.FeatureChargingPreferences | evse.FeatureV2X, UserMaximumChargeCurrent: true, StartDiagnostics: true,
		Host: k.host, Clock: clk,
	})
	if err != nil {
		t.Fatal(err)
	}
	k.EvseServer, k.host.srv = srv, srv
	srv.AttachMatterTime(func() (uint32, bool) { return demEpoch(clk.Now()), k.timed })
	keptOf(srv).OnChange(func(context.Context) { k.told = append(k.told, keptOf(srv).Value()) })
	t.Cleanup(srv.Close)
	return k
}

// serve is what the bridge does with a server it starts to serve.
func (k *keptEvse) serve() {
	k.t.Helper()
	k.SetMatterEventEmitter(k.ev)
	k.SetEndpoint(2)
	if err := k.MatterStart(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
	for _, set := range []func(context.Context, int64) error{k.SetMaxHardwareChargeCurrent, k.SetMaxHardwareDischargeCurrent, k.SetCircuitCapacity, k.SetCableAssemblyLimit} {
		if err := set(k.t.Context(), 32000); err != nil {
			k.t.Fatal(err)
		}
	}
}

func (k *keptEvse) enable(charge, discharge *uint32) {
	k.t.Helper()
	if charge != nil {
		k.invoke(evse.CmdEnableCharging, evse.EnableChargingRequest{ChargingEnabledUntil: until(*charge), MinimumChargeCurrent: 7000, MaximumChargeCurrent: 16000})
	}
	if discharge != nil {
		k.invoke(evse.CmdEnableDischarging, evse.EnableDischargingRequest{DischargingEnabledUntil: until(*discharge), MaximumDischargeCurrent: 10000})
	}
}

// forever is an enable without an instant.
const forever = ^uint32(0)

func until(at uint32) spec.Nullable[uint32] {
	if at == forever {
		return spec.NullOf[uint32]()
	}
	return spec.ValueOf(at)
}

func (k *keptEvse) invoke(cmd datatype.CommandID, fields any) {
	k.t.Helper()
	if err := demInvoke(k.EvseServer, cmd, fields); err != nil {
		k.t.Fatal(err)
	}
}

func (k *keptEvse) value(id datatype.AttributeID) any {
	v, _ := k.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
	return v
}

func (k *keptEvse) want(what string, supply evse.SupplyStateEnum, charge, discharge int64) {
	k.t.Helper()
	if got := k.SupplyState(); got != supply {
		k.t.Errorf("%s: SupplyState %v, want %v", what, got, supply)
	}
	if got := k.MaximumChargeCurrent(); got != charge {
		k.t.Errorf("%s: MaximumChargeCurrent %d, want %d", what, got, charge)
	}
	if got := k.MaximumDischargeCurrent(); got != discharge {
		k.t.Errorf("%s: MaximumDischargeCurrent %d, want %d", what, got, discharge)
	}
}

func evseClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC))
}

// TestEvseStart holds what connectedhomeip's charger starts with
// (examples/evse-app/evse-common/src/EnergyEvseManager.cpp:30-45,
// and LoadPersistentValues, :67-111, :154-178, at 043d5633): SupplyState follows from
// the two instants, one that passed is cleared with its currents. Without a time a
// charge goes on as there; a discharge with an instant waits for the time here.
func TestEvseStart(t *testing.T) {
	t.Parallel()
	const hour, day = 3600, 24 * 3600
	never, zero, soon, later, always := (*uint32)(nil), new(uint32), new(uint32(hour)), new(uint32(day)), new(forever)
	for name, c := range map[string]struct {
		charge, discharge *uint32 // from the start of the test, 0 and forever as they are
		untimed           bool
		supply            evse.SupplyStateEnum
		current, back     int64
	}{
		"nothing allowed yet":           {never, never, false, evse.SupplyStateDisabled, 0, 0},
		"charging ahead":                {later, never, false, evse.SupplyStateChargingEnabled, 16000, 0},
		"charging without an end":       {always, never, false, evse.SupplyStateChargingEnabled, 16000, 0},
		"charging passed":               {soon, never, false, evse.SupplyStateDisabled, 0, 0},
		"discharging ahead":             {never, later, false, evse.SupplyStateDischargingEnabled, 0, 10000},
		"both ahead":                    {later, always, false, evse.SupplyStateEnabled, 16000, 10000},
		"charging passed alone":         {soon, later, false, evse.SupplyStateDischargingEnabled, 0, 10000},
		"discharging passed alone":      {later, soon, false, evse.SupplyStateChargingEnabled, 16000, 0},
		"both passed":                   {soon, soon, false, evse.SupplyStateDisabled, 0, 0},
		"charging, no time":             {soon, never, true, evse.SupplyStateChargingEnabled, 16000, 0},
		"discharging, no time":          {never, later, true, evse.SupplyStateDisabled, 0, 10000},
		"both, no time":                 {later, later, true, evse.SupplyStateChargingEnabled, 16000, 10000},
		"discharging for ever, no time": {never, always, true, evse.SupplyStateDischargingEnabled, 0, 10000},
		"disabled by 0":                 {zero, zero, true, evse.SupplyStateDisabled, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := evseClock()
			at := func(d *uint32) *uint32 {
				if d == nil || *d == 0 || *d == forever {
					return d
				}
				return new(demEpoch(clk.Now()) + *d)
			}
			before := newKeptEvse(t, clk, true)
			before.serve()
			before.enable(at(c.charge), at(c.discharge))
			kept := keptOf(before).Value()
			if len(before.told) > 0 && before.told[len(before.told)-1] != kept {
				t.Errorf("told %q last, kept %q", before.told, kept)
			}
			_ = before.MatterClose(t.Context())

			clk.Advance(2 * time.Hour)
			k := newKeptEvse(t, clk, !c.untimed)
			if err := keptOf(k).Restore(t.Context(), kept); err != nil {
				t.Fatal(err)
			}
			if got := k.SupplyState(); got != c.supply {
				t.Errorf("SupplyState %v before the server is served, want %v", got, c.supply)
			}
			if slices.Contains(k.host.changes, energy.EvseStateChanged) {
				t.Error("the host was told before the server is served")
			}
			k.serve()
			// Disabled as well: the charger went on while the process was away. Of one
			// no command spoke of nothing is known.
			told := 0
			for _, c := range k.host.changes {
				if c == energy.EvseStateChanged {
					told++
				}
			}
			if want := min(len(before.told), 1); told != want {
				t.Errorf("the host was told %d times at the start, want %d", told, want)
			}
			k.want("after the start", c.supply, c.current, c.back)
			if c.supply == evse.SupplyStateChargingEnabled || c.supply == evse.SupplyStateEnabled {
				if got := k.value(evse.AttrMinimumChargeCurrent); got != int64(7000) {
					t.Errorf("MinimumChargeCurrent %v, want the command's", got)
				}
			}
			if c.charge == soon && !c.untimed {
				if got := k.value(evse.AttrChargingEnabledUntil); got != uint32(0) {
					t.Errorf("ChargingEnabledUntil %v after it passed, want 0", got)
				}
			}
		})
	}
}

// TestEvseDischargeWaitsForTheTime: a discharge from before the start goes on with the
// first time the node has, unless its instant has passed; whether the node tells or
// the check every 30 s finds it. A command, a fault and diagnostics meanwhile hold.
func TestEvseDischargeWaitsForTheTime(t *testing.T) {
	t.Parallel()
	tell := func(k *keptEvse) { k.timed = true; k.MatterTimeChanged() }
	for name, c := range map[string]struct {
		meanwhile func(k *keptEvse)
		timed     func(k *keptEvse)
		supply    evse.SupplyStateEnum
		state     evse.StateEnum
	}{
		"told":   {nil, tell, evse.SupplyStateDischargingEnabled, evse.StateNotPluggedIn},
		"found":  {nil, func(k *keptEvse) { k.timed = true; k.clk.Advance(30 * time.Second) }, evse.SupplyStateDischargingEnabled, evse.StateNotPluggedIn},
		"passed": {nil, func(k *keptEvse) { k.clk.Advance(48 * time.Hour); tell(k) }, evse.SupplyStateDisabled, evse.StateNotPluggedIn},
		"a vehicle that asks": {func(k *keptEvse) {
			_ = k.SetHardwareState(k.t.Context(), evse.StatePluggedInDemand)
			if got := k.State(); got != evse.StatePluggedInDemand {
				k.t.Errorf("State %v while it waits, want no discharge", got)
			}
		}, tell, evse.SupplyStateDischargingEnabled, evse.StatePluggedInDischarging},
		"charging is allowed meanwhile": {func(k *keptEvse) { k.enable(new(forever), nil) }, tell, evse.SupplyStateEnabled, evse.StateNotPluggedIn},
		"discharging is allowed anew":   {func(k *keptEvse) { k.enable(nil, new(forever)) }, func(k *keptEvse) { k.clk.Advance(48 * time.Hour); tell(k) }, evse.SupplyStateDischargingEnabled, evse.StateNotPluggedIn},
		"disabled meanwhile":            {func(k *keptEvse) { k.invoke(evse.CmdDisable, nil) }, tell, evse.SupplyStateDisabled, evse.StateNotPluggedIn},
		"a fault that clears after the time": {func(k *keptEvse) { _ = k.SetFault(k.t.Context(), evse.FaultStateGroundFault) }, func(k *keptEvse) {
			tell(k)
			if got := k.SupplyState(); got != evse.SupplyStateDisabledError {
				k.t.Errorf("SupplyState %v during the fault", got)
			}
			_ = k.SetFault(k.t.Context(), evse.FaultStateNoError)
		}, evse.SupplyStateDischargingEnabled, evse.StateNotPluggedIn},
		"diagnostics that end after the time": {func(k *keptEvse) { k.invoke(evse.CmdStartDiagnostics, nil) }, func(k *keptEvse) {
			tell(k)
			if got := k.SupplyState(); got != evse.SupplyStateDisabledDiagnostics {
				k.t.Errorf("SupplyState %v during diagnostics", got)
			}
			_ = k.DiagnosticsComplete(k.t.Context())
		}, evse.SupplyStateDischargingEnabled, evse.StateNotPluggedIn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			clk := evseClock()
			before := newKeptEvse(t, clk, true)
			before.enable(nil, new(demEpoch(clk.Now())+24*3600))
			k := newKeptEvse(t, clk, false)
			if err := keptOf(k).Restore(t.Context(), keptOf(before).Value()); err != nil {
				t.Fatal(err)
			}
			k.serve()
			if keptOf(k).Value() != keptOf(before).Value() {
				t.Errorf("keeps %q while it waits, want %q", keptOf(k).Value(), keptOf(before).Value())
			}
			if c.meanwhile != nil {
				c.meanwhile(k)
			}
			c.timed(k)
			if got := k.SupplyState(); got != c.supply {
				t.Errorf("SupplyState %v, want %v", got, c.supply)
			}
			if got := k.State(); got != c.state {
				t.Errorf("State %v, want %v", got, c.state)
			}
		})
	}
}

// TestEvseChargeIsCheckedWithTheTime: a charge that went on without a time ends as
// soon as the node has one that is past its instant.
func TestEvseChargeIsCheckedWithTheTime(t *testing.T) {
	t.Parallel()
	clk := evseClock()
	before := newKeptEvse(t, clk, true)
	before.enable(new(demEpoch(clk.Now())+3600), nil)
	k := newKeptEvse(t, clk, false)
	if err := keptOf(k).Restore(t.Context(), keptOf(before).Value()); err != nil {
		t.Fatal(err)
	}
	k.serve()
	clk.Advance(2 * time.Hour)
	k.want("without a time", evse.SupplyStateChargingEnabled, 16000, 0)
	k.timed = true
	k.MatterTimeChanged()
	k.want("with one", evse.SupplyStateDisabled, 0, 0)
}

// TestEvseRestoreUnderAFault: a fault the host stated before the restore keeps the
// supply off, and its clear gives what is allowed.
func TestEvseRestoreUnderAFault(t *testing.T) {
	t.Parallel()
	before := newKeptEvse(t, evseClock(), true)
	before.enable(new(forever), nil)
	k := newKeptEvse(t, before.clk, true)
	if err := k.SetFault(t.Context(), evse.FaultStateOverTemperature); err != nil {
		t.Fatal(err)
	}
	if err := keptOf(k).Restore(t.Context(), keptOf(before).Value()); err != nil {
		t.Fatal(err)
	}
	k.serve()
	k.want("faulted", evse.SupplyStateDisabledError, 16000, 0)
	if err := k.SetFault(t.Context(), evse.FaultStateNoError); err != nil {
		t.Fatal(err)
	}
	k.want("cleared", evse.SupplyStateChargingEnabled, 16000, 0)
}

// TestEvseRestoreRefused: a state that cannot be read, or that no command could have
// left, changes nothing, and neither does one for a server a command decided on.
func TestEvseRestoreRefused(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"{", `{"charging":{"until":null,"max":-1}}`, `{"discharging":{"until":null,"min":-1}}`} {
		k := newKeptEvse(t, evseClock(), true)
		if err := keptOf(k).Restore(t.Context(), state); err == nil || k.SupplyState() != evse.SupplyStateDisabled || keptOf(k).Value() != "" {
			t.Errorf("%s: %v, SupplyState %v, keeps %q", state, err, k.SupplyState(), keptOf(k).Value())
		}
	}
	k := newKeptEvse(t, evseClock(), true)
	k.invoke(evse.CmdDisable, nil)
	if err := keptOf(k).Restore(t.Context(), `{"charging":{"until":null,"max":16000}}`); err != nil || k.SupplyState() != evse.SupplyStateDisabled {
		t.Errorf("after a Disable: %v, SupplyState %v", err, k.SupplyState())
	}
}

// TestEvseHandOver: the server in the place of another one allows what that one
// allowed, without a start's wait for the time, and what a command that reached the
// closed one allowed after that; not when a command decided on it already. Back in
// its place, the first one has what the second one left.
func TestEvseHandOver(t *testing.T) {
	t.Parallel()
	clk := evseClock()
	first, second := newKeptEvse(t, clk, false), newKeptEvse(t, clk, false)
	first.serve()
	day := demEpoch(clk.Now()) + 24*3600
	first.enable(nil, &day)
	at := &place{}
	swap := func(from, to *keptEvse) {
		_ = from.MatterClose(t.Context())
		at.hand(t.Context(), from, to)
		to.serve()
	}
	swap(first, second)
	second.want("handed over", evse.SupplyStateDischargingEnabled, 0, 10000)

	first.enable(new(forever), nil) // late
	second.want("after a late command", evse.SupplyStateEnabled, 16000, 10000)
	first.timed = true
	first.MatterTimeChanged()
	clk.Advance(48 * time.Hour)
	if got := first.SupplyState(); got != evse.SupplyStateEnabled {
		t.Errorf("the closed server went on to %v", got)
	}
	second.timed = true
	second.MatterTimeChanged()
	second.want("after the instant", evse.SupplyStateChargingEnabled, 16000, 0)

	second.invoke(evse.CmdDisable, nil)
	swap(second, first)
	first.want("back in its place", evse.SupplyStateDisabled, 0, 0)

	third := newKeptEvse(t, clk, true)
	third.enable(new(forever), nil)
	swap(first, third)
	third.want("decided already", evse.SupplyStateChargingEnabled, 16000, 0)
	at.hand(t.Context(), third, third)
	third.want("its own successor", evse.SupplyStateChargingEnabled, 16000, 0)

	// One in diagnostics stays in them.
	third.invoke(evse.CmdDisable, nil)
	third.invoke(evse.CmdStartDiagnostics, nil)
	fourth := newKeptEvse(t, clk, true)
	swap(third, fourth)
	at.hand(t.Context(), third, fourth)
	fourth.invoke(evse.CmdStartDiagnostics, nil)
	third.invoke2(evse.CmdDisable)
	if got := fourth.SupplyState(); got != evse.SupplyStateDisabledDiagnostics {
		t.Errorf("SupplyState %v, want the diagnostics to go on", got)
	}
}

// invoke2 sends cmd, whatever the answer.
func (k *keptEvse) invoke2(cmd datatype.CommandID) { _ = demInvoke(k.EvseServer, cmd, nil) }

// TestEvseRestoresItsSession: the last session's values are served after a start, the
// next session has the next number, and one that began before the restore that number
// as well. The user's limit outlives the circuit capacity the host reports.
func TestEvseRestoresItsSession(t *testing.T) {
	t.Parallel()
	last := specbase.Values{
		evse.AttrSessionId: uint32(7), evse.AttrSessionDuration: uint32(90), evse.AttrSessionEnergyCharged: int64(5),
		evse.AttrUserMaximumChargeCurrent: int64(13000),
	}
	restore := func(k *keptEvse, patch specserver.Patch) {
		t.Helper()
		if err := k.RestoreAttributes(t.Context(), patch); err != nil {
			t.Fatal(err)
		}
	}
	k := newKeptEvse(t, evseClock(), true)
	restore(k, last)
	k.serve()
	for id, want := range last {
		if got := k.value(id); got != want {
			t.Errorf("attribute 0x%04X: %v, want %v", id, got, want)
		}
	}
	if err := k.SetHardwareState(t.Context(), evse.StatePluggedInNoDemand); err != nil {
		t.Fatal(err)
	}
	if got := *k.SessionID(); got != 8 {
		t.Errorf("SessionID %d, want 8", got)
	}

	plugged := newKeptEvse(t, evseClock(), true)
	if err := plugged.SetHardwareState(t.Context(), evse.StatePluggedInNoDemand); err != nil {
		t.Fatal(err)
	}
	restore(plugged, last)
	if id, d := *plugged.SessionID(), plugged.value(evse.AttrSessionDuration); id != 8 || d != uint32(0) {
		t.Errorf("session %d of %v s, want the one that runs, 8", id, d)
	}
	restore(plugged, specbase.Values{evse.AttrSessionDuration: uint32(90)})
	if d := plugged.value(evse.AttrSessionDuration); d != uint32(0) {
		t.Errorf("SessionDuration %v of the session that runs", d)
	}

	for _, bad := range []specbase.Values{{evse.AttrSessionId: "x"}, {evse.AttrState: evse.StateFault}} {
		if err := k.RestoreAttributes(t.Context(), bad); err == nil {
			t.Errorf("%v was taken", bad)
		}
	}
}

// TestEvseLeaves: what the commands allowed ends with the device's endpoint, in a fault
// and for a command that reaches the closed server too: nobody would end it at its
// instant. Back in the topology the charger is disabled until a command enables it.
func TestEvseLeaves(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(k *keptEvse){
		"enabled": func(*keptEvse) {},
		"faulted": func(k *keptEvse) { _ = k.SetFault(k.t.Context(), evse.FaultStateGroundFault) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := newKeptEvse(t, evseClock(), true)
			k.serve()
			k.enable(new(forever), new(forever))
			before(k)
			k.told, k.host.changes = nil, nil
			_ = k.MatterClose(t.Context())
			keptOf(k).Drop(t.Context())
			_ = k.SetFault(t.Context(), evse.FaultStateNoError)
			k.want("gone", evse.SupplyStateDisabled, 0, 0)
			if !slices.Equal(k.told, []string{""}) || !slices.Contains(k.host.changes, energy.EvseStateChanged) {
				t.Errorf("told the store %q and the host %v", k.told, k.host.changes)
			}
			k.enable(new(forever), nil)
			k.want("after a late command", evse.SupplyStateDisabled, 0, 0)
			if got := keptOf(k).Value(); got != "" {
				t.Errorf("keeps %q", got)
			}
			k.serve()
			k.want("back", evse.SupplyStateDisabled, 0, 0)
			k.enable(new(forever), nil)
			k.want("enabled anew", evse.SupplyStateChargingEnabled, 16000, 0)
		})
	}
}

// foreignSession is the kept state of a host's own server.
type foreignSession struct {
	contract.KeptState
	restored []string
}

func (f *foreignSession) Restore(_ context.Context, value string) error {
	f.restored = append(f.restored, value)
	return nil
}

// TestEvseHandsOverToAnotherServer: a server of the host's own in the charger's place
// is given what a start would find, and nothing of a charger no command spoke to.
func TestEvseHandsOverToAnotherServer(t *testing.T) {
	t.Parallel()
	next := &foreignSession{}
	successor := func() (contract.KeptState, bool) { return next, true }
	k := newKeptEvse(t, evseClock(), true)
	k.serve()
	_ = k.MatterClose(t.Context())
	keptOf(k).HandOver(t.Context(), successor)
	if len(next.restored) != 0 {
		t.Errorf("given %q of a charger never enabled", next.restored)
	}
	k.serve()
	k.enable(new(forever), nil)
	value := keptOf(k).Value()
	_ = k.MatterClose(t.Context())
	keptOf(k).HandOver(t.Context(), successor)
	if value == "" || !slices.Equal(next.restored, []string{value}) {
		t.Errorf("given %q, want %q", next.restored, value)
	}
}

// targetsOf is a schedule of one target a day on the days.
func targetsOf(days evse.TargetDayOfWeekBitmap, added int64) []evse.ChargingTargetScheduleStruct {
	return []evse.ChargingTargetScheduleStruct{{DayOfWeekForSequence: days, ChargingTargets: []evse.ChargingTargetStruct{{TargetTimeMinutesPastMidnight: 420, AddedEnergy: &added}}}}
}

func (k *keptEvse) plan(targets []evse.ChargingTargetScheduleStruct) {
	k.t.Helper()
	k.invoke(evse.CmdSetTargets, evse.SetTargetsRequest{ChargingTargetSchedules: targets})
}

func (k *keptEvse) wantTargets(what string, want []evse.ChargingTargetScheduleStruct, told bool) {
	k.t.Helper()
	if got := k.Targets(); !reflect.DeepEqual(got, want) {
		k.t.Errorf("%s: targets %+v, want %+v", what, got, want)
	}
	if got := slices.Contains(k.host.changes, energy.EvseChargingPreferencesChanged); got != told {
		k.t.Errorf("%s: the host was told of the targets: %v", what, got)
	}
	k.host.changes = nil
}

// TestEvseTargetsAreKept: the schedules outlive the server as what the commands
// allowed does, and a removal besides: they are the user's wish, and end nothing.
func TestEvseTargetsAreKept(t *testing.T) {
	t.Parallel()
	none := []evse.ChargingTargetScheduleStruct{}
	weekend, monday := targetsOf(0x41, 5000), targetsOf(0x02, 7000)
	clk := evseClock()
	set := func() *keptEvse {
		k := newKeptEvse(t, clk, true)
		k.serve()
		k.plan(weekend)
		if kept := keptOf(k).Value(); !slices.Equal(k.told, []string{kept}) || kept == "" {
			t.Errorf("told %q, keeps %q", k.told, kept)
		}
		k.host.changes = nil
		return k
	}
	t.Run("start", func(t *testing.T) {
		t.Parallel()
		before, k := set(), newKeptEvse(t, clk, true)
		if err := keptOf(k).Restore(t.Context(), keptOf(before).Value()); err != nil {
			t.Fatal(err)
		}
		k.serve()
		if slices.Contains(k.host.changes, energy.EvseStateChanged) {
			t.Error("the host was told of a supply no command spoke of")
		}
		k.wantTargets("after the start", weekend, true)
		if got := keptOf(k).Value(); got != keptOf(before).Value() {
			t.Errorf("keeps %q", got)
		}
	})
	t.Run("a command came first", func(t *testing.T) {
		t.Parallel()
		before, k := set(), newKeptEvse(t, clk, true)
		k.plan(monday)
		if err := keptOf(k).Restore(t.Context(), keptOf(before).Value()); err != nil {
			t.Fatal(err)
		}
		k.wantTargets("its own", monday, true)
	})
	t.Run("not valid", func(t *testing.T) {
		t.Parallel()
		for _, targets := range []string{`[{"days":0}]`, `[{"days":2},{"days":3}]`, `[{"days":1,"targets":[{"minute":1440,"energy":1}]}]`, `[{"days":1,"targets":[{"minute":1}]}]`, `[{"days":300}]`, `{"monday":1}`} {
			k := newKeptEvse(t, clk, true)
			if err := keptOf(k).Restore(t.Context(), `{"charging":{"until":null,"min":7000,"max":16000},"targets":`+targets+`}`); err != nil {
				t.Fatal(err)
			}
			k.serve()
			k.want(targets, evse.SupplyStateChargingEnabled, 16000, 0)
			k.wantTargets(targets, none, false)
		}
	})
	t.Run("replacement", func(t *testing.T) {
		t.Parallel()
		at, first, second := &place{}, set(), newKeptEvse(t, clk, true)
		swap := func(from, to *keptEvse) {
			_ = from.MatterClose(t.Context())
			at.hand(t.Context(), from, to)
			to.serve()
		}
		swap(first, second)
		second.wantTargets("handed over", weekend, true)
		first.plan(monday) // late
		second.wantTargets("after a late command", first.Targets(), true)
		first.enable(new(forever), nil)
		second.wantTargets("after a late command of another kind", first.Targets(), false)
		second.invoke(evse.CmdClearTargets, nil)
		second.wantTargets("cleared", none, true)
		first.host.changes = nil
		swap(second, first)
		first.wantTargets("back in its place", none, true)
	})
	t.Run("removal", func(t *testing.T) {
		t.Parallel()
		k := set()
		k.enable(new(forever), nil)
		k.host.changes = nil
		_ = k.MatterClose(t.Context())
		leave(t.Context(), k)
		k.want("gone", evse.SupplyStateDisabled, 0, 0)
		k.wantTargets("gone", weekend, false)
		if keptOf(k).Value() == "" {
			t.Error("the targets are not stored any more")
		}
		keptOf(k).Drop(t.Context())
		k.wantTargets("forgotten", none, true)
		if got := keptOf(k).Value(); got != "" {
			t.Errorf("keeps %q", got)
		}
	})
}
