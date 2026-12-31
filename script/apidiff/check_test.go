// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/versioninput"
)

// report is apidiff's module-mode output as it prints it.
const report = `Ignoring internal package thingfabric.dev/go-fabric/internal/udpseam
Incompatible changes:
- ./cluster/spec.Bool: removed
- ./controller/client.(*Cluster).Decoded: changed from func(uint32) (any, error) to func(uint32) any
- ./examples/quickstart-controller.Thing: removed
- ./script/apidiff.change: removed
- ./node/old: removed
- ./cluster/media.(*stateful[State]).State: changed from func() A to func() B
- ./cluster/media.(*stateful[thingfabric.dev/go-fabric/cluster/spec/channel.State]).State: changed from func() A to func() B
`

var root = target{Dir: ".", Path: module, Name: rootName}

func TestParse(t *testing.T) {
	got := parse(report, root)
	want := []change{
		{Line: "./cluster/spec.Bool: removed", Package: "cluster/spec", Symbol: "spec.Bool", Bare: "Bool", Path: "cluster/spec"},
		{Line: "./controller/client.(*Cluster).Decoded: changed from func(uint32) (any, error) to func(uint32) any", Package: "controller/client", Symbol: "client.Cluster.Decoded", Bare: "Cluster.Decoded", Path: "controller/client"},
		{Line: "./node/old: removed", Package: "node/old", Symbol: "node/old"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parse:\n got %+v\nwant %+v", got, want)
	}
}

// TestSplitGenericReceiver: a generic receiver's type argument names a
// package path of its own; the symbol's package is the one before the
// receiver.
func TestSplitGenericReceiver(t *testing.T) {
	c := split("./cluster/media.(*stateful[thingfabric.dev/go-fabric/cluster/spec/channel.State]).State", module)
	if c.Package != "cluster/media" || c.Symbol != "stateful[thingfabric.dev/go-fabric/cluster/spec/channel.State].State" {
		t.Errorf("split = %+v", c)
	}
}

// TestSplitRoot: apidiff writes a symbol of the module's root package
// without a prefix (objectString in golang.org/x/exp/apidiff).
func TestSplitRoot(t *testing.T) {
	if c := split("Version", module); c.Package != "." || c.Symbol != "Version" {
		t.Errorf("root symbol: %+v", c)
	}
	if c := qualify(split("Version", module), root); c.Symbol != "fabric.Version" || c.Path != "." {
		t.Errorf("root symbol qualified: %+v", c)
	}
	if c := qualify(split("(*Driver).Close", module), root); c.Package != "." || c.Symbol != "fabric.Driver.Close" {
		t.Errorf("root method: %+v", c)
	}
}

// TestNestedModule: a nested module's changes are named by its package
// names and, for a removed package, by the repository-relative path.
func TestNestedModule(t *testing.T) {
	esphome := target{Dir: "ble/esphome", Path: module + "/ble/esphome", Name: "esphome"}
	out := "- DiscoverOptions: removed\n- ./esphometest.Proxy: removed\n- package " + module + "/ble/esphome/esphometest: removed\n"
	got := parse(out, esphome)
	want := []string{"esphome.DiscoverOptions", "esphometest.Proxy", "ble/esphome/esphometest"}
	if len(got) != len(want) {
		t.Fatalf("parse: %+v", got)
	}
	for i, c := range got {
		if c.Symbol != want[i] {
			t.Errorf("change %d: symbol %q, want %q", i, c.Symbol, want[i])
		}
	}
}

const changelog = "# Changelog\n\n## [Unreleased]\n\n### Added\n\n- `spec.Bool`, new.\n\n" +
	"### Changed\n\n- `client.Cluster.Decoded` returns one value.\n\n### Removed\n\n- `node/old`: gone.\n\n" +
	"## [0.10.2] — 2026-10-23\n\n### Removed\n\n- `spec.Bool`.\n"

func TestSplitRemovedPackage(t *testing.T) {
	c := split("package "+module+"/controller/thread", module)
	if c.Package != "controller/thread" || c.Symbol != "controller/thread" {
		t.Fatalf("split(package …/controller/thread) = %+v", c)
	}
	if got := unannounced([]change{c}, "- `controller/thread`: moved to `thread`"); len(got) != 0 {
		t.Fatalf("announced removal reported: %+v", got)
	}
}

func TestUnannounced(t *testing.T) {
	text, err := unreleased(changelog, "v0.10.2")
	if err != nil {
		t.Fatal(err)
	}
	missing := unannounced(parse(report, root), text)
	if len(missing) != 1 || missing[0].Symbol != "spec.Bool" {
		t.Errorf("missing %+v, want only spec.Bool: Added does not announce a break, and an older release's line does not count", missing)
	}
	// A release pull request: [Unreleased] is empty, the cut version above
	// the base tag carries the lines, the base's own section does not count.
	cut := "# Changelog\n\n## [Unreleased]\n\n## [0.10.3] — 2026-10-24\n\n### Added\n\n- `spec.Bool`, new.\n\n" +
		"### Changed\n\n- `client.Cluster.Decoded` returns one value.\n\n### Removed\n\n- `node/old`: gone.\n\n" +
		"## [0.10.2] — 2026-10-23\n\n### Removed\n\n- `spec.Bool`.\n"
	text, err = unreleased(cut, "v0.10.2")
	if err != nil {
		t.Fatal(err)
	}
	missing = unannounced(parse(report, root), text)
	if len(missing) != 1 || missing[0].Symbol != "spec.Bool" {
		t.Errorf("release cut: missing %+v, want only spec.Bool", missing)
	}
}

// TestUnreleasedFailsClosed: a base whose heading the changelog does not
// carry — a nested module's tag taken for the root's, a mistyped -base —
// is an error, not a read to the end of the file that counts every older
// release's lines.
func TestUnreleasedFailsClosed(t *testing.T) {
	if _, err := unreleased("# no section\n", "v0.10.2"); err == nil {
		t.Error("a changelog without [Unreleased] reads as announcing")
	}
	if _, err := unreleased(changelog, "v0.9.9"); err == nil || !strings.Contains(err.Error(), "0.9.9") {
		t.Errorf("a base without its heading: err %v", err)
	}
	// A nested module's tag names the version of its heading.
	if _, err := unreleased(changelog, "ble/esphome/v0.10.2"); err != nil {
		t.Errorf("nested tag: %v", err)
	}
}

// TestUnannouncedNeedsThePackage: a line that names another package's
// symbol of the same name does not announce the break.
func TestUnannouncedNeedsThePackage(t *testing.T) {
	changes := parse("- ./cluster/onoff.Options: removed\n", root)
	if got := unannounced(changes, "- `node.Options` gains a field.\n"); len(got) != 1 {
		t.Errorf("node.Options announced onoff.Options: %+v", got)
	}
	if got := unannounced(changes, "- `node`: `Options` gains a field.\n- `cluster/onoff`: a new attribute.\n"); len(got) != 1 {
		t.Errorf("the package and the symbol on two lines announced onoff.Options: %+v", got)
	}
	for _, line := range []string{
		"- `onoff.Options` is gone.\n",
		"- `cluster/onoff.Options` is gone.\n",
		"- **Breaking:** `cluster/onoff`: `Options` is gone.\n",
	} {
		if got := unannounced(changes, line); len(got) != 0 {
			t.Errorf("%q does not announce onoff.Options: %+v", line, got)
		}
	}
}

// TestLastTagSkipsNestedTags: with a nested module's tag on the same
// commit as the root's release, the root's base is still the v* tag, and a
// nested module finds its own.
func TestLastTagSkipsNestedTags(t *testing.T) {
	// Under a localised git a nested module without a tag still reads as
	// none: lastTag matches git's English message, so output runs git in
	// the C locale (with de_DE installed, git said "Keine Namen gefunden"
	// here before it did).
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "one"},
		{"tag", "v0.1.0"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "two"},
		{"tag", "v0.2.0"},
		{"tag", "ble/esphome/v0.2.1"},
	} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for dir, want := range map[string]string{".": "v0.2.0", "ble/esphome": "ble/esphome/v0.2.1", "wifi/x": ""} {
		got, err := lastTag(dir)
		if err != nil || got != want {
			t.Errorf("lastTag(%q) = %q, %v; want %q", dir, got, err, want)
		}
	}
}

