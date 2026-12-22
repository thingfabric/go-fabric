// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package clock_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// rawTime are the time-package functions that read or wait on the wall
// clock. Production code takes them from a clock.Clock instead.
var rawTime = map[string]bool{
	"Now": true, "AfterFunc": true, "NewTimer": true, "NewTicker": true,
	"Sleep": true, "After": true, "Tick": true, "Since": true, "Until": true,
}

// contextBounds are the context functions that wait on the wall clock. A
// package that carries a clock.Clock in one of its structs bounds its work with
// clock.WithTimeout and its siblings instead: a bound on the system clock beside
// work on the host's lets either pass the other. A package without one has no
// clock to take, and is not held to it.
var contextBounds = map[string]bool{
	"WithTimeout": true, "WithTimeoutCause": true, "WithDeadline": true, "WithDeadlineCause": true,
}

// rawTimeException is a production site allowed to keep a raw time call:
// how many uses of the function the file has, and why.
type rawTimeException struct {
	n      int
	reason string
}

// rawTimeExceptions are keyed "path/to/file.go:Func". The goal is an
// empty list; every entry names the reason a clock.Clock cannot stand in, or,
// as "open: …", what the move to one waits for.
var rawTimeExceptions = map[string]rawTimeException{
	"mdns/socket.go:Now": {2, "the two receive loops' socket read deadlines " +
		"(SetReadDeadline): the kernel judges a deadline against the wall clock, so a " +
		"fake clock's instant would expire it at once and spin the loop; the deadline " +
		"only bounds a blocking read so the loop can see its done channel"},
	"bdx/messenger.go:WithTimeoutCause":                      {1, "open: NewMessenger takes no clock; those outside the package that build one are in cluster/core, held by another unit"},
	"cluster/core/commissioner_control.go:WithTimeout":       {2, "open: held by another unit; the host's approval and the commissioning it asks for"},
	"cluster/core/network_commissioning_core.go:WithTimeout": {1, "open: held by another unit; the driver's connect"},
	"cluster/core/network_commissioning_wifi.go:WithTimeout": {3, "open: held by another unit; the driver's connect and scan"},
	"controller/dcl/certstore.go:WithTimeout":                {2, httpBound},
	"controller/dcl/github.go:WithTimeout":                   {1, httpBound},
	"controller/dcl/revocation.go:WithTimeout":               {2, httpBound},
	"dcl/client.go:WithTimeout":                              {1, httpBound},
	"dcl/ota.go:WithTimeout":                                 {1, httpBound},
	"fabrictest/controller.go:WithTimeout":                   {2, "the bounds of a test's own: a pairing that hangs and a teardown on a clock that may stand end in real time"},
	"fabrictest/device.go:WithTimeout":                       {3, teardownBound},
}

// Reasons more than one entry has.
const (
	httpBound     = "the bound of an HTTP request: the server answers in real time whatever clock the host gives, and a host's clock that stands would leave the request unbounded"
	teardownBound = "the bound of a test host's teardown: the site's clock may stand by then, and a wall-clock bound is what ends a stop that hangs"
)

// skipDirs are the trees the guard does not read: this package (it is the
// port), the runnable examples and the build scripts (package main, not
// part of the library). The examples stay skipped because their demo
// devices still run their simulations on the time package (33 sites at
// phase 35, most of them examples/reference-bridge's fleet timers and
// stamps); their two sleeps moved to a clock seam (ota.go, fleet_sensors.go).
var skipDirs = []string{"clock", "examples", "script"}

