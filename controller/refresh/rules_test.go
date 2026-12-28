// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	generaldiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	threaddiagdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/clientseam"
	"thingfabric.dev/go-fabric/controller/refresh"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/tlv"
)

type number uint64

func (v number) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) { e.PutUint(tag, uint64(v)) }

// ids is a list of numbers.
type ids []datatype.AttributeID

func (v ids) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) {
	e.StartArray(tag)
	for _, id := range v {
		e.PutUint(tlv.AnonymousTag(), uint64(id))
	}
	_ = e.EndContainer()
}

// loadNode is a node whose image holds the values, its endpoints parts of the
// root.
func loadNode(t *testing.T, values map[datatype.EndpointNumber]map[datatype.ClusterID]map[datatype.AttributeID]spec.Encodable) *client.Node {
	t.Helper()
	st := &client.MemoryStore{}
	if root := values[0]; root != nil {
		var parts ids
		for ep := range values {
			if ep != 0 {
				parts = append(parts, datatype.AttributeID(ep))
				values[ep][descriptor.ClusterID] = map[datatype.AttributeID]spec.Encodable{descriptor.AttrPartsList: ids{}}
			}
		}
		root[descriptor.ClusterID] = map[datatype.AttributeID]spec.Encodable{descriptor.AttrPartsList: parts}
	}
	for ep, clusters := range values {
		for id, attrs := range clusters {
			raw := map[datatype.AttributeID][]byte{}
			for a, v := range attrs {
				e := tlv.NewEncoder()
				v.EncodeTLV(e, tlv.AnonymousTag())
				b, err := e.Bytes()
				if err != nil {
					t.Fatal(err)
				}
				raw[a] = b
			}
			if err := st.Save(t.Context(), "n", ep, id, raw, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	n, err := clientseam.Load[*client.Node](t.Context(), "n", client.Store(st))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestThreadTablesParityMatterjsServer are the threadDetailPaths cases of
// matterjs-server's packages/ws-controller/test/ThreadDetailsPollerTest.ts at
// 9df552b, by name.
func TestThreadTablesParityMatterjsServer(t *testing.T) {
	t.Parallel()
	const thread, wifi = uint64(netcommdef.FeatureThreadNetworkInterface), uint64(netcommdef.FeatureWiFiNetworkInterface)
	neighbours := client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrNeighborTable)
	routes := client.AttributeAt(0, threaddiagdef.ClusterID, threaddiagdef.AttrRouteTable)
	interfaces := client.AttributeAt(0, generaldiagdef.ClusterID, generaldiagdef.AttrNetworkInterfaces)
	type clusters = map[datatype.ClusterID]map[datatype.AttributeID]spec.Encodable
	tables := map[datatype.AttributeID]spec.Encodable{threaddiagdef.AttrNeighborTable: ids{}, threaddiagdef.AttrRouteTable: ids{}}
	links := map[datatype.AttributeID]spec.Encodable{generaldiagdef.AttrNetworkInterfaces: ids{}}
	network := func(f uint64) map[datatype.AttributeID]spec.Encodable {
		return map[datatype.AttributeID]spec.Encodable{spec.AttrFeatureMap: number(f)}
	}
	for _, c := range []struct {
		name string
		root clusters
		want []client.AttributePath
	}{
		{"selects the topology attributes of a Thread node", clusters{netcommdef.ClusterID: network(thread), threaddiagdef.ClusterID: tables, generaldiagdef.ClusterID: links}, []client.AttributePath{neighbours, routes, interfaces}},
		{"omits NetworkInterfaces when the node does not expose it", clusters{netcommdef.ClusterID: network(thread), threaddiagdef.ClusterID: tables}, []client.AttributePath{neighbours, routes}},
		{"returns nothing for a node on another network type", clusters{netcommdef.ClusterID: network(wifi), generaldiagdef.ClusterID: links}, nil},
		{"returns nothing for a node whose network type is unknown", clusters{threaddiagdef.ClusterID: tables}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := loadNode(t, map[datatype.EndpointNumber]clusters{0: c.root})
			if got := refresh.ThreadTables().Select(n); !slices.Equal(got, c.want) {
				t.Errorf("selected %v, want %v", got, c.want)
			}
		})
	}
}

// TestChangesOmitted: the attributes with the quality, of the clusters named
// and as far as the node lists them; nothing by default.
func TestChangesOmitted(t *testing.T) {
	t.Parallel()
	n := loadNode(t, map[datatype.EndpointNumber]map[datatype.ClusterID]map[datatype.AttributeID]spec.Encodable{0: {
		generaldiagdef.ClusterID: {
			generaldiagdef.AttrRebootCount: number(1), generaldiagdef.AttrUpTime: number(5),
			spec.AttrAttributeList: ids{generaldiagdef.AttrRebootCount, generaldiagdef.AttrUpTime},
		},
		threaddiagdef.ClusterID: {threaddiagdef.AttrOverrunCount: number(0)},
	}})
	if got := refresh.ChangesOmitted(time.Hour).Select(n); len(got) != 0 {
		t.Errorf("without a cluster: %v", got)
	}
	want := []client.AttributePath{client.AttributeAt(0, generaldiagdef.ClusterID, generaldiagdef.AttrUpTime)}
	if got := refresh.ChangesOmitted(time.Hour, generaldiagdef.ClusterID, 0x0006).Select(n); !slices.Equal(got, want) {
		t.Errorf("selected %v, want %v", got, want)
	}
}

// silentPlug serves the vendor's cluster and tells nobody when its value
// moves: neither a report nor a new data version.
type silentPlug struct{ watt atomic.Uint32 }

func (p *silentPlug) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: plugCluster, Attributes: []datatype.AttributeID{plugWatt}}
}

