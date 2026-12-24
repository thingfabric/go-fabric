// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/test/behaviors/thermostat/schedule-helpers.ts (matter.js) — the ported cases call its helpers by name.

// The port of matter.js packages/node/test/behaviors/thermostat/schedule-helpers.ts
// at effbe2151 and the fabrictest scaffolding the three Schedules ports
// share. matter.js serves MatterScheduleConfiguration without a forward gate:
// ThermostatBaseServer.initialize gates the Events feature alone
// ("thermostat-events", ThermostatServer.ts:262 at effbe2151).
// thermo.NewThermostat has no gate either.
package thermo_test

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/fabrictestseam"
	"thingfabric.dev/go-fabric/tlv"
)

// schedulesAttribute is schedule-helpers.ts:24 SCHEDULES_ATTRIBUTE.
const schedulesAttribute = tdef.AttrSchedules

// newScheduleTransition is schedule-helpers.ts:30-49: Monday at 06:00,
// heating 20.00 °C and cooling 26.00 °C — no setpoints when edit gives the
// transition a preset handle (the defaults apply only off the preset path).
func newScheduleTransition(edit ...func(*tdef.ScheduleTransitionStruct)) tdef.ScheduleTransitionStruct {
	tr := tdef.ScheduleTransitionStruct{DayOfWeek: tdef.ScheduleDayOfWeekMonday, TransitionTime: 360}
	for _, e := range edit {
		e(&tr)
	}
	if tr.PresetHandle != nil {
		return tr
	}
	heat, cool := int16(2000), int16(2600)
	out := tdef.ScheduleTransitionStruct{DayOfWeek: tdef.ScheduleDayOfWeekMonday, TransitionTime: 360, HeatingSetpoint: &heat, CoolingSetpoint: &cool}
	for _, e := range edit {
		e(&out)
	}
	return out
}

// newSchedule is schedule-helpers.ts:55-63: a new Auto schedule — no
// handle, one transition, not built in.
func newSchedule(edit ...func(*tdef.ScheduleStruct)) tdef.ScheduleStruct {
	sc := tdef.ScheduleStruct{
		ScheduleHandle: spec.NullOf[[]byte](),
		SystemMode:     tdef.SystemModeAuto,
		Transitions:    []tdef.ScheduleTransitionStruct{newScheduleTransition()},
		BuiltIn:        spec.ValueOf(false),
	}
	for _, e := range edit {
		e(&sc)
	}
	return sc
}

// The transition and schedule edits the cases use.

func trDay(d tdef.ScheduleDayOfWeekBitmap) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.DayOfWeek = d }
}

func trTime(minute uint16) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.TransitionTime = minute }
}

func trMode(m tdef.SystemModeEnum) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.SystemMode = &m }
}

func trPreset(h []byte) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.PresetHandle = &h }
}

func trHeat(v int16) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.HeatingSetpoint = &v }
}

func trCool(v int16) func(*tdef.ScheduleTransitionStruct) {
	return func(tr *tdef.ScheduleTransitionStruct) { tr.CoolingSetpoint = &v }
}

// trNoHeat and trNoCool are `heatingSetpoint: undefined` / `coolingSetpoint: undefined`.
func trNoHeat(tr *tdef.ScheduleTransitionStruct) { tr.HeatingSetpoint = nil }
func trNoCool(tr *tdef.ScheduleTransitionStruct) { tr.CoolingSetpoint = nil }

func scHandle(h []byte) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.ScheduleHandle = spec.ValueOf(h) }
}

func scBuiltIn(b bool) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.BuiltIn = spec.ValueOf(b) }
}

func scMode(m tdef.SystemModeEnum) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.SystemMode = m }
}

func scName(n string) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.Name = &n }
}

func scPreset(h []byte) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.PresetHandle = &h }
}

func scTransitions(trs ...tdef.ScheduleTransitionStruct) func(*tdef.ScheduleStruct) {
	return func(sc *tdef.ScheduleStruct) { sc.Transitions = trs }
}

