// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2026 Project CHIP Authors, Apache-2.0.

package alarmbase_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/alarmbase"
	dwa "thingfabric.dev/go-fabric/cluster/spec/dishwasheralarm"
	rfa "thingfabric.dev/go-fabric/cluster/spec/refrigeratoralarm"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	tma "thingfabric.dev/go-fabric/cluster/spec/temperaturealarm"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// emitter records the events a server emits.
type emitter struct{ events []emitted }

type emitted struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

func (e *emitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	e.events = append(e.events, emitted{endpoint, cluster, event, data, priority})
}

// delegate records the commands it was asked about; err refuses them.
type delegate struct {
	resets, masks []uint32
	err           error
}

func (d *delegate) ResetAlarms(_ context.Context, alarms uint32) error {
	d.resets = append(d.resets, alarms)
	return d.err
}

func (d *delegate) ModifyEnabledAlarms(_ context.Context, mask uint32) error {
	d.masks = append(d.masks, mask)
	return d.err
}

const (
	inflow = uint32(dwa.AlarmInflowError)
	drain  = uint32(dwa.AlarmDrainError)
	door   = uint32(dwa.AlarmDoorError)
)

func newDishwasher(t *testing.T, cfg alarmbase.DishwasherAlarmConfig) (*alarmbase.Server, *emitter) {
	t.Helper()
	srv, err := alarmbase.NewDishwasherAlarm(cfg)
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(7)
	return srv, em
}

func status(t *testing.T, err error) contract.Status {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no status", err)
	}
	return sce.MatterStatusCode()
}

func TestInitialValues(t *testing.T) {
	t.Parallel()
	srv, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.FeatureReset, Supported: inflow | drain | door, Latch: drain, Mask: inflow | drain, State: drain})
	for id, want := range map[datatype.AttributeID]uint32{
		dwa.AttrSupported: inflow | drain | door,
		dwa.AttrLatch:     drain,
		dwa.AttrMask:      inflow | drain,
		dwa.AttrState:     drain,
	} {
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || v != want {
			t.Errorf("attribute %d = %v (%v), want 0x%X", id, v, ok, want)
		}
	}
	// Latch is served with Reset only.
	plain, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: inflow, Latch: inflow})
	if _, ok := plain.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.AttrLatch); ok {
		t.Error("Latch served without Reset")
	}
}

func TestConfigRefused(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]alarmbase.DishwasherAlarmConfig{
		"mask outside supported": {Version: versiontest.Profile(), Supported: inflow, Mask: drain},
		"state outside mask":     {Version: versiontest.Profile(), Supported: inflow | drain, Mask: inflow, State: drain},
		"undefined alarm bit":    {Version: versiontest.Profile(), Supported: 1 << 9},
	} {
		if _, err := alarmbase.NewDishwasherAlarm(cfg); err == nil {
			t.Errorf("%s: built", name)
		}
	}
	if _, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: tma.FeatureOverTemperature}); err == nil {
		t.Error("temperature without thresholds: built")
	}
	if _, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: tma.FeatureUnderTemperature | tma.FeatureUnderCriticalAdjustable}); err == nil {
		t.Error("temperature adjustable: built")
	}
	if _, err := alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: versiontest.Profile(), Supported: 1, Mask: 2}); err == nil {
		t.Error("refrigerator mask outside supported: built")
	}
}