func (p *silentPlug) MatterRead(_ context.Context, id datatype.AttributeID) (any, bool) {
	if id != plugWatt {
		return nil, false
	}
	return p.watt.Load(), true
}

func (p *silentPlug) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, errors.ErrUnsupported
}

func (p *silentPlug) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, errors.ErrUnsupported
}

// onSite is a controller on a site and a device it has not paired yet.
type onSite struct {
	t    *testing.T
	ctx  context.Context //nolint:containedctx // the test's
	site *fabrictest.Site
	dev  *fabrictest.Device
	c    *controller.Controller
}

func newOnSite(t *testing.T, topo fabrictest.Topology) *onSite {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	s := &onSite{t: t, ctx: ctx, site: fabrictest.NewSite(t, fabrictest.Options{})}
	s.dev = s.site.AddDevice(topo)
	cfg := s.site.ControllerConfig(fabrictest.ControllerOptions{})
	s.run(func(ctx context.Context) (err error) { s.c, err = controller.New(ctx, cfg); return err })
	t.Cleanup(func() { _ = s.site.Run(ctx, s.c.Close) })
	return s
}

func (s *onSite) run(f func(context.Context) error) {
	s.t.Helper()
	if err := s.site.Run(s.ctx, f); err != nil {
		s.t.Fatal(err)
	}
}

// pass lets d of the site's time pass.
func (s *onSite) pass(d time.Duration) {
	s.t.Helper()
	s.run(func(ctx context.Context) error { clock.Sleep(s.c.Clock(), d, ctx.Done()); return ctx.Err() })
}

