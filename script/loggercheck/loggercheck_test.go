// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package loggercheck guards the passing half of ADR 0026 principle 9:
// a component that holds a logger hands it to what it builds. script/
// slogcheck holds the other half (slog.Default() only as the default of
// a logger left nil); a configuration built without its Logger satisfies
// that rule and still logs past the host's handler, level and
// attributes — the gap review finding W4-g found in seven servers the
// device layer built without the device's logger.
//
// The rule runs on the type-checked tree (go/packages) over the module's
// non-test Go files outside examples/ and script/; package main is exempt
// (a program owns the process logger). A composite literal of a struct
// type with a field Logger of type *slog.Logger passes in two shapes:
//
//   - it keys the field: `T{…, Logger: log}`;
//   - it is the value a variable v is declared or assigned with (`v :=
//     T{…}`, `v := &T{…}`, `var v = T{…}`, `v = T{…}`), and the same
//     function assigns v.Logger.
//
// The result of a call of a function that itself builds such a value
// without a logger — a default the caller completes, such as
// thermo.DefaultThermostatConfig — is held to the same shapes: the caller
// assigns its Logger, or discards it into the blank identifier. A call of
// any other function yields a value that function completed, and a
// pointer result (a constructor's) is not judged.
//
// Every other literal is an entry of [exceptions] — "path: function" with
// its count and its reason — and the list may only shrink: a new literal
// fails, and so does an entry whose literals are gone or fewer.
package loggercheck

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// repoRoot is the module root, two levels above this package.
const repoRoot = "../.."

// modulePath is the module's import path.
const modulePath = "thingfabric.dev/go-fabric"

// exception is a function that builds a config without its logger: how
// many literals, and why it may.
type exception struct {
	literals int
	reason   string
}

// exceptions are today's literals outside the two shapes, keyed
// "path: function", each with its reason. The list may only shrink.
var exceptions = map[string]exception{
	"cluster/light/colorcontrol_server.go: DefaultConfig":          {1, "a default the caller completes; the guard holds each call of it to the two shapes"},
	"cluster/thermo/thermostat_server.go: DefaultThermostatConfig": {1, "a default the caller completes; the guard holds each call of it to the two shapes (device/defaults.go newThermostatServer assigns Logger)"},
	"dcl/client.go: NewClient":                                     {1, "the shortcut for a Client of baseURL alone; Logger is the exported field the caller sets on the returned pointer, and a nil one discards (Client.log)"},
	"fabrictest/controller_config.go: Site.ControllerConfig":       {1, "the zero value returned after tb.Fatal, which no caller uses"},
	"node/config.go: Commissioning.onboardingErrors":               {1, "a value built only to call Validate, which logs nothing"},
	"node/icd.go: ICDConfig.coreConfig":                            {1, "translates node.ICDConfig; buildICDManagement sets Logger before the server is built, and the guard holds each call of it"},
	"node/icd.go: Node.wireICD":                                    {1, "reads IdleModeDuration from the translation; no server is built from it"},
}

// load type-checks the packages patterns name, from dir.
func load(t *testing.T, dir string, patterns ...string) []*packages.Package {
	t.Helper()
	skipTypeCheckUnderRace(t)
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  dir,
		Fset: token.NewFileSet(),
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Fatalf("load %s: %v", p.PkgPath, e)
		}
	}
	return pkgs
}

// hasLogger reports whether t is (a pointer to) a struct with a field
// Logger of type *slog.Logger.
func hasLogger(t types.Type) bool {
	st, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for f := range st.Fields() {
		if f.Name() != "Logger" {
			continue
		}
		p, ok := f.Type().(*types.Pointer)
		if !ok {
			return false
		}
		n, ok := p.Elem().(*types.Named)
		return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "log/slog" && n.Obj().Name() == "Logger"
	}
	return false
}

// keysLogger reports whether lit sets the field Logger by name.
func keysLogger(lit *ast.CompositeLit) bool {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Logger" {
				return true
			}
		}
	}
	return false
}

