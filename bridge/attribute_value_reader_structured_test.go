// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// Parity tests for the structured write-decode path: GroupKeyManagement
// GroupKeyMap and AccessControl Extension. Both are mounted, writable,
// list-typed attributes; a value the reader hands on in another type than
// the cluster server's list fails its MatterWrite. The tests go through
// the wire-decode path (attributeValueReader and the cluster's
// definition), not a hand-built Go slice, then hand the decoded value to
// the real cluster MatterWrite.

import (
	"bytes"
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	matterstore "thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// buildGroupKeyMapArrayTLV writes a GroupKeyMap list as a controller sends
// it, by the fields of matter.js's GroupKeyMapStruct
// (group-key-management.element.ts:106-111: GroupId [1], GroupKeySetId [2],
// FabricIndex [254]).
func buildGroupKeyMapArrayTLV(entries []gkmdef.GroupKeyMapStruct) []byte {
	enc := tlv.NewEncoder()
	enc.StartArray(tlv.AnonymousTag())
	for _, m := range entries {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutUint16(tlv.ContextTag(1), uint16(m.GroupId))
		enc.PutUint16(tlv.ContextTag(2), m.GroupKeySetId)
		enc.PutUint(tlv.ContextTag(254), uint64(m.FabricIndex))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	b, err := enc.Bytes()
	if err != nil {
		panic("buildGroupKeyMapArrayTLV: " + err.Error())
	}
	return b
}

// buildExtensionArrayTLV mirrors matter.js access-control.element.ts:204-208
// (Data [1] octstr, FabricIndex [254]).
func buildExtensionArrayTLV(entries []acldef.AccessControlExtensionStruct) []byte {
	enc := tlv.NewEncoder()
	enc.StartArray(tlv.AnonymousTag())
	for _, e := range entries {
		enc.StartStruct(tlv.AnonymousTag())
		enc.PutOctets(tlv.ContextTag(1), e.Data)
		enc.PutUint(tlv.ContextTag(254), uint64(e.FabricIndex))
		_ = enc.EndContainer()
	}
	_ = enc.EndContainer()
	b, err := enc.Bytes()
	if err != nil {
		panic("buildExtensionArrayTLV: " + err.Error())
	}
	return b
}

// TestAttributeValueReader_GroupKeyMap_DecodesAndClusterAccepts pins the
// write-decode path for GroupKeyManagement.GroupKeyMap (0x003F/0x0000).
//
// Without its case in plainList av.Value is the definition's spec.List,
// and the []GroupKeyMapStruct assertion fails.
func TestAttributeValueReader_GroupKeyMap_DecodesAndClusterAccepts(t *testing.T) {
	t.Parallel()
	const fabric datatype.FabricIndex = 1
	path := im.ConcreteAttributePath{
		HasCluster: true, HasAttribute: true,
		Cluster: 0x003F, Attribute: 0x0000,
	}
	raw := buildGroupKeyMapArrayTLV([]gkmdef.GroupKeyMapStruct{
		{GroupId: 0x0007, GroupKeySetId: 0x002A, FabricIndex: fabric},
	})
	dec := tlv.NewDecoder(raw)
	el := advanceToContent(t, dec)

	av, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, el, dec)
	if err != nil {
		t.Fatalf("attributeValueReader: %v", err)
	}
	list, ok := av.Value.([]gkmdef.GroupKeyMapStruct)
	if !ok {
		t.Fatalf("decoded to %T (want []GroupKeyMapStruct); a nil value fails the cluster type assertion → FAILURE", av.Value)
	}
	if len(list) != 1 || list[0].GroupId != 0x0007 || list[0].GroupKeySetId != 0x002A || list[0].FabricIndex != 0 {
		t.Fatalf("decoded entry mismatch: %+v", list)
	}

	g, err := mattercore.NewGroupKeyManagement(mattercore.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: fakeGroupStore{}})
	if err != nil {
		t.Fatalf("NewGroupKeyManagement: %v", err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
	if _, err := g.MatterWrite(ctx, 0x0000, av.Value); err != nil {
		t.Fatalf("GroupKeyManagement.MatterWrite rejected the wire-decoded value: %v", err)
	}
}

// TestAttributeValueReader_Extension_DecodesAndClusterAccepts pins the
// write-decode path for AccessControl.Extension (0x001F/0x0001).
//
// Without its case in plainList av.Value is the definition's spec.List,
// and the []AccessControlExtensionStruct assertion fails.
func TestAttributeValueReader_Extension_DecodesAndClusterAccepts(t *testing.T) {
	t.Parallel()
	const fabric datatype.FabricIndex = 2
	path := im.ConcreteAttributePath{
		HasCluster: true, HasAttribute: true,
		Cluster: 0x001F, Attribute: 0x0001,
	}
	// Vendor-opaque octet string. Must itself decode as a well-formed TLV
	// List (matter.js AccessControlServer.ts:414-431
	// extensionEntryValidator) — a minimal empty List (0x17 open, 0x18
	// EndOfContainer) satisfies that while still exercising the same
	// decode-then-write seam this test targets.
	dataEnc := tlv.NewEncoder()
	dataEnc.StartList(tlv.AnonymousTag())
	if err := dataEnc.EndContainer(); err != nil {
		t.Fatalf("EndContainer Data list: %v", err)
	}
	data, err := dataEnc.Bytes()
	if err != nil {
		t.Fatalf("dataEnc.Bytes: %v", err)
	}
	raw := buildExtensionArrayTLV([]acldef.AccessControlExtensionStruct{
		{Data: data, FabricIndex: fabric},
	})
	dec := tlv.NewDecoder(raw)
	el := advanceToContent(t, dec)

	av, err := attributeValueReader(spec.DefinitionsOf(versiontest.Profile()))(path, el, dec)
	if err != nil {
		t.Fatalf("attributeValueReader: %v", err)
	}
	list, ok := av.Value.([]acldef.AccessControlExtensionStruct)
	if !ok {
		t.Fatalf("decoded to %T (want []AccessControlExtensionStruct); a nil value fails the cluster type assertion → FAILURE", av.Value)
	}
	if len(list) != 1 || !bytes.Equal(list[0].Data, data) || list[0].FabricIndex != 0 {
		t.Fatalf("decoded entry mismatch: %+v", list)
	}

	a, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Version: versiontest.Profile(), Store: fakeACLStore{}})
	if err != nil {
		t.Fatalf("NewAccessControl: %v", err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, FabricFiltered: true})
	if _, err := a.MatterWrite(ctx, 0x0001, av.Value); err != nil {
		t.Fatalf("AccessControl.MatterWrite(Extension) rejected the wire-decoded value: %v", err)
	}
}