// schedulesConfig is schedule-helpers.ts:65-98 thermostatConfig on
// SchedulesThermostatServer (:14-20: Heating, Cooling, AutoMode, Presets,
// MatterScheduleConfiguration): preset-helpers' thermostat (the occupied
// setpoints, MinSetpointDeadBand 2.5 °C, five Occupied presets, none
// stored) with numberOfSchedules schedules of one Auto type supporting
// presets and setpoints (no names, no Off), ten transitions per schedule,
// no per-day limit, no active schedule, and schedules configured.
func schedulesConfig(numberOfSchedules uint8, schedules []tdef.ScheduleStruct) thermo.ThermostatConfig {
	cfg := thermostatConfig(5, []tdef.PresetStruct{})
	cfg.Features |= tdef.FeatureMatterScheduleConfiguration
	cfg.NumberOfSchedules = numberOfSchedules
	cfg.NumberOfScheduleTransitions = 10
	cfg.NumberOfScheduleTransitionPerDay = nil
	cfg.ScheduleTypes = []tdef.ScheduleTypeStruct{{
		SystemMode: tdef.SystemModeAuto, NumberOfSchedules: numberOfSchedules,
		ScheduleTypeFeatures: tdef.ScheduleTypeFeaturesSupportsPresets | tdef.ScheduleTypeFeaturesSupportsSetpoints,
	}}
	cfg.Schedules = schedules
	return cfg
}

// withScheduleTypes replaces the schedule types.
func withScheduleTypes(cfg thermo.ThermostatConfig, types ...tdef.ScheduleTypeStruct) thermo.ThermostatConfig {
	cfg.ScheduleTypes = types
	return cfg
}

// autoType is the Auto schedule type of n schedules with feats.
func autoType(n uint8, feats tdef.ScheduleTypeFeaturesBitmap) tdef.ScheduleTypeStruct {
	return tdef.ScheduleTypeStruct{SystemMode: tdef.SystemModeAuto, NumberOfSchedules: n, ScheduleTypeFeatures: feats}
}

// heatingOnlySchedulesConfig is schedule-helpers.ts:116-137: Heating,
// Presets and MatterScheduleConfiguration without Cooling and AutoMode,
// HeatingOnly (derived from the features), one Heat schedule type
// supporting setpoints, and presets as well when presets is given.
func heatingOnlySchedulesConfig(presets []tdef.PresetStruct) thermo.ThermostatConfig {
	cfg := schedulesConfig(5, nil)
	cfg.Features = tdef.FeatureHeating | tdef.FeaturePresets | tdef.FeatureMatterScheduleConfiguration
	cfg.MinSetpointDeadBand = nil
	feats := tdef.ScheduleTypeFeaturesSupportsSetpoints
	if presets != nil {
		cfg.Presets = presets
		feats |= tdef.ScheduleTypeFeaturesSupportsPresets
	}
	cfg.ScheduleTypes = []tdef.ScheduleTypeStruct{{SystemMode: tdef.SystemModeHeat, NumberOfSchedules: 5, ScheduleTypeFeatures: feats}}
	return cfg
}

// newSchedulesServer is a thermostat of cfg on a plain clock: the
// MockServerNode of the local-write and configuration ports.
func newSchedulesServer(t *testing.T, cfg thermo.ThermostatConfig) *thermo.ThermostatServer {
	t.Helper()
	srv, err := thermo.NewThermostat(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// schedulesThermostatPair commissions a pair whose device serves the
// thermostat of cfg — MockSite.addCommissionedPair with the endpoint.
func schedulesThermostatPair(t *testing.T, cfg thermo.ThermostatConfig) *thermostatPair {
	t.Helper()
	return commissionedThermostat(t, func(*fabrictest.Site) thermo.ThermostatConfig { return cfg })
}

// writeSchedulesUnchecked is SchedulesAtomicWriteTest.ts:67-81 at effbe2151: the
// controller's whole-list write of Schedules from q — REPLACE-ALL and one
// append per schedule — and the status of each write request.
func (p *thermostatPair) writeSchedulesUnchecked(t *testing.T, q *fabrictest.Pair, schedules []tdef.ScheduleStruct) []contract.Status {
	t.Helper()
	ctx := parityCtx(t)
	ia, err := fabrictestseam.PairOf(q).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var statuses interaction.WriteStatuses
	err = p.site.Run(ctx, func(ctx context.Context) error {
		var werr error
		statuses, werr = ia.Write(ctx, []interaction.WriteRequest{{Path: p.attrPath(schedulesAttribute), Value: spec.List[tdef.ScheduleStruct](schedules)}}, interaction.WriteOptions{})
		return werr
	})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]contract.Status, len(statuses))
	for i, s := range statuses {
		out[i] = s.Status
	}
	return out
}

