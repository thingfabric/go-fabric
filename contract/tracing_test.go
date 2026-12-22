// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
)

// TestTracingSetsAreComplete: every Span…, SpanEvent… and Trace…
// constant of tracing.go is listed once in its set function, and every
// attribute key carries the "matter." prefix (concept v16 §D).
func TestTracingSetsAreComplete(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "tracing.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string][]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, _ := strconv.Unquote(lit.Value)
				switch {
				case strings.HasPrefix(n.Name, "SpanEvent"):
					declared["event"] = append(declared["event"], v)
				case strings.HasPrefix(n.Name, "Span"):
					declared["span"] = append(declared["span"], v)
				case strings.HasPrefix(n.Name, "Trace"):
					declared["key"] = append(declared["key"], v)
				}
			}
		}
	}
	for kind, listed := range map[string][]string{
		"span":  contract.SpanNames(),
		"event": contract.SpanEventNames(),
		"key":   contract.TraceAttrKeys(),
	} {
		d := slices.Clone(declared[kind])
		l := slices.Clone(listed)
		slices.Sort(d)
		slices.Sort(l)
		if len(d) == 0 || !slices.Equal(d, slices.Compact(slices.Clone(l))) || !slices.Equal(d, l) {
			t.Errorf("%s: declared %v, listed %v", kind, d, l)
		}
	}
	for _, k := range contract.TraceAttrKeys() {
		if !strings.HasPrefix(k, "matter.") {
			t.Errorf("attribute key %q lacks the matter. prefix", k)
		}
	}
	for _, n := range contract.SpanNames() {
		if !strings.HasPrefix(n, "matter.") {
			t.Errorf("span name %q lacks the matter. prefix", n)
		}
	}
}

// TestSpanKindString names each kind.
func TestSpanKindString(t *testing.T) {
	t.Parallel()
	for k, want := range map[contract.SpanKind]string{
		contract.SpanInternal: "internal", contract.SpanServer: "server", contract.SpanClient: "client",
	} {
		if got := k.String(); got != want {
			t.Errorf("%d: %q, want %q", k, got, want)
		}
	}
}
