// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// bridgeComponentFiles names, for every state component of the Bridge
// (ADR 0005, amendment of 2026-12-11), the files that may touch the
// component's fields. A component is an unexported type of this package
// held as one named field of the Bridge, with its own lock and a method
// set; its fields are reached only through those methods outside the
// files listed here. Tests reach a component's state through unexported
// methods in a listed _test.go file, never by a field access.
var bridgeComponentFiles = map[string][]string{
	"commissioningGate": {"commissioning_gate.go", "commissioning_gate_access_test.go"},
	"paseCloses":        {"pase_closes.go", "commissioning_gate_access_test.go"},
	"changeWiring":      {"change_wiring.go", "change_wiring_access_test.go", "subscribe_wiring.go"},
	"groupMembership":   {"group_membership.go", "group_membership_access_test.go"},
	"reporter":          {"reporter.go", "reporter_access_test.go", "report_state.go", "subscribe_report.go"},
	"scRouter":          {"sc_router.go", "sc_router_access_test.go"},
	"udpServing":        {"udp_serve.go"},
	"servedDevices":     {"served_devices.go"},
	"sessionRoutes":     {"session_routes.go", "session_routes_access_test.go"},
}

// bridgeFieldCountRatchet is the number of fields of the Bridge struct,
// measured. The decomposition moves fields into components; a change that
// lowers the count lowers the ratchet in the same commit, and no change
// raises it without a decision recorded in ADR 0005.
const bridgeFieldCountRatchet = 74

// bridgeFileLinesRatchet is the line count of the largest non-test file
// of this package, measured; held as bridgeFieldCountRatchet is.
const bridgeFileLinesRatchet = 1438

// TestBridgeComponentStateIsPrivate is the standing guard of ADR 0005's
// ownership rule: the fields of a component type are touched only in the
// files bridgeComponentFiles lists for it. Go has no privacy inside a
// package; this check stands in for it. It reads the package's source,
// tests included, syntactically: an access counts when a component field
// is selected through a Bridge field holding the component, through an
// identifier declared with the component's type, or in a composite literal
// of that type; a method on the component outside its files counts too.
func TestBridgeComponentStateIsPrivate(t *testing.T) {
	t.Parallel()
	fset, files := parseBridgePackage(t)
	for _, v := range checkComponentState(fset, files, bridgeComponentFiles) {
		t.Error(v)
	}
}

// TestBridgeComponentStateGuardReportsForeignAccess is the guard's
// negative case: a field access from outside a component's files, in each
// of the forms the guard recognises, is reported. The local, the parameter
// and the receiver carry distinct names because the guard's typed set is
// file-wide: a shared name would let one recognition cover for another.
func TestBridgeComponentStateGuardReportsForeignAccess(t *testing.T) {
	t.Parallel()
	const owner = `package bridge
type Bridge struct{ comp *demoComp }
type demoComp struct{ secret int }
func (c *demoComp) get() int { return c.secret }
`
	const foreign = `package bridge
func (b *Bridge) viaField() int { return b.comp.secret }
func (b *Bridge) viaLocal() int { cl := b.comp; return cl.secret }
func viaParam(cp *demoComp) int { return cp.secret }
func viaLiteral() *demoComp { return &demoComp{secret: 1} }
func (cr *demoComp) foreignMethod() {}
func (b *Bridge) allowed() int { return b.comp.get() }
`
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for name, src := range map[string]string{"owner.go": owner, "foreign.go": foreign} {
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	got := checkComponentState(fset, files, map[string][]string{"demoComp": {"owner.go"}})
	if len(got) != 5 {
		t.Fatalf("guard reported %d violations, want 5 (field, local, parameter, literal, method):\n%s", len(got), strings.Join(got, "\n"))
	}
	for _, v := range got {
		if !strings.HasPrefix(v, "foreign.go:") {
			t.Errorf("violation outside the foreign file: %s", v)
		}
	}
	if got := checkComponentState(fset, files, map[string][]string{"demoComp": {"owner.go", "foreign.go"}}); len(got) != 0 {
		t.Errorf("guard reported listed files:\n%s", strings.Join(got, "\n"))
	}
	if got := checkComponentState(fset, files, map[string][]string{"missingComp": {"owner.go"}}); len(got) != 1 {
		t.Errorf("guard did not report a listed component without a type: %v", got)
	}
}

// TestBridgeFieldCount holds the Bridge struct's field count to its
// ratchet: above it fails, and below it fails until the ratchet is
// lowered in the same commit.
func TestBridgeFieldCount(t *testing.T) {
	t.Parallel()
	_, files := parseBridgePackage(t)
	st := findStruct(files, "Bridge")
	if st == nil {
		t.Fatal("type Bridge struct not found")
	}
	n := 0
	for _, f := range st.Fields.List {
		n += max(len(f.Names), 1)
	}
	switch {
	case n > bridgeFieldCountRatchet:
		t.Errorf("Bridge has %d fields, ratchet %d: move the state into a component (ADR 0005) instead", n, bridgeFieldCountRatchet)
	case n < bridgeFieldCountRatchet:
		t.Errorf("Bridge has %d fields, ratchet %d: lower bridgeFieldCountRatchet to %d", n, bridgeFieldCountRatchet, n)
	}
}

// TestBridgeFileLines holds the largest non-test file of the package to
// its ratchet, as TestBridgeFieldCount holds the field count.
func TestBridgeFileLines(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	largest, at := 0, ""
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(b), "\n"); n > largest {
			largest, at = n, name
		}
	}
	switch {
	case largest > bridgeFileLinesRatchet:
		t.Errorf("%s has %d lines, ratchet %d: split it along its components (ADR 0005)", at, largest, bridgeFileLinesRatchet)
	case largest < bridgeFileLinesRatchet:
		t.Errorf("largest file %s has %d lines, ratchet %d: lower bridgeFileLinesRatchet to %d", at, largest, bridgeFileLinesRatchet, largest)
	}
}

