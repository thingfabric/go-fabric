// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package groups

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// u8List is a list of uint8 values.
type u8List []uint8

func (l u8List) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartArray(tag)
	for _, v := range l {
		enc.PutUint(tlv.AnonymousTag(), uint64(v))
	}
	_ = enc.EndContainer()
}

// TestSenderWriteListChunked: a group write of a list value is the unicast
// write's list chunking in one message — REPLACE-ALL with the empty list, then
// one append per element (matter.js ClientGroupInteraction.write →
// ClientInteraction.write → Write(), Write.ts:169-191 at 2fc8945be);
// AccessControl's ACL is not chunked (Write.ts:33-36, :171-176), nor a write
// with DisableListChunking.
func TestSenderWriteListChunked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, tr := senderSetup(t)
	rx, _ := NewManager(st, nil)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	read := func(_ im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
		if el.IsContainer {
			n, err := spec.ReadContainer(dec, el)
			return im.AttributeValue{Value: n}, err
		}
		return im.AttributeValue{Value: el.Uint}, nil
	}
	write := func(path im.ConcreteAttributePath, opts RequestOptions) im.WriteRequest {
		t.Helper()
		if err := s.Write(ctx, path, u8List{3, 4}, opts); err != nil {
			t.Fatal(err)
		}
		payload, _ := decodeSent(t, rx, tr)
		w, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(payload), read)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	path := im.ConcreteAttributePath{Cluster: 0x0040, Attribute: 0x0000, HasCluster: true, HasAttribute: true}
	w := write(path, RequestOptions{})
	if len(w.Writes) != 3 {
		t.Fatalf("%d AttributeDataIBs, want 3 (replace-all + 2 appends)", len(w.Writes))
	}
	if n, ok := w.Writes[0].Value.Value.(spec.Node); !ok || len(n.Children) != 0 || w.Writes[0].Path.HasListIndex {
		t.Fatalf("first write %+v, want REPLACE-ALL with the empty list", w.Writes[0])
	}
	for i, want := range []uint64{3, 4} {
		a := w.Writes[i+1]
		if !a.Path.HasListIndex || !a.Path.ListAppend || a.Value.Value != want {
			t.Fatalf("append %d: %+v", i, a)
		}
	}
	acl := im.ConcreteAttributePath{Cluster: 0x001F, Attribute: 0x0000, HasCluster: true, HasAttribute: true}
	if w := write(acl, RequestOptions{}); len(w.Writes) != 1 {
		t.Fatalf("an ACL write is chunked: %d writes", len(w.Writes))
	}
	if w := write(path, RequestOptions{DisableListChunking: true}); len(w.Writes) != 1 {
		t.Fatalf("DisableListChunking: %d writes", len(w.Writes))
	}
}

// TestSenderWriteRefusesAValueOfNoElement: a value whose EncodeTLV writes
// no element — a spec.Nullable of a map — is im.ErrUnencodableValue,
// never a WriteRequest whose AttributeDataIB has no Data.
func TestSenderWriteRefusesAValueOfNoElement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _ := senderSetup(t)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	path := im.ConcreteAttributePath{Cluster: 0x0006, Attribute: 0x4001, HasCluster: true, HasAttribute: true}
	if err := s.Write(ctx, path, spec.ValueOf(map[string]int{"a": 1}), RequestOptions{}); !errors.Is(err, im.ErrUnencodableValue) {
		t.Errorf("a value of no element: %v, want ErrUnencodableValue", err)
	}
}

// TestSenderInvokeRefusesAStringWithAnIS1: a group command whose fields hold a
// character string with U+001F is refused, as a unicast one.
func TestSenderInvokeRefusesAStringWithAnIS1(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _, _ := senderSetup(t)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	req := spec.CustomRequest{Cluster: 0x0030, Command: 2, Fields: spec.Node{
		El:       tlv.Element{Type: tlv.TypeStructure, IsContainer: true},
		Children: []spec.Node{{El: tlv.Element{Tag: tlv.ContextTag(1), Type: tlv.TypeUTF8Str1, String: "a\x1F"}}},
	}}
	if err := s.Invoke(ctx, req, RequestOptions{}); !errors.Is(err, im.ErrUnencodableValue) {
		t.Errorf("a string with an IS1: %v, want ErrUnencodableValue", err)
	}
}

// TestSenderWriteLeavesOutTheFabricIndex: a group write sends no entry's
// field 254, whole list and append alike, as a unicast write.
func TestSenderWriteLeavesOutTheFabricIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, st, tr := senderSetup(t)
	rx, _ := NewManager(st, nil)
	s, err := m.Sender(ctx, 1, 257)
	if err != nil {
		t.Fatal(err)
	}
	read := func(_ im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
		n, err := spec.ReadContainer(dec, el)
		return im.AttributeValue{Value: n}, err
	}
	node := datatype.NodeID(5)
	path := im.ConcreteAttributePath{Cluster: bindingdef.ClusterID, Attribute: bindingdef.AttrBinding, HasCluster: true, HasAttribute: true}
	for _, whole := range []bool{false, true} {
		if err := s.Write(ctx, path, spec.List[bindingdef.TargetStruct]{{Node: &node, FabricIndex: 4}}, RequestOptions{DisableListChunking: whole}); err != nil {
			t.Fatal(err)
		}
		payload, _ := decodeSent(t, rx, tr)
		w, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(payload), read)
		if err != nil {
			t.Fatal(err)
		}
		entry := w.Writes[len(w.Writes)-1].Value.Value.(spec.Node)
		if whole {
			entry = entry.Children[0]
		}
		if len(entry.Children) != 1 || entry.Children[0].El.Tag != tlv.ContextTag(1) {
			t.Errorf("whole=%v: entry sent as %+v, want its Node alone", whole, entry.Children)
		}
	}
}
