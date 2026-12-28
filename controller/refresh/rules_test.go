// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	generaldiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	threaddiagdef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/internal/clientseam"
	"thingfabric.dev/go-fabric/controller/refresh"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/fabrictest"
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

// TestServiceOnASite: a device never reports its UpTime; a service with a
// rule for it keeps the image current, and one without rules reads nothing.
func TestServiceOnASite(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	dev := site.AddDevice(fabrictest.Topology{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	var c *controller.Controller
	var n *client.Node
	if err := site.Run(ctx, func(ctx context.Context) (err error) {
		if c, err = controller.New(ctx, cfg); err != nil {
			return err
		}
		code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
		if err != nil {
			return err
		}
		n, err = c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = site.Run(ctx, c.Close)
	})
	upTime := func() uint64 {
		v, _ := n.Endpoint(0).Cluster(generaldiagdef.ClusterID).Decoded(generaldiagdef.AttrUpTime)
		s, _ := v.(uint64)
		return s
	}
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	pass := func(d time.Duration) {
		t.Helper()
		if err := site.Run(ctx, func(ctx context.Context) error { clock.Sleep(c.Clock(), d, ctx.Done()); return ctx.Err() }); err != nil {
			t.Fatal(err)
		}
	}
	before := upTime()
	none := refresh.New(c, refresh.Config{})
	pass(10 * time.Minute)
	none.Close()
	if got := upTime(); got != before {
		t.Fatalf("UpTime moved from %d to %d without a rule", before, got)
	}
	svc := refresh.New(c, refresh.Config{Rules: []refresh.Rule{refresh.ChangesOmitted(time.Minute, generaldiagdef.ClusterID)}})
	pass(7 * time.Minute)
	first := upTime()
	if first < before+uint64((10*time.Minute).Seconds()) {
		t.Errorf("UpTime %d after the first round, %d before", first, before)
	}
	pass(2 * time.Minute)
	if got := upTime(); got <= first {
		t.Errorf("UpTime %d after the second round, %d after the first", got, first)
	}
	svc.Close()
	last := upTime()
	pass(5 * time.Minute)
	if got := upTime(); got != last {
		t.Errorf("UpTime moved from %d to %d after Close", last, got)
	}
}
