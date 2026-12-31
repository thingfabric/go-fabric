// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cluster_test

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

// heldByHand counts how the cluster packages hold the framework
// (cluster/specserver) by hand: the struct fields of its types that put a
// server together from its parts, the methods written out although a holder
// could promote them, and the lines that assert an interface of the seam. A
// new server embeds specserver.SelfHeld, or *specserver.Server when it has
// no logic of its own, which are not counted, and writes only what differs.
// The counts are exact and only fall: lower a number in the commit that
// removes one. A field of a type that is not listed is a new way to hold the
// framework, and fails.
//
// The Elements were 56 as long as a server without a selection of its own
// shared a package variable, which is no field and was not counted. What a
// cluster is follows from the Matter version of the server's configuration, so
// those servers hold it as the others do.
//
// The methods OnAttributeChange and OnAttributeReport were 45 and 3 as long as
// nine servers embedded cluster.AttributeChanges, whose methods to tell a change
// they handed to a host with it (TestNoServerEmbedsItsChanges). OnAttributeReport
// was 6 as long as the bridge counted what a host sets on the Thermostat and its
// own notifier announces as two changes; the report view is what it settles them by.
var heldByHand = map[string]int{
	"field *specserver.Elements":       70,
	"field *specserver.Server":         34,
	"field *specserver.Tx":             2,
	"field cluster.AttributeChanges":   26,
	"field specserver.Events":          14,
	"field specserver.HostHandlers":    10,
	"field specserver.SelfHeld":        7,
	"field specserver.Sink":            2,
	"field specserver.WriteVeto":       15,
	"method EmitEvent":                 17,
	"method Handle":                    17,
	"method MatterDataVersion":         55,
	"method MatterDescribe":            50,
	"method OnAttributeChange":         54,
	"method OnAttributeReport":         7,
	"method SetAttributes":             47,
	"method SetBeforeWrite":            17,
	"method SetEndpoint":               34,
	"method SetMatterEventEmitter":     34,
	"asserts an interface of the seam": 160,
}

// handedOver are the types of the framework a function of a cluster package
// may take: what a call or a configuration hands over, and the server a
// package's own rules run on. They are not counted. A parameter of any other
// type is a new way to pass the framework around, and fails.
var handedOver = map[string]bool{
	"*specserver.Elements":      true,
	"*specserver.Selection":     true,
	"*specserver.Server":        true,
	"*specserver.Tx":            true,
	"specserver.CommandHandler": true,
	"specserver.Config":         true,
	"specserver.Patch":          true,
	"specserver.Selection":      true,
	"specserver.Siblings":       true,
	"specserver.StoreCall":      true,
}

// TestTheFrameworkIsHeldByHandNoMore holds heldByHand and handedOver to the
// sources of cluster/, its generated definitions and the framework itself
// left out.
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
	for _, p := range heldProblems(got) {
		t.Error(p)
	}
	for typ := range handedOver {
		if got["parameter "+typ] == 0 {
			t.Errorf("no function takes a %s any more: drop it from handedOver", typ)
		}
	}
}

// TestTheRatchetSeesANewWay plants a server that holds the framework in
// ways no table lists.
func TestTheRatchetSeesANewWay(t *testing.T) {
	t.Parallel()
	const planted = `package x

import fw "thingfabric.dev/go-fabric/cluster/specserver"

type Server struct {
	fw.SelfHeld
	kept  fw.SelfHeld
	parts map[string]*fw.WriteVeto
}

func (s *Server) adopt(v *fw.WriteVeto, p fw.Patch) {}

func (s *Server) MatterDescribe() {}
`
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", planted, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := maps.Clone(heldByHand)
	countHeld(f, got)
	problems := heldProblems(got)
	for _, want := range []string{"field specserver.SelfHeld", "field *specserver.WriteVeto", "parameter *specserver.WriteVeto", "method MatterDescribe"} {
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.HasPrefix(p, want+":") }) {
			t.Errorf("the planted %q passes: %q", want, problems)
		}
	}
	if len(problems) != 4 {
		t.Errorf("%d problems, want the four planted: %q", len(problems), problems)
	}
}

// heldProblems are the counts of got that heldByHand and handedOver do not
// have.
func heldProblems(got map[string]int) []string {
	const advice = "Let a holder of cluster/specserver supply it (specserver.SelfHeld, *specserver.Server); write out only what differs"
	var out []string
	for _, way := range slices.Sorted(maps.Keys(got)) {
		held, listed := heldByHand[way]
		typ, parameter := strings.CutPrefix(way, "parameter ")
		switch {
		case parameter && !handedOver[typ]:
			out = append(out, way+": not in handedOver. "+advice)
		case parameter:
		case !listed:
			out = append(out, way+": a new way to hold the framework. "+advice)
		case got[way] > held:
			out = append(out, fmt.Sprintf("%s: %d, was %d. %s", way, got[way], held, advice))
		}
	}
	for _, way := range slices.Sorted(maps.Keys(heldByHand)) {
		if got[way] < heldByHand[way] {
			out = append(out, fmt.Sprintf("%s: %d, was %d. Lower the number in heldByHand", way, got[way], heldByHand[way]))
		}
	}
	return out
}

// countHeld adds what f holds of the framework to got: "field" and
// "parameter" with the type, at any depth of the field's or parameter's own
// type, "method" for the names of heldByHand, and the assertions.
func countHeld(f *ast.File, got map[string]int) {
	framework, base := importName(f, specserverPath), importName(f, "thingfabric.dev/go-fabric/cluster")
	count := func(what string, list *ast.FieldList) {
		for _, field := range list.List {
			for _, typ := range frameworkTypes(field.Type, framework, base) {
				if what == "field" && len(field.Names) == 0 && (typ == "specserver.SelfHeld" || typ == "*specserver.Server") {
					continue
				}
				got[what+" "+typ]++
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.StructType:
			count("field", n.Fields)
		case *ast.FuncType:
			count("parameter", n.Params)
		case *ast.FuncDecl:
			if _, counted := heldByHand["method "+n.Name.Name]; counted && n.Recv != nil && framework != "" {
				got["method "+n.Name.Name]++
			}
		case *ast.ValueSpec:
			if len(n.Names) == 1 && n.Names[0].Name == "_" && n.Type != nil && len(frameworkTypes(n.Type, framework, "")) > 0 {
				got["asserts an interface of the seam"]++
			}
		}
		return true
	})
}

// frameworkTypes are the types of the framework in the type e —
// specserver's, imported as framework, and cluster.AttributeChanges,
// imported as base —, each with its star. The parameters of a function type
// are counted where it stands, not here.
func frameworkTypes(e ast.Expr, framework, base string) []string {
	var out []string
	star := false
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncType, *ast.StructType:
			return false
		case *ast.StarExpr:
			star = true
			return true
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok {
				prefix := ""
				if star {
					prefix = "*"
				}
				switch {
				case framework != "" && pkg.Name == framework:
					out = append(out, prefix+"specserver."+n.Sel.Name)
				case base != "" && pkg.Name == base && n.Sel.Name == "AttributeChanges":
					out = append(out, prefix+"cluster."+n.Sel.Name)
				}
			}
			star = false
			return false
		}
		if n != nil {
			star = false
		}
		return true
	})
	return out
}
