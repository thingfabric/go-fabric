// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package alarm_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	smokedef "thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/alarm"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// device is a host alarm: its state, and the two capabilities.
type device struct {
	mu          sync.Mutex
	st          smokedef.State
	selfTests   int
	selfTestErr error
	setErr      error
	written     []smokedef.SensitivityEnum
}

func (d *device) SmokeCOState(_ context.Context) smokedef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func (d *device) set(f func(*smokedef.State)) {
	d.mu.Lock()
	f(&d.st)
	d.mu.Unlock()
}

func (d *device) SelfTest(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.selfTestErr != nil {
		return d.selfTestErr
	}
	d.selfTests++
	d.st.TestInProgress = true
	return nil
}

func (d *device) SetSmokeSensitivityLevel(_ context.Context, level smokedef.SensitivityEnum) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.setErr != nil {
		return d.setErr
	}
	d.written = append(d.written, level)
	d.st.SmokeSensitivityLevel = level
	return nil
}

// readOnlyDevice reports state but can neither test nor be written.
type readOnlyDevice struct{ st smokedef.State }

func (r readOnlyDevice) SmokeCOState(_ context.Context) smokedef.State { return r.st }

// emitted is one recorded event.
type emitted struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

type recorder struct {
	mu     sync.Mutex
	events []emitted
}

func (r *recorder) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	r.mu.Lock()
	r.events = append(r.events, emitted{endpoint, clusterID, event, data, priority})
	r.mu.Unlock()
}

func (r *recorder) take() []emitted {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.events
	r.events = nil
	return out
}

func ids(evs []emitted) []datatype.EventID {
	out := make([]datatype.EventID, 0, len(evs))
	for _, e := range evs {
		out = append(out, e.event)
	}
	return out
}

// everyOptional lists every optional attribute the server serves.
var everyOptional = []datatype.AttributeID{
	smokedef.AttrDeviceMuted, smokedef.AttrInterconnectSmokeAlarm, smokedef.AttrInterconnectCoAlarm,
	smokedef.AttrContaminationState, smokedef.AttrSmokeSensitivityLevel, smokedef.AttrExpiryDate, smokedef.AttrUnmounted,
}

func newFull(t *testing.T, d *device) *alarm.Server {
	t.Helper()
	srv, err := alarm.New(alarm.Config{
		Version:    versiontest.Profile(),
		Source:     d,
		Features:   smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm,
		Attributes: everyOptional,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv
}

func statusOf(t *testing.T, err error) contract.Status {
	t.Helper()
	var sce im.StatusCodeError
	if !errors.As(err, &sce) {
		t.Fatalf("error %v carries no IM status", err)
	}
	return sce.MatterStatusCode()
}

func TestNewServerEnforcesConformance(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  alarm.Config
		want error
	}{
		{"no feature", alarm.Config{Version: versiontest.Profile(), Source: &device{}}, alarm.ErrNoAlarmFeature},
		{"contamination without SMOKE", alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureCoAlarm, Attributes: []datatype.AttributeID{smokedef.AttrContaminationState}}, alarm.ErrOptionalNeedsSmoke},
		{"sensitivity without SMOKE", alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureCoAlarm, Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel}}, alarm.ErrOptionalNeedsSmoke},
		{"sensitivity without setter", alarm.Config{Version: versiontest.Profile(), Source: readOnlyDevice{}, Features: smokedef.FeatureSmokeAlarm, Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel}}, alarm.ErrSensitivityNotWritable},
		{"priority names CO without CO", alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureSmokeAlarm, ExpressedStatePriority: []smokedef.ExpressedStateEnum{smokedef.ExpressedStateCoAlarm}}, alarm.ErrPriorityEntry},
		{"priority names Normal", alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureSmokeAlarm, ExpressedStatePriority: []smokedef.ExpressedStateEnum{smokedef.ExpressedStateNormal}}, alarm.ErrPriorityEntry},
		{"priority names an unknown value", alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureSmokeAlarm, ExpressedStatePriority: []smokedef.ExpressedStateEnum{42}}, alarm.ErrPriorityEntry},
	}
	for _, tc := range cases {
		if _, err := alarm.New(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	if _, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Features: 1 << 5}); err == nil {
		t.Error("unknown feature bit accepted")
	}
}

