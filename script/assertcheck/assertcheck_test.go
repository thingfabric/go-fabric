// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package assertcheck guards the syntactic part of review decision E21
// (a public port's capability is part of its contract, not found by a
// type assertion that a wrapper silently loses; ADR 0026 principle 11).
//
// Whether the absence of a capability changes behaviour silently is not a
// syntactic question. What the tree shows is the form the hidden
// capability takes most plainly: a type assertion or type-switch case on
// an anonymous interface — x.(interface{ M() }) — probes for a method no
// named interface documents. The guard flags each, per "path: function"
// with its count, in the module's non-test files outside examples/,
// script/, notes/, docs/ and hidden directories (package main exempt),
// except two idioms that are no port capability:
//
//   - an interface of Unwrap methods only: the error chain's own
//     interfaces (errors.Unwrap's), read by a wrapper of errors;
//   - an interface of unexported methods only: a capability among a
//     package's own types, which no other package implements.
//
// Every other probe is an entry of [exceptions] with its count and reason,
// and the list may only shrink. A named interface asserted on a port
// (x.(contract.Lifecycle)) is not judged: a named interface is documented
// where it is declared, and whether its absence fails visibly is ADR
// 0036 decision 4's question, not this syntax's.
package assertcheck

import (
	"fmt"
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
// the finding, not a judgment that the probe fails visibly.
const unread = "measured 2026-12-09 (PR D, D9): probes an anonymous interface; not read against E21 here"

// exception is a function that probes anonymous interfaces: how often,
// and why it may.
type exception struct {
	probes int
	reason string
}

// exceptions are today's probes outside the two idioms, keyed
// "path: function". The list may only shrink.
var exceptions = map[string]exception{
	"bridge/conn.go: *Bridge.closeConnRoute":                                    {1, unread},
	"bridge/reply.go: *Bridge.connMessageLimit":                                 {1, unread},
	"bridge/session_descriptor.go: descriptorResolutionWired":                   {1, unread + " (finding #27)"},
	"cluster/spec/spectest/spectest.go: checkServer":                            {1, unread},
	"controller/commissioner/commissioner.go: *Commissioner.forgetCommissioned": {1, unread},
	"endpoint/devicetype_validation.go: *assembledSubject.ServerClusterShape":   {1, unread},
	"endpoint/materialize.go: mountScenes":                                      {1, unread},
	"internal/inflight/inflight.go: Of":                                         {1, unread},
	"internal/paritytest/onecommit.go: SetIsOneCommit":                          {1, unread},
	"internal/paritytest/onecommit.go: checkReports":                            {1, unread},
}

// sites are probes keyed "path: function", counted.
type sites map[string]int

// scan walks root and returns the probes outside the two idioms, and how
// many anonymous-interface probes it judged.
func scan(root string, skip map[string]bool) (sites, int, error) {
	found := sites{}
	judged := 0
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
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			name := fd.Name.Name
			if fd.Recv != nil && len(fd.Recv.List) > 0 {
				name = recvString(fd.Recv.List[0].Type) + "." + name
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				var probes []ast.Expr
				switch x := n.(type) {
				case *ast.TypeAssertExpr:
					if x.Type != nil {
						probes = append(probes, x.Type)
					}
				case *ast.CaseClause:
					probes = append(probes, x.List...)
				}
				for _, e := range probes {
					it, ok := e.(*ast.InterfaceType)
					if !ok {
						continue
					}
					judged++
					if !idiom(it) {
						found[rel+": "+name]++
					}
				}
				return true
			})
		}
		return nil
	})
	return found, judged, err
}

// idiom reports whether it is an interface of Unwrap methods only or of
// unexported methods only.
func idiom(it *ast.InterfaceType) bool {
	if it.Methods == nil || len(it.Methods.List) == 0 {
		return false
	}
	unwrap, unexported := true, true
	for _, m := range it.Methods.List {
		if len(m.Names) == 0 { // an embedded interface
			return false
		}
		for _, n := range m.Names {
			if n.Name != "Unwrap" {
				unwrap = false
			}
			if ast.IsExported(n.Name) {
				unexported = false
			}
		}
	}
	return unwrap || unexported
}

// recvString renders a receiver type: T or *T.
func recvString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return "*" + recvString(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return recvString(x.X)
	case *ast.IndexListExpr:
		return recvString(x.X)
	}
	return "?"
}

// violations compares the probes found with the exceptions.
func violations(found sites, exc map[string]exception) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(found)) {
		e, ok := exc[k]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s probes an anonymous interface %d×: a port's capability belongs in its contract (review E21) — name the interface where it is declared, or put the method in the port", k, found[k]))
		case found[k] != e.probes:
			out = append(out, fmt.Sprintf("%s probes an anonymous interface %d×, its exception says %d", k, found[k], e.probes))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(exc)) {
		if _, ok := found[k]; !ok {
			out = append(out, k+" is an exception but probes no anonymous interface any more: delete the entry")
		}
	}
	return out
}

// TestNoHiddenCapability holds the module to the rule and the exceptions
// to their counts.
func TestNoHiddenCapability(t *testing.T) {
	t.Parallel()
	found, judged, err := scan(repoRoot, skippedTop)
	if err != nil {
		t.Fatal(err)
	}
	if judged < 10 {
		t.Fatalf("%d anonymous-interface probes judged: the walk broke", judged)
	}
	for _, v := range violations(found, exceptions) {
		t.Error(v)
	}
}

// TestTheGuardSeesAHiddenCapability holds the rule to the fixture under
// testdata/fixture: an assertion and a type-switch case on an anonymous
// interface with an exported method are flagged; the error chain's Unwrap
// and a package-internal method are not; a stale entry is reported.
func TestTheGuardSeesAHiddenCapability(t *testing.T) {
	t.Parallel()
	found, judged, err := scan("testdata", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := sites{"fixture/fixture.go: Probe": 2}
	if !maps.Equal(found, want) || judged != 4 {
		t.Errorf("found %v (%d judged), want %v (4 judged)", found, judged, want)
	}
	got := violations(found, map[string]exception{"fixture/fixture.go: Gone": {1, "stale"}})
	wantV := []string{
		"fixture/fixture.go: Probe probes an anonymous interface 2×: a port's capability belongs in its contract (review E21) — name the interface where it is declared, or put the method in the port",
		"fixture/fixture.go: Gone is an exception but probes no anonymous interface any more: delete the entry",
	}
	if !slices.Equal(got, wantV) {
		t.Errorf("violations %q, want %q", got, wantV)
	}
}