// TestSetStateNotify: a State change emits Notify with the bits that
// became active and inactive, the new State and the Mask; an unchanged
// State emits nothing (AlarmBaseCluster.cpp:73-80).
func TestSetStateNotify(t *testing.T) {
	t.Parallel()
	srv, em := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: inflow | drain | door, Mask: inflow | drain | door})
	if err := srv.SetState(context.Background(), inflow|door); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetState(context.Background(), inflow|drain); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetState(context.Background(), inflow|drain); err != nil {
		t.Fatal(err)
	}
	want := []dwa.NotifyEvent{
		{Active: dwa.AlarmBitmap(inflow | door), Inactive: 0, State: dwa.AlarmBitmap(inflow | door), Mask: dwa.AlarmBitmap(inflow | drain | door)},
		{Active: dwa.AlarmBitmap(drain), Inactive: dwa.AlarmBitmap(door), State: dwa.AlarmBitmap(inflow | drain), Mask: dwa.AlarmBitmap(inflow | drain | door)},
	}
	if len(em.events) != len(want) {
		t.Fatalf("%d events, want %d: %+v", len(em.events), len(want), em.events)
	}
	for i, e := range em.events {
		if e.endpoint != 7 || e.cluster != dwa.ClusterID || e.event != dwa.EventNotify || e.priority != contract.EventPriorityInfo {
			t.Errorf("event %d addressed %+v", i, e)
		}
		if e.data != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, e.data, want[i])
		}
	}
}

func TestSetStateRefused(t *testing.T) {
	t.Parallel()
	srv, em := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: inflow | drain, Mask: inflow})
	for _, st := range []uint32{door, drain} { // outside Supported; outside Mask
		if err := srv.SetState(context.Background(), st); !errors.Is(err, alarmbase.ErrNotSupported) {
			t.Errorf("SetState(0x%X) = %v", st, err)
		}
	}
	if srv.State() != 0 || len(em.events) != 0 {
		t.Errorf("state 0x%X, events %v", srv.State(), em.events)
	}
}

// TestLatch: with Reset, an active latched alarm stays active until a
// Reset clears it (AlarmBaseCluster.cpp:67-71, :84-91).
func TestLatch(t *testing.T) {
	t.Parallel()
	d := &delegate{}
	srv, em := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.FeatureReset, Supported: inflow | drain, Latch: drain, Mask: inflow | drain, Delegate: d})
	if err := srv.SetState(context.Background(), inflow|drain); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetState(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if srv.State() != drain {
		t.Fatalf("state 0x%X after clearing, want the latched 0x%X", srv.State(), drain)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(drain)}); err != nil {
		t.Fatal(err)
	}
	if srv.State() != 0 || !slices.Equal(d.resets, []uint32{drain}) {
		t.Errorf("state 0x%X, resets %v", srv.State(), d.resets)
	}
	if n := len(em.events); n != 3 {
		t.Errorf("%d events, want 3", n)
	}
}

func TestResetStatuses(t *testing.T) {
	t.Parallel()
	d := &delegate{}
	srv, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.FeatureReset, Supported: inflow, Latch: inflow, Mask: inflow, State: inflow, Delegate: d})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	// Outside Supported: INVALID_COMMAND, the delegate is not asked.
	if _, err := srv.MatterInvoke(ctx, dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(drain)}); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("Reset outside Supported: %v", err)
	}
	// The host refuses: FAILURE, State unchanged.
	d.err = errors.New("no")
	if _, err := srv.MatterInvoke(ctx, dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(inflow)}); status(t, err) != contract.StatusFailure {
		t.Errorf("refused Reset: %v", err)
	}
	if srv.State() != inflow || len(d.resets) != 1 {
		t.Errorf("state 0x%X, resets %v", srv.State(), d.resets)
	}
	// Without Reset the command is not accepted.
	plain, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: inflow})
	if _, err := plain.MatterInvoke(ctx, dwa.CmdReset, dwa.ResetRequest{}); status(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("Reset without the feature: %v", err)
	}
}

