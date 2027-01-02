// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
	"thingfabric.dev/go-fabric/script/headercheck/structure"
)

// headercheckListsRatchet is how many rows of lists.tsv are portions in a file
// that has not the notice yet. It is exact: a file that gets the notice, or a
// list written in an order of its own, lowers it in the same commit.
const headercheckListsRatchet = 0

func TestHeadercheckListsOnRatchet(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	rows, err := readLists(root)
	if err != nil {
		t.Fatal(err)
	}
	portions := 0
	for _, r := range rows {
		if r.verdict == portionVerdict {
			portions++
		}
		if _, err := os.Stat(filepath.Join(root, r.path)); err != nil {
			t.Errorf("%s: %v", listsFile, err)
		}
	}
	if portions != headercheckListsRatchet {
		t.Errorf("%s holds %d portions without the notice, the ratchet is %d", listsFile, portions, headercheckListsRatchet)
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(listsFile)))
	if err != nil {
		t.Fatal(err)
	}
	if text := listsText(rows); text != string(raw) {
		t.Errorf("%s is not as the program writes it", listsFile)
	}
}

// listNamesOf are names no other file has, and in no order of the alphabet.
var listNamesOf = []string{"walrusTide", "copperGate", "velvetStorm", "amberQuill", "nickelFrost", "basaltRiver", "tulipEngine", "granitePulse"}

// input is a module of one file, a matter.js of the given sources and a
// connectedhomeip of 200 files.
func input(mine string, sources ...string) *listInput {
	in := &listInput{bits: listBits, noted: func(string, fileheader.Source) bool { return false }, mine: []structure.Source{{Name: "a.go", Text: mine}}}
	add := func(src fileheader.Source, name, text string) {
		in.sources = append(in.sources, structure.Source{Name: name, Text: text})
		in.source = append(in.source, src)
	}
	for i, text := range sources {
		add(fileheader.MatterJS, fmt.Sprintf("packages/x/src/S%d.ts", i), text)
	}
	for i := range 200 { // what the weight of a name is measured against
		add(fileheader.CHIP, fmt.Sprintf("src/f%d.cpp", i), fmt.Sprintf("enum E {\n  kFiller%d,\n  kOther%d,\n};\n", i, i))
	}
	return in
}

func goList(names []string) string {
	return "package a\n\nvar x = T{\n\t" + strings.Join(names, ": 0,\n\t") + ": 0,\n}\n"
}

func tsList(names []string) string {
	return "export interface T {\n    " + strings.Join(names, ": number;\n    ") + ": number;\n}\n"
}

func TestCarriedLists(t *testing.T) {
	t.Parallel()
	swapped := slices.Clone(listNamesOf)
	swapped[3], swapped[4] = swapped[4], swapped[3]
	between := slices.Insert(slices.Clone(listNamesOf), 4, "ownThing", "ownOther")
	backwards := slices.Clone(listNamesOf)
	slices.Reverse(backwards)
	sorted := slices.Sorted(slices.Values(listNamesOf))
	upper, methods := make([]string, len(listNamesOf)), make([]string, len(listNamesOf))
	for i, n := range listNamesOf {
		upper[i], methods[i] = otherCase(n), strings.ToUpper(n[:1])+n[1:]
	}
	source := tsList(listNamesOf)
	for _, tc := range []struct {
		name, mine, source string
		members            int
	}{
		{"taken over", goList(listNamesOf), source, 8},
		{"two swapped", goList(swapped), source, 7},
		{"in another case", goList(upper), source, 8},
		{"with others between", goList(between), source, 8},
		{"backwards", goList(backwards), source, 0},
		{"by the alphabet", goList(sorted), tsList(sorted), 0},
		{"four of them", goList(listNamesOf[:4]), source, 0},
		{"methods", "package a\n\ntype T interface {\n\tGet" + strings.Join(methods, "() int\n\tGet") + "() int\n}\n", source, 8},
		{"numbers", "package a\n\nvar x = []int{4711, 815, 23571, 99123, 5150, 1701}\n", "const x = [4711, 815, 23571, 99123, 5150, 1701];\n", 6},
		{"numbers that count", "package a\n\nvar x = []int{4711, 4712, 4713, 4714, 4715, 4716}\n", "const x = [4711, 4712, 4713, 4714, 4715, 4716];\n", 0},
	} {
		got, _ := input(tc.mine, tc.source).carriedLists()
		n := 0
		if len(got) > 0 {
			n = len(got[0].Pairs)
		}
		if n != tc.members || len(got) > 1 {
			t.Errorf("%s: %d members in %v, want %d", tc.name, n, got, tc.members)
		}
	}
	// The order of the data model, that of the other project and the notice of the
	// project each leave none.
	model := input(goList(listNamesOf), source)
	entries := make([]string, len(listNamesOf))
	for i, n := range listNamesOf {
		entries[i] = `{"name":"` + n + `"}`
	}
	if err := json.Unmarshal([]byte(`{"attributes":[`+strings.Join(entries, ",")+`]}`), &model.model); err != nil {
		t.Fatal(err)
	}
	both := input(goList(listNamesOf), source)
	both.sources[5].Text = "enum E {\n  " + strings.Join(listNamesOf, ",\n  ") + ",\n};\n"
	noted := input(goList(listNamesOf), source)
	noted.noted = func(file string, src fileheader.Source) bool { return file == "a.go" && src == fileheader.MatterJS }
	for name, in := range map[string]*listInput{"model": model, "both projects": both, "noted": noted} {
		if got, _ := in.carriedLists(); len(got) > 0 {
			t.Errorf("%s: %v", name, &got[0])
		}
	}
	// The same list in two source files is one.
	if got, _ := input(goList(listNamesOf), source, "\n"+source).carriedLists(); len(got) != 1 {
		t.Errorf("a list two source files have is found %d times", len(got))
	}
}

