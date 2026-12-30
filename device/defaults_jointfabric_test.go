// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package device

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/jointfabric"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	dsdef "thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// fakeDatastoreSync answers every push and fetch empty.
type fakeDatastoreSync struct{}

func (fakeDatastoreSync) SyncEndpointGroupID(context.Context, datatype.NodeID, dsdef.DatastoreEndpointGroupIDEntryStruct) error {
	return nil
}

func (fakeDatastoreSync) SyncNodeKeySet(context.Context, datatype.NodeID, dsdef.DatastoreNodeKeySetEntryStruct) error {
	return nil
}

func (fakeDatastoreSync) SyncBindings(context.Context, datatype.NodeID, []dsdef.DatastoreEndpointBindingEntryStruct) error {
	return nil
}

func (fakeDatastoreSync) SyncEndpointBindings(context.Context, datatype.NodeID, datatype.EndpointNumber, []dsdef.DatastoreEndpointBindingEntryStruct) error {
	return nil
}

func (fakeDatastoreSync) SyncACLs(context.Context, datatype.NodeID, []dsdef.DatastoreACLEntryStruct) error {
	return nil
}

func (fakeDatastoreSync) SyncGroupKeySet(context.Context, datatype.NodeID, dsdef.DatastoreGroupKeySetStruct) error {
	return nil
}

func (fakeDatastoreSync) FetchEndpointList(context.Context, datatype.NodeID) ([]dsdef.DatastoreEndpointEntryStruct, error) {
	return nil, nil
}

func (fakeDatastoreSync) FetchEndpointGroupList(context.Context, datatype.NodeID, datatype.EndpointNumber) ([]dsdef.DatastoreGroupInformationEntryStruct, error) {
	return nil, nil
}

func (fakeDatastoreSync) FetchEndpointBindingList(context.Context, datatype.NodeID, datatype.EndpointNumber) ([]dsdef.DatastoreEndpointBindingEntryStruct, error) {
	return nil, nil
}

func (fakeDatastoreSync) FetchGroupKeySetList(context.Context, datatype.NodeID) ([]uint16, error) {
	return nil, nil
}

func (fakeDatastoreSync) FetchGroupKeySet(context.Context, datatype.NodeID, uint16) (dsdef.DatastoreGroupKeySetStruct, error) {
	return dsdef.DatastoreGroupKeySetStruct{}, nil
}

func (fakeDatastoreSync) FetchACLList(context.Context, datatype.NodeID) ([]dsdef.DatastoreACLEntryStruct, error) {
	return nil, nil
}

// fakeAdministratorPort is an administrator key without a CSR.
type fakeAdministratorPort struct{}

func (fakeAdministratorPort) IcacCsr(context.Context) ([]byte, error) { return nil, nil }

func jointFabricDevice() (*Device, error) {
	return newWith(JointFabricAdministratorType(versiontest.Profile()), testOptions("jfa"),
		dsdef.Declare{Sync: fakeDatastoreSync{}}, jfadef.Declare{AdministratorPort: fakeAdministratorPort{}})
}

func jointFabricCases() []struct {
	cluster datatype.ClusterID
	build   func() (*Device, error)
	want    any
} {
	return []struct {
		cluster datatype.ClusterID
		build   func() (*Device, error)
		want    any
	}{
		{dsdef.ClusterID, jointFabricDevice, (*jointfabric.Datastore)(nil)},
		{jfadef.ClusterID, jointFabricDevice, (*jointfabric.Administrator)(nil)},
	}
}

// TestJointFabricKit: without the ports the generated servers stay; with
// them the kit's, the Administrator on the endpoint's Datastore.
func TestJointFabricKit(t *testing.T) {
	plain, err := newWith(JointFabricAdministratorType(versiontest.Profile()), testOptions("jfa-plain"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain.Server(dsdef.ClusterID).(*jointfabric.Datastore); ok {
		t.Fatal("the kit Datastore without a Sync")
	}
	if _, ok := plain.Server(jfadef.ClusterID).(*jointfabric.Administrator); ok {
		t.Fatal("the kit Administrator without an AdministratorPort")
	}
	d, err := jointFabricDevice()
	if err != nil {
		t.Fatal(err)
	}
	ds, _ := d.Server(dsdef.ClusterID).(*jointfabric.Datastore)
	if ds == nil {
		t.Fatal("no kit Datastore")
	}
	if err := ds.AddPendingNode(t.Context(), 1, "n"); err != nil {
		t.Fatal(err)
	}
	if got := wrapseam.Wrap[dsdef.Server](d.Server(dsdef.ClusterID)).Get(context.Background()).NodeList; len(got) != 1 {
		t.Fatalf("typed NodeList = %v", got)
	}
}
