// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestZeroSubjectIsRefusedByTheDispatcher: the zero contract.Subject is no
// one, and neither is a subject whose AuthMode the contract does not name.
// Every entry of the dispatcher refuses it before a server is reached — a
// concrete path answers UnsupportedAccess, a wildcard selects nothing —
// and the access check grants it nothing, even with an entry that grants
// every CASE subject of the fabric.
func TestZeroSubjectIsRefusedByTheDispatcher(t *testing.T) {
	t.Parallel()
	srv := &fakeServerFull{id: 0x0006, readVal: true, readOK: true}
	d := NewTopologyDispatcher(&Topology{
		Version:   versiontest.Profile(),
		Endpoints: []*Endpoint{rootEndpointWith(srv), {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}},
		VendorID:  0xFFF1, ProductID: 0x8000,
	})
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})
	ctx := context.Background()
	// The zero subject, and a subject whose AuthMode is none the contract
	// names (before, only AuthModeNone was refused).
	for name, zero := range map[string]contract.Subject{
		"zero":                   {},
		"out-of-range auth mode": {AuthMode: datatype.AuthMode(9), Fabric: 1, NodeID: 0x1234},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			attr := concreteAttrPath(0, 0x0006, 0x0000)
			cmd := concreteCmdPath(0, 0x0006, 0x02)

			if res := d.Read(ctx, zero, attr); len(res) != 1 || res[0].Status != contract.StatusUnsupportedAccess {
				t.Errorf("Read = %+v, want UnsupportedAccess", res)
			}
			if res := d.Read(ctx, zero, im.ConcreteAttributePath{Cluster: 0x0006, HasCluster: true}); len(res) != 0 {
				t.Errorf("wildcard Read = %+v, want nothing", res)
			}
			if got := d.AttributePathStatus(ctx, zero, attr); got != contract.StatusUnsupportedAccess {
				t.Errorf("AttributePathStatus = %v, want UnsupportedAccess", got)
			}
			if res := d.ReadAtEndpoint(ctx, zero, im.ConcreteAttributePath{Cluster: 0x0006, HasCluster: true}, 0); len(res) != 0 {
				t.Errorf("ReadAtEndpoint = %+v, want nothing", res)
			}
			if res := d.Write(ctx, zero, concreteAttrPath(0, 0x0006, 0x4001), im.AttributeValue{Value: uint16(1)}); len(res) != 1 || res[0].Status != contract.StatusUnsupportedAccess {
				t.Errorf("Write = %+v, want UnsupportedAccess", res)
			}
			if res := d.WriteAuthorized(ctx, zero, concreteAttrPath(0, 0x0006, 0x4001), im.AttributeValue{Value: uint16(1)}, nil); len(res) != 1 || res[0].Status != contract.StatusUnsupportedAccess {
				t.Errorf("WriteAuthorized = %+v, want UnsupportedAccess", res)
			}
			if res := d.Invoke(ctx, zero, cmd, nil); res.Status != contract.StatusUnsupportedAccess {
				t.Errorf("Invoke = %+v, want UnsupportedAccess", res)
			}
			wildcard := im.WildcardCommandPath{Cluster: 0x0006, Command: 0x02}
			for _, res := range d.InvokeAuthorized(ctx, zero, wildcard, nil, nil) {
				if res.Status != contract.StatusUnsupportedAccess {
					t.Errorf("InvokeAuthorized = %+v, want UnsupportedAccess or nothing", res)
				}
			}
			if got := d.CheckACL(ctx, zero, 0, 0x0006, 1); got != contract.StatusUnsupportedAccess {
				t.Errorf("CheckACL(zero subject) = %v, want UnsupportedAccess", got)
			}
		})
	}
	fabricOnly := contract.Subject{Fabric: 1, NodeID: 0x1234}
	if got := d.CheckACL(ctx, fabricOnly, 0, 0x0006, 1); got != contract.StatusUnsupportedAccess {
		t.Errorf("CheckACL(fabric without an auth mode) = %v, want UnsupportedAccess", got)
	}
	// The control: the same request of a CASE subject of the fabric passes.
	if got := d.CheckACL(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x1234}, 0, 0x0006, 1); got != contract.StatusSuccess {
		t.Errorf("control: CheckACL(CASE subject) = %v, want Success", got)
	}
}
