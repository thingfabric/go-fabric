// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package slogcheck guards the injected-logger half of ADR 0026
// principle 9: every component takes a *slog.Logger, and slog.Default()
// is only the default of one left nil. A component that reaches for the
// process logger on its own logs past the host's choice of handler,
// level and attributes.
//
// The rule is syntactic (go/parser, no type checking) over the module's
// non-test Go files outside examples/, script/, notes/, docs/ and
// .claude/, as script/slogkeys walks them; package main is exempt (a
// program owns the process logger). A call slog.Default() passes in two
// shapes:
//
//   - the nil default: `if x == nil { x = slog.Default() }`, the
//     assignment's target the expression the condition compares with nil;
//   - the same as an expression: `cmp.Or(x, slog.Default())`;
//   - a logger accessor: `return slog.Default()` as a function's last
//     statement after `if x != nil { return x }` (an init statement
//     `if l := x; l != nil { return l }` included), or a return of it
//     inside `if x == nil { … }`.
//
// Every other call is an entry of [exceptions] — "path: function" with
// its count and its reason — and the list may only shrink: a new call
// fails, and so does an entry whose calls are gone or fewer.
package slogcheck

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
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
var skippedTop = map[string]bool{
	"examples": true, "script": true, "notes": true, ".claude": true, ".git": true, "docs": true,
}

// exception is a function that calls slog.Default() outside the two
// shapes: how many calls, and why it may.
type exception struct {
	calls  int
	reason string
}

// exceptions are today's calls outside the two shapes, keyed
// "path: function", each with its reason. The list may only shrink.
var exceptions = map[string]exception{
	"cluster/core/basic_information.go: SoftwareVersionFromString": {1, "an exported package function (string to SoftwareVersion) without a component; a clamped version is logged where no logger reaches"},
	"cluster/core/operational_credentials.go: WithInvokeSession":   {1, "an exported context helper without a component; it logs a dropped non-pointer key, a programming error of the caller"},
	"cluster/energy/heldtimer.go: logger":                          {1, "a panic a timer contained is logged; a server has no configuration to hold a logger (as specserver's request checks)"},
	"cluster/specserver/request_check.go: logger":                  {1, "the package's request checks run on a generated definition, which carries no configuration to hold a logger"},
	"controller/client/sqlstore/schema.go: moveOlderNodes":         {1, "Apply takes a context and a database, and no configuration to hold a logger; what an upgrade moved is logged where it is known"},
	"store/schema.go: deleteOrphans":                               {1, "Apply takes a context and a database, and no configuration to hold a logger; what an upgrade deleted is logged where it is known"},
	"tlv/encode.go: (package)":                                     {1, "tlv's package-level Logger hook: its initial value, which logger() compares to resolve slog.Default() per call"},
	"tlv/encode.go: logger":                                        {1, "tlv's package-level Logger hook (no component to inject into): the process default while the hook is unset"},
}

// call sites, keyed "path: function", counted.
type sites map[string]int

// scan walks root and returns the calls of slog.Default() outside the two
// shapes, and how many calls it judged.
func scan(root string, skip map[string]bool) (sites, int, error) {
	bad := sites{}
	judged := 0
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (skip[strings.SplitN(rel, "/", 2)[0]] || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if f.Name.Name == "main" {
			return nil
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) > 0 {
				name = exprString(fset, fd.Recv.List[0].Type) + "." + name
			}
			n, b := judge(fset, fd.Body)
			judged += n
			if b > 0 {
				bad[rel+": "+name] += b
			}
		}
		// A package-level var initialised with slog.Default() is a
		// call outside both shapes too.
		for _, decl := range f.Decls {
			if gd, ok := decl.(*ast.GenDecl); ok {
				ast.Inspect(gd, func(n ast.Node) bool {
					if isDefaultCall(n) {
						judged++
						bad[rel+": (package)"]++
					}
					return true
				})
			}
		}
		return nil
	})
	return bad, judged, err
}

// judge counts the calls of slog.Default() in body and how many of them
// stand outside the two shapes. A function literal's body is judged as a
// function of its own.
func judge(fset *token.FileSet, body *ast.BlockStmt) (judged, bad int) {
	allowed := map[ast.Node]bool{}
	markAllowed(fset, body, allowed)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			markAllowed(fset, lit.Body, allowed)
		}
		if isDefaultCall(n) {
			judged++
			if !allowed[n] {
				bad++
			}
		}
		return true
	})
	return judged, bad
}

