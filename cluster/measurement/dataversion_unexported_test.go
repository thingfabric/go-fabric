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

// TestServersKeepTheirDataVersionUnexported holds review #23: a server's
// DataVersion is its own, reached through MatterDataVersion
// ([contract.ClusterDataVersion]) alone. No struct type of the package
// embeds contract.DataVersionTracker — directly, or through an embedded
// struct of the package, which the scan covers as one of its types — so
// neither Bump nor Current is in a server's method set, and no caller
// advances a version the server did not change. The scan reads every
// non-test file, so a new server is held to it without a list.
func TestServersKeepTheirDataVersionUnexported(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fields := 0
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
			for _, fl := range st.Fields.List {
				if !isSelector(fl.Type, contractName, "DataVersionTracker") {
					continue
				}
				if len(fl.Names) == 0 {
					t.Errorf("%s: %s embeds contract.DataVersionTracker: Bump and Current join its method set", name, ts.Name.Name)
					continue
				}
				fields++
			}
			return true
		})
	}
	if fields == 0 {
		t.Fatal("no server keeps a contract.DataVersionTracker field: the scan reads nothing")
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
