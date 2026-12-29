// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/binding"
	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"
	"thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/cluster/spec/smokecoalarm"
	"thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type sink struct {
	writes []any
	err    error
}

func (s *sink) MatterWriteAttribute(_ context.Context, attrID datatype.AttributeID, value any) error {
	s.writes = append(s.writes, value)
	return s.err
}

type source map[datatype.AttributeID]any

func (s source) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	v, ok := s[attrID]
	return v, ok
}

type emitted struct {
	endpoint datatype.EndpointNumber
	cluster  datatype.ClusterID
	event    datatype.EventID
	data     any
	priority contract.EventPriority
}

type emitter struct{ events []emitted }

func (e *emitter) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, event datatype.EventID, data any, priority contract.EventPriority) {
	e.events = append(e.events, emitted{endpoint, clusterID, event, data, priority})
}

var products = spec.List[hepa.ReplacementProductStruct]{
	{ProductIdentifierType: hepa.ProductIdentifierTypeUpc, ProductIdentifierValue: "012345678905"},
}

// hepaServer is a server over a definition with a list attribute, a
// writable nullable one and a status-only command.
func hepaServer(t *testing.T, cfg specserver.Config) *specserver.Server {
	t.Helper()
	if cfg.Initial == nil {
		cfg.Initial = map[datatype.AttributeID]any{
			hepa.AttrCondition:              uint8(40),
			hepa.AttrChangeIndication:       hepa.ChangeIndicationCritical, // a generated enum type
			hepa.AttrReplacementProductList: products,
		}
	}
	if cfg.Handlers[hepa.CmdResetCondition] == nil {
		// ResetCondition is selected without a handler: the generated
		// behavior's unimplemented command, which the tests that invoke
		// it register with Handle.
		cfg.Unimplemented = true
	}
	srv, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{
		Features:   uint32(hepa.FeatureCondition | hepa.FeatureReplacementProductList),
		Attributes: []datatype.AttributeID{hepa.AttrLastChangedTime},
		Commands:   []datatype.CommandID{hepa.CmdResetCondition},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func TestNewServerRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		def  *spec.Cluster
		opts specserver.Selection
		cfg  specserver.Config
		want error
	}{
		{"no definition", nil, specserver.Selection{}, specserver.Config{}, specserver.ErrNoDefinition},
		{"unknown feature", hepa.Definition(versiontest.Profile()), specserver.Selection{Features: 1 << 3}, specserver.Config{}, spec.ErrUnknownFeature},
		{"fabric-scoped", binding.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{}, specserver.ErrFabricScoped},
		{"fabric-scoped by feature", icdmanagement.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(icdmanagement.FeatureCheckInProtocolSupport)}, specserver.Config{}, specserver.ErrFabricScoped},
		{"initial list too long", hepa.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepa.FeatureReplacementProductList)}, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrReplacementProductList: slices.Repeat(products, 6)}}, specserver.ErrInvalidValue},
		{"initial not served", hepa.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(1)}}, specserver.ErrNotServed},
		{"initial out of constraint", hepa.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(hepa.FeatureCondition)}, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(101)}}, specserver.ErrInvalidValue},
		{"initial enum without its feature", hepa.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Initial: map[datatype.AttributeID]any{hepa.AttrChangeIndication: hepa.ChangeIndicationWarning}}, specserver.ErrInvalidValue},
	}
	for _, tc := range cases {
		if _, err := specserver.New(tc.def, tc.opts, tc.cfg); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestServerRead(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{Source: source{hepa.AttrCondition: uint8(7)}})
	want := map[datatype.AttributeID]any{
		spec.AttrFeatureMap:       uint32(hepa.FeatureCondition | hepa.FeatureReplacementProductList),
		spec.AttrClusterRevision:  hepa.Definition(versiontest.Profile()).Revision,
		hepa.AttrCondition:        uint8(7), // the Source ahead of the stored 40
		hepa.AttrChangeIndication: uint8(hepa.ChangeIndicationCritical),
	}
	for id, w := range want {
		if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); !ok || got != w {
			t.Errorf("read 0x%04X = %#v (%v), want %#v", id, got, ok, w)
		}
	}
	if v, ok := srv.Value(hepa.AttrCondition); !ok || v != uint8(40) {
		t.Errorf("stored Condition %#v", v)
	}
	if l, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrReplacementProductList); !ok || !slices.Equal(l.(spec.List[hepa.ReplacementProductStruct]), products) {
		t.Errorf("ReplacementProductList %#v", l)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); !ok || v != nil {
		t.Errorf("LastChangedTime starts at its model default, null; got %#v (%v)", v, ok)
	}
	if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrInPlaceIndicator); ok {
		t.Errorf("an attribute not served is absent, got %#v", v)
	}
	if !slices.Equal(srv.MatterDescribe().Attributes, []datatype.AttributeID{0, 1, 2, 4, 5}) {
		t.Errorf("attributes %v", srv.MatterDescribe().Attributes)
	}
}

