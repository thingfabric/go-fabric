// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"fmt"
	"reflect"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"
)

// The judgements the golden tests of the generated definitions read
// (definitions_golden_test.go), which is outside the package because the
// generated packages import it.

// GoFieldNameForTests is the Go name of a definition's field.
func GoFieldNameForTests(name string) string { return goFieldName(name) }

// BoundForTests is what b computes beside peers: as a float64, then
// exactly; "-" for no number.
func BoundForTests(def *spec.Cluster, b *spec.Bound, peers Siblings) string {
	i := &Elements{def: def}
	plain, exact := "-", "-"
	if v, ok := i.bound(b, peers); ok {
		plain = fmt.Sprintf("%g", v)
	}
	if v, ok := i.boundExact(b, peers); ok {
		exact = v.RatString()
	}
	return plain + "|" + exact
}

// FieldConformanceForTests is every refusal of the conformance of the
// fields of rec, a struct value of s.
func FieldConformanceForTests(def *spec.Cluster, features uint32, where string, s *spec.Struct, rec any, peers Siblings, outer func(string) (any, bool)) []error {
	i := &Elements{def: def, features: features}
	var errs []error
	scope := nameScope{peers: peers, outer: outer, conformance: true, enums: true, errs: &errs}
	if err := i.checkFieldConformance(where, s, reflect.ValueOf(rec), scope); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// BitConformanceForTests is the refusal of the bits n of b.
func BitConformanceForTests(def *spec.Cluster, features uint32, b *spec.Bitmap, n uint64) error {
	i := &Elements{def: def, features: features}
	return i.checkBitConformance("value", b, n)
}

// eachTypeForTests calls visit for every type def states, each struct,
// enum and bitmap entered once.
func eachTypeForTests(def *spec.Cluster, visit func(t spec.Type), fields func(where string, s *spec.Struct)) {
	seen := map[*spec.Struct]bool{}
	var walk func(t spec.Type)
	enter := func(where string, s *spec.Struct) {
		fields(where, s)
		for n := range s.Fields {
			walk(s.Fields[n].Type)
		}
	}
	walk = func(t spec.Type) {
		visit(t)
		if t.Entry != nil {
			walk(t.Entry.Type)
		}
		if t.Struct != nil && !seen[t.Struct] {
			seen[t.Struct] = true
			enter(def.Name+"."+t.Struct.Name, t.Struct)
		}
	}
	for n := range def.Attributes {
		walk(def.Attributes[n].Type)
	}
	for n := range def.Commands {
		c := &def.Commands[n]
		enter(def.Name+"."+c.Name, &spec.Struct{Name: c.Name, Fields: c.Fields})
	}
	for n := range def.Events {
		e := &def.Events[n]
		enter(def.Name+"."+e.Name, &spec.Struct{Name: e.Name, Fields: e.Fields})
	}
}

// EachStructForTests calls visit for every struct, command payload and
// event payload of def.
func EachStructForTests(def *spec.Cluster, visit func(where string, s *spec.Struct)) {
	eachTypeForTests(def, func(spec.Type) {}, visit)
}

// EachBitmapForTests calls visit for every bitmap of def, each once.
func EachBitmapForTests(def *spec.Cluster, visit func(b *spec.Bitmap)) {
	seen := map[*spec.Bitmap]bool{}
	eachTypeForTests(def, func(t spec.Type) {
		if t.Bitmap != nil && !seen[t.Bitmap] {
			seen[t.Bitmap] = true
			visit(t.Bitmap)
		}
	}, func(string, *spec.Struct) {})
}

// EachConformanceForTests calls visit for every conformance def states.
func EachConformanceForTests(def *spec.Cluster, visit func(c schema.Conformance)) {
	for n := range def.Features {
		visit(def.Features[n].Conformance)
	}
	for n := range def.Attributes {
		visit(def.Attributes[n].Conformance)
	}
	for n := range def.Commands {
		visit(def.Commands[n].Conformance)
	}
	for n := range def.Events {
		visit(def.Events[n].Conformance)
	}
	eachTypeForTests(def, func(t spec.Type) {
		if t.Enum != nil {
			for n := range t.Enum.Values {
				visit(t.Enum.Values[n].Conformance)
			}
			for n := range t.Enum.Ranges {
				visit(t.Enum.Ranges[n].Conformance)
			}
		}
		if t.Bitmap != nil {
			for n := range t.Bitmap.Members {
				visit(t.Bitmap.Members[n].Conformance)
			}
		}
	}, func(_ string, s *spec.Struct) {
		for n := range s.Fields {
			visit(s.Fields[n].Conformance)
		}
	})
}

// EachDefaultForTests calls visit for every element of def that states a
// default, with the stored form of it; ok is false for one the runtime
// leaves the element without a value.
func EachDefaultForTests(def *spec.Cluster, visit func(where string, stored any, ok bool)) {
	for n := range def.Attributes {
		if a := &def.Attributes[n]; a.Default != nil {
			v, ok := defaultValue(a)
			visit(def.Name+"."+a.Name, v, ok)
		}
	}
	eachTypeForTests(def, func(spec.Type) {}, func(where string, s *spec.Struct) {
		for n := range s.Fields {
			if f := &s.Fields[n]; f.Default != nil {
				v, ok := defaultOf(f.Type, f.Default)
				visit(where+"."+f.Name, v, ok)
			}
		}
	})
}
