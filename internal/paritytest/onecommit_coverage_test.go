// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// setIsOneCommitNotPerformable are the SetAttributes of cluster servers
// whose one-commit measurement (paritytest.SetIsOneCommit) is not
// performable, as "*pkg.Type", with the reason, read from the file it cites.
var setIsOneCommitNotPerformable = map[string]string{
	"*alarm.Server":                  "SetAttributes refuses every attribute: the state is the StateSource's (cluster/alarm/smokecoalarm_server.go)",
	"*fan.Server":                    "SetAttributes refuses every attribute: the state is the source's or the Config's (cluster/fan/fancontrol_server.go)",
	"*core.EcosystemInformation":     "SetAttributes refuses every attribute: the EcosystemDirectory's (cluster/core/ecosystem_information.go:286-288)",
	"*core.NetworkCommissioning":     "SetAttributes is the restore only and tells no change listener: it stores InterfaceEnabled under the mutex and returns (cluster/core/network_commissioning.go:277-290); measured with a one-attribute set, the guard heard 0 Changes",
	"*core.WiFiNetworkCommissioning": "SetAttributes is the restore only, as NetworkCommissioning's (cluster/core/network_commissioning_wifi.go:869-886) and tells no change listener; measured with a one-attribute set, the guard heard 0 Changes",
	"*netinfra.WiFiManagementServer": "SetAttributes refuses every change: the values follow the credentials (cluster/netinfra/wifimgmt.go:243-251)",
	"*pump.Server":                   "SetAttributes refuses every attribute: the state is the StateSource's or the Config's (cluster/pump/pump_server.go)",
	"*specserver.SelfHeld":           "SelfHeld has no read or listener of its own; its SetAttributes forwards to the Server's (cluster/specserver/selfheld.go:201), held as *specserver.Server",
	"*threadbr.DiagnosticsServer":    "SetAttributes refuses every change: the values follow the border router (cluster/threadbr/diagnostics.go:444-452)",
	"*threadbr.ManagementServer":     "SetAttributes refuses every change: the values follow the border router (cluster/threadbr/management.go:501-509)",
	"*modeselect.Server":             "SetAttributes refuses every attribute: the state is the ModeSource's (cluster/modeselect/modeselect_server.go)",
	"*valve.Server":                  "SetAttributes refuses every attribute: the state is the StateSource's (cluster/valve/typed.go)",
}

// setters is every SetAttributes(context.Context, specserver.Patch) error method declared
// in a non-test file under root, as "*pkg.Type" (the receiver's type, as
// %T prints a pointer to it) → its directory. The scan reads the syntax
// tree — the method's name and signature — so a parameter's name or the
// file's layout does not decide what it finds.
func setters(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			if recv, ok := setterRecv(decl); ok {
				out["*"+f.Name.Name+"."+recv] = filepath.Dir(path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// isPatch reports whether e is the type specserver.Patch: qualified
// outside the package, bare inside it.
func isPatch(e ast.Expr) bool {
	if isIdent(e, "Patch") {
		return true
	}
	sel, ok := e.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, "specserver") && sel.Sel.Name == "Patch"
}

// setterRecv is the receiver type name of decl when it is a method
// SetAttributes(context.Context, specserver.Patch) error.
func setterRecv(decl ast.Decl) (string, bool) {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "SetAttributes" {
		return "", false
	}
	params, results := fn.Type.Params.List, fn.Type.Results
	if len(params) != 2 || len(params[0].Names) > 1 || len(params[1].Names) > 1 || results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return "", false
	}
	if !isContext(params[0].Type) || !isPatch(params[1].Type) || !isIdent(results.List[0].Type, "error") {
		return "", false
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if idx, ok := recv.(*ast.IndexExpr); ok { // a generic receiver
		recv = idx.X
	}
	id, ok := recv.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

// isContext reports whether e is context.Context.
func isContext(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, "context") && sel.Sel.Name == "Context"
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// measured is every type name a test under root measures: the string
// literal a paritytest.SetIsOneCommit call passes as its type-name
// argument, keyed "dir\x00name" by the directory of the test that makes
// the call. The binding is the call's own argument, read from the syntax
// tree; a call that passes the name in any other form is a problem, since
// it would bind nothing. SetIsOneCommit holds the name to the server's
// type at run time.
func measured(root string) (out map[string]bool, problems []string, err error) {
	out = map[string]bool{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isSetIsOneCommit(call.Fun) {
				return true
			}
			if len(call.Args) != 4 {
				problems = append(problems, fmt.Sprintf("%s: SetIsOneCommit with %d arguments", fset.Position(call.Pos()), len(call.Args)))
				return true
			}
			lit, ok := call.Args[1].(*ast.BasicLit)
			name, uerr := strconv.Unquote(litValue(lit, ok))
			if !ok || lit.Kind != token.STRING || uerr != nil {
				problems = append(problems, fmt.Sprintf("%s: SetIsOneCommit names its type by a string literal, not %T", fset.Position(call.Args[1].Pos()), call.Args[1]))
				return true
			}
			out[filepath.Dir(path)+"\x00"+name] = true
			return true
		})
		return nil
	})
	return out, problems, err
}

