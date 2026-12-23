// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

const comparedTitle = "go path\tgo range\tsource project\tsource file\tsource range\trow kind\trow class\tuse\twhat is carried / which layout"

// TestFinalRows: the final pairs only, one row for the same two files and the
// same class, without the reader's remarks.
func TestFinalRows(t *testing.T) {
	t.Parallel()
	table := func(rows ...string) string { return comparedTitle + "\n" + strings.Join(rows, "\n") + "\n" }
	rows, waiting, err := finalRows(table(
		"a/a.go\t1-9\tmatter.js\tpackages/x/src/X.ts\t30-40\tpair\tportion\tfinal: attribute\ttwo loops",
		"a/a.go\t10-19\tmatter.js\tpackages/x/src/X.ts\t3-4, 9\tpair\tportion\tfinal: attribute\tone loop",
		"a/a.go\t10-19\tmatter.js\tpackages/x/src/X.ts\t50\tpair\tbehaviour\tfinal: no attribution\tthe order [a remark] (L-07)",
		"a/b.go\t1\tmatter.js\tpackages/x/src/X.ts and Y.ts\t1-2; 7\tpair\tprotocol layout\tfinal: no attribution\tthe fields, Core 4.13.2 (go :3-9)",
		"a/c.go\t1\tmatter.js\tpackages/x/src/X.ts\t1\tpair\tawaiting class\tnot final\t",
		"a/d.go\t1\tmatter.js\tpackages/x/src/X.ts\t1\tpair\tdropped\tfinal: not used\t",
		"a/e.go\t1\t-\tX\t1\tdeclared port behaviour\tstatement row\tfinal\t"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := fileheader.NewCompared(rows)
	if err != nil {
		t.Fatal(err)
	}
	const x = "matter.js\tpackages/x/src/X.ts\t"
	want := "# path\tsource\tsource file\tits lines\tclass\twhat is in common\n" +
		"a/a.go\t" + x + "50\tmirrors behaviour\tthe order and the outcomes of the steps\n" +
		"a/a.go\t" + x + "3-4, 9, 30-40\tportion\tthe statements of the lines\n" +
		"a/b.go\t" + x + "1-2\tprotocol layout\tlaid down in Core §4.13.2\n" +
		"a/b.go\tmatter.js\tpackages/x/src/Y.ts\t7\tprotocol layout\tlaid down in Core §4.13.2\n"
	if got := c.Text(); got != want || waiting != 1 {
		t.Errorf("%d waiting, the list is\n%s\nwant\n%s", waiting, got, want)
	}
	for name, text := range map[string]string{
		"a column missing":  "go path\tuse\na\tb\n",
		"a row cut short":   table("a/a.go\t1"),
		"an unknown source": table("a/a.go\t1\tlibfoo\tx.c\t1\tpair\tportion\tfinal: attribute\tx"),
	} {
		if _, _, err := finalRows(text); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	rows, _, err = finalRows(table("a/a.go\t1\tmatter.js\tX.ts\t1\tpair\tprotocol layout\tfinal: no attribution\tthe fields"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fileheader.NewCompared(rows); err == nil {
		t.Error("a protocol layout without its section was accepted")
	}
}

// TestCompared: the table is taken in by one step, which can be repeated: the
// line, the notices and the page name the source, and a decision the
// attribution replaces is gone.
func TestCompared(t *testing.T) {
	t.Parallel()
	root, dirs, put, _ := fixture(t)
	const sentenceOfA = "The order is copied, see matter.js X.ts."
	put("a/a.go", goHead+"package a\n\n// "+sentenceOfA+"\n")
	put("a/chip.go", goHead+"package a\n")
	put("a/kept.go", goHead+"package a\n")
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\tdata\n*.tsv\theader,overlap\tdata\tdata\n*.txt\theader,overlap\tdata\tdata\nMakefile\theader\tdata\ttest\n*.md\theader\town\tpages\n")
	put(fileheader.CarriedFile, "a/kept.go\tmatter.js\tpackages/x/src/X.ts\n")
	words := fileheader.Words(sentenceOfA)
	put(fileheader.DecidedFile, "# x\na/a.go\t"+fileheader.HashWords(words)+"\t"+strings.Join(words, " ")+"\tX."+"ts:1: an order\n")
	table := filepath.Join(t.TempDir(), "reads.tsv")
	text := comparedTitle + "\n" +
		"a/a.go\t1\tmatter.js\tpackages/x/src/X.ts\t1-2\tpair\tportion\tfinal: attribute\tx\n" +
		"a/chip.go\t1\tconnectedhomeip\tsrc/x." + "cpp\t1\tpair\tportion\tfinal: attribute\tx\n" +
		"a/kept.go\t1\tmatter.js\tpackages/x/src/X.ts\t1\tpair\tbehaviour\tfinal: no attribution\tthe order\n"
	if err := os.WriteFile(table, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: the test's own file
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	before := ""
	for i := range 2 {
		var out bytes.Buffer
		if err := importCompared(&out, root, dirs, table); err != nil {
			t.Fatalf("%v\n%s", err, out.String())
		}
		for name, want := range map[string]string{
			"a/a.go": "Portions derived from matter.js", "a/chip.go": "Portions derived from connectedhomeip",
			fileheader.NoticesPage: "| `a/chip.go` | `src/x." + "cpp` | Project CHIP Authors |", fileheader.NoticesFile: "connectedhomeip\tsrc/x." + "cpp\t",
		} {
			if !strings.Contains(read(name), want) {
				t.Errorf("run %d: %s has no %q:\n%s", i+1, name, want, read(name))
			}
		}
		if got := read(fileheader.DecidedFile); got != "# x\n" {
			t.Errorf("run %d: the decisions are %q", i+1, got)
		}
		if got := read(fileheader.ComparedFile); strings.Contains(got, "a/kept.go") || i == 1 && got != before {
			t.Errorf("run %d: compared.tsv is %q", i+1, got)
		}
		before = read(fileheader.ComparedFile)
	}
	if _, wrong, err := fileheader.CheckHeaders(root); err != nil || len(wrong) > 0 {
		t.Errorf("after the import: %q, %v", wrong, err)
	}
	page := read(fileheader.NoticesPage)
	put(fileheader.NoticesPage, strings.Replace(page, "a/chip.go", "a/other.go", 1))
	if _, wrong, err := fileheader.CheckHeaders(root); err != nil || len(wrong) != 1 {
		t.Errorf("a table edited by hand: %q, %v", wrong, err)
	}
}

// TestFilesOfKeepsAPathWithAnd: "and" between two files separates them, "and"
// inside a directory's name does not.
func TestFilesOfKeepsAPathWithAnd(t *testing.T) {
	const dir = "src/app/clusters/valve-configuration-and-control-server/"
	got := filesOf(dir + "a.cpp and " + dir + "b.h")
	if len(got) != 2 || got[0] != dir+"a.cpp" || got[1] != dir+"b.h" {
		t.Fatalf("filesOf = %q", got)
	}
}
