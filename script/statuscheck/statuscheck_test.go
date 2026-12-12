// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package statuscheck guards ADR 0026 principle 8: a server spells its
// wire status through cluster/spec's one typed status error, and wraps
// the error it reports with %w.
//
// Two rules, both on the type-checked tree (go/packages, test files
// excepted):
//
//   - No named type under cluster/ outside cluster/spec — a function's
//     local type included — has a MatterStatusCode method in its method
//     set: spec.StatusError (spec.Errorf, spec.ClusterErrorf) is the one
//     status type, im's own the protocol layer's (review finding #119;
//     the 52 private types it found were folded into spec.Errorf on
//     2026-12-09). The rule starts without exceptions.
//   - No call of spec.Errorf or spec.ClusterErrorf anywhere in the module
//     formats an operand of type error with %v or %s: the chain breaks
//     there and errors.Is no longer reaches the cause; %w keeps it.
//   - Exactly one named type in the module carries the Interaction Model
//     status codes: contract.Status (review finding #31, WC-31). A type
//     counts when its underlying type is uint8 and its package declares
//     constants of it with the values 0x81 (UNSUPPORTED_COMMAND) and 0x87
//     (CONSTRAINT_ERROR), Matter Core §8.10.1 — no cluster-specific
//     status enum spells both.
//
// The format rule reads the constant format string and pairs each verb
// with its operand; a call with a non-constant format, an argument
// index ([n]) or a spread argument list is not judged (vet's printf check
// holds those).
package statuscheck

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// repoRoot is the module root, two levels above this package.
const repoRoot = "../.."

// specPath is the import path of the package that owns the status type.
const specPath = "thingfabric.dev/go-fabric/cluster/spec"

// formatArg is the index of the format argument of each checked function
// of cluster/spec.
var formatArg = map[string]int{"Errorf": 1, "ClusterErrorf": 2}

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

// statusTypes returns, as "pkg.Type file:line", every named type of a
// package inScope accepts whose method set (by pointer) has
// MatterStatusCode.
func statusTypes(pkgs []*packages.Package, inScope func(pkgPath string) bool) []string {
	var out []string
	for _, p := range pkgs {
		if !inScope(p.PkgPath) {
			continue
		}
		for id, obj := range p.TypesInfo.Defs {
			tn, ok := obj.(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			ms := types.NewMethodSet(types.NewPointer(tn.Type()))
			if ms.Lookup(nil, "MatterStatusCode") == nil && ms.Lookup(tn.Pkg(), "MatterStatusCode") == nil {
				continue
			}
			pos := p.Fset.Position(id.Pos())
			out = append(out, fmt.Sprintf("%s.%s %s:%d", p.PkgPath, tn.Name(), pos.Filename, pos.Line))
		}
	}
	slices.Sort(out)
	return out
}

// errorIface is the predeclared error interface.
var errorIface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// lossyFormats returns, as "file:line verb", every call of spec.Errorf or
// spec.ClusterErrorf in pkgs that formats an error operand with %v or %s.
func lossyFormats(pkgs []*packages.Package) []string {
	var out []string
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || call.Ellipsis.IsValid() {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				fn, ok := p.TypesInfo.Uses[sel.Sel].(*types.Func)
				if !ok || fn.Pkg() == nil || fn.Pkg().Path() != specPath {
					return true
				}
				idx, ok := formatArg[fn.Name()]
				if !ok || len(call.Args) <= idx {
					return true
				}
				tv := p.TypesInfo.Types[call.Args[idx]]
				if tv.Value == nil || tv.Value.Kind() != constant.String {
					return true
				}
				verbs, ok := formatVerbs(constant.StringVal(tv.Value))
				if !ok {
					return true
				}
				args := call.Args[idx+1:]
				for i, v := range verbs {
					if i >= len(args) || (v != 'v' && v != 's') {
						continue
					}
					at := p.TypesInfo.TypeOf(args[i])
					if at != nil && types.Implements(at, errorIface) {
						pos := p.Fset.Position(args[i].Pos())
						out = append(out, fmt.Sprintf("%s:%d %%%c of an error in %s.%s", pos.Filename, pos.Line, v, fn.Pkg().Name(), fn.Name()))
					}
				}
				return true
			})
		}
	}
	return out
}

