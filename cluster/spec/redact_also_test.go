// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestRedactAlso: the module's own marks redact like matter.js's, at any
// depth, beside them; a nil predicate is Redact.
func TestRedactAlso(t *testing.T) {
	t.Parallel()
	str := spec.Type{Name: "string", Kind: spec.KindString}
	server := &spec.Struct{Name: "ICEServerStruct", Fields: []spec.Field{
		{ID: 0, Name: "Url", Type: str},
		{ID: 1, Name: "Username", Type: str},
		{ID: 2, Name: "Credential", Type: str, Secret: true},
	}}
	offer := spec.CommandField(&spec.Command{ID: 0, Name: "ProvideOffer", Fields: []spec.Field{
		{ID: 0, Name: "Sdp", Type: str},
		{ID: 1, Name: "Servers", Type: spec.Type{Name: "list", Kind: spec.KindList, Entry: &spec.Field{Name: "entry", Type: spec.Type{Name: "ICEServerStruct", Kind: spec.KindStruct, Struct: server}}}},
		{ID: 2, Name: "Usage", Type: str},
	}})
	in := encode(t, offer, `{"sdp":"v=0","servers":[{"url":"turn:x","username":"u","credential":"c"}],"usage":"live"}`)
	const p = `"(redacted)"`
	also := func(f *spec.Field) bool { return f.Name == "Sdp" || f.Name == "Username" }
	got := untyped(t, spec.RedactAlso(offer, in, also))
	if want := `{"0":` + p + `,"1":[{"0":"turn:x","1":` + p + `,"2":` + p + `}],"2":"live"}`; got != want {
		t.Errorf("RedactAlso: got %s, want %s", got, want)
	}
	if got, want := untyped(t, spec.RedactAlso(offer, in, nil)), untyped(t, spec.Redact(offer, in)); got != want {
		t.Errorf("RedactAlso without a predicate %s, Redact %s", got, want)
	}
	plain := spec.CommandField(&spec.Command{ID: 1, Name: "Plain", Fields: []spec.Field{{ID: 0, Name: "Usage", Type: str}}})
	pin := encode(t, plain, `{"usage":"live"}`)
	if got := untyped(t, spec.RedactAlso(plain, pin, also)); got != `{"0":"live"}` {
		t.Errorf("nothing on the list: %s", got)
	}
}
