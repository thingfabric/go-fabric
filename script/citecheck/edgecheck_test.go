// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// citecheckEdgeRatchet is the number of citations and bare line parts whose
// first line is a closing bracket, the end of a block comment or empty
// (edges.json). Exact in both directions, as citecheckDriftRatchet: a new
// one starts at the construct it means, a drop lowers it in the same commit.
//
// 746 at the first measurement, 0 after they were read.
const citecheckEdgeRatchet = 0

func TestCitecheckEdgesOnRatchet(t *testing.T) {
	data, err := os.ReadFile("edges.json")
	if err != nil {
		t.Fatalf("read the committed edges.json: %v (regenerate with make cite-report)", err)
	}
	var rows []edgeEntry
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatalf("edges.json does not parse: %v", err)
	}
	if len(rows) != citecheckEdgeRatchet {
		t.Errorf("edges.json lists %d references that start on a closing bracket, the end of a comment or an empty line, the ratchet is %d: a new one starts at the construct it means, a drop lowers citecheckEdgeRatchet in the same commit", len(rows), citecheckEdgeRatchet)
	}
	sum, err := os.ReadFile("summary.md")
	if err != nil {
		t.Fatal(err)
	}
	if row := fmt.Sprintf("| %s | %d |", edgeRow, citecheckEdgeRatchet); !strings.Contains(string(sum), row) {
		t.Errorf("summary.md lacks %q", row)
	}
}

// TestCitecheckEdges plants a reference on each line no range should start
// on, as a citation, a bare line part and a chip citation, beside ones that
// start well.
func TestCitecheckEdges(t *testing.T) {
	const cpp = ".c" + "pp"
	body := "function a() {\n\n});\n*/\nfunction b() {}\n"
	matter, pin := gitInit(t, map[string]string{"packages/a/src/Bar" + ts: body})
	chip, harness := gitInit(t, map[string]string{"src/Foo" + cpp: "{\n}\n"})
	root := t.TempDir()
	for name, src := range map[string]string{
		"a.go": "package a\n\n" +
			"// Bar" + ts + ":1-3, :2-5 and :5.\n\n" +
			"// Bar" + ts + ":3.\n\n" +
			"// chip's Foo" + cpp + ":1 and Foo" + cpp + ":2.\n",
		"Makefile": "CHIP_TEST_IMAGE_COMMIT ?= " + harness + "\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cites, ments, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := openRepo(matter, "matter.js", "MATTERJS_DIR")
	if err != nil {
		t.Fatal(err)
	}
	defer repo.close()
	tree, err := repo.at(pin)
	if err != nil {
		t.Fatal(err)
	}
	results := make([]result, 0, len(cites))
	for _, c := range cites {
		results = append(results, check(tree, c))
	}
	sum := summarise(pin, results)
	if sum.bareParts, err = readBare(root, pin, matter, chip, ments); err != nil {
		t.Fatal(err)
	}
	if _, sum.chip, err = checkChip(chip, harness, ments, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	edges := sum.allEdges()
	got := make([]string, 0, len(edges))
	for _, e := range edges {
		got = append(got, fmt.Sprintf("%d %s %s", e.Line, e.Citation, e.Starts))
	}
	want := []string{"3 2-5 " + edgeEmpty, "5 Bar" + ts + ":3 " + edgeBracket, "7 Foo" + cpp + ":2 " + edgeBracket}
	if !slices.Equal(got, want) {
		t.Errorf("edges %q, want %q", got, want)
	}
	if e := edgeOf(strings.Split(body, "\n"), 4); e != edgeComment {
		t.Errorf("edgeOf the end of a comment: %q", e)
	}
}
