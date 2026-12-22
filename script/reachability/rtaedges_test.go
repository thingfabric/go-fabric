// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"path/filepath"
	"sort"
	"testing"

	"golang.org/x/tools/go/callgraph/rta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// TestRTAEdgesMatchTheCallGraph holds rtaEdges to the call graph it stands in
// for. calledFrom no longer asks RTA for a graph (it does not fit a CI runner on
// this module) but rebuilds RTA's edges from rta.go's rules; if an x/tools bump
// changes those rules, the two walks part here instead of the inventory
// drifting unnoticed. The program under testdata/edges carries one construct
// per edge kind: static, invoke-mode, dynamic (closures, method values, method
// expressions, address-taken functions in a map) and generic instances.
func TestRTAEdgesMatchTheCallGraph(t *testing.T) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedDeps | packages.NeedTypes |
			packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedTypesSizes,
		Dir: filepath.Join("testdata", "edges"),
	}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("testdata/edges does not load")
	}
	prog, ssaPkgs := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	mainPkg := ssaPkgs[0]
	roots := []*ssa.Function{mainPkg.Func("main"), mainPkg.Func("init")}

	want := calledFromGraph(rta.Analyze(roots, true), roots)
	got := calledFrom(rta.Analyze(roots, false), roots)

	var onlyGraph, onlyEdges []string
	for k := range want {
		if !got[k] {
			onlyGraph = append(onlyGraph, k)
		}
	}
	for k := range got {
		if !want[k] {
			onlyEdges = append(onlyEdges, k)
		}
	}
	sort.Strings(onlyGraph)
	sort.Strings(onlyEdges)
	if len(onlyGraph) > 0 || len(onlyEdges) > 0 {
		t.Errorf("rtaEdges and RTA's call graph disagree:\n only via the graph: %v\n only via rtaEdges: %v",
			onlyGraph, onlyEdges)
	}

	// The comparison is only worth something if the walk reaches through every
	// edge kind — and stops where RTA stops.
	for _, fn := range []string{
		"edges.hookA", "edges.hookB", // dynamic, address-taken in a map and in init
		"edges.double", "edges.triple", // dynamic func(int) int, one from a deferred closure
		"(edges.Sq).Area", "(*edges.Circ).Area", // invoke through Shape
		"(edges.Sq).Name", "(*edges.Circ).Name", // invoke through Named, method expression
		"edges.Map[int]", "edges.Map[string]", "edges.Map", // generic instances and their origin
		"edges.Total[edges.Sq]",
		"edges.hookViaDynamicEdge", // dynamic, address-taken only in an uncalled method
	} {
		if !want[fn] {
			t.Errorf("%s not called — the fixture no longer exercises its edge", fn)
		}
	}
	for _, fn := range []string{"edges.hookUnused", "edges.unreached", "(edges.NeverBoxed).Area", "(edges.Holder).Hook"} {
		if want[fn] {
			t.Errorf("%s called — RTA should not reach it", fn)
		}
	}
}

// calledFromGraph is calledFrom as it was with RTA's call graph: the reference
// the test holds rtaEdges to.
func calledFromGraph(res *rta.Result, roots []*ssa.Function) map[string]bool {
	seen := make(map[*ssa.Function]bool)
	queue := append([]*ssa.Function(nil), roots...)
	for len(queue) > 0 {
		fn := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if fn == nil || seen[fn] {
			continue
		}
		seen[fn] = true
		if n := res.CallGraph.Nodes[fn]; n != nil {
			for _, e := range n.Out {
				queue = append(queue, e.Callee.Func)
			}
		}
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				for _, op := range instr.Operands(nil) {
					if op == nil || *op == nil {
						continue
					}
					if g, ok := (*op).(*ssa.Function); ok {
						queue = append(queue, g)
					}
				}
			}
		}
		queue = append(queue, fn.AnonFuncs...)
	}
	called := make(map[string]bool, len(seen))
	for fn := range seen {
		called[fn.RelString(nil)] = true
		if o := fn.Origin(); o != nil {
			called[o.RelString(nil)] = true
		}
	}
	return called
}
