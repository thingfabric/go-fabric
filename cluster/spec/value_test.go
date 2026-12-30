// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

func valueTLV(t *testing.T, v spec.Encodable) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func directTLV(t *testing.T, put func(*tlv.Encoder)) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	put(enc)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestValueEncodes: each constructor writes what the encoder writes for
// its Go type, and the null of a write — spec.NullOf, the one nullable
// form — TLV null.
func TestValueEncodes(t *testing.T) {
	t.Parallel()
	a := tlv.AnonymousTag()
	type enum8 uint8
	cases := []struct {
		name string
		v    spec.Encodable
		want func(*tlv.Encoder)
	}{
		{"Uint8", spec.Uint8(20), func(e *tlv.Encoder) { e.PutUint(a, 20) }},
		{"Uint16", spec.Uint16(300), func(e *tlv.Encoder) { e.PutUint(a, 300) }},
		{"Uint32", spec.Uint32(70000), func(e *tlv.Encoder) { e.PutUint(a, 70000) }},
		{"Uint64", spec.Uint64(1 << 40), func(e *tlv.Encoder) { e.PutUint(a, 1<<40) }},
		{"Uint enum", spec.Uint(enum8(2)), func(e *tlv.Encoder) { e.PutUint(a, 2) }},
		{"Int8", spec.Int8(-1), func(e *tlv.Encoder) { e.PutInt(a, -1) }},
		{"Int16", spec.Int16(2250), func(e *tlv.Encoder) { e.PutInt(a, 2250) }},
		{"Int32", spec.Int32(-70000), func(e *tlv.Encoder) { e.PutInt(a, -70000) }},
		{"Int64", spec.Int64(-1 << 40), func(e *tlv.Encoder) { e.PutInt(a, -1<<40) }},
		{"Bool", spec.Bool(true), func(e *tlv.Encoder) { e.PutBool(a, true) }},
		{"Float32", spec.Float32(1.5), func(e *tlv.Encoder) { e.PutFloat32(a, 1.5) }},
		{"Float64", spec.Float64(2.5), func(e *tlv.Encoder) { e.PutFloat64(a, 2.5) }},
		{"String", spec.String("x"), func(e *tlv.Encoder) { e.PutUTF8(a, "x") }},
		{"Bytes", spec.Bytes([]byte{1, 2}), func(e *tlv.Encoder) { e.PutOctets(a, []byte{1, 2}) }},
		{"NullOf", spec.NullOf[uint16](), func(e *tlv.Encoder) { e.PutNull(a) }},
		{"ValueOf", spec.ValueOf(uint16(300)), func(e *tlv.Encoder) { e.PutUint(a, 300) }},
		{"ValueOf enum", spec.ValueOf(enum8(2)), func(e *tlv.Encoder) { e.PutUint(a, 2) }},
		{"ValueOf int", spec.ValueOf(int16(-2)), func(e *tlv.Encoder) { e.PutInt(a, -2) }},
		{"ValueOf bytes", spec.ValueOf([]byte{1}), func(e *tlv.Encoder) { e.PutOctets(a, []byte{1}) }},
		{"ValueOf Value", spec.ValueOf(spec.Uint8(7)), func(e *tlv.Encoder) { e.PutUint(a, 7) }},
	}
	for _, c := range cases {
		if got, want := valueTLV(t, c.v), directTLV(t, c.want); !bytes.Equal(got, want) {
			t.Errorf("%s: % X, want % X", c.name, got, want)
		}
	}
	if v := spec.Uint16(5).Get(); v != 5 {
		t.Errorf("Uint16(5).Get() = %v", v)
	}
	// The zero Value is no value: nil, which a write refuses.
	var zero spec.Value[uint16]
	if enc := spec.Encodable(zero); enc != nil {
		t.Errorf("the zero Value is %v, want nil", enc)
	}
}

// TestDecodeAttribute: globals by their own type with or without a
// definition, null as nil, an unknown attribute as its node with
// ErrUntyped, a scalar at its widest Go type.
func TestDecodeAttribute(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{ID: 6, Attributes: []spec.Attribute{
		{ID: 0, Name: "OnOff", Type: spec.Type{Kind: spec.KindBool}},
		{ID: 1, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}},
	}}
	node := func(b []byte) spec.Node {
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if v, err := spec.DecodeAttribute(nil, spec.AttrClusterRevision, node(valueTLV(t, spec.Uint16(4)))); err != nil || v != uint64(4) {
		t.Errorf("ClusterRevision without a definition: %v, %v", v, err)
	}
	if v, err := spec.DecodeAttribute(nil, spec.AttrAttributeList, node(valueTLV(t, spec.List[spec.Value[uint32]]{spec.Uint32(0)}))); err != nil || len(v.([]any)) != 1 {
		t.Errorf("AttributeList: %v, %v", v, err)
	}
	if v, err := spec.DecodeAttribute(def, 1, node(valueTLV(t, spec.Uint8(20)))); err != nil || v != uint64(20) {
		t.Errorf("Level: %v, %v", v, err)
	}
	if v, err := spec.DecodeAttribute(def, 1, node(valueTLV(t, spec.NullOf[uint8]()))); err != nil || v != nil {
		t.Errorf("null: %v, %v", v, err)
	}
	if _, err := spec.DecodeAttribute(def, 7, node(valueTLV(t, spec.Uint8(1)))); !errors.Is(err, spec.ErrUntyped) {
		t.Errorf("unknown attribute: %v", err)
	}
	if _, err := spec.DecodeAttribute(nil, 0, node(valueTLV(t, spec.Bool(true)))); !errors.Is(err, spec.ErrUntyped) {
		t.Errorf("no definition: %v", err)
	}
}

