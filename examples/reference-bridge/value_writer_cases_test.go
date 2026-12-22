// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/idvalue"
	"thingfabric.dev/go-fabric/internal/valueenc"

	matterbridge "thingfabric.dev/go-fabric/bridge"

	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

var updateValueWriterCases = flag.Bool("update-value-writer-cases", false,
	"rewrite examples/reference-bridge/testdata/value-writer-cases.json")

// valueWriterCasesGolden is the measured list of which case of the
// bridge's attribute value writer each attribute of the reference daemon
// takes (review finding #26, measurement M1).
const valueWriterCasesGolden = "testdata/value-writer-cases.json"

// valueWriterFuncs are the functions of bridge/reply.go whose type switches
// make up the bridge's attribute value writer's own cases; a value no case
// takes goes to the writer's fall-through ("default").
var valueWriterFuncs = map[string]bool{"defaultAttributeValueWriter": true, "residualValue": true}

// valueWriterCase is one type of a case clause of the writer's type
// switches, as the source spells it and as a canonical type name that a
// dynamic type compares to exactly (a type switch on concrete types takes
// exactly the dynamic type).
type valueWriterCase struct {
	Func, Expr, Canon string
}

// readValueWriterCases parses the bridge's reply.go and returns the types
// of every case clause of the type switches in valueWriterFuncs. The list
// is read from the source, never transcribed, so a case added or removed
// there moves the measurement.
func readValueWriterCases(t *testing.T, path, pkgPath string) []valueWriterCase {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	imports := map[string]string{}
	for _, spec := range file.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = p
	}
	aliases := map[string]ast.Expr{}
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
			for _, sp := range g.Specs {
				if ts := sp.(*ast.TypeSpec); ts.Assign.IsValid() {
					aliases[ts.Name.Name] = ts.Type
				}
			}
		}
	}
	src := typeNames{imports: imports, aliases: aliases, pkgPath: pkgPath}
	var out []valueWriterCase
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !valueWriterFuncs[fn.Name.Name] || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSwitchStmt)
			if !ok {
				return true
			}
			for _, st := range ts.Body.List {
				for _, e := range st.(*ast.CaseClause).List {
					var spelled bytes.Buffer
					_ = writeExpr(&spelled, e)
					out = append(out, valueWriterCase{Func: fn.Name.Name, Expr: spelled.String(), Canon: src.canon(t, e)})
				}
			}
			return true
		})
	}
	if len(out) == 0 {
		t.Fatalf("%s: no type switch case found in %v", path, valueWriterFuncs)
	}
	return out
}

// writeExpr writes the source spelling of a case type.
func writeExpr(b *bytes.Buffer, e ast.Expr) error {
	switch x := e.(type) {
	case *ast.Ident:
		b.WriteString(x.Name)
	case *ast.SelectorExpr:
		_ = writeExpr(b, x.X)
		b.WriteString("." + x.Sel.Name)
	case *ast.ArrayType:
		b.WriteString("[]")
		return writeExpr(b, x.Elt)
	case *ast.InterfaceType:
		b.WriteString("any")
	case *ast.StarExpr:
		b.WriteString("*")
		return writeExpr(b, x.X)
	default:
		return fmt.Errorf("unexpected %T", e)
	}
	return nil
}

var predeclared = map[string]string{
	"bool": "bool", "string": "string", "byte": "uint8", "rune": "int32", "any": "any",
	"uint8": "uint8", "uint16": "uint16", "uint32": "uint32", "uint64": "uint64", "uint": "uint",
	"int8": "int8", "int16": "int16", "int32": "int32", "int64": "int64", "int": "int",
	"float32": "float32", "float64": "float64",
}

// typeNames resolves the type names of one source file.
type typeNames struct {
	imports map[string]string   // package name → import path
	aliases map[string]ast.Expr // the file's type aliases
	pkgPath string
}

// canon is the canonical name of a case type: "[]" per slice level, then
// the import path and name of a defined type, or a predeclared name; a
// type alias of the file resolves to the type it names.
func (n typeNames) canon(t *testing.T, e ast.Expr) string {
	t.Helper()
	switch x := e.(type) {
	case *ast.Ident:
		if p, ok := predeclared[x.Name]; ok {
			return p
		}
		if a, ok := n.aliases[x.Name]; ok {
			return n.canon(t, a)
		}
		return n.pkgPath + "." + x.Name
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		if !ok || n.imports[pkg.Name] == "" {
			t.Fatalf("case type %v: unknown package", x)
		}
		return n.imports[pkg.Name] + "." + x.Sel.Name
	case *ast.ArrayType:
		if x.Len != nil {
			t.Fatalf("case type: an array type")
		}
		return "[]" + n.canon(t, x.Elt)
	case *ast.InterfaceType:
		if len(x.Methods.List) != 0 {
			t.Fatalf("case type: a non-empty interface")
		}
		return "any"
	case *ast.StarExpr:
		return "*" + n.canon(t, x.X)
	}
	t.Fatalf("case type %T: not handled", e)
	return ""
}

// canonType is the canonical name of a dynamic type, in typeNames.canon's form.
func canonType(rt reflect.Type) string {
	switch {
	case rt.Kind() == reflect.Slice && rt.Name() == "":
		return "[]" + canonType(rt.Elem())
	case rt.Kind() == reflect.Pointer:
		return "*" + canonType(rt.Elem())
	case rt.Kind() == reflect.Interface && rt.Name() == "" && rt.NumMethod() == 0:
		return "any"
	case rt.PkgPath() != "":
		return rt.PkgPath() + "." + rt.Name()
	}
	return rt.Name()
}