func TestAttributeListFollowsFeaturesAndOptionals(t *testing.T) {
	t.Parallel()
	smokeOnly, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: readOnlyDevice{}, Features: smokedef.FeatureSmokeAlarm})
	if err != nil {
		t.Fatal(err)
	}
	want := []datatype.AttributeID{0x0, 0x1, 0x3, 0x5, 0x6, 0x7}
	if got := smokeOnly.MatterDescribe().Attributes; !slices.Equal(got, want) {
		t.Errorf("SMOKE-only attributes = %v, want %v", got, want)
	}
	if _, ok := smokeOnly.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.AttrCoState); ok {
		t.Error("CoState readable without CO")
	}
	full := newFull(t, &device{})
	want = []datatype.AttributeID{0x0, 0x1, 0x2, 0x3, 0x4, 0x5, 0x6, 0x7, 0x8, 0x9, 0xA, 0xB, 0xC, 0xD}
	if got := full.MatterDescribe().Attributes; !slices.Equal(got, want) {
		t.Errorf("full attributes = %v, want %v", got, want)
	}
	if got := full.MatterDescribe().Reportable; slices.Contains(got, smokedef.AttrExpiryDate) || len(got) != len(want)-1 {
		t.Errorf("reportable = %v, want every attribute but the fixed ExpiryDate", got)
	}
}

func TestReadsProjectTheHostState(t *testing.T) {
	t.Parallel()
	d := &device{st: smokedef.State{
		SmokeState: smokedef.AlarmStateWarning, CoState: smokedef.AlarmStateCritical, BatteryAlert: smokedef.AlarmStateWarning,
		DeviceMuted: smokedef.MuteStateMuted, TestInProgress: true, HardwareFaultAlert: true,
		EndOfServiceAlert: smokedef.EndOfServiceExpired, InterconnectSmokeAlarm: smokedef.AlarmStateCritical,
		InterconnectCoAlarm: smokedef.AlarmStateWarning, ContaminationState: smokedef.ContaminationStateLow,
		SmokeSensitivityLevel: smokedef.SensitivityLow, ExpiryDate: 123456, Unmounted: true,
	}}
	srv := newFull(t, d)
	want := map[datatype.AttributeID]any{
		smokedef.AttrExpressedState:         uint8(smokedef.ExpressedStateSmokeAlarm),
		smokedef.AttrSmokeState:             uint8(1),
		smokedef.AttrCoState:                uint8(2),
		smokedef.AttrBatteryAlert:           uint8(1),
		smokedef.AttrDeviceMuted:            uint8(1),
		smokedef.AttrTestInProgress:         true,
		smokedef.AttrHardwareFaultAlert:     true,
		smokedef.AttrEndOfServiceAlert:      uint8(1),
		smokedef.AttrInterconnectSmokeAlarm: uint8(2),
		smokedef.AttrInterconnectCoAlarm:    uint8(1),
		smokedef.AttrContaminationState:     uint8(1),
		smokedef.AttrSmokeSensitivityLevel:  uint8(2),
		smokedef.AttrExpiryDate:             uint32(123456),
		smokedef.AttrUnmounted:              true,
		spec.AttrFeatureMap:                 uint32(3),
		spec.AttrClusterRevision:            smokedef.Definition(versiontest.Profile()).Revision,
	}
	for id, w := range want {
		got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
		if !ok || got != w {
			t.Errorf("MatterRead(0x%04X) = (%v %T, %v), want (%v %T, true)", id, got, got, ok, w, w)
		}
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0E); ok {
		t.Error("an undefined attribute reads as supported")
	}
}