// TestModifyEnabledAlarms: a new mask that disables an active alarm clears
// it from State, latch or not (AlarmBaseCluster.cpp:34-46, :177-190).
func TestModifyEnabledAlarms(t *testing.T) {
	t.Parallel()
	d := &delegate{}
	srv, em := newDishwasher(t, alarmbase.DishwasherAlarmConfig{
		Version:  versiontest.Profile(),
		Features: dwa.FeatureReset, Commands: []datatype.CommandID{dwa.CmdModifyEnabledAlarms}, Delegate: d,
		Supported: inflow | drain, Latch: drain, Mask: inflow | drain, State: inflow | drain,
	})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, dwa.CmdModifyEnabledAlarms, dwa.ModifyEnabledAlarmsRequest{Mask: dwa.AlarmBitmap(door)}); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("mask outside Supported: %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, dwa.CmdModifyEnabledAlarms, dwa.ModifyEnabledAlarmsRequest{Mask: dwa.AlarmBitmap(inflow)}); err != nil {
		t.Fatal(err)
	}
	if srv.Mask() != inflow || srv.State() != inflow {
		t.Errorf("mask 0x%X state 0x%X", srv.Mask(), srv.State())
	}
	if len(em.events) != 1 || em.events[0].data != (dwa.NotifyEvent{Inactive: dwa.AlarmBitmap(drain), State: dwa.AlarmBitmap(inflow), Mask: dwa.AlarmBitmap(inflow)}) {
		t.Errorf("events %+v", em.events)
	}
	d.err = errors.New("no")
	if _, err := srv.MatterInvoke(ctx, dwa.CmdModifyEnabledAlarms, dwa.ModifyEnabledAlarmsRequest{Mask: dwa.AlarmBitmap(drain)}); status(t, err) != contract.StatusFailure {
		t.Errorf("refused: %v", err)
	}
	if srv.Mask() != inflow || !slices.Equal(d.masks, []uint32{inflow, drain}) {
		t.Errorf("mask 0x%X, asked %v", srv.Mask(), d.masks)
	}
	if err := srv.SetMask(context.Background(), door); !errors.Is(err, alarmbase.ErrNotSupported) {
		t.Errorf("SetMask outside Supported: %v", err)
	}
}

func TestNilDelegateAccepts(t *testing.T) {
	t.Parallel()
	srv, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Commands: []datatype.CommandID{dwa.CmdModifyEnabledAlarms}, Supported: inflow | drain, Mask: inflow})
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdModifyEnabledAlarms, dwa.ModifyEnabledAlarmsRequest{Mask: dwa.AlarmBitmap(drain)}); err != nil {
		t.Fatal(err)
	}
	if srv.Mask() != drain {
		t.Errorf("mask 0x%X", srv.Mask())
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdModifyEnabledAlarms, "junk"); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("junk fields: %v", err)
	}
}

func TestRefrigeratorNotify(t *testing.T) {
	t.Parallel()
	open := uint32(rfa.AlarmDoorOpen)
	srv, err := alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: versiontest.Profile(), Supported: open, Mask: open})
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	if err := srv.SetState(context.Background(), open); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 || em.events[0].data != (rfa.NotifyEvent{Active: rfa.AlarmBitmap(open), State: rfa.AlarmBitmap(open), Mask: rfa.AlarmBitmap(open)}) {
		t.Errorf("events %+v", em.events)
	}
	if srv.Supported() != open || srv.Latch() != 0 {
		t.Errorf("supported 0x%X latch 0x%X", srv.Supported(), srv.Latch())
	}
}

func TestTemperatureThresholds(t *testing.T) {
	t.Parallel()
	f := tma.FeatureOverTemperature | tma.FeatureMajorThreshold
	srv, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: f, Thresholds: allThresholds})
	if err != nil {
		t.Fatal(err)
	}
	got := srv.Thresholds()
	if len(got) != 2 || got[tma.AttrCriticalOverTemperatureThreshold] != 9000 || got[tma.AttrMajorOverTemperatureThreshold] != 7000 {
		t.Errorf("thresholds %v", got)
	}
	if err := srv.SetThresholds(context.Background(), map[datatype.AttributeID]int16{tma.AttrMajorOverTemperatureThreshold: 6500}); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tma.AttrMajorOverTemperatureThreshold); v != int16(6500) {
		t.Errorf("MajorOver = %v", v)
	}
	if err := srv.SetThresholds(context.Background(), map[datatype.AttributeID]int16{tma.AttrMinorOverTemperatureThreshold: 1}); !errors.Is(err, alarmbase.ErrThresholds) {
		t.Errorf("unserved threshold: %v", err)
	}
	if err := srv.SetThresholds(context.Background(), map[datatype.AttributeID]int16{dwa.AttrMask: 1}); !errors.Is(err, alarmbase.ErrThresholds) {
		t.Errorf("not a threshold: %v", err)
	}
}

