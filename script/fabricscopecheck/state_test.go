// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabricscopecheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// stateless are the server types of cluster/ whose fields hold a fabric
// index and which need no removal of their own, with the reason.
var stateless = map[string]string{
	"cluster/core.GeneralCommissioning":   "the fail-safe's window is armed for a fabric and ends with it: the node hands the removal to FailSafeControl.FabricRemoved",
	"cluster/core.Groups":                 "the table is groups.Manager's, which the bridge's fabric removal forgets (ForgetFabric)",
	"cluster/core.OperationalCredentials": "it removes the fabric itself: what it holds of one is the fail-safe's pending command and the removal under way, both cleared with the row",
}

// pkgSource is what the state scan knows of one package: its types, the
// methods declared on each, and the imports of the file a type is in.
type pkgSource struct {
	types   map[string]*typeSource
	methods map[string]map[string]bool
}

type typeSource struct {
	expr    ast.Expr
	imports map[string]string // import name -> module-relative directory
}

// sources reads the module's packages from root, each once.
type sources struct {
	root string
	pkgs map[string]*pkgSource
}

func (s *sources) pkg(dir string) (*pkgSource, error) {
	if p, ok := s.pkgs[dir]; ok {
		return p, nil
	}
	p := &pkgSource{types: map[string]*typeSource{}, methods: map[string]map[string]bool{}}
	s.pkgs[dir] = p
	files, err := os.ReadDir(filepath.Join(s.root, filepath.FromSlash(dir)))
	if err != nil {
		return nil, fmt.Errorf("fabricscopecheck: %w", err)
	}
	for _, e := range files {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(s.root, filepath.FromSlash(dir), e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("fabricscopecheck: %w", err)
		}
		imports := map[string]string{}
		for _, imp := range f.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			sub, ok := strings.CutPrefix(ip, modulePath+"/")
			if !ok {
				continue
			}
			name := path.Base(sub)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imports[name] = sub
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, sp := range d.Specs {
					if ts, ok := sp.(*ast.TypeSpec); ok {
						p.types[ts.Name.Name] = &typeSource{expr: ts.Type, imports: imports}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil || len(d.Recv.List) == 0 {
					continue
				}
				recv := typeName(d.Recv.List[0].Type)
				if p.methods[recv] == nil {
					p.methods[recv] = map[string]bool{}
				}
				p.methods[recv][d.Name.Name] = true
			}
		}
	}
	return p, nil
}

// typeName is the name of a receiver or embedded type of its own package.
func typeName(x ast.Expr) string {
	switch x := x.(type) {
	case *ast.StarExpr:
		return typeName(x.X)
	case *ast.IndexExpr:
		return typeName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// ref is a named type of the module.
type ref struct{ dir, name string }

// resolve is the module type x names in a file of dir, ok false for
// another type.
func resolve(dir string, imports map[string]string, x ast.Expr) (ref, bool) {
	switch x := x.(type) {
	case *ast.StarExpr:
		return resolve(dir, imports, x.X)
	case *ast.IndexExpr:
		return resolve(dir, imports, x.X)
	case *ast.Ident:
		return ref{dir, x.Name}, true
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if sub, ok := imports[id.Name]; ok {
				return ref{sub, x.Sel.Name}, true
			}
		}
	}
	return ref{}, false
}

// has reports whether r has method, its own or an embedded type's.
func (s *sources) has(r ref, method string, seen map[ref]bool) (bool, error) {
	if seen[r] {
		return false, nil
	}
	seen[r] = true
	p, err := s.pkg(r.dir)
	if err != nil {
		return false, err
	}
	if p.methods[r.name][method] {
		return true, nil
	}
	t := p.types[r.name]
	if t == nil {
		return false, nil
	}
	st, ok := t.expr.(*ast.StructType)
	if !ok {
		return false, nil
	}
	for _, f := range st.Fields.List {
		if len(f.Names) != 0 {
			continue
		}
		if e, ok := resolve(r.dir, t.imports, f.Type); ok {
			if found, err := s.has(e, method, seen); found || err != nil {
				return found, err
			}
		}
	}
	return false, nil
}

// holds returns where a value of type x, stated in a file of dir, keeps a
// datatype.FabricIndex: "" for nowhere. A function and an interface keep
// nothing that is seen here, and another server's state is that server's.
func (s *sources) holds(dir string, imports map[string]string, x ast.Expr, seen map[ref]bool) (string, error) {
	first := func(xs ...ast.Expr) (string, error) {
		for _, x := range xs {
			if at, err := s.holds(dir, imports, x, seen); at != "" || err != nil {
				return at, err
			}
		}
		return "", nil
	}
	switch x := x.(type) {
	case *ast.StarExpr:
		return first(x.X)
	case *ast.ArrayType:
		return first(x.Elt)
	case *ast.MapType:
		return first(x.Key, x.Value)
	case *ast.ChanType:
		return first(x.Value)
	case *ast.IndexExpr:
		return first(x.X, x.Index)
	case *ast.IndexListExpr:
		return first(append([]ast.Expr{x.X}, x.Indices...)...)
	case *ast.StructType:
		for _, f := range x.Fields.List {
			at, err := first(f.Type)
			if err != nil {
				return "", err
			}
			if at != "" {
				name := "embedded"
				if len(f.Names) > 0 {
					name = f.Names[0].Name
				}
				return name + "." + at, nil
			}
		}
		return "", nil
	}
	r, ok := resolve(dir, imports, x)
	if !ok {
		return "", nil
	}
	if r == (ref{"datatype", "FabricIndex"}) {
		return "FabricIndex", nil
	}
	if seen[r] {
		return "", nil
	}
	seen[r] = true
	p, err := s.pkg(r.dir)
	if err != nil {
		return "", err
	}
	t := p.types[r.name]
	if t == nil {
		return "", nil
	}
	if server, err := s.has(r, "MatterDescribe", map[ref]bool{}); server || err != nil {
		return "", err
	}
	return s.holds(r.dir, t.imports, t.expr, seen)
}

// serversWithoutRemoval returns the cluster servers under dir — the struct
// types with a MatterDescribe — that hold a fabric index in a field and
// have no MatterDropFabric, as "<package>.<type>" with the field's path,
// and how many servers it looked at.
func serversWithoutRemoval(root, dir string) (found map[string]string, looked int, err error) {
	s := &sources{root: root, pkgs: map[string]*pkgSource{}}
	found = map[string]string{}
	err = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.Name() == "testdata" || rel == "cluster/spec" {
			return filepath.SkipDir
		}
		src, err := s.pkg(rel)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(src.types)) {
			t := src.types[name]
			if _, ok := t.expr.(*ast.StructType); !ok {
				continue
			}
			if server, err := s.has(ref{rel, name}, "MatterDescribe", map[ref]bool{}); !server || err != nil {
				if err != nil {
					return err
				}
				continue
			}
			looked++
			at, err := s.holds(rel, t.imports, t.expr, map[ref]bool{{rel, name}: true})
			if err != nil {
				return err
			}
			if at == "" {
				continue
			}
			drops, err := s.has(ref{rel, name}, "MatterDropFabric", map[ref]bool{})
			if err != nil {
				return err
			}
			if !drops {
				found[rel+"."+name] = at
			}
		}
		return nil
	})
	return found, looked, err
}