func TestWithoutSourceTheInitialStateOfMatterJSIsReported(t *testing.T) {
	t.Parallel()
	// Without a value given, matter.js sets the states the cluster or an
	// enabled feature mandates to Normal or false (SmokeCoAlarmBaseServer
	// initialize, SmokeCoAlarmServer.ts:19-41 at 2fc8945be).
	srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Features: smokedef.FeatureSmokeAlarm | smokedef.FeatureCoAlarm, Attributes: []datatype.AttributeID{smokedef.AttrContaminationState}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range srv.MatterDescribe().Attributes {
		v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
		if !ok {
			t.Fatalf("MatterRead(0x%04X) unsupported", id)
		}
		switch x := v.(type) {
		case uint8:
			if x != 0 {
				t.Errorf("attribute 0x%04X = %d, want the Normal/false initial value", id, x)
			}
		case bool:
			if x {
				t.Errorf("attribute 0x%04X = true, want false", id)
			}
		}
	}
	if got := srv.MatterDescribe().AcceptedCommands; len(got) != 0 {
		t.Errorf("AcceptedCommandList without a SelfTester = %v, want empty", got)
	}
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.CmdSelfTestRequest, nil); statusOf(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("SelfTestRequest without a SelfTester = %v", err)
	}
}

func TestExpressedStatePriority(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv := newFull(t, d)
	steps := []struct {
		name string
		st   smokedef.State
		want smokedef.ExpressedStateEnum
	}{
		{"nothing", smokedef.State{}, smokedef.ExpressedStateNormal},
		{"battery only", smokedef.State{BatteryAlert: smokedef.AlarmStateWarning}, smokedef.ExpressedStateBatteryAlert},
		{"end of service beats battery", smokedef.State{BatteryAlert: smokedef.AlarmStateCritical, EndOfServiceAlert: smokedef.EndOfServiceExpired}, smokedef.ExpressedStateEndOfService},
		{"testing beats end of service", smokedef.State{EndOfServiceAlert: smokedef.EndOfServiceExpired, TestInProgress: true}, smokedef.ExpressedStateTesting},
		{"hardware fault beats testing", smokedef.State{TestInProgress: true, HardwareFaultAlert: true}, smokedef.ExpressedStateHardwareFault},
		{"interconnect CO beats fault", smokedef.State{HardwareFaultAlert: true, InterconnectCoAlarm: smokedef.AlarmStateWarning}, smokedef.ExpressedStateInterconnectCo},
		{"CO beats interconnect CO", smokedef.State{InterconnectCoAlarm: smokedef.AlarmStateWarning, CoState: smokedef.AlarmStateWarning}, smokedef.ExpressedStateCoAlarm},
		{"interconnect smoke beats CO", smokedef.State{CoState: smokedef.AlarmStateCritical, InterconnectSmokeAlarm: smokedef.AlarmStateWarning}, smokedef.ExpressedStateInterconnectSmoke},
		{"smoke beats everything", smokedef.State{InterconnectSmokeAlarm: smokedef.AlarmStateWarning, SmokeState: smokedef.AlarmStateCritical, BatteryAlert: smokedef.AlarmStateCritical}, smokedef.ExpressedStateSmokeAlarm},
		{"inoperative is expressed first", smokedef.State{SmokeState: smokedef.AlarmStateCritical, ExpressedState: smokedef.ExpressedStateInoperative}, smokedef.ExpressedStateInoperative},
	}
	for _, s := range steps {
		if got := srv.ExpressedStateOf(s.st); got != s.want {
			t.Errorf("%s: ExpressedState = %d, want %d", s.name, got, s.want)
		}
	}

	// A CO-only alarm never expresses SmokeAlarm or an interconnect it
	// does not serve, whatever the host reports.
	coOnly, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: d, Features: smokedef.FeatureCoAlarm})
	if err != nil {
		t.Fatal(err)
	}
	if got := coOnly.ExpressedStateOf(smokedef.State{SmokeState: smokedef.AlarmStateCritical, InterconnectSmokeAlarm: smokedef.AlarmStateCritical}); got != smokedef.ExpressedStateNormal {
		t.Errorf("CO-only ExpressedState = %d, want Normal", got)
	}

	// A manufacturer order replaces the default.
	custom, err := alarm.New(alarm.Config{
		Version: versiontest.Profile(),
		Source:  d, Features: smokedef.FeatureSmokeAlarm,
		ExpressedStatePriority: []smokedef.ExpressedStateEnum{smokedef.ExpressedStateBatteryAlert, smokedef.ExpressedStateSmokeAlarm},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := custom.ExpressedStateOf(smokedef.State{SmokeState: smokedef.AlarmStateWarning, BatteryAlert: smokedef.AlarmStateWarning}); got != smokedef.ExpressedStateBatteryAlert {
		t.Errorf("custom order ExpressedState = %d, want BatteryAlert", got)
	}
	if got := custom.ExpressedStateOf(smokedef.State{HardwareFaultAlert: true}); got != smokedef.ExpressedStateNormal {
		t.Errorf("custom order without HardwareFault expresses %d, want Normal", got)
	}
}

func TestSmokeSensitivityLevelWrite(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)
	before := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil {
		t.Fatalf("write Low: %v", err)
	}
	if !slices.Equal(d.written, []smokedef.SensitivityEnum{smokedef.SensitivityLow}) {
		t.Errorf("device received %v", d.written)
	}
	if srv.MatterDataVersion() == before {
		t.Error("DataVersion did not move on a write that changed the level")
	}
	// The level the alarm holds, written again, changes nothing and leaves
	// the version (Datasource.ts:1672-1673, :1695 at 2fc8945be).
	before = srv.MatterDataVersion()
	if changedIDs, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(smokedef.SensitivityLow)); err != nil || (len(changedIDs) > 0) || srv.MatterDataVersion() != before {
		t.Errorf("an unchanged level: changed %v, %v, version %d → %d", (len(changedIDs) > 0), err, before, srv.MatterDataVersion())
	}
	for _, bad := range []any{uint64(3), int64(-1), nil, "high"} {
		if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, bad); statusOf(t, err) != contract.StatusConstraintError {
			t.Errorf("write %v: %v, want ConstraintError", bad, err)
		}
	}
	if _, err := srv.MatterWrite(ctx, smokedef.AttrExpressedState, uint64(0)); statusOf(t, err) != contract.StatusUnsupportedWrite {
		t.Errorf("write ExpressedState: %v, want UnsupportedWrite", err)
	}
	if _, err := srv.MatterWrite(ctx, 0x0E, uint64(0)); statusOf(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("write undefined: %v, want UnsupportedAttribute", err)
	}
	d.setErr = errors.New("radio down")
	if _, err := srv.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(1)); err == nil || !errors.Is(err, d.setErr) {
		t.Errorf("host failure surfaced as %v", err)
	}
	// Without the optional attribute the write path does not exist.
	plain, _ := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: d, Features: smokedef.FeatureSmokeAlarm})
	if _, err := plain.MatterWrite(ctx, smokedef.AttrSmokeSensitivityLevel, uint64(1)); statusOf(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("write without the attribute: %v, want UnsupportedAttribute", err)
	}
	if max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[smokedef.AttrSmokeSensitivityLevel]) != 4 || max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[smokedef.AttrExpressedState]) != 3 {
		t.Error("SmokeSensitivityLevel is written with Manage, the rest with the Operate default")
	}
}

