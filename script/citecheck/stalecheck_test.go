// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// citecheckStaleRatchet is the number of citations stale.json lists: those
// that fit an earlier pin or harness commit and not the present one. Exact in both directions, as citecheckDriftRatchet: a
// new row is read, and its citation moved to the line the row names.
const citecheckStaleRatchet = 0

func TestCitecheckStaleOnRatchet(t *testing.T) {
	data, err := os.ReadFile("stale.json")
	if err != nil {
		t.Fatalf("read the committed stale.json: %v (regenerate with make cite-report)", err)
	}
	var rows []staleEntry
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatalf("stale.json does not parse: %v", err)
	}
	if len(rows) != citecheckStaleRatchet {
		t.Errorf("stale.json lists %d citations that fit an earlier commit and not the present one, the ratchet is %d: a new one is read and moved, a drop lowers citecheckStaleRatchet in the same commit", len(rows), citecheckStaleRatchet)
	}
}

// TestStaleAt: a range whose construct moved is found at its new line; one
// whose name still stands in the lines, whose construct is gone or stands
// twice, or that no earlier commit fits, is not stale.
func TestStaleAt(t *testing.T) {
	const p = "packages/a/src/Bar" + ts
	was := "const x = 1;\n\nfunction moved() {\n}\nfunction gone() {\n}\nfunction twice() {\n}\n"
	is := "const x = 1;\nconst y = 2;\nconst z = 3;\nconst w = 4;\n\n\nfunction twice() {\nfunction twice() {\n\nfunction moved() {\n}\n"
	dir, before := gitInit(t, map[string]string{p: was})
	pin := commit(t, dir, map[string]string{p: is})
	repo, err := openRepo(dir, "matter.js", "MATTERJS_DIR")
	if err != nil {
		t.Fatal(err)
	}
	defer repo.close()
	now, err := repo.at(pin)
	if err != nil {
		t.Fatal(err)
	}
	old, err := earlierTrees(repo, []string{before})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lo, hi int
		ident  string
		now    int
	}{
		{3, 4, "moved", 10},
		{5, 6, "gone", 0},
		{7, 8, "twice", 0},
		{1, 1, "x", 0},
		{3, 4, "other", 0},
	} {
		row, ok, err := staleAt(now, old, p, tc.lo, tc.hi, []string{tc.ident})
		if err != nil {
			t.Fatal(err)
		}
		if ok != (tc.now > 0) || row.Now != tc.now || ok && !strings.HasPrefix(before, row.Fits) {
			t.Errorf("%d-%d %s: %+v, %v; want line %d", tc.lo, tc.hi, tc.ident, row, ok, tc.now)
		}
	}
	body := []string{"class A {", "  run(", "  ) {", "    a();", "", "    b();", "  }", "  c();"}
	for _, tc := range []struct {
		at, to int
		want   bool
	}{{1, 5, true}, {1, 7, false}, {5, 1, false}} {
		if got := encloses(body, tc.at, tc.to); got != tc.want {
			t.Errorf("encloses %d, %d: %v", tc.at, tc.to, got)
		}
	}
	if _, err := earlierTrees(repo, []string{"0123456789abcdef"}); err == nil {
		t.Error("a clone without the earlier commit: no error")
	}
}

