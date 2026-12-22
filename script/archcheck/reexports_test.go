// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package archcheck

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// reexportRule is the value half of the one-name rule (#722, the C7-10
// follow-up of wave v0.36.0): an exported constant or variable whose value
// is another repository package's exported name — "Name = pkg.Name", a
// second name for one value — is declared only in the packages Allowed
// lists, the facade packages of a role, where ADR 0025 principle 7 wants a
// sentinel a host compares with errors.Is without importing a lower
// package. Except names the re-exports outside them that stay, each exact
// ("pkg.Name") and with its reason. A value of a package outside the
// repository — the standard library's time.Second or math.MaxUint16 — is
// a value, not a second name, and is not judged.
type reexportRule struct {
	Allowed []string         `json:"allowed"`
	Except  []reexportExcept `json:"except"`
	Reason  string           `json:"reason"`
}

type reexportExcept struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

func (r reexportRule) validate() error {
	if len(r.Allowed) == 0 || strings.TrimSpace(r.Reason) == "" {
		return errors.New("needs allowed packages and a reason")
	}
	for _, e := range r.Except {
		if !strings.Contains(e.Name, ".") || strings.TrimSpace(e.Reason) == "" {
			return fmt.Errorf("exception %+v needs pkg.Name and a reason", e)
		}
	}
	return nil
}

// reexportDecl is one exported constant or variable of Package whose value
// is Target (an import path and a name), at Pos.
type reexportDecl struct {
	Package, Name, Target, Pos string
}

// checkReexports returns the sorted violation lines: a re-export outside the
// allowed packages that no exception names, and an exception that names no
// re-export any more (stale).
func checkReexports(r reexportRule, found []reexportDecl) []string {
	var out []string
	used := map[string]bool{}
	for _, d := range found {
		if matchesAny(r.Allowed, d.Package) {
			continue
		}
		key := d.Package + "." + d.Name
		if slices.ContainsFunc(r.Except, func(e reexportExcept) bool { return e.Name == key }) {
			used[key] = true
			continue
		}
		out = append(out, fmt.Sprintf("value re-export outside the facade: %s = %s (%s); use the declaring package's name, re-exports are allowed only in %q", key, d.Target, d.Pos, r.Allowed))
	}
	for _, e := range r.Except {
		if !used[e.Name] {
			out = append(out, "stale re-export exception: "+e.Name)
		}
	}
	sort.Strings(out)
	return out
}

// reexportsOf returns the exported package-level constants and variables of
// pkgs whose value, parentheses aside, is a qualified identifier naming an
// exported object of another repository package (pkg.Name). It reads the
// syntax only: at package level a qualifier can only be a file's import
// name — a package-scope name that collides with one does not compile — so
// the file's import specs, and the imported package's own name where the
// spec gives none (p.Imports), resolve it exactly; a renamed import or a
// package whose name is not its directory's hides nothing. No type-check
// runs, so the walk is fast and shares no checker state across goroutines.
//
// Pos is the declaration's file and line relative to root, read through
// fset.
func reexportsOf(root string, fset *token.FileSet, pkgs []*packages.Package) []reexportDecl {
	var out []reexportDecl
	for _, p := range pkgs {
		rel, ok := relPath(p.PkgPath)
		if !ok {
			continue
		}
		for _, f := range p.Syntax {
			imports := importNames(p, f)
			for _, decl := range f.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Values) != len(vs.Names) {
						continue // implicit repetition, or several names from one call
					}
					for i, name := range vs.Names {
						if !name.IsExported() {
							continue
						}
						target, ok := qualifiedTarget(imports, vs.Values[i])
						if !ok {
							continue
						}
						pos := fset.Position(name.Pos())
						where := rel
						if fn, err := filepath.Rel(root, pos.Filename); err == nil && pos.IsValid() {
							where = fmt.Sprintf("%s:%d", filepath.ToSlash(fn), pos.Line)
						}
						out = append(out, reexportDecl{Package: rel, Name: name.Name, Target: target, Pos: where})
					}
				}
			}
		}
	}
	return out
}

// importNames maps each name f's imports bind to its import path: the
// spec's name, or the imported package's own (p.Imports), or — for a
// package p does not list — the path's last element. A blank or dot import
// binds no qualifier.
func importNames(p *packages.Package, f *ast.File) map[string]string {
	out := map[string]string{}
	for _, spec := range f.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		var name string
		switch {
		case spec.Name != nil:
			name = spec.Name.Name
		case p.Imports[path] != nil && p.Imports[path].Name != "":
			name = p.Imports[path].Name
		default:
			name = path[strings.LastIndex(path, "/")+1:]
		}
		if name != "_" && name != "." {
			out[name] = path
		}
	}
	return out
}

