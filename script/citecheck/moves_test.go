// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestFollow follows line ranges through a diff: by the hunks, not by the
// numbers, and only where the text around them is distinct.
func TestFollow(t *testing.T) {
	was := []string{"a", "b", "}", "c", "d", "}", "e"}
	is := []string{"new", "a", "b", "}", "c", "D", "}", "e"}
	d := &fileDiff{newPath: "f", hunks: []hunk{{0, 0, 1, 1}, {5, 1, 6, 1}}}
	pair := &treePair{
		from:    fixedTree(map[string][]string{"f": was, "same": was, "gone": was}),
		to:      fixedTree(map[string][]string{"f": is, "same": was}),
		changed: map[string]*fileDiff{"f": d, "gone": {}},
	}
	for _, c := range []struct {
		file    string
		lo, hi  int
		verdict verdict
		at, end int
	}{
		{"same", 1, 7, verdictSame, 1, 7},
		{"gone", 1, 1, verdictGone, 1, 1},
		{"f", 1, 2, verdictShifted, 2, 3},
		{"f", 3, 3, verdictShifted, 4, 4}, // the brace, by the line before it
		{"f", 4, 5, verdictChanged, 4, 5},
		{"f", 6, 6, verdictChanged, 6, 6}, // a brace beside the change
		{"f", 7, 7, verdictShifted, 8, 8},
		{"f", 0, 0, verdictChanged, 0, 0},
	} {
		got, err := pair.follow(c.file, c.lo, c.hi)
		if err != nil {
			t.Fatal(err)
		}
		if got.verdict != c.verdict || got.lo != c.at || got.hi != c.end {
			t.Errorf("%s:%d-%d: %s at %d-%d, want %s at %d-%d", c.file, c.lo, c.hi, got.verdict, got.lo, got.hi, c.verdict, c.at, c.end)
		}
	}
}

func fixedTree(files map[string][]string) *gitTree { return &gitTree{cache: files} }