// TestWriteStale compares a module's citations of both sources with the
// commits followed before: the ones whose construct moved are listed in the
// order of the file, with the line it has now; one at another commit, bare,
// or in place is not. Its citations are spelt in pieces, as in
// TestCitecheckSecondTree.
func TestWriteStale(t *testing.T) {
	const cpp = ".c" + "pp"
	was := "const x = 1;\n\nfunction moved() {\n}\nfunction stays() {\n}\n"
	is := "const x = 1;\nconst y = 2;\nconst z = 3;\n\nfunction stays() {\n}\n\nfunction moved() {\n}\n"
	const ats, foo = "packages/a/src/Bar" + ts, "src/app/Foo" + cpp
	matter, before := gitInit(t, map[string]string{ats: was})
	pin := commit(t, matter, map[string]string{ats: is})
	chip, chipBefore := gitInit(t, map[string]string{foo: was})
	harness := commit(t, chip, map[string]string{foo: is})
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("parity/schema.json", `{"matter": {"sourceCommit": "`+pin+`"}}`)
	write("Makefile", "CHIP_TEST_IMAGE_COMMIT ?= "+harness+"\n")
	write("a.go", "package a\n\n"+
		"// matter.js "+ats+":3 (`moved`).\n\n"+
		"// matter.js "+ats+":5 (`stays`).\n\n"+
		"// matter.js "+ats+":3 (`moved`) at "+before[:8]+".\n\n"+
		"// matter.js "+ats+":99 (`moved`).\n\n"+
		"// chip's Foo"+cpp+":3 (`moved`).\n\n"+
		"// chip's Foo"+cpp+":5 (`stays`).\n\n"+
		"// chip's Foo"+cpp+":3 (`moved`) at "+chipBefore[:8]+".\n\n"+
		"// chip's None"+cpp+":3 (`moved`).\n")
	out := t.TempDir()
	followed := earlierCommits{matter: []string{before}, chip: []string{chipBefore}}
	stale := func(chipDir string) []staleEntry {
		t.Helper()
		if err := writeStale(root, matter, chipDir, out, followed); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(out, "stale.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rows []staleEntry
		if err := json.Unmarshal(data, &rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	ofMatter := staleEntry{File: "a.go", Line: 3, Citation: ats + ":3", Resolved: ats, Identifier: "moved", Fits: before[:8], Now: 8}
	ofChip := staleEntry{File: "a.go", Line: 11, Citation: "Foo" + cpp + ":3", Resolved: foo, Identifier: "moved", Fits: chipBefore[:8], Now: 8}
	if got := stale(chip); !slices.Equal(got, []staleEntry{ofMatter, ofChip}) {
		t.Errorf("stale\n%+v\nwant\n%+v\n%+v", got, ofMatter, ofChip)
	}
	if got := stale(""); !slices.Equal(got, []staleEntry{ofMatter}) {
		t.Errorf("without a chip clone %+v, want %+v", got, ofMatter)
	}
	none := strings.Repeat("0", 40)
	for name, tc := range map[string]struct {
		clone, chipClone string
		followed         earlierCommits
	}{
		"no matter.js clone":          {filepath.Join(out, "none"), "", followed},
		"no chip clone where named":   {matter, filepath.Join(out, "none"), followed},
		"matter.js without the pin":   {chip, "", followed},
		"chip without the harness":    {matter, matter, followed},
		"an unknown matter.js before": {matter, "", earlierCommits{matter: []string{none}}},
		"an unknown chip before":      {matter, chip, earlierCommits{chip: []string{none}}},
	} {
		if err := writeStale(root, tc.clone, tc.chipClone, out, tc.followed); !errors.Is(err, errEnv) {
			t.Errorf("%s: %v, want errEnv", name, err)
		}
	}
	write("a.go", "package a\n")
	if got := stale(chip); got == nil || len(got) != 0 {
		t.Errorf("no citation: %+v, want an empty list", got)
	}
	if err := writeStale(t.TempDir(), matter, chip, out, followed); err == nil {
		t.Error("a module without parity/schema.json was compared")
	}
}

// TestReadPinAndHarness: a schema that does not parse or names no commit is
// an error, and a module without a harness commit has none.
func TestReadPinAndHarness(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "parity"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{"{", `{"matter": {}}`} {
		if err := os.WriteFile(filepath.Join(root, "parity", "schema.json"), []byte(schema), 0o600); err != nil {
			t.Fatal(err)
		}
		if pin, err := readPin(root); err == nil {
			t.Errorf("%s: the pin %q", schema, pin)
		}
	}
	for _, makefile := range []string{"", "all:\n"} {
		if makefile != "" {
			if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte(makefile), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if h := readHarness(root); h != "" {
			t.Errorf("Makefile %q: the harness commit %q", makefile, h)
		}
	}
}
