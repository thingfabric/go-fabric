// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package quiescecheck guards that a cluster server type which runs
// timers can stop them (review II, R2-P1-clu-02, guard G5; per receiver
// type since R2-P6-test-1508).
//
// A server that leaves the topology — a reassembly that drops its
// endpoint, the bridge's Stop — is told so through
// contract.Lifecycle.MatterClose, which ends its timers and its background work, so
// none outlives the bridge's use of the server (contract/matter.go). A type
// under cluster/ that runs a timer and declares no MatterClose has no
// way to be told; its timers run on after the server is gone.
//
// The rule is per named type and syntactic. A type runs a timer when
//
//   - one of its methods (a function literal inside one included) calls a
//     method named AfterFunc, NewTimer or NewTicker, or time.After,
//     time.Tick, time.Sleep, context.WithTimeout or context.WithDeadline;
//   - or it embeds a type under cluster/ that runs a timer, or holds as
//     a field a value of one that runs a timer and has no MatterClose:
//     a helper such as cluster.Quieter or transition.Engine makes its
//     holder a timer user, in whichever package the helper lives. A held
//     type with a MatterClose of its own (a back reference to a server,
//     a sub-server) is not followed: whether the holder forwards to it is
//     not a syntactic question.
//
// A type has MatterClose when it declares one or embeds a type that has
// one. A function without a receiver that runs a timer is held to the
// package: some type of the package must have MatterClose. The check
// sees a timer and a MatterClose, not whether the MatterClose stops
// that timer, nor whether a timer outlives Stop at all — a timer every
// path stops by itself needs no quiesce. Such a type is an entry of
// [exceptions] with its reason. The list is exact: a new type with timers
// and no MatterClose fails, and so does an entry that no longer needs
// one.
//
// A second rule holds over the whole module (decision A35): a cluster
// server (a type with MatterDescribe) that wraps another — holds it by a
// named field, a contract.ClusterServer or a server type with MatterClose
// — has a MatterClose of its own, since the bridge finds a lifecycle by a
// type assertion on the server it mounts. Embedding promotes the inner
// server's methods and passes. The exceptions are [wrapperExceptions].
package quiescecheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// repoRoot is the module root, two levels above this package.
const repoRoot = "../.."

// modulePath is the import path of the module root.
const modulePath = "thingfabric.dev/go-fabric/"

// exceptions are the types under cluster/ that run timers and have no
// MatterClose, keyed "dir.Type" ("dir.(func)" for a package's functions
// without a receiver), with the reason each may. The helper types arm the
// timer for a holder, which the rule holds instead; the others are what
// the per-type rule found on 2026-11-16 (R2-P6-test-1508) in the units
// that own them, each a finding to fix or to record there — the reason
// says what the timer is, not that it is safe.
var exceptions = map[string]string{
	"cluster/energy.heldTimer": "a timer of DeviceEnergyManagementServer, whose MatterClose holds both it has",
	// Helpers: each arms the timer of the type that holds it, which the
	// rule holds instead.
	"cluster.Quieter":                 "helper: the throttle of a quieter attribute; its holder quiesces it (Quieter.Stop)",
	"cluster/transition.Engine":       "helper: the transition step timer; its holder quiesces it",
	"cluster/transition.Command":      "helper: one command's scope over its Engine, whose holder quiesces it",
	"cluster/specserver.quietAttr":    "helper: holds a quieter attribute's Quieter; specserver.Server.MatterClose stops each (quiet.go)",
	"cluster/thermo.atomicWriteState": "helper: an open atomic write's timeout timer; ThermostatServer.MatterClose closes every one (s.atomic.closeAll)",
	"cluster/core.otaIdleTimer":       "helper: the OTA requestor's BDX idle timer, held by otaHTTPSWriter",
	"cluster/core.otaHTTPSWriter":     "holds otaIdleTimer: the OTA download's idle timeout",
	// Found by the per-type rule (R2-P6-test-1508) and not read here for
	// whether the timer outlives the server: each is its owner unit's.
	"cluster/core.GeneralCommissioning":       "general_commissioning.go: the fail-safe watch timer (unit coresys)",
	"cluster/core.OTASoftwareUpdateRequestor": "ota_requestor_query.go: the query timer and the update delay (unit coresys)",
	"cluster/core.netcommCore":                "the deadline of one ConnectNetwork's driver call, a context the command cancels when it returns",
	"cluster/core.ThreadNetworkCommissioning": "the deadline of one ConnectNetwork's attach, a context the command cancels when it returns",
	"cluster/core.WiFiNetworkCommissioning":   "network_commissioning_wifi.go: the rejoin timer, the disconnect and the connect / scan deadlines (unit coresec)",
	"cluster/levelcontrol.NativeSource":       "native.go: the ramp deadline of the host's native transition (unit applight)",
	"cluster/levelcontrol.nativeDriven":       "holds NativeSource (unit applight)",
}

