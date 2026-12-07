// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package archcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// aliasRule is ADR 0025 principle 3 for aliases (wave v0.36.0, C7, owner
// decision C-O3): an exported type alias whose right-hand side names a type
// of another package — a forwarding name — is declared only in the packages
// Allowed lists, the facade packages of a role. Except names the aliases
// outside them that stay, each exact ("pkg.Name") and with its reason.
type aliasRule struct {
	Allowed []string      `json:"allowed"`
	Except  []aliasExcept `json:"except"`
	Reason  string        `json:"reason"`
}

type aliasExcept struct {
	Alias  string `json:"alias"`
	Reason string `json:"reason"`
}

// facadeRule is the other half of principle 3: every exported signature of
// a package in Packages — a function's parameters and results, an exported
// field, an exported method, a variable's or a constant's type — names only
// the package's own types (its aliases among them), types of the packages
// Vocabulary matches, and the standard library's. Except names the foreign
// types that may still appear, each exact ("pkg.Type", module-relative) and
// with its reason.
type facadeRule struct {
	Packages   []string       `json:"packages"`
	Vocabulary []string       `json:"vocabulary"`
	Except     []facadeExcept `json:"except"`
	Reason     string         `json:"reason"`
}

type facadeExcept struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

func (r aliasRule) validate() error {
	if len(r.Allowed) == 0 || strings.TrimSpace(r.Reason) == "" {
		return errors.New("needs allowed packages and a reason")
	}
	for _, e := range r.Except {
		if !strings.Contains(e.Alias, ".") || strings.TrimSpace(e.Reason) == "" {
			return fmt.Errorf("exception %+v needs pkg.Name and a reason", e)
		}
	}
	return nil
}

func (r facadeRule) validate() error {
	if len(r.Packages) == 0 || len(r.Vocabulary) == 0 || strings.TrimSpace(r.Reason) == "" {
		return errors.New("needs packages, a vocabulary and a reason")
	}
	for _, p := range r.Packages {
		if strings.HasSuffix(p, "/...") {
			return fmt.Errorf("package %q must be exact", p)
		}
	}
	for _, e := range r.Except {
		if !strings.Contains(e.Type, ".") || strings.TrimSpace(e.Reason) == "" {
			return fmt.Errorf("exception %+v needs pkg.Type and a reason", e)
		}
	}
	return nil
}

// aliasDecl is one exported type alias whose right-hand side names a type of
// another package: Package declares Name = Target (an import path and a
// name), at Pos.
type aliasDecl struct {
	Package, Name, Target, Pos string
}

// checkAliases returns the sorted violation lines: an alias outside the
// allowed packages that no exception names, and an exception that names no
// alias any more (stale).
func checkAliases(r aliasRule, found []aliasDecl) []string {
	var out []string
	used := map[string]bool{}
	for _, a := range found {
		if matchesAny(r.Allowed, a.Package) {
			continue
		}
		key := a.Package + "." + a.Name
		if slices.ContainsFunc(r.Except, func(e aliasExcept) bool { return e.Alias == key }) {
			used[key] = true
			continue
		}
		out = append(out, fmt.Sprintf("alias outside the facade: %s = %s (%s); allowed only in %q", key, a.Target, a.Pos, r.Allowed))
	}
	for _, e := range r.Except {
		if !used[e.Alias] {
			out = append(out, "stale alias exception: "+e.Alias)
		}
	}
	sort.Strings(out)
	return out
}

// facadeRef is one foreign type a facade signature names: Package's exported
// Where (an identifier, a field or method path) names Type, a module-relative
// "pkg.Type".
type facadeRef struct {
	Package, Where, Type string
}

