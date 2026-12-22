// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package archcheck

import (
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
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

// loadConfigs are the build configurations the type-based rules load the
// tree under: every GOOS a file of the tree is constrained to and the one
// tag a non-test package file names (internal/chiptool), so no
// constrained file escapes a rule (review PR 2, C-8, C-9). A package found
// under several is judged once per configuration and its findings merged.
var loadConfigs = []struct{ goos, tags string }{
	{"linux", "chiptool"},
	{"darwin", ""},
	{"windows", ""},
}

// moduleDirs returns the directories of root's modules: root and every
// nested module (testdata and dot-directories excluded).
func moduleDirs(root string) ([]string, error) {
	var out []string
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
		if d.Name() == "go.mod" {
			out = append(out, filepath.Dir(path))
		}
		return nil
	})
	return out, err
}

// loadTypes type-checks patterns in dir under one load configuration,
// positions in fset; a package that does not load is an error, not a gap.
func loadTypes(fset *token.FileSet, dir, goos, tags string, mode packages.LoadMode, patterns ...string) ([]*types.Package, error) {
	loaded, err := loadPackages(fset, dir, goos, tags, mode, patterns...)
	out := make([]*types.Package, 0, len(loaded))
	for _, p := range loaded {
		out = append(out, p.Types)
	}
	return out, err
}

// loadPackages is [loadTypes] returning the loaded packages, with the
// syntax and type information mode asks for.
func loadPackages(fset *token.FileSet, dir, goos, tags string, mode packages.LoadMode, patterns ...string) ([]*packages.Package, error) {
	cfg := &packages.Config{Mode: mode, Dir: dir, Env: append(os.Environ(), "GOOS="+goos), Fset: fset}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	loaded, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, p := range loaded {
		for _, e := range p.Errors {
			errs = append(errs, fmt.Errorf("load %s (GOOS=%s): %w", p.PkgPath, goos, e))
		}
	}
	return loaded, errors.Join(errs...)
}

// collectAliases type-checks every package of the repository (the nested
// modules included) under every load configuration and returns the
// exported type aliases whose target names another package's type
// ([aliasesOf]), each once.
func collectAliases(root string) ([]aliasDecl, error) {
	dirs, err := moduleDirs(root)
	if err != nil {
		return nil, err
	}
	var out []aliasDecl
	seen := map[string]bool{}
	for _, dir := range dirs {
		for _, lc := range loadConfigs {
			fset := token.NewFileSet()
			pkgs, err := loadTypes(fset, dir, lc.goos, lc.tags, packages.NeedName|packages.NeedTypes, "./...")
			if err != nil {
				return nil, err
			}
			for _, a := range aliasesOf(root, fset, pkgs) {
				if key := a.Package + "." + a.Name; !seen[key] {
					seen[key] = true
					out = append(out, a)
				}
			}
		}
	}
	return out, nil
}

// aliasesOf returns the exported type aliases of pkgs whose target, its
// alias chain resolved (types.Unalias), names a type another package
// declares — at any depth of the target's structure: an element, a key,
// a field, a parameter, a type argument. It reads the types, not the
// source: the declaring package's name need not match its directory, a
// dot import or a local unexported alias hides nothing (review PR 2, C-8).
//
// Pos is the alias's file and line relative to root, read through fset.
func aliasesOf(root string, fset *token.FileSet, pkgs []*types.Package) []aliasDecl {
	var out []aliasDecl
	for _, p := range pkgs {
		rel, ok := relPath(p.Path())
		if !ok {
			continue
		}
		scope := p.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || !tn.Exported() || !tn.IsAlias() {
				continue
			}
			var targets []string
			eachNamed(types.Unalias(tn.Type()), map[types.Type]bool{}, func(obj *types.TypeName) {
				if obj.Pkg() != nil && obj.Pkg() != p {
					if t := obj.Pkg().Path() + "." + obj.Name(); !slices.Contains(targets, t) {
						targets = append(targets, t)
					}
				}
			})
			if len(targets) == 0 {
				continue
			}
			pos := fset.Position(tn.Pos())
			where := rel
			if f, err := filepath.Rel(root, pos.Filename); err == nil && pos.IsValid() {
				where = fmt.Sprintf("%s:%d", filepath.ToSlash(f), pos.Line)
			}
			out = append(out, aliasDecl{Package: rel, Name: name, Target: strings.Join(targets, ", "), Pos: where})
		}
	}
	return out
}