func TestSelfTestRequest(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	if got := srv.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{smokedef.CmdSelfTestRequest}) {
		t.Fatalf("AcceptedCommandList = %v", got)
	}
	if got := srv.MatterDescribe().GeneratedCommands; len(got) != 0 {
		t.Errorf("GeneratedCommandList = %v, want empty (status response)", got)
	}

	// Busy while alarming or testing
	// (smoke-co-alarm-cluster.resource.ts:201-204).
	for name, st := range map[string]smokedef.State{
		"smoke":              {SmokeState: smokedef.AlarmStateWarning},
		"co":                 {CoState: smokedef.AlarmStateCritical},
		"testing":            {TestInProgress: true},
		"interconnect smoke": {InterconnectSmokeAlarm: smokedef.AlarmStateWarning},
		"interconnect co":    {InterconnectCoAlarm: smokedef.AlarmStateWarning},
	} {
		d.set(func(s *smokedef.State) { *s = st })
		if _, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil); statusOf(t, err) != contract.StatusBusy {
			t.Errorf("%s: SelfTestRequest = %v, want Busy", name, err)
		}
	}
	if d.selfTests != 0 {
		t.Fatalf("a busy self-test reached the device %d times", d.selfTests)
	}

	// A battery alert does not block the test.
	d.set(func(s *smokedef.State) { *s = smokedef.State{BatteryAlert: smokedef.AlarmStateWarning} })
	srv.Refresh(context.Background())
	rec.take()
	if _, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil); err != nil {
		t.Fatalf("SelfTestRequest: %v", err)
	}
	if d.selfTests != 1 {
		t.Fatalf("self-tests = %d, want 1", d.selfTests)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.AttrExpressedState); v != uint8(smokedef.ExpressedStateTesting) {
		t.Errorf("ExpressedState during the test = %v, want Testing", v)
	}
	// The test ends: SelfTestComplete.
	d.set(func(s *smokedef.State) { s.TestInProgress = false })
	srv.Refresh(context.Background())
	if got := ids(rec.take()); !slices.Equal(got, []datatype.EventID{smokedef.EventSelfTestComplete}) {
		t.Errorf("events at test end = %v, want SelfTestComplete", got)
	}

	d.selfTestErr = errors.New("horn stuck")
	if _, err := srv.MatterInvoke(ctx, smokedef.CmdSelfTestRequest, nil); !errors.Is(err, d.selfTestErr) {
		t.Errorf("host failure surfaced as %v", err)
	}
	if _, err := srv.MatterInvoke(ctx, 0x01, nil); statusOf(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("unknown command: %v", err)
	}
}

