// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"reflect"
	"testing"

	hepa "thingfabric.dev/go-fabric/cluster/spec/hepafiltermonitoring"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/tlv"
)

// TestConvertReadsAStoredValueAsTheGeneratedType: the conversion the typed
// form reads every field through.
func TestConvertReadsAStoredValueAsTheGeneratedType(t *testing.T) {
	t.Parallel()

	v, ok := spec.Convert(uint8(2), reflect.TypeFor[hepa.ChangeIndicationEnum]())
	if !ok || v.Interface() != hepa.ChangeIndicationEnum(2) {
		t.Errorf("Convert = %v, %v", v, ok)
	}
	if _, ok := spec.Convert("two", reflect.TypeFor[hepa.ChangeIndicationEnum]()); ok {
		t.Error("a string was converted to an enum")
	}
}

// TestBoundIsInt: a bound is a number when it names nothing and states no
// expression; nil is not.
func TestBoundIsInt(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		b    *spec.Bound
		want bool
	}{
		{"nil", nil, false},
		{"number", &spec.Bound{Int: 3}, true},
		{"reference", &spec.Bound{Ref: "maxMeasuredValue"}, false},
		{"expression", &spec.Bound{Expr: &spec.BoundExpr{Op: spec.BoundRef, Ref: "a"}}, false},
	} {
		if got := c.b.IsInt(); got != c.want {
			t.Errorf("%s: IsInt = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestPutOptionalLeavesOutANilField: a present value is encoded, a nil one
// is not.
func TestPutOptionalLeavesOutANilField(t *testing.T) {
	t.Parallel()

	encode := func(v *uint8) []byte {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		spec.PutOptional(enc, tlv.ContextTag(1), v, spec.PutUint[uint8])
		_ = enc.EndContainer()
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	absent, present := encode(nil), encode(ptrOf(uint8(5)))
	if len(present) <= len(absent) {
		t.Errorf("present %x is not longer than absent %x", present, absent)
	}
}

func ptrOf[T any](v T) *T { return &v }