// formatVerbs returns the verb of each operand format consumes, in
// order; a '*' width or precision consumes an operand of its own (verb
// '*'). It reports false for a format with an explicit argument index.
func formatVerbs(format string) ([]rune, bool) {
	var verbs []rune
	rs := []rune(format)
	for i := 0; i < len(rs); i++ {
		if rs[i] != '%' {
			continue
		}
		i++
		for i < len(rs) && strings.ContainsRune("+-# 0123456789.*[]", rs[i]) {
			switch rs[i] {
			case '[':
				return nil, false
			case '*':
				verbs = append(verbs, '*')
			}
			i++
		}
		if i < len(rs) && rs[i] != '%' {
			verbs = append(verbs, rs[i])
		}
	}
	return verbs, true
}

// imStatusPath is the one home of the IM status code type.
const imStatusPath = "thingfabric.dev/go-fabric/contract.Status"

// imStatusTypes returns, as "pkg.Type", every named type of pkgs whose
// underlying type is uint8 and of which the type's package declares
// constants with the IM status values 0x81 and 0x87.
func imStatusTypes(pkgs []*packages.Package) []string {
	var out []string
	for _, p := range pkgs {
		scope := p.Types.Scope()
		seen := map[*types.TypeName]map[uint64]bool{}
		for _, name := range scope.Names() {
			c, ok := scope.Lookup(name).(*types.Const)
			if !ok {
				continue
			}
			named, ok := c.Type().(*types.Named)
			if !ok || named.Obj().Pkg() != p.Types {
				continue
			}
			if b, ok := named.Underlying().(*types.Basic); !ok || b.Kind() != types.Uint8 {
				continue
			}
			v, ok := constant.Uint64Val(c.Val())
			if !ok {
				continue
			}
			if seen[named.Obj()] == nil {
				seen[named.Obj()] = map[uint64]bool{}
			}
			seen[named.Obj()][v] = true
		}
		for tn, vals := range seen {
			if vals[0x81] && vals[0x87] {
				out = append(out, p.PkgPath+"."+tn.Name())
			}
		}
	}
	slices.Sort(out)
	return out
}

// generatedStatusEnums are the cluster definitions script/clustergen
// generates with a Status enum of their own, because a command field of
// the cluster is typed with the schema's Status datatype
// (cluster/spec/<name>/definition_gen.go). They are generated, not a
// hand-written second home; folding them into contract.Status is a
// generator change outside WC-31. The list is exact both ways: a new
// generated copy and one that is gone both fail.
var generatedStatusEnums = []string{
	"thingfabric.dev/go-fabric/cluster/spec/commissionercontrol.Status",
	"thingfabric.dev/go-fabric/cluster/spec/doorlock.Status",
	"thingfabric.dev/go-fabric/cluster/spec/groups.Status",
	"thingfabric.dev/go-fabric/cluster/spec/jointfabricdatastore.Status",
	"thingfabric.dev/go-fabric/cluster/spec/scenesmanagement.Status",
	"thingfabric.dev/go-fabric/cluster/spec/thermostat.Status",
}

// TestOneIMStatusType: contract.Status is the module's one hand-written
// type for the Interaction Model status codes (WC-31); a second one —
// im.StatusCode was one until review wave C — fails here.
func TestOneIMStatusType(t *testing.T) {
	t.Parallel()
	pkgs := load(t, repoRoot, "./...")
	want := slices.Sorted(slices.Values(append([]string{imStatusPath}, generatedStatusEnums...)))
	if got := imStatusTypes(pkgs); !slices.Equal(got, want) {
		t.Errorf("IM status types %v, want exactly %v: spell an IM status as contract.Status", got, want)
	}
}

