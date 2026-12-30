// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/internal/versiontest"

	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// The core servers that hold fabric-scoped lists read them for a context
// without a subject as for no fabric (contract.Subject.FabricView): no
// entry, while the node itself (contract.InternalSubject) sees every
// fabric's entries. Each test reads both, so an empty fixture cannot pass
// for the first.

// TestAccessControlReadWithoutSubjectShowsNoEntry: Acl and Extension read
// with a bare context are empty.
func TestAccessControlReadWithoutSubjectShowsNoEntry(t *testing.T) {
	t.Parallel()
	storeFake := &listingACLStore{aclStoreWithEntries{entries: []mstore.ACLEntry{
		{FabricIndex: 1, Privilege: 5, AuthMode: 2, Subjects: []uint64{0xCAFE}},
		{FabricIndex: 2, Privilege: 5, AuthMode: 2, Subjects: []uint64{0xBEEF}},
	}}}
	ac, err := core.NewAccessControl(context.Background(), core.AccessControlConfig{Version: versiontest.Profile(), Store: storeFake})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	local, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok || len(local.([]acldef.AccessControlEntryStruct)) == 0 {
		t.Fatalf("local Acl read = %v (%v), want the seeded entries", local, ok)
	}
	v, ok := ac.MatterRead(context.Background(), 0x0000)
	if !ok {
		t.Fatal("Acl read without a subject: ok=false, want an empty list")
	}
	if got := v.([]acldef.AccessControlEntryStruct); len(got) != 0 {
		t.Fatalf("Acl read without a subject = %+v, want no entry", got)
	}
	// Extension: one entry, written on fabric 1.
	case1 := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0xCAFE, FabricFiltered: true})
	if _, err := ac.MatterWrite(case1, 0x0001, []acldef.AccessControlExtensionStruct{{Data: encodeExtensionTLV(t), FabricIndex: 1}}); err != nil {
		t.Fatalf("Extension write on fabric 1: %v", err)
	}
	if v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001); !ok || len(v.([]acldef.AccessControlExtensionStruct)) != 1 {
		t.Fatalf("local Extension read = %v (%v), want the written entry", v, ok)
	}
	v, ok = ac.MatterRead(context.Background(), 0x0001)
	if !ok {
		t.Fatal("Extension read without a subject: ok=false, want an empty list")
	}
	if got := v.([]acldef.AccessControlExtensionStruct); len(got) != 0 {
		t.Fatalf("Extension read without a subject = %+v, want no entry", got)
	}
}

// TestBindingReadWithoutSubjectShowsNoEntry: Binding read with a bare
// context is empty.
func TestBindingReadWithoutSubjectShowsNoEntry(t *testing.T) {
	t.Parallel()
	b := sourcedBinding()
	local := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := b.MatterWrite(local, 0x0000, []bindingdef.TargetStruct{
		{Node: new(datatype.NodeID(1)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(0x0006)), FabricIndex: 1},
		{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(4)), Cluster: new(datatype.ClusterID(0x0006)), FabricIndex: 2},
	}); err != nil {
		t.Fatalf("local MatterWrite: %v", err)
	}
	if v, ok := b.MatterRead(local, 0x0000); !ok || len(v.([]bindingdef.TargetStruct)) != 2 {
		t.Fatalf("local Binding read = %v (%v), want both entries", v, ok)
	}
	v, ok := b.MatterRead(context.Background(), 0x0000)
	if !ok {
		t.Fatal("Binding read without a subject: ok=false, want an empty list")
	}
	if got := v.([]bindingdef.TargetStruct); len(got) != 0 {
		t.Fatalf("Binding read without a subject = %+v, want no entry", got)
	}
}

// TestOpcredsReadWithoutSubjectShowsNoEntry: NOCs and Fabrics read with a
// bare context are empty, and CurrentFabricIndex is 0.
func TestOpcredsReadWithoutSubjectShowsNoEntry(t *testing.T) {
	t.Parallel()
	local := contract.WithSubject(context.Background(), contract.InternalSubject())
	oc := newOpcreds(t)
	commissionTestFabric(local, t, oc)
	if v, ok := oc.MatterRead(local, 0x0001); !ok || len(v.([]opcredsdef.FabricDescriptorStruct)) == 0 {
		t.Fatalf("local Fabrics read = %v (%v), want the commissioned fabric", v, ok)
	}
	if v, ok := oc.MatterRead(local, 0x0000); !ok || len(v.([]opcredsdef.NOCStruct)) == 0 {
		t.Fatalf("local NOCs read = %v (%v), want the commissioned NOC", v, ok)
	}
	bare := context.Background()
	if v, ok := oc.MatterRead(bare, 0x0001); !ok || len(v.([]opcredsdef.FabricDescriptorStruct)) != 0 {
		t.Fatalf("Fabrics read without a subject = %v (%v), want no entry", v, ok)
	}
	if v, ok := oc.MatterRead(bare, 0x0000); !ok || len(v.([]opcredsdef.NOCStruct)) != 0 {
		t.Fatalf("NOCs read without a subject = %v (%v), want no entry", v, ok)
	}
	if v, ok := oc.MatterRead(bare, 0x0005); !ok || v != datatype.FabricIndex(0) {
		t.Fatalf("CurrentFabricIndex without a subject = %v (%v), want 0", v, ok)
	}
}
