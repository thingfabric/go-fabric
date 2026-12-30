// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

type fakeContact struct {
	mu    sync.Mutex
	cbs   []func(context.Context)
	value bool
}

func (*fakeContact) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementContact
}

func (s *fakeContact) MatterBoolValue(context.Context) (value, observed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, true
}

func (s *fakeContact) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	s.cbs = append(s.cbs, cb)
	s.mu.Unlock()
	return func() {}
}

func (s *fakeContact) set(v bool) {
	s.mu.Lock()
	s.value = v
	cbs := append([]func(context.Context){}, s.cbs...)
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

// TestBooleanStateChangeEvent ports matter.js
// packages/node/test/behaviors/boolean-state/BooleanStateServerTest.ts: the
// ChangeEvent feature is on by default and a StateValue change emits
// StateChange (event 0x00) carrying the new value; a notification that does
// not change the value emits nothing.
func TestBooleanStateChangeEvent(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		src := &fakeContact{}
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		snap := func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
				StableKey: endpoint.StringKey("contact"), DeviceType: 0x0015,
				FriendlyName: "Contact", Measurement: src,
			}}}})
		}
		b := newStartedBridgeWithSnapshotter(t, snap)
		b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
		var ep datatype.EndpointNumber
		for _, e := range b.Topology().Bridged() {
			ep = e.ID
		}
		count := func() int {
			return len(b.EventLog().Query(ep, 0x0045, 0x00, 0))
		}
		if fm, _ := readFeatureMap(t, b, ep); fm != 1 {
			t.Fatalf("BooleanState FeatureMap = %d, want 1 (ChangeEvent)", fm)
		}
		src.set(true)
		if n := count(); n != 1 {
			t.Fatalf("after a change: %d StateChange events, want 1", n)
		}
		src.set(true)
		if n := count(); n != 1 {
			t.Fatalf("after an unchanged notification: %d StateChange events, want still 1", n)
		}
	})
}

func readFeatureMap(t *testing.T, b *Bridge, ep datatype.EndpointNumber) (uint32, bool) {
	t.Helper()
	for _, srv := range endpoint.ClusterServers(b.Topology().FindByID(ep)) {
		if srv.MatterDescribe().ID == 0x0045 {
			v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFC)
			u, _ := v.(uint32)
			return u, ok
		}
	}
	return 0, false
}

// TestPathValuesReportOnlyMovedAttributes pins the change filter behind a
// source's notification: matter.js Datasource broadcasts only the
// properties whose value changed, so an unchanged attribute is not
// reported again (TC-FAN-3.2 counts the FanMode reports). The source is a
// temperature reading, whose server reads it on every read.
func TestPathValuesReportOnlyMovedAttributes(t *testing.T) {
	t.Parallel()
	src := &fakeTempSource{value: 20}
	asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	topo, err := asm.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
		StableKey: endpoint.StringKey("temp"), DeviceType: 0x0302,
		FriendlyName: "Temperature", Measurement: src,
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	ep := topo.Bridged()[0]
	measured := im.ConcreteAttributePath{Endpoint: ep.ID, Cluster: 0x0402, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	missing := im.ConcreteAttributePath{Endpoint: ep.ID, Cluster: 0x0402, Attribute: 0x7777, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	v := newPathValues(ep, []im.ConcreteAttributePath{measured, missing})
	if got := v.changed(); len(got) != 1 || got[0] != missing {
		t.Fatalf("nothing moved: %v, want only the unreadable path", got)
	}
	src.mu.Lock()
	src.value = 21
	src.mu.Unlock()
	if got := v.changed(); len(got) != 2 || got[0] != measured {
		t.Fatalf("MeasuredValue moved: %v, want it reported", got)
	}
	if got := v.changed(); len(got) != 1 {
		t.Fatalf("after the report: %v, want MeasuredValue quiet again", got)
	}
}

// fakeOccupancy is an occupancy reading of a PIR sensor, the projection's
// default selection (PassiveInfrared with OccupancyEvent).
type fakeOccupancy struct{ fakeContact }

func (*fakeOccupancy) MatterMeasurementClass() contract.MeasurementClass {
	return contract.MeasurementOccupancy
}

// TestOccupancyChangedEvent ports matter.js
// packages/node/test/behaviors/occupancy-sensing/OccupancySensingServerTest.ts:33-54
// at 2fc8945be on the server the measurement class materialises: with the OccupancyEvent
// feature an Occupancy change emits OccupancyChanged (event 0x00) carrying
// the new bitmap; a notification that does not change it emits nothing;
// a selection without the feature emits nothing.
func TestOccupancyChangedEvent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		src  interface {
			contract.BoolMeasurementSource
			set(bool)
		}
		want int
	}{
		{"OccupancyEvent", &fakeOccupancy{}, 1},
		{"without OccupancyEvent", &noEventOccupancy{}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
				if err != nil {
					t.Fatal(err)
				}
				snap := func(ctx context.Context) (*endpoint.Topology, error) {
					return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
						StableKey: endpoint.StringKey("occ"), DeviceType: 0x0107,
						FriendlyName: "Occupancy", Measurement: c.src,
					}}}})
				}
				b := newStartedBridgeWithSnapshotter(t, snap)
				b.AttachSubscriptionManager(subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil))
				var ep datatype.EndpointNumber
				for _, e := range b.Topology().Bridged() {
					ep = e.ID
				}
				count := func() int { return len(b.EventLog().Query(ep, 0x0406, 0x00, 0)) }
				c.src.set(true)
				if n := count(); n != c.want {
					t.Fatalf("after a change: %d OccupancyChanged events, want %d", n, c.want)
				}
				c.src.set(true)
				if n := count(); n != c.want {
					t.Fatalf("after an unchanged notification: %d OccupancyChanged events, want still %d", n, c.want)
				}
			})
		})
	}
}

// noEventOccupancy is an occupancy reading whose selection leaves the
// OccupancyEvent feature out.
type noEventOccupancy struct{ fakeOccupancy }

func (*noEventOccupancy) MatterOccupancySelection() contract.OccupancySelection {
	return contract.OccupancySelection{NoOccupancyEvent: true}
}
