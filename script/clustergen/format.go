// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path"

	"golang.org/x/tools/go/ast/astutil"
)

// autoImports are the packages the generated code names whose need
// follows from the cluster's ids, field types and conformance, which no
// template knows up front: the Matter identifier types (ClusterID,
// AttributeID, ..., wave v0.36.0), the conformance node types (N1) and
// contract.Status (WC-C6-GEN-1).
var autoImports = map[string]string{
	"contract": "thingfabric.dev/go-fabric/contract",
	"datatype": "thingfabric.dev/go-fabric/datatype",
	"schema":   "thingfabric.dev/go-fabric/schema",
}

// formatGo gofmts generated source and adds the import of each
// [autoImports] package, and of each extra path, the source names.
func formatGo(src []byte, extra ...string) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return format.Source(src)
	}
	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil {
				uses[id.Name] = true
			}
		}
		return true
	})
	paths := make([]string, 0, 3+len(extra))
	paths = append(paths, autoImports["contract"], autoImports["datatype"], autoImports["schema"])
	paths = append(paths, extra...)
	added := false
	for _, p := range paths {
		if uses[path.Base(p)] && astutil.AddImport(fset, f, p) {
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
