// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestHeldNotices: a file that loses its notice, one renamed or split off
// without it included, is a finding until a row says what was read; a row for
// a file that has the notice decides nothing.
func TestHeldNotices(t *testing.T) {
	t.Parallel()
	root, _, put, commit := fixture(t)
	const derived = "// SPDX-License-Identifier: Apache-2.0\n// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.\n\n"
	const port = "// f is a port of matter.js X.ts:" + "1-9.\n"
	body := func(name string) string {
		var b strings.Builder
		for i := range 40 {
			fmt.Fprintf(&b, "func %s%d() int { return %d }\n", name, i, i)
		}
		return b.String()
	}
	for _, name := range []string{"kept", "lost", "moved", "read", "gone"} {
		put("a/"+name+".go", derived+"package a\n\n"+port+body(name))
	}
	put("a/own.go", goHead+"package a\n")
	commit() // the base: the parent of HEAD
	commit()
	put("a/kept.go", derived+"package a\n\n"+port+body("kept")+"\nfunc more() {}\n")
	for _, name := range []string{"lost", "read", "renamed"} {
		from := strings.Replace(name, "renamed", "moved", 1)
		put("a/"+name+".go", goHead+"package a\n\n"+body(from))
	}
	put("a/own.go", goHead+"package a\n\nfunc own() {}\n")
	for _, name := range []string{"moved", "gone"} {
		if err := os.Remove(filepath.Join(root, "a", name+".go")); err != nil {
			t.Fatal(err)
		}
	}
	put(fileheader.DecidedFile, "a/read.go\tnotice\tmatter.js\tread against X.ts:"+"1-9: no statement of it\n")
	check := func() []string {
		t.Helper()
		names, err := fileheader.Tracked(root)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := fileheader.ReadTracked(root, names)
		if err != nil {
			t.Fatal(err)
		}
		found, err := heldNotices(root, tree)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	got := check()
	if len(got) != 2 || !strings.HasPrefix(got[0], "a/lost.go has lost the notice of matter.js") ||
		!strings.HasPrefix(got[1], "a/renamed.go has lost the notice of matter.js") || !strings.Contains(got[1], " as a/moved.go") {
		t.Fatalf("findings %q, want lost.go and renamed.go", got)
	}
	put(fileheader.KeptFile, "a/lost.go\tmatter.js\tX.ts\na/renamed.go\tmatter.js\tX.ts\n")
	if got := check(); len(got) != 0 {
		t.Errorf("with their rows of kept.tsv: %q", got)
	}
}