func TestServerWrite(t *testing.T) {
	t.Parallel()
	sk := &sink{}
	srv := hepaServer(t, specserver.Config{Sink: sk})
	var seen [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids) })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	v0 := srv.MatterDataVersion()
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(1000)); err != nil {
		t.Fatal(err)
	}
	v1 := srv.MatterDataVersion()
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); got != uint32(1000) || v1 == v0 {
		t.Errorf("after write: %#v, version %d → %d", got, v0, v1)
	}
	if len(seen) != 1 || !slices.Equal(seen[0], []datatype.AttributeID{hepa.AttrLastChangedTime}) {
		t.Errorf("notified %v", seen)
	}
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint32(1000)); err != nil || srv.MatterDataVersion() != v1 || len(seen) != 1 {
		t.Errorf("an equal write changes nothing: %v, %d notifications", err, len(seen))
	}
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); !ok || got != nil {
		t.Errorf("null write: %#v %v", got, ok)
	}
	if !slices.Equal(sk.writes, []any{uint32(1000), nil}) { // the equal write reaches no Sink
		t.Errorf("sink saw %#v", sk.writes)
	}

	sk.err = errors.New("flash")
	if _, err := srv.MatterWrite(ctx, hepa.AttrLastChangedTime, uint64(5)); !errors.Is(err, sk.err) {
		t.Errorf("sink refusal: %v", err)
	}
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrLastChangedTime); got != nil {
		t.Errorf("a refused write is stored: %#v", got)
	}
	for _, c := range []struct {
		attr   datatype.AttributeID
		value  any
		status contract.Status
	}{
		{hepa.AttrLastChangedTime, uint64(0xFFFFFFFF), contract.StatusConstraintError},
		{hepa.AttrLastChangedTime, "x", contract.StatusConstraintError},
		{hepa.AttrCondition, uint8(1), contract.StatusUnsupportedWrite},
		{hepa.AttrInPlaceIndicator, true, contract.StatusUnsupportedAttribute},
	} {
		if _, err := srv.MatterWrite(ctx, c.attr, c.value); statusOf(err) != c.status {
			t.Errorf("write 0x%04X = %v: %v", c.attr, c.value, err)
		}
	}
}

