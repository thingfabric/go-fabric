// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package paritytest_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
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

// setters is every SetAttributes(map[uint32]any) error method declared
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

// setterRecv is the receiver type name of decl when it is a method
// SetAttributes(map[uint32]any) error.
func setterRecv(decl ast.Decl) (string, bool) {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Name.Name != "SetAttributes" {
		return "", false
	}
	params, results := fn.Type.Params.List, fn.Type.Results
	if len(params) != 1 || len(params[0].Names) > 1 || results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return "", false
	}
	m, ok := params[0].Type.(*ast.MapType)
	if !ok || !isIdent(m.Key, "uint32") || (!isIdent(m.Value, "any") && !isEmptyInterface(m.Value)) || !isIdent(results.List[0].Type, "error") {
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

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func isEmptyInterface(e ast.Expr) bool {
	it, ok := e.(*ast.InterfaceType)
	return ok && len(it.Methods.List) == 0
}

// TestEverySetterIsHeldToOneCommit holds every cluster server under
// cluster/ that declares SetAttributes (specserver.AttributeSetter) to
// the one-commit guard (F-db91886c-10): a test of its package calls
// SetIsOneCommit and names its type, or setIsOneCommitNotPerformable says
// why no set can be measured. A server that has SetAttributes only by
// embedding forwards to the one it embeds, which is held itself.
func TestEverySetterIsHeldToOneCommit(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "cluster")
	setters := setters(t, root)
	tests := map[string]string{} // dir → the concatenated test sources
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tests[filepath.Dir(path)] += string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(setters) < 50 {
		t.Fatalf("the scan found %d setters: it broke", len(setters))
	}
	for name, dir := range setters {
		// The name is SetIsOneCommit's argument, written in the call or in
		// a table the call walks; SetIsOneCommit holds it to the server's
		// type at run time.
		held := strings.Contains(tests[dir], "paritytest.SetIsOneCommit(") && strings.Contains(tests[dir], `"`+name+`"`)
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
func (s *A) SetAttributes(v map[uint32]any) error { return nil }
func (B) SetAttributes(map[uint32]interface{}) error { return nil }
func (s *G[T]) SetAttributes(x map[uint32]any) error { return nil }
func (s *C) SetAttributes(v map[uint32]any) {}
func (s *D) SetAttributes(v map[uint16]any) error { return nil }
func (s *E) SetAttributes(ctx int, v map[uint32]any) error { return nil }
func (s *F) Set(v map[uint32]any) error { return nil }
func SetAttributes(v map[uint32]any) error { return nil }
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