func parseBridgePackage(t *testing.T) (fset *token.FileSet, files map[string]*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) < 100 {
		t.Fatalf("read %d files, expected the package's", len(names))
	}
	fset = token.NewFileSet()
	files = make(map[string]*ast.File, len(names))
	for _, name := range names {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	return fset, files
}

func findStruct(files map[string]*ast.File, name string) *ast.StructType {
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, s := range gd.Specs {
				ts := s.(*ast.TypeSpec)
				if ts.Name.Name != name {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok {
					return st
				}
			}
		}
	}
	return nil
}

// componentTypeName returns the name T of a type expression T or *T.
func componentTypeName(e ast.Expr) string {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// checkComponentState returns one line per access to a component's
// fields outside the component's files.
func checkComponentState(fset *token.FileSet, files map[string]*ast.File, owners map[string][]string) []string {
	var out []string
	bridge := findStruct(files, "Bridge")
	comps := make([]string, 0, len(owners))
	for c := range owners {
		comps = append(comps, c)
	}
	sort.Strings(comps)
	for _, comp := range comps {
		st := findStruct(files, comp)
		if st == nil {
			out = append(out, fmt.Sprintf("component %s: no struct type of that name", comp))
			continue
		}
		fields := map[string]bool{}
		for _, f := range st.Fields.List {
			for _, n := range f.Names {
				fields[n.Name] = true
			}
		}
		// The Bridge fields that hold the component.
		holders := map[string]bool{}
		if bridge != nil {
			for _, f := range bridge.Fields.List {
				if componentTypeName(f.Type) == comp {
					for _, n := range f.Names {
						holders[n.Name] = true
					}
				}
			}
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if slices.Contains(owners[comp], name) {
				continue
			}
			out = append(out, foreignAccesses(fset, files[name], comp, fields, holders)...)
		}
	}
	return out
}

// foreignAccesses inspects one file outside comp's list.
func foreignAccesses(fset *token.FileSet, f *ast.File, comp string, fields, holders map[string]bool) []string {
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, fmt.Sprintf("%s: %s of component %s outside its files", fset.Position(n.Pos()), what, comp))
	}
	// Identifiers declared with the component's type, file-wide
	// (shadowing is ignored: the check may over-report, never under).
	typed := map[string]bool{}
	holdsComp := func(e ast.Expr) bool {
		if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
			e = u.X
		}
		switch x := e.(type) {
		case *ast.SelectorExpr:
			return holders[x.Sel.Name]
		case *ast.CompositeLit:
			return componentTypeName(x.Type) == comp
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "new" && len(x.Args) == 1 {
				return componentTypeName(x.Args[0]) == comp
			}
		case *ast.Ident:
			return typed[x.Name]
		}
		return false
	}
	addFields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, p := range fl.List {
			if componentTypeName(p.Type) == comp {
				for _, n := range p.Names {
					typed[n.Name] = true
				}
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Recv != nil && len(x.Recv.List) == 1 && componentTypeName(x.Recv.List[0].Type) == comp {
				report(x, "method "+x.Name.Name)
			}
			addFields(x.Recv)
			addFields(x.Type.Params)
		case *ast.FuncLit:
			addFields(x.Type.Params)
		case *ast.ValueSpec:
			if x.Type != nil && componentTypeName(x.Type) == comp {
				for _, id := range x.Names {
					typed[id.Name] = true
				}
			}
			for i, v := range x.Values {
				if i < len(x.Names) && holdsComp(v) {
					typed[x.Names[i].Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, r := range x.Rhs {
				if i < len(x.Lhs) && holdsComp(r) {
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						typed[id.Name] = true
					}
				}
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if !fields[x.Sel.Name] {
				return true
			}
			base := x.X
			if p, ok := base.(*ast.ParenExpr); ok {
				base = p.X
			}
			if s, ok := base.(*ast.StarExpr); ok {
				base = s.X
			}
			switch b := base.(type) {
			case *ast.SelectorExpr:
				if holders[b.Sel.Name] {
					report(x, "field "+x.Sel.Name)
				}
			case *ast.Ident:
				if typed[b.Name] {
					report(x, "field "+x.Sel.Name)
				}
			}
		case *ast.CompositeLit:
			if componentTypeName(x.Type) == comp && len(x.Elts) > 0 {
				report(x, "composite literal")
			}
		}
		return true
	})
	return out
}
