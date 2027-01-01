// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	demdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	evsedef "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	evsemodedef "thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// energyStore is a store that can refuse every setting.
type energyStore struct {
	*memstore.Store
	refuses atomic.Bool
}

func (s *energyStore) SetSetting(ctx context.Context, key store.SettingKey, value string) error {
	if s.refuses.Load() {
		return errors.New("the store takes no write")
	}
	return s.Store.SetSetting(ctx, key, value)
}

// energyRig is a node serving one energy device on a fake clock, and its store.
type energyRig struct {
	t     *testing.T
	build func(t *testing.T) node.Endpoint
	clk   *clocktest.Fake
	st    *energyStore
	eps   endpoint.Store
	n     *node.Node
}

func newEnergyRig(t *testing.T, build func(t *testing.T) node.Endpoint) *energyRig {
	t.Helper()
	r := &energyRig{
		t: t, build: build, st: &energyStore{Store: memstore.New()}, eps: epmem.New(),
		clk: clocktest.New(time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)),
	}
	r.start()
	return r
}

func (r *energyRig) start() {
	r.t.Helper()
	cfg := minimalConfig(nil)
	cfg.Clock = r.clk
	cfg.Store = node.StorePorts{Credentials: r.st, Endpoints: r.eps}
	r.n = newNode(r.t, cfg)
	if err := r.n.Aggregator().Add(r.t.Context(), r.build(r.t)); err != nil {
		r.t.Fatal(err)
	}
	if err := r.n.Start(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *energyRig) stop() {
	r.t.Helper()
	if err := r.n.Stop(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// restart is the process ending and coming back after downtime, with the device
// declared anew.
func (r *energyRig) restart(downtime time.Duration) {
	r.t.Helper()
	r.stop()
	r.clk.Advance(downtime)
	r.start()
}

func (r *energyRig) replace() {
	r.t.Helper()
	if err := r.n.Aggregator().Replace(r.t.Context(), endpoint.StringKey(timedKey), r.build(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *energyRig) server(cluster datatype.ClusterID) contract.ClusterServer {
	r.t.Helper()
	ep, ok := endpointOf(r.t, r.n, timedKey)
	if !ok {
		r.t.Fatal("the device is not served")
	}
	return nvServer(r.t, r.n, ep, cluster).(contract.ClusterServer)
}

func (r *energyRig) evse() *energy.EvseServer {
	return r.server(evsedef.ClusterID).(*energy.EvseServer)
}

func (r *energyRig) dem() *energy.DeviceEnergyManagementServer {
	return r.server(demdef.ClusterID).(*energy.DeviceEnergyManagementServer)
}

func (r *energyRig) invoke(srv contract.ClusterServer, cmd datatype.CommandID, fields any) {
	r.t.Helper()
	ctx := contract.WithSubject(r.t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	if _, err := srv.MatterInvoke(ctx, cmd, fields); err != nil {
		r.t.Fatal(err)
	}
}

// in is the epoch-s d from now.
func (r *energyRig) in(d time.Duration) uint32 {
	return uint32(r.clk.Now().Add(d).Unix() - 946684800) //nolint:gosec // after 2000
}

func buildEvse(t *testing.T) node.Endpoint {
	t.Helper()
	modes := []evsemodedef.ModeOptionStruct{
		{Label: "Manual", Mode: 0, ModeTags: []evsemodedef.ModeTagStruct{{Value: evsemodedef.ModeTagManual}}},
		{Label: "Quick", Mode: 1, ModeTags: []evsemodedef.ModeTagStruct{{Value: evsemodedef.ModeTagTimeOfUse}}},
	}
	d, err := device.NewEnergyEvse(t.Context(), timedOptions(),
		evsedef.Declare{
			Features: evsedef.FeatureV2X | evsedef.FeatureChargingPreferences, Initial: evsedef.Patch{UserMaximumChargeCurrent: new(int64(32000))},
		},
		evsemodedef.Declare{Initial: evsemodedef.Patch{SupportedModes: &modes}})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestEvseEnableSurvivesARestart: what EnableCharging allowed is allowed after a
// restart, until the instant the command gave.
func TestEvseEnableSurvivesARestart(t *testing.T) {
	t.Parallel()
	r := newEnergyRig(t, buildEvse)
	until := r.in(2 * time.Hour)
	r.invoke(r.evse(), evsedef.CmdEnableCharging, evsedef.EnableChargingRequest{
		ChargingEnabledUntil: spec.ValueOf(until), MinimumChargeCurrent: 6000, MaximumChargeCurrent: 16000,
	})
	r.restart(time.Hour)
	if got := r.evse().SupplyState(); got != evsedef.SupplyStateChargingEnabled {
		t.Errorf("SupplyState %v after the restart, want ChargingEnabled", got)
	}
	if got, _ := r.evse().MatterRead(t.Context(), evsedef.AttrChargingEnabledUntil); got != until {
		t.Errorf("ChargingEnabledUntil %v after the restart, want %d", got, until)
	}
	r.clk.Advance(time.Hour + time.Second)
	r.until("the instant to disable", func() bool { return r.evse().SupplyState() == evsedef.SupplyStateDisabled })
}

func (r *energyRig) until(what string, cond func() bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); r.clk.Yield() {
		if time.Now().After(end) {
			r.t.Fatalf("waited for %s", what)
		}
	}
}

// TestEvseEnableAcrossARun: what the commands allowed also outlives a replacement in
// the running node, a store that refuses writes meanwhile, and a start without a
// valid clock, where a discharge waits for the clock. A Disable is as lasting.
func TestEvseEnableAcrossARun(t *testing.T) {
	t.Parallel()
	r := newEnergyRig(t, buildEvse)
	until := spec.ValueOf(r.in(48 * time.Hour))
	discharge := evsedef.EnableDischargingRequest{DischargingEnabledUntil: until, MaximumDischargeCurrent: 10000}
	want := func(what string, supply evsedef.SupplyStateEnum) {
		t.Helper()
		if got := r.evse().SupplyState(); got != supply {
			t.Errorf("%s: SupplyState %v, want %v", what, got, supply)
		}
	}
	r.st.refuses.Store(true)
	r.invoke(r.evse(), evsedef.CmdEnableDischarging, discharge)
	r.replace()
	want("replaced", evsedef.SupplyStateDischargingEnabled)
	r.st.refuses.Store(false)
	r.restart(time.Hour)
	want("restarted", evsedef.SupplyStateDischargingEnabled)

	now := r.clk.Now()
	r.stop()
	r.clk = clocktest.New(time.Unix(0, 0))
	r.start()
	want("without a clock", evsedef.SupplyStateDisabled)
	r.clk.StepWall(now.Sub(r.clk.Now()))
	r.clk.Advance(time.Minute)
	r.until("the discharge to go on", func() bool { return r.evse().SupplyState() == evsedef.SupplyStateDischargingEnabled })

	r.invoke(r.evse(), evsedef.CmdDisable, nil)
	r.replace()
	want("disabled and replaced", evsedef.SupplyStateDisabled)
	r.restart(time.Hour)
	want("disabled and restarted", evsedef.SupplyStateDisabled)
}

// TestEvseValuesOfARefusingStore: a value the store did not take yet is the one the
// next server of the place gets, not the older one the store still has.
func TestEvseValuesOfARefusingStore(t *testing.T) {
	t.Parallel()
	r := newEnergyRig(t, buildEvse)
	limit := func(mA int64) {
		t.Helper()
		if err := r.evse().SetAttributes(t.Context(), evsedef.Patch{UserMaximumChargeCurrent: &mA}); err != nil {
			t.Fatal(err)
		}
	}
	limit(15000)
	r.st.refuses.Store(true)
	limit(18000)
	r.replace()
	if got, _ := r.evse().MatterRead(t.Context(), evsedef.AttrUserMaximumChargeCurrent); got != int64(18000) {
		t.Errorf("UserMaximumChargeCurrent %v after the replacement, want 18000", got)
	}
	r.st.refuses.Store(false)
	r.restart(0)
	if got, _ := r.evse().MatterRead(t.Context(), evsedef.AttrUserMaximumChargeCurrent); got != int64(18000) {
		t.Errorf("UserMaximumChargeCurrent %v after the restart, want 18000", got)
	}
}

// remove takes the device out of the topology, and add declares it anew.
func (r *energyRig) remove() {
	r.t.Helper()
	if err := r.n.Aggregator().Remove(r.t.Context(), endpoint.StringKey(timedKey)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *energyRig) add() {
	r.t.Helper()
	if err := r.n.Aggregator().Add(r.t.Context(), r.build(r.t)); err != nil {
		r.t.Fatal(err)
	}
}

// TestEvseTargetsOfTheNode: the charging targets outlive a restart, a replacement and a
// removal, which ends what was enabled; a charger that was forgotten has none. A store
// that refuses the write fails no command and gets the targets later.
func TestEvseTargetsOfTheNode(t *testing.T) {
	t.Parallel()
	r := newEnergyRig(t, buildEvse)
	want := func(what string, targets int, supply evsedef.SupplyStateEnum) {
		t.Helper()
		if got := len(r.evse().Targets()); got != targets {
			t.Errorf("%s: %d schedules, want %d", what, got, targets)
		}
		if got := r.evse().SupplyState(); got != supply {
			t.Errorf("%s: SupplyState %v, want %v", what, got, supply)
		}
	}
	r.st.refuses.Store(true)
	r.invoke(r.evse(), evsedef.CmdSetTargets, evsedef.SetTargetsRequest{ChargingTargetSchedules: []evsedef.ChargingTargetScheduleStruct{{
		DayOfWeekForSequence: 0x02, ChargingTargets: []evsedef.ChargingTargetStruct{{TargetTimeMinutesPastMidnight: 420, AddedEnergy: new(int64(5000))}},
	}}})
	r.invoke(r.evse(), evsedef.CmdEnableCharging, evsedef.EnableChargingRequest{
		ChargingEnabledUntil: spec.ValueOf(r.in(48 * time.Hour)), MinimumChargeCurrent: 6000, MaximumChargeCurrent: 16000,
	})
	r.replace()
	want("replaced", 1, evsedef.SupplyStateChargingEnabled)
	r.st.refuses.Store(false)
	r.restart(time.Hour)
	want("restarted", 1, evsedef.SupplyStateChargingEnabled)

	r.remove()
	r.add()
	want("removed and added", 1, evsedef.SupplyStateDisabled)
	r.remove()
	r.restart(time.Hour)
	want("removed, and added after a restart", 1, evsedef.SupplyStateDisabled)

	if err := r.n.Aggregator().Forget(t.Context(), endpoint.StringKey(timedKey)); err != nil {
		t.Fatal(err)
	}
	r.add()
	want("forgotten", 0, evsedef.SupplyStateDisabled)
	r.restart(time.Hour)
	want("forgotten, after a restart", 0, evsedef.SupplyStateDisabled)
}
