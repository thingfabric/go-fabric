// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// headercheckRunsRatchet is the number of carried runs the committed
// overlap.json holds. It is exact, checked in both directions, as
// citecheckDriftRatchet is: a drop lowers it in the same commit. A rise is
// a comment to write in own words; one that has to be taken (a file
// renamed, a source that adopted the words at a pin lift) is an edit here
// and in overlap.json with its reason in the commit.
const headercheckRunsRatchet = 1074

func TestHeadercheckRunsOnRatchet(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	s, err := readSnapshot(filepath.Join(root, filepath.FromSlash(snapshotFile)))
	if err != nil {
		t.Fatal(err)
	}
	if got := total(s.CarriedRuns); got != headercheckRunsRatchet {
		t.Errorf("overlap.json holds %d carried runs, the ratchet is %d: a drop lowers headercheckRunsRatchet in the same commit, a rise is a comment to write in own words", got, headercheckRunsRatchet)
	}
	for name, n := range s.CarriedRuns {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("overlap.json names %s: %v", name, err)
		}
		if n <= 0 {
			t.Errorf("overlap.json gives %s %d runs", name, n)
		}
	}
}

const (
	sentence = "one two three, four five six (seven) eight nine ten eleven"
	other    = "alpha beta gamma delta epsilon zeta eta theta iota kappa"
)

func measure(named fileheader.Sources, comment string) []run {
	c := newCorpus()
	c.add("a.go", []fileheader.Block{{Line: 7, Text: comment}})
	c.match(fileheader.MatterJS, "packages/x/src/X.ts", "/**\n * One two three four five six\n * seven eight nine ten eleven.\n */\nx();\n// "+other+"\n")
	c.match(fileheader.CHIP, "src/x.cpp", "// "+other+"\n")
	return c.runs(func(string) fileheader.Sources { return named })
}

// TestRuns: a run is a maximal shared stretch of runWords words or more
// within one comment block on both sides.
func TestRuns(t *testing.T) {
	t.Parallel()
	mjs := fileheader.Sources{fileheader.MatterJS: true}
	for _, tc := range []struct {
		name, comment string
		want          int
	}{
		{"none", "a comment of its own", 0},
		{"numbers", "1.4 1.4.1 1.5 1.6 0x01 2 3 4 5 6 7 8", 0},
		{"nine words", "one two three four five six seven eight nine and more", 0},
		{"ten words", "so one two three four five six seven eight nine ten", 1},
		{"one longer stretch", sentence, 1},
		{"two stretches", sentence + " and " + other, 2},
	} {
		if got := measure(mjs, tc.comment); len(got) != tc.want {
			t.Errorf("%s: %d runs, want %d: %v", tc.name, len(got), tc.want, got)
		}
	}
	// A run in two sources is one run, of the one the file names.
	for _, src := range []fileheader.Source{fileheader.MatterJS, fileheader.CHIP} {
		var named fileheader.Sources
		named[src] = true
		if got := measure(named, other); len(got) != 1 || got[0].source != src || !got[0].named {
			t.Errorf("a file naming %s has %v, want one run of it", src, got)
		}
	}
	if got := measure(fileheader.Sources{}, other); len(got) != 1 || got[0].source != fileheader.MatterJS || got[0].named {
		t.Errorf("a file naming no source has %v, want one unnamed run of matter.js", got)
	}
}

