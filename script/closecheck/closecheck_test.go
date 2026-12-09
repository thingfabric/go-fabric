// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package closecheck guards the part of ADR 0026 principle 5 a syntax
// tree can see beyond script/quiescecheck: a type that starts goroutines
// and has a Close takes a context in it, so its owner bounds the wait for
// that work (ADR 0036 decision 4, amended into ADR 0026 on 2026-12-07).
//
// The decision's full sentence — every type with a Close takes a context
// — does not hold for the tree: measured on 2026-12-09 with this walk, of
// the 80 types with a Close, 10 take a context, 48 take none and start no
// goroutine in a method, 22 take none and start one. The guard holds the
// narrower rule over the last group instead, per named type
// and syntactic (go/parser): a type one of whose methods contains a go
// statement (in a function literal included) and that declares a Close
// without a context.Context parameter is an entry of [exceptions]. The
// list may only shrink: a new type fails, and so does an entry that no
// longer starts a goroutine or whose Close took a context. A goroutine
// started by a constructor without a receiver is not seen.
//
// The walk covers the module's non-test files outside examples/, script/,
// notes/, docs/ and hidden directories, the nested modules included;
// package main is exempt.
package closecheck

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

// repoRoot is the module root, two levels above this package.
const repoRoot = "../.."

// skippedTop are the top-level directories the guard does not judge.
var skippedTop = map[string]bool{"examples": true, "script": true, "notes": true, "docs": true}

// unread is the reason of every entry the guard found when it was built:
// the finding, not a judgment that the type is safe.
const unread = "measured 2026-12-09 (PR D, D9): starts goroutines, Close takes no context; whether Close waits for them is not read here"

// exceptions are the types, keyed "dir.Type", that start goroutines and
// have a Close without a context, with the reason each may for now.
var exceptions = map[string]string{
	"binding.Manager":                      unread,
	"ble/bluez.peripheral":                 unread,
	"ble/esphome.Central":                  unread,
	"ble/esphome/esphometest.Proxy":        unread,
	"bridge/bridgetest.Commissioner":       unread,
	"client/discovery.Service":             unread,
	"client/exchange.Manager":              unread,
	"client/interaction.Interaction":       unread,
	"client/interaction.Subscription":      unread,
	"cluster/core.CommissionerControl":     unread,
	"cluster/core.Identify":                unread,
	"controller/ble.Channel":               unread,
	"controller/commissioner.Commissioner": unread,
	"controller/dcl.CertificateStore":      unread,
	"controller/internal/updates.Manager":  unread,
	"controller/topology.Service":          unread,
	"fabrictest.Controller":                unread,
	"fabrictest.Site":                      unread,
	"im/subscription.Manager":              unread,
	"transport/tcp.Conn":                   unread,
	"transport/tcp.Listener":               unread,
	"transport/udp.Listener":               unread,
}

// facts is what the walk finds about one named type.
type facts struct {
	starts     bool // a method contains a go statement
	closeNoCtx bool // declares Close without a context.Context parameter
}

// analyze walks root and returns the facts per "dir.Type".
func analyze(root string, skip map[string]bool) (map[string]*facts, error) {
	out := map[string]*facts{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (skip[strings.SplitN(rel, "/", 2)[0]] || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if f.Name.Name == "main" {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			recv := receiver(fd)
			if recv == "" {
				continue
			}
			key := dir + "." + recv
			fa := out[key]
			if fa == nil {
				fa = &facts{}
				out[key] = fa
			}
			if fd.Name.Name == "Close" && !takesContext(fd) {
				fa.closeNoCtx = true
			}
			if fd.Body != nil {
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if _, ok := n.(*ast.GoStmt); ok {
						fa.starts = true
					}
					return true
				})
			}
		}
		return nil
	})
	return out, err
}

// receiver is the name of fd's receiver type, "" for a function.
func receiver(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// takesContext reports whether a parameter of fd is a context.Context.
func takesContext(fd *ast.FuncDecl) bool {
	for _, p := range fd.Type.Params.List {
		if sel, ok := p.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Context" {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "context" {
				return true
			}
		}
	}
	return false
}

// violations returns the types that break the rule without an entry, and
// the entries that no longer apply.
func violations(types map[string]*facts, exc map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(types)) {
		f := types[k]
		if f.starts && f.closeNoCtx {
			if _, ok := exc[k]; !ok {
				out = append(out, k+" starts goroutines and its Close takes no context: take one and wait for the work until it ends (ADR 0036 decision 4)")
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(exc)) {
		if f := types[k]; f == nil || !f.starts || !f.closeNoCtx {
			out = append(out, k+" is an exception but no longer needs one: delete the entry")
		}
	}
	return out
}

// TestCloseTakesAContext holds the module to the rule and the exceptions
// to the tree.
func TestCloseTakesAContext(t *testing.T) {
	t.Parallel()
	types, err := analyze(repoRoot, skippedTop)
	if err != nil {
		t.Fatal(err)
	}
	closers := 0
	for _, f := range types {
		if f.closeNoCtx {
			closers++
		}
	}
	if len(types) < 500 || closers < 30 {
		t.Fatalf("%d types, %d with a Close without a context: the walk broke", len(types), closers)
	}
	for _, v := range violations(types, exceptions) {
		t.Error(v)
	}
}

// TestTheGuardSeesAnUnboundedClose holds the rule to the fixture under
// testdata/fixture: a type that starts a goroutine in a function literal
// and closes without a context is flagged; one whose Close takes a
// context, one that starts no goroutine and a function's goroutine are
// not; a stale entry is reported.
func TestTheGuardSeesAnUnboundedClose(t *testing.T) {
	t.Parallel()
	types, err := analyze("testdata", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := violations(types, map[string]string{"fixture.Bounded": "stale"})
	want := []string{
		"fixture.Unbounded starts goroutines and its Close takes no context: take one and wait for the work until it ends (ADR 0036 decision 4)",
		"fixture.Bounded is an exception but no longer needs one: delete the entry",
	}
	if !slices.Equal(got, want) {
		t.Errorf("violations %q, want %q", got, want)
	}
}
