// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package archcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// vendorRule is ADR 0026 principle 13: outside the tests no package states a
// cluster, attribute, command or event id under a vendor's prefix, and only
// the packages Except lists state a vendor's id. The vendor ids for tests,
// 0xFFF1 to 0xFFF4, name no vendor.
type vendorRule struct {
	Except []vendorExcept `json:"except"`
	Reason string         `json:"reason"`
}

// vendorExcept is a package, exact, whose vendor ids are no knowledge about a
// vendor's products.
type vendorExcept struct {
	Package string `json:"package"`
	Reason  string `json:"reason"`
}

func (r vendorRule) validate() error {
	if strings.TrimSpace(r.Reason) == "" {
		return errors.New("needs a reason")
	}
	for _, e := range r.Except {
		if e.Package == "" || strings.HasSuffix(e.Package, "/...") || strings.TrimSpace(e.Reason) == "" {
			return fmt.Errorf("exception %+v needs an exact package and a reason", e)
		}
	}
	return nil
}

// vendorUse is a constant that names a vendor: What is the type of the id it
// stands for, Value the constant, at Pos in Package.
type vendorUse struct {
	Package, What, Pos string
	Value              uint64
}

// elementIDs are the identifier types whose upper 16 bits are a vendor's id in
// the manufacturer-specific range.
var elementIDs = []string{"ClusterID", "AttributeID", "CommandID", "EventID"}

// namesVendor reports whether id is a vendor's: neither the standard's 0 nor
// one for tests nor one above them, which nobody has.
func namesVendor(id uint64) bool { return id > 0 && id < 0xFFF1 }

// identifier is the name of the datatype identifier type t is, "" for another
// type.
func identifier(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != modulePath+"/datatype" {
		return ""
	}
	return named.Obj().Name()
}

// callee is the function e calls, nil when it is none that has a name.
func callee(info *types.Info, e *ast.CallExpr) *types.Func {
	var name *ast.Ident
	switch f := ast.Unparen(e.Fun).(type) {
	case *ast.Ident:
		name = f
	case *ast.SelectorExpr:
		name = f.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[name].(*types.Func)
	return fn
}

// isVendorPrefix reports whether fn is cluster/spec's VendorPrefix.
func isVendorPrefix(fn *types.Func) bool {
	return fn != nil && fn.Name() == "VendorPrefix" && fn.Pkg() != nil && fn.Pkg().Path() == modulePath+"/cluster/spec"
}

// vendorUses returns the constants of files that name a vendor, each position
// once. It reads the types: a constant of an identifier type is found however
// it is spelled, declared, listed or compared, an untyped one through the type
// it takes. An id compared after a conversion (uint16(id) == 0x1234), and the
// prefix of an element's id however it is taken (a shift by 16, a mask,
// spec.VendorPrefix), is found through the operand; one that no longer has to
// do with an identifier type in the comparison, such as the key of a map of
// numbers or a variable of a plain type, is not.
func vendorUses(rel string, fset *token.FileSet, files []*ast.File, info *types.Info) []vendorUse {
	var out []vendorUse
	add := func(e ast.Expr, what string, value uint64) {
		p := fset.Position(e.Pos())
		u := vendorUse{Package: rel, What: what, Value: value, Pos: fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)}
		if !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	number := func(e ast.Expr) (uint64, bool) {
		if v := info.Types[e].Value; v != nil && v.Kind() == constant.Int {
			return constant.Uint64Val(v)
		}
		return 0, false
	}
	// origin is what the number e is made of: an identifier type's name, with
	// "VendorID" for the prefix of an element's id too, or "".
	var origin func(ast.Expr) string
	origin = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.ParenExpr:
			return origin(e.X)
		case *ast.CallExpr:
			if len(e.Args) == 1 && info.Types[e.Fun].IsType() {
				return origin(e.Args[0])
			}
			if isVendorPrefix(callee(info, e)) {
				return "VendorID"
			}
		case *ast.BinaryExpr:
			by, _ := number(e.Y)
			switch what := origin(e.X); {
			case e.Op == token.AND && what == "":
				return origin(e.Y)
			case e.Op == token.SHR && by == 16 && slices.Contains(elementIDs, what):
				return "VendorID"
			case e.Op == token.AND, e.Op == token.AND_NOT:
				return what
			}
			return ""
		}
		return identifier(info.TypeOf(e))
	}
	compared := func(with ast.Expr, consts ...ast.Expr) {
		what := origin(with)
		for _, c := range consts {
			v, ok := number(c)
			if ok && (what == "VendorID" && namesVendor(v) || slices.Contains(elementIDs, what) && namesVendor(v>>16)) {
				add(c, what, v)
			}
		}
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BinaryExpr:
				if n.Op == token.EQL || n.Op == token.NEQ {
					compared(n.X, n.Y)
					compared(n.Y, n.X)
				}
			case *ast.SwitchStmt:
				for _, c := range n.Body.List {
					if n.Tag != nil {
						compared(n.Tag, c.(*ast.CaseClause).List...)
					}
				}
			}
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			v, ok := number(e)
			if !ok {
				return true
			}
			switch what := identifier(info.TypeOf(e)); {
			case what == "VendorID" && namesVendor(v), slices.Contains(elementIDs, what) && namesVendor(v>>16):
				add(e, what, v)
			}
			return true
		})
	}
	return out
}

