// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package versioncheck guards ADR 0039: the Matter version a host names is
// resolved to a profile once, and the code below reads values from the
// profile. It never asks which version it is, nor whether a revision is this
// or that one — such a branch is a second place that knows a version, and a
// new version is then no longer one entry in the table.
//
// The rule runs on the type-checked tree (go/packages) over the module's
// non-test Go files outside script/. Judged are:
//
//   - a comparison, a switch and a call of slices.Contains, slices.Index or
//     cmp.Compare with an operand that is a version: a value of
//     surface.Version, schema.Level or datatype.InteractionModelRevision, a
//     result of a schema.VersionProfile method, or a field, variable or
//     method named SpecificationVersion, DataModelRevision or
//     InteractionModelRevision;
//   - a call of schema.LevelSet.Has.
//
// A comparison with "", 0 or nil asks whether a value is there and is not
// judged. The packages schema and surface are the resolution and are not
// judged either. What is left is an entry of [exceptions] — "path: function"
// with its count and its reason: the peer's version, which only the peer
// decides, and the few rules that are about two revisions. The list may only
// shrink: a new comparison fails, and so does an entry whose comparisons are
// gone or fewer.
package versioncheck

import (
	"fmt"
	"go/ast"
	"go/constant"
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

// exception is a function that compares versions: how many comparisons, and
// why it may.
type exception struct {
	comparisons int
	reason      string
}

// exceptions are the comparisons outside the profile's resolution, keyed
// "path: function". The list may only shrink.
var exceptions = map[string]exception{
	"bridge/bridge_lifecycle.go: Bridge.foreignVersion":                     {1, "whether an endpoint has the bridge's own profile: an identity, no order and no particular version"},
	"client/interaction/invoke_batcher.go: batchable":                       {1, "whether a command names the revision its batch goes out with: two revisions of ours, no version"},
	"client/peer/transport.go: Peer.ResolveTransports":                      {1, "the peer's SpecificationVersion: a peer below 1.5 is not spoken to over TCP"},
	"client/peer/transport.go: Peer.tcpDenied":                              {1, "the peer's SpecificationVersion: a peer from 1.5 on that names no transport has no TCP"},
	"controller/client/properties.go: intervalBounds":                       {1, "the peer's SpecificationVersion: the subscription bounds of a node below 1.3"},
	"im/client.go: RequestFlagsForSending":                                  {1, "the sender's rule for the false request flags, stated in revisions of both sides (ADR 0039 decision 5)"},
	"node/tls.go: Config.tlsLevelErrors":                                    {1, "the policies' level, refused early for two clusters the root cannot withhold"},
	"secure/sessionparams/sessionparams.go: Parameters.EffectiveTransports": {1, "the peer's SpecificationVersion: the transports of a peer below 1.5 are not taken"},
}

// resolution are the packages that turn a version into its profile and a
// level into the elements it has.
var resolution = map[string]bool{modulePath + "/schema": true, modulePath + "/surface": true}

// versionTypes are the types a version or a revision has.
var versionTypes = map[string]bool{
	modulePath + "/surface.Version":                   true,
	modulePath + "/schema.Level":                      true,
	modulePath + "/schema.VersionProfile":             true,
	modulePath + "/datatype.InteractionModelRevision": true,
}

// versionNames are the names a revision travels under as a plain number.
var versionNames = map[string]bool{"SpecificationVersion": true, "DataModelRevision": true, "InteractionModelRevision": true}

// comparers are the functions that compare their arguments.
var comparers = map[string]bool{"slices.Contains": true, "slices.Index": true, "cmp.Compare": true}

// load type-checks the packages patterns name, from the module root.
func load(t *testing.T, patterns ...string) []*packages.Package {
	t.Helper()
	skipTypeCheckUnderRace(t)
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  repoRoot,
		Fset: token.NewFileSet(),
	}, patterns...)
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

