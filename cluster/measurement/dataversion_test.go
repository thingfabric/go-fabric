// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package measurement_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestServersKeepNoDataVersion: no struct type of the package holds a
// contract.DataVersionTracker. The servers project a source and hold no
// value to know a change by, so a tracker of theirs would stand still and
// hide every change from a peer that reads with a version filter; the
// endpoint keeps the version. The scan reads every non-test file, so a new
// server is held to it without a list.
func TestServersKeepNoDataVersion(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	structs := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		contractName := importName(f, "thingfabric.dev/go-fabric/contract")
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			structs++
			for _, fl := range st.Fields.List {
				if isSelector(fl.Type, contractName, "DataVersionTracker") {
					t.Errorf("%s: %s holds a contract.DataVersionTracker nothing advances", name, ts.Name.Name)
				}
			}
			return true
		})
	}
	if structs == 0 {
		t.Fatal("the scan found no struct type")
	}
}

// importName is the name f refers to the package at path by, "" when f
// does not import it.
func importName(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) != path {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// isSelector reports whether expr is pkg.name with pkg not empty.
func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || pkg == "" || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