// qualifiedTarget returns "importpath.Name" when e is a qualified
// identifier, by imports, of an exported object of a repository package.
func qualifiedTarget(imports map[string]string, e ast.Expr) (string, bool) {
	sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
	if !ok || !sel.Sel.IsExported() {
		return "", false
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	path, ok := imports[x.Name]
	if !ok {
		return "", false
	}
	if _, inRepo := relPath(path); !inRepo {
		return "", false
	}
	return path + "." + sel.Sel.Name, true
}

// collectReexports parses every package of the repository (the nested
// modules included) under every load configuration and returns its value
// re-exports ([reexportsOf]), each once.
func collectReexports(root string) ([]reexportDecl, error) {
	dirs, err := moduleDirs(root)
	if err != nil {
		return nil, err
	}
	var out []reexportDecl
	seen := map[string]bool{}
	for _, dir := range dirs {
		for _, lc := range loadConfigs {
			fset := token.NewFileSet()
			pkgs, err := loadPackages(fset, dir, lc.goos, lc.tags, packages.NeedName|packages.NeedFiles|packages.NeedImports, "./...")
			if err != nil {
				return nil, err
			}
			// go/packages fills Syntax only for a package it type-checks;
			// the walk needs the files of this configuration, parsed.
			for _, p := range pkgs {
				for _, name := range p.GoFiles {
					f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
					if err != nil {
						return nil, err
					}
					p.Syntax = append(p.Syntax, f)
				}
			}
			for _, d := range reexportsOf(root, fset, pkgs) {
				if key := d.Package + "." + d.Name; !seen[key] {
					seen[key] = true
					out = append(out, d)
				}
			}
		}
	}
	return out, nil
}

// TestValueReexportsOnlyInFacadePackages holds the value half of the
// one-name rule (#722): a constant or variable that only renames another
// repository package's exported value lives in a role's facade package, or
// is an exception with its reason.
func TestValueReexportsOnlyInFacadePackages(t *testing.T) {
	r := loadRules(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, err := collectReexports(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(found, func(d reexportDecl) bool { return d.Package == "node" }) {
		t.Fatal("no value re-export found in node; the walk is broken")
	}
	if v := checkReexports(r.Reexports, found); len(v) > 0 {
		t.Errorf("%d value re-export violation(s):\n%s", len(v), strings.Join(v, "\n"))
	}
}

// TestCheckReexportsReports is the fixture of the value rule: a re-export
// outside the allowed packages is reported unless excepted, one inside them
// is not, and an exception without its re-export is stale.
func TestCheckReexportsReports(t *testing.T) {
	r := reexportRule{
		Allowed: []string{"node", "controller/client"},
		Except:  []reexportExcept{{Name: "low.ErrKept", Reason: "r"}, {Name: "low.Gone", Reason: "r"}},
		Reason:  "r",
	}
	got := checkReexports(r, []reexportDecl{
		{Package: "node", Name: "ErrA", Target: "m/x.ErrA", Pos: "node/a.go:1"},
		{Package: "controller/client", Name: "B", Target: "m/x.B", Pos: "controller/client/b.go:1"},
		{Package: "low", Name: "ErrKept", Target: "m/x.ErrKept", Pos: "low/k.go:1"},
		{Package: "low", Name: "Leak", Target: "m/x.L", Pos: "low/l.go:2"},
	})
	want := []string{
		"stale re-export exception: low.Gone",
		`value re-export outside the facade: low.Leak = m/x.L (low/l.go:2); use the declaring package's name, re-exports are allowed only in ["node" "controller/client"]`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("checkReexports = %q, want %q", got, want)
	}
}

// TestReexportsOfReadsTheDeclarations is the fixture of the declaration
// walk, on parsed source: a constant and a variable renaming a repository
// package's value are found — under a renamed import, under a package name
// that is not its directory's, in parentheses, with a stated type; a
// standard-library value, a computed value, an unexported name, a local
// value, a call, a function's local and a blank import are not.
func TestReexportsOfReadsTheDeclarations(t *testing.T) {
	const src = `package face

import (
	"errors"
	"time"

	_ "` + modulePath + `/blank"
	"` + modulePath + `/cluster/switch"
	lowname "` + modulePath + `/low"
)

const (
	Kept      = lowname.Value
	Typed int = (lowname.Value)
	Second    = time.Second
	Twice     = 2 * lowname.Value
	hidden    = lowname.Value
	Own       = 1
	Local     = Own
)

var (
	ErrLow   = lowname.ErrLow
	ErrOwn   = errors.New("face: own")
	Computed = lowname.Make()
	Up       = switchserver.Up
)

func f() { const Inner = lowname.Value; _ = Inner }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "/face/face.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	p := &packages.Package{
		PkgPath: modulePath + "/face",
		Syntax:  []*ast.File{f},
		Imports: map[string]*packages.Package{modulePath + "/cluster/switch": {Name: "switchserver"}},
	}
	got := reexportsOf("/", fset, []*packages.Package{p})
	want := []reexportDecl{
		{Package: "face", Name: "Kept", Target: modulePath + "/low.Value", Pos: "face/face.go:13"},
		{Package: "face", Name: "Typed", Target: modulePath + "/low.Value", Pos: "face/face.go:14"},
		{Package: "face", Name: "ErrLow", Target: modulePath + "/low.ErrLow", Pos: "face/face.go:23"},
		{Package: "face", Name: "Up", Target: modulePath + "/cluster/switch.Up", Pos: "face/face.go:26"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("reexportsOf = %+v, want %+v", got, want)
	}
}