// checkFacade returns the sorted violation lines: a facade signature naming a
// foreign type no exception names, and a stale exception.
func checkFacade(r facadeRule, refs []facadeRef) []string {
	var out []string
	used := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range refs {
		if slices.ContainsFunc(r.Except, func(e facadeExcept) bool { return e.Type == f.Type }) {
			used[f.Type] = true
			continue
		}
		line := fmt.Sprintf("facade signature names a lower type: %s.%s names %s; give it an alias in %s", f.Package, f.Where, f.Type, f.Package)
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	for _, e := range r.Except {
		if !used[e.Type] {
			out = append(out, "stale facade exception: "+e.Type)
		}
	}
	sort.Strings(out)
	return out
}

// collectAliases walks every non-test .go file of the repository (the nested
// modules included, testdata and dot-directories excluded, every build tag:
// the parser does not read constraints) and returns the exported type
// aliases whose right-hand side names an imported package's type.
func collectAliases(root string) ([]aliasDecl, error) {
	var out []aliasDecl
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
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
		imports := map[string]string{}
		for _, im := range f.Imports {
			ip, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				return err
			}
			name := ip[strings.LastIndex(ip, "/")+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			imports[name] = ip
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, spec := range g.Specs {
				ts := spec.(*ast.TypeSpec)
				if !ts.Assign.IsValid() || !ts.Name.IsExported() {
					continue
				}
				var targets []string
				ast.Inspect(ts.Type, func(n ast.Node) bool {
					se, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if id, ok := se.X.(*ast.Ident); ok {
						if ip, ok := imports[id.Name]; ok {
							targets = append(targets, ip+"."+se.Sel.Name)
						}
					}
					return true
				})
				if len(targets) == 0 {
					continue
				}
				pos := fset.Position(ts.Pos())
				relFile, _ := filepath.Rel(root, pos.Filename)
				out = append(out, aliasDecl{
					Package: pkg,
					Name:    ts.Name.Name,
					Target:  strings.Join(targets, ", "),
					Pos:     fmt.Sprintf("%s:%d", filepath.ToSlash(relFile), pos.Line),
				})
			}
		}
		return nil
	})
	return out, err
}

// facadeRefs type-checks the packages of r and returns every foreign type
// their exported signatures name. A type is foreign unless it is the
// package's own, the standard library's, or a package r.Vocabulary matches.
// An alias counts as its declaring package's: the facade's own alias of a
// lower type is how the facade owns it. Fields and methods another package
// declares (an embedded interface's methods, the fields of a struct a
// defined type takes over) are that package's signatures and not judged
// here, as an alias's target is not.
func facadeRefs(r facadeRule, pkgs []*types.Package) []facadeRef {
	var out []facadeRef
	for _, p := range pkgs {
		self := p.Path()
		rel, _ := relPath(self)
		foreign := func(tp *types.Package) (string, bool) {
			if tp == nil || tp.Path() == self {
				return "", false
			}
			r2, ok := relPath(tp.Path())
			if !ok || matchesAny(r.Vocabulary, r2) {
				return "", false
			}
			return r2, true
		}
		var walk func(where string, t types.Type, seen map[types.Type]bool)
		named := func(where string, obj *types.TypeName, args *types.TypeList, seen map[types.Type]bool) {
			if fp, ok := foreign(obj.Pkg()); ok {
				out = append(out, facadeRef{Package: rel, Where: where, Type: fp + "." + obj.Name()})
			}
			for i := 0; args != nil && i < args.Len(); i++ {
				walk(where, args.At(i), seen)
			}
		}
		walk = func(where string, t types.Type, seen map[types.Type]bool) {
			if t == nil || seen[t] {
				return
			}
			seen[t] = true
			switch t := t.(type) {
			case *types.Alias:
				named(where, t.Obj(), t.TypeArgs(), seen)
			case *types.Named:
				named(where, t.Obj(), t.TypeArgs(), seen)
			case *types.Pointer:
				walk(where, t.Elem(), seen)
			case *types.Slice:
				walk(where, t.Elem(), seen)
			case *types.Array:
				walk(where, t.Elem(), seen)
			case *types.Map:
				walk(where, t.Key(), seen)
				walk(where, t.Elem(), seen)
			case *types.Chan:
				walk(where, t.Elem(), seen)
			case *types.Signature:
				for i := 0; i < t.Params().Len(); i++ {
					walk(where, t.Params().At(i).Type(), seen)
				}
				for i := 0; i < t.Results().Len(); i++ {
					walk(where, t.Results().At(i).Type(), seen)
				}
			case *types.Struct:
				for i := 0; i < t.NumFields(); i++ {
					f := t.Field(i)
					if f.Exported() && f.Pkg() != nil && f.Pkg().Path() == self {
						walk(where+"."+f.Name(), f.Type(), seen)
					}
				}
			case *types.Interface:
				for i := 0; i < t.NumExplicitMethods(); i++ {
					if m := t.ExplicitMethod(i); m.Exported() {
						walk(where+"."+m.Name(), m.Type(), seen)
					}
				}
				for i := 0; i < t.NumEmbeddeds(); i++ {
					walk(where, t.EmbeddedType(i), seen)
				}
			case *types.Union:
				for i := 0; i < t.Len(); i++ {
					walk(where, t.Term(i).Type(), seen)
				}
			case *types.TypeParam:
				walk(where, t.Constraint(), seen)
			}
		}
		scope := p.Scope()
		for _, name := range scope.Names() {
			obj := scope.Lookup(name)
			if !obj.Exported() {
				continue
			}
			tn, ok := obj.(*types.TypeName)
			if !ok {
				walk(name, obj.Type(), map[types.Type]bool{})
				continue
			}
			if tn.IsAlias() {
				continue // the facade's own name; its target is the seam's
			}
			nt, ok := tn.Type().(*types.Named)
			if !ok {
				continue
			}
			if tp := nt.TypeParams(); tp != nil {
				for i := 0; i < tp.Len(); i++ {
					walk(name, tp.At(i).Constraint(), map[types.Type]bool{})
				}
			}
			walk(name, nt.Underlying(), map[types.Type]bool{})
			for i := 0; i < nt.NumMethods(); i++ {
				if m := nt.Method(i); m.Exported() {
					walk(name+"."+m.Name(), m.Type(), map[types.Type]bool{})
				}
			}
		}
	}
	return out
}

