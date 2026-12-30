// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestWriteLeavesOutTheFabricIndex: no value a write sends carries a field
// 254, whatever form the caller gave it in and whether the list goes whole or
// as one append per entry. matter.js gives forWriteInteraction to both
// encodings (encodeAsChunkedArray, Write.ts:181, and encodeTlv, :199 at
// 2fc8945be), which leaves the field out (forWriteInteraction,
// packages/types/src/tlv/TlvObject.ts:123-127).
func TestWriteLeavesOutTheFabricIndex(t *testing.T) {
	t.Parallel()
	node, group := datatype.NodeID(5), datatype.GroupID(6)
	list := spec.List[bindingdef.TargetStruct]{{Node: &node, FabricIndex: 0}, {Group: &group, FabricIndex: 4}}
	enc := tlv.NewEncoder()
	list.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	tree, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	attr := bindingdef.Definition(versiontest.Profile()).Attribute(bindingdef.AttrBinding)
	fromJSON, err := spec.EncodeJSON(&spec.Field{Name: attr.Name, Type: attr.Type}, json.RawMessage(`[{"node":5,"fabricIndex":4},{"group":6,"fabricIndex":4}]`))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]spec.Encodable{"typed": list, "raw": interaction.Raw(tree), "JSON": fromJSON} {
		for _, whole := range []bool{false, true} {
			sent, _, _ := writeCaptured(t, []interaction.WriteRequest{{Path: attrPath(1, bindingdef.ClusterID, bindingdef.AttrBinding), Value: value}},
				interaction.WriteOptions{DisableListChunking: whole})
			entries := entriesOf(sent)
			if len(entries) != 2 {
				t.Fatalf("%s, whole=%v: %d entries sent, want 2", name, whole, len(entries))
			}
			for i, e := range entries {
				if len(e.Children) != 1 || e.Children[0].El.Tag != tlv.ContextTag(uint8(i+1)) {
					t.Errorf("%s, whole=%v: entry %d sent as %+v, want its field %d alone", name, whole, i, e.Children, i+1)
				}
			}
		}
	}
}

// entriesOf is the entries of a list write, sent whole or as appends.
func entriesOf(sent im.WriteRequest) []spec.Node {
	var out []spec.Node
	for _, w := range sent.Writes {
		n := w.Value.Value.(spec.Node)
		if w.Path.ListAppend {
			out = append(out, n)
		} else {
			out = append(out, n.Children...)
		}
	}
	return out
}

// TestWriteFabricScopedListParityMatterJS: an ACL whose entries name a
// FabricIndex goes out as the bytes matter.js's write encoding makes of it
// (im/testdata/im-wire-fixtures.json, write_req_fabric_scoped_list).
func TestWriteFabricScopedListParityMatterJS(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../im/testdata/im-wire-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var records []struct{ Label, BytesHex string }
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, r := range records {
		if r.Label == "write_req_fabric_scoped_list" {
			want = r.BytesHex
		}
	}
	cluster, endpoint := datatype.ClusterID(6), datatype.EndpointNumber(1)
	acl := spec.List[acldef.AccessControlEntryStruct]{
		{
			Privilege: acldef.AccessControlEntryPrivilegeAdminister, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{0x1122}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](),
		},
		{
			Privilege: acldef.AccessControlEntryPrivilegeOperate, AuthMode: acldef.AccessControlEntryAuthModeCase,
			Subjects: spec.ValueOf([]uint64{0x3344}),
			Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{{
				Cluster: spec.ValueOf(cluster), Endpoint: spec.ValueOf(endpoint), DeviceType: spec.NullOf[datatype.DeviceTypeID](),
			}}),
			FabricIndex: 3,
		},
	}
	_, payload, _ := writeCaptured(t, []interaction.WriteRequest{{Path: attrPath(0, acldef.ClusterID, acldef.AttrAcl), Value: acl}}, interaction.WriteOptions{})
	if got := hex.EncodeToString(payload); got != want {
		t.Errorf("sent %s\nwant %s", got, want)
	}
}

// TestWriteRefusesWhatWouldGoOutCut: a write with a character string that holds
// U+001F is refused before anything of it is sent, the timed request and the
// writes before it included: a node read cut, whole or as an entry of a list
// that goes in chunks, and a typed string behind a write that is fine.
func TestWriteRefusesWhatWouldGoOutCut(t *testing.T) {
	t.Parallel()
	cut, err := spec.ReadElement(tlv.NewDecoder([]byte("\x0C\x05ab\x1Fcd")))
	if err != nil {
		t.Fatal(err)
	}
	path := attrPath(1, bindingdef.ClusterID, bindingdef.AttrBinding)
	for name, value := range map[string]spec.Encodable{
		"a string": spec.ValueOf("ab\x1Fcd"),
		"raw":      interaction.Raw(cut),
		"raw list": interaction.Raw(spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}, Children: []spec.Node{cut}}),
	} {
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		_, err := c.Write(context.Background(), []interaction.WriteRequest{{Path: path, Value: spec.ValueOf(uint8(1))}, {Path: path, Value: value}}, interaction.WriteOptions{})
		if !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: %v, want ErrUnencodableValue", name, err)
		}
		if n := len(s.conn.destinations()); n != 0 {
			t.Errorf("%s: %d messages sent, want none", name, n)
		}
	}
}
