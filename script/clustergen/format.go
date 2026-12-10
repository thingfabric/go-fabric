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

// datatypeImport is the package of the Matter identifier types the
// generated code names (ClusterID, AttributeID, ..., wave v0.36.0).
const datatypeImport = "thingfabric.dev/go-fabric/datatype"

// formatGo gofmts generated source and, when the source names the datatype
// package, adds its import: whether a file needs it follows from the
// cluster's ids and field types, which no template knows up front.
func formatGo(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return format.Source(src)
	}
	uses := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "datatype" && id.Obj == nil {
				uses = true
			}
		}
		return !uses
	})
	if !uses || !astutil.AddImport(fset, f, datatypeImport) {
		return format.Source(src)
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, f); err != nil {
		return nil, err
	}
	return format.Source(buf.Bytes())
}
