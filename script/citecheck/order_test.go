// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// ts is the extension of the made-up files, apart from their names so that
// the check of this module reads no citation here.
const ts = ".t" + "s"

// TestArtefactOrder: the artefacts list their rows by file, line and
// citation, whatever order they were found in, so a diff shows what moved.
func TestArtefactOrder(t *testing.T) {
	want := []driftEntry{
		{File: "a.go", Line: 3, Citation: "X" + ts + ":1"},
		{File: "a.go", Line: 3, Citation: "Y" + ts + ":1"},
		{File: "a.go", Line: 9, Citation: "X" + ts + ":1"},
		{File: "b.go", Line: 1, Citation: "X" + ts + ":1"},
	}
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a shuffle in a test
	for range 20 {
		drift := slices.Clone(want)
		rng.Shuffle(len(drift), func(i, j int) { drift[i], drift[j] = drift[j], drift[i] })
		hard := make([]chipHard, 0, len(drift))
		for _, d := range drift {
			hard = append(hard, chipHard{File: d.File, Line: d.Line, Citation: d.Citation})
		}
		sortDrift(drift)
		sortHard(hard)
		for i, w := range want {
			if d := drift[i]; d.File != w.File || d.Line != w.Line || d.Citation != w.Citation {
				t.Fatalf("drift row %d is %+v, want %+v", i, d, w)
			}
			if h := hard[i]; h.File != w.File || h.Line != w.Line || h.Citation != w.Citation {
				t.Fatalf("hard row %d is %+v, want %+v", i, h, w)
			}
		}
	}
}

// TestApplyEdits: the edits of a file are applied from its end, and a file
// whose text is not the one that was read is left as it is.
func TestApplyEdits(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a.go")
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		data, err := os.ReadFile(file) //nolint:gosec // G304: the test's own file
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write("X" + ts + ":1 and X" + ts + ":20")
	edits := []edit{
		{File: "a.go", Line: 1, Off: 5, Old: "1", New: "100"},
		{File: "a.go", Line: 1, Off: 16, Old: "20", New: "2"},
	}
	if err := applyEdits(root, edits); err != nil {
		t.Fatal(err)
	}
	if got := read(); got != "X"+ts+":100 and X"+ts+":2" {
		t.Fatalf("after the edits: %q", got)
	}
	write("another text of the file")
	if err := applyEdits(root, edits); err == nil {
		t.Error("an edit whose text is gone was applied")
	}
	if got := read(); got != "another text of the file" {
		t.Errorf("a refused edit changed the file: %q", got)
	}
	if err := applyEdits(root, []edit{{File: "gone.go", Off: 0, Old: "1", New: "2"}}); err == nil {
		t.Error("an edit of a file that is not there was applied")
	}
}

// TestEditAt: a text that does not stand together in the file has no edit.
func TestEditAt(t *testing.T) {
	var together, apart segment
	together.add("X"+ts+":12", 4, 40, "")
	if e, ok := editAt("a.go", together, 5, 7, "13"); !ok || e.Off != 45 || e.Old != "12" || e.Line != 4 {
		t.Errorf("editAt = %+v, %v", e, ok)
	}
	apart.add("X"+ts+":12", 4, noOffset, "")
	if _, ok := editAt("a.go", apart, 5, 7, "13"); ok {
		t.Error("a text without a place got an edit")
	}
}

// TestNearest: the occurrence a drift row names is the one closest to the
// citation, before it or after it; none is 0.
func TestNearest(t *testing.T) {
	for _, c := range []struct {
		lines    []int
		to, want int
	}{{nil, 10, 0}, {[]int{2, 9, 40}, 10, 9}, {[]int{2, 13, 40}, 10, 13}, {[]int{40}, 10, 40}} {
		if got := nearest(c.lines, c.to); got != c.want {
			t.Errorf("nearest(%v, %d) = %d, want %d", c.lines, c.to, got, c.want)
		}
	}
}

// TestReadHeld: the lines a run must not touch come from a table's first
// column; a table that is not there is an error, no table is none.
func TestReadHeld(t *testing.T) {
	name := filepath.Join(t.TempDir(), "held.tsv")
	if err := os.WriteFile(name, []byte("a.go:3\tread\na.go:9\tread\nb.go:1\tread\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := readHeld(name)
	if err != nil || !slices.Equal(held["a.go"], []int{3, 9}) || !slices.Equal(held["b.go"], []int{1}) {
		t.Errorf("readHeld = %v, %v", held, err)
	}
	if held, err := readHeld(""); err != nil || len(held) != 0 {
		t.Errorf("without a table: %v, %v", held, err)
	}
	if _, err := readHeld(name + ".gone"); err == nil {
		t.Error("a table that is not there was read")
	}
}