// valueWriterCaseRow is one row of the golden file: one case of the
// writer (or "default", the fall-through) and one dynamic type it took;
// how many attributes took it, on any endpoint and in either read; how
// many of those cluster/wire's AttributeValueWriter wrote with the same
// bytes for every value read ("equal"), with other bytes ("differs") or
// refused ("unencodable"); and, for a type that is not a predeclared
// scalar, the attributes as cluster/attribute, a global attribute
// (0xFFF8 and up) of every cluster folded into "*/attribute".
type valueWriterCaseRow struct {
	Case       string         `json:"case"`
	Type       string         `json:"type"`
	Attributes int            `json:"attributes"`
	Wire       map[string]int `json:"wire"`
	Paths      []string       `json:"paths,omitempty"`
}

// TestValueWriterCasesOfTheFleet is review finding #26's measurement M1:
// it reads every attribute of the reference daemon, before and after the
// test event triggers, through the bridge's dispatcher, and records for
// each the case of the bridge's attribute value writer the value takes —
// the case list parsed from bridge/reply.go — and whether
// cluster/wire.AttributeValueWriter writes the same bytes. The result is
// the golden file; a case no attribute reaches is listed under
// "unreached". The measurement sees only the values the daemon serves: an
// empty list takes its case but shows no byte difference, which the
// bridge's in-package TestValueWriterCaseSamples covers with filled values.
func TestValueWriterCasesOfTheFleet(t *testing.T) {
	cases := readValueWriterCases(t, filepath.Join("..", "..", "bridge", "reply.go"), "thingfabric.dev/go-fabric/bridge")
	byCanon := map[string]valueWriterCase{}
	for _, c := range cases {
		byCanon[c.Canon] = c
	}
	f, br := startFleetBridge(t)
	type key struct{ cluster, attribute, typ, cas string }
	rows := map[key]string{} // the attribute's wire verdict, the worst over its values
	reached := map[string]bool{}
	read := func() {
		for _, r := range br.Dispatcher().Read(context.Background(), contract.InternalSubject(), im.ConcreteAttributePath{}) {
			v := r.Value
			if r.Status != contract.StatusSuccess || v.IsNull || v.Value == nil || valueenc.IsNilPointer(v.Value) {
				continue
			}
			typ := canonType(reflect.TypeOf(idvalue.Plain(v.Value)))
			cas := "default"
			if c, ok := byCanon[typ]; ok {
				cas = c.Func + ": " + c.Expr
				reached[typ] = true
			}
			got, err := matterbridge.AttributeValueTLV(v.Value)
			if err != nil {
				t.Errorf("endpoint %d cluster 0x%04X attribute 0x%04X: %v", r.Path.Endpoint, r.Path.Cluster, r.Path.Attribute, err)
				continue
			}
			wireOut, werr := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error {
				return wire.AttributeValueWriter(enc, tag, v)
			})
			verdict := "equal"
			switch {
			case werr != nil:
				verdict = "unencodable"
			case !bytes.Equal(got, wireOut):
				verdict = "differs"
			}
			k := key{fmt.Sprintf("0x%04X", uint32(r.Path.Cluster)), fmt.Sprintf("0x%04X", uint32(r.Path.Attribute)), typ, cas}
			if prev, seen := rows[k]; !seen || prev == "equal" {
				rows[k] = verdict
			}
		}
	}
	read()
	fireFleetTriggers(t, f, br)
	read()

	var out struct {
		Cases     []*valueWriterCaseRow `json:"cases"`
		Unreached []string              `json:"unreached"`
	}
	byCase := map[[2]string]*valueWriterCaseRow{}
	paths := map[[2]string]map[string]bool{}
	for k, verdict := range rows {
		ck := [2]string{k.cas, k.typ}
		row := byCase[ck]
		if row == nil {
			row = &valueWriterCaseRow{Case: k.cas, Type: k.typ, Wire: map[string]int{}}
			byCase[ck] = row
			paths[ck] = map[string]bool{}
			out.Cases = append(out.Cases, row)
		}
		row.Attributes++
		row.Wire[verdict]++
		if _, scalar := predeclared[k.typ]; !scalar {
			cluster := k.cluster
			if attr, _ := strconv.ParseUint(k.attribute, 0, 32); attr >= 0xFFF8 {
				cluster = "*"
			}
			paths[ck][cluster+"/"+k.attribute] = true
		}
	}
	for ck, row := range byCase {
		for p := range paths[ck] {
			row.Paths = append(row.Paths, p)
		}
		sort.Strings(row.Paths)
	}
	sort.Slice(out.Cases, func(i, j int) bool {
		if out.Cases[i].Case != out.Cases[j].Case {
			return out.Cases[i].Case < out.Cases[j].Case
		}
		return out.Cases[i].Type < out.Cases[j].Type
	})
	for _, c := range cases {
		if !reached[c.Canon] {
			out.Unreached = append(out.Unreached, c.Func+": "+c.Expr)
		}
	}
	got, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateValueWriterCases {
		if err := os.MkdirAll(filepath.Dir(valueWriterCasesGolden), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(valueWriterCasesGolden, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(valueWriterCasesGolden)
	if err != nil {
		t.Fatalf("%v (go test ./examples/reference-bridge -run TestValueWriterCasesOfTheFleet -update-value-writer-cases)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is stale: the writer's cases or the fleet's values moved; regenerate with -update-value-writer-cases and read the diff", valueWriterCasesGolden)
	}
}
