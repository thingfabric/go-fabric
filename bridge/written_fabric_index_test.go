// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.
// Portions derived from connectedhomeip, Copyright Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// scopedAttr names a writable fabric-scoped attribute.
type scopedAttr struct {
	cluster datatype.ClusterID
	attr    datatype.AttributeID
}

// writtenEntries is a valid entry of every writable fabric-scoped attribute,
// told apart by n.
func writtenEntries(n uint8) map[scopedAttr]spec.Encodable {
	node := datatype.NodeID(n)
	return map[scopedAttr]spec.Encodable{
		{acldef.ClusterID, acldef.AttrAcl}: acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeView, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{uint64(n)}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](),
		},
		{acldef.ClusterID, acldef.AttrExtension}:           acldef.AccessControlExtensionStruct{Data: []byte{0x17, 0x24, 0x01, n, 0x18}},
		{bindingdef.ClusterID, bindingdef.AttrBinding}:     bindingdef.TargetStruct{Node: &node, Endpoint: new(datatype.EndpointNumber)},
		{gkmdef.ClusterID, gkmdef.AttrGroupKeyMap}:         gkmdef.GroupKeyMapStruct{GroupId: datatype.GroupID(n), GroupKeySetId: 1},
		{gkmdef.ClusterID, gkmdef.AttrGroupcastAdoption}:   gkmdef.GroupcastAdoptionStruct{GroupcastAdopted: true},
		{otadef.ClusterID, otadef.AttrDefaultOtaProviders}: otadef.ProviderLocation{ProviderNodeId: node, Endpoint: 1},
	}
}

// ownerForms are the forms an entry's FabricIndex arrives in from a client on
// fabric 2: left out, as matter.js and chip-tool write it, no fabric, the
// other fabric's, and one that no fabric can have.
var ownerForms = map[string]func(*tlv.Encoder){
	"left out":     func(*tlv.Encoder) {},
	"0":            func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(254), 0) },
	"another's":    func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(254), 1) },
	"out of range": func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(254), 255) },
}

// readWritten is entry as the bridge reads it from a write of a with the
// FabricIndex owner puts, as a whole list or as an append.
func readWritten(t *testing.T, a scopedAttr, entry spec.Encodable, owner func(*tlv.Encoder), add bool) (im.ConcreteAttributePath, im.AttributeValue) {
	t.Helper()
	path := attrPath(a.cluster, a.attr)
	path.HasListIndex, path.ListAppend = add, add
	return path, writeValueOf(t, path, func(enc *tlv.Encoder) {
		if !add {
			enc.StartArray(tlv.AnonymousTag())
		}
		bare := tlv.NewEncoder()
		if err := spec.EncodeWritten(bare, tlv.AnonymousTag(), entry); err != nil {
			t.Fatal(err)
		}
		b, err := bare.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		enc.StartStruct(tlv.AnonymousTag())
		for _, c := range n.Children {
			c.EncodeTLV(enc, c.El.Tag)
		}
		owner(enc)
		_ = enc.EndContainer()
		if !add {
			_ = enc.EndContainer()
		}
	})
}

// ownersOf is the FabricIndex of every entry of list, a slice of a generated
// struct.
func ownersOf(t *testing.T, list any) []datatype.FabricIndex {
	t.Helper()
	rv := reflect.ValueOf(list)
	if rv.Kind() != reflect.Slice {
		t.Fatalf("%T is no list", list)
	}
	out := make([]datatype.FabricIndex, rv.Len())
	for i := range out {
		out[i] = datatype.FabricIndex(rv.Index(i).FieldByName("FabricIndex").Uint())
	}
	return out
}

// scopedRecorder serves one fabric-scoped attribute with an empty list and
// keeps what it is handed.
type scopedRecorder struct {
	scopedAttr
	empty  any
	writes []any
}

func (r *scopedRecorder) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return r.empty, true
}

func (r *scopedRecorder) MatterWrite(_ context.Context, id datatype.AttributeID, v any) ([]datatype.AttributeID, error) {
	r.writes = append(r.writes, v)
	return []datatype.AttributeID{id}, nil
}

func (*scopedRecorder) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

func (r *scopedRecorder) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: r.cluster, Attributes: []datatype.AttributeID{r.attr}}
}