// funcName is the exception key's function part: "Recv.Name", "Name", or
// "<package>" for a literal outside a function.
func funcName(fd *ast.FuncDecl) string {
	if fd == nil {
		return "<package>"
	}
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	rt := fd.Recv.List[0].Type
	if s, ok := rt.(*ast.StarExpr); ok {
		rt = s.X
	}
	switch r := rt.(type) {
	case *ast.IndexExpr:
		rt = r.X
	case *ast.IndexListExpr:
		rt = r.X
	}
	if id, ok := rt.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// bodyOf is the function a node sits in, or the file outside one.
func bodyOf(f *ast.File, fn *ast.FuncDecl) ast.Node {
	if fn != nil && fn.Body != nil {
		return fn.Body
	}
	return f
}

// boundVar returns the variable an expression x is the value of — `v :=
// x`, `v := &x`, `var v = x`, `v = x`, and `v, err := x` for a call of
// several results — and whether x is bound at all: a value assigned to the
// blank identifier is bound to nothing (nil, true), one used otherwise is
// not bound (nil, false).
func boundVar(info *types.Info, parents []ast.Node, x ast.Expr) (types.Object, bool) {
	expr := x
	i := len(parents) - 1
	if i >= 0 {
		if u, ok := parents[i].(*ast.UnaryExpr); ok && u.Op == token.AND {
			expr, i = u, i-1
		}
	}
	if i < 0 {
		return nil, false
	}
	var lhs ast.Expr
	switch n := parents[i].(type) {
	case *ast.AssignStmt:
		for k, r := range n.Rhs {
			switch {
			case r != expr:
			case len(n.Lhs) == len(n.Rhs):
				lhs = n.Lhs[k]
			case len(n.Rhs) == 1:
				lhs = n.Lhs[0]
			}
		}
	case *ast.ValueSpec:
		for k, v := range n.Values {
			switch {
			case v != expr:
			case len(n.Names) == len(n.Values):
				lhs = n.Names[k]
			case len(n.Values) == 1:
				lhs = n.Names[0]
			}
		}
	}
	id, ok := lhs.(*ast.Ident)
	if !ok {
		return nil, false
	}
	if id.Name == "_" {
		return nil, true
	}
	o := info.ObjectOf(id)
	return o, o != nil
}

// assignsLogger reports whether body assigns obj.Logger.
func assignsLogger(info *types.Info, body ast.Node, obj types.Object) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || found {
			return !found
		}
		for _, l := range as.Lhs {
			sel, ok := l.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Logger" {
				continue
			}
			if id, ok := sel.X.(*ast.Ident); ok && info.ObjectOf(id) == obj {
				found = true
			}
		}
		return !found
	})
	return found
}

// configType is the type a call yields a configuration of — its first
// result — when that is a struct value with a Logger field, else nil.
func configType(t types.Type) types.Type {
	if tu, ok := t.(*types.Tuple); ok {
		if tu.Len() == 0 {
			return nil
		}
		t = tu.At(0).Type()
	}
	if _, ok := t.Underlying().(*types.Pointer); ok || !hasLogger(t) {
		return nil
	}
	return t
}

// callee is the function or method a call names statically, or nil.
func callee(info *types.Info, call *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		id = fun
	case *ast.SelectorExpr:
		id = fun.Sel
	}
	if id == nil {
		return nil
	}
	f, _ := info.Uses[id].(*types.Func)
	return f
}

// visit walks every non-test file of pkgs outside package main with the
// path relative to root, the enclosing function and the node's parents.
func visit(pkgs []*packages.Package, root string, each func(p *packages.Package, f *ast.File, rel string, fn *ast.FuncDecl, parents []ast.Node, n ast.Node)) {
	for _, p := range pkgs {
		if p.Name == "main" {
			continue
		}
		for _, f := range p.Syntax {
			file := p.Fset.Position(f.Pos()).Filename
			rel, err := filepath.Rel(root, file)
			if err != nil || strings.HasSuffix(file, "_test.go") {
				continue
			}
			rel = filepath.ToSlash(rel)
			var stack []ast.Node
			var fn *ast.FuncDecl
			ast.Inspect(f, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				if fd, ok := n.(*ast.FuncDecl); ok {
					fn = fd
				}
				each(p, f, rel, fn, stack, n)
				stack = append(stack, n)
				return true
			})
		}
	}
}