// TestJudge: an unnamed run is a finding, an exemption covers its source
// only, and an exemption without a run is a finding.
func TestJudge(t *testing.T) {
	t.Parallel()
	named, unnamed := measure(fileheader.Sources{fileheader.MatterJS: true}, sentence), measure(fileheader.Sources{}, sentence)
	for _, tc := range []struct {
		name   string
		found  []run
		exempt []exemption
		want   int
	}{
		{"named", named, nil, 0},
		{"unnamed", unnamed, nil, 1},
		{"exempt", unnamed, []exemption{{"a.go", "matter.js"}}, 0},
		{"exempt for another source", unnamed, []exemption{{"a.go", "connectedhomeip"}}, 2},
		{"needless exemption", named, []exemption{{"a.go", "matter.js"}}, 1},
	} {
		findings, counts := judge(tc.found, tc.exempt)
		if len(findings) != tc.want {
			t.Errorf("%s: findings %q, want %d", tc.name, findings, tc.want)
		}
		if counts["a.go"] != 1 {
			t.Errorf("%s: %d runs counted, want 1 whatever the attribution", tc.name, counts["a.go"])
		}
	}
}

// TestSnapshotDirections: a rise and a new file are failures an update
// does not take, a drop is a stale snapshot an update lowers.
func TestSnapshotDirections(t *testing.T) {
	t.Parallel()
	s := snapshot{CarriedRuns: map[string]int{"a.go": 2, "b.go": 1}}
	for _, tc := range []struct {
		name         string
		now          map[string]int
		rises, drops int
		lowered      map[string]int
	}{
		{"same", map[string]int{"a.go": 2, "b.go": 1}, 0, 0, map[string]int{"a.go": 2, "b.go": 1}},
		{"rise", map[string]int{"a.go": 3, "b.go": 1}, 1, 0, map[string]int{"a.go": 2, "b.go": 1}},
		{"new file", map[string]int{"a.go": 2, "b.go": 1, "c.go": 1}, 1, 0, map[string]int{"a.go": 2, "b.go": 1}},
		{"drop", map[string]int{"a.go": 1}, 0, 2, map[string]int{"a.go": 1}},
		{"rise under a drop of the total", map[string]int{"b.go": 2}, 1, 1, map[string]int{"b.go": 1}},
	} {
		rises, drops := s.compare(tc.now)
		if len(rises) != tc.rises || len(drops) != tc.drops {
			t.Errorf("%s: rises %q, drops %q, want %d and %d", tc.name, rises, drops, tc.rises, tc.drops)
		}
		if got := s.lowered(tc.now).CarriedRuns; len(got) != len(tc.lowered) || total(got) != total(tc.lowered) {
			t.Errorf("%s: lowered to %v, want %v", tc.name, got, tc.lowered)
		}
	}
}

const notices = "# source\tfile, * for every other one\tcopyright notices of its header\n" +
	"matter.js\t*\t2022-2026 Matter.js Authors\nmatterjs-server\t*\t2025-2026 Open Home Foundation\n" +
	"zigbee-herdsman-converters\t*\t2018 Koen Kanters\naioesphomeapi\t*\t2018 Otto Winter\n"

