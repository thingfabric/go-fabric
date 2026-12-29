// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package boolcfg_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// event is one emitted event.
type event struct {
	endpoint datatype.EndpointNumber
	id       uint32
	data     any
}

// emitter records the events a server emits.
type emitter struct {
	mu     sync.Mutex
	events []event
}

func (e *emitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, cluster datatype.ClusterID, id datatype.EventID, data any, _ contract.EventPriority) {
	if cluster != def.ClusterID {
		panic("foreign cluster")
	}
	e.mu.Lock()
	e.events = append(e.events, event{endpoint, uint32(id), data})
	e.mu.Unlock()
}

func (e *emitter) take() []event {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := e.events
	e.events = nil
	return out
}

// delegate records the delegate calls and refuses when told to.
type delegate struct {
	calls  []string
	refuse bool
	err    error // refuses with this error
}

func (d *delegate) answer(call string) error {
	d.calls = append(d.calls, call)
	if d.err != nil {
		return d.err
	}
	if d.refuse {
		return errors.New("refused")
	}
	return nil
}

func (d *delegate) CurrentSensitivityLevelChanged(context.Context, uint8) error {
	return d.answer("level")
}

func (d *delegate) AlarmsEnabledChanged(context.Context, def.AlarmModeBitmap) error {
	return d.answer("enabled")
}

func (d *delegate) AlarmsActiveChanged(context.Context, def.AlarmModeBitmap) error {
	return d.answer("active")
}

func (d *delegate) AlarmsSuppressedChanged(context.Context, def.AlarmModeBitmap) error {
	return d.answer("suppressed")
}

// status returns the IM status err carries, Success for nil.
func status(t *testing.T, err error) contract.Status {
	t.Helper()
	if err == nil {
		return contract.StatusSuccess
	}
	var se im.StatusCodeError
	if !errors.As(err, &se) {
		t.Fatalf("error without a status: %v", err)
	}
	return se.MatterStatusCode()
}

func newServer(t *testing.T, cfg boolcfg.Config) (*boolcfg.Server, *emitter) {
	t.Helper()
	srv, err := boolcfg.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	srv.SetEndpoint(7)
	return srv, em
}

func full(d def.Delegate) boolcfg.Config {
	return boolcfg.Config{
		Version:                    versiontest.Profile(),
		Features:                   def.FeatureVisual | def.FeatureAudible | def.FeatureAlarmSuppress | def.FeatureSensitivityLevel | def.FeatureFaultEvents,
		Attributes:                 []datatype.AttributeID{def.AttrDefaultSensitivityLevel, def.AttrAlarmsEnabled, def.AttrSensorFault},
		SupportedSensitivityLevels: 3,
		DefaultSensitivityLevel:    1,
		AlarmsSupported:            def.AlarmModeVisual | def.AlarmModeAudible,
		AlarmsEnabled:              def.AlarmModeVisual | def.AlarmModeAudible,
		Delegate:                   d,
	}
}

func read(t *testing.T, srv *boolcfg.Server, attr datatype.AttributeID) any {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("attribute 0x%04X not served", attr)
	}
	return v
}

