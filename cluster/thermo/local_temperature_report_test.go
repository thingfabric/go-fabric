// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package thermo_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	tdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// modelNotifier is a host model that says that something of its device changed.
type modelNotifier struct {
	mu  sync.Mutex
	cbs map[int]func(context.Context)
	n   int
}

func (m *modelNotifier) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cbs == nil {
		m.cbs = map[int]func(context.Context){}
	}
	id := m.n
	m.n++
	m.cbs[id] = cb
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.cbs, id)
	}
}

func (m *modelNotifier) fire() {
	m.mu.Lock()
	cbs := make([]func(context.Context), 0, len(m.cbs))
	for _, cb := range m.cbs {
		cbs = append(cbs, cb)
	}
	m.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

// TestHostChangeOfTheThermostatIsOneReport: what the host sets on the Thermostat
// advances the DataVersion once and reaches a subscriber in one report, also for
// a host whose model announces the same change through its own
// [contract.ChangeNotifier]: before the set, after it, or while it is told.
func TestHostChangeOfTheThermostatIsOneReport(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	model := &modelNotifier{}
	cfg := thermostatConfig(0, nil)
	cfg.Features = tdef.FeatureHeating
	srv := newServer(t, site, cfg)
	var whileTold func()
	srv.OnAttributeChange(func(context.Context, contract.Change) {
		if whileTold != nil {
			whileTold()
		}
	})
	d, err := device.NewThermostat(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey("thermo"), Name: "Living room"},
		tdef.Declare{HostServer: srv}, device.WithChangeNotifier(model))
	if err != nil {
		t.Fatal(err)
	}
	pair := site.CommissionedPair(fabrictest.PairOptions{Device: fabrictest.Topology{Bridged: []node.Endpoint{d}}})
	ep, _ := d.EndpointNumber()
	path := func(id datatype.AttributeID) im.ConcreteAttributePath {
		return im.ConcreteAttributePath{Endpoint: ep, Cluster: tdef.ClusterID, Attribute: id, HasEndpoint: true, HasCluster: true, HasAttribute: true}
	}
	var mu sync.Mutex
	reports := map[datatype.AttributeID]int{}
	sub, err := fabrictest.Subscribe(ctx, pair, interaction.SubscribeRequest{
		Attributes:       []im.ConcreteAttributePath{path(tdef.AttrLocalTemperature), path(tdef.AttrSystemMode)},
		MinIntervalFloor: interaction.Interval(0), MaxIntervalCeiling: interaction.Interval(time.Hour),
		Updated: func(_ context.Context, r *interaction.Report) error {
			mu.Lock()
			defer mu.Unlock()
			for _, id := range []datatype.AttributeID{tdef.AttrLocalTemperature, tdef.AttrSystemMode} {
				if _, ok := r.Value(ep, tdef.ClusterID, id); ok {
					reports[id]++
				}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	version := func() uint32 {
		v, err := fabrictest.Read(ctx, pair, path(tdef.AttrLocalTemperature))
		if err != nil {
			t.Fatal(err)
		}
		return uint32(*v.DataVersion)
	}
	temperature := func(set func(context.Context, *int16) error, v int16) func() error {
		return func() error { return set(ctx, &v) }
	}
	for _, tc := range []struct {
		name     string
		attr     datatype.AttributeID
		act      func() error
		told     func()
		advances uint32
	}{
		{"LocalTemperature", tdef.AttrLocalTemperature, temperature(srv.SetLocalTemperature, 2010), nil, 1},
		{"a measured temperature", tdef.AttrLocalTemperature, temperature(srv.SetMeasuredTemperature, 2020), nil, 1},
		{"the same again", tdef.AttrLocalTemperature, temperature(srv.SetLocalTemperature, 2020), nil, 0},
		{"the set, then the model's notifier", tdef.AttrLocalTemperature, func() error {
			defer model.fire()
			return temperature(srv.SetLocalTemperature, 2030)()
		}, nil, 1},
		{"the model's notifier, then the set", tdef.AttrLocalTemperature, func() error {
			model.fire()
			return temperature(srv.SetLocalTemperature, 2040)()
		}, nil, 1},
		{"the model's notifier while the set is told", tdef.AttrLocalTemperature, temperature(srv.SetLocalTemperature, 2050), model.fire, 1},
		{"SystemMode, then the model's notifier", tdef.AttrSystemMode, func() error {
			defer model.fire()
			return srv.SetSystemMode(ctx, tdef.SystemModeOff)
		}, nil, 1},
		{"the model's notifier alone", tdef.AttrLocalTemperature, func() error { model.fire(); return nil }, nil, 0},
	} {
		before := version()
		mu.Lock()
		clear(reports)
		mu.Unlock()
		whileTold = tc.told
		if err := pair.Device.Act(func(*node.Node) error { return tc.act() }); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		whileTold = nil
		if err := site.Step(ctx, 2*time.Second); err != nil {
			t.Fatal(err)
		}
		if got := version() - before; got != tc.advances {
			t.Errorf("%s: the DataVersion advanced %d times, want %d", tc.name, got, tc.advances)
		}
		mu.Lock()
		if got := reports[tc.attr]; got != int(tc.advances) {
			t.Errorf("%s: %d reports, want %d", tc.name, got, tc.advances)
		}
		mu.Unlock()
	}
}

var _ contract.ChangeNotifier = (*modelNotifier)(nil)
