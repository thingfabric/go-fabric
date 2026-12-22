// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// heldByHand counts how the cluster packages hold the framework
// (cluster/specserver) by hand: the fields that put a server together from
// its parts, the methods written out although a holder could promote them,
// and the lines that assert an interface of the seam. A new server embeds
// specserver.SelfHeld, or *specserver.Server when it has no logic of its
// own, which are not counted, and writes only what differs. The counts are
// exact and only fall: lower a number in the commit that removes one.
var heldByHand = map[string]int{
	"field *specserver.Elements":       55,
	"field cluster.AttributeChanges":   25,
	"method EmitEvent":                 17,
	"method Handle":                    17,
	"method MatterDataVersion":         55,
	"method MatterDescribe":            50,
	"method OnAttributeChange":         45,
	"method OnAttributeReport":         3,
	"method SetAttributes":             47,
	"method SetBeforeWrite":            17,
	"method SetEndpoint":               34,
	"method SetMatterEventEmitter":     34,
	"asserts an interface of the seam": 160,
}

// TestTheFrameworkIsHeldByHandNoMore holds heldByHand to the sources of
// cluster/, its generated definitions and the framework itself left out.
func TestTheFrameworkIsHeldByHandNoMore(t *testing.T) {
	t.Parallel()
	got := map[string]int{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && slices.Contains([]string{"spec", "specserver", "wire", "testdata"}, path):
			return filepath.SkipDir
		case d.IsDir() || filepath.Dir(path) == "." || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		countHeld(f, got)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, way := range slices.Sorted(maps.Keys(heldByHand)) {
		switch n, held := got[way], heldByHand[way]; {
		case n > held:
			t.Errorf("%s: %d, was %d. Let a holder of cluster/specserver supply it (specserver.SelfHeld, *specserver.Server); write out only what differs", way, n, held)
		case n < held:
			t.Errorf("%s: %d, was %d. Lower the number in heldByHand", way, n, held)
		}
	}
}

// countHeld adds what f holds of the framework to got, by the keys of
// heldByHand.
func countHeld(f *ast.File, got map[string]int) {
	framework, base := importName(f, specserverPath), importName(f, "thingfabric.dev/go-fabric/cluster")
	named := func(e ast.Expr) string { // "*pkg.Type", with the package's own name
		prefix := ""
		if star, ok := e.(*ast.StarExpr); ok {
			prefix, e = "*", star.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		pkg, ok := sel.X.(*ast.Ident)
		switch {
		case !ok || pkg.Name == "":
			return ""
		case pkg.Name == framework:
			return prefix + "specserver." + sel.Sel.Name
		case pkg.Name == base:
			return prefix + "cluster." + sel.Sel.Name
		}
		return ""
	}
	count := func(way string) {
		if _, counted := heldByHand[way]; counted {
			got[way]++
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StructType:
			for _, field := range n.Fields.List {
				count("field " + named(field.Type))
			}
		case *ast.FuncDecl:
			if n.Recv != nil && framework != "" {
				count("method " + n.Name.Name)
			}
		case *ast.ValueSpec:
			if len(n.Names) == 1 && n.Names[0].Name == "_" && strings.HasPrefix(named(n.Type), "specserver.") {
				count("asserts an interface of the seam")
			}
		}
		return true
	})
}
