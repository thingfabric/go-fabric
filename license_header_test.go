// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package fabric_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestLicenseHeaderOnEveryGoFile walks the module and fails naming every
// source file whose two header lines are not the ones its content gives:
// the SPDX line and, below it, the module's copyright line, followed by the
// projects the file has portions of. script/headercheck/fileheader decides
// the line from what the file says — a generated file, a named test file or
// a port statement of a source, or a row of script/headercheck/carried.tsv —
// so an attribution that is missing fails as one without a rule does; its
// tests hold both directions. `make headers` sets the lines.
//
// Every .go file has a header; a script, a schema or a Makefile that has one
// carries the right one, and so do the examples in the documentation.
func TestLicenseHeaderOnEveryGoFile(t *testing.T) {
	t.Parallel()

	root := moduleRoot(t)

	var names, wrong []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// A hidden directory holds no source of this checkout (.git;
			// .claude's worktrees are other checkouts, [hiddenBelow]); a
			// vendor or node_modules tree holds third-party source
			// carrying its own upstream notice.
			if name := d.Name(); hiddenBelow(root, path, name) || name == "vendor" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case fileheader.IsSource(rel) && d.Type().IsRegular():
			names = append(names, rel)
		case fileheader.IsDoc(rel):
			raw, err := os.ReadFile(path) //nolint:gosec // walking this module's own tree
			if err != nil {
				return err
			}
			if fileheader.SetExamples(strings.Split(string(raw), "\n")) {
				wrong = append(wrong, rel+": a header example is not "+fileheader.Copyright)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if len(names) < 5000 {
		t.Fatalf("found %d source files; the walk is broken", len(names))
	}
	tree, err := fileheader.Read(root, names)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if p := tree.Problem(name); p != "" {
			wrong = append(wrong, name+": "+p)
		}
	}
	if len(wrong) > 0 {
		t.Errorf("%d file(s) without the header their content gives; `make headers` sets it (a generated file's is its generator's):\n  %s",
			len(wrong), strings.Join(wrong, "\n  "))
	}
	for _, r := range tree.Redundant() {
		t.Errorf("%s: the row of %s is redundant: the file says so itself, or is gone; `make headers` removes it", fileheader.CarriedFile, r.Path)
	}
}

// moduleRoot returns the directory holding go.mod, walking up from the
// test's working directory so the guard covers the whole module however
// `go test` was invoked.
func moduleRoot(t *testing.T) string {
	t.Helper()

	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no go.mod found above %s", dir)
		}
		dir = parent
	}
}