// checkVendors returns the violation lines of found: an element id under a
// vendor's prefix, a vendor id in a package that is not listed, and a listed
// package that states none any more.
func checkVendors(r vendorRule, found []vendorUse) []string {
	var out []string
	stated := map[string]bool{}
	for _, u := range found {
		listed := slices.ContainsFunc(r.Except, func(e vendorExcept) bool { return e.Package == u.Package })
		switch {
		case u.What != "VendorID":
			out = append(out, fmt.Sprintf("a vendor's element: %s states %s 0x%08X (%s); a host brings it (docs/reference/custom-clusters.md)", u.Package, u.What, u.Value, u.Pos))
		case listed:
			stated[u.Package] = true
		default:
			out = append(out, fmt.Sprintf("a vendor's id: %s states 0x%04X (%s); knowledge about a vendor's products is the host's", u.Package, u.Value, u.Pos))
		}
	}
	for _, e := range r.Except {
		if !stated[e.Package] {
			out = append(out, fmt.Sprintf("stale vendor exception: %s states no vendor's id any more", e.Package))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestNoVendorsProducts holds ADR 0026 principle 13 over every package of the
// repository, the nested modules included, under every load configuration.
func TestNoVendorsProducts(t *testing.T) {
	skipTypeCheckUnderRace(t)
	r := loadRules(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := moduleDirs(root)
	if err != nil {
		t.Fatal(err)
	}
	var found []vendorUse
	for _, dir := range dirs {
		for _, lc := range loadConfigs {
			fset := token.NewFileSet()
			pkgs, err := loadPackages(fset, dir, lc.goos, lc.tags, packages.NeedName|packages.NeedTypes|packages.NeedSyntax|packages.NeedTypesInfo, "./...")
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range pkgs {
				if rel, ok := relPath(p.PkgPath); ok {
					found = append(found, vendorUses(rel, fset, p.Syntax, p.TypesInfo)...)
				}
			}
		}
	}
	if v := checkVendors(r.Vendors, found); len(v) > 0 {
		t.Errorf("%d violation(s) of ADR 0026 principle 13:\n%s", len(v), strings.Join(v, "\n"))
	}
}

// TestVendorUses is the negative control: every form in which a package could
// state a vendor's element or compare with its id is found, and the test
// vendors, the standard ids and a plain number are not.
func TestVendorUses(t *testing.T) {
	const ids = `package datatype
type (
	ClusterID uint32
	AttributeID uint32
	CommandID uint32
	EventID uint32
	VendorID uint16
)
`
	const prefix = `package spec
func VendorPrefix(mei uint32) uint16 { return uint16(mei >> 16) }
`
	const src = `package plug
import "` + modulePath + `/datatype"
import "` + modulePath + `/cluster/spec"
const Cluster datatype.ClusterID = 0x1234_FC01
type attribute struct{ ID datatype.AttributeID }
var list = []attribute{{ID: 0x1234_0002}, {ID: 0xFFF1_0002}, {ID: 5}, {ID: 0xFFFD}}
var events = map[datatype.EventID]bool{0x1234 << 16: true}
func command(id datatype.CommandID) bool { return id == 0x1234_0003 }
func vendor(id datatype.VendorID) bool {
	switch id {
	case 0x1234, 0xFFF1, 0:
		return true
	}
	return uint16(id) == 0x1235 || 0x1236 != (int(id)) || id == 0xFFF4 || id > 0xFFF4
}
func converted(id datatype.VendorID) bool {
	switch uint32(id) {
	case 0x1237:
		return true
	}
	return false
}
var numbers = map[uint16]string{0x1234: "x"}
func shifted(id datatype.ClusterID) bool { return uint32(id)>>16 == 0x1234 }
func whole(id datatype.ClusterID) bool { return uint32(id) == 0x1234_FC09 }
func typed(id datatype.AttributeID) bool { return (id>>16) == 0x1235 }
func narrowed(id datatype.EventID) bool { return 0x1236 != uint16(uint32(id)>>16) }
func masked(id datatype.CommandID) bool { return uint32(id)&0xFFFF_0000 == 0x1234_0000 }
func called(id datatype.ClusterID) bool { return spec.VendorPrefix(uint32(id)) == 0x130A }
func calledOfANumber(id uint32) bool {
	switch spec.VendorPrefix(id) {
	case 0x130B, 0, 0xFFF1:
		return true
	}
	return false
}
func standard(id datatype.ClusterID) bool {
	return uint32(id)>>16 == 0 || uint32(id) == 0x001D || uint32(id) == 0xFFF1_FC01 || id>>16 == 0xFFF4 || uint32(id)&0xFFFF == 0xFC01 || id>>8 == 0x1234
}
func other(n uint32) bool { return n>>16 == 0x1234 }
`
	fset := token.NewFileSet()
	check := func(path, text string, imp types.Importer) (*types.Package, []*ast.File, *types.Info) {
		t.Helper()
		f, err := parser.ParseFile(fset, filepath.Base(path)+".go", text, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		p, err := (&types.Config{Importer: imp}).Check(path, fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatal(err)
		}
		return p, []*ast.File{f}, info
	}
	dt, _, _ := check(modulePath+"/datatype", ids, importer.Default())
	sp, _, _ := check(modulePath+"/cluster/spec", prefix, importer.Default())
	_, files, info := check(modulePath+"/plug", src, importerOf{dt, sp})
	uses := vendorUses("plug", fset, files, info)
	got := make([]string, 0, len(uses))
	for _, u := range uses {
		got = append(got, fmt.Sprintf("%s %s 0x%X", u.Pos, u.What, u.Value))
	}
	want := []string{
		"plug.go:4 ClusterID 0x1234FC01", "plug.go:6 AttributeID 0x12340002", "plug.go:7 EventID 0x12340000",
		"plug.go:8 CommandID 0x12340003", "plug.go:11 VendorID 0x1234", "plug.go:14 VendorID 0x1235",
		"plug.go:14 VendorID 0x1236", "plug.go:18 VendorID 0x1237",
		"plug.go:24 VendorID 0x1234", "plug.go:25 ClusterID 0x1234FC09", "plug.go:26 VendorID 0x1235", "plug.go:27 VendorID 0x1236",
		"plug.go:28 CommandID 0x12340000", "plug.go:29 VendorID 0x130A", "plug.go:32 VendorID 0x130B",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("found\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// importerOf imports the packages it is.
type importerOf []*types.Package

func (i importerOf) Import(path string) (*types.Package, error) {
	for _, p := range i {
		if p.Path() == path {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no package %s", path)
}

// TestCheckVendorsReports: an element is reported in a listed package too, a
// vendor id only outside one, and a package that states none is stale.
func TestCheckVendorsReports(t *testing.T) {
	r := vendorRule{Except: []vendorExcept{{Package: "names", Reason: "r"}, {Package: "gone", Reason: "r"}}}
	got := checkVendors(r, []vendorUse{
		{Package: "names", What: "VendorID", Value: 0x1234, Pos: "a.go:1"},
		{Package: "names", What: "ClusterID", Value: 0x1234FC01, Pos: "a.go:2"},
		{Package: "plug", What: "VendorID", Value: 0x1234, Pos: "b.go:1"},
	})
	want := []string{"a vendor's element: names states ClusterID 0x1234FC01 (a.go:2)", "a vendor's id: plug states 0x1234 (b.go:1)", "stale vendor exception: gone"}
	if len(got) != len(want) {
		t.Fatalf("%d lines, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			t.Errorf("line %d is %q, want %q", i, got[i], want[i])
		}
	}
	for name, bad := range map[string]vendorRule{
		"no reason":         {},
		"a pattern":         {Reason: "r", Except: []vendorExcept{{Package: "x/...", Reason: "r"}}},
		"no reason of one":  {Reason: "r", Except: []vendorExcept{{Package: "x"}}},
		"no package of one": {Reason: "r", Except: []vendorExcept{{Reason: "r"}}},
	} {
		if bad.validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
