// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2025 Project CHIP Authors, Copyright 2018 Nest Labs, Inc, Apache-2.0.

package node_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	thermostatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	tsdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/valve"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
	"thingfabric.dev/go-fabric/tlv"
)

// timedValve is a valve StateSource that is open with a known remaining
// duration after an Open, so AutoCloseTime is served.
type timedValve struct{}

func (timedValve) CurrentState(context.Context) (valvedef.ValveStateEnum, bool) {
	return valvedef.ValveStateOpen, true
}

func (timedValve) TargetState(context.Context) (valvedef.ValveStateEnum, bool) {
	return valvedef.ValveStateOpen, true
}
func (timedValve) OpenDuration(context.Context) (uint32, bool)        { return 600, true }
func (timedValve) RemainingDuration(context.Context) (uint32, bool)   { return 600, true }
func (timedValve) DefaultOpenDuration(context.Context) (uint32, bool) { return 600, true }
func (timedValve) SetDefaultOpenDuration(context.Context, *uint32) error {
	return nil
}
func (timedValve) Open(context.Context, valvedef.OpenRequest) error { return nil }
func (timedValve) Close(context.Context) error                      { return nil }

// TestOneMatterTimePerNode (#428): the node hands the root
// TimeSynchronization's UTC to the Valve's AutoCloseTime as its endpoint
// joins the topology, so a controller reads one time from the node —
// connectedhomeip's servers read the one system clock SetUTCTime sets
// (SystemClock.cpp:284-306, TimeSynchronizationCluster.cpp:858-875 at
// 043d5633). While the node has no time (its host clock is no source) an
// Open leaves AutoCloseTime null; SetUTCTime moves the root's UTCTime, and
// the AutoCloseTime follows it, not the host clock — twice; the opening
// made before the time arrived gets its AutoCloseTime without a new Open,
// and it moves again with the second SetUTCTime. The Thermostat's
// suggestions are on the host clock instead
// ([TestThermostatSuggestionsOnTheHostClock]).
func TestOneMatterTimePerNode(t *testing.T) {
	t.Parallel()
	rows := surface.NewExtensions(append([]string{"BD-chip-TimeSynchronization-Features"}, valve.Ahead.IDs()...)...)
	waterValve, err := device.NewWaterValve(context.Background(), device.Options{StableKey: device.StringKey("valve"), Name: "Valve", Surface: surface.Policies{Version: surface.Matter16, Extensions: rows}},
		valvedef.Declare{Features: valvedef.FeatureTimeSync, StateSource: timedValve{}})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clock.System{}})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{waterValve},
		Configure: func(cfg *node.Config) {
			cfg.TimeSynchronization = node.TimeSynchronizationFeatures{
				PlatformTime: func() (tsdef.TimeSourceEnum, tsdef.GranularityEnum) {
					return tsdef.TimeSourceNone, tsdef.GranularityNoTimeGranularity
				},
			}
			cfg.Surface.Extensions = rows
		},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	valveEP, _ := waterValve.EndpointNumber()

	autoClose := func() tlv.Element {
		t.Helper()
		v, err := fabrictest.Read(ctx, pair, client.AttributeAt(valveEP, valvedef.ClusterID, valvedef.AttrAutoCloseTime))
		if err != nil {
			t.Fatal(err)
		}
		return v.Value.El
	}
	autoCloseAfterOpen := func() tlv.Element {
		t.Helper()
		res, err := fabrictest.Invoke(ctx, pair, valveEP, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 600}})
		if err != nil || res.Status != contract.StatusSuccess {
			t.Fatalf("Open: %+v %v", res, err)
		}
		return autoClose()
	}
	setUTC := func(at time.Time) {
		t.Helper()
		res, err := fabrictest.Invoke(ctx, pair, 0, tsdef.SetUtcTimeRequest{UtcTime: uint64(at.UnixMicro() - 946684800_000_000), Granularity: tsdef.GranularityMillisecondsGranularity}) //nolint:gosec // after the epoch
		if err != nil || res.Status != contract.StatusSuccess {
			t.Fatalf("SetUTCTime: %+v %v", res, err)
		}
	}
	near := func(epochS uint64, at time.Time) bool {
		d := int64(epochS) - (at.Unix() - 946684800) //nolint:gosec // epoch seconds of this century
		return d > -60 && d < 60
	}

	// No time: UTCTime null, AutoCloseTime null.
	if v, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, tsdef.ClusterID, tsdef.AttrUtcTime)); err != nil || v.Value.El.Type != tlv.TypeNull {
		t.Fatalf("UTCTime before SetUTCTime %+v %v, want null", v.Value, err)
	}
	if el := autoCloseAfterOpen(); el.Type != tlv.TypeNull {
		t.Errorf("AutoCloseTime without the node's time %+v, want null", el)
	}

	for i, at := range []time.Time{time.Now().Add(30 * 24 * time.Hour), time.Now().Add(60 * 24 * time.Hour)} {
		setUTC(at)
		v, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, tsdef.ClusterID, tsdef.AttrUtcTime))
		if err != nil || !near(v.Value.El.Uint/1_000_000, at) {
			t.Fatalf("#%d: UTCTime %+v %v, want about %v", i, v.Value, err, at)
		}
		// The opening still counting down takes the moved time without a
		// new Open: once the time arrives (#0), and as it moves (#1) —
		// as chip's all-clusters-app calls UpdateAutoCloseTime from
		// UTCTimeAvailabilityChanged (ValveControlDelegate.cpp:70-73).
		if err := site.Eventually(ctx, "AutoCloseTime follows the node's UTC", func() bool {
			el := autoClose()
			return el.Type != tlv.TypeNull && near(el.Uint/1_000_000, at.Add(600*time.Second))
		}); err != nil {
			t.Errorf("#%d: AutoCloseTime %+v without a new Open, want the node's UTC %v plus 600 s", i, autoClose(), at)
		}
		if el := autoCloseAfterOpen(); el.Type == tlv.TypeNull || !near(el.Uint/1_000_000, at.Add(600*time.Second)) {
			t.Errorf("#%d: AutoCloseTime %+v, want the node's UTC %v plus 600 s", i, el, at)
		}
	}
}