// TestSplitMoves: a change that only replaces the old module path by the
// new one is a move; a change that moves the path and also changes the
// signature, or one that names neither path, stays a change of its own.
func TestSplitMoves(t *testing.T) {
	const oldRoot, newRoot = "github.com/SukramJ/go-fabric", "thingfabric.dev/go-fabric"
	in := []change{
		{Line: "Options.Clock: changed from github.com/SukramJ/go-fabric/clock.Clock to thingfabric.dev/go-fabric/clock.Clock"},
		{Line: "Browser.Browse: changed from func(context.Context, string) ([]github.com/SukramJ/go-fabric/client/discovery.Instance, error) to func(context.Context, string) ([]thingfabric.dev/go-fabric/client/discovery.Instance, error)"},
		{Line: "Driver.Scan: changed from func() []github.com/SukramJ/go-fabric/contract.WiFiScanResult to func(int) []thingfabric.dev/go-fabric/contract.WiFiScanResult"},
		{Line: "./secure/sigma.Sigma2.SessionParams: changed from *SessionParameters to *SessionParameters"},
		{Line: "spec.Bool: removed"},
		{Line: "Config.Timeout: changed from int to int64"},
	}
	rest, moves := splitMoves(in, oldRoot, newRoot)
	if len(moves) != 3 || len(rest) != 3 {
		t.Fatalf("moves %d, rest %d; want 3 and 3: %+v", len(moves), len(rest), rest)
	}
	if rest, moves := splitMoves(in, newRoot, newRoot); len(moves) != 0 || len(rest) != len(in) {
		t.Errorf("unmoved module: moves %d, want 0", len(moves))
	}
}

