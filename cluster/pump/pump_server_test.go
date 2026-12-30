// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package pump_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/pump"
	"thingfabric.dev/go-fabric/cluster/spec"
	pumpdef "thingfabric.dev/go-fabric/cluster/spec/pumpconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// device is a host pump with every setter.
type device struct {
	mu      sync.Mutex
	st      pumpdef.State
	setErr  error
	hours   []*uint32
	energy  []*uint32
	control []pumpdef.ControlModeEnum
}

func (d *device) PumpState(context.Context) pumpdef.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.st
}

func (d *device) SetOperationMode(_ context.Context, m pumpdef.OperationModeEnum) error {
	if d.setErr != nil {
		return d.setErr
	}
	d.st.OperationMode = m
	return nil
}

func (d *device) SetControlMode(_ context.Context, m pumpdef.ControlModeEnum) error {
	d.control = append(d.control, m)
	d.st.ControlMode = m
	return nil
}

func (d *device) SetLifetimeRunningHours(_ context.Context, h *uint32) error {
	d.hours = append(d.hours, h)
	d.st.LifetimeRunningHours = h
	return nil
}

func (d *device) SetLifetimeEnergyConsumed(_ context.Context, e *uint32) error {
	d.energy = append(d.energy, e)
	d.st.LifetimeEnergyConsumed = e
	return nil
}

// plain has only the mandatory port.
type plain struct{ d *device }

func (p plain) PumpState(ctx context.Context) pumpdef.State { return p.d.PumpState(ctx) }
func (p plain) SetOperationMode(ctx context.Context, m pumpdef.OperationModeEnum) error {
	return p.d.SetOperationMode(ctx, m)
}

type recorder struct {
	mu     sync.Mutex
	events []struct {
		endpoint datatype.EndpointNumber
		event    datatype.EventID
		data     any
		priority contract.EventPriority
	}
}

func (r *recorder) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, struct {
		endpoint datatype.EndpointNumber
		event    datatype.EventID
		data     any
		priority contract.EventPriority
	}{endpoint, event, data, priority})
}

func i16(v int16) *int16   { return &v }
func u16(v uint16) *uint16 { return &v }
func u32(v uint32) *uint32 { return &v }

// everyOptional lists every optional attribute but the automatic limits.
var everyOptional = []datatype.AttributeID{
	pumpdef.AttrPumpStatus, pumpdef.AttrSpeed, pumpdef.AttrLifetimeRunningHours,
	pumpdef.AttrPower, pumpdef.AttrLifetimeEnergyConsumed, pumpdef.AttrControlMode,
}

// automaticLimits lists the limits AUTO offers ("<feature>, [AUTO]").
var automaticLimits = []datatype.AttributeID{
	pumpdef.AttrMinConstPressure, pumpdef.AttrMaxConstPressure, pumpdef.AttrMinCompPressure, pumpdef.AttrMaxCompPressure,
	pumpdef.AttrMinConstSpeed, pumpdef.AttrMaxConstSpeed, pumpdef.AttrMinConstFlow, pumpdef.AttrMaxConstFlow,
	pumpdef.AttrMinConstTemp, pumpdef.AttrMaxConstTemp,
}