// eachNamed calls fn for every named type t's structure names, an alias's
// resolved target included.
func eachNamed(t types.Type, seen map[types.Type]bool, fn func(*types.TypeName)) {
	if t == nil || seen[t] {
		return
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Alias:
		eachNamed(types.Unalias(t), seen, fn)
	case *types.Named:
		fn(t.Obj())
		for i := range t.TypeArgs().Len() {
			eachNamed(t.TypeArgs().At(i), seen, fn)
		}
	case *types.Pointer:
		eachNamed(t.Elem(), seen, fn)
	case *types.Slice:
		eachNamed(t.Elem(), seen, fn)
	case *types.Array:
		eachNamed(t.Elem(), seen, fn)
	case *types.Map:
		eachNamed(t.Key(), seen, fn)
		eachNamed(t.Elem(), seen, fn)
	case *types.Chan:
		eachNamed(t.Elem(), seen, fn)
	case *types.Signature:
		for i := range t.Params().Len() {
			eachNamed(t.Params().At(i).Type(), seen, fn)
		}
		for i := range t.Results().Len() {
			eachNamed(t.Results().At(i).Type(), seen, fn)
		}
	case *types.Struct:
		for i := range t.NumFields() {
			eachNamed(t.Field(i).Type(), seen, fn)
		}
	case *types.Interface:
		for i := range t.NumExplicitMethods() {
			eachNamed(t.ExplicitMethod(i).Type(), seen, fn)
		}
		for i := range t.NumEmbeddeds() {
			eachNamed(t.EmbeddedType(i), seen, fn)
		}
	case *types.Union:
		for i := range t.Len() {
			eachNamed(t.Term(i).Type(), seen, fn)
		}
	}
}

// facadeRefs type-checks the packages of r and returns every foreign type
// their exported signatures name. A type is foreign unless it is the
// package's own, the standard library's, or a package r.Vocabulary matches.
// An alias counts as its declaring package's: the facade's own alias of a
// lower type is how the facade owns it. Fields and methods another package
// declares (an embedded interface's methods, the fields of a struct a
// defined type takes over) are that package's signatures and not judged
// here, as an alias's target is not.
//
// What an exported name reaches is judged with it (review PR 2, C-9): the
// methods and fields promoted to it — the method set of *T, a field
// promoted through an embedded field of the package's own, exported or
// not —, an unexported type of the package's own that an exported
// signature returns or takes (its exported fields and methods are the
// caller's to use), and a generic function's type parameters.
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
		// methods walks the exported methods the package declares in the
		// method set of *nt, the promoted ones included; a method another
		// package declares is that package's signature.
		methods := func(where string, nt *types.Named, seen map[types.Type]bool) {
			ms := types.NewMethodSet(types.NewPointer(nt))
			for i := range ms.Len() {
				m := ms.At(i).Obj()
				if m.Exported() && m.Pkg() != nil && m.Pkg().Path() == self {
					walk(where+"."+m.Name(), m.Type(), seen)
				}
			}
		}
		named := func(where string, obj *types.TypeName, args *types.TypeList, seen map[types.Type]bool) {
			if fp, ok := foreign(obj.Pkg()); ok {
				out = append(out, facadeRef{Package: rel, Where: where, Type: fp + "." + obj.Name()})
			}
			for i := range args.Len() {
				walk(where, args.At(i), seen)
			}
			// An unexported type of the package's own, reached from an
			// exported signature: what the caller can use of it is judged
			// as the exported name's. An exported one is judged by its own
			// name.
			if obj.Pkg() != nil && obj.Pkg().Path() == self && !obj.Exported() && !obj.IsAlias() {
				if nt, ok := obj.Type().(*types.Named); ok && !seen[nt.Underlying()] {
					walk(where, nt.Underlying(), seen)
					methods(where, nt, seen)
				}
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
				for i := range t.TypeParams().Len() {
					walk(where, t.TypeParams().At(i).Constraint(), seen)
				}
				for i := range t.Params().Len() {
					walk(where, t.Params().At(i).Type(), seen)
				}
				for i := range t.Results().Len() {
					walk(where, t.Results().At(i).Type(), seen)
				}
			case *types.Struct:
				for i := range t.NumFields() {
					f := t.Field(i)
					if f.Pkg() == nil || f.Pkg().Path() != self {
						continue
					}
					if f.Exported() {
						walk(where+"."+f.Name(), f.Type(), seen)
						continue
					}
					// An unexported embedded field of the package's own
					// type promotes its exported fields; its methods are in
					// the method set walked with the type.
					if f.Embedded() {
						ft := f.Type()
						if pt, ok := ft.(*types.Pointer); ok {
							ft = pt.Elem()
						}
						if nt, ok := types.Unalias(ft).(*types.Named); ok && nt.Obj().Pkg() != nil && nt.Obj().Pkg().Path() == self {
							walk(where, nt.Underlying(), seen)
						}
					}
				}
			case *types.Interface:
				for i := range t.NumExplicitMethods() {
					if m := t.ExplicitMethod(i); m.Exported() {
						walk(where+"."+m.Name(), m.Type(), seen)
					}
				}
				for i := range t.NumEmbeddeds() {
					walk(where, t.EmbeddedType(i), seen)
				}
			case *types.Union:
				for i := range t.Len() {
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
				for i := range tp.Len() {
					walk(name, tp.At(i).Constraint(), map[types.Type]bool{})
				}
			}
			walk(name, nt.Underlying(), map[types.Type]bool{})
			methods(name, nt, map[types.Type]bool{})
		}
	}
	return out
}