// scan returns, keyed "path: function", how many configurations in pkgs
// with a Logger field are built without one, and their positions. It
// judges a composite literal, and the result of a call of a function that
// itself builds one without a logger (a default the caller completes,
// such as thermo.DefaultThermostatConfig): a call of any other function
// yields a configuration the function completed.
func scan(pkgs []*packages.Package, root string) (found map[string]int, where []string) {
	found = map[string]int{}
	flag := func(p *packages.Package, rel string, fn *ast.FuncDecl, n ast.Node, what string) {
		key := rel + ": " + funcName(fn)
		found[key]++
		where = append(where, fmt.Sprintf("%s:%d %s in %s", rel, p.Fset.Position(n.Pos()).Line, what, funcName(fn)))
	}
	incomplete := map[*types.Func]bool{}
	visit(pkgs, root, func(p *packages.Package, f *ast.File, rel string, fn *ast.FuncDecl, parents []ast.Node, n ast.Node) {
		lit, ok := n.(*ast.CompositeLit)
		if !ok {
			return
		}
		t := p.TypesInfo.TypeOf(lit)
		if t == nil || !hasLogger(t) || keysLogger(lit) {
			return
		}
		if obj, _ := boundVar(p.TypesInfo, parents, lit); obj != nil && assignsLogger(p.TypesInfo, bodyOf(f, fn), obj) {
			return
		}
		flag(p, rel, fn, lit, types.TypeString(t, nil))
		if fn != nil {
			if def, ok := p.TypesInfo.Defs[fn.Name].(*types.Func); ok {
				incomplete[def] = true
			}
		}
	})
	visit(pkgs, root, func(p *packages.Package, f *ast.File, rel string, fn *ast.FuncDecl, parents []ast.Node, n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		c := callee(p.TypesInfo, call)
		if c == nil || !incomplete[c.Origin()] {
			return
		}
		t := configType(p.TypesInfo.TypeOf(call))
		if t == nil {
			return
		}
		obj, bound := boundVar(p.TypesInfo, parents, call)
		if bound && (obj == nil || assignsLogger(p.TypesInfo, bodyOf(f, fn), obj)) {
			return
		}
		flag(p, rel, fn, call, types.TypeString(t, nil)+" from "+c.Name())
	})
	slices.Sort(where)
	return found, where
}

// TestLoggersArePassed: every config with a Logger field the module
// builds gets one, or is an exception with its reason.
func TestLoggersArePassed(t *testing.T) {
	pkgs := load(t, repoRoot, "./...")
	var judged []*packages.Package
	for _, p := range pkgs {
		rel := strings.TrimPrefix(strings.TrimPrefix(p.PkgPath, modulePath), "/")
		top, _, _ := strings.Cut(rel, "/")
		if top == "examples" || top == "script" {
			continue
		}
		judged = append(judged, p)
	}
	if len(judged) < 100 {
		t.Fatalf("%d packages judged: the load broke", len(judged))
	}
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	found, where := scan(judged, root)
	for _, key := range slices.Sorted(maps.Keys(found)) {
		ex, ok := exceptions[key]
		switch {
		case !ok:
			t.Errorf("%s: %d config(s) built without the Logger it has a field for: pass the component's logger (ADR 0026 principle 9), or add an exception with its reason", key, found[key])
		case found[key] > ex.literals:
			t.Errorf("%s: %d literals without a logger, the exception allows %d", key, found[key], ex.literals)
		case found[key] < ex.literals:
			t.Errorf("%s: %d literals without a logger, the exception still allows %d: lower it", key, found[key], ex.literals)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(exceptions)) {
		if _, ok := found[key]; !ok {
			t.Errorf("exception %q: no such literal left; remove the entry", key)
		}
		if strings.TrimSpace(exceptions[key].reason) == "" {
			t.Errorf("exception %q: no reason", key)
		}
	}
	if t.Failed() {
		t.Logf("literals:\n%s", strings.Join(where, "\n"))
	}
}

// TestTheGuardSeesADroppedLogger holds the rule to testdata/fixture: the
// four dropped… functions and the default they take are flagged, the passed… ones and a struct
// without a Logger field are not.
func TestTheGuardSeesADroppedLogger(t *testing.T) {
	pkgs := load(t, repoRoot, "./script/loggercheck/testdata/fixture")
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	found, where := scan(pkgs, root)
	got := slices.Sorted(maps.Keys(found))
	const file = "script/loggercheck/testdata/fixture/fixture.go: "
	want := []string{file + "defaults", file + "droppedDefault", file + "droppedKeyed", file + "droppedOther", file + "droppedPointer"}
	if !slices.Equal(got, want) {
		t.Errorf("flagged %v, want %v:\n%s", got, want, strings.Join(where, "\n"))
	}
	for _, k := range want {
		if found[k] != 1 {
			t.Errorf("%s: %d literals, want 1", k, found[k])
		}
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