func newFull(t *testing.T, d *device) *pump.Server {
	t.Helper()
	srv, err := pump.New(pump.Config{
		Version: versiontest.Profile(),
		Source:  d,
		Features: pumpdef.FeatureConstantPressure | pumpdef.FeatureConstantSpeed | pumpdef.FeatureAutomatic |
			pumpdef.FeatureLocalOperation,
		Attributes: everyOptional,
		Limits: pump.Limits{
			MaxPressure: i16(1000), MaxSpeed: u16(3000), MaxFlow: nil,
			MinConstPressure: i16(100), MaxConstPressure: i16(900),
			MinConstSpeed: u16(500), MaxConstSpeed: u16(0xFFFF),
		},
		Events: []datatype.EventID{pumpdef.EventDryRunning, pumpdef.EventSupplyVoltageLow, pumpdef.EventDryRunning},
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
	d := &device{}
	cases := []struct {
		name string
		cfg  pump.Config
		want error
	}{
		{"no source", pump.Config{Version: versiontest.Profile()}, pump.ErrNoSource},
		{"unknown feature", pump.Config{Version: versiontest.Profile(), Source: d, Features: 1 << 7}, pump.ErrUnknownFeature},
		{"no control feature", pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureAutomatic}, pump.ErrNoControlMode},
		{"control mode without setter", pump.Config{Version: versiontest.Profile(), Source: plain{d}, Features: pumpdef.FeatureConstantFlow, Attributes: []datatype.AttributeID{pumpdef.AttrControlMode}}, pump.ErrSetterMissing},
		{"hours without setter", pump.Config{Version: versiontest.Profile(), Source: plain{d}, Features: pumpdef.FeatureConstantFlow, Attributes: []datatype.AttributeID{pumpdef.AttrLifetimeRunningHours}}, pump.ErrSetterMissing},
		{"energy without setter", pump.Config{Version: versiontest.Profile(), Source: plain{d}, Features: pumpdef.FeatureConstantFlow, Attributes: []datatype.AttributeID{pumpdef.AttrLifetimeEnergyConsumed}}, pump.ErrSetterMissing},
		{"unknown event", pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow, Events: []datatype.EventID{0x11}}, pump.ErrUnknownEvent},
	}
	for _, tc := range cases {
		if _, err := pump.New(tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestAttributeSurfaceFollowsFeaturesAndOptionals(t *testing.T) {
	t.Parallel()
	d := &device{}
	minimal, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: plain{d}, Features: pumpdef.FeatureConstantFlow})
	if err != nil {
		t.Fatal(err)
	}
	if got := minimal.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 9, 10, 0x11, 0x12, 0x13, 0x20}) {
		t.Errorf("minimal attributes = %v", got)
	}
	if got := minimal.MatterDescribe().Reportable; !slices.Equal(got, []datatype.AttributeID{0x11, 0x12, 0x13, 0x20}) {
		t.Errorf("minimal reportable = %v", got)
	}
	full := newFull(t, d)
	if got := full.MatterDescribe().Attributes; !slices.Equal(got, []datatype.AttributeID{0, 1, 2, 3, 4, 7, 8, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x20, 0x21}) {
		t.Errorf("full attributes = %v", got)
	}
	auto, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow | pumpdef.FeatureAutomatic, Attributes: []datatype.AttributeID{pumpdef.AttrMinConstPressure, pumpdef.AttrMaxConstPressure, pumpdef.AttrMinCompPressure, pumpdef.AttrMaxCompPressure, pumpdef.AttrMinConstSpeed, pumpdef.AttrMaxConstSpeed, pumpdef.AttrMinConstFlow, pumpdef.AttrMaxConstFlow, pumpdef.AttrMinConstTemp, pumpdef.AttrMaxConstTemp}})
	if err != nil {
		t.Fatal(err)
	}
	if got := auto.MatterDescribe().Attributes; !slices.Equal(got[:13], []datatype.AttributeID{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Errorf("AUTO limits = %v, want every pair", got)
	}
	if len(full.MatterDescribe().AcceptedCommands) != 0 || len(full.MatterDescribe().GeneratedCommands) != 0 {
		t.Error("the cluster has no commands")
	}
	if _, err := full.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, nil); statusOf(t, err) != contract.StatusUnsupportedCommand {
		t.Errorf("invoke: %v", err)
	}
	if got := full.MatterDescribe().Events; !slices.Equal(got, []datatype.EventID{pumpdef.EventSupplyVoltageLow, pumpdef.EventDryRunning}) {
		t.Errorf("events = %v, want the declared set sorted and deduplicated", got)
	}
	if full.MatterDescribe().ID != pumpdef.ClusterID || full.MatterDataVersion() == 0 {
		t.Error("identity")
	}
}

