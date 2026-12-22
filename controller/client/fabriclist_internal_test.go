// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/tlv"
)

// TestWriteFormLeavesOutEveryFabricIndex: the write form of an entry has
// no field 254 in any structure, nested ones included; a list element and
// every other field stay (review #105).
func TestWriteFormLeavesOutEveryFabricIndex(t *testing.T) {
	t.Parallel()
	entry := encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(1), 3)
		enc.StartStruct(tlv.ContextTag(2))
		enc.PutUint(tlv.ContextTag(0), 7)
		enc.PutUint(tlv.ContextTag(254), 9)
		_ = enc.EndContainer()
		enc.StartArray(tlv.ContextTag(3))
		enc.PutUint(tlv.AnonymousTag(), 254)
		_ = enc.EndContainer()
		enc.PutUint(tlv.ContextTag(254), 200)
		_ = enc.EndContainer()
	})
	n, err := writeForm(entry)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(spec.Node, int)
	fields := 0
	walk = func(n spec.Node, depth int) {
		for _, c := range n.Children {
			if n.El.Type == tlv.TypeStructure && c.El.Tag.Number == 254 {
				t.Errorf("field 254 at depth %d", depth)
			}
			fields++
			walk(c, depth+1)
		}
	}
	walk(n, 0)
	if fields != 5 { // 1, 2 {0}, 3 [254]
		t.Errorf("%d members kept, want 5", fields)
	}
}

type encodeFunc func(*tlv.Encoder, tlv.Tag)

func (f encodeFunc) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { f(enc, tag) }