// TestEveryServerWithFabricStateHasARemovalPath: a cluster server that
// keeps anything by fabric index in its fields removes it with the fabric
// ([contract.FabricScopedState]), whether or not its cluster has a
// fabric-scoped attribute.
func TestEveryServerWithFabricStateHasARemovalPath(t *testing.T) {
	t.Parallel()
	found, looked, err := serversWithoutRemoval(filepath.Join("..", ".."), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	if looked < 50 {
		t.Fatalf("the scan looked at %d servers: the scan is broken", looked)
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, ok := stateless[name]; !ok {
			t.Errorf("%s holds a fabric index (%s) and has no MatterDropFabric; implement contract.FabricScopedState, or state in stateless why nothing is left behind", name, found[name])
		}
	}
	for name := range stateless {
		if _, ok := found[name]; !ok {
			t.Errorf("stale entry: %s holds no fabric index, or removes it", name)
		}
	}
}

// TestStateScanFindsAServerWithoutARemovalPath is the scan's negative case.
func TestStateScanFindsAServerWithoutARemovalPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("datatype/d.go", "package datatype\n\ntype FabricIndex uint8\n")
	write("cluster/base/b.go", "package base\n\ntype Server struct{}\n\nfunc (*Server) MatterDescribe() {}\n")
	write("cluster/x/x.go", `package x

import (
	"thingfabric.dev/go-fabric/cluster/base"
	"thingfabric.dev/go-fabric/datatype"
)

type entry struct{ owner datatype.FabricIndex }

type table struct{ rows []entry }

// Nested keeps an entry three types down, its description embedded.
type Nested struct {
	*base.Server
	held *table
}

// Keyed keeps a map by fabric.
type Keyed struct{ by map[datatype.FabricIndex]int }

func (*Keyed) MatterDescribe() {}

// Drops removes what it keeps.
type Drops struct{ by map[datatype.FabricIndex]int }

func (*Drops) MatterDescribe()   {}
func (*Drops) MatterDropFabric() {}

// Asks keeps nothing: a function, an interface and another server.
type Asks struct {
	fn    func(datatype.FabricIndex) bool
	ask   interface{ Ask(datatype.FabricIndex) }
	other *Keyed
}

func (*Asks) MatterDescribe() {}

// plain is no server.
type plain struct{ by map[datatype.FabricIndex]int }
`)
	found, looked, err := serversWithoutRemoval(root, "cluster")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cluster/x.Nested": "held.rows.owner.FabricIndex", "cluster/x.Keyed": "by.FabricIndex"}
	if !maps.Equal(found, want) || looked != 5 {
		t.Errorf("found %v among %d servers, want %v among 5", found, looked, want)
	}
}
