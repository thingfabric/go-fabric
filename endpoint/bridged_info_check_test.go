// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"context"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestAssemblyRefusesBridgedInfoBeyondItsConstraint: a raw Spec's stated
// BridgedDeviceBasicInformation value, or its VendorName, beyond the
// generated definition's constraint refuses the assembly, naming the
// attribute; a value within it — counted in UTF-8 bytes, as matter.js's
// string constraint counts it (Bytes.utf8Length,
// packages/node/src/behavior/state/validation/constraint.ts:203-206 at
// 2fc8945be) — is served as stated. 32 × "ü" is 64 bytes and refused.
func TestAssemblyRefusesBridgedInfoBeyondItsConstraint(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 33)
	src := deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{dtServer{id: 0x0006}}}
	assemble := func(s Spec) (*Topology, error) {
		a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.StableKey, s.DeviceType, s.FriendlyName, s.Source = StringKey("lamp"), 0x0100, "Lamp", src
		return a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{s}}})
	}
	for name, s := range map[string]Spec{
		"ProductName": {BridgedBasicInformation: bdbidef.Patch{ProductName: &long}},
		"VendorName":  {VendorName: long},
	} {
		if _, err := assemble(s); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s of 33 code units: %v, want a refusal naming it", name, err)
		}
	}
	if _, err := assemble(Spec{VendorName: strings.Repeat("ü", 32)}); err == nil || !strings.Contains(err.Error(), "VendorName") {
		t.Errorf("VendorName of 64 bytes in 32 characters: %v, want a refusal naming it", err)
	}
	wide := strings.Repeat("ü", 16) // 32 bytes
	topo, err := assemble(Spec{VendorName: wide})
	if err != nil {
		t.Fatalf("VendorName of 32 bytes: %v", err)
	}
	var lamp *Endpoint
	for _, ep := range topo.Endpoints {
		if ep.SourceKey != nil && ep.SourceKey.String() == "lamp" {
			lamp = ep
		}
	}
	for _, srv := range ClusterServers(lamp) {
		if srv.MatterDescribe().ID != core.BridgedDeviceBasicInformationClusterID {
			continue
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), bdbidef.AttrVendorName); v != wide {
			t.Errorf("VendorName served %q, want the 32-byte value as stated", v)
		}
		return
	}
	t.Fatal("no BridgedDeviceBasicInformation server")
}

// TestBridgedInfoCheckIsTheServingEndpoints: the check is held only by a Spec
// that serves BridgedDeviceBasicInformation. A part — which serves no such
// cluster — assembles whatever its Spec states.
func TestBridgedInfoCheckIsTheServingEndpoints(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 40)
	src := func() contract.EndpointSource {
		return deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{dtServer{id: 0x0006}}}
	}
	a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{{
		StableKey: StringKey("owner"), DeviceType: 0x0100, FriendlyName: "Owner", Source: src(),
		Parts: []Spec{{
			StableKey: StringKey("part"), DeviceType: 0x0100, FriendlyName: "Part", Source: src(),
			VendorName: long, BridgedBasicInformation: bdbidef.Patch{ProductName: &long},
		}},
	}}}})
	if err != nil {
		t.Fatalf("a part's statements beyond the constraint: %v, want the assembly", err)
	}
}

// TestBridgedInfoCheckRefusesAnIdentity: a stated VendorID of 0 or above
// 0xFFF4 and a stated ProductID of 0 refuse the assembly, as matter.js's
// validateBasicInfoAttributes throws on them
// (basic-information-validators.ts:32-40 at 2fc8945be).
func TestBridgedInfoCheckRefusesAnIdentity(t *testing.T) {
	t.Parallel()
	vid0, vidHigh, pid0 := datatype.VendorID(0), datatype.VendorID(0xFFF5), uint16(0)
	for name, p := range map[string]bdbidef.Patch{
		"VendorID 0": {VendorId: &vid0}, "VendorID 0xFFF5": {VendorId: &vidHigh}, "ProductID 0": {ProductId: &pid0},
	} {
		a, err := New(newInternalFakeStore(), Config{Version: versiontest.Profile(), VendorID: 1, ProductID: 1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Assemble(context.Background(), []Snapshot{{Scope: "s", Endpoints: []Spec{{
			StableKey: StringKey("dev"), DeviceType: 0x0100, Source: deviceTypeSource{dt: 0x0100, servers: []contract.ClusterServer{dtServer{id: 0x0006}}},
			BridgedBasicInformation: p,
		}}}})
		if !errors.Is(err, core.ErrBridgedIdentity) {
			t.Errorf("%s: %v, want ErrBridgedIdentity", name, err)
		}
	}
}
