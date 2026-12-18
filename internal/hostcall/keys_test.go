// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package hostcall_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// modulePath is the import path prefix of the module's packages.
const modulePath = "thingfabric.dev/go-fabric"

// markerMethod is the method of hostcall.RequestKey.
const markerMethod = "ModuleRequestKey"

// TestEveryModuleContextKeyIsMarked walks the module's non-test Go files
// and fails naming every key type passed to context.WithValue that does
// not declare the hostcall.RequestKey marker method: a module-owned
// request value hostcall.Enter cannot mask would re-enter a host call's
// work with a controller request's authority (concept v15 §D, owner
// decision K1). A key must be a composite literal of a named type —
// `key{}`, `&key{}` or `pkg.key{}` — so the guard can resolve it; any
// other key expression fails too, naming its place.
func TestEveryModuleContextKeyIsMarked(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	pkgs := map[string]*pkgInfo{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		return addFile(pkgs, filepath.Dir(path), path)
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	var bad []string
	keys := 0
	for _, dir := range slices.Sorted(maps.Keys(pkgs)) {
		for _, use := range pkgs[dir].uses {
			keys++
			rel, _ := filepath.Rel(root, use.file)
			where := fmt.Sprintf("%s:%d", rel, use.line)
			if use.typeName == "" {
				bad = append(bad, where+": the key is no composite literal of a named type; the guard cannot resolve it")
				continue
			}
			owner := pkgs[dir]
			if use.importPath != "" {
				if !strings.HasPrefix(use.importPath, modulePath+"/") {
					bad = append(bad, fmt.Sprintf("%s: key type %s.%s is not the module's", where, use.importPath, use.typeName))
					continue
				}
				owner = pkgs[filepath.Join(root, strings.TrimPrefix(use.importPath, modulePath+"/"))]
			}
			if owner == nil || !owner.marked[use.typeName] {
				bad = append(bad, fmt.Sprintf("%s: key type %s does not declare %s() (hostcall.RequestKey)", where, use.typeName, markerMethod))
			}
		}
	}
	if keys == 0 {
		t.Fatal("found no context.WithValue call: the walk is broken")
	}
	if len(bad) > 0 {
		t.Errorf("%d context key(s) hostcall.Enter cannot mask:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
}

// pkgInfo is what the guard reads of one directory's non-test files: the
// key types marked there and the context.WithValue calls made there.
type pkgInfo struct {
	marked map[string]bool
	uses   []keyUse
}

// keyUse is one context.WithValue call: the key's type, the import path
// of its package when it is another one's, and its place.
type keyUse struct {
	typeName, importPath string
	file                 string
	line                 int
}

func addFile(pkgs map[string]*pkgInfo, dir, path string) error {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	p := pkgs[dir]
	if p == nil {
		p = &pkgInfo{marked: map[string]bool{}}
		pkgs[dir] = p
	}
	imports := map[string]string{}
	contextName := ""
	for _, imp := range f.Imports {
		ip, _ := strconv.Unquote(imp.Path.Value)
		name := ip[strings.LastIndex(ip, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = ip
		if ip == "context" {
			contextName = name
		}
	}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || fd.Name.Name != markerMethod || len(fd.Recv.List) != 1 {
			continue
		}
		if name := receiverName(fd.Recv.List[0].Type); name != "" {
			p.marked[name] = true
		}
	}
	if contextName == "" {
		return nil
	}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 3 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "WithValue" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != contextName {
			return true
		}
		use := keyUse{file: path, line: fset.Position(call.Pos()).Line}
		key := call.Args[1]
		if u, ok := key.(*ast.UnaryExpr); ok && u.Op == token.AND {
			key = u.X
		}
		if lit, ok := key.(*ast.CompositeLit); ok {
			switch typ := lit.Type.(type) {
			case *ast.Ident:
				use.typeName = typ.Name
			case *ast.SelectorExpr:
				if pkg, ok := typ.X.(*ast.Ident); ok {
					use.typeName, use.importPath = typ.Sel.Name, imports[pkg.Name]
				}
			}
		}
		p.uses = append(p.uses, use)
		return true
	})
	return nil
}

// receiverName is the type name of a method receiver, T or *T.
func receiverName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// moduleRoot is the directory of the go.mod above the test's directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if data, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(data), "module "+modulePath+"\n") {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod of " + modulePath + " above the test")
		}
		dir = parent
	}
}
