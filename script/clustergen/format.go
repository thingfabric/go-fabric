// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"

	"golang.org/x/tools/go/ast/astutil"
)

// autoImports are the packages the generated code names whose need
// follows from the cluster's ids, field types and conformance, which no
// template knows up front: the Matter identifier types (ClusterID,
// AttributeID, ..., wave v0.36.0) and the conformance node types (N1).
var autoImports = map[string]string{
	"datatype": "thingfabric.dev/go-fabric/datatype",
	"schema":   "thingfabric.dev/go-fabric/schema",
}

// formatGo gofmts generated source and adds the import of each
// [autoImports] package the source names.
func formatGo(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return format.Source(src)
	}
	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && autoImports[id.Name] != "" {
				uses[id.Name] = true
			}
		}
		return true
	})
	added := false
	for _, name := range []string{"datatype", "schema"} {
		if uses[name] && astutil.AddImport(fset, f, autoImports[name]) {
			added = true
		}
	}
	if !added {
		return format.Source(src)
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, f); err != nil {
		return nil, err
	}
	return format.Source(buf.Bytes())
}