// TestSensitivityLevels holds the start-up clamps (chip
// BooleanStateConfigurationCluster.cpp:85-87,
// BooleanStateConfigurationCluster.cpp:97-103) and the CurrentSensitivityLevel write (chip BooleanStateConfigurationCluster.cpp:321-337).
func TestSensitivityLevels(t *testing.T) {
	t.Parallel()
	cfg := full(nil)
	cfg.SupportedSensitivityLevels = 20
	cfg.DefaultSensitivityLevel = 50
	srv, _ := newServer(t, cfg)
	if v := read(t, srv, def.AttrSupportedSensitivityLevels); v != uint8(10) {
		t.Errorf("SupportedSensitivityLevels = %v, want the clamp 10", v)
	}
	if v := read(t, srv, def.AttrDefaultSensitivityLevel); v != uint8(9) {
		t.Errorf("DefaultSensitivityLevel = %v, want 9", v)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(9) {
		t.Errorf("CurrentSensitivityLevel = %v, want the default 9", v)
	}

	cfg = full(nil)
	cfg.SupportedSensitivityLevels = 0
	high := uint8(7)
	cfg.CurrentSensitivityLevel = &high
	srv, _ = newServer(t, cfg)
	if v := read(t, srv, def.AttrSupportedSensitivityLevels); v != uint8(2) {
		t.Errorf("SupportedSensitivityLevels = %v, want the clamp 2", v)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(1) {
		t.Errorf("persisted CurrentSensitivityLevel 7 = %v, want capped 1", v)
	}

	d := &delegate{}
	srv, _ = newServer(t, full(d))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if got := status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(3)); return err }()); got != contract.StatusConstraintError {
		t.Errorf("write 3 of 3 levels: %v, want CONSTRAINT_ERROR", got)
	}
	if got := status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(1)); return err }()); got != contract.StatusSuccess || len(d.calls) != 0 {
		t.Errorf("unchanged write: %v, delegate %v; want success without a call", got, d.calls)
	}
	if got := status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(2)); return err }()); got != contract.StatusSuccess {
		t.Errorf("write 2: %v", got)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(2) || srv.State().CurrentSensitivityLevel != 2 {
		t.Errorf("CurrentSensitivityLevel = %v", v)
	}
	d.refuse = true
	if got := status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(0)); return err }()); got != contract.StatusFailure {
		t.Errorf("refused write: %v, want FAILURE", got)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(2) {
		t.Errorf("refused write changed the level to %v", v)
	}
	if got := status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrAlarmsActive, uint64(0)); return err }()); got != contract.StatusUnsupportedWrite {
		t.Errorf("AlarmsActive write: %v", got)
	}

	if err := srv.SetCurrentSensitivityLevel(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetCurrentSensitivityLevel(context.Background(), 3); !errors.Is(err, boolcfg.ErrInvalidConfig) {
		t.Errorf("device level 3: %v", err)
	}
	plain, _ := newServer(t, boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureVisual})
	if err := plain.SetCurrentSensitivityLevel(context.Background(), 0); !errors.Is(err, boolcfg.ErrInvalidConfig) {
		t.Errorf("level without SENSLVL: %v", err)
	}
}

// TestEnableDisableAlarm follows chip BooleanStateConfigurationCluster.cpp:148-218.
func TestEnableDisableAlarm(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &delegate{}
	cfg := full(d)
	cfg.AlarmsSupported = def.AlarmModeVisual
	cfg.AlarmsEnabled = def.AlarmModeVisual
	srv, em := newServer(t, cfg)
	invoke := func(alarms def.AlarmModeBitmap) error {
		_, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, def.EnableDisableAlarmRequest{AlarmsToEnableDisable: alarms})
		return err
	}

	if got := status(t, invoke(def.AlarmModeAudible)); got != contract.StatusConstraintError {
		t.Errorf("unsupported mode: %v, want CONSTRAINT_ERROR", got)
	}
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{AlarmsToSuppress: def.AlarmModeVisual}); err != nil {
		t.Fatal(err)
	}
	em.take()
	d.calls = nil

	// Disabling the visual alarm clears it from active and suppressed, one
	// event.
	if err := invoke(0); err != nil {
		t.Fatal(err)
	}
	st := srv.State()
	if st.AlarmsEnabled != 0 || st.AlarmsActive != 0 || st.AlarmsSuppressed != 0 {
		t.Errorf("state %+v", st)
	}
	if !slices.Equal(d.calls, []string{"enabled", "active", "suppressed"}) {
		t.Errorf("delegate calls %v", d.calls)
	}
	evs := em.take()
	if len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventAlarmsStateChanged || evs[0].endpoint != 7 {
		t.Fatalf("events %+v", evs)
	}
	if e := evs[0].data.(def.AlarmsStateChangedEvent); e.AlarmsActive != 0 || e.AlarmsSuppressed == nil || *e.AlarmsSuppressed != 0 {
		t.Errorf("event %+v", e)
	}
	if v := read(t, srv, def.AttrAlarmsEnabled); v != uint8(0) {
		t.Errorf("AlarmsEnabled = %v", v)
	}

	// Re-enabling changes AlarmsEnabled only: nothing active to clear, no
	// event.
	if err := invoke(def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	if evs := em.take(); len(evs) != 0 {
		t.Errorf("events %+v", evs)
	}

	// A refused change answers FAILURE and changes nothing.
	d.refuse = true
	if got := status(t, invoke(0)); got != contract.StatusFailure {
		t.Errorf("refused: %v", got)
	}
	if srv.State().AlarmsEnabled != def.AlarmModeVisual {
		t.Error("refused change applied")
	}
	if _, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, "bogus"); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("bogus payload: %v", err)
	}
}