// TestTheGuardSeesASecondIMStatusType holds the IM status rule to the
// fixture, which declares a second status code type (secondStatus) and a
// uint8 enum that spells only one of the two values (notStatus).
func TestTheGuardSeesASecondIMStatusType(t *testing.T) {
	t.Parallel()
	pkgs := load(t, repoRoot, "./script/statuscheck/testdata/cluster/fixture")
	const want = "thingfabric.dev/go-fabric/script/statuscheck/testdata/cluster/fixture.secondStatus"
	if got := imStatusTypes(pkgs); !slices.Equal(got, []string{want}) {
		t.Errorf("IM status types %v, want [%s]", got, want)
	}
}

// underCluster is the scope of the type rule: cluster/ outside
// cluster/spec (whose spectest is the conformance kit's double).
func underCluster(pkgPath string) bool {
	const cluster = "thingfabric.dev/go-fabric/cluster/"
	return strings.HasPrefix(pkgPath, cluster) && pkgPath != specPath && !strings.HasPrefix(pkgPath, specPath+"/")
}

// TestOneStatusType: no type under cluster/ but cluster/spec carries a
// status of its own, and no spec.Errorf breaks the error chain.
func TestOneStatusType(t *testing.T) {
	t.Parallel()
	pkgs := load(t, repoRoot, "./...")
	inCluster := 0
	for _, p := range pkgs {
		if underCluster(p.PkgPath) {
			inCluster++
		}
	}
	if inCluster < 30 {
		t.Fatalf("%d packages under cluster/: the load broke", inCluster)
	}
	for _, v := range statusTypes(pkgs, underCluster) {
		t.Errorf("%s implements MatterStatusCode: spell the status with spec.Errorf or spec.ClusterErrorf (ADR 0026 principle 8)", v)
	}
	for _, v := range lossyFormats(pkgs) {
		t.Errorf("%s: wrap it with %%w", v)
	}
}

// TestTheGuardSeesASecondStatusType holds both rules to the fixture under
// testdata/cluster/fixture: a private status type, a function-local one
// and one that embeds spec.StatusError are flagged, a plain error type is
// not; %v and %s of an error are flagged, %w and %v of a non-error are
// not.
func TestTheGuardSeesASecondStatusType(t *testing.T) {
	t.Parallel()
	pkgs := load(t, repoRoot, "./script/statuscheck/testdata/cluster/fixture")
	const fixture = "thingfabric.dev/go-fabric/script/statuscheck/testdata/cluster/fixture"
	got := statusTypes(pkgs, func(p string) bool { return p == fixture })
	names := make([]string, 0, len(got))
	for _, v := range got {
		key, _, _ := strings.Cut(v, " ")
		names = append(names, strings.TrimPrefix(key, fixture+"."))
	}
	if want := []string{"embedded", "local", "private"}; !slices.Equal(names, want) {
		t.Errorf("status types %v, want %v:\n%s", names, want, strings.Join(got, "\n"))
	}
	lossy := lossyFormats(pkgs)
	verbs := make([]string, 0, len(lossy))
	for _, v := range lossy {
		_, rest, _ := strings.Cut(v, " ")
		verbs = append(verbs, rest)
	}
	want := []string{"%v of an error in spec.Errorf", "%s of an error in spec.ClusterErrorf"}
	if !slices.Equal(verbs, want) {
		t.Errorf("lossy formats %v, want %v:\n%s", verbs, want, strings.Join(lossy, "\n"))
	}
}

// TestFormatVerbs pairs verbs with operands as fmt does.
func TestFormatVerbs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"a %v b %w", "vw", true},
		{"100%% %d", "d", true},
		{"%*d %-8.3s", "*ds", true},
		{"%[1]v", "", false},
	} {
		got, ok := formatVerbs(tc.in)
		if string(got) != tc.want || ok != tc.ok {
			t.Errorf("formatVerbs(%q) = %q, %v; want %q, %v", tc.in, string(got), ok, tc.want, tc.ok)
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