// pair commissions the device and waits for its subscription.
func (s *onSite) pair() *client.Node {
	s.t.Helper()
	code, err := setup.ManualCode(s.dev.Discriminator(), s.dev.Passcode())
	if err != nil {
		s.t.Fatal(err)
	}
	var n *client.Node
	s.run(func(ctx context.Context) (err error) {
		n, err = s.c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	if err := s.site.Eventually(s.ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// TestServiceFollowsTheNodes: a node paired after New is read, one that left
// the fabric is not asked about any more, and a closed controller gives a
// service that does nothing.
func TestServiceFollowsTheNodes(t *testing.T) {
	t.Parallel()
	s := newOnSite(t, fabrictest.Topology{})
	var asked atomic.Int32
	rule := refresh.Rule{Name: "asked", Select: func(*client.Node) []client.AttributePath {
		asked.Add(1)
		return []client.AttributePath{client.AttributeAt(0, generaldiagdef.ClusterID, generaldiagdef.AttrUpTime)}
	}}
	svc := refresh.New(s.c, refresh.Config{Rules: []refresh.Rule{rule}})
	defer func() { _ = svc.Close(s.ctx) }()
	n := s.pair()
	before := asked.Load()
	s.pass(2 * time.Minute)
	if asked.Load() == before {
		t.Error("a node paired after New is not read")
	}
	s.run(func(ctx context.Context) error { return s.c.Registry().Decommission(ctx, n) })
	before = asked.Load()
	s.pass(5 * time.Minute)
	if got := asked.Load(); got != before {
		t.Errorf("a decommissioned node was asked about %d times", got-before)
	}
	s.run(svc.Close)
	s.run(s.c.Close)
	s.run(refresh.New(s.c, refresh.Config{Rules: []refresh.Rule{rule}}).Close)
}

// timers counts the timers of a clock that are armed.
type timers struct {
	clock.Clock

	armed atomic.Int32
}

type countedTimer struct {
	clock.Timer

	done func()
}

func (t countedTimer) Stop() bool { t.done(); return t.Timer.Stop() }

func (c *timers) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.armed.Add(1)
	done := sync.OnceFunc(func() { c.armed.Add(-1) })
	return countedTimer{c.Clock.AfterFunc(d, func() { done(); f() }), done}
}

// TestServiceOutlivesItsController: a controller that closes before the
// service leaves no timer of it armed.
func TestServiceOutlivesItsController(t *testing.T) {
	t.Parallel()
	s := newOnSite(t, fabrictest.Topology{})
	clk := &timers{Clock: s.c.Clock()}
	svc := refresh.New(s.c, refresh.Config{Clock: clk, Rules: []refresh.Rule{refresh.ChangesOmitted(time.Hour, generaldiagdef.ClusterID)}})
	defer func() { _ = svc.Close(s.ctx) }()
	s.pair()
	if err := s.site.Eventually(s.ctx, "a round is armed", func() bool { return clk.armed.Load() == 1 }); err != nil {
		t.Fatal(err)
	}
	s.run(s.c.Close)
	// Not at once: a round that fires is no longer armed either, for a moment.
	s.pass(150 * time.Minute)
	if got := clk.armed.Load(); got != 0 {
		t.Errorf("%d timers armed after the controller closed", got)
	}
}

// TestServiceOnASite: two values a device never reports, its UpTime and the
// vendor's. A service with a rule for them keeps the image current; one
// without rules reads nothing.
func TestServiceOnASite(t *testing.T) {
	t.Parallel()
	plug := &silentPlug{}
	plug.watt.Store(1)
	s := newOnSite(t, fabrictest.Topology{Bridged: []node.Endpoint{fabrictest.Endpoint("plug", 0x0302, plug)}})
	c, n, pass := s.c, s.pair(), s.pass
	upTime := func() uint64 {
		v, _ := n.Endpoint(0).Cluster(generaldiagdef.ClusterID).Decoded(generaldiagdef.AttrUpTime)
		s, _ := v.(uint64)
		return s
	}
	watt := func() uint64 {
		for _, ep := range n.Endpoints() {
			if v, ok := ep.Cluster(plugCluster).Value(plugWatt); ok {
				w, _ := spec.DecodeUint[uint64](32)(v)
				return w
			}
		}
		return 0
	}
	before := upTime()
	plug.watt.Store(2)
	none := refresh.New(c, refresh.Config{})
	pass(10 * time.Minute)
	s.run(none.Close)
	if got := upTime(); got != before || watt() != 1 {
		t.Fatalf("without a rule: UpTime %d after %d, watt %d after 1", got, before, watt())
	}
	svc := refresh.New(c, refresh.Config{Rules: []refresh.Rule{refresh.ChangesOmitted(time.Minute, generaldiagdef.ClusterID), plugRule()}})
	pass(7 * time.Minute)
	first := upTime()
	if first < before+uint64((10*time.Minute).Seconds()) {
		t.Errorf("UpTime %d after the first round, %d before", first, before)
	}
	if got := watt(); got != 2 {
		t.Errorf("watt %d after the first round, want 2", got)
	}
	pass(2 * time.Minute)
	if got := upTime(); got <= first {
		t.Errorf("UpTime %d after the second round, %d after the first", got, first)
	}
	s.run(svc.Close)

	plug.watt.Store(3)
	everywhere := client.AttributePath{Cluster: plugCluster, HasCluster: true, Attribute: plugWatt, HasAttribute: true}
	svc = refresh.New(c, refresh.Config{Rules: []refresh.Rule{{Name: "every endpoint", Select: func(*client.Node) []client.AttributePath {
		return []client.AttributePath{everywhere}
	}}}})
	pass(time.Minute)
	s.run(svc.Close)
	if got := watt(); got != 3 {
		t.Errorf("watt %d after a read of every endpoint, want 3", got)
	}
	last := upTime()
	pass(5 * time.Minute)
	if got := upTime(); got != last {
		t.Errorf("UpTime moved from %d to %d after Close", last, got)
	}
}
