// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	mstore "thingfabric.dev/go-fabric/store"
)

// keepingACLStore keeps the last ReplaceACL list.
type keepingACLStore struct {
	noACLExtensions
	stored []mstore.ACLEntry
}

func (s *keepingACLStore) ListACL(context.Context, datatype.FabricIndex) ([]mstore.ACLEntry, error) {
	return append([]mstore.ACLEntry(nil), s.stored...), nil
}

func (s *keepingACLStore) ReplaceACL(_ context.Context, _ datatype.FabricIndex, entries []mstore.ACLEntry) error {
	s.stored = append([]mstore.ACLEntry(nil), entries...)
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (*keepingACLStore) ListFabrics(context.Context) ([]mstore.FabricRecord, error) {
	return []mstore.FabricRecord{{FabricIndex: 1}}, nil
}

// TestACLWriteEmptyListsStoreAsNull (review finding #39, R2-P6-test-0812):
// the AccessControl server takes the generated entry and stores a null and
// an empty Subjects or Targets list alike — nil, which matches every
// subject or target — and a target's null field as absent; its read
// answers the stored entry with both lists null.
func TestACLWriteEmptyListsStoreAsNull(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{true, false} {
		st := &keepingACLStore{}
		ac := newAccessControlWithStore(t, st)
		entry := acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeAdminister, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.NullOf[[]uint64](), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1,
		}
		if empty {
			entry.Subjects, entry.Targets = spec.ValueOf([]uint64{}), spec.ValueOf([]acldef.AccessControlTargetStruct{})
		}
		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
		if _, err := ac.MatterWrite(ctx, acldef.AttrAcl, []acldef.AccessControlEntryStruct{entry}); err != nil {
			t.Fatalf("empty=%v: %v", empty, err)
		}
		want := []mstore.ACLEntry{{FabricIndex: 1, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE}}
		if !reflect.DeepEqual(st.stored, want) {
			t.Fatalf("empty=%v: stored %+v, want %+v", empty, st.stored, want)
		}
	}

	st := &keepingACLStore{}
	ac := newAccessControlWithStore(t, st)
	cluster := datatype.ClusterID(6)
	entry := acldef.AccessControlEntryStruct{
		Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
		Subjects: spec.ValueOf([]uint64{7}),
		Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{
			Cluster: spec.ValueOf(cluster), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
		}}),
		FabricIndex: 1,
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7})
	if _, err := ac.MatterWrite(ctx, acldef.AttrAcl, []acldef.AccessControlEntryStruct{entry}); err != nil {
		t.Fatal(err)
	}
	if len(st.stored) != 1 || len(st.stored[0].Targets) != 1 || st.stored[0].Targets[0].Cluster == nil || *st.stored[0].Targets[0].Cluster != 6 ||
		st.stored[0].Targets[0].Endpoint != nil || st.stored[0].Targets[0].DeviceType != nil {
		t.Fatalf("stored %+v, want the one target naming cluster 6 alone", st.stored)
	}
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7, FabricFiltered: true}), acldef.AttrAcl)
	if got, _ := v.([]acldef.AccessControlEntryStruct); !ok || len(got) != 1 || !reflect.DeepEqual(got[0], entry) {
		t.Fatalf("read %+v, want the written entry %+v", v, entry)
	}
}
