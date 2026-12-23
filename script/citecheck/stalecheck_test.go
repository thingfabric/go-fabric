// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"os"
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