// markAllowed marks the calls in the two shapes inside block (nested
// blocks included).
func markAllowed(fset *token.FileSet, block *ast.BlockStmt, allowed map[ast.Node]bool) {
	ast.Inspect(block, func(n ast.Node) bool {
		// The cmp.Or shape: the default as the second operand.
		if call, ok := n.(*ast.CallExpr); ok && len(call.Args) == 2 && isDefaultCall(call.Args[1]) {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Or" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "cmp" {
					allowed[call.Args[1]] = true
				}
			}
		}
		blk, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for i, st := range blk.List {
			ifs, ok := st.(*ast.IfStmt)
			if ok {
				// if x == nil { x = slog.Default() } / { return slog.Default() }
				if x, ok := nilCompare(ifs.Cond, token.EQL); ok {
					for _, inner := range ifs.Body.List {
						switch s := inner.(type) {
						case *ast.AssignStmt:
							if len(s.Lhs) == 1 && len(s.Rhs) == 1 && isDefaultCall(s.Rhs[0]) && exprString(fset, s.Lhs[0]) == exprString(fset, x) {
								allowed[s.Rhs[0]] = true
							}
						case *ast.ReturnStmt:
							if len(s.Results) == 1 && isDefaultCall(s.Results[0]) {
								allowed[s.Results[0]] = true
							}
						}
					}
				}
			}
			// The accessor shape: a return of the default after the non-nil return.
			ret, ok := st.(*ast.ReturnStmt)
			if !ok || i == 0 || len(ret.Results) != 1 || !isDefaultCall(ret.Results[0]) {
				continue
			}
			prev, ok := blk.List[i-1].(*ast.IfStmt)
			if !ok || prev.Else != nil || len(prev.Body.List) != 1 {
				continue
			}
			x, ok := nilCompare(prev.Cond, token.NEQ)
			if !ok {
				continue
			}
			if r, ok := prev.Body.List[0].(*ast.ReturnStmt); ok && len(r.Results) == 1 && exprString(fset, r.Results[0]) == exprString(fset, x) {
				allowed[ret.Results[0]] = true
			}
		}
		return true
	})
}

// nilCompare returns x of `x <op> nil`.
func nilCompare(cond ast.Expr, op token.Token) (ast.Expr, bool) {
	be, ok := cond.(*ast.BinaryExpr)
	if !ok || be.Op != op {
		return nil, false
	}
	if id, ok := be.Y.(*ast.Ident); ok && id.Name == "nil" {
		return be.X, true
	}
	return nil, false
}

// isDefaultCall reports whether n is the call slog.Default().
func isDefaultCall(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Default" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "slog"
}

func exprString(fset *token.FileSet, e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, fset, e)
	return b.String()
}

// violations compares the calls found with the exceptions: a call not
// listed, a listed count that grew, and an entry that shrank or went.
func violations(found sites, exc map[string]exception) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(found)) {
		e, ok := exc[k]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s calls slog.Default() %d× outside the nil default of an injected logger (ADR 0026 principle 9): take a *slog.Logger", k, found[k]))
		case found[k] > e.calls:
			out = append(out, fmt.Sprintf("%s calls slog.Default() %d×, its exception allows %d", k, found[k], e.calls))
		case found[k] < e.calls:
			out = append(out, fmt.Sprintf("%s calls slog.Default() %d×, its exception says %d: lower the count", k, found[k], e.calls))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(exc)) {
		if _, ok := found[k]; !ok {
			out = append(out, k+" is an exception but calls slog.Default() no more: delete the entry")
		}
	}
	return out
}

// TestInjectedLoggers holds the module to the rule and the exceptions to
// their counts.
func TestInjectedLoggers(t *testing.T) {
	t.Parallel()
	found, judged, err := scan(repoRoot, skippedTop)
	if err != nil {
		t.Fatal(err)
	}
	if judged < 60 {
		t.Fatalf("%d calls of slog.Default() judged: the walk broke", judged)
	}
	for _, v := range violations(found, exceptions) {
		t.Error(v)
	}
}

// TestTheGuardSeesAProcessLogger holds the shapes to the fixture under
// testdata/fixture: the nil default, cmp.Or and the accessor pass; a
// package variable, a direct call, one in a function literal and a nil
// default assigned to another variable are flagged; and the exceptions
// are held to their counts.
func TestTheGuardSeesAProcessLogger(t *testing.T) {
	t.Parallel()
	found, judged, err := scan("testdata", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := sites{"fixture/fixture.go: (package)": 1, "fixture/fixture.go: *component.direct": 2, "fixture/fixture.go: wrongTarget": 1}
	if !maps.Equal(found, want) || judged != 7 {
		t.Errorf("found %v (%d judged), want %v (7 judged)", found, judged, want)
	}
	got := violations(found, map[string]exception{
		"fixture/fixture.go: (package)":         {1, "listed"},
		"fixture/fixture.go: *component.direct": {1, "fewer than found"},
		"fixture/fixture.go: wrongTarget":       {2, "more than found"},
		"fixture/gone.go: f":                    {1, "stale"},
	})
	wantV := []string{
		"fixture/fixture.go: *component.direct calls slog.Default() 2×, its exception allows 1",
		"fixture/fixture.go: wrongTarget calls slog.Default() 1×, its exception says 2: lower the count",
		"fixture/gone.go: f is an exception but calls slog.Default() no more: delete the entry",
	}
	if !slices.Equal(got, wantV) {
		t.Errorf("violations %q, want %q", got, wantV)
	}
}