// TestParseDiff: a removed line that looks like a header is none, a rename
// and a deletion are read from their header lines.
func TestParseDiff(t *testing.T) {
	files, err := parseDiff([]byte(strings.Join([]string{
		"diff --git a/x b/x", "--- a/x", "+++ b/x", "@@ -3 +2,0 @@", "-@@ -9 +9 @@", "@@ -7,0 +7,2 @@ fn", "+a", "+b",
		"diff --git a/old b/new", "similarity index 90%", "rename from old", "rename to new",
		"diff --git a/del b/del", "deleted file mode 100644", "@@ -1 +0,0 @@", "-x", "",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := files["x"].hunks; !slices.Equal(got, []hunk{{3, 1, 2, 0}, {7, 0, 7, 2}}) {
		t.Errorf("hunks %v", got)
	}
	if files["old"].newPath != "new" || files["del"].newPath != "" {
		t.Errorf("rename %q, deletion %q", files["old"].newPath, files["del"].newPath)
	}
}

// commit writes files over the clone at dir — an empty body deletes — and
// returns the new commit.
func commit(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if body == "" {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &gitRepo{dir: dir}
	for _, args := range [][]string{
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "next"},
	} {
		if _, err := r.git(args...); err != nil {
			t.Fatal(err)
		}
	}
	out, err := r.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// TestMoves runs -moves -apply over a module and compares the file it
// leaves. Its citations are spelt in pieces, as in TestCitecheckSecondTree.
func TestMoves(t *testing.T) {
	const ts, cpp = ".t" + "s", ".c" + "pp"
	numbered := func(from, to int) string {
		var b strings.Builder
		for i := from; i <= to; i++ {
			fmt.Fprintf(&b, "const line%dOfFile = %d;\n", i, i)
		}
		return b.String()
	}
	matter, was := gitInit(t, map[string]string{
		"packages/a/src/Bar" + ts: numbered(1, 40),
		"packages/a/src/Old" + ts: numbered(100, 140),
		"packages/a/src/Fix" + ts: numbered(200, 210),
	})
	pin := commit(t, matter, map[string]string{
		"packages/a/src/Bar" + ts: "// one\n// two\n" + numbered(1, 29) + "const other = 0;\n" + numbered(31, 40),
		"packages/a/src/Old" + ts: "",
		"packages/a/src/New" + ts: numbered(100, 140),
	})
	chip, chipWas := gitInit(t, map[string]string{"src/app/FooCluster" + cpp: numbered(1, 20)})
	harness := commit(t, chip, map[string]string{"src/app/FooCluster" + cpp: "//\n" + numbered(1, 20)})

	w, p, cw, h := was[:8], pin[:9], chipWas[:8], harness[:8]
	lines := []struct{ in, out string }{
		{"Shifted, in both forms: Bar" + ts + ":5-7, :9 at " + w + ".", "Shifted, in both forms: Bar" + ts + ":7-9, :11 at " + p + "."},
		{"Two labels of one commit: Bar" + ts + ":5 at " + w + "; Fix" + ts + ":3 at " + w + ".", "Two labels of one commit: Bar" + ts + ":7 at " + p + "; Fix" + ts + ":3 at " + p + "."},
		{"One text changed holds the sentence: Bar" + ts + ":5, :30 at " + w + ".", ""},
		{"Renamed: packages/a/src/Old" + ts + ":4 at " + w + ".", "Renamed: packages/a/src/New" + ts + ":4 at " + p + "."},
		{"A file is the same when all of it is: Fix" + ts + " at " + w + ".", "A file is the same when all of it is: Fix" + ts + " at " + p + "."},
		{"And not when it is not: Bar" + ts + " at " + w + ".", ""},
		{"A comparison: Bar" + ts + ":7 at " + p + ", :5 at " + w + ".", ""},
		{"A date: Bar" + ts + ":5, unchanged since matter.js " + w + ".", ""},
		{"The file is left open: (:8, `line8OfFile`) at " + w + ".", "The file is left open: (:10, `line8OfFile`) at " + p + "."},
		{"And nothing settles it: (:8) at " + w + ".", ""},
		{"Either file has the lines unmoved: Fix" + ts + ":3 beside New" + ts + ":4 and then :5 at " + w + ".", ""},
		{"Either file has them unmoved: Fix" + ts + ":3 beside Old" + ts + ":4 and then :5 at " + w + ".", "Either file has them unmoved: Fix" + ts + ":3 beside New" + ts + ":4 and then :5 at " + p + "."},
		{"No commit, left behind: `line9OfFile` (Bar" + ts + ":9).", "No commit, left behind: `line9OfFile` (Bar" + ts + ":11)."},
		{"No commit, in place: `line9OfFile` (Bar" + ts + ":11).", ""},
		{"connectedhomeip's Foo" + cpp + " — src/app/FooCluster" + cpp + ":2 at " + cw + ".", "connectedhomeip's Foo" + cpp + " — src/app/FooCluster" + cpp + ":3 at " + h + "."},
		{"chip's Foo" + cpp + ":6 at " + cw + ", and Bar" + ts + ":30 at " + w + ".", "chip's Foo" + cpp + ":7 at " + h + ", and Bar" + ts + ":30 at " + w + "."},
		{"A reader knows the file and the commit: the refusal (:12).", "A reader knows the file and the commit: the refusal (:13)."},
		{"Held: Bar" + ts + ":5 at " + w + ".", ""},
	}
	var in, want strings.Builder
	in.WriteString("package a\n")
	want.WriteString("package a\n")
	for _, l := range lines {
		if l.out == "" {
			l.out = l.in
		}
		fmt.Fprintf(&in, "\n// %s\n", l.in)
		fmt.Fprintf(&want, "\n// %s\n", l.out)
	}
	split := "var msg = \"As Bar" + ts + ":5 and \" +\n\t\"Bar" + ts + ":6 at " + w + " say\"\n"
	in.WriteString("\n" + split)
	want.WriteString("\n" + split)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "parity"), 0o750); err != nil {
		t.Fatal(err)
	}
	held, facts := filepath.Join(t.TempDir(), "held.tsv"), filepath.Join(t.TempDir(), "known.tsv")
	for name, body := range map[string]string{
		filepath.Join(root, "parity", "schema.json"): fmt.Sprintf(`{"matter": {"sourceCommit": %q}}`, pin),
		filepath.Join(root, "Makefile"):              "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
		filepath.Join(root, "a.go"):                  in.String(),
		held:                                         fmt.Sprintf("a.go:%d\twrong line\n", 1+2*len(lines)),
		facts:                                        fmt.Sprintf("a.go:%d\t:12\tsrc/app/FooCluster%s\t%s\n", 1+2*(len(lines)-1), cpp, cw),
	} {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "moves.json")
	if code, err := runMoves(root, matter, chip, held, facts, out, []string{was}, true, t.Output()); code != 0 {
		t.Fatalf("runMoves = %d, %v", code, err)
	}
	got, err := os.ReadFile(filepath.Join(root, "a.go"))
	if err != nil {
		t.Fatal(err)
	}
	g, x := strings.Split(string(got), "\n"), strings.Split(want.String(), "\n")
	for i := range x {
		if g[i] != x[i] {
			t.Errorf("line %d:\n got %s\nwant %s", i+1, g[i], x[i])
		}
	}
}

// TestChipNames: a name chip's tree does not settle is the file the Go file
// defines it for, writes out elsewhere, or names in full; two that differ
// decide nothing.
func TestChipNames(t *testing.T) {
	const cpp = ".c" + "pp"
	ix := newChipIndex(&gitTree{paths: []string{
		"a/Server" + cpp, "b/Server" + cpp, "c/EvseCluster" + cpp, "c/MeterCluster" + cpp, "c/pump-logic" + cpp,
	}})
	ments := []mention{
		{File: "p/defines.go", Kind: mentionChip, Path: "Cluster" + cpp, Defines: "c/EvseCluster" + cpp},
		{File: "p/defines.go", Kind: mentionChip, Path: "c/MeterCluster" + cpp},
		{File: "p/writes.go", Kind: mentionChip, Path: "b/Server" + cpp},
		{File: "p/longer.go", Kind: mentionChip, Path: "c/pump-logic" + cpp},
		{File: "q/two.go", Kind: mentionChip, Path: "c/EvseCluster" + cpp},
		{File: "q/two.go", Kind: mentionChip, Path: "c/MeterCluster" + cpp},
	}
	n := newChipNames(ments)
	for _, c := range []struct{ file, cited, want, rule string }{
		{"p/defines.go", "Cluster" + cpp, "c/EvseCluster" + cpp, ruleDefined},
		{"p/other.go", "Cluster" + cpp, "c/EvseCluster" + cpp, ruleDefined},
		{"p/writes.go", "Server" + cpp, "b/Server" + cpp, ruleNamed},
		{"p/other.go", "Server" + cpp, "", ruleBasename},
		{"p/longer.go", "logic" + cpp, "c/pump-logic" + cpp, ruleNamed},
		{"q/two.go", "Cluster" + cpp, "", ruleBasename},
	} {
		if got, rule, _ := n.resolve(ix, c.file, c.cited); got != c.want || rule != c.rule {
			t.Errorf("%s: %s = %q by %s, want %q by %s", c.file, c.cited, got, rule, c.want, c.rule)
		}
	}
}

// TestCheckBare: a bare line part means the file named last before it in its
// paragraph, at its sentence's commit or the one named last; one without a
// file, or beyond its end, is a finding.
func TestCheckBare(t *testing.T) {
	const ts, cpp = ".t" + "s", ".c" + "pp"
	matter, was := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("//\n", 40)})
	pin := commit(t, matter, map[string]string{"packages/a/src/Bar" + ts: strings.Repeat("//\n", 20)})
	chip, harness := gitInit(t, map[string]string{"src/Foo" + cpp: strings.Repeat("//\n", 10)})
	root := t.TempDir()
	src := "package a\n\n" +
		"// Bar" + ts + ":3 and :5 there. Then :30 is beyond its end.\n\n" +
		"// Bar" + ts + ":3 at " + was[:8] + ". The rest (:30) was there then.\n\n" +
		"// Nothing stands before :7 here.\n\n" +
		"// chip's Foo" + cpp + ":3, :11 too far; ours.go:4, :99 is not read.\n\n" +
		"// Bar" + ts + " and chip's Foo" + cpp + " at 6170af84, :99 of a commit not read.\n\n" +
		"var s = t[a :5]\n"
	for name, body := range map[string]string{
		"a.go": src, "Makefile": "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := readBare(root, pin, matter, chip, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []bareFindings{{File: "a.go", NoFile: 1, Beyond: 2}}; !slices.Equal(sum.files, want) || sum.read != 7 || sum.other != 2 {
		t.Errorf("%+v, want 7 read, 2 of another tree, %+v", sum, want)
	}
}
