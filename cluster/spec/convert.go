// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import (
	"math"
	"reflect"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
)

// StateReader is a generated State: FromAttributeValues fills each field
// from the value read answers for its attribute, converted to the field's
// type ([Assign]), generated per cluster (script/clustergen) as
// specserver.Patch is.
// fabric:reachable:reason="a constraint only: StateOf, OnChangedOf, OnChangedAsyncOf and OnWriteOf take it, and RTA records their instantiations, not the constraint interface"
type StateReader interface {
	FromAttributeValues(read func(attrID datatype.AttributeID) (any, bool))
}

// Assign converts the stored value v to T ([Convert]) and stores it in
// dst; false, with dst untouched, when v does not fit T. A value of type
// T itself is stored without conversion. A generated
// State.FromAttributeValues calls it per field.
func Assign[T any](dst *T, v any) bool {
	if t, ok := v.(T); ok {
		*dst = t
		return true
	}
	c, ok := convert(v, reflect.TypeFor[T]())
	if !ok {
		return false
	}
	t, ok := c.Interface().(T)
	if ok {
		*dst = t
	}
	return ok
}

// nullableType is the interface every [Nullable] implements.
var nullableType = reflect.TypeFor[nullable]()

// scalarClass groups the kinds convert converts between: bool, the
// numbers, string; 0 for every other kind.
func scalarClass(k reflect.Kind) int {
	switch k {
	case reflect.Bool:
		return 1
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return 2
	case reflect.String:
		return 3
	default:
		return 0
	}
}

// numberFits reports whether src, a bool, number or string, converts to
// t without changing its value: for numbers, an integer within t's range
// (a negative one to an unsigned t refused), a float that is whole, finite
// and within range to an integer t, and a float within range to a float t
// (NaN and an infinity convert as they are). Go's conversion would wrap or truncate instead (review II,
// R2-C2-api-1351). A bool or string always fits its own class.
func numberFits(src reflect.Value, t reflect.Type) bool {
	dst := reflect.New(t).Elem()
	switch src.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		x := src.Int()
		switch {
		case dst.CanInt():
			return !dst.OverflowInt(x)
		case dst.CanUint():
			return x >= 0 && !dst.OverflowUint(uint64(x))
		default:
			return true
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		x := src.Uint()
		switch {
		case dst.CanInt():
			return x <= math.MaxInt64 && !dst.OverflowInt(int64(x))
		case dst.CanUint():
			return !dst.OverflowUint(x)
		default:
			return true
		}
	case reflect.Float32, reflect.Float64:
		f := src.Float()
		switch {
		case dst.CanInt():
			// -2^63 is an int64; 2^63 is not.
			return f == math.Trunc(f) && f >= math.MinInt64 && f < -math.MinInt64 && !dst.OverflowInt(int64(f))
		case dst.CanUint():
			return f == math.Trunc(f) && f >= 0 && f < 2*-math.MinInt64 && !dst.OverflowUint(uint64(f))
		case dst.CanFloat():
			return !dst.OverflowFloat(f)
		default:
			return true
		}
	default:
		return true
	}
}

// Convert is the conversion the typed form reads every field through
// (specserver.StateOf): v as a value of type t ([convert]). The device kit fills a
// server's configuration from a declaration's Initial with it.
func Convert(v any, t reflect.Type) (reflect.Value, bool) { return convert(v, t) }

// convert turns a stored value into a value of the generated type t: a
// width integer into its enum or bitmap type, a list entry by entry, nil
// into a nil pointer or slice or a null [Nullable], a value into a
// pointer to it, and a struct of another type — a self-held server's
// cluster/wire struct — field by field by name ([convertStruct]). false
// when v does not fit t.
func convert(v any, t reflect.Type) (reflect.Value, bool) {
	if v == nil {
		switch {
		case t.Kind() == reflect.Pointer, t.Kind() == reflect.Slice, t.Kind() == reflect.Interface:
			return reflect.Zero(t), true
		case t.Implements(nullableType):
			out := reflect.New(t).Elem()
			out.FieldByName("Null").SetBool(true)
			return out, true
		default:
			return reflect.Value{}, false
		}
	}
	src := reflect.ValueOf(v)
	if src.Type().AssignableTo(t) {
		if t.Kind() != reflect.Interface {
			src = src.Convert(t) // a spec.List as the []T it is assigned to
		}
		return src, true
	}
	if src.Kind() == reflect.Pointer {
		if src.IsNil() {
			return convert(nil, t)
		}
		return convert(src.Elem().Interface(), t)
	}
	if t.Kind() == reflect.Pointer {
		e, ok := convert(v, t.Elem())
		if !ok {
			return reflect.Value{}, false
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(e)
		return p, true
	}
	if t.Implements(nullableType) {
		if n, ok := v.(nullable); ok {
			x, isNull := n.nullValue()
			if isNull {
				return convert(nil, t)
			}
			v = x
		}
		e, ok := convert(v, t.Field(0).Type)
		if !ok {
			return reflect.Value{}, false
		}
		out := reflect.New(t).Elem()
		out.Field(0).Set(e)
		return out, true
	}
	switch {
	case t.Kind() == reflect.Slice && (src.Kind() == reflect.Slice || src.Kind() == reflect.Array):
		out := reflect.MakeSlice(t, src.Len(), src.Len())
		for i := range src.Len() {
			e, ok := convert(src.Index(i).Interface(), t.Elem())
			if !ok {
				return reflect.Value{}, false
			}
			out.Index(i).Set(e)
		}
		return out, true
	case scalarClass(t.Kind()) != 0 && scalarClass(t.Kind()) == scalarClass(src.Kind()):
		if !numberFits(src, t) {
			return reflect.Value{}, false
		}
		return src.Convert(t), true
	case t.Kind() == reflect.Struct && src.Type().ConvertibleTo(t):
		return src.Convert(t), true
	case t.Kind() == reflect.Struct && src.Kind() == reflect.Struct:
		return convertStruct(src, t)
	default:
		return reflect.Value{}, false
	}
}

// convertStruct fills a t from the struct src field by field: each
// exported field of t takes the field of src with its name, converted —
// the name compared without case, as the generated types spell an id
// "Id" where cluster/wire spells it "ID". A
// field src does not have stays zero; an optional field (a pointer in t)
// whose value in src is the zero value of a plain type stays nil, as a
// wire struct leaves out an empty optional field. false when no field
// matches or a matching one does not fit.
func convertStruct(src reflect.Value, t reflect.Type) (reflect.Value, bool) {
	out := reflect.New(t).Elem()
	matched := false
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		sf, ok := src.Type().FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, f.Name) })
		if !ok || !sf.IsExported() {
			continue
		}
		sv := src.FieldByIndex(sf.Index)
		matched = true
		if f.Type.Kind() == reflect.Pointer && sv.Kind() != reflect.Pointer && sv.IsZero() {
			continue
		}
		c, ok := convert(sv.Interface(), f.Type)
		if !ok {
			return reflect.Value{}, false
		}
		out.Field(i).Set(c)
	}
	return out, matched
}
