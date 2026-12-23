// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	tmdef "thingfabric.dev/go-fabric/cluster/spec/temperaturemeasurement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// clusterIDs are the cluster ids of servers, in order.
func clusterIDs(servers []contract.ClusterServer) []datatype.ClusterID {
	out := make([]datatype.ClusterID, 0, len(servers))
	for _, srv := range servers {
		out = append(out, srv.MatterDescribe().ID)
	}
	return out
}

// TestAMeasurementIsDeclaredAndSet: a sensor's measurement cluster is
// declared like any other cluster, and the host's reading reaches it
// through the typed Set — matter.js's host setting the measurement
// behavior's state, which its Datasource reports
// (packages/node/src/behavior/state/managed/Datasource.ts:1692-1711 at
// effbe2151). The endpoint conforms to its device type and reads the value the
// host set, with the host's origin.
func TestAMeasurementIsDeclaredAndSet(t *testing.T) {
	t.Parallel()
	lo, hi := int16(-4000), int16(12500)
	d, err := NewTemperatureSensor(context.Background(), testOptions("t"), tmdef.Declare{
		Initial: tmdef.Patch{MinMeasuredValue: new(spec.ValueOf(lo)), MaxMeasuredValue: new(spec.ValueOf(hi))},
	})
	if err != nil {
		t.Fatal(err)
	}
	temp := d.TemperatureMeasurement()
	var origin contract.Origin
	temp.OnChanged(func(_ context.Context, _ tmdef.State, c contract.Change) { origin = c.Origin })
	reading := int16(2150)
	if err := temp.Set(context.Background(), tmdef.Patch{MeasuredValue: new(spec.ValueOf(reading))}); err != nil {
		t.Fatal(err)
	}
	if origin != contract.OriginHostSet {
		t.Errorf("the reading reported %v, want OriginHostSet", origin)
	}
	topo := assemble(t, d.Device)
	ep := bridgedEndpoint(t, topo)
	for _, v := range endpoint.ValidateDeviceTypes(topo) {
		if v.Endpoint == ep.ID {
			t.Errorf("device-type violation: %v", v)
		}
	}
	for _, srv := range endpoint.ClusterServers(ep) {
		if srv.MatterDescribe().ID != tmdef.ClusterID {
			continue
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tmdef.AttrMeasuredValue); v != int16(2150) {
			t.Errorf("MeasuredValue %v (%T), want 2150", v, v)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), tmdef.AttrMinMeasuredValue); v != lo {
			t.Errorf("MinMeasuredValue %v, want %d", v, lo)
		}
	}
}

// bridgedEndpoint is the first bridged endpoint of topo.
func bridgedEndpoint(t *testing.T, topo *endpoint.Topology) *endpoint.Endpoint {
	t.Helper()
	for _, ep := range topo.Endpoints {
		if !ep.IsRoot() && !ep.IsAggregator() {
			return ep
		}
	}
	t.Fatal("no bridged endpoint")
	return nil
}
