// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"encoding/json"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestWriteLeavesOutTheFabricIndex: no value a write sends carries a field
// 254, whatever form the caller gave it in and whether the list goes whole or
// as one append per entry. matter.js sets forWriteInteraction for both forms
// (Write.ts:174, :192 at effbe2151), which leaves the field out
// (packages/types/src/tlv/TlvObject.ts:123-127).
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
	attr := bindingdef.Definition.Attribute(bindingdef.AttrBinding)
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