// TestEnableDisableAlarmRefusals covers the delegate refusing the active
// and the suppressed change (chip
// BooleanStateConfigurationCluster.cpp:192-195, BooleanStateConfigurationCluster.cpp:204-207).
func TestEnableDisableAlarmRefusals(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, refuseAt := range []string{"active", "suppressed"} {
		d := &refuser{at: refuseAt}
		cfg := full(d)
		srv, _ := newServer(t, cfg)
		if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{AlarmsToSuppress: def.AlarmModeVisual}); err != nil {
			t.Fatal(err)
		}
		_, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, def.EnableDisableAlarmRequest{AlarmsToEnableDisable: def.AlarmModeAudible})
		if got := status(t, err); got != contract.StatusFailure {
			t.Errorf("refuse %s: %v", refuseAt, got)
		}
	}
}

// refuser refuses one kind of delegate call.
type refuser struct{ at string }

func (r *refuser) CurrentSensitivityLevelChanged(context.Context, uint8) error { return nil }
func (r *refuser) AlarmsEnabledChanged(context.Context, def.AlarmModeBitmap) error {
	return nil
}

func (r *refuser) AlarmsActiveChanged(context.Context, def.AlarmModeBitmap) error {
	if r.at == "active" {
		return errors.New("no")
	}
	return nil
}

func (r *refuser) AlarmsSuppressedChanged(_ context.Context, m def.AlarmModeBitmap) error {
	if r.at == "suppressed" && m == 0 {
		return errors.New("no")
	}
	return nil
}

// TestSuppressAlarm follows chip BooleanStateConfigurationCluster.cpp:403-429.
func TestSuppressAlarm(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &delegate{}
	cfg := full(d)
	cfg.AlarmsSupported = def.AlarmModeVisual
	cfg.AlarmsEnabled = def.AlarmModeVisual
	srv, em := newServer(t, cfg)
	suppress := func(alarms def.AlarmModeBitmap) error {
		_, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{AlarmsToSuppress: alarms})
		return err
	}
	if got := status(t, suppress(def.AlarmModeAudible)); got != contract.StatusConstraintError {
		t.Errorf("unsupported: %v, want CONSTRAINT_ERROR", got)
	}
	if got := status(t, suppress(def.AlarmModeVisual)); got != contract.StatusInvalidInState {
		t.Errorf("inactive: %v, want INVALID_IN_STATE", got)
	}
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	em.take()
	if err := suppress(def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, def.AttrAlarmsSuppressed); v != uint8(def.AlarmModeVisual) {
		t.Errorf("AlarmsSuppressed = %v", v)
	}
	if evs := em.take(); len(evs) != 1 {
		t.Errorf("events %+v", evs)
	}
	// Already suppressed: success, nothing else.
	d.calls = nil
	if err := suppress(def.AlarmModeVisual); err != nil || len(d.calls) != 0 || len(em.take()) != 0 {
		t.Errorf("no-op suppress: %v, calls %v", err, d.calls)
	}
	srv.ClearAllAlarms(context.Background())
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	d.refuse = true
	if got := status(t, suppress(def.AlarmModeVisual)); got != contract.StatusFailure {
		t.Errorf("refused: %v", got)
	}
	if _, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, 3); status(t, err) != contract.StatusInvalidCommand {
		t.Errorf("bogus payload: %v", err)
	}

	// Without SPRS the command is not accepted.
	cfg = full(nil)
	cfg.Features &^= def.FeatureAlarmSuppress
	plain, _ := newServer(t, cfg)
	if _, err := plain.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{}); status(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("SuppressAlarm without SPRS: %v", err)
	}
}