// readSchedules reads Schedules as q (cachedSchedules, read fresh).
func (p *thermostatPair) readSchedules(t *testing.T, q *fabrictest.Pair) []tdef.ScheduleStruct {
	t.Helper()
	d, err := fabrictest.Read(parityCtx(t), q, p.attrPath(schedulesAttribute))
	if err != nil {
		t.Fatal(err)
	}
	v, err := tdef.Definition.Attribute(schedulesAttribute).Decode(d.Value)
	if err != nil {
		t.Fatal(err)
	}
	return []tdef.ScheduleStruct(v.(spec.List[tdef.ScheduleStruct]))
}

// atomic invokes AtomicRequest of attrs from q and decodes the answer;
// BeginWrite carries a timeout of 5000 ms.
func (p *thermostatPair) atomic(t *testing.T, q *fabrictest.Pair, requestType tdef.AtomicRequestTypeEnum, attrs ...datatype.AttributeID) tdef.AtomicResponse {
	t.Helper()
	var timeout *uint16
	if requestType == beginWrite {
		timeout = timeoutMs(5000)
	}
	r, err := p.atomicRequest(parityCtx(t), q, requestType, attrs, timeout)
	if err != nil {
		t.Fatal(err)
	}
	return decodeAtomicResponse(t, r)
}

// scheduleReports is the subscribed controller's cache of Schedules: every
// value it received, in order.
type scheduleReports struct {
	mu      sync.Mutex
	reports [][]tdef.ScheduleStruct
}

func (r *scheduleReports) last() ([]tdef.ScheduleStruct, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reports) == 0 {
		return nil, false
	}
	return r.reports[len(r.reports)-1], true
}

// subscribeSchedules subscribes to Schedules from the pair's controller.
func (p *thermostatPair) subscribeSchedules(ctx context.Context, t *testing.T) *scheduleReports {
	t.Helper()
	r := &scheduleReports{}
	floor, ceiling := time.Duration(0), 60*time.Second
	_, err := fabrictest.Subscribe(ctx, p.pair, interaction.SubscribeRequest{
		Attributes:         []im.ConcreteAttributePath{p.attrPath(schedulesAttribute)},
		MinIntervalFloor:   interaction.Interval(floor),
		MaxIntervalCeiling: interaction.Interval(ceiling),
		Updated: func(_ context.Context, rep *interaction.Report) error {
			for i := range rep.Attributes {
				if rep.Attributes[i].Path.Attribute != schedulesAttribute {
					continue
				}
				if v, err := tdef.Definition.Attribute(schedulesAttribute).Decode(rep.Attributes[i].Value); err == nil {
					r.mu.Lock()
					r.reports = append(r.reports, []tdef.ScheduleStruct(v.(spec.List[tdef.ScheduleStruct])))
					r.mu.Unlock()
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// writeSchedulesPaths writes schedules from the pair's controller and
// returns the paths of the device's answer, one per write request.
func (p *thermostatPair) writeSchedulesPaths(t *testing.T, schedules []tdef.ScheduleStruct) []im.ConcreteAttributePath {
	t.Helper()
	ctx := parityCtx(t)
	ia, err := fabrictestseam.PairOf(p.pair).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var statuses interaction.WriteStatuses
	err = p.site.Run(ctx, func(ctx context.Context) error {
		var werr error
		statuses, werr = ia.Write(ctx, []interaction.WriteRequest{{Path: p.attrPath(schedulesAttribute), Value: spec.List[tdef.ScheduleStruct](schedules)}}, interaction.WriteOptions{})
		return werr
	})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]im.ConcreteAttributePath, len(statuses))
	for i, s := range statuses {
		out[i] = s.Path
	}
	return out
}

// invokeAs invokes cmd with fields from the pair's controller.
func invokeAs(t *testing.T, p *thermostatPair, cmd datatype.CommandID, fields spec.Encodable) (interaction.Result, error) {
	t.Helper()
	return fabrictest.Invoke(parityCtx(t), p.pair, p.ep, spec.CustomRequest{Cluster: tdef.ClusterID, Command: cmd, Fields: fields})
}

// schedulesEqual reports whether a and b encode alike.
func schedulesEqual(a, b []tdef.ScheduleStruct) bool {
	enc := func(l []tdef.ScheduleStruct) []byte {
		e := tlv.NewEncoder()
		spec.List[tdef.ScheduleStruct](l).EncodeTLV(e, tlv.AnonymousTag())
		out, _ := e.Bytes()
		return out
	}
	return bytes.Equal(enc(a), enc(b))
}