// fixture is a module and the clones of its three sources, each a git
// repository.
func fixture(t *testing.T) (root string, dirs clones, put func(name, text string)) {
	t.Helper()
	base := t.TempDir()
	git := func(dir string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec,noctx // G204: fixed arguments
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, text string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(name, file, text string) (string, string) {
		dir := filepath.Join(base, name)
		write(dir, file, text)
		git(dir, "init", "-q")
		git(dir, "add", "-A")
		git(dir, "commit", "-q", "-m", "x")
		return dir, git(dir, "rev-parse", "HEAD")
	}
	mjs, pin := commit("matter.js", "packages/x/src/X.ts", "// Copyright 2022-2026 Matter.js Authors\n\n// "+sentence+"\n")
	chip, harness := commit("chip", "src/x.cpp", "// "+other+"\n")
	server, at := commit("server", "packages/ws-client/src/x.ts", "// Copyright 2025-2026 Open Home Foundation\n")
	dirs = clones{fileheader.MatterJS: mjs, fileheader.CHIP: chip, fileheader.MatterJSServer: server}

	root = filepath.Join(base, "module")
	put = func(name, text string) {
		write(root, name, text)
		git(root, "add", "-A")
	}
	write(root, "Makefile", "CHIP_TEST_IMAGE_COMMIT ?= "+harness+"\n")
	git(root, "init", "-q")
	put("parity/schema.json", `{"matter":{"sourceCommit":"`+pin+`"}}`)
	put(fileheader.ServerTests, `{"commit":"`+at+`","files":[{"path":"packages/ws-client/test/ATest.ts"}]}`)
	put(fileheader.CarriedFile, "")
	put(exemptFile, "")
	put(fileheader.CHIPFile, "")
	put(fileheader.NoticesFile, notices)
	put(fileheader.ZigbeeConverters.LicenceFile(), "Copyright (c) 2018 Koen Kanters\n")
	put(fileheader.AioESPHomeAPI.LicenceFile(), "Copyright (c) 2018 Otto Winter\n")
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\n*.tsv\theader,overlap\tdata\n*.txt\theader,overlap\tdata\nMakefile\theader\ttest\n")
	put(snapshotFile, `{"carriedRuns":{}}`)
	return root, dirs, put
}

const goHead = "// SPDX-License-Identifier: Apache-2.0\n// Copyright (C) 2026 SukramJ.\n\n"

// TestOverlapEndToEnd runs the check on a module: the attribution rule and
// the ratchet, each in both directions.
func TestOverlapEndToEnd(t *testing.T) {
	t.Parallel()
	root, dirs, put := fixture(t)
	check := func(step string, update bool, want ...string) {
		t.Helper()
		var out bytes.Buffer
		err := runOverlap(&out, root, dirs, update)
		if (err != nil) != (len(want) > 0) {
			t.Errorf("%s: err = %v, want findings %q\n%s", step, err, want, out.String())
		}
		for _, w := range want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%s: no %q in\n%s", step, w, out.String())
			}
		}
	}
	put("a/a.go", goHead+"package a\n\n// Own words.\n")
	check("clean", false)
	put("a/a.go", goHead+"package a\n\n// "+sentence+"\n")
	check("unnamed run", false, "a/a.go:6: the comment has text of matter.js packages/x/src/X.ts", "a/a.go: 1 carried runs, the snapshot has 0")
	put("a/a.go", goHead+"package a\n\n// A port of matter.js X.ts.\n\n// "+sentence+"\n")
	check("named, but new", false, "a/a.go: 1 carried runs, the snapshot has 0")
	check("an update takes no rise", true, "a/a.go: 1 carried runs, the snapshot has 0")
	put(snapshotFile, `{"carriedRuns":{"a/a.go":1}}`)
	check("on the snapshot", false)
	put("a/a.go", goHead+"package a\n\n// Own words.\n")
	check("a drop", false, "a/a.go: 0 carried runs, the snapshot has 1: run `make header-report`")
	check("the update lowers", true)
	check("lowered", false)
	put("a/new.xyz", "?")
	check("a file of an unknown type", false, "a/new.xyz: a file the measurement cannot read", "1 not measured")
	put("a/new.xyz.ts", "/* no end\n")
	check("a file that cannot be read", false, "a/new.xyz.ts: its comments cannot be read", "2 not measured")
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\n*.tsv\toverlap\tdata\n*.txt\toverlap\tdata\n*.xyz\toverlap\ttest\n*.gone\toverlap\ttest\n")
	put("a/new.xyz.ts", "/* an end */\n")
	check("a row that leaves out nothing", false, "the overlap row *.gone leaves out no file")
	put(fileheader.UncheckedFile, "*.json\toverlap\tdata\n*.tsv\toverlap\tdata\n*.txt\toverlap\tdata\n*.xyz\toverlap\ttest\n")
	check("a row for it", false)
	put(fileheader.CarriedFile, "a/a.go\tmatter.js\tpackages/x/src/Gone.ts\n")
	check("a listed source file that is not there, for no text", false, "matter.js has no packages/x/src/Gone.ts", "a/a.go carries no text of matter.js")

	put(fileheader.CarriedFile, "")
	put(fileheader.NoticesFile, strings.Replace(notices, "2022-2026", "2022-2025", 1))
	check("notices the sources no longer state", false, `2022-2025 Matter.js Authors" is not what the sources state`, `2022-2026 Matter.js Authors" is missing`)
	check("the update writes them", true)
	check("written", false)
	put(fileheader.CHIPFile, "a/a.go\tsrc/gone-cpp\n")
	check("a connectedhomeip file that is not there", false, "connectedhomeip has no src/gone-cpp")

	dirs[fileheader.CHIP] = filepath.Join(root, "missing")
	if err := runOverlap(&bytes.Buffer{}, root, dirs, false); !errors.Is(err, errEnv) {
		t.Errorf("a missing clone gives %v, want errEnv", err)
	}
}