func TestServerSet(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	var seen [][]datatype.AttributeID
	srv.OnAttributeChange(func(_ context.Context, change contract.Change) { ids := change.Attributes; seen = append(seen, ids) })
	v0 := srv.MatterDataVersion()

	// The device changes a read-only attribute: Set checks the value, not
	// the access.
	if err := srv.Set(context.Background(), hepa.AttrCondition, 30); err != nil {
		t.Fatal(err)
	}
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); got != uint8(30) || srv.MatterDataVersion() == v0 {
		t.Errorf("after Set: %#v", got)
	}
	v1 := srv.MatterDataVersion()
	if err := srv.Set(context.Background(), hepa.AttrCondition, uint8(30)); err != nil || srv.MatterDataVersion() != v1 {
		t.Errorf("an equal value changes nothing: %v", err)
	}
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		hepa.AttrChangeIndication: hepa.ChangeIndicationOk,
		hepa.AttrCondition:        uint8(100),
		hepa.AttrLastChangedTime:  uint32(3),
	}); err != nil {
		t.Fatal(err)
	}
	if want := [][]datatype.AttributeID{{hepa.AttrCondition}, {hepa.AttrCondition, hepa.AttrChangeIndication, hepa.AttrLastChangedTime}}; len(seen) != 2 || !slices.Equal(seen[0], want[0]) || !slices.Equal(seen[1], want[1]) {
		t.Errorf("notified %v", seen)
	}
	if srv.MatterDataVersion() != v1+1 {
		t.Errorf("one bump per SetAttributes: %d → %d", v1, srv.MatterDataVersion())
	}

	for _, c := range []struct {
		name  string
		attr  datatype.AttributeID
		value any
		want  error
	}{
		{"constraint", hepa.AttrCondition, uint8(101), specserver.ErrInvalidValue},
		{"type", hepa.AttrCondition, "full", specserver.ErrInvalidValue},
		{"not nullable", hepa.AttrCondition, nil, specserver.ErrInvalidValue},
		{"enum without its feature", hepa.AttrChangeIndication, hepa.ChangeIndicationWarning, specserver.ErrInvalidValue},
		{"not served", hepa.AttrInPlaceIndicator, true, specserver.ErrNotServed},
		{"not defined", 0x30, true, specserver.ErrNotServed},
	} {
		if err := srv.Set(context.Background(), c.attr, c.value); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// A refused value in a batch stores none of the batch.
	if err := srv.SetAttributes(context.Background(), specbase.Values{hepa.AttrCondition: uint8(1), hepa.AttrChangeIndication: uint8(9)}); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("batch: %v", err)
	}
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); got != uint8(100) || len(seen) != 2 {
		t.Errorf("a refused batch changed Condition to %#v", got)
	}
}

// TestServerSetPeers holds a constraint naming sibling attributes
// ("minMeasuredValue to maxMeasuredValue") to their current values, and a
// signed value to the width of its type.
func TestServerSetPeers(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(temperaturemeasurement.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{
		Initial: map[datatype.AttributeID]any{
			temperaturemeasurement.AttrMinMeasuredValue: int16(-1000),
			temperaturemeasurement.AttrMaxMeasuredValue: int16(4000),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Set(context.Background(), temperaturemeasurement.AttrMeasuredValue, 2150); err != nil {
		t.Fatal(err)
	}
	if got, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), temperaturemeasurement.AttrMeasuredValue); got != int16(2150) {
		t.Errorf("MeasuredValue %#v", got)
	}
	if err := srv.Set(context.Background(), temperaturemeasurement.AttrMeasuredValue, int64(4001)); !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("above maxMeasuredValue: %v", err)
	}
	if err := srv.Set(context.Background(), temperaturemeasurement.AttrMeasuredValue, nil); err != nil {
		t.Errorf("null: %v", err)
	}
}

func TestServerInvoke(t *testing.T) {
	t.Parallel()
	srv := hepaServer(t, specserver.Config{})
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := srv.MatterInvoke(ctx, hepa.CmdResetCondition, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("accepted, no handler: %v", err)
	}
	var got any
	srv.Handle(hepa.CmdResetCondition, func(_ context.Context, fields any) (any, error) {
		got = fields
		return nil, srv.Set(context.Background(), hepa.AttrCondition, uint8(100))
	})
	if resp, err := srv.MatterInvoke(ctx, hepa.CmdResetCondition, hepa.ResetConditionRequest{}); err != nil || resp != nil {
		t.Fatalf("ResetCondition: %v %v", resp, err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); got != (hepa.ResetConditionRequest{}) || v != uint8(100) {
		t.Errorf("handler saw %#v; Condition %#v", got, v)
	}
	srv.Handle(0x01, func(context.Context, any) (any, error) { return "never", nil })
	if _, err := srv.MatterInvoke(ctx, 0x01, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("not accepted, handler registered: %v", err)
	}

	minimal, err := specserver.New(hepa.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{})
	if err != nil {
		t.Fatal(err)
	}
	minimal.Handle(hepa.CmdResetCondition, func(context.Context, any) (any, error) { return nil, nil })
	if _, err := minimal.MatterInvoke(ctx, hepa.CmdResetCondition, nil); statusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("optional command not declared: %v", err)
	}
}