// TestThermostatSuggestionsOnTheHostClock: the Thermostat's suggestions
// read no TimeSynchronization cluster — matter.js trusts the host clock
// from 2025 on (EARLIEST_SYNCHRONIZED_TIME_MS, ThermostatServer.ts:67 at
// 2fc8945be; hasSynchronizedTime, :689-691; its
// ThermostatSuggestionsTest.ts "uses the host clock also
// when a TimeSynchronization cluster on the node has no UTCTime"). On a
// commissioned node whose UTCTime is null a suggestion is accepted, current
// and effective at the host clock; a SetUTCTime 30 days ahead leaves it
// current and effective where it was.
func TestThermostatSuggestionsOnTheHostClock(t *testing.T) {
	t.Parallel()
	rows := surface.NewExtensions("BD-chip-TimeSynchronization-Features")
	handle := []byte("Home")
	heat := int16(2100)
	count := uint8(1)
	types := []thermostatdef.PresetTypeStruct{{PresetScenario: thermostatdef.PresetScenarioOccupied, NumberOfPresets: 1}}
	presets := []thermostatdef.PresetStruct{{PresetHandle: spec.ValueOf(handle), PresetScenario: thermostatdef.PresetScenarioOccupied, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(true)}}
	thermostat, err := device.NewThermostat(context.Background(), device.Options{StableKey: device.StringKey("thermostat"), Name: "Thermostat", Surface: surface.Policies{Version: surface.Matter16, Extensions: rows}},
		thermostatdef.Declare{
			Features: thermostatdef.FeatureHeating | thermostatdef.FeaturePresets | thermostatdef.FeatureThermostatSuggestions,
			Initial:  thermostatdef.Patch{NumberOfPresets: &count, PresetTypes: &types, Presets: &presets},
		})
	if err != nil {
		t.Fatal(err)
	}
	site := fabrictest.NewSite(t, fabrictest.Options{Clock: clock.System{}})
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{
		Bridged: []node.Endpoint{thermostat},
		Configure: func(cfg *node.Config) {
			cfg.TimeSynchronization = node.TimeSynchronizationFeatures{
				PlatformTime: func() (tsdef.TimeSourceEnum, tsdef.GranularityEnum) {
					return tsdef.TimeSourceNone, tsdef.GranularityNoTimeGranularity
				},
			}
			cfg.Surface.Extensions = rows
		},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tstatEP, _ := thermostat.EndpointNumber()
	near := func(epochS uint64, at time.Time) bool {
		d := int64(epochS) - (at.Unix() - 946684800) //nolint:gosec // epoch seconds of this century
		return d > -60 && d < 60
	}
	wantCurrent := func(when string, at time.Time) {
		t.Helper()
		values, err := fabrictest.ReadCluster(ctx, pair, tstatEP, thermostatdef.ClusterID)
		if err != nil {
			t.Fatal(err)
		}
		state, _ := thermostatdef.StateFrom(values)
		if len(state.ThermostatSuggestions) != 1 || !near(uint64(state.ThermostatSuggestions[0].EffectiveTime), at) {
			t.Errorf("%s: ThermostatSuggestions %+v, want one effective at the host clock %v", when, state.ThermostatSuggestions, at)
		}
		if cur := state.CurrentThermostatSuggestion; len(state.ThermostatSuggestions) == 1 && (cur == nil || cur.UniqueId != state.ThermostatSuggestions[0].UniqueId) {
			t.Errorf("%s: CurrentThermostatSuggestion %+v, want the one entry", when, cur)
		}
	}

	if v, err := fabrictest.Read(ctx, pair, client.AttributeAt(0, tsdef.ClusterID, tsdef.AttrUtcTime)); err != nil || v.Value.El.Type != tlv.TypeNull {
		t.Fatalf("UTCTime %+v %v, want null", v.Value, err)
	}
	added := time.Now()
	res, err := fabrictest.Invoke(ctx, pair, tstatEP, thermostatdef.AddThermostatSuggestionRequest{PresetHandle: handle, EffectiveTime: spec.Nullable[uint32]{Null: true}, ExpirationInMinutes: 30})
	if err != nil || res.Status != contract.StatusSuccess {
		t.Fatalf("a suggestion while UTCTime is null: %+v %v, want SUCCESS", res, err)
	}
	wantCurrent("UTCTime null", added)

	later := time.Now().Add(30 * 24 * time.Hour)
	res, err = fabrictest.Invoke(ctx, pair, 0, tsdef.SetUtcTimeRequest{UtcTime: uint64(later.UnixMicro() - 946684800_000_000), Granularity: tsdef.GranularityMillisecondsGranularity}) //nolint:gosec // after the epoch
	if err != nil || res.Status != contract.StatusSuccess {
		t.Fatalf("SetUTCTime: %+v %v", res, err)
	}
	wantCurrent("after SetUTCTime", added)
}

// TestTimeSyncValveNeedsTheNodesTime: a Valve with TimeSync on a node with
// TimeSynchronization off is refused at the Aggregator's Add and Replace —
// before Start as after it, naming its endpoint and cluster — and never
// joins the set, so the next change goes through: the node's fail-closed
// form of connectedhomeip's Startup, which refuses TS without a time
// tracker (ValveConfigurationAndControlCluster.cpp:46-50 at 043d5633). A
// valve without TS and a Thermostat with TSUGGEST (on the host clock, not
// the node's time) are served without the time.
func TestTimeSyncValveNeedsTheNodesTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rows := surface.NewExtensions(valve.Ahead.IDs()...)
	newValve := func(key string, features valvedef.Feature) node.Endpoint {
		t.Helper()
		v, err := device.NewWaterValve(context.Background(), device.Options{StableKey: device.StringKey(key), Name: key, Surface: surface.Policies{Version: surface.Matter16, Extensions: rows}},
			valvedef.Declare{Features: features, StateSource: timedValve{}})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db")))
	cfg.TimeSynchronization = node.TimeSynchronizationOff{}
	cfg.Surface.Extensions = rows
	n := newNode(t, cfg)
	keys := func() []string {
		eps := n.Aggregator().Endpoints()
		out := make([]string, 0, len(eps))
		for _, ep := range eps {
			out = append(out, endpoint.RenderSourceKey(ep.Spec().StableKey))
		}
		return out
	}
	refused := func(when, key string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: the TS valve %q was taken, want the refusal", when, key)
		}
		for _, want := range []string{"TimeSynchronization is off", fmt.Sprintf("endpoint %q", key), "cluster 0x0081"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want it to name %s", when, err, want)
			}
		}
		if slices.Contains(keys(), key) {
			t.Errorf("%s: the refused valve %q is in the set %v", when, key, keys())
		}
	}

	// Before Start: refused at Add; the plain valve and the TSUGGEST
	// thermostat after it are taken.
	refused("Add before Start", "ts-valve", n.Aggregator().Add(ctx, newValve("ts-valve", valvedef.FeatureTimeSync)))
	if err := n.Aggregator().Add(ctx, newValve("plain-valve", 0)); err != nil {
		t.Fatalf("a plain valve after the refusal: %v", err)
	}
	handle := []byte("Home")
	heat := int16(2100)
	count := uint8(1)
	types := []thermostatdef.PresetTypeStruct{{PresetScenario: thermostatdef.PresetScenarioOccupied, NumberOfPresets: 1}}
	presets := []thermostatdef.PresetStruct{{PresetHandle: spec.ValueOf(handle), PresetScenario: thermostatdef.PresetScenarioOccupied, HeatingSetpoint: &heat, BuiltIn: spec.ValueOf(true)}}
	thermostat, err := device.NewThermostat(context.Background(), device.Options{StableKey: device.StringKey("thermostat"), Name: "Thermostat", Surface: surface.Policies{Version: surface.Matter16, Extensions: rows}},
		thermostatdef.Declare{
			Features: thermostatdef.FeatureHeating | thermostatdef.FeaturePresets | thermostatdef.FeatureThermostatSuggestions,
			Initial:  thermostatdef.Patch{NumberOfPresets: &count, PresetTypes: &types, Presets: &presets},
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Aggregator().Add(ctx, thermostat); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatalf("Start with a plain valve and a TSUGGEST thermostat: %v", err)
	}

	// After Start: refused at Add and at Replace; the next Add goes through.
	refused("Add after Start", "late-ts-valve", n.Aggregator().Add(ctx, newValve("late-ts-valve", valvedef.FeatureTimeSync)))
	if err := n.Aggregator().Replace(ctx, device.StringKey("plain-valve"), newValve("plain-valve", valvedef.FeatureTimeSync)); err == nil {
		t.Error("Replace of the plain valve by a TS valve was taken, want the refusal")
	} else if !strings.Contains(err.Error(), `endpoint "plain-valve", cluster 0x0081`) {
		t.Errorf("Replace: %v, want it to name the endpoint and cluster", err)
	}
	if err := n.Aggregator().Add(ctx, newValve("second-plain-valve", 0)); err != nil {
		t.Errorf("a plain valve after the refusals: %v", err)
	}
	if got := keys(); !slices.Contains(got, "plain-valve") || !slices.Contains(got, "second-plain-valve") || !slices.Contains(got, "thermostat") {
		t.Errorf("the set %v, want plain-valve, second-plain-valve and thermostat", got)
	}
}