// TestDeviceSideAlarms follows chip SetAlarmsActive (BooleanStateConfigurationCluster.cpp:339-357),
// SetAllEnabledAlarmsActive (BooleanStateConfigurationCluster.cpp:359-375) and ClearAllAlarms
// (BooleanStateConfigurationCluster.cpp:377-401).
func TestDeviceSideAlarms(t *testing.T) {
	t.Parallel()
	cfg := full(nil)
	cfg.AlarmsEnabled = def.AlarmModeVisual
	srv, em := newServer(t, cfg)
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeAudible); !errors.Is(err, boolcfg.ErrNotEnabled) {
		t.Errorf("not enabled: %v", err)
	}
	if err := srv.SetAllEnabledAlarmsActive(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil { // unchanged: no event
		t.Fatal(err)
	}
	if evs := em.take(); len(evs) != 1 {
		t.Errorf("events %+v", evs)
	}
	if v := read(t, srv, def.AttrAlarmsActive); v != uint8(def.AlarmModeVisual) {
		t.Errorf("AlarmsActive = %v", v)
	}
	srv.ClearAllAlarms(context.Background())
	srv.ClearAllAlarms(context.Background()) // nothing to clear: no event
	if evs := em.take(); len(evs) != 1 {
		t.Errorf("events %+v", evs)
	}

	noAlarms, _ := newServer(t, boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureSensitivityLevel})
	if err := noAlarms.SetAlarmsActive(context.Background(), 0); !errors.Is(err, boolcfg.ErrNoAlarms) {
		t.Errorf("no VIS/AUD: %v", err)
	}

	// Without SPRS the event carries no AlarmsSuppressed.
	cfg = full(nil)
	cfg.Features &^= def.FeatureAlarmSuppress
	plain, em2 := newServer(t, cfg)
	if err := plain.SetAlarmsActive(context.Background(), def.AlarmModeAudible); err != nil {
		t.Fatal(err)
	}
	evs := em2.take()
	if len(evs) != 1 || evs[0].data.(def.AlarmsStateChangedEvent).AlarmsSuppressed != nil {
		t.Errorf("events %+v", evs)
	}
}

// TestSensorFault: the event on every call and the attribute with it, as in
// chip (GenerateSensorFault, BooleanStateConfigurationCluster.cpp:302-319).
// chip emits whatever the selection is and stores the fault only when the
// attribute is served; here the event needs its place in the selection, by
// FAULTEV or by Config.Events, and the state records the fault in any case.
func TestSensorFault(t *testing.T) {
	t.Parallel()
	srv, em := newServer(t, full(nil))
	srv.SetSensorFault(context.Background(), def.SensorFaultGeneralFault)
	if v := read(t, srv, def.AttrSensorFault); v != uint16(def.SensorFaultGeneralFault) {
		t.Errorf("SensorFault = %v", v)
	}
	evs := em.take()
	if len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventSensorFault {
		t.Errorf("events %+v", evs)
	}
	if srv.State().SensorFault != def.SensorFaultGeneralFault {
		t.Error("state")
	}
	// Without FAULTEV and without the attribute nothing is emitted or
	// served, but the state still records it.
	quiet, em2 := newServer(t, boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureVisual})
	quiet.SetSensorFault(context.Background(), def.SensorFaultGeneralFault)
	if len(em2.take()) != 0 || quiet.State().SensorFault != def.SensorFaultGeneralFault {
		t.Error("FAULTEV off")
	}
	// The event is optional without FAULTEV ("FAULTEV, O").
	chosen, em3 := newServer(t, boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureVisual, Events: []datatype.EventID{def.EventSensorFault}})
	if !slices.Contains(chosen.MatterDescribe().Events, def.EventSensorFault) {
		t.Errorf("events %v, want SensorFault among them", chosen.MatterDescribe().Events)
	}
	chosen.SetSensorFault(context.Background(), def.SensorFaultGeneralFault)
	if evs := em3.take(); len(evs) != 1 || datatype.EventID(evs[0].id) != def.EventSensorFault {
		t.Errorf("SensorFault selected without FAULTEV: events %+v", evs)
	}
}

// TestConfigRefusals covers the configurations the model refuses.
func TestConfigRefusals(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]boolcfg.Config{
		"unknown alarm mode":                    {Version: versiontest.Profile(), Features: def.FeatureVisual, AlarmsSupported: 4},
		"enabled not supported":                 {Version: versiontest.Profile(), Features: def.FeatureVisual, AlarmsSupported: def.AlarmModeVisual, AlarmsEnabled: def.AlarmModeAudible},
		"audible without AUD":                   {Version: versiontest.Profile(), Features: def.FeatureVisual, AlarmsSupported: def.AlarmModeAudible},
		"SPRS without VIS or AUD":               {Version: versiontest.Profile(), Features: def.FeatureAlarmSuppress},
		"an unknown event":                      {Version: versiontest.Profile(), Events: []datatype.EventID{0x7F}},
		"AlarmsStateChanged without VIS or AUD": {Version: versiontest.Profile(), Events: []datatype.EventID{def.EventAlarmsStateChanged}},
	} {
		if _, err := boolcfg.New(cfg); !errors.Is(err, boolcfg.ErrInvalidConfig) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestNotificationsAndVersion holds the change notifications and the
// data version the generated server provides.
func TestNotificationsAndVersion(t *testing.T) {
	t.Parallel()
	srv, _ := newServer(t, full(nil))
	var seen []datatype.AttributeID
	unsubscribe := srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids...) })
	before := srv.MatterDataVersion()
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	unsubscribe()
	if !slices.Equal(seen, []datatype.AttributeID{def.AttrAlarmsActive}) || srv.MatterDataVersion() == before {
		t.Errorf("notified %v, version %d → %d", seen, before, srv.MatterDataVersion())
	}
	if _, err := specserver.NewElements(def.Definition(versiontest.Profile()), specserver.Selection{}); err != nil {
		t.Fatal(err)
	}
}