// writeAs dispatches a write by subject.
func writeAs(subject contract.Subject, srv contract.ClusterServer, path im.ConcreteAttributePath, v im.AttributeValue) contract.Status {
	res := scopeDispatcher(srv).Write(context.Background(), subject, path, v)
	if len(res) != 1 {
		return contract.StatusFailure
	}
	return res[0].Status
}

var onFabric2 = contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x42, FabricFiltered: true}

// TestWrittenFabricIndexIsTheWriters: for every writable fabric-scoped
// attribute of the snapshot, an entry a client on fabric 2 writes — without its
// FabricIndex, with 0, with another fabric's or with one no fabric has, in a
// whole list and as an append — reaches the server as fabric 2's. The bridge
// itself sets no index: what it hands on is of no fabric until the dispatcher
// stamps it. A FabricIndex that is no unsigned integer refuses the write.
//
// Mirrors connectedhomeip src/app/tests/TestAttributeValueDecoder.cpp:60-91
// (TestOverwriteFabricIndexInStruct) and :93-137
// (TestOverwriteFabricIndexInListOfStructs) at 043d5633.
func TestWrittenFabricIndexIsTheWriters(t *testing.T) {
	t.Parallel()
	entries := writtenEntries(7)
	checked := 0
	for cluster, name := range schema.Clusters() {
		for id := range datatype.AttributeID(0x5000) { // past every id of the snapshot but the global ones
			_, scoped := schema.AttributeFabricScope(cluster, id)
			if _, readOnly := schema.AttributeWritable(cluster, id); !scoped || readOnly {
				continue
			}
			checked++
			a := scopedAttr{cluster, id}
			entry := entries[a]
			def := spec.Lookup(cluster)
			if entry == nil || def == nil {
				t.Errorf("%s attribute %#x is written fabric-scoped: give it an entry here", name, id)
				continue
			}
			t.Run(name+"."+def.Attribute(id).Name, func(t *testing.T) {
				t.Parallel()
				empty, err := def.Attribute(id).Decode(spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}})
				if err != nil {
					t.Fatal(err)
				}
				for _, add := range []bool{false, true} {
					for form, owner := range ownerForms {
						path, v := readWritten(t, a, entry, owner, add)
						if got := ownersOf(t, v.Value); !slices.Equal(got, []datatype.FabricIndex{0}) {
							t.Errorf("%s, append %v: the bridge read owners %v, want 0 alone", form, add, got)
						}
						srv := &scopedRecorder{scopedAttr: a, empty: plainList(empty)}
						if st := writeAs(onFabric2, srv, path, v); st != contract.StatusSuccess || len(srv.writes) != 1 {
							t.Errorf("%s, append %v: %s, %d writes", form, add, st, len(srv.writes))
							continue
						}
						if got := ownersOf(t, srv.writes[0]); !slices.Equal(got, []datatype.FabricIndex{2}) {
							t.Errorf("%s, append %v: the server was handed owners %v, want 2 alone", form, add, got)
						}
					}
					path, v := readWritten(t, a, entry, func(e *tlv.Encoder) { e.PutUTF8(tlv.ContextTag(254), "2") }, add)
					srv := &scopedRecorder{scopedAttr: a, empty: plainList(empty)}
					if st := writeAs(onFabric2, srv, path, v); st == contract.StatusSuccess || len(srv.writes) != 0 {
						t.Errorf("append %v: a string for the FabricIndex: %s, %d writes; want it refused", add, st, len(srv.writes))
					}
				}
			})
		}
	}
	if checked != len(entries) {
		t.Errorf("%d attributes checked, %d entries here", checked, len(entries))
	}
}

