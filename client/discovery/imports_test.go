// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package discovery

import (
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestImportsAreWhatTheDocSays holds the package doc's sentence on its
// imports to the code: mdns, clock, datatype, internal/netiface, internal/observe,
// internal/ordered, internal/outbox and the standard library only.
func TestImportsAreWhatTheDocSays(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{
		"thingfabric.dev/go-fabric/mdns":              true,
		"thingfabric.dev/go-fabric/clock":             true,
		"thingfabric.dev/go-fabric/datatype":          true,
		"thingfabric.dev/go-fabric/internal/netiface": true,
		"thingfabric.dev/go-fabric/internal/observe":  true,
		"thingfabric.dev/go-fabric/internal/ordered":  true,
		"thingfabric.dev/go-fabric/internal/outbox":   true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") && !allowed[path] {
				t.Errorf("%s imports %s; doc.go says the package imports mdns, clock, datatype, internal/netiface, internal/observe, internal/ordered, internal/outbox and the standard library only", name, path)
			}
		}
	}
}