// timerMethods are the method names that arm a timer, on any receiver
// (time, a clock.Clock).
var timerMethods = map[string]bool{"AfterFunc": true, "NewTimer": true, "NewTicker": true}

// timerFuncs are the package functions that wait on the wall clock, by
// import path.
var timerFuncs = map[string]map[string]bool{
	"time":    {"After": true, "Tick": true, "Sleep": true},
	"context": {"WithTimeout": true, "WithDeadline": true},
}

// typeFacts is what the walk finds about one named type.
type typeFacts struct {
	timers  []string // file:line of each timer the type's methods arm
	quiesce bool     // declares MatterClose
	serves  bool     // declares MatterDescribe: a cluster server
	holds   []string // "dir.Type" keys of its field types under the walked tree
	embeds  []string // "dir.Type" keys of its embedded types under the walked tree
}

// analyze walks the Go files under root (test files and testdata
// excepted) and returns the facts per "dir.Type", dir relative to base;
// an import path with the prefix modPrefix names the directory after it.
func analyze(base, root, modPrefix string) (map[string]*typeFacts, error) {
	types := map[string]*typeFacts{}
	get := func(key string) *typeFacts {
		f := types[key]
		if f == nil {
			f = &typeFacts{}
			types[key] = f
		}
		return f
	}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, filepath.Dir(p))
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(rel)
		imports := map[string]string{} // local name → import path
		for _, im := range f.Imports {
			path, _ := strconv.Unquote(im.Path.Value)
			name := path[strings.LastIndex(path, "/")+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			imports[name] = path
		}
		// typeKey resolves a field or receiver type to its "dir.Type"; ""
		// for a type outside the walked tree.
		var typeKey func(e ast.Expr) string
		typeKey = func(e ast.Expr) string {
			switch x := e.(type) {
			case *ast.StarExpr:
				return typeKey(x.X)
			case *ast.IndexExpr:
				return typeKey(x.X)
			case *ast.IndexListExpr:
				return typeKey(x.X)
			case *ast.Ident:
				return dir + "." + x.Name
			case *ast.SelectorExpr:
				pkg, ok := x.X.(*ast.Ident)
				if !ok {
					return ""
				}
				path, ok := imports[pkg.Name]
				if !ok || !strings.HasPrefix(path, modPrefix) {
					return ""
				}
				return strings.TrimPrefix(path, modPrefix) + "." + x.Sel.Name
			}
			return ""
		}
		timersIn := func(n ast.Node) []string {
			var out []string
			ast.Inspect(n, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				hit := timerMethods[sel.Sel.Name]
				if pkg, ok := sel.X.(*ast.Ident); ok {
					switch path := imports[pkg.Name]; {
					case timerFuncs[path][sel.Sel.Name]:
						hit = true
					case path == "context":
						hit = false // context.AfterFunc runs on cancellation, not on a timer
					}
				}
				if hit {
					pos := fset.Position(call.Pos())
					out = append(out, filepath.Base(pos.Filename)+":"+strconv.Itoa(pos.Line))
				}
				return true
			})
			return out
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				key := dir + ".(func)"
				if d.Recv != nil && len(d.Recv.List) == 1 {
					key = typeKey(d.Recv.List[0].Type)
				}
				facts := get(key)
				if d.Recv != nil && d.Name.Name == "MatterClose" {
					facts.quiesce = true
				}
				if d.Recv != nil && d.Name.Name == "MatterDescribe" {
					facts.serves = true
				}
				// A clock adapter's AfterFunc that hands the call on is a
				// clock, not a timer user.
				if d.Body != nil && (d.Recv == nil || !timerMethods[d.Name.Name]) {
					facts.timers = append(facts.timers, timersIn(d.Body)...)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					facts := get(dir + "." + ts.Name.Name)
					for _, fld := range st.Fields.List {
						k := typeKey(fld.Type)
						if k == "" {
							continue
						}
						if len(fld.Names) == 0 {
							facts.embeds = append(facts.embeds, k)
						} else {
							facts.holds = append(facts.holds, k)
						}
					}
				}
			}
		}
		return nil
	})
	return types, err
}

