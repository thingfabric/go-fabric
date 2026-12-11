// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package cluster_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// kitHooks are the generated server's hooks a server that embeds
// *specserver.Server puts its own state behind: every store and read the
// embedded server makes runs through them, the promoted Set,
// SetAttributesFrom, SetAttributesKept and a Tx's included — which a
// wrapper method that shadows one store path never sees.
var kitHooks = []string{"AroundStore", "Source", "Sink", "WriteRule", "OnAttributeChange", "SetBeforeWrite"}

// embedderHooks names, for every server under cluster/ that embeds
// *specserver.Server and has fields of its own, the kit hooks its file
// wires. The test reads the hooks from the file, so an entry cannot claim
// a hook the server does not wire.
var embedderHooks = map[string][]string{
	"core.Actions":                  {"Source"},
	"core.PowerSourceConfiguration": {"Source"},
	"core.WiFiNetworkDiagnostics":   {"Source"},
	"lock.DoorLockServer":           {"Sink", "Source"},
	"measurement.HeldBooleanState":  {"AroundStore"},
	"thermo.ThermostatUIServer":     {"AroundStore", "Sink"},
}

// embedderNoAttributeState are the embedders whose own fields hold no
// attribute value, with the reason: nothing a store could pass by.
var embedderNoAttributeState = map[string]string{
	"core.CommissionerControl":       "the approval flow (step, request, approvedAt) is no attribute; SupportedDeviceCategories is fixed",
	"core.OTAProvider":               "the cluster has no attribute of its own; the fields are the update manager, its store and its scope",
	"energy.CommodityMeteringServer": "mu serialises its setters; the server holds no value of its own",
}

// embedderStateOpen are the embedders that hold attribute state in a
// field of their own and wire no kit hook for it: a store through a
// promoted path of the embedded server — Set, SetAttributesFrom,
// SetAttributesKept, a Tx — passes their state by. They are the open
// rest of review #91's follow-up (plan-wave-c §3, reported by C-M); the
// list only shrinks.
var embedderStateOpen = map[string]string{
	"switchserver.Server":         "CurrentPosition and the press state are fields; SetAttributes is shadowed, the other store paths are not",
	"media.AppBasicServer":        mediaStateOpen,
	"media.AppLauncherServer":     mediaStateOpen,
	"media.OutputsServer":         mediaStateOpen,
	"media.ChannelsServer":        mediaStateOpen,
	"media.ContentControlServer":  mediaStateOpen,
	"media.ContentLauncherServer": mediaStateOpen,
	"media.InputsServer":          mediaStateOpen,
	"media.PlaybackServer":        mediaStateOpen,
	"media.TargetsServer":         mediaStateOpen,
	"media.WakeOnLanServer":       mediaStateOpen,
}

const mediaStateOpen = "stateful caches the committed state; SetAttributes refreshes it, the other store paths do not"

// embedder is one struct type that embeds *specserver.Server.
type embedder struct {
	fields bool     // a field besides the embedded server
	hooks  []string // the kit hooks its file wires, sorted
}

// TestEmbeddedServersHoldTheirStateThroughAKitHook holds the follow-up of
// review #91 (plan-wave-c §3): a server that embeds *specserver.Server
// and keeps state of its own keeps it behind a kit hook (the
// ThermostatUIServer's AroundStore is the example), not behind a wrapper
// method that a promoted store path passes by. Every such embedder under
// cluster/ is classified once: hooked, holding no attribute state, or
// open.
func TestEmbeddedServersHoldTheirStateThroughAKitHook(t *testing.T) {
	t.Parallel()
	found := embedders(t, ".")
	if len(found) == 0 {
		t.Fatal("no server embeds *specserver.Server: the scan reads nothing")
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		e := found[name]
		want, hooked := embedderHooks[name]
		_, exempt := embedderNoAttributeState[name]
		_, open := embedderStateOpen[name]
		switch {
		case !e.fields:
			if hooked || exempt || open {
				t.Errorf("%s has no field of its own: drop it from the tables", name)
			}
		case hooked:
			for _, h := range want {
				if !slices.Contains(e.hooks, h) {
					t.Errorf("%s: its file wires no %s (it wires %v)", name, h, e.hooks)
				}
			}
		case open && len(e.hooks) > 0:
			t.Errorf("%s now wires %v: move it from embedderStateOpen to embedderHooks", name, e.hooks)
		case !exempt && !open:
			t.Errorf("%s embeds *specserver.Server and has fields of its own but is in no table: put its state behind a kit hook (%v) or classify it", name, kitHooks)
		}
	}
	for _, table := range []map[string]string{embedderNoAttributeState, embedderStateOpen} {
		for name := range table {
			if _, ok := found[name]; !ok {
				t.Errorf("%s embeds *specserver.Server no longer: drop it from the tables", name)
			}
		}
	}
	for name := range embedderHooks {
		if _, ok := found[name]; !ok {
			t.Errorf("%s embeds *specserver.Server no longer: drop it from embedderHooks", name)
		}
	}
}

// embedders scans the non-test Go files under root for struct types that
// embed *specserver.Server, keyed "<package>.<Type>".
func embedders(t *testing.T, root string) map[string]embedder {
	t.Helper()
	out := map[string]embedder{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == filepath.Join(root, "spec") || path == filepath.Join(root, "specserver")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		var types []string
		fields := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || !embedsServer(st) {
				return true
			}
			types = append(types, ts.Name.Name)
			fields[ts.Name.Name] = len(st.Fields.List) > 1
			return true
		})
		if len(types) == 0 {
			return nil
		}
		hooks := fileHooks(f)
		for _, typ := range types {
			out[f.Name.Name+"."+typ] = embedder{fields: fields[typ], hooks: hooks}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// embedsServer reports whether st embeds *specserver.Server.
func embedsServer(st *ast.StructType) bool {
	for _, fl := range st.Fields.List {
		if len(fl.Names) != 0 {
			continue
		}
		star, ok := fl.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Server" {
			continue
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "specserver" {
			return true
		}
	}
	return false
}

// fileHooks is the kit hooks f wires: a key of a specserver.Config
// literal, an assignment to such a field, or a call of the server's
// OnAttributeChange or SetBeforeWrite.
func fileHooks(f *ast.File) []string {
	set := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			sel, ok := n.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Config" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "specserver" {
				return true
			}
			for _, elt := range n.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if key, ok := kv.Key.(*ast.Ident); ok && slices.Contains(kitHooks, key.Name) {
						set[key.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && slices.Contains([]string{"AroundStore", "Source", "Sink", "WriteRule"}, sel.Sel.Name) {
					set[sel.Sel.Name] = true
				}
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"OnAttributeChange", "SetBeforeWrite"}, sel.Sel.Name) {
				set[sel.Sel.Name] = true
			}
		}
		return true
	})
	return slices.Sorted(maps.Keys(set))
}