func TestReadOnly(t *testing.T) {
	t.Parallel()
	srv, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Supported: inflow})
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.AttrMask, uint32(0)); status(t, err) != contract.StatusUnsupportedWrite {
		t.Errorf("write Mask: %v", err)
	}
	var seen []datatype.AttributeID
	stop := srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids...) })
	defer stop()
	before := srv.MatterDataVersion()
	if err := srv.SetMask(context.Background(), inflow); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []datatype.AttributeID{dwa.AttrMask}) || srv.MatterDataVersion() == before {
		t.Errorf("notified %v, data version %d → %d", seen, before, srv.MatterDataVersion())
	}
}

func TestResetLatchedAlarms(t *testing.T) {
	t.Parallel()
	srv, em := newDishwasher(t, alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.FeatureReset, Supported: inflow | drain, Latch: inflow | drain, Mask: inflow | drain, State: inflow | drain})
	if err := srv.ResetLatchedAlarms(context.Background(), door); !errors.Is(err, alarmbase.ErrNotSupported) {
		t.Errorf("reset outside Supported: %v", err)
	}
	if err := srv.ResetLatchedAlarms(context.Background(), inflow); err != nil {
		t.Fatal(err)
	}
	if srv.State() != drain || len(em.events) != 1 {
		t.Errorf("state 0x%X, events %v", srv.State(), em.events)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdReset, "junk"); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("junk Reset: %v", err)
	}
	// An unchanged Mask changes nothing, State included.
	if err := srv.SetMask(context.Background(), inflow|drain); err != nil || srv.State() != drain {
		t.Errorf("same mask: %v, state 0x%X", err, srv.State())
	}
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(door)})
	if err == nil || err.Error() == "" {
		t.Errorf("status error %v", err)
	}
}

func TestTemperatureThresholdSet(t *testing.T) {
	t.Parallel()
	srv, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: tma.FeatureUnderTemperature, Thresholds: allThresholds})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.SetThresholds(context.Background(), map[datatype.AttributeID]int16{tma.AttrCriticalUnderTemperatureThreshold: -2000}); err != nil {
		t.Error(err)
	}
	if got := srv.Thresholds(); got[tma.AttrCriticalUnderTemperatureThreshold] != -2000 {
		t.Errorf("thresholds %v", got)
	}
}

// TestDelegateStatusPassesThrough: a delegate's refusal that names its
// status — a host's contract.StatusError — answers that status from Reset
// and ModifyEnabledAlarms, not FAILURE (docs/guides/ports.md).
func TestDelegateStatusPassesThrough(t *testing.T) {
	t.Parallel()
	d := &delegate{err: contract.StatusError{Status: contract.StatusBusy, Message: "cycle running"}}
	srv, _ := newDishwasher(t, alarmbase.DishwasherAlarmConfig{
		Version:  versiontest.Profile(),
		Features: dwa.FeatureReset, Commands: []datatype.CommandID{dwa.CmdModifyEnabledAlarms}, Delegate: d,
		Supported: inflow | drain, Latch: drain, Mask: inflow | drain, State: inflow | drain,
	})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(drain)}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("Reset refused with a host status answered %v, want BUSY", err)
	}
	if _, err := srv.MatterInvoke(ctx, dwa.CmdModifyEnabledAlarms, dwa.ModifyEnabledAlarmsRequest{Mask: dwa.AlarmBitmap(inflow)}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("ModifyEnabledAlarms refused with a host status answered %v, want BUSY", err)
	}
	if srv.Mask() != inflow|drain || srv.State() != inflow|drain {
		t.Errorf("a refused command changed mask 0x%X state 0x%X", srv.Mask(), srv.State())
	}
}

