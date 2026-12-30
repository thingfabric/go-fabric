// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint_test

import (
	"context"
	"slices"
	"testing"

	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBridgedBasicInformationServesWhatTheHostStated:
// the device's address is never served as its SerialNumber; what the
// host states in Spec.BridgedBasicInformation is served, and nothing the
// module derives; an empty NodeLabel it states included.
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
		a, err := endpoint.New(memstore.New(), endpoint.Config{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001}, nil)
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

// TestBridgedBasicInformationServesStatedZeros: a value the host states is
// served as stated, 0 and the empty string included, where the schema allows
// them; an attribute it leaves nil is not served. Mirrors matter.js
// packages/node/src/behavior/cluster/ValidatedElements.ts:252-278 at
// 2fc8945be, which lists an attribute whose state is not undefined.
func TestBridgedBasicInformationServesStatedZeros(t *testing.T) {
	t.Parallel()
	empty, desk := "", "Desk"
	stated := bdbidef.Patch{
		VendorName: &empty, ProductName: &empty, ProductLabel: &empty, PartNumber: &empty, ProductUrl: &empty, SerialNumber: &empty,
		HardwareVersion: new(uint16(0)), SoftwareVersion: new(uint32(0)), NodeLabel: &desk,
	}
	want := stated.AttributeValues()
	a, err := endpoint.New(memstore.New(), endpoint.Config{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001}, nil)
	if err != nil {
		t.Fatal(err)
	}
	assemble := func(st bdbidef.Patch) (*endpoint.Topology, error) {
		return a.Assemble(context.Background(), []endpoint.Snapshot{{Scope: "s", Endpoints: []endpoint.Spec{{
			StableKey: endpoint.StringKey("dev"), BridgedBasicInformation: st,
			DeviceType: contract.MeasurementClassDeviceType(contract.MeasurementFlow), Measurement: labelFlow{},
		}}}})
	}
	topo, err := assemble(stated)
	if err != nil {
		t.Fatal(err)
	}
	read := func(attr datatype.AttributeID) im.ReadResult {
		t.Helper()
		res := endpoint.NewTopologyDispatcher(topo).Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{
			Endpoint: topo.Bridged()[0].ID, Cluster: bdbidef.ClusterID, Attribute: attr,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		})
		if len(res) != 1 {
			t.Fatalf("read 0x%04X: %d reports", attr, len(res))
		}
		return res[0]
	}
	list, _ := read(0xFFFB).Value.Value.([]datatype.AttributeID)
	for attr, v := range want {
		if got := read(attr); got.Status != contract.StatusSuccess || got.Value.Value != v {
			t.Errorf("attribute 0x%04X = %v (status %v), want the stated %#v", attr, got.Value.Value, got.Status, v)
		}
		if len(list) > 0 && !slices.Contains(list, attr) {
			t.Errorf("attribute 0x%04X is not in the AttributeList", attr)
		}
	}
	for _, attr := range []datatype.AttributeID{bdbidef.AttrVendorId, bdbidef.AttrProductId, bdbidef.AttrHardwareVersionString, bdbidef.AttrManufacturingDate, bdbidef.AttrProductAppearance} {
		if got := read(attr); got.Status != contract.StatusUnsupportedAttribute {
			t.Errorf("attribute 0x%04X = %v (status %v), though the host states none", attr, got.Value.Value, got.Status)
		}
	}

	// Values the schema does not allow stay refused.
	for name, st := range map[string]bdbidef.Patch{
		"HardwareVersionString": {HardwareVersionString: &empty},
		"SoftwareVersionString": {SoftwareVersionString: &empty},
		"ManufacturingDate":     {ManufacturingDate: &empty},
		"VendorID":              {VendorId: new(datatype.VendorID(0))},
		"ProductID":             {ProductId: new(uint16(0))},
	} {
		if _, err := assemble(st); err == nil {
			t.Errorf("an empty %s was taken", name)
		}
	}
}