// isSetIsOneCommit reports whether fun is paritytest.SetIsOneCommit.
func isSetIsOneCommit(fun ast.Expr) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "SetIsOneCommit" && isIdent(sel.X, "paritytest")
}

// litValue is lit's source text, or "" when it is no literal.
func litValue(lit *ast.BasicLit, ok bool) string {
	if !ok {
		return ""
	}
	return lit.Value
}

// TestEverySetterIsHeldToOneCommit holds every cluster server under
// cluster/ that declares SetAttributes (specserver.AttributeSetter) to
// the one-commit guard (F-db91886c-10): a test of its package calls
// SetIsOneCommit with its type name as the call's argument, or
// setIsOneCommitNotPerformable says why no set can be measured. A server that has SetAttributes only by
// embedding forwards to the one it embeds, which is held itself.
func TestEverySetterIsHeldToOneCommit(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "cluster")
	setters := setters(t, root)
	held, problems, err := measured(root) // "dir\x00*pkg.Type" of every SetIsOneCommit call
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	// The floor is a sanity check of the scan: 49 since the media servers
	// take SetAttributes from the embedded server (issue #768).
	if len(setters) < 45 {
		t.Fatalf("the scan found %d setters: it broke", len(setters))
	}
	for name, dir := range setters {
		held := held[dir+"\x00"+name]
		_, exempt := setIsOneCommitNotPerformable[name]
		switch {
		case held && exempt:
			t.Errorf("%s is measured and listed in setIsOneCommitNotPerformable: remove the entry", name)
		case !held && !exempt:
			t.Errorf("%s (%s): no test calls paritytest.SetIsOneCommit for it", name, dir)
		}
	}
	for name := range setIsOneCommitNotPerformable {
		if _, ok := setters[name]; !ok {
			t.Errorf("%s is listed in setIsOneCommitNotPerformable and declares no SetAttributes", name)
		}
	}
}

// TestSetterScanReadsTheSignature: the scan finds a SetAttributes by its
// name and signature, whatever its parameter is called, and leaves out a
// function or a method of another signature.
func TestSetterScanReadsTheSignature(t *testing.T) {
	t.Parallel()
	src := `package p
func (s *A) SetAttributes(ctx context.Context, p specserver.Patch) error { return nil }
func (B) SetAttributes(context.Context, Patch) error { return nil }
func (s *G[T]) SetAttributes(_ context.Context, x specserver.Patch) error { return nil }
func (s *C) SetAttributes(ctx context.Context, p specserver.Patch) {}
func (s *D) SetAttributes(ctx context.Context, v map[datatype.AttributeID]any) error { return nil }
func (s *E) SetAttributes(ctx int, p specserver.Patch) error { return nil }
func (s *H) SetAttributes(p specserver.Patch) error { return nil }
func (s *F) Set(ctx context.Context, p specserver.Patch) error { return nil }
func SetAttributes(ctx context.Context, p specserver.Patch) error { return nil }
`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range f.Decls {
		if recv, ok := setterRecv(d); ok {
			got = append(got, recv)
		}
	}
	if strings.Join(got, ",") != "A,B,G" {
		t.Errorf("the scan found %v, want A, B and G", got)
	}
}

// TestMeasuredBindsTheCallsArgument: a type name counts as measured only
// as the literal argument of a SetIsOneCommit call in that directory; the
// same string elsewhere in the test, or a call that passes a variable,
// binds nothing, and the variable is a problem.
func TestMeasuredBindsTheCallsArgument(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(dir, src string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, dir), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "x_test.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a", `package a
var _ = "*a.Named"
func f() { paritytest.SetIsOneCommit(t, "*a.Held", srv, nil) }
`)
	write("b", `package b
func f() { paritytest.SetIsOneCommit(t, c.name, srv, nil) }
`)
	got, problems, err := measured(root)
	if err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(root, "a")
	if !got[a+"\x00*a.Held"] || got[a+"\x00*a.Named"] || len(got) != 1 {
		t.Errorf("measured %v, want *a.Held in a alone", got)
	}
	if len(problems) != 1 || !strings.Contains(problems[0], "string literal") {
		t.Errorf("problems %v, want the variable name of b", problems)
	}
}