func TestRefreshEmitsTheSpecifiedEvents(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv := newFull(t, d)
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.SetEndpoint(9)

	step := func(name string, change func(*smokedef.State), want ...datatype.EventID) []emitted {
		t.Helper()
		d.set(change)
		srv.Refresh(context.Background())
		got := rec.take()
		if !slices.Equal(ids(got), want) {
			t.Errorf("%s: events %v, want %v", name, ids(got), want)
		}
		for _, e := range got {
			if e.endpoint != 9 || e.cluster != smokedef.ClusterID {
				t.Errorf("%s: event addressed to %d/0x%04X", name, e.endpoint, e.cluster)
			}
		}
		return got
	}

	got := step("smoke warning", func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateWarning }, smokedef.EventSmokeAlarm)
	if len(got) == 1 && (got[0].data != smokedef.SmokeAlarmEvent{AlarmSeverityLevel: smokedef.AlarmStateWarning} || got[0].priority != contract.EventPriorityCritical) {
		t.Errorf("SmokeAlarm = %+v", got[0])
	}
	step("unchanged", func(*smokedef.State) {})
	step("warning to critical", func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateCritical }, smokedef.EventSmokeAlarm)
	step("smoke clears: all clear", func(s *smokedef.State) { s.SmokeState = smokedef.AlarmStateNormal }, smokedef.EventAllClear)
	step("co", func(s *smokedef.State) { s.CoState = smokedef.AlarmStateCritical }, smokedef.EventCoAlarm)
	step("co clears with battery low: no all clear", func(s *smokedef.State) {
		s.CoState = smokedef.AlarmStateNormal
		s.BatteryAlert = smokedef.AlarmStateWarning
	}, smokedef.EventLowBattery)
	got = step("hardware fault + end of service", func(s *smokedef.State) {
		s.HardwareFaultAlert = true
		s.EndOfServiceAlert = smokedef.EndOfServiceExpired
	}, smokedef.EventHardwareFault, smokedef.EventEndOfService)
	for i, e := range got {
		want := []any{smokedef.HardwareFaultEvent{}, smokedef.EndOfServiceEvent{}}[i]
		if e.data != want || e.priority != contract.EventPriorityInfo {
			t.Errorf("fieldless event = %+v", e)
		}
	}
	step("muted", func(s *smokedef.State) { s.DeviceMuted = smokedef.MuteStateMuted }, smokedef.EventAlarmMuted)
	step("mute ended", func(s *smokedef.State) { s.DeviceMuted = smokedef.MuteStateNotMuted }, smokedef.EventMuteEnded)
	step("interconnect smoke", func(s *smokedef.State) { s.InterconnectSmokeAlarm = smokedef.AlarmStateWarning }, smokedef.EventInterconnectSmokeAlarm)
	step("interconnect co", func(s *smokedef.State) { s.InterconnectCoAlarm = smokedef.AlarmStateCritical }, smokedef.EventInterconnectCoAlarm)
	step("everything clears", func(s *smokedef.State) { *s = smokedef.State{} }, smokedef.EventAllClear)
}

