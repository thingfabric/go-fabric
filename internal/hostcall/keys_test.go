// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
// work with a controller request's authority. A key must be a composite
// literal of a named type — `key{}`, `&key{}` or `pkg.key{}` — so the
// guard can resolve it; any other key expression fails too, naming its
// place.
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

	var bad, valueImpls []string
	seen, seenHost := map[string]bool{}, map[string]bool{}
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
			if use.importPath == "" {
				relDir, _ := filepath.Rel(root, dir)
				name := filepath.ToSlash(relDir) + "." + use.typeName
				if _, ok := hostSideKeys[name]; ok {
					seenHost[name] = true
					if pkgs[dir].marked[use.typeName] {
						bad = append(bad, fmt.Sprintf("%s: host-side key type %s declares %s(); a host value is not the module's", where, use.typeName, markerMethod))
					}
					continue
				}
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
		for _, m := range pkgs[dir].malformed {
			rel, _ := filepath.Rel(root, m)
			bad = append(bad, rel+": "+markerMethod+" must be a method on a value receiver with no parameters and no results, or a value key does not implement hostcall.RequestKey")
		}
		for _, r := range pkgs[dir].hidden {
			rel, _ := filepath.Rel(root, r)
			bad = append(bad, rel+": context.WithValue used other than as a direct call, or context dot-imported; the guard cannot see the key")
		}
		for _, v := range pkgs[dir].values {
			rel, _ := filepath.Rel(root, v.file)
			name := filepath.ToSlash(filepath.Dir(rel)) + "." + v.typeName
			seen[name] = true
			if _, ok := contextTypes[name]; !ok {
				valueImpls = append(valueImpls, fmt.Sprintf("%s:%d %s", rel, v.line, v.typeName))
			}
		}
	}
	if keys == 0 {
		t.Fatal("found no context.WithValue call: the walk is broken")
	}
	if len(bad) > 0 {
		t.Errorf("%d context key(s) hostcall.Enter cannot mask:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	// A context type of the module's own with a Value method could answer
	// module state without context.WithValue, past this guard and past
	// Enter's mask (Enter masks by key, below it: a Value above the entry
	// is answered). hostcall's entered is the one such type, and it masks.
	if len(valueImpls) > 0 {
		t.Errorf("%d Value(key any) any method(s) besides hostcall's entered; a module context type must hold its values through context.WithValue with a marked key:\n  %s", len(valueImpls), strings.Join(valueImpls, "\n  "))
	}
	for _, name := range slices.Sorted(maps.Keys(contextTypes)) {
		if !seen[name] {
			t.Errorf("contextTypes lists %s, which declares no Value(any) any any more: drop the entry", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(hostSideKeys)) {
		if !seenHost[name] {
			t.Errorf("hostSideKeys lists %s, which no context.WithValue of its package uses any more: drop the entry", name)
		}
	}
}

// hostSideKeys are the key types of the module's host-side packages — a
// tracing adapter, a test's tracer — and why each is a host value: the
// span a tracer puts on the context it hands back. It carries no
// authority, so Enter lets it through; masking it would cut every host
// callback off its span. A key here is used only in its own package.
var hostSideKeys = map[string]string{
	"internal/tracing/tracetest.spanKey": "a test's tracer: the recorded span",
	"node/tracing/logtrace.spanKey":      "the stdlib reference adapter: the logged span",
}

// TestKeyGuardReadsTheShapes holds the guard's reading to the shapes it
// must refuse: a marker on a pointer receiver or with another signature
// (a value key would not implement hostcall.RequestKey), a WithValue the
// guard cannot follow (a function value, a dot-import), and a context
// type's own Value method — and to the ones it must accept.
func TestKeyGuardReadsTheShapes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"marked.go": `package p
import "context"
type ok struct{}
func (ok) ModuleRequestKey() {}
type gen[T any] struct{}
func (gen[T]) ModuleRequestKey() {}
type ptr struct{}
func (*ptr) ModuleRequestKey() {}
type res struct{}
func (res) ModuleRequestKey() bool { return true }
type par struct{}
func (par) ModuleRequestKey(int) {}
type ctxType struct{ context.Context }
func (ctxType) Value(any) any { return nil }
type notCtx struct{}
func (notCtx) Value(string) int64 { return 0 }
func f(ctx context.Context) {
	_ = context.WithValue(ctx, ok{}, 1)
	wv := context.WithValue
	_ = wv
}
`,
		"dot.go": "package p\nimport . \"context\"\nvar _ = Background\n",
	}
	pkgs := map[string]*pkgInfo{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(files[name]), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := addFile(pkgs, dir, path); err != nil {
			t.Fatal(err)
		}
	}
	p := pkgs[dir]
	if !p.marked["ok"] || !p.marked["gen"] || p.marked["ptr"] || p.marked["res"] || p.marked["par"] {
		t.Errorf("marked = %v; want ok and gen only", p.marked)
	}
	if len(p.malformed) != 3 {
		t.Errorf("malformed = %v; want the pointer, result and parameter markers", p.malformed)
	}
	if len(p.hidden) != 2 {
		t.Errorf("hidden = %v; want the function value and the dot-import", p.hidden)
	}
	if len(p.values) != 1 || p.values[0].typeName != "ctxType" {
		t.Errorf("values = %v; want ctxType's Value(any) any only", p.values)
	}
	if len(p.uses) != 1 || p.uses[0].typeName != "ok" {
		t.Errorf("uses = %v; want the one WithValue call with key ok", p.uses)
	}
}

// contextTypes are the module's own context types — the types that
// declare Value(any) any — and why each cannot answer a module request
// value past Enter. A new one fails the guard until it is listed here.
var contextTypes = map[string]string{
	// The entry itself: masks every RequestKey, answers the rest from its
	// parent.
	"internal/hostcall.entered": "masks every module request key",
	// A host's values over the module's context (WithHostValues):
	// answers every module request key from the module's context.
	"internal/hostcall.hostValues": "answers every module request key from the module's context",
	// Answers no value at all (bridge/bridge_assembly.go announceNewEndpoints):
	// stricter than Enter.
	"bridge.withoutValues": "answers nil for every key",
	// The end of a call over the values of its message (call_deadline.go): its own
	// part has no value but package context's, every other key is answered by the
	// message's context and so through each entry on it.
	"endpoint.callContext": "answers every module request key from the message's context",
	// The parent of that end: no value at all.
	"endpoint.valueless": "answers nil for every key",
}

// isAny reports whether e is `any` or `interface{}`.
func isAny(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name == "any"
	case *ast.InterfaceType:
		return x.Methods.NumFields() == 0
	}
	return false
}