// TestHeaders: the run sets every line in place, leaves generated files to
// their generators, drops a redundant row and changes nothing a second
// time.
func TestHeaders(t *testing.T) {
	t.Parallel()
	root, _, put := fixture(t)
	generated := goHead + "// Code generated by script/clustergen from parity/schema.json. DO NOT EDIT.\n\npackage a\n"
	in := map[string]string{
		"a/own.go":     goHead + "package a\n",
		"a/port.go":    goHead + "package a\n\n// A port of matter.js X.ts.\n",
		"a/listed.go":  goHead + "package a\n",
		"a/tagged.go":  "//go:build race\n\n" + goHead + "package a\n",
		"a/x_gen.go":   generated,
		"a/run.sh":     "#!/bin/sh\n# SPDX-License-Identifier: Apache-2.0\n# Copyright (C) 2026 SukramJ.\n",
		"docs/page.md": "text\n// Copyright (C) 2026 SukramJ.\n  `// Copyright (C) 2026 SukramJ.`\n",
		"notes/n.md":   "// Copyright (C) 2026 SukramJ.\n",
	}
	for name, text := range in {
		put(name, text)
	}
	put(fileheader.CarriedFile, "a/listed.go\tmatter.js\tpackages/x/src/X.ts\na/port.go\tmatter.js\tpackages/x/src/X.ts\n")

	own := fileheader.Copyright
	derived := own + " Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0."
	want := map[string]string{
		"a/port.go": derived, "a/listed.go": derived, "a/x_gen.go": "Copyright (C) 2026 SukramJ.", "notes/n.md": "Copyright (C) 2026 SukramJ.",
	}
	for i := range 2 {
		var out bytes.Buffer
		if err := runHeaders(&out, root, false); err != nil {
			t.Fatal(err)
		}
		if again := strings.Contains(out.String(), " 0 rewritten"); again != (i == 1) {
			t.Errorf("run %d: %s", i+1, out.String())
		}
		for name, text := range in {
			line := own
			if w, ok := want[name]; ok {
				line = w
			}
			raw, err := os.ReadFile(filepath.Join(root, name)) //nolint:gosec // G304: the test's own file
			if err != nil {
				t.Fatal(err)
			}
			if exp := strings.ReplaceAll(text, "Copyright (C) 2026 SukramJ.", line); string(raw) != exp {
				t.Errorf("run %d: %s is\n%s\nwant\n%s", i+1, name, raw, exp)
			}
		}
	}
	l, err := fileheader.ReadList(filepath.Join(root, fileheader.CarriedFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Rows) != 1 || l.Rows[0].Path != "a/listed.go" {
		t.Errorf("the list holds %v, want the row of a/listed.go", l.Rows)
	}
}

// TestReadBlobsRefusesAMissingObject: an object the clone lacks is an
// error, not an empty file.
func TestReadBlobsRefusesAMissingObject(t *testing.T) {
	t.Parallel()
	err := readBlobs(bufio.NewReader(strings.NewReader("abc missing\n")), []string{"x.ts"}, func(string, string) {})
	if err == nil {
		t.Error("a missing object was read")
	}
}