// TestDelegateStatusPassesThrough: a delegate's refusal that names its
// status — a host's contract.StatusError — answers that status, not
// FAILURE (docs/guides/ports.md): the CurrentSensitivityLevel write,
// EnableDisableAlarm and SuppressAlarm.
func TestDelegateStatusPassesThrough(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &delegate{}
	srv, _ := newServer(t, full(d))
	if err := srv.SetAlarmsActive(context.Background(), def.AlarmModeVisual); err != nil {
		t.Fatal(err)
	}
	d.err = contract.StatusError{Status: contract.StatusBusy, Message: "calibrating"}
	if _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(2)); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("CurrentSensitivityLevel write refused with a host status answered %v, want BUSY", err)
	}
	if _, err := srv.MatterInvoke(ctx, def.CmdSuppressAlarm, def.SuppressAlarmRequest{AlarmsToSuppress: def.AlarmModeVisual}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("SuppressAlarm refused with a host status answered %v, want BUSY", err)
	}
	if _, err := srv.MatterInvoke(ctx, def.CmdEnableDisableAlarm, def.EnableDisableAlarmRequest{AlarmsToEnableDisable: def.AlarmModeAudible}); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("EnableDisableAlarm refused with a host status answered %v, want BUSY", err)
	}
}

// TestCurrentSensitivityLevelWriteVerdict: MatterWrite answers a
// new level changed — the delegate is told once and a read returns it —
// the same level again unchanged without a delegate call, and a level the
// definition refuses, a delegate's refusal and a read-only attribute with
// MatterWrite's status, unchanged.
func TestCurrentSensitivityLevelWriteVerdict(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &delegate{}
	srv, _ := newServer(t, full(d))
	changedIDs, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(2))
	changed := len(changedIDs) > 0
	if !changed || err != nil || !slices.Equal(d.calls, []string{"level"}) {
		t.Fatalf("write 2: changed %v, %v, delegate %v; want changed, one call", changed, err, d.calls)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(2) {
		t.Errorf("CurrentSensitivityLevel = %v after the write, want 2", v)
	}
	changedIDs, err = srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(2))
	changed = len(changedIDs) > 0
	if changed || err != nil || len(d.calls) != 1 {
		t.Errorf("write 2 again: changed %v, %v, delegate %v; want unchanged without a call", changed, err, d.calls)
	}
	changedIDs, err = srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(3))
	changed = len(changedIDs) > 0
	if changed || status(t, err) != contract.StatusConstraintError || status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(3)); return err }()) != contract.StatusConstraintError {
		t.Errorf("write 3 of 3 levels: changed %v, %v; want unchanged and CONSTRAINT_ERROR as MatterWrite", changed, err)
	}
	d.refuse = true
	changedIDs, err = srv.MatterWrite(ctx, def.AttrCurrentSensitivityLevel, uint64(0))
	changed = len(changedIDs) > 0
	if changed || status(t, err) != contract.StatusFailure {
		t.Errorf("refused write: changed %v, %v; want unchanged and FAILURE", changed, err)
	}
	if v := read(t, srv, def.AttrCurrentSensitivityLevel); v != uint8(2) {
		t.Errorf("a refused write changed the level to %v", v)
	}
	changedIDs, err = srv.MatterWrite(ctx, def.AttrAlarmsActive, uint64(0))
	changed = len(changedIDs) > 0
	if changed || status(t, err) != contract.StatusUnsupportedWrite || status(t, func() error { _, err := srv.MatterWrite(ctx, def.AttrAlarmsActive, uint64(0)); return err }()) != contract.StatusUnsupportedWrite {
		t.Errorf("AlarmsActive write: changed %v, %v; want unchanged and UNSUPPORTED_WRITE as MatterWrite", changed, err)
	}
}