// typeName is t's path and name, a pointer's element included; "" for a type
// without one.
func typeName(t types.Type) string {
	if t == nil {
		return ""
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	return n.Obj().Pkg().Path() + "." + n.Obj().Name()
}

// isVersion reports whether x is a version or a revision: by its type, by
// the VersionProfile method it calls, or by the name it travels under. A
// conversion, a dereference and a parenthesis hide nothing.
func isVersion(info *types.Info, x ast.Expr) bool {
	x = ast.Unparen(x)
	if versionTypes[typeName(info.TypeOf(x))] {
		return true
	}
	switch e := x.(type) {
	case *ast.StarExpr:
		return isVersion(info, e.X)
	case *ast.Ident:
		return versionNames[e.Name]
	case *ast.SelectorExpr:
		return versionNames[e.Sel.Name]
	case *ast.CallExpr:
		if tv, ok := info.Types[e.Fun]; ok && tv.IsType() && len(e.Args) == 1 {
			return isVersion(info, e.Args[0])
		}
		if sel, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok {
			return versionNames[sel.Sel.Name] || typeName(info.TypeOf(sel.X)) == modulePath+"/schema.VersionProfile"
		}
	}
	return false
}

// isAbsence reports whether x is "", 0 or nil: a comparison with it asks
// whether a value is there.
func isAbsence(info *types.Info, x ast.Expr) bool {
	tv := info.Types[x]
	if tv.IsNil() {
		return true
	}
	if tv.Value == nil {
		return false
	}
	switch tv.Value.Kind() {
	case constant.String:
		return constant.StringVal(tv.Value) == ""
	case constant.Int:
		return constant.Sign(tv.Value) == 0
	default:
		return false
	}
}

// comparesVersion reports whether n decides by a version.
func comparesVersion(info *types.Info, n ast.Node) bool {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		switch n.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return (isVersion(info, n.X) || isVersion(info, n.Y)) && !isAbsence(info, n.X) && !isAbsence(info, n.Y)
		default:
			return false
		}
	case *ast.SwitchStmt:
		return n.Tag != nil && isVersion(info, n.Tag)
	case *ast.CallExpr:
		sel, ok := ast.Unparen(n.Fun).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if sel.Sel.Name == "Has" && typeName(info.TypeOf(sel.X)) == modulePath+"/schema.LevelSet" {
			return true
		}
		f, ok := info.Uses[sel.Sel].(*types.Func)
		if !ok || f.Pkg() == nil || !comparers[f.Pkg().Path()+"."+f.Name()] {
			return false
		}
		return slices.ContainsFunc(n.Args, func(a ast.Expr) bool { return isVersion(info, a) })
	}
	return false
}

// funcName is the exception key's function part: "Recv.Name", "Name", or
// "<package>" outside a function.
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
	if ix, ok := rt.(*ast.IndexExpr); ok {
		rt = ix.X
	}
	if id, ok := rt.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}

// scan returns, keyed "path: function", how many comparisons of a version
// the packages hold, and their positions.
func scan(pkgs []*packages.Package, root string) (found map[string]int, where []string) {
	found = map[string]int{}
	for _, p := range pkgs {
		for _, f := range p.Syntax {
			file := p.Fset.Position(f.Pos()).Filename
			rel, err := filepath.Rel(root, file)
			if err != nil || strings.HasSuffix(file, "_test.go") {
				continue
			}
			rel = filepath.ToSlash(rel)
			for _, d := range f.Decls {
				fn, _ := d.(*ast.FuncDecl)
				ast.Inspect(d, func(n ast.Node) bool {
					if n != nil && comparesVersion(p.TypesInfo, n) {
						found[rel+": "+funcName(fn)]++
						where = append(where, fmt.Sprintf("%s:%d in %s", rel, p.Fset.Position(n.Pos()).Line, funcName(fn)))
					}
					return true
				})
			}
		}
	}
	slices.Sort(where)
	return found, where
}

// TestVersionsAreResolvedOnce: no code outside the profile's resolution
// decides by a version, or it is an exception with its reason.
func TestVersionsAreResolvedOnce(t *testing.T) {
	var judged []*packages.Package
	for _, p := range load(t, "./...") {
		rel := strings.TrimPrefix(strings.TrimPrefix(p.PkgPath, modulePath), "/")
		if top, _, _ := strings.Cut(rel, "/"); top == "script" || resolution[p.PkgPath] {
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
			t.Errorf("%s: %d comparison(s) of a Matter version or revision: read the value from the version's profile (schema.VersionProfile, ADR 0039), or add an exception with its reason", key, found[key])
		case found[key] > ex.comparisons:
			t.Errorf("%s: %d comparisons, the exception allows %d", key, found[key], ex.comparisons)
		case found[key] < ex.comparisons:
			t.Errorf("%s: %d comparisons, the exception still allows %d: lower it", key, found[key], ex.comparisons)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(exceptions)) {
		if _, ok := found[key]; !ok {
			t.Errorf("exception %q: no such comparison left; remove the entry", key)
		}
		if strings.TrimSpace(exceptions[key].reason) == "" {
			t.Errorf("exception %q: no reason", key)
		}
	}
	if t.Failed() {
		t.Logf("comparisons:\n%s", strings.Join(where, "\n"))
	}
}

// TestTheGuardSeesAComparison holds the rule to testdata/fixture: every
// compares… function is flagged once, the reads… ones are not.
func TestTheGuardSeesAComparison(t *testing.T) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	found, where := scan(load(t, "./script/versioncheck/testdata/fixture"), root)
	const file = "script/versioncheck/testdata/fixture/fixture.go: "
	names := []string{"Constant", "Contained", "Converted", "Level", "LevelSet", "Peer", "Profile", "Revision", "Switched"}
	want := make([]string, 0, len(names))
	for _, n := range names {
		want = append(want, file+"compares"+n)
	}
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
		t.Errorf("flagged %v, want %v:\n%s", got, want, strings.Join(where, "\n"))
	}
	for _, k := range want {
		if found[k] != 1 {
			t.Errorf("%s: %d comparisons, want 1", k, found[k])
		}
	}
}

// skipTypeCheckUnderRace skips a test that type-checks the tree in a -race
// build, for the race inside go/types that script/loggercheck names at its
// function of the same name; the script guards run without -race.
func skipTypeCheckUnderRace(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("the race detector reports go/types' own race between concurrent checkers (golang/go#81122); the guard runs without -race")
	}
}
