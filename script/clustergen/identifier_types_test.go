// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
)

// TestIdentifierTypesMatchStored binds the generator's identifierTypes to
// the runtime mapping spec.Stored converts with (cluster/spec/stored.go
// identifier): every identifier type the generator declares a State field
// with is the type Stored returns for a value of it, at one of the widths,
// and Stored converts no further type name to a datatype type. One table
// changed without the other would leave a typed State field that
// spec.Assign passes over (review of PR A, L2 of reviewer 3).
func TestIdentifierTypesMatchStored(t *testing.T) {
	t.Parallel()
	typed := func(name string) string {
		for _, bits := range []int{8, 16, 32, 64} {
			v := spec.Stored(spec.Type{Name: name, Kind: spec.KindUint, Bits: bits}, uint64(1))
			if rt := reflect.TypeOf(v); rt.PkgPath() == "thingfabric.dev/go-fabric/datatype" {
				return "datatype." + rt.Name()
			}
		}
		return ""
	}
	for name, want := range identifierTypes {
		if got := typed(name); got != want {
			t.Errorf("identifierTypes[%q] = %s, spec.Stored converts it to %q", name, want, got)
		}
	}
	// The other direction: every type name the runtime mapping names —
	// the string literals of cluster/spec/stored.go's identifier — is
	// listed.
	f, err := parser.ParseFile(token.NewFileSet(), "../../cluster/spec/stored.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names int
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "identifier" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			names++
			name, _ := strconv.Unquote(lit.Value)
			if _, listed := identifierTypes[name]; !listed {
				t.Errorf("spec.Stored converts %q, identifierTypes does not list it", name)
			}
			return true
		})
	}
	if names != len(identifierTypes) {
		t.Errorf("stored.go identifier names %d type names, identifierTypes %d", names, len(identifierTypes))
	}
}