func TestListPlants(t *testing.T) {
	t.Parallel()
	_, rates := input("package a\n", tsList(listNamesOf), tsList(slices.Sorted(slices.Values(listNamesOf)))).carriedLists()
	if len(rates) != len(listPlants) {
		t.Errorf("rates of %d kinds, want %d: %v", len(rates), len(listPlants), rates)
	}
	for k, r := range rates {
		if r != (rate{1, 1}) {
			t.Errorf("%v: %v", k, r)
		}
	}
	for _, tc := range [][2]string{{"walrusTide", "WALRUS_TIDE"}, {"WALRUS_TIDE", "WalrusTide"}, {"_x", "X"}} {
		if got := otherCase(tc[0]); got != tc[1] {
			t.Errorf("%s in another case is %s, want %s", tc[0], got, tc[1])
		}
	}
}

// TestHoldLists: a list nobody read is a finding, a row is for its list also when
// its edges moved, and a write drops the rows without one.
func TestHoldLists(t *testing.T) {
	t.Parallel()
	found, _ := input(goList(listNamesOf), tsList(listNamesOf)).carriedLists()
	if len(found) != 1 {
		t.Fatalf("%d lists", len(found))
	}
	row := found[0].row(noVerdict, "read")
	short, other := row, row
	short.members = row.members[1:]
	other.members = []string{"some", "thing", "else"}
	light := slices.Clone(found)
	light[0].Bits = listBits
	compared := []fileheader.ComparedRow{{Row: fileheader.Row{Path: "a.go", Source: fileheader.MatterJS, File: found[0].Source}}}
	for _, tc := range []struct {
		name     string
		found    []carriedList
		rows     []listRow
		compared []fileheader.ComparedRow
		mode     overlapMode
		findings int
		after    []listRow
	}{
		{"unread", found, nil, nil, overlapMode{}, 1, nil},
		{"read", found, []listRow{row}, nil, overlapMode{}, 0, []listRow{row}},
		{"an edge moved", found, []listRow{short}, nil, overlapMode{}, 0, []listRow{short}},
		{"another list", found, []listRow{other}, nil, overlapMode{}, 2, []listRow{other}},
		{"a list no longer measured", nil, []listRow{row}, nil, overlapMode{}, 0, []listRow{row}},
		{"a list no longer measured, an update", nil, []listRow{row}, nil, overlapMode{update: true}, 0, []listRow{row}},
		{"a list that is gone", nil, []listRow{other}, nil, overlapMode{}, 1, []listRow{other}},
		{"another list, an update", found, []listRow{other, row}, nil, overlapMode{update: true}, 0, []listRow{row}},
		{"unread, an update", found, nil, nil, overlapMode{update: true}, 1, nil},
		{"unread, accepted", found, nil, nil, overlapMode{accept: "read"}, 0, []listRow{row}},
		{"compared", found, nil, compared, overlapMode{}, 0, nil},
		{"too light to be read", light, nil, nil, overlapMode{}, 0, nil},
	} {
		root := t.TempDir()
		name := filepath.Join(root, filepath.FromSlash(listsFile))
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(listsText(tc.rows)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a.go"), []byte(goList(listNamesOf)), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		findings, err := holdLists(&out, root, tc.found, tc.compared, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		after, err := readLists(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != tc.findings || listsText(after) != listsText(tc.after) {
			t.Errorf("%s: %q, want %d; the record is\n%s", tc.name, findings, tc.findings, listsText(after))
		}
	}
	if rows, err := readLists(t.TempDir()); err != nil || rows != nil {
		t.Errorf("no record: %v, %v", rows, err)
	}
	if _, err := parseLists("a.go\tmatter.js\tx.ts\tperhaps\tone two\twhy\n"); err == nil {
		t.Error("a verdict that is none was accepted")
	}
}

func TestFromModel(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"packages/model/src/standard/elements/x.ts": true, "src/python_testing/TC_X.py": true, "packages/model/src/aspects/Access.ts": false, "src/app/x.cpp": false} {
		if fromModel(name) != want {
			t.Errorf("fromModel(%s) = %v", name, !want)
		}
	}
}
