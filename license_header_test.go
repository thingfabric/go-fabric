// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabric_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestLicenseHeaderOnEveryGoFile holds the two header lines of every file
// git tracks to the ones its content gives: the SPDX line and, below it, the
// module's copyright line, followed by the projects the file has portions
// of. script/headercheck/fileheader decides the line from what the file says
// — a generated file, a named test file or a port statement of a source, or
// a row of script/headercheck/carried.tsv — so an attribution that is
// missing fails as one without a rule does; its tests hold both directions.
// `make headers` sets the lines.
//
// A tracked file that is not checked needs a row with its reason in
// script/headercheck/unchecked.tsv, so a file of an unknown type fails.
func TestLicenseHeaderOnEveryGoFile(t *testing.T) {
	t.Parallel()

	cov, wrong, err := fileheader.CheckHeaders(moduleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Log(cov)
	if len(wrong) > 0 {
		t.Errorf("%d problem(s); `make headers` sets a line (a generated file's is its generator's):\n  %s",
			len(wrong), strings.Join(wrong, "\n  "))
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