// TestModulePath: the base is exported under the path its own go.mod
// declares, not the working tree's; a directory without a module path is
// an error, not an empty path.
func TestModulePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/SukramJ/go-fabric\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := modulePath(dir)
	if err != nil || got != "github.com/SukramJ/go-fabric" {
		t.Errorf("modulePath = %q, %v; want github.com/SukramJ/go-fabric", got, err)
	}
	if _, err := modulePath(t.TempDir()); err == nil {
		t.Error("modulePath of a directory without go.mod: no error")
	}
}

// TestUnannouncedNeedsTheRepositoryPathOfASharedName: where two public
// packages share a name, a line naming the other one's symbol of the same
// name does not announce the break, and a method is named with its package
// as well — Server.Close alone names no package.
func TestUnannouncedNeedsTheRepositoryPathOfASharedName(t *testing.T) {
	shared := root
	shared.Shared = map[string]bool{"onoff": true}
	changes := parse("- ./cluster/onoff.Options: removed\n- ./cluster/onoff.(*Server).Close: removed\n", shared)
	for _, line := range []string{
		"- `cluster/spec/onoff.Options` and `Server.Close` are gone.\n",
		"- `onoff.Options` and `onoff.Server.Close` are gone.\n",
		"- `cluster/spec/onoff`: `Options` and `Server.Close` are gone.\n",
	} {
		if got := unannounced(changes, line); len(got) != 2 {
			t.Errorf("%q announced %d of the two changes of cluster/onoff", line, 2-len(got))
		}
	}
	for _, line := range []string{
		"- `cluster/onoff.Options` and `cluster/onoff.Server.Close` are gone.\n",
		"- `cluster/onoff`: `Options` and `Server.Close` are gone.\n",
	} {
		if got := unannounced(changes, line); len(got) != 0 {
			t.Errorf("%q does not announce %+v", line, got)
		}
	}
	// A name no other package carries is enough, a method's included.
	changes = parse("- ./cluster/lock.Options: removed\n- ./cluster/lock.(*Server).Close: removed\n", shared)
	if got := unannounced(changes, "- `lock.Options` and `lock.Server.Close` are gone.\n"); len(got) != 0 {
		t.Errorf("the unique name does not announce %+v", got)
	}
	if got := unannounced(changes, "- `Server.Close` is gone.\n- `lock.Options` too.\n"); len(got) != 1 {
		t.Errorf("a bare method announced the change: %+v", got)
	}
}