// probeState is a State of the probe definition.
type probeState struct {
	OnOff bool
	Level *uint8
}

func (st *probeState) FromAttributeValues(read func(datatype.AttributeID) (any, bool)) {
	if v, ok := read(0); ok {
		spec.Assign(&st.OnOff, v)
	}
	if v, ok := read(1); ok {
		spec.Assign(&st.Level, v)
	}
}

// TestStateFrom: present values decoded and converted, the rest absent;
// nil values all absent; an undecodable value absent.
func TestStateFrom(t *testing.T) {
	t.Parallel()
	def := &spec.Cluster{ID: 8, Attributes: []spec.Attribute{
		{ID: 0, Name: "OnOff", Type: spec.Type{Kind: spec.KindBool}},
		{ID: 1, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}},
	}}
	node := func(v spec.Encodable) spec.Node {
		n, err := spec.ReadElement(tlv.NewDecoder(valueTLV(t, v)))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	st, absent := spec.StateFrom[probeState](spec.AttributeValues{Cluster: def, Nodes: map[datatype.AttributeID]spec.Node{0: node(spec.Bool(true))}})
	if !st.OnOff || st.Level != nil || len(absent) != 1 || absent[0] != 1 {
		t.Errorf("partial: %+v, absent %v", st, absent)
	}
	st, absent = spec.StateFrom[probeState](spec.AttributeValues{Cluster: def, Nodes: map[datatype.AttributeID]spec.Node{1: node(spec.Uint8(42)), 0: node(spec.Uint8(1))}})
	if st.Level == nil || *st.Level != 42 || len(absent) != 1 || absent[0] != 0 {
		t.Errorf("a value of the wrong type is absent: %+v, absent %v", st, absent)
	}
	if _, absent := spec.StateFrom[probeState](spec.AttributeValues{Cluster: def}); len(absent) != 2 {
		t.Errorf("nil values: absent %v", absent)
	}
}

// octets is a named octet string a host may hold.
type octets []byte

// TestNullableEncodesEveryValueItHolds: a non-null spec.Nullable writes
// what a generated struct's nullable field holds — a list of scalars, of
// structs, of nullables (a nil pointer element as null), a named octet
// string, a pointer — as one element each; a value no rule covers writes
// nothing, and spec.EncodeWritten refuses it, as it refuses a value of
// more than one element.
func TestNullableEncodesEveryValueItHolds(t *testing.T) {
	t.Parallel()
	a := tlv.AnonymousTag()
	five := uint16(5)
	cases := []struct {
		name string
		v    spec.Encodable
		want func(*tlv.Encoder)
	}{
		{"scalar list", spec.ValueOf([]uint16{1, 2}), func(e *tlv.Encoder) {
			e.StartArray(a)
			e.PutUint(a, 1)
			e.PutUint(a, 2)
			_ = e.EndContainer()
		}},
		{"string list", spec.ValueOf([]string{"x"}), func(e *tlv.Encoder) {
			e.StartArray(a)
			e.PutUTF8(a, "x")
			_ = e.EndContainer()
		}},
		{"struct list", spec.ValueOf([]spec.Nullable[uint8]{spec.ValueOf(uint8(7)), spec.NullOf[uint8]()}), func(e *tlv.Encoder) {
			e.StartArray(a)
			e.PutUint(a, 7)
			e.PutNull(a)
			_ = e.EndContainer()
		}},
		{"pointer list", spec.ValueOf([]*uint16{&five, nil}), func(e *tlv.Encoder) {
			e.StartArray(a)
			e.PutUint(a, 5)
			e.PutNull(a)
			_ = e.EndContainer()
		}},
		{"named octets", spec.ValueOf(octets{1, 2}), func(e *tlv.Encoder) { e.PutOctets(a, []byte{1, 2}) }},
		{"pointer", spec.ValueOf(&five), func(e *tlv.Encoder) { e.PutUint(a, 5) }},
		{"nil pointer", spec.ValueOf((*uint16)(nil)), func(e *tlv.Encoder) { e.PutNull(a) }},
	}
	for _, c := range cases {
		if got, want := valueTLV(t, c.v), directTLV(t, c.want); !bytes.Equal(got, want) {
			t.Errorf("%s: % X, want % X", c.name, got, want)
		}
		enc := tlv.NewEncoder()
		if err := spec.EncodeWritten(enc, a, c.v); err != nil {
			t.Errorf("%s: EncodeWritten: %v", c.name, err)
		}
	}
	for name, v := range map[string]spec.Encodable{
		"map":          spec.ValueOf(map[string]int{"a": 1}),
		"list of maps": spec.ValueOf([]map[string]int{{"a": 1}}),
		"struct":       spec.ValueOf(struct{ A int }{1}),
		"two elements": twoElements{},
	} {
		if err := spec.EncodeWritten(tlv.NewEncoder(), a, v); !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: EncodeWritten %v, want ErrUnencodableValue", name, err)
		}
	}
}

// twoElements writes two elements where one is asked for.
type twoElements struct{}

func (twoElements) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.PutBool(tag, true)
	enc.PutBool(tlv.AnonymousTag(), false)
}