// fakeGroupStore is a no-op GroupStoreFacade: the parity test only needs
// MatterWrite to accept the decoded value, not to persist it.
type fakeGroupStore struct{}

func (fakeGroupStore) ListFabrics(context.Context) ([]matterstore.FabricRecord, error) {
	return []matterstore.FabricRecord{{FabricIndex: 1}}, nil
}

func (fakeGroupStore) UpsertGroupKeySet(context.Context, matterstore.GroupKeySet) error { return nil }

func (fakeGroupStore) GetGroupKeySet(context.Context, datatype.FabricIndex, uint16) (matterstore.GroupKeySet, error) {
	return matterstore.GroupKeySet{}, nil
}

func (fakeGroupStore) ListGroupKeySets(context.Context, datatype.FabricIndex) ([]matterstore.GroupKeySet, error) {
	return nil, nil
}

func (fakeGroupStore) RemoveGroupKeySet(context.Context, datatype.FabricIndex, uint16) error {
	return nil
}

func (fakeGroupStore) SetGroupKeyMapping(context.Context, matterstore.GroupKeyMapping) error {
	return nil
}

func (fakeGroupStore) RemoveGroupKeyMapping(context.Context, datatype.FabricIndex, datatype.GroupID) error {
	return nil
}

func (fakeGroupStore) ReplaceGroupKeyMappings(context.Context, datatype.FabricIndex, []matterstore.GroupKeyMapping) error {
	return nil
}

func (fakeGroupStore) ListGroupTable(context.Context, datatype.FabricIndex) ([]matterstore.GroupTableEntry, error) {
	return nil, nil
}

func (fakeGroupStore) ListGroupKeyMappings(context.Context, datatype.FabricIndex) ([]matterstore.GroupKeyMapping, error) {
	return nil, nil
}

// fakeACLStore is a no-op ACLStoreFacade.
type fakeACLStore struct{ noACLExtensions }

func (fakeACLStore) ListACL(context.Context, datatype.FabricIndex) ([]matterstore.ACLEntry, error) {
	return nil, nil
}

func (fakeACLStore) ReplaceACL(context.Context, datatype.FabricIndex, []matterstore.ACLEntry) error {
	return nil
}

// ListFabrics satisfies core.ACLStoreFacade.
func (fakeACLStore) ListFabrics(context.Context) ([]matterstore.FabricRecord, error) {
	return []matterstore.FabricRecord{{FabricIndex: 1}, {FabricIndex: 2}}, nil
}
