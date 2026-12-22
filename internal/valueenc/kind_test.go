// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valueenc_test

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
)

type (
	namedBool   bool
	namedInt8   int8
	namedUint16 uint16
	namedF32    float32
	namedF64    float64
	namedString string
)

// TestPutScalarKind (A5): a named scalar is written as the value of its
// kind, byte for byte as the plain value; a struct, a map, a pointer and
// nil are not written.
func TestPutScalarKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		v    any
		want func(*tlv.Encoder)
	}{
		{namedBool(true), func(e *tlv.Encoder) { e.PutBool(tlv.AnonymousTag(), true) }},
		{namedInt8(-3), func(e *tlv.Encoder) { e.PutInt(tlv.AnonymousTag(), -3) }},
		{namedUint16(300), func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), 300) }},
		{namedF32(1.5), func(e *tlv.Encoder) { e.PutFloat32(tlv.AnonymousTag(), 1.5) }},
		{namedF64(2.5), func(e *tlv.Encoder) { e.PutFloat64(tlv.AnonymousTag(), 2.5) }},
		{namedString("x"), func(e *tlv.Encoder) { e.PutUTF8(tlv.AnonymousTag(), "x") }},
	} {
		got, want := tlv.NewEncoder(), tlv.NewEncoder()
		if !valueenc.PutScalarKind(got, tlv.AnonymousTag(), tc.v) {
			t.Errorf("%T: not written", tc.v)
			continue
		}
		tc.want(want)
		g, _ := got.Bytes()
		w, _ := want.Bytes()
		if !bytes.Equal(g, w) {
			t.Errorf("%T: %X, want %X", tc.v, g, w)
		}
	}
	for _, v := range []any{struct{ A int }{1}, map[string]int{}, new(int), nil, []int{1}} {
		enc := tlv.NewEncoder()
		if valueenc.PutScalarKind(enc, tlv.AnonymousTag(), v) {
			t.Errorf("%T: written, want refused", v)
		}
		if b, _ := enc.Bytes(); len(b) != 0 {
			t.Errorf("%T: wrote %X", v, b)
		}
	}
}

// TestIsNilPointer: a typed nil pointer is one, a non-nil pointer, a nil
// interface and a non-pointer value are not.
func TestIsNilPointer(t *testing.T) {
	t.Parallel()
	var p *int
	v := 1
	for _, c := range []struct {
		v    any
		want bool
	}{{p, true}, {&v, false}, {nil, false}, {v, false}} {
		if got := valueenc.IsNilPointer(c.v); got != c.want {
			t.Errorf("IsNilPointer(%#v) = %v, want %v", c.v, got, c.want)
		}
	}
}
