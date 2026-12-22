// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestChipDrift measures a fixture module against a two-commit clone: a
// changed file, a deleted one and an unchanged one, citations on and beside
// the changed lines, one already at the new commit, a test file's (not
// production code) and one that resolves to nothing.
func TestChipDrift(t *testing.T) {
	const cpp = ".c" + "pp" // spelt in pieces: this file cites nothing
	lines := func(edit map[int]string) string {
		var b strings.Builder
		for i := 1; i <= 20; i++ {
			if s, ok := edit[i]; ok {
				b.WriteString(s)
				continue
			}
			b.WriteString("// line\n")
		}
		return b.String()
	}
	chip, from := gitInit(t, map[string]string{"src/Foo" + cpp: lines(nil), "src/Old" + cpp: lines(nil), "src/Same" + cpp: lines(nil)})
	if err := os.WriteFile(filepath.Join(chip, "src", "Foo"+cpp), []byte(lines(map[int]string{5: "-- a\n+++ b\n", 12: "", 15: "// line\ninserted\n"})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(chip, "src", "Old"+cpp)); err != nil {
		t.Fatal(err)
	}
	r := &gitRepo{dir: chip}
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "next"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	to, err := r.commit("HEAD")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for name, body := range map[string]string{
		"a.go": "package a\n\n" +
			"// chip's Foo" + cpp + ":4-6 at " + from[:8] + ".\n\n" +
			"// chip's Foo" + cpp + ":7-11.\n\n" +
			"// chip's Foo" + cpp + ":14-16.\n\n" +
			"// chip's Foo" + cpp + ":5 at " + to[:8] + ".\n\n" +
			"// chip's Same" + cpp + ":5.\n\n" +
			"// chip's Missing" + cpp + ":5.\n",
		"b.go":      "package a\n\n// chip's Old" + cpp + ":1.\n",
		"a_test.go": "package a\n\n// chip's Foo" + cpp + ":5.\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := chipDrift(root, chip, from, to, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2 of the 3 files the production code cites changed",
		"gone  +0 -20  1 of 1 (1)  src/Old" + cpp + " <- b.go(1)\n",
		" 10%  +3 -2  3 of 4 (2)  src/Foo" + cpp + " <- a.go(4)\n",
		"Not measured: 1 citations",
		"a.go:13 Missing" + cpp + ":5\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if err := chipDrift(root, chip, "0123456789", to, &out); !errors.Is(err, errEnv) {
		t.Errorf("an unknown commit: %v, want errEnv", err)
	}
	if err := chipDrift(root, t.TempDir(), from, to, &out); !errors.Is(err, errEnv) {
		t.Errorf("no clone: %v, want errEnv", err)
	}
}

// TestParseDiffRefuses: a hunk header that cannot be read is an error, not
// a file without changes.
func TestParseDiffRefuses(t *testing.T) {
	for _, out := range []string{"@@ -1 +1 @@\n", "diff --git a/x b/x\n@@ -a +1 @@\n", "diff --git a/x b/x\n@@ -1 +1,b @@\n"} {
		if _, err := parseDiff([]byte(out)); err == nil {
			t.Errorf("%q was read", out)
		}
	}
}