// TestAliasesOnlyInFacadePackages holds the alias half of ADR 0025
// principle 3 (wave v0.36.0, C7): a forwarding alias — an exported type
// alias of another package's type — lives only in a role's facade package.
func TestAliasesOnlyInFacadePackages(t *testing.T) {
	r := loadRules(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, err := collectAliases(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(found, func(a aliasDecl) bool { return a.Package == "node" }) {
		t.Fatal("no alias found in node; the walk is broken")
	}
	if v := checkAliases(r.Aliases, found); len(v) > 0 {
		t.Errorf("%d alias violation(s):\n%s", len(v), strings.Join(v, "\n"))
	}
}

// TestFacadeSignaturesNameNoLowerType holds the signature half of principle
// 3: every exported signature of node and controller names the facade's
// own types, its aliases among them, or a facade package's.
func TestFacadeSignaturesNameNoLowerType(t *testing.T) {
	r := loadRules(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps,
		Dir:  root,
		Env:  append(os.Environ(), "GOOS=linux"),
	}
	patterns := make([]string, 0, len(r.Facade.Packages))
	for _, p := range r.Facade.Packages {
		patterns = append(patterns, "./"+p)
	}
	loaded, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatal(err)
	}
	var pkgs []*types.Package
	for _, p := range loaded {
		for _, e := range p.Errors {
			t.Errorf("load %s: %v", p.PkgPath, e)
		}
		pkgs = append(pkgs, p.Types)
	}
	if len(pkgs) != len(r.Facade.Packages) {
		t.Fatalf("loaded %d packages, want %d", len(pkgs), len(r.Facade.Packages))
	}
	if v := checkFacade(r.Facade, facadeRefs(r.Facade, pkgs)); len(v) > 0 {
		t.Errorf("%d facade signature violation(s):\n%s", len(v), strings.Join(v, "\n"))
	}
}

// TestCheckAliasesReports is the fixture of the alias rule: an alias outside
// the allowed packages is reported unless excepted, an alias inside them is
// not, and an exception without its alias is stale.
func TestCheckAliasesReports(t *testing.T) {
	r := aliasRule{
		Allowed: []string{"node", "device/..."},
		Except:  []aliasExcept{{Alias: "low.Kept", Reason: "r"}, {Alias: "low.Gone", Reason: "r"}},
		Reason:  "r",
	}
	got := checkAliases(r, []aliasDecl{
		{Package: "node", Name: "A", Target: "m/x.A", Pos: "node/a.go:1"},
		{Package: "device/sub", Name: "B", Target: "m/x.B", Pos: "device/sub/b.go:1"},
		{Package: "low", Name: "Kept", Target: "m/x.K", Pos: "low/k.go:1"},
		{Package: "low", Name: "Leak", Target: "m/x.L", Pos: "low/l.go:2"},
	})
	want := []string{
		`alias outside the facade: low.Leak = m/x.L (low/l.go:2); allowed only in ["node" "device/..."]`,
		"stale alias exception: low.Gone",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkAliases = %q, want %q", got, want)
	}
}

// TestFacadeRefsFindsLowerTypes is the fixture of the signature walk, on
// packages built in memory: a lower type in a parameter, a result, an
// exported field, a method and a constant is found; the facade's alias of
// it, a vocabulary package's type, the standard library's type, an
// unexported field and a field another package declared are not.
func TestFacadeRefsFindsLowerTypes(t *testing.T) {
	low := types.NewPackage(modulePath+"/low", "low")
	lowT := types.NewTypeName(token.NoPos, low, "T", nil)
	lowNamed := types.NewNamed(lowT, types.Typ[types.Int], nil)
	lowField := types.NewField(token.NoPos, low, "Inner", lowNamed, false)
	lowStruct := types.NewNamed(types.NewTypeName(token.NoPos, low, "S", nil), types.NewStruct([]*types.Var{lowField}, nil), nil)

	voc := types.NewPackage(modulePath+"/contract", "contract")
	vocNamed := types.NewNamed(types.NewTypeName(token.NoPos, voc, "V", nil), types.Typ[types.Int], nil)

	std := types.NewPackage("time", "time")
	stdNamed := types.NewNamed(types.NewTypeName(token.NoPos, std, "Duration", nil), types.Typ[types.Int64], nil)

	face := types.NewPackage(modulePath+"/face", "face")
	scope := face.Scope()
	param := func(typ types.Type) *types.Tuple { return types.NewTuple(types.NewVar(token.NoPos, face, "x", typ)) }
	// An alias the facade owns: its uses are the facade's.
	aliasObj := types.NewTypeName(token.NoPos, face, "Owned", nil)
	alias := types.NewAlias(aliasObj, lowNamed)
	scope.Insert(aliasObj)
	scope.Insert(types.NewFunc(token.NoPos, face, "In", types.NewSignatureType(nil, nil, nil, param(lowNamed), nil, false)))
	scope.Insert(types.NewFunc(token.NoPos, face, "Out", types.NewSignatureType(nil, nil, nil, nil, param(types.NewPointer(lowNamed)), false)))
	scope.Insert(types.NewFunc(token.NoPos, face, "Fine", types.NewSignatureType(nil, nil, nil, param(alias), types.NewTuple(types.NewVar(token.NoPos, face, "", vocNamed), types.NewVar(token.NoPos, face, "", stdNamed)), false)))
	scope.Insert(types.NewConst(token.NoPos, face, "C", lowNamed, nil))
	cfgObj := types.NewTypeName(token.NoPos, face, "Config", nil)
	cfg := types.NewNamed(cfgObj, types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, face, "Leak", types.NewSlice(lowNamed), false),
		types.NewField(token.NoPos, face, "hidden", lowNamed, false),
		types.NewField(token.NoPos, face, "Kept", alias, false),
	}, nil), nil)
	cfg.AddMethod(types.NewFunc(token.NoPos, face, "M", types.NewSignatureType(types.NewVar(token.NoPos, face, "c", cfg), nil, nil, nil, param(types.NewMap(types.Typ[types.String], lowNamed)), false)))
	scope.Insert(cfgObj)
	// A defined type over a lower struct: the fields are low's.
	overObj := types.NewTypeName(token.NoPos, face, "Over", nil)
	types.NewNamed(overObj, lowStruct.Underlying(), nil)
	scope.Insert(overObj)

	r := facadeRule{Packages: []string{"face"}, Vocabulary: []string{"contract"}, Reason: "r"}
	got := checkFacade(r, facadeRefs(r, []*types.Package{face}))
	want := []string{
		"facade signature names a lower type: face.C names low.T; give it an alias in face",
		"facade signature names a lower type: face.Config.Leak names low.T; give it an alias in face",
		"facade signature names a lower type: face.Config.M names low.T; give it an alias in face",
		"facade signature names a lower type: face.In names low.T; give it an alias in face",
		"facade signature names a lower type: face.Out names low.T; give it an alias in face",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkFacade = %q, want %q", got, want)
	}

	r.Except = []facadeExcept{{Type: "low.T", Reason: "r"}, {Type: "low.Gone", Reason: "r"}}
	got = checkFacade(r, facadeRefs(r, []*types.Package{face}))
	if want := []string{"stale facade exception: low.Gone"}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkFacade with exceptions = %q, want %q", got, want)
	}
}