func TestRefreshWithoutEmitterAdvancesTheBaseline(t *testing.T) {
	t.Parallel()
	d := &device{st: smokedef.State{SmokeState: smokedef.AlarmStateCritical}}
	srv := newFull(t, d)
	srv.Refresh(context.Background()) // nobody listening
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	srv.Refresh(context.Background())
	if got := rec.take(); len(got) != 0 {
		t.Errorf("an unobserved change was replayed: %v", ids(got))
	}
}

func TestEventsNotServedAreNeverEmitted(t *testing.T) {
	t.Parallel()
	d := &device{}
	srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: d, Features: smokedef.FeatureCoAlarm})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	d.set(func(s *smokedef.State) {
		s.SmokeState = smokedef.AlarmStateCritical
		s.DeviceMuted = smokedef.MuteStateMuted
		s.InterconnectCoAlarm = smokedef.AlarmStateCritical
		s.InterconnectSmokeAlarm = smokedef.AlarmStateCritical
	})
	srv.Refresh(context.Background())
	if got := rec.take(); len(got) != 0 {
		t.Errorf("events outside the configuration were emitted: %v", ids(got))
	}
	want := []datatype.EventID{smokedef.EventCoAlarm, smokedef.EventLowBattery, smokedef.EventHardwareFault, smokedef.EventEndOfService, smokedef.EventSelfTestComplete, smokedef.EventAllClear}
	if got := srv.MatterDescribe().Events; !slices.Equal(got, want) {
		t.Errorf("EventList = %v, want %v", got, want)
	}
	full := newFull(t, &device{})
	if got := full.MatterDescribe().Events; len(got) != 11 {
		t.Errorf("full EventList = %v, want all eleven events", got)
	}
}

func TestWriteAdvancesTheServersDataVersion(t *testing.T) {
	t.Parallel()
	srv, err := alarm.New(alarm.Config{Version: versiontest.Profile(), Source: &device{}, Features: smokedef.FeatureSmokeAlarm, Attributes: []datatype.AttributeID{smokedef.AttrSmokeSensitivityLevel}})
	if err != nil {
		t.Fatal(err)
	}
	before := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), smokedef.AttrSmokeSensitivityLevel, uint64(1)); err != nil {
		t.Fatal(err)
	}
	if srv.MatterDataVersion() == before {
		t.Error("the server's data version did not carry the write")
	}
	if srv.MatterDescribe().ID != smokedef.ClusterID {
		t.Error("cluster id")
	}
}