// TestNoRawTimeOutsideClock fails on a call of — or a reference to — one of
// the [rawTime] functions in any non-test .go file of the module outside
// [skipDirs], and one of the [contextBounds] in a package that carries a
// clock.Clock. A nested module (its own go.mod) is not this module.
func TestNoRawTimeOutsideClock(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	used := map[string]int{}
	files := 0
	carries := map[string]bool{}     // the package directories with a Clock
	bounds := map[string][]rawSite{} // the contextBounds uses by file
	except := func(rel string, site rawSite, from string) {
		key := rel + ":" + site.fn
		if _, ok := rawTimeExceptions[key]; ok {
			used[key]++
			return
		}
		found = append(found, rel+":"+strconv.Itoa(site.line)+": "+from+"."+site.fn)
	}
	err = filepath.WalkDir(root, func(at string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, at)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if at == root {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" ||
				slices.Contains(skipDirs, rel) {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(at, "go.mod")); statErr == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		files++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, site := range sitesOf(fset, file, "time", rawTime) {
			except(rel, site, "time")
		}
		bounds[rel] = sitesOf(fset, file, "context", contextBounds)
		if carriesClock(file) {
			carries[filepath.Dir(rel)] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if files < 100 {
		t.Fatalf("read %d production files; the walk is not seeing the module", files)
	}
	for _, rel := range slices.Sorted(maps.Keys(bounds)) {
		if carries[filepath.Dir(rel)] {
			for _, site := range bounds[rel] {
				except(rel, site, "context")
			}
		}
	}
	for _, f := range found {
		t.Errorf("%s: production code takes its time from a clock.Clock (package clock: clock.WithTimeout for a bound), not from the system", f)
	}
	for key, ex := range rawTimeExceptions {
		if used[key] != ex.n {
			t.Errorf("exception %s (%s) allows %d uses but the file has %d; the list must match the code", key, ex.reason, ex.n, used[key])
		}
	}
}

type rawSite struct {
	fn   string
	line int
}

// sitesOf lists the uses of fns of the package importPath in file, under
// whatever name the file imports it as.
func sitesOf(fset *token.FileSet, file *ast.File, importPath string, fns map[string]bool) []rawSite {
	name := importedAs(file, importPath)
	if name == "" {
		return nil
	}
	var sites []rawSite
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok || id.Name != name || !fns[sel.Sel.Name] {
			return true
		}
		sites = append(sites, rawSite{fn: sel.Sel.Name, line: fset.Position(sel.Pos()).Line})
		return true
	})
	return sites
}

// importedAs is the name file knows the package importPath by, "" when it
// cannot name it.
func importedAs(file *ast.File, importPath string) string {
	for _, imp := range file.Imports {
		if imp.Path.Value != strconv.Quote(importPath) {
			continue
		}
		if imp.Name == nil {
			return path.Base(importPath)
		}
		if imp.Name.Name != "_" {
			return imp.Name.Name
		}
	}
	return ""
}

// carriesClock reports whether a struct of file has a field of type clock.Clock,
// or of a type the package calls Clock (controller's alias of it).
func carriesClock(file *ast.File) bool {
	name, found := importedAs(file, "thingfabric.dev/go-fabric/clock"), false
	ast.Inspect(file, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return !found
		}
		for _, f := range st.Fields.List {
			switch typ := f.Type.(type) {
			case *ast.Ident:
				found = found || typ.Name == "Clock"
			case *ast.SelectorExpr:
				id, ok := typ.X.(*ast.Ident)
				found = found || (ok && name != "" && id.Name == name && typ.Sel.Name == "Clock")
			}
		}
		return !found
	})
	return found
}

// TestCarriesClockAndSitesOf: what the guard sees of a file, and what it does
// not take for it.
func TestCarriesClockAndSitesOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, src string
		carries   bool
		bounds    []string
	}{
		{"a field and both forms", `import ("context"; "thingfabric.dev/go-fabric/clock")
type Config struct { Clock clock.Clock }
func f(ctx context.Context) { context.WithTimeout(ctx, 1); _ = context.WithDeadlineCause; clock.WithTimeout(ctx, nil, 1) }`, true, []string{"WithTimeout", "WithDeadlineCause"}},
		{"other names", `import (c "context"; k "thingfabric.dev/go-fabric/clock")
type r struct { clk k.Clock }
func f(ctx c.Context) { c.WithDeadline(ctx, x) }`, true, []string{"WithDeadline"}},
		{"an alias of the type", "type Clock = other.Clock\ntype Config struct { Clock Clock }", true, nil},
		{"a parameter is no field", `import "thingfabric.dev/go-fabric/clock"
func f(clk clock.Clock) {}`, false, nil},
		{"another package's Clock and WithTimeout", `import "example.org/clock"
type Config struct { Clock clock.Clock }
func f() { mine.WithTimeout(1) }`, false, nil},
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "x.go", "package x\n"+c.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var got []string
		for _, s := range sitesOf(fset, file, "context", contextBounds) {
			got = append(got, s.fn)
		}
		if carriesClock(file) != c.carries || !slices.Equal(got, c.bounds) {
			t.Errorf("%s: carries %v, bounds %v; want %v, %v", c.name, carriesClock(file), got, c.carries, c.bounds)
		}
	}
}
