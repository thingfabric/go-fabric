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
	"cluster/core.Actions":                  {"Source"},
	"cluster/core.PowerSourceConfiguration": {"Source"},
	"cluster/core.WiFiNetworkDiagnostics":   {"Source"},
	"cluster/lock.DoorLockServer":           {"Sink", "Source"},
	"cluster/measurement.HeldBooleanState":  {"AroundStore"},
	"cluster/thermo.ThermostatUIServer":     {"AroundStore", "Sink"},
}

// embedderNoAttributeState are the embedders whose own fields hold no
// attribute value, with the reason: nothing a store could pass by.
var embedderNoAttributeState = map[string]string{
	"cluster/core.CommissionerControl":       "the approval flow (step, request, approvedAt) is no attribute; SupportedDeviceCategories is fixed",
	"cluster/core.OTAProvider":               "the cluster has no attribute of its own; the fields are the update manager, its store and its scope",
	"cluster/energy.CommodityMeteringServer": "mu serialises its setters; the server holds no value of its own",
}

// embedderStateOpen are the embedders that hold attribute state in a
// field of their own and wire no kit hook for it: a store through a
// promoted path of the embedded server — Set, SetAttributesFrom,
// SetAttributesKept, a Tx — passes their state by. They are the open
// rest of review #91's follow-up (plan-wave-c §3, reported by C-M); the
// list only shrinks.
var embedderStateOpen = map[string]string{
	"cluster/switch.Server":               "CurrentPosition and the press state are fields; SetAttributes is shadowed, the other store paths are not",
	"cluster/media.AppBasicServer":        mediaStateOpen,
	"cluster/media.AppLauncherServer":     mediaStateOpen,
	"cluster/media.OutputsServer":         mediaStateOpen,
	"cluster/media.ChannelsServer":        mediaStateOpen,
	"cluster/media.ContentControlServer":  mediaStateOpen,
	"cluster/media.ContentLauncherServer": mediaStateOpen,
	"cluster/media.InputsServer":          mediaStateOpen,
	"cluster/media.PlaybackServer":        mediaStateOpen,
	"cluster/media.TargetsServer":         mediaStateOpen,
	"cluster/media.WakeOnLanServer":       mediaStateOpen,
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
	found := embedders(t, "..")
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

// embedders scans the non-test Go files of the module under root — every
// package but cluster/spec/… and cluster/specserver itself — for struct
// types that embed *specserver.Server, whatever name the file imports
// specserver by, keyed "<directory>.<Type>" relative to root.
func embedders(t *testing.T, root string) map[string]embedder {
	t.Helper()
	files := map[string][]*ast.File{} // by directory
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			name := d.Name()
			if rel != "." && (strings.HasPrefix(name, ".") || name == "testdata" || rel == filepath.Join("cluster", "spec") || rel == filepath.Join("cluster", "specserver")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		files[dir] = append(files[dir], f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]embedder{}
	for dir, fs := range files {
		types := map[string]bool{} // embedder → has fields of its own
		for _, f := range fs {
			name := importName(f, specserverPath)
			if name == "" {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				ts, ok := n.(*ast.TypeSpec)
				if !ok {
					return true
				}
				if st, ok := ts.Type.(*ast.StructType); ok && embedsServer(st, name) {
					types[ts.Name.Name] = len(st.Fields.List) > 1
				}
				return true
			})
		}
		if len(types) == 0 {
			continue
		}
		hooks := typeHooks(fs, types)
		for typ, fields := range types {
			out[dir+"."+typ] = embedder{fields: fields, hooks: slices.Sorted(maps.Keys(hooks[typ]))}
		}
	}
	return out
}

const specserverPath = "thingfabric.dev/go-fabric/cluster/specserver"

// importName is the name f refers to the package at path by, "" when f
// does not import it.
func importName(f *ast.File, path string) string {
	for _, imp := range f.Imports {
		if strings.Trim(imp.Path.Value, `"`) != path {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return path[strings.LastIndex(path, "/")+1:]
	}
	return ""
}

// embedsServer reports whether st embeds *<pkg>.Server.
func embedsServer(st *ast.StructType, pkg string) bool {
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
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
			return true
		}
	}
	return false
}

// typeHooks is the kit hooks each embedder of types wires: those of the
// functions that belong to it — its methods, and the functions that name
// it in their results or build it (a composite literal of it). A hook is a
// key of a specserver.Config literal, an assignment to such a field, or a
// call of OnAttributeChange or SetBeforeWrite.
func typeHooks(files []*ast.File, types map[string]bool) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, f := range files {
		cfg := importName(f, specserverPath)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			owners := funcOwners(fn, types)
			if len(owners) == 0 {
				continue
			}
			for h := range bodyHooks(fn.Body, cfg) {
				for _, typ := range owners {
					if out[typ] == nil {
						out[typ] = map[string]bool{}
					}
					out[typ][h] = true
				}
			}
		}
	}
	return out
}

// funcOwners is the embedders fn belongs to.
func funcOwners(fn *ast.FuncDecl, types map[string]bool) []string {
	set := map[string]bool{}
	named := func(e ast.Expr) {
		if star, ok := e.(*ast.StarExpr); ok {
			e = star.X
		}
		if idx, ok := e.(*ast.IndexExpr); ok {
			e = idx.X
		}
		if id, ok := e.(*ast.Ident); ok {
			if _, ok := types[id.Name]; ok {
				set[id.Name] = true
			}
		}
	}
	if fn.Recv != nil {
		for _, r := range fn.Recv.List {
			named(r.Type)
		}
	}
	if fn.Type.Results != nil {
		for _, r := range fn.Type.Results.List {
			named(r.Type)
		}
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && lit.Type != nil {
			named(lit.Type)
		}
		return true
	})
	return slices.Sorted(maps.Keys(set))
}

// bodyHooks is the kit hooks body wires; cfg is the name its file imports
// specserver by.
func bodyHooks(body *ast.BlockStmt, cfg string) map[string]bool {
	set := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			sel, ok := n.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Config" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != cfg {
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
	return set
}