// violations holds types to the rule of the package documentation,
// against the given exceptions.
func violations(types map[string]*typeFacts, exceptions map[string]string) []string {
	var runs, quiesces func(key string, seen map[string]bool) bool
	runs = func(key string, seen map[string]bool) bool {
		f := types[key]
		if f == nil || seen[key] {
			return false
		}
		seen[key] = true
		if len(f.timers) > 0 {
			return true
		}
		for _, k := range f.embeds {
			if runs(k, seen) {
				return true
			}
		}
		// A held value runs the holder's timer when it cannot be told
		// itself: a helper that runs one and has no MatterClose. A held
		// server with its own MatterClose — a back reference, or a
		// server the bridge quiesces itself — is not the holder's.
		for _, k := range f.holds {
			if runs(k, seen) && !quiesces(k, map[string]bool{}) {
				return true
			}
		}
		return false
	}
	quiesces = func(key string, seen map[string]bool) bool {
		f := types[key]
		if f == nil || seen[key] {
			return false
		}
		seen[key] = true
		if f.quiesce {
			return true
		}
		for _, k := range f.embeds {
			if quiesces(k, seen) {
				return true
			}
		}
		return false
	}
	pkgQuiesces := map[string]bool{}
	for key := range types {
		if quiesces(key, map[string]bool{}) {
			pkgQuiesces[key[:strings.LastIndex(key, ".")]] = true
		}
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range types {
			if !yield(k) {
				return
			}
		}
	})
	var out []string
	for _, key := range keys {
		f := types[key]
		var needs bool
		var via []string
		for _, k := range f.embeds {
			if runs(k, map[string]bool{}) {
				via = append(via, k)
			}
		}
		for _, k := range f.holds {
			if runs(k, map[string]bool{}) && !quiesces(k, map[string]bool{}) {
				via = append(via, k)
			}
		}
		if strings.HasSuffix(key, ".(func)") {
			needs = len(f.timers) > 0 && !pkgQuiesces[strings.TrimSuffix(key, ".(func)")]
		} else {
			needs = runs(key, map[string]bool{}) && !quiesces(key, map[string]bool{})
		}
		_, excepted := exceptions[key]
		switch {
		case needs && !excepted:
			what := strings.Join(f.timers, ", ")
			if what == "" {
				what = "through " + strings.Join(via, ", ")
			}
			out = append(out, fmt.Sprintf("%s runs timers (%s) and has no MatterClose: implement contract.Lifecycle so the timers end with the server, or add an exception with the reason none outlives it", key, what))
		case !needs && excepted:
			out = append(out, key+" is an exception but no longer needs one: delete the entry")
		}
	}
	for key := range exceptions {
		if _, ok := types[key]; !ok {
			out = append(out, fmt.Sprintf("exception %s names no type under the walked tree: delete the entry", key))
		}
	}
	slices.Sort(out)
	return out
}

// promoted reports whether key has the fact has, declared or promoted
// from a type it embeds.
func promoted(types map[string]*typeFacts, key string, has func(*typeFacts) bool, seen map[string]bool) bool {
	f := types[key]
	if f == nil || seen[key] {
		return false
	}
	seen[key] = true
	if has(f) {
		return true
	}
	for _, k := range f.embeds {
		if promoted(types, k, has, seen) {
			return true
		}
	}
	return false
}

// clusterServerKey is the "dir.Type" key of the contract's server
// interface: a field of that type holds a server whose lifecycle the
// holder cannot know syntactically.
const clusterServerKey = "contract.ClusterServer"

// wrapperExceptions are the cluster servers that hold another server by a
// named field and have no MatterClose, keyed "dir.Type", with the reason
// the held server's lifecycle is not theirs to forward.
var wrapperExceptions = map[string]string{
	"cluster/core.Groupcast": "holds the root's GroupKeyManagement server (Config.GroupKeyManagement), a sibling the bridge mounts and closes itself, not a wrapped one",
}

// wrapperViolations holds the wrapper rule (review W4/B6, Fable L2,
// decision A35): the bridge finds a server's lifecycle by a type
// assertion on the server it mounts (bridge/bridge.go reconcileServer),
// so a cluster server that wraps another — holds it by a named field, a
// contract.ClusterServer or a server type with MatterClose — and has no
// MatterClose of its own hides the inner one's: its timers run on after
// the wrapper left the topology. Embedding promotes the methods and is not
// flagged. Such a wrapper forwards contract.Lifecycle, or is an entry of
// exceptions with the reason it need not; the list is exact.
func wrapperViolations(types map[string]*typeFacts, exceptions map[string]string) []string {
	serves := func(f *typeFacts) bool { return f.serves }
	closes := func(f *typeFacts) bool { return f.quiesce }
	var out []string
	for _, key := range slices.Sorted(maps.Keys(types)) {
		if !promoted(types, key, serves, map[string]bool{}) || promoted(types, key, closes, map[string]bool{}) {
			if _, excepted := exceptions[key]; excepted {
				out = append(out, key+" is a wrapper exception but no longer needs one: delete the entry")
			}
			continue
		}
		var wrapped []string
		for _, k := range types[key].holds {
			if k == clusterServerKey || (promoted(types, k, serves, map[string]bool{}) && promoted(types, k, closes, map[string]bool{})) {
				wrapped = append(wrapped, k)
			}
		}
		_, excepted := exceptions[key]
		switch {
		case len(wrapped) > 0 && !excepted:
			out = append(out, fmt.Sprintf("%s wraps %s by a named field and has no MatterClose: forward contract.Lifecycle to it, embed it, or add a wrapper exception with the reason", key, strings.Join(slices.Compact(slices.Sorted(slices.Values(wrapped))), ", ")))
		case len(wrapped) == 0 && excepted:
			out = append(out, key+" is a wrapper exception but no longer needs one: delete the entry")
		}
	}
	for key := range exceptions {
		if _, ok := types[key]; !ok {
			out = append(out, fmt.Sprintf("wrapper exception %s names no type under the walked tree: delete the entry", key))
		}
	}
	slices.Sort(out)
	return out
}