// TestAliasesOnlyInFacadePackages holds the alias half of ADR 0025
// principle 3 (wave v0.36.0, C7): a forwarding alias — an exported type
// alias of another package's type — lives only in a role's facade package.
func TestAliasesOnlyInFacadePackages(t *testing.T) {
	skipTypeCheckUnderRace(t)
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
// own types, its aliases among them, or a facade package's — under every
// load configuration ([loadConfigs]).
func TestFacadeSignaturesNameNoLowerType(t *testing.T) {
	skipTypeCheckUnderRace(t)
	r := loadRules(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	patterns := make([]string, 0, len(r.Facade.Packages))
	for _, p := range r.Facade.Packages {
		patterns = append(patterns, "./"+p)
	}
	// Every load configuration: a file only one GOOS builds is judged too
	// (review PR 2, C-9).
	perConfig := make([][]facadeRef, 0, len(loadConfigs))
	for _, lc := range loadConfigs {
		pkgs, err := loadTypes(token.NewFileSet(), root, lc.goos, lc.tags, packages.NeedName|packages.NeedTypes|packages.NeedSyntax|packages.NeedTypesInfo|packages.NeedImports|packages.NeedDeps, patterns...)
		if err != nil {
			t.Fatal(err)
		}
		if len(pkgs) != len(r.Facade.Packages) {
			t.Fatalf("GOOS=%s: loaded %d packages, want %d", lc.goos, len(pkgs), len(r.Facade.Packages))
		}
		perConfig = append(perConfig, facadeRefs(r.Facade, pkgs))
	}
	if v := checkFacade(r.Facade, slices.Concat(perConfig...)); len(v) > 0 {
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
	// Review PR 2, C-9: an unexported embedded type of the facade's own
	// promotes an exported field and an exported method to Node; an
	// unexported type an exported function returns has a method a caller
	// uses; a generic function's type parameter is constrained by a lower
	// type.
	inner := types.NewNamed(types.NewTypeName(token.NoPos, face, "inner", nil), types.NewStruct([]*types.Var{
		types.NewField(token.NoPos, face, "Promoted", lowNamed, false),
	}, nil), nil)
	inner.AddMethod(types.NewFunc(token.NoPos, face, "Lift", types.NewSignatureType(types.NewVar(token.NoPos, face, "i", types.NewPointer(inner)), nil, nil, nil, param(lowNamed), false)))
	nodeObj := types.NewTypeName(token.NoPos, face, "Node", nil)
	types.NewNamed(nodeObj, types.NewStruct([]*types.Var{types.NewField(token.NoPos, face, "inner", types.NewPointer(inner), true)}, nil), nil)
	scope.Insert(nodeObj)
	hidden := types.NewNamed(types.NewTypeName(token.NoPos, face, "hidden", nil), types.NewStruct(nil, nil), nil)
	hidden.AddMethod(types.NewFunc(token.NoPos, face, "Get", types.NewSignatureType(types.NewVar(token.NoPos, face, "h", hidden), nil, nil, nil, param(lowNamed), false)))
	scope.Insert(types.NewFunc(token.NoPos, face, "NewHidden", types.NewSignatureType(nil, nil, nil, nil, param(types.NewPointer(hidden)), false)))
	lowIface := types.NewNamed(types.NewTypeName(token.NoPos, low, "I", nil), types.NewInterfaceType(nil, nil).Complete(), nil)
	tparam := types.NewTypeParam(types.NewTypeName(token.NoPos, face, "X", nil), lowIface)
	scope.Insert(types.NewFunc(token.NoPos, face, "Generic", types.NewSignatureType(nil, nil, []*types.TypeParam{tparam}, nil, nil, false)))

	r := facadeRule{Packages: []string{"face"}, Vocabulary: []string{"contract"}, Reason: "r"}
	got := checkFacade(r, facadeRefs(r, []*types.Package{face}))
	want := []string{
		"facade signature names a lower type: face.C names low.T; give it an alias in face",
		"facade signature names a lower type: face.Config.Leak names low.T; give it an alias in face",
		"facade signature names a lower type: face.Config.M names low.T; give it an alias in face",
		"facade signature names a lower type: face.Generic names low.I; give it an alias in face",
		"facade signature names a lower type: face.In names low.T; give it an alias in face",
		"facade signature names a lower type: face.NewHidden.Get names low.T; give it an alias in face",
		"facade signature names a lower type: face.Node.Lift names low.T; give it an alias in face",
		"facade signature names a lower type: face.Node.Promoted names low.T; give it an alias in face",
		"facade signature names a lower type: face.Out names low.T; give it an alias in face",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkFacade = %q, want %q", got, want)
	}

	r.Except = []facadeExcept{{Type: "low.T", Reason: "r"}, {Type: "low.I", Reason: "r"}, {Type: "low.Gone", Reason: "r"}}
	got = checkFacade(r, facadeRefs(r, []*types.Package{face}))
	if want := []string{"stale facade exception: low.Gone"}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkFacade with exceptions = %q, want %q", got, want)
	}
}

// TestAliasesOfReadsTheTypes is the fixture of the type-based alias walk
// (review PR 2, C-8), on packages built in memory: a package whose name is
// not its directory's (cluster/switch is switchserver), an alias over a
// local unexported alias of a lower type, and a lower type as a map's
// element are found; an alias of the package's own type, an unexported
// alias and a defined type are not.
func TestAliasesOfReadsTheTypes(t *testing.T) {
	low := types.NewPackage(modulePath+"/low", "lowname")
	lowNamed := types.NewNamed(types.NewTypeName(token.NoPos, low, "T", nil), types.Typ[types.Int], nil)

	sw := types.NewPackage(modulePath+"/cluster/switch", "switchserver")
	scope := sw.Scope()
	hiddenObj := types.NewTypeName(token.NoPos, sw, "t", nil)
	hidden := types.NewAlias(hiddenObj, lowNamed)
	scope.Insert(hiddenObj)
	chainObj := types.NewTypeName(token.NoPos, sw, "Chain", nil)
	types.NewAlias(chainObj, hidden)
	scope.Insert(chainObj)
	mapObj := types.NewTypeName(token.NoPos, sw, "Table", nil)
	types.NewAlias(mapObj, types.NewMap(types.Typ[types.String], lowNamed))
	scope.Insert(mapObj)
	ownObj := types.NewTypeName(token.NoPos, sw, "Own", nil)
	own := types.NewNamed(ownObj, types.Typ[types.Int], nil)
	scope.Insert(ownObj)
	sameObj := types.NewTypeName(token.NoPos, sw, "Same", nil)
	types.NewAlias(sameObj, own)
	scope.Insert(sameObj)

	got := aliasesOf("/", token.NewFileSet(), []*types.Package{sw})
	want := []aliasDecl{
		{Package: "cluster/switch", Name: "Chain", Target: modulePath + "/low.T", Pos: "cluster/switch"},
		{Package: "cluster/switch", Name: "Table", Target: modulePath + "/low.T", Pos: "cluster/switch"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("aliasesOf = %+v, want %+v", got, want)
	}
}

// skipTypeCheckUnderRace skips a test that type-checks the tree through
// go/packages in a -race build. The loader type-checks packages on
// concurrent goroutines, and go/types reads Named.fromRHS unlocked in
// Checker.isComplete (go/types/cycles.go:122 at go1.27.4) while another
// checker's Named.unpack writes it under the type's lock (named.go:244):
// a data race in the standard library, golang/go#81122, that fails the
// run although the guard shares nothing. The guard is a static analysis,
// so the detector has nothing of its own to find here; `make
// principles-check`, `make test` and `make cover-check` run it without
// -race. Re-read at every Go toolchain lift: drop this skip once the fix
// is released.
func skipTypeCheckUnderRace(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("the race detector reports go/types' own race between concurrent checkers (golang/go#81122); the guard has nothing of its own to find and runs without -race")
	}
}