// scopedServers are the module's servers of the writable fabric-scoped
// attributes, on one store with the fabrics 1 and 2. GroupcastAdoption has
// none: its feature is provisional.
func scopedServers(t *testing.T) map[scopedAttr]contract.ClusterServer {
	t.Helper()
	st := openHarnessStore(t)
	for i := range 2 {
		if f := addHarnessFabric(t, st, datatype.FabricID(i+1), [8]byte{byte(i + 1)}); f != datatype.FabricIndex(i+1) {
			t.Fatalf("fabric %d added as %d", i+1, f)
		}
	}
	acl, err := mattercore.NewAccessControl(context.Background(), mattercore.AccessControlConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	gkm, err := mattercore.NewGroupKeyManagement(mattercore.GroupKeyMgmtConfig{Store: st})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := mattercore.NewBinding(mattercore.BindingConfig{Fabrics: st})
	if err != nil {
		t.Fatal(err)
	}
	ota, err := mattercore.NewOTASoftwareUpdateRequestor(mattercore.OTARequestorConfig{
		NodeInformation: func() mattercore.OTANodeInformation { return mattercore.OTANodeInformation{} },
		Store:           st, DownloadDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ota.Stop)
	return map[scopedAttr]contract.ClusterServer{
		{acldef.ClusterID, acldef.AttrAcl}:                 acl,
		{acldef.ClusterID, acldef.AttrExtension}:           acl,
		{gkmdef.ClusterID, gkmdef.AttrGroupKeyMap}:         gkm,
		{bindingdef.ClusterID, bindingdef.AttrBinding}:     binding,
		{otadef.ClusterID, otadef.AttrDefaultOtaProviders}: ota,
	}
}

// TestAWrittenEntryIsStoredForTheWriter: the module's own server of every
// writable fabric-scoped attribute stores a written entry for the writer's
// fabric and leaves the other fabric's as it is, whatever FabricIndex the
// client gave. An entry no fabric was set on is stored for nobody: a server
// refuses it from the node itself, whose entries name their own fabric, and
// from a session without a fabric.
func TestAWrittenEntryIsStoredForTheWriter(t *testing.T) {
	t.Parallel()
	servers := scopedServers(t)
	internal := contract.WithSubject(context.Background(), contract.InternalSubject())
	for a, srv := range servers {
		held := func() string {
			v, ok := srv.MatterRead(internal, a.attr)
			if !ok {
				t.Fatalf("%+v: no list", a)
			}
			enc := tlv.NewEncoder()
			for l := reflect.ValueOf(v); l.Len() > 0; l = l.Slice(1, l.Len()) {
				l.Index(0).Interface().(spec.Encodable).EncodeTLV(enc, tlv.AnonymousTag()) //nolint:forcetypeassert // a generated struct
			}
			b, err := enc.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("% X", b)
		}
		owners := func() []datatype.FabricIndex {
			v, _ := srv.MatterRead(internal, a.attr)
			got := ownersOf(t, v)
			slices.Sort(got)
			return got
		}
		onFabric1 := onFabric2
		onFabric1.Fabric = 1
		path, v := readWritten(t, a, writtenEntries(9)[a], ownerForms["left out"], false)
		if st := writeAs(onFabric1, srv, path, v); st != contract.StatusSuccess {
			t.Fatalf("%+v: fabric 1's write: %s", a, st)
		}
		for form, owner := range ownerForms {
			path, v := readWritten(t, a, writtenEntries(7)[a], owner, false)
			before := held()
			for who, ctx := range map[string]context.Context{
				"the node":                 internal,
				"a PASE session":           contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}),
				"a ctx without a subject":  context.Background(),
				"a CASE session, fabric 0": contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, NodeID: 0x42}),
			} {
				if _, err := srv.MatterWrite(ctx, a.attr, v.Value); err == nil || held() != before {
					t.Errorf("%+v, %s: %s wrote an entry of no fabric: %v, now %s", a, form, who, err, held())
				}
			}
			if st := writeAs(onFabric2, srv, path, v); st != contract.StatusSuccess {
				t.Errorf("%+v, %s: %s", a, form, st)
			}
			if got := owners(); !slices.Equal(got, []datatype.FabricIndex{1, 2}) {
				t.Errorf("%+v, %s: stored for %v, want one entry each of 1 and 2", a, form, got)
			}
			path, v = readWritten(t, a, writtenEntries(9)[a], ownerForms["left out"], false)
			if st := writeAs(onFabric1, srv, path, v); st != contract.StatusSuccess {
				t.Errorf("%+v: fabric 1's write again: %s", a, st)
			}
			// Fabric 1 held exactly this entry, so its write changes nothing;
			// fabric 2's list is emptied for the next form.
			none := attrPath(a.cluster, a.attr)
			if st := writeAs(onFabric2, srv, none, writeValueOf(t, none, func(enc *tlv.Encoder) {
				enc.StartArray(tlv.AnonymousTag())
				_ = enc.EndContainer()
			})); st != contract.StatusSuccess {
				t.Errorf("%+v: the empty list: %s", a, st)
			}
			if got := held(); got != before {
				t.Errorf("%+v, %s: fabric 1's list is now %s, was %s", a, form, got, before)
			}
		}
	}
}