// pkgInfo is what the guard reads of one directory's non-test files: the
// key types marked there and the context.WithValue calls made there.
type pkgInfo struct {
	marked    map[string]bool
	uses      []keyUse
	malformed []string // file:line of a marker that is not a value-receiver ModuleRequestKey()
	hidden    []string // file:line of a context.WithValue the guard cannot follow
	values    []keyUse // every Value(any) any method: its receiver type and place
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
	where := func(n ast.Node) string { return fmt.Sprintf("%s:%d", path, fset.Position(n.Pos()).Line) }
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
			continue
		}
		switch fd.Name.Name {
		case markerMethod:
			// Only a value receiver puts the method in the method set of the
			// value key a WithValue call passes (`key{}`), and only the exact
			// signature implements hostcall.RequestKey.
			recv := fd.Recv.List[0].Type
			if _, ptr := recv.(*ast.StarExpr); ptr || fd.Type.Params.NumFields() != 0 || fd.Type.Results.NumFields() != 0 {
				p.malformed = append(p.malformed, where(fd))
				continue
			}
			if name := receiverName(recv); name != "" {
				p.marked[name] = true
			}
		case "Value":
			if fd.Type.Params.NumFields() == 1 && fd.Type.Results.NumFields() == 1 &&
				isAny(fd.Type.Params.List[0].Type) && isAny(fd.Type.Results.List[0].Type) {
				p.values = append(p.values, keyUse{typeName: receiverName(fd.Recv.List[0].Type), file: path, line: fset.Position(fd.Pos()).Line})
			}
		}
	}
	if contextName == "." {
		p.hidden = append(p.hidden, where(f.Name))
		return nil
	}
	if contextName == "" {
		return nil
	}
	direct := map[*ast.SelectorExpr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				direct[sel] = true
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithValue" && !direct[sel] {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == contextName {
				p.hidden = append(p.hidden, where(sel))
			}
		}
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

// receiverName is the type name of a method receiver, T or *T, T[P]
// or *T[P].
func receiverName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	switch x := e.(type) {
	case *ast.IndexExpr:
		e = x.X
	case *ast.IndexListExpr:
		e = x.X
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
