// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// headercheckOpen are the open cells of the ledger, by check: files a check
// found something in, or did not look at. Exact in both directions; a file
// that is reworded, declared or read lowers its number in the same commit, and
// no change raises one. `go run ./script/headercheck -ledger` lists them.
var headercheckOpen = [checks]int{classCheck: 0, textCheck: 0, structureCheck: 0, noticeCheck: 0, wordingCheck: 0, specCheck: 0}

// moduleStanding is this repository's standing, read once for the tests that
// hold it: reading the tree takes most of their time under the race detector.
var moduleStanding = sync.OnceValues(func() (*standing, error) { return readStanding(filepath.Join("..", "..")) })

func TestHeadercheckLedger(t *testing.T) {
	t.Parallel()
	s, err := moduleStanding()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ledger()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(s.names) {
		t.Errorf("the ledger has %d rows, git tracks %d files", len(rows), len(s.names))
	}
	for c, n := range count(rows) {
		if n[open] == headercheckOpen[c] {
			continue
		}
		t.Errorf("%s: %d open files, the ratchet is %d", check(c), n[open], headercheckOpen[c]) //nolint:gosec // G115: an index of the checks
		if n[open] < headercheckOpen[c] {
			continue
		}
		for i, named := 0, 0; i < len(rows) && named < 20; i++ {
			if cell := rows[i].cells[c]; cell.state == open {
				t.Logf("%s: %s", rows[i].name, cell.why)
				named++
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.reads)) {
		if !s.tree.Has(name) {
			t.Errorf("%s: %s is gone", fileheader.ReadsFile, name)
		}
	}
}

// TestLedgerStates: what each check says of a file, right and wrong.
func TestLedgerStates(t *testing.T) {
	t.Parallel()
	const (
		x        = "packages/x/src/X.ts"
		declared = "// Structure: parallel to " + x + " (matter.js) — "
		lifts    = declared + "pin lifts are followed function by function.\n\n"
		function = "func a() { b() }\n"
	)
	root, _, put, _ := fixture(t)
	files := map[string]string{
		"a/plain.go":      "package a\n\n" + function,
		"a/text.go":       "package a\n\n// A port of matter.js X.ts.\n\n" + function,
		"a/measured.go":   "package a\n\n" + function,
		"a/declared.go":   lifts + "package a\n\n" + function,
		"a/nothing.go":    lifts + "package a\n\n" + function,
		"a/notest.go":     declared + "the order of its steps is the behaviour, held by TestGone.\n\npackage a\n\n" + function,
		"a/read.go":       "package a\n\n" + function,
		"a/noreason.go":   "package a\n\n" + function,
		"a/stale.go":      "package a\n\n" + function,
		"a/staleown.go":   "package a\n\n" + function,
		"a/layout.go":     "package a\n\n" + function,
		"a/untrue.go":     "package a\n\n// A port of matter.js X.ts.\n\n" + function,
		"a/true.go":       "package a\n\n// A port of matter.js X.ts.\n\n" + function,
		"a/case_test.go":  "// Cases of matter.js packages/x/test/XTest.ts.\npackage a\n\n" + function,
		"a/said_test.go":  "package a\n\n" + function,
		"a/named_test.go": "// Cases of matter.js packages/x/test/XTest.ts.\npackage a\n\n" + function,
		"a/run.sh":        "exit\n",
		"a/seen.sh":       "exit 0\n",
		"a/page.md":       "Text.\n",
		"a/judges.md":     "The server of matter.js is clumsy here.\n",
	}
	hash := func(name string) string { return fileheader.CodeHash(name, []byte(goHead+files[name])) }
	hash0 := func(name string) string { return fileheader.CodeHash(name, []byte(files[name])) }
	for name, text := range files {
		if strings.HasSuffix(name, ".go") {
			text = goHead + text
		}
		put(name, text)
	}
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\tdata\n*.tsv\theader,overlap\tdata\tdata\n*.txt\theader,overlap\tdata\tdata\nMakefile\theader\tdata\ttest\n*.md\theader\town\tpages\n")
	pair := "\tmatter.js\t" + x + "\tnames\n"
	put(parallelFile, "a/measured.go"+pair+"a/declared.go"+pair+"a/notest.go"+pair+"a/read.go"+pair+"a/noreason.go"+pair+"a/layout.go"+pair)
	reads := func(rows ...string) { put(fileheader.ReadsFile, strings.Join(rows, "\n")+"\n") }
	row := func(name, hash, class, source, reason string) string {
		return strings.Join([]string{name, hash, class, "matter.js", source, "whole", reason}, "\t")
	}
	reads(row("a/read.go", hash("a/read.go"), "own", x, "two of the names are the protocol's"),
		row("a/noreason.go", hash("a/noreason.go"), "own", x, "-"),
		row("a/stale.go", "0", "parallel structure", x, "-"),
		row("a/staleown.go", "0", "own", x, "-"),
		row("a/layout.go", hash("a/layout.go"), "protocol layout", x, "the fields of the message in their order, §4.13.2"),
		row("a/untrue.go", hash("a/untrue.go"), "mirrors behaviour", x, "-"),
		row("a/true.go", hash("a/true.go"), "parallel structure", x, "-"),
		row("a/case_test.go", hash("a/case_test.go"), "own", x, "-"),
		row("a/seen.sh", hash0("a/seen.sh"), "own", "-", "-"),
		row("a/named_test.go", hash("a/named_test.go"), "mirrors behaviour", "packages/x/test/XTest.ts", "it names the test whose cases it follows"),
		row("a/said_test.go", hash("a/said_test.go"), "ported test", "packages/x/test/XTest.ts", "-"))
	run := `{"carriedRuns":{"a/text.go":[{"hash":"h","words":10,"source":"matter.js","file":"` + x + `"}]},"carriedShort":{},"carriedTexts":{}}`
	put(snapshotFile, run)

	want := map[string][checks]state{
		"a/plain.go":         {measured, measured, measured, notApplicable, measured, open},
		"a/text.go":          {measured, open, measured, open, measured, open},
		"a/measured.go":      {measured, measured, open, notApplicable, measured, open},
		"a/declared.go":      {measured, measured, measured, open, measured, open},
		"a/nothing.go":       {measured, measured, open, open, measured, open},
		"a/notest.go":        {measured, measured, open, open, measured, open},
		"a/read.go":          {read, measured, read, notApplicable, measured, open},
		"a/noreason.go":      {read, measured, open, notApplicable, measured, open},
		"a/stale.go":         {measured, measured, open, notApplicable, measured, open},
		"a/staleown.go":      {measured, measured, measured, notApplicable, measured, open},
		"a/layout.go":        {read, measured, read, notApplicable, measured, open},
		"a/untrue.go":        {open, measured, read, open, measured, open},
		"a/true.go":          {read, measured, open, open, measured, open},
		"a/case_test.go":     {open, measured, read, open, measured, open},
		"a/said_test.go":     {open, measured, read, notApplicable, measured, open},
		"a/run.sh":           {measured, measured, open, notApplicable, measured, open},
		"a/seen.sh":          {read, measured, read, notApplicable, measured, open},
		"a/named_test.go":    {read, measured, read, open, measured, open},
		"a/page.md":          {measured, measured, notApplicable, notApplicable, measured, open},
		"a/judges.md":        {measured, measured, notApplicable, notApplicable, open, open},
		"parity/schema.json": {measured, notApplicable, notApplicable, notApplicable, notApplicable, open},
	}
	put(fileheader.WordsFile, "clumsy\tstate the behaviour\n")
	put(fileheader.NoticesPage, "none\n")
	check := func() {
		t.Helper()
		s, err := readStanding(root)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := s.ledger()
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, r := range rows {
			cells, ok := want[r.name]
			if !ok {
				continue
			}
			seen++
			for c, got := range r.cells {
				if got.state != cells[c] {
					t.Errorf("%s: column %d is %s (%s), want %s", r.name, c, got.state, got.why, cells[c])
				}
			}
		}
		if seen != len(want) {
			t.Errorf("%d of %d files are in the ledger", seen, len(want))
		}
	}
	check()
	// The notices name the source: every such cell closes.
	put(fileheader.NoticesPage, "matter.js\n")
	for name, cells := range want {
		if cells[noticeCheck] == open {
			cells[noticeCheck] = measured
			want[name] = cells
		}
	}
	check()
	// The comparison with a stand-in for the specification closes the cells of
	// the text it finds nothing in.
	if err := runSpecText(&bytes.Buffer{}, root, standIn(t), true); err != nil {
		t.Fatal(err)
	}
	for name, cells := range want {
		cells[specCheck] = measured
		want[name] = cells
	}
	check()
	// An exemption for the words makes the run a read one, a file of an unknown
	// type has no class and no text, and a page that changed is to be compared
	// with the specification again.
	put(exemptFile, "a/text.go\tmatter.js\t"+x+"\th\ta quotation\n")
	put("a/new.xyz", "?")
	put("a/page.md", "Another text.\n")
	changed := want["a/page.md"]
	changed[specCheck] = open
	want["a/page.md"] = changed
	cells := want["a/text.go"]
	cells[textCheck] = read
	want["a/text.go"], want["a/new.xyz"] = cells, [checks]state{open, open, notApplicable, notApplicable, notApplicable, open}
	check()
}

// TestHalfRead: a row that says that a part of its file was not read leaves the
// file open, in each of the three records of reads.
func TestHalfRead(t *testing.T) {
	t.Parallel()
	for reason, half := range map[string]bool{
		"lines 1-9; load and store not compared":                               true,
		"lines 1-9; the table was never read":                                  true,
		"lines 1-9; not yet been read, the rest is own":                        true,
		"lines 1-9, the table unread":                                          true,
		"lines 1-9: the names are the protocol's, read whole":                  false,
		"lines 1-9: the steps do not follow it":                                false,
		"lines 1-9: a value that cannot be read is an error there, a nil here": false,
	} {
		for _, file := range []string{fileheader.ReadsFile, fileheader.DecidedFile, fileheader.ComparedFile} {
			root := t.TempDir()
			for _, name := range []string{fileheader.ReadsFile, fileheader.DecidedFile, fileheader.ComparedFile} {
				text := "# path\tnot read\n"
				if name == file {
					text += "a/x.go\tkey\t" + reason + "\n"
				}
				p := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readHalfRead(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, found := got["a/x.go"]; found != half || len(got) > 1 {
				t.Errorf("%s: %q: %v, want found %v", file, reason, got, half)
			}
		}
	}
	cell, err := (&standing{halfRead: map[string]string{"a/x.go": "why"}}).classCell("a/x.go")
	if err != nil || cell.state != open {
		t.Errorf("the cell is %v, %v", cell, err)
	}
}

// TestParallelsEndToEnd: a file closely parallel to a source file has its row
// in the record, and a new one a declaration or a read.
func TestParallelsEndToEnd(t *testing.T) {
	t.Parallel()
	root, dirs, put, commit := fixture(t)
	names := []string{"Advance", "Settle", "DrainAll", "Requeue", "Overtake"}
	var ts, src strings.Builder
	for _, n := range names {
		ts.WriteString("export function " + strings.ToLower(n[:1]) + n[1:] + "(a) {\n    a.b();\n}\n")
		src.WriteString("func " + n + "(a int) { b(a) }\n")
	}
	pin := amend(t, dirs[fileheader.MatterJS], "packages/x/src/P.ts", ts.String())
	put("parity/schema.json", `{"matter":{"sourceCommit":"`+pin+`"}}`)
	file := func(head string) {
		put("a/p.go", goHead+head+"package a\n\n// See matter.js P."+"ts:1.\n\n"+src.String())
	}
	run := func(step string, mode overlapMode, want ...string) {
		t.Helper()
		var out bytes.Buffer
		err := runOverlap(&out, root, dirs, mode)
		if (err != nil) != (len(want) > 0) {
			t.Errorf("%s: err = %v, want findings %q\n%s", step, err, want, out.String())
		}
		for _, w := range want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%s: no %q in\n%s", step, w, out.String())
			}
		}
	}
	commit()
	const undeclared = "a/p.go is closely parallel to a source file"
	file("")
	put(parallelFile, parallelHead+"\n")
	commit()
	commit()
	run("a new pair", overlapMode{}, "the measured pairs of a/p.go are", undeclared)
	run("recorded", overlapMode{update: true}, undeclared)
	raw, err := os.ReadFile(filepath.Join(root, parallelFile))
	if err != nil || !strings.Contains(string(raw), "a/p.go\tmatter.js\tpackages/x/src/P.ts\tnames, order\n") {
		t.Fatalf("the record is %q (%v)", raw, err)
	}
	file("// Structure: parallel to packages/x/src/P.ts (matter.js) — pin lifts are followed function by function.\n\n")
	run("declared", overlapMode{})
	file("")
	text := goHead + "package a\n\n// See matter.js P." + "ts:1.\n\n" + src.String()
	read := func(why string) {
		put(fileheader.ReadsFile, "a/p.go\t"+fileheader.CodeHash("a/p.go", []byte(text))+"\town\tmatter.js\tpackages/x/src/P.ts\twhole\t"+why+"\n")
	}
	read("the names are the commands of the cluster") // of which source file, for the order
	run("read, the source file not named", overlapMode{}, undeclared)
	read("P.ts: the names are the commands of the cluster")
	run("read", overlapMode{})
	put(fileheader.ReadsFile, "")
	put("a/p.go", goHead+"package a\n")
	run("gone", overlapMode{}, "a/p.go has no measured pair any more")
	run("the update takes it out", overlapMode{update: true})
	run("clean", overlapMode{})
	put(fileheader.ComparedFile, "a/p.go\tmatter.js\tpackages/x/src/Gone.ts\t1-2\tportion\tthe loop\n")
	run("a file the source does not have", overlapMode{}, "matter.js has no packages/x/src/Gone.ts at its commit")
}
