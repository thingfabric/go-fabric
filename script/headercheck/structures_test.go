// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestStructureList: every declaration is a row with its source, its reason,
// the file's lines of code and the recent commits that changed the source
// file; a filter keeps one reason; a source file that is not there is an error.
func TestStructureList(t *testing.T) {
	t.Parallel()
	root, dirs, put, _ := fixture(t)
	pin := amend(t, dirs[fileheader.MatterJS], "packages/x/src/P.ts", "export function a() {}\n")
	put("parity/schema.json", `{"matter":{"sourceCommit":"`+pin+`"}}`)
	const parallel = "// Structure: parallel to packages/x/src/P.ts (matter.js) — "
	put("a/lifts.go", goHead+parallel+"pin lifts are followed function by function.\n\npackage a\n\n// A comment.\nfunc a() {\n\tb() // twice\n}\n")
	put("a/order.go", goHead+parallel+"the protocol fixes its steps.\n\npackage a\n\nvar s = `x\ny`\n")
	put("a/own.go", goHead+"package a\n")
	list := func(reason string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runStructures(&out, root, dirs, reason); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const source = "\tpackages/x/src/P.ts\tmatter.js\t"
	lifts, order := "a/lifts.go"+source+"pin lifts are followed function by function\t4\t1\n", "a/order.go"+source+"the protocol fixes its steps\t3\t1\n"
	if got, want := list(""), structureHead+lifts+order; got != want {
		t.Errorf("the list is\n%s\nwant\n%s", got, want)
	}
	if got, want := list("pin lifts"), structureHead+lifts; got != want {
		t.Errorf("filtered it is\n%s\nwant\n%s", got, want)
	}
	put("a/gone.go", goHead+strings.Replace(parallel, "P.ts", "Gone.ts", 1)+"the protocol fixes its steps.\n\npackage a\n")
	if err := runStructures(&bytes.Buffer{}, root, dirs, ""); err == nil {
		t.Error("a source file the clone does not have is listed")
	}
}