// TestWrappersKeepTheLifecycle holds the wrapper rule over the module.
func TestWrappersKeepTheLifecycle(t *testing.T) {
	t.Parallel()
	types, err := analyze(repoRoot, repoRoot, modulePath)
	if err != nil {
		t.Fatal(err)
	}
	servers := 0
	for _, f := range types {
		if f.serves {
			servers++
		}
	}
	if servers < 50 {
		t.Fatalf("%d types with MatterDescribe in the module: the walk broke", servers)
	}
	for _, v := range wrapperViolations(types, wrapperExceptions) {
		t.Error(v)
	}
}

// TestTimerTypesQuiesce holds the rule of the package documentation over
// cluster/.
func TestTimerTypesQuiesce(t *testing.T) {
	t.Parallel()
	types, err := analyze(repoRoot, filepath.Join(repoRoot, "cluster"), modulePath)
	if err != nil {
		t.Fatal(err)
	}
	quiescers := 0
	for _, f := range types {
		if f.quiesce {
			quiescers++
		}
	}
	if len(types) < 100 || quiescers == 0 {
		t.Fatalf("%d types, %d with MatterClose under cluster/: the walk broke", len(types), quiescers)
	}
	for _, v := range violations(types, exceptions) {
		t.Error(v)
	}
}

// TestTheGuardSeesEachGap holds the guard to the gaps the per-package
// rule had (R2-P6-test-1508), on the fixture packages under testdata/: a
// second type of a package whose other type quiesces, a type holding a
// helper of another package that arms the timer, a goroutine waiting on
// time.After; and it does not flag a type whose MatterClose is promoted
// from an embedded one.
func TestTheGuardSeesEachGap(t *testing.T) {
	t.Parallel()
	types, err := analyze("testdata", filepath.Join("testdata", "gaps"), "fixture/")
	if err != nil {
		t.Fatal(err)
	}
	got := violations(types, map[string]string{"gaps/helper.Throttle": "helper"})
	want := []string{"gaps/holder.Server", "gaps/loop.Server", "gaps/twotypes.Second"}
	flagged := make([]string, 0, len(got))
	for _, v := range got {
		key, _, _ := strings.Cut(v, " ")
		flagged = append(flagged, key)
	}
	if !slices.Equal(flagged, want) {
		t.Errorf("flagged %v, want %v:\n%s", flagged, want, strings.Join(got, "\n"))
	}
}

// TestTheWrapperRuleSeesAHiddenLifecycle holds the wrapper rule to the
// fixture under testdata/gaps/wrapper: a server holding another by a named
// field without MatterClose is flagged; one that forwards MatterClose, one
// that embeds the inner server, and the inner server itself are not.
func TestTheWrapperRuleSeesAHiddenLifecycle(t *testing.T) {
	t.Parallel()
	types, err := analyze("testdata", filepath.Join("testdata", "gaps"), "fixture/")
	if err != nil {
		t.Fatal(err)
	}
	got := wrapperViolations(types, nil)
	flagged := make([]string, 0, len(got))
	for _, v := range got {
		key, _, _ := strings.Cut(v, " ")
		flagged = append(flagged, key)
	}
	if want := []string{"gaps/wrapper.Hiding"}; !slices.Equal(flagged, want) {
		t.Errorf("flagged %v, want %v:\n%s", flagged, want, strings.Join(got, "\n"))
	}
	if got := wrapperViolations(types, map[string]string{"gaps/wrapper.Forwarding": "stale"}); !slices.Contains(got, "gaps/wrapper.Forwarding is a wrapper exception but no longer needs one: delete the entry") {
		t.Errorf("a stale wrapper exception is not reported: %v", got)
	}
}
