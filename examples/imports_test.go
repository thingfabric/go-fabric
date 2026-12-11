// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package examples_test holds the guard of the three small examples: they
// teach the facade, so they import nothing below it (W5-ex-02).
package examples_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// module is the module path the examples import from.
const module = "thingfabric.dev/go-fabric/"

// allowed are the module packages each small example may import: the
// facade (node, device, contract), the controller role and its client
// view, the generated cluster definitions (cluster/spec/<name>), and
// cluster/spec itself for the one nullable form of their Patch and
// struct fields (spec.Nullable, spec.ValueOf, spec.NullOf; review
// finding #46).
var allowed = map[string][]string{
	"quickstart-device":     {"node", "device", "contract", "cluster/spec", "cluster/spec/*"},
	"host-view":             {"node", "device", "contract", "cluster/spec", "cluster/spec/*"},
	"quickstart-controller": {"controller", "controller/client", "controller/attestation", "cluster/spec/*"},
}

func permitted(pkg string, list []string) bool {
	return slices.ContainsFunc(list, func(p string) bool {
		if prefix, ok := strings.CutSuffix(p, "/*"); ok {
			return strings.HasPrefix(pkg, prefix+"/") && !strings.Contains(strings.TrimPrefix(pkg, prefix+"/"), "/")
		}
		return pkg == p
	})
}

// TestSmallExamplesImportTheFacadeOnly parses every non-test file of the
// three small examples and refuses a module import outside its list —
// as the embed guide's daemon is held to the facade.
func TestSmallExamplesImportTheFacadeOnly(t *testing.T) {
	t.Parallel()
	for dir, list := range allowed {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no Go files (%v)", dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				pkg, ok := strings.CutPrefix(path, module)
				if !ok {
					continue
				}
				if !permitted(pkg, list) {
					t.Errorf("%s imports %s, which is below the facade", f, path)
				}
			}
		}
	}
}

// TestExamplesReachServersWithoutAssertions (review findings #45, #102):
// the examples reach a server's behaviour through its device's typed
// accessor — Set, Get, the handlers and Host — never by asserting the
// kit's server type on Underlying() or Device.Server: an assertion
// compiles against one server and breaks when the device mounts another.
func TestExamplesReachServersWithoutAssertions(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob(filepath.Join("*", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	assertion := regexp.MustCompile(`(Underlying\(\)|\.Server\([^()]*\))\.\(`)
	checked := 0
	for _, f := range append(files, more...) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for i, line := range strings.Split(string(src), "\n") {
			if assertion.MatchString(line) {
				t.Errorf("%s:%d asserts a server's type: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
	if checked == 0 {
		t.Fatal("no example files checked")
	}
}