func TestReadsProjectLimitsAndState(t *testing.T) {
	t.Parallel()
	d := &device{st: pumpdef.State{
		PumpStatus: pumpdef.PumpStatusRunning | pumpdef.PumpStatusRemoteFlow | 1<<12, EffectiveOperationMode: pumpdef.OperationModeMaximum,
		EffectiveControlMode: pumpdef.ControlModeConstantPressure, Capacity: i16(-32768), Speed: u16(1450),
		LifetimeRunningHours: u32(0xFFFFFFFF), Power: u32(75), LifetimeEnergyConsumed: u32(0xFFFFFFFF),
		OperationMode: pumpdef.OperationModeNormal, ControlMode: pumpdef.ControlModeAutomatic,
	}}
	srv := newFull(t, d)
	want := map[datatype.AttributeID]any{
		pumpdef.AttrMaxPressure:            int16(1000),
		pumpdef.AttrMaxSpeed:               uint16(3000),
		pumpdef.AttrMaxFlow:                nil,
		pumpdef.AttrMinConstPressure:       int16(100),
		pumpdef.AttrMaxConstPressure:       int16(900),
		pumpdef.AttrMinConstSpeed:          uint16(500),
		pumpdef.AttrMaxConstSpeed:          uint16(0xFFFE),
		pumpdef.AttrPumpStatus:             uint16(pumpdef.PumpStatusRunning | pumpdef.PumpStatusRemoteFlow),
		pumpdef.AttrEffectiveOperationMode: uint8(2),
		pumpdef.AttrEffectiveControlMode:   uint8(1),
		pumpdef.AttrCapacity:               int16(-32767),
		pumpdef.AttrSpeed:                  uint16(1450),
		pumpdef.AttrLifetimeRunningHours:   uint32(0xFFFFFE),
		pumpdef.AttrPower:                  uint32(75),
		pumpdef.AttrLifetimeEnergyConsumed: uint32(0xFFFFFFFE),
		pumpdef.AttrOperationMode:          uint8(0),
		pumpdef.AttrControlMode:            uint8(7),
		spec.AttrFeatureMap:                uint32(pumpdef.FeatureConstantPressure | pumpdef.FeatureConstantSpeed | pumpdef.FeatureAutomatic | pumpdef.FeatureLocalOperation),
		spec.AttrClusterRevision:           pumpdef.Definition(versiontest.Profile()).Revision,
	}
	for id, w := range want {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != w {
			t.Errorf("MatterRead(0x%04X) = (%v %T, %v), want %v %T", id, got, got, ok, w, w)
		}
	}
	d.st = pumpdef.State{}
	for _, id := range []datatype.AttributeID{pumpdef.AttrCapacity, pumpdef.AttrSpeed, pumpdef.AttrLifetimeRunningHours, pumpdef.AttrPower, pumpdef.AttrLifetimeEnergyConsumed} {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != nil {
			t.Errorf("unknown 0x%04X read (%v, %v), want null", id, got, ok)
		}
	}
	if _, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrMinConstFlow); ok {
		t.Error("MinConstFlow served without FLW")
	}
	temp, err := pump.New(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantTemperature, Limits: pump.Limits{MinConstTemp: i16(-30000), MaxConstTemp: i16(4000)}})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := temp.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrMinConstTemp); v != int16(-27315) {
		t.Errorf("MinConstTemp = %v, want the min -27315 floor", v)
	}
	if v, _ := temp.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), pumpdef.AttrMaxConstTemp); v != int16(4000) {
		t.Errorf("MaxConstTemp = %v", v)
	}
}

func TestOperationAndControlModeWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d) // PRSCONST, SPD, AUTO, LOCAL
	for _, m := range []pumpdef.OperationModeEnum{pumpdef.OperationModeNormal, pumpdef.OperationModeMinimum, pumpdef.OperationModeMaximum, pumpdef.OperationModeLocal} {
		if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(m)); err != nil || d.st.OperationMode != m {
			t.Errorf("OperationMode %d: %v", m, err)
		}
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(4)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("OperationMode 4: %v", err)
	}
	for _, m := range []pumpdef.ControlModeEnum{pumpdef.ControlModeConstantSpeed, pumpdef.ControlModeConstantPressure, pumpdef.ControlModeAutomatic} {
		if _, err := srv.MatterWrite(ctx, pumpdef.AttrControlMode, uint64(m)); err != nil {
			t.Errorf("ControlMode %d: %v", m, err)
		}
	}
	for _, m := range []uint64{uint64(pumpdef.ControlModeProportionalPressure), uint64(pumpdef.ControlModeConstantFlow), uint64(pumpdef.ControlModeConstantTemperature), 4, 6} {
		if _, err := srv.MatterWrite(ctx, pumpdef.AttrControlMode, m); statusOf(t, err) != contract.StatusConstraintError {
			t.Errorf("ControlMode %d without its feature: %v", m, err)
		}
	}
	// Without SPD / LOCAL the mode is refused.
	flow, _ := pump.New(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow})
	for _, m := range []pumpdef.OperationModeEnum{pumpdef.OperationModeMinimum, pumpdef.OperationModeMaximum, pumpdef.OperationModeLocal} {
		if _, err := flow.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(m)); statusOf(t, err) != contract.StatusConstraintError {
			t.Errorf("OperationMode %d on FLW-only: %v", m, err)
		}
	}
	if _, err := flow.MatterWrite(ctx, pumpdef.AttrControlMode, uint64(pumpdef.ControlModeConstantFlow)); statusOf(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("ControlMode without the optional attribute: %v", err)
	}
	d.setErr = errors.New("bus")
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(0)); !errors.Is(err, d.setErr) {
		t.Errorf("host failure: %v", err)
	}
	if max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[pumpdef.AttrOperationMode]) != 4 || max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[pumpdef.AttrControlMode]) != 4 ||
		max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[pumpdef.AttrLifetimeRunningHours]) != 4 || max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[pumpdef.AttrLifetimeEnergyConsumed]) != 4 ||
		max(datatype.PrivilegeOperate, srv.MatterDescribe().WritePrivilege[pumpdef.AttrCapacity]) != 3 {
		t.Error("the four writable attributes are written with Manage")
	}
}

