// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"context"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
)

// TestBridgedBasicInformationServesWhatTheHostStated (review II,
// R2-P5-apidev-02, F-db021da0-28, decision 143): the device's address is
// never served as its SerialNumber; what the host states in
// Spec.BridgedBasicInformation is served, and nothing the module derives
// (W2-D5a); an empty
// NodeLabel it states included.
func TestBridgedBasicInformationServesWhatTheHostStated(t *testing.T) {
	t.Parallel()
	str := func(s string) *string { return &s }
	vid := datatype.VendorID(0x1234)
	for name, tc := range map[string]struct {
		stated bdbidef.Patch
		want   map[datatype.AttributeID]any // nil value: not served
	}{
		"nothing stated": {bdbidef.Patch{}, map[datatype.AttributeID]any{
			bdbidef.AttrSerialNumber: nil, bdbidef.AttrNodeLabel: nil, bdbidef.AttrProductName: nil, bdbidef.AttrProductLabel: nil, bdbidef.AttrVendorId: nil, bdbidef.AttrProductId: nil,
		}},
		"stated": {bdbidef.Patch{SerialNumber: str("SN-7"), NodeLabel: str(""), ProductName: str("Lamp"), VendorId: &vid, PartNumber: str("P-1")}, map[datatype.AttributeID]any{
			bdbidef.AttrSerialNumber: "SN-7", bdbidef.AttrNodeLabel: "", bdbidef.AttrProductName: "Lamp",
			bdbidef.AttrVendorId: datatype.VendorID(0x1234), bdbidef.AttrPartNumber: "P-1",
		}},
	} {
		a, err := endpoint.New(memstore.New(), endpoint.Config{VendorID: 0xFFF1, ProductID: 0x8001}, nil)
		if err != nil {
			t.Fatal(err)
		}
		spec := endpoint.Spec{
			StableKey: endpoint.StringKey("dev"), BridgedBasicInformation: tc.stated,
			DeviceType: contract.MeasurementClassDeviceType(contract.MeasurementFlow), Measurement: labelFlow{},
		}
		topo, err := a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{spec}}})
		if err != nil {
			t.Fatal(err)
		}
		ep := topo.Bridged()[0]
		d := endpoint.NewTopologyDispatcher(topo)
		for attr, want := range tc.want {
			res := d.Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{
				Endpoint: ep.ID, Cluster: bdbidef.ClusterID, Attribute: attr,
				HasEndpoint: true, HasCluster: true, HasAttribute: true,
			})
			if len(res) != 1 {
				t.Fatalf("%s: read 0x%04X: %d reports", name, attr, len(res))
			}
			switch {
			case want == nil && res[0].Status != contract.StatusUnsupportedAttribute:
				t.Errorf("%s: attribute 0x%04X = %v (status %v), want not served", name, attr, res[0].Value.Value, res[0].Status)
			case want != nil && (res[0].Status != contract.StatusSuccess || res[0].Value.Value != want):
				t.Errorf("%s: attribute 0x%04X = %v (status %v), want %v", name, attr, res[0].Value.Value, res[0].Status, want)
			}
		}
	}
}