// TestSharedNames: a name two packages carry is shared, one only one
// carries is not.
func TestSharedNames(t *testing.T) {
	got := sharedNames([]string{"onoff", "spec", "onoff", "fabric", "lock"})
	if want := map[string]bool{"onoff": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("sharedNames = %v, want %v", got, want)
	}
}

// TestPackageNamesOfTheModule: the module's own listing finds the names
// the CHANGELOG qualifies by, the shared ones of the finding among
// them, and none of the trees that are not public API.
func TestPackageNamesOfTheModule(t *testing.T) {
	t.Chdir(filepath.Join("..", ".."))
	names, err := packageNames(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(names, rootName) {
		t.Errorf("the root package's name %q is not listed", rootName)
	}
	for _, internal := range []string{"bridgeseam", "apidiff", "chiptool"} {
		if slices.Contains(names, internal) {
			t.Errorf("%q is listed: not public API", internal)
		}
	}
	if !sharedNames(names)["onoff"] {
		t.Error("onoff (cluster/onoff and cluster/spec/onoff) is not shared")
	}
}

// TestWithoutPreview: what the release's lists name is no break, a member of
// a named type and a removed package included; its like in another package
// and an unnamed member are.
func TestWithoutPreview(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if got, err := previewIdentifiers(root); err != nil || len(got) != 0 {
		t.Errorf("a tree without lists: %v, %v", got, err)
	}
	dir := filepath.Join(root, versioninput.PreviewAPIDir)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"clusters.txt": "# comment\ncluster/spec/onoff.T.Next\ncluster/spec/fresh\n", "schema.txt": "schema.ConditionNext\n"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	preview, err := previewIdentifiers(root)
	if err != nil {
		t.Fatal(err)
	}
	root1 := target{Dir: ".", Path: module, Name: rootName}
	changes := parse("- ./cluster/spec/onoff.T.Next: removed\n- ./cluster/spec/onoff.(*T).Next: removed\n- package "+module+"/cluster/spec/fresh: removed\n"+
		"- ./schema.ConditionNext: value changed\n- ./cluster/spec/onoff.T.Kept: removed\n- ./cluster/onoff.T.Next: removed\n", root1)
	left := make([]string, 0, len(changes))
	for _, c := range withoutPreview(changes, preview) {
		left = append(left, c.Path+"."+c.Bare)
	}
	if got := strings.Join(left, " "); len(changes) != 6 || got != "cluster/spec/onoff.T.Kept cluster/onoff.T.Next" {
		t.Errorf("of %d changes these are left: %s", len(changes), got)
	}
}

// TestPromotedMethod: the loss of a promoted method, which apidiff reports for
// each type that embeds its receiver, is announced with the method.
func TestPromotedMethod(t *testing.T) {
	changes := parse("- ./cluster.(*AttributeChanges).Notify, method set of *Server: removed\n", root)
	if got := unannounced(changes, "- `cluster.AttributeChanges.Notify` is gone.\n"); len(changes) != 1 || len(got) != 0 {
		t.Errorf("%+v of %+v not announced by the method's own line", got, changes)
	}
	if got := unannounced(changes, "- `cluster.AttributeChanges.Lock` is new.\n"); len(got) != 1 {
		t.Errorf("another method's line announced it: %+v", got)
	}
}