func TestLifetimeCounterWrites(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	d := &device{}
	srv := newFull(t, d)
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrLifetimeRunningHours, uint64(0xFFFFFE)); err != nil || *d.hours[0] != 0xFFFFFE {
		t.Errorf("hours at the uint24 ceiling: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrLifetimeRunningHours, nil); err != nil || d.hours[1] != nil {
		t.Errorf("hours null: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrLifetimeRunningHours, uint64(0xFFFFFF)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("hours = uint24 null sentinel: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrLifetimeEnergyConsumed, uint64(0)); err != nil || *d.energy[0] != 0 {
		t.Errorf("energy reset: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrLifetimeEnergyConsumed, uint64(0xFFFFFFFF)); statusOf(t, err) != contract.StatusConstraintError {
		t.Errorf("energy = uint32 null sentinel: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, pumpdef.AttrCapacity, uint64(1)); statusOf(t, err) != contract.StatusUnsupportedWrite {
		t.Errorf("Capacity write: %v", err)
	}
	if _, err := srv.MatterWrite(ctx, 0x30, uint64(1)); statusOf(t, err) != contract.StatusUnsupportedAttribute {
		t.Errorf("undefined attribute: %v", err)
	}
	tracked, _ := pump.New(pump.Config{Version: versiontest.Profile(), Source: d, Features: pumpdef.FeatureConstantFlow})
	d.mu.Lock()
	d.st.OperationMode = pumpdef.OperationModeLocal
	d.mu.Unlock()
	before := tracked.MatterDataVersion()
	_, _ = tracked.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(0))
	if tracked.MatterDataVersion() == before {
		t.Error("the data version did not move")
	}
	// The mode the pump holds, written again, changes nothing and leaves
	// the version (Datasource.ts:1672-1673, :1695 at 2fc8945be).
	before = tracked.MatterDataVersion()
	if changedIDs, err := tracked.MatterWrite(ctx, pumpdef.AttrOperationMode, uint64(0)); err != nil || (len(changedIDs) > 0) || tracked.MatterDataVersion() != before {
		t.Errorf("an unchanged OperationMode: changed %v, %v, version %d → %d", (len(changedIDs) > 0), err, before, tracked.MatterDataVersion())
	}
}

func TestEmitRaisesDeclaredEventsAtTheirPriority(t *testing.T) {
	t.Parallel()
	srv := newFull(t, &device{})
	if err := srv.EmitEvent(context.Background(), pumpdef.EventDryRunning, nil); !errors.Is(err, specserver.ErrNotMounted) {
		t.Fatalf("EmitEvent before an emitter is wired: %v, want ErrNotMounted", err)
	}
	rec := &recorder{}
	srv.SetMatterEventEmitter(rec)
	if got := srv.Endpoint(); got != 0 {
		t.Errorf("Endpoint before SetEndpoint = %d, want 0", got)
	}
	srv.SetEndpoint(4)
	if got := srv.Endpoint(); got != 4 {
		t.Errorf("Endpoint after SetEndpoint(4) = %d, want 4", got)
	}
	if err := srv.EmitEvent(context.Background(), pumpdef.EventDryRunning, nil); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitEvent(context.Background(), pumpdef.EventSupplyVoltageLow, nil); err != nil {
		t.Fatal(err)
	}
	if err := srv.EmitEvent(context.Background(), pumpdef.EventPumpBlocked, nil); !errors.Is(err, pump.ErrEventUndeclared) {
		t.Errorf("undeclared event: %v", err)
	}
	if len(rec.events) != 2 {
		t.Fatalf("emitted %d events, want 2", len(rec.events))
	}
	if e := rec.events[0]; e.endpoint != 4 || e.event != pumpdef.EventDryRunning || e.priority != contract.EventPriorityCritical || e.data != (pumpdef.DryRunningEvent{}) {
		t.Errorf("DryRunning = %+v", e)
	}
	if e := rec.events[1]; e.priority != contract.EventPriorityInfo {
		t.Errorf("SupplyVoltageLow priority = %d, want info", e.priority)
	}
}
