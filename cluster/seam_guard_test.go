// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sources parses the sources of cluster/, tests and generated definitions left
// out, by their path.
func sources(t *testing.T) map[string]*ast.File {
	t.Helper()
	fset, files := token.NewFileSet(), map[string]*ast.File{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path == "spec":
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		files[filepath.ToSlash(path)] = f
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// closedElsewhere are the functions that open a collector of a host set and hand
// its close on, as "file: function", with who closes it.
var closedElsewhere = map[string]string{
	"energy/devicemanagement.go: begin":  "the returned function commits it; each caller defers it",
	"specserver/tx.go: Begin":            "the public form; its callers are held to the same rule",
	"energy/evse.go: lock":               "unlock commits it, once per lock",
	"energy/waterheater.go: EndBoost":    "tell, deferred, commits it",
	"energy/waterheater.go: boost":       "tell, deferred, commits it",
	"energy/waterheater.go: cancelBoost": "tell, deferred, commits it",
	"boolcfg/boolcfg.go: storeLocked":    "the returned function commits it; each caller queues it with the store",
	"camera/state.go: begin":             "the returned function commits it; each caller defers it",
	"tls/client.go: publishFor":          "hostcall.Tell, deferred, commits it, or hands it to the caller that holds a lock",
}

// TestEveryCollectorIsClosed: a function under cluster/ that opens a host set's
// collector (changetx.Begin, specserver.Server.Begin) defers its close, or is
// listed in closedElsewhere. One that is never closed would withhold every later
// change of its server.
func TestEveryCollectorIsClosed(t *testing.T) {
	t.Parallel()
	found := map[string]bool{}
	for file, f := range sources(t) {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			opens, closes := map[string]bool{}, map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Begin" && !strings.HasPrefix(file, "core/ota_") { // an OTA set's is another Begin
						opens[types.ExprString(n)] = true
					}
				case *ast.DeferStmt:
					ast.Inspect(n, func(d ast.Node) bool {
						if call, ok := d.(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Close" || sel.Sel.Name == "Commit") {
								closes[types.ExprString(sel.X)] = true
							}
						}
						return true
					})
				}
				return true
			})
			if len(opens) == 0 || len(closes) > 0 {
				continue
			}
			at := file + ": " + fn.Name.Name
			found[at] = true
			if closedElsewhere[at] == "" {
				t.Errorf("%s opens a collector and does not defer its close", at)
			}
		}
	}
	for at := range closedElsewhere {
		if !found[at] {
			t.Errorf("%s is listed in closedElsewhere and is no such function: remove the entry", at)
		}
	}
}

// TestEveryNotifierSettles: a type under cluster/ that has the listeners of its
// changes has the wait of the dispatcher too ([contract.ChangeSettler]): by a
// method beside its OnAttributeChange, or by embedding both. Without it a
// response could leave before what its command changed was told.
func TestEveryNotifierSettles(t *testing.T) {
	t.Parallel()
	methods := map[string][]string{} // by package directory and receiver type
	for file, f := range sources(t) {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			typ := fn.Recv.List[0].Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			at := filepath.ToSlash(filepath.Dir(file)) + ": " + types.ExprString(typ)
			methods[at] = append(methods[at], fn.Name.Name)
		}
	}
	n := 0
	for at, has := range methods {
		if !slices.Contains(has, "OnAttributeChange") {
			continue
		}
		n++
		if !slices.Contains(has, "SettleChanges") {
			t.Errorf("%s has OnAttributeChange and no SettleChanges", at)
		}
	}
	if n < 40 {
		t.Errorf("found %d types with OnAttributeChange, want the servers of the module", n)
	}
}

// TestNoServerEmbedsItsChanges: a struct under cluster/ holds a
// cluster.AttributeChanges in a field and forwards what its callers need. Embedded,
// it would hand a host Lock, PauseChanges and the methods that tell, with which the
// host could hold back every change of the server or tell one that is none.
func TestNoServerEmbedsItsChanges(t *testing.T) {
	t.Parallel()
	held := 0
	for file, f := range sources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				typ := field.Type
				if star, ok := typ.(*ast.StarExpr); ok {
					typ = star.X
				}
				if types.ExprString(typ) != "cluster.AttributeChanges" {
					continue
				}
				held++
				if len(field.Names) == 0 {
					t.Errorf("%s: a struct embeds cluster.AttributeChanges: name the field", file)
				}
			}
			return true
		})
	}
	if held < 20 {
		t.Errorf("found %d fields of cluster.AttributeChanges, want those of the servers", held)
	}
}