// TestMatterTimeWatchEndsAtStop: after Node.Stop an adoption of a time —
// a late NTP answer, here SetUTCTime on the root server — reaches no
// participant: the stopped node's valve keeps its AutoCloseTime.
func TestMatterTimeWatchEndsAtStop(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	rows := surface.NewExtensions(append([]string{"BD-chip-TimeSynchronization-Features"}, valve.Ahead.IDs()...)...)
	v, err := device.NewWaterValve(context.Background(), device.Options{StableKey: device.StringKey("valve"), Name: "valve", Surface: surface.Policies{Version: surface.Matter16, Extensions: rows}},
		valvedef.Declare{Features: valvedef.FeatureTimeSync, StateSource: timedValve{}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "n.db")))
	cfg.Surface.Extensions = rows
	n := newNode(t, cfg)
	if err := n.Aggregator().Add(ctx, v); err != nil {
		t.Fatal(err)
	}
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	srv := v.Server(valvedef.ClusterID)
	if _, err := srv.MatterInvoke(ctx, valvedef.CmdOpen, valvedef.OpenRequest{OpenDuration: &spec.Nullable[uint32]{Value: 600}}); err != nil {
		t.Fatal(err)
	}
	before, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime)
	if before == nil {
		t.Fatal("no AutoCloseTime on the node's time")
	}
	ts := n.Root().TimeSynchronization
	if err := n.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(30 * 24 * time.Hour)
	if _, err := ts.MatterInvoke(ctx, tsdef.CmdSetUtcTime, tsdef.SetUtcTimeRequest{
		UtcTime: uint64(at.UnixMicro() - 946684800_000_000), Granularity: tsdef.GranularityMillisecondsGranularity, //nolint:gosec // after the epoch
	}); err != nil {
		t.Fatal(err)
	}
	if after, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), valvedef.AttrAutoCloseTime); after != before {
		t.Errorf("AutoCloseTime %v after an adoption past Stop, want %v unchanged", after, before)
	}
}