// TestTemperatureThresholdsAllInOneSet: every threshold set in one
// SetThresholds is stored — each reaches its own field of the patch the
// set stores — and is one change.
func TestTemperatureThresholdsAllInOneSet(t *testing.T) {
	t.Parallel()
	f := tma.FeatureOverTemperature | tma.FeatureUnderTemperature | tma.FeatureMajorThreshold | tma.FeatureMinorThreshold
	srv, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Features: f, Thresholds: allThresholds})
	if err != nil {
		t.Fatal(err)
	}
	var changes int
	defer srv.OnAttributeChange(func(context.Context, contract.Change) { changes++ })()
	next := map[datatype.AttributeID]int16{}
	for id, v := range allThresholds {
		next[id] = v + 10
	}
	if err := srv.SetThresholds(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	if got := srv.Thresholds(); !maps.Equal(got, next) {
		t.Errorf("thresholds %v, want %v", got, next)
	}
	if changes != 1 {
		t.Errorf("%d changes, want 1", changes)
	}
}

// TestConfigRefusedByTheDefinition: a command id the cluster does not
// define fails the constructor with the definition's error, and a built
// server forwards its lifecycle.
func TestConfigRefusedByTheDefinition(t *testing.T) {
	t.Parallel()
	if _, err := alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Commands: []datatype.CommandID{0x7F}}); err == nil {
		t.Error("DishwasherAlarm with an undefined command: built")
	}
	if _, err := alarmbase.NewTemperatureAlarm(alarmbase.TemperatureAlarmConfig{Version: versiontest.Profile(), Commands: []datatype.CommandID{0x7F}}); err == nil {
		t.Error("TemperatureAlarm with an undefined command: built")
	}
	srv, err := alarmbase.NewRefrigeratorAlarm(alarmbase.RefrigeratorAlarmConfig{Version: versiontest.Profile(), Supported: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.MatterStart(context.Background()); err != nil {
		t.Fatalf("MatterStart: %v", err)
	}
	if err := srv.MatterClose(context.Background()); err != nil {
		t.Fatalf("MatterClose: %v", err)
	}
}

// TestResetOrigins: the host's ResetLatchedAlarms reports OriginHostSet, as its sibling SetMask does, and the
// Reset command OriginCommand.
func TestResetOrigins(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	spectest.CheckOrigins(t, func(tb testing.TB) contract.ClusterServer {
		tb.Helper()
		srv, err := alarmbase.NewDishwasherAlarm(alarmbase.DishwasherAlarmConfig{Version: versiontest.Profile(), Features: dwa.FeatureReset, Supported: inflow | drain, Latch: inflow | drain, Mask: inflow | drain, State: inflow | drain})
		if err != nil {
			tb.Fatal(err)
		}
		return srv
	},
		spectest.OriginCase{Name: "ResetLatchedAlarms", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := srv.(*alarmbase.Server).ResetLatchedAlarms(context.Background(), inflow); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "SetMask", Want: contract.OriginHostSet, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if err := srv.(*alarmbase.Server).SetMask(context.Background(), inflow); err != nil {
				tb.Fatal(err)
			}
		}},
		spectest.OriginCase{Name: "Reset", Want: contract.OriginCommand, Act: func(tb testing.TB, srv contract.ClusterServer) {
			tb.Helper()
			if _, err := srv.MatterInvoke(ctx, dwa.CmdReset, dwa.ResetRequest{Alarms: dwa.AlarmBitmap(inflow)}); err != nil {
				tb.Fatal(err)
			}
		}},
	)
}
