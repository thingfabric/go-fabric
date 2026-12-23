// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package valuejson_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/valuejson"
	"thingfabric.dev/go-fabric/schema"
)

// encodeField is a struct field of every kind the fallbacks cover, plus an
// optional member that is not nullable and one that is.
func encodeField() *spec.Field {
	inner := &spec.Struct{Fields: []spec.Field{
		{ID: 0, Name: "Depth", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
	}}
	m := schema.Conformance{Op: schema.ConfMandatory}
	o := schema.Conformance{Op: schema.ConfOptional}
	return &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: &spec.Struct{Fields: []spec.Field{
		{ID: 0, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: m},
		{ID: 1, Name: "On", Type: spec.Type{Kind: spec.KindBool}, Conformance: m},
		{ID: 2, Name: "Label", Type: spec.Type{Kind: spec.KindString}, Conformance: m},
		{ID: 3, Name: "Key", Type: spec.Type{Kind: spec.KindBytes}, Conformance: m},
		{ID: 4, Name: "Items", Type: spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindUint, Bits: 8}}}, Conformance: m},
		{ID: 5, Name: "Inner", Type: spec.Type{Kind: spec.KindStruct, Struct: inner}, Conformance: m},
		{ID: 6, Name: "Time", Type: spec.Type{Kind: spec.KindUint, Bits: 16}, Conformance: m, Quality: spec.Quality{Nullable: true}},
		{ID: 7, Name: "Step", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: m, Default: spec.NumberDefault(5)},
		{ID: 8, Name: "Hint", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: o},
		{ID: 9, Name: "Note", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: o, Quality: spec.Quality{Nullable: true}},
	}}}}
}

func encodeRoundTrip(t *testing.T, f *spec.Field, in string, fill bool) string {
	t.Helper()
	n, err := valuejson.Encode(f, []byte(in), fill)
	if err != nil {
		t.Fatalf("Encode(%s): %v", in, err)
	}
	return decode(t, f, n, true)
}

// TestEncodeFillsMandatoryFallbacks: with fill a mandatory member left out
// takes its fallback — the stated default, null when nullable, 0, false,
// "", empty bytes, an empty list, a struct of fallbacks — and a null for an
// optional member that is not nullable is left out, while an optional
// nullable one stays null.
func TestEncodeFillsMandatoryFallbacks(t *testing.T) {
	t.Parallel()
	got := encodeRoundTrip(t, encodeField(), `{"hint":null,"note":null}`, true)
	want := `{"inner":{"depth":0},"items":[],"key":"","label":"","level":0,"note":null,"on":false,"step":5,"time":null}`
	if got != want {
		t.Fatalf("filled %s, want %s", got, want)
	}
}

// TestEncodeWithoutFill: without fill a member left out stays absent, and
// bytes and keys by model name or id are taken as given.
func TestEncodeWithoutFill(t *testing.T) {
	t.Parallel()
	full := `{"Level":3,"on":true,"label":"x","3":"AQI=","items":[1],"inner":{"depth":2},"time":null,"step":1,"note":7}`
	got := encodeRoundTrip(t, encodeField(), full, false)
	if want := `{"inner":{"depth":2},"items":[1],"key":"AQI=","label":"x","level":3,"note":7,"on":true,"step":1,"time":null}`; got != want {
		t.Fatalf("encoded %s, want %s", got, want)
	}
	if _, err := valuejson.Encode(encodeField(), []byte(`{"level":3}`), false); err == nil {
		t.Fatal("mandatory members left out were taken without fill")
	}
	if _, err := valuejson.Encode(encodeField(), []byte(`{"nope":1}`), false); err == nil {
		t.Fatal("an unknown member was taken")
	}
	if _, err := valuejson.Encode(encodeField(), []byte(`{`), false); err == nil {
		t.Fatal("malformed JSON was taken")
	}
	list := &spec.Field{Type: spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindBytes}}}}
	if got := encodeRoundTrip(t, list, `["AQI=",""]`, false); got != `["AQI=",""]` {
		t.Fatalf("list of bytes %s", got)
	}
	n, err := valuejson.Encode(nil, []byte(`{"1":true}`), false)
	if err != nil || len(n.Children) != 1 {
		t.Fatalf("untyped: %+v, %v", n, err)
	}
}

// TestEncodeEnumHasNoFallback: a mandatory enum member left out has no
// fallback, as matter.js's MandatoryDefaultValue gives an enum none, so
// the value is refused; so is one whose struct holds such an enum. A
// stated null default is null.
func TestEncodeEnumHasNoFallback(t *testing.T) {
	t.Parallel()
	enum := spec.Field{ID: 0, Name: "Mode", Type: spec.Type{Kind: spec.KindEnum, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}}
	f := &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: &spec.Struct{Fields: []spec.Field{
		enum,
		{ID: 1, Name: "Sub", Type: spec.Type{Kind: spec.KindStruct, Struct: &spec.Struct{Fields: []spec.Field{enum}}}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 2, Name: "Untyped", Type: spec.Type{Kind: spec.KindStruct}, Conformance: schema.Conformance{Op: schema.ConfMandatory}},
		{ID: 3, Name: "Flags", Type: spec.Type{Kind: spec.KindBitmap, Bits: 8}, Conformance: schema.Conformance{Op: schema.ConfMandatory}, Quality: spec.Quality{Nullable: true}, Default: spec.NullDefault{}},
	}}}}
	if _, err := valuejson.Encode(f, []byte(`{}`), true); err == nil {
		t.Fatal("an enum without a fallback was filled")
	}
	got := encodeRoundTrip(t, f, `{"mode":1,"sub":{"mode":2},"untyped":{}}`, true)
	if want := `{"flags":null,"mode":1,"sub":{"mode":2},"untyped":{}}`; got != want {
		t.Fatalf("filled %s, want %s", got, want)
	}
}

// TestEncodeFillsStatedDefaults: a mandatory member left out takes the
// default its definition states, of every kind that has a JSON form.
func TestEncodeFillsStatedDefaults(t *testing.T) {
	t.Parallel()
	m := schema.Conformance{Op: schema.ConfMandatory}
	f := &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: &spec.Struct{Fields: []spec.Field{
		{ID: 0, Name: "Level", Type: spec.Type{Kind: spec.KindUint, Bits: 8}, Conformance: m, Default: spec.NumberDefault(7)},
		{ID: 1, Name: "Active", Type: spec.Type{Kind: spec.KindBool}, Conformance: m, Default: spec.BoolDefault(true)},
		{ID: 2, Name: "Region", Type: spec.Type{Kind: spec.KindString}, Conformance: m, Default: spec.StringDefault("XX")},
	}}}}
	if got, want := encodeRoundTrip(t, f, `{}`, true), `{"active":true,"level":7,"region":"XX"}`; got != want {
		t.Fatalf("filled %s, want %s", got, want)
	}
}