// TestServerEvents runs a definition with a command and events, emitted on
// a named endpoint ([specserver.SelfHeld.Emit]): an event carries the
// definition's priority, one outside EventList is refused.
func TestServerEvents(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(smokecoalarm.Definition(versiontest.Profile()), specserver.Selection{
		Features: uint32(smokecoalarm.FeatureSmokeAlarm),
		Commands: []datatype.CommandID{smokecoalarm.CmdSelfTestRequest},
	}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	held := specserver.NewSelfHeld(srv)
	if err := held.Emit(context.Background(), 1, smokecoalarm.EventLowBattery, smokecoalarm.LowBatteryEvent{}); err != nil {
		t.Errorf("without an emitter the event is dropped: %v", err)
	}
	em := &emitter{}
	srv.SetMatterEventEmitter(em)
	ev := smokecoalarm.SmokeAlarmEvent{AlarmSeverityLevel: smokecoalarm.AlarmStateCritical}
	if err := held.Emit(context.Background(), 3, smokecoalarm.EventSmokeAlarm, ev); err != nil {
		t.Fatal(err)
	}
	if err := held.Emit(context.Background(), 3, smokecoalarm.EventAllClear, smokecoalarm.AllClearEvent{}); err != nil {
		t.Fatal(err)
	}
	want := []emitted{
		{3, smokecoalarm.ClusterID, smokecoalarm.EventSmokeAlarm, ev, contract.EventPriorityCritical},
		{3, smokecoalarm.ClusterID, smokecoalarm.EventAllClear, smokecoalarm.AllClearEvent{}, contract.EventPriorityInfo},
	}
	if !slices.Equal(em.events, want) {
		t.Errorf("emitted %+v", em.events)
	}
	for _, id := range []uint32{uint32(smokecoalarm.EventCoAlarm), uint32(smokecoalarm.EventAlarmMuted), 0x20} {
		if err := held.Emit(context.Background(), 3, datatype.EventID(id), nil); !errors.Is(err, specserver.ErrNotEmitted) {
			t.Errorf("event 0x%02X: %v", id, err)
		}
	}
	if len(em.events) != 2 {
		t.Errorf("a refused event reached the emitter: %+v", em.events)
	}

	srv.Handle(smokecoalarm.CmdSelfTestRequest, func(context.Context, any) (any, error) {
		return nil, srv.Set(context.Background(), smokecoalarm.AttrTestInProgress, true)
	})
	if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), smokecoalarm.CmdSelfTestRequest, nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), smokecoalarm.AttrTestInProgress); v != true {
		t.Errorf("TestInProgress %#v", v)
	}
	if !slices.Equal(srv.MatterDescribe().Events, []datatype.EventID{0, 2, 3, 4, 5, 10}) {
		t.Errorf("EventList %v", srv.MatterDescribe().Events)
	}
}

// TestSourceOnly: with [specserver.Config.SourceOnly] a read the Source does not
// answer has no value; without it the stored one is served.
func TestSourceOnly(t *testing.T) {
	t.Parallel()
	for _, only := range []bool{false, true} {
		srv := hepaServer(t, specserver.Config{
			Source: source{}, SourceOnly: only, Initial: map[datatype.AttributeID]any{hepa.AttrCondition: uint8(3)},
		})
		if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), hepa.AttrCondition); ok == only || only && v != nil {
			t.Errorf("SourceOnly %v: read %v (%v)", only, v, ok)
		}
	}
}
