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
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// headercheckRunsRatchet and headercheckWordsRatchet are the carried runs
// the committed overlap.json holds in comments, and their words, the next two
// the shorter ones, the last two those in string literals. All are exact, checked
// in both directions, as citecheckDriftRatchet is: a drop lowers them in the
// same commit. A rise is a comment to write in own words; one that has to be
// taken (a file renamed, a source that adopted the words at a pin lift) goes
// through make header-accept with its reason.
const (
	headercheckRunsRatchet      = 5
	headercheckWordsRatchet     = 60
	headercheckShortRatchet     = 0
	headercheckShortWordRatchet = 0
	headercheckTextsRatchet     = 0
	headercheckTextWordsRatchet = 0
)

func TestHeadercheckRunsOnRatchet(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	s, err := readSnapshot(filepath.Join(root, filepath.FromSlash(snapshotFile)))
	if err != nil {
		t.Fatal(err)
	}
	ratchets := [len(measures)][2]int{{headercheckRunsRatchet, headercheckWordsRatchet}, {headercheckShortRatchet, headercheckShortWordRatchet}, {headercheckTextsRatchet, headercheckTextWordsRatchet}}
	for i, m := range measures {
		held := *m.of(&s)
		if runs, words := totals(held); runs != ratchets[i][0] || words != ratchets[i][1] {
			t.Errorf("overlap.json holds %d carried runs in %s with %d words, the ratchets are %d: a drop lowers them in the same commit, a rise is a text to write in own words",
				runs, m.name, words, ratchets[i])
		}
		for name, list := range held {
			if _, err := os.Stat(filepath.Join(root, name)); err != nil {
				t.Errorf("overlap.json names %s: %v", name, err)
			}
			for _, r := range list {
				if want := (r.Words - m.size + 1) * windowDigits; r.Words < m.size || len(r.Windows) != want {
					t.Errorf("overlap.json: %s: run %s has %d words and %d digits of windows, want %d", name, r.Hash, r.Words, len(r.Windows), want)
				}
			}
		}
	}
}

const (
	sentence = "one two three, four five six (seven) eight nine ten eleven"
	second   = "the quick brown fox jumps over the lazy dog and runs away home"
	held     = "red orange yellow green blue indigo violet black white grey"
	other    = "alpha beta gamma delta epsilon zeta eta theta iota kappa"
)

func measure(named fileheader.Sources, comment string) []run {
	c := newCorpus(runWords)
	c.add("a.go", []fileheader.Block{{Line: 7, Text: comment}})
	c.match(fileheader.MatterJS, "packages/x/src/X.ts", "/**\n * One two three four five six\n * seven eight nine ten eleven.\n */\nx();\n// "+other+"\n")
	c.match(fileheader.MatterJS, "packages/x/src/A.ts", "// two three four five six seven eight nine ten eleven\n")
	c.match(fileheader.CHIP, "src/x.cpp", "// "+other+"\n")
	return c.runs(func(string) origin { return origin{named, func(place) bool { return false }} })
}

// TestRuns: a run is a maximal shared stretch of runWords words or more
// within one comment block on both sides.
func TestRuns(t *testing.T) {
	t.Parallel()
	mjs := fileheader.Sources{fileheader.MatterJS: true}
	for _, tc := range []struct {
		name, comment string
		words         []int
	}{
		{"none", "a comment of its own", nil},
		{"numbers", "1.4 1.4.1 1.5 1.6 0x01 2 3 4 5 6 7 8", nil},
		{"nine words", "one two three four five six seven eight nine and more", nil},
		{"ten words", "so one two three four five six seven eight nine ten", []int{10}},
		{"one longer stretch", sentence, []int{11}},
		{"two stretches", sentence + " and " + other, []int{11, 10}},
		{"parted by a citation", "one two three four five six (X." + "ts:12) seven eight nine ten eleven", []int{11}},
		{"parted by numbers", "one two three 1 four five six 2 seven eight nine 3 ten eleven", []int{11}},
	} {
		var got []int
		for _, r := range measure(mjs, tc.comment) {
			got = append(got, len(r.words))
		}
		if !slices.Equal(got, tc.words) {
			t.Errorf("%s: runs of %v words, want %v", tc.name, got, tc.words)
		}
	}
	if got := measure(mjs, sentence); got[0].from.file != "packages/x/src/X.ts" {
		t.Errorf("the source file is %s, want X.ts, which holds the most of the run", got[0].from.file)
	}
	// A run in two sources is one run, of the one the file names.
	for _, src := range []fileheader.Source{fileheader.MatterJS, fileheader.CHIP} {
		var named fileheader.Sources
		named[src] = true
		if got := measure(named, other); len(got) != 1 || got[0].from.source != src || !got[0].named {
			t.Errorf("a file naming %s has %v, want one run of it", src, got)
		}
	}
	if got := measure(fileheader.Sources{}, other); len(got) != 1 || got[0].from.source != fileheader.MatterJS || got[0].named {
		t.Errorf("a file naming no source has %v, want one unnamed run of matter.js", got)
	}
}

// TestJudge: an unnamed run is a finding, and an exemption holds for its
// words of its source file only.
func TestJudge(t *testing.T) {
	t.Parallel()
	named, unnamed := measure(fileheader.Sources{fileheader.MatterJS: true}, sentence), measure(fileheader.Sources{}, sentence)
	const x = "packages/x/src/X.ts"
	hash := unnamed[0].hash()
	note := slices.Clone(named)
	note[0].file = "notes/n.md"
	for _, tc := range []struct {
		name   string
		found  []run
		exempt []exemption
		want   int
	}{
		{"named", named, nil, 0},
		{"unnamed", unnamed, nil, 1},
		{"exempt", unnamed, []exemption{{"a.go", "matter.js", x, hash}}, 0},
		{"exempt for another source", unnamed, []exemption{{"a.go", "connectedhomeip", x, hash}}, 2},
		{"exempt for another source file", unnamed, []exemption{{"a.go", "matter.js", "packages/x/src/Y.ts", hash}}, 2},
		{"exempt for other words", measure(fileheader.Sources{}, other), []exemption{{"a.go", "matter.js", x, hash}}, 2},
		{"exemption in a note that names its source", note, []exemption{{"notes/n.md", "matter.js", x, hash}}, 0},
		{"needless exemption", named, []exemption{{"a.go", "matter.js", x, hash}}, 1},
	} {
		if findings := judge(tc.found, tc.exempt, nil, func(*run) bool { return false }); len(findings) != tc.want {
			t.Errorf("%s: findings %q, want %d", tc.name, findings, tc.want)
		}
	}
}

// rec is the record of a run with these words.
func rec(words string) recorded {
	return record(&run{size: runWords, words: fileheader.Words(words), from: place{fileheader.MatterJS, "X.ts"}})
}

// TestCompare: the record holds words, not a number. A swapped, a grown and
// a further run are fresh; one that is gone or cut short is a change.
func TestCompare(t *testing.T) {
	t.Parallel()
	const long = "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty"
	a, b := rec(long), rec(other)
	moved := a
	moved.File = "Y.ts"
	// The record edited by hand: the hash of the new text over the words and
	// windows of the old one.
	forged, miscounted := a, a
	forged.Hash = b.Hash
	miscounted.Words++
	grown, short := rec(long+" and one"), rec(strings.Join(strings.Fields(long)[:12], " "))
	for _, tc := range []struct {
		name        string
		was, now    []recorded
		kept, fresh int
		changed     bool
	}{
		{"same", []recorded{a, b}, []recorded{b, a}, 2, 0, false},
		{"the hash swapped in the record", []recorded{forged}, []recorded{b}, 0, 1, true},
		{"the words changed in the record", []recorded{miscounted}, []recorded{a}, 1, 0, true},
		{"swapped", []recorded{a}, []recorded{b}, 0, 1, true},
		{"grown", []recorded{a}, []recorded{grown}, 0, 1, true},
		{"one more", []recorded{a}, []recorded{a, b}, 1, 1, false},
		{"the same twice", []recorded{a}, []recorded{a, a}, 1, 1, false},
		{"none before", nil, []recorded{a}, 0, 1, false},
		{"gone", []recorded{a, b}, []recorded{a}, 1, 0, true},
		{"cut short", []recorded{a}, []recorded{short}, 1, 0, true},
		{"cut short twice", []recorded{a}, []recorded{short, short}, 1, 1, true},
		{"the source file renamed", []recorded{a}, []recorded{moved}, 1, 0, true},
	} {
		kept, fresh, changed := compare(tc.was, tc.now)
		if len(kept) != tc.kept || len(fresh) != tc.fresh || changed != tc.changed {
			t.Errorf("%s: kept %d, fresh %d, changed %t, want %d, %d, %t", tc.name, len(kept), len(fresh), changed, tc.kept, tc.fresh, tc.changed)
		}
	}
}

// TestCheckBase: a run written into the record by hand, or moved there from
// one file to another, fails without a reason.
func TestCheckBase(t *testing.T) {
	t.Parallel()
	a, b := rec(sentence), rec(other)
	reasoned := b
	reasoned.Reason, reasoned.At, reasoned.From = "renamed", "3", "4-9"
	unplaced := b
	unplaced.Reason = "renamed"
	base := &snapshot{CarriedRuns: map[string][]recorded{"a.go": {a}}}
	for _, tc := range []struct {
		name string
		base *snapshot
		now  map[string][]recorded
		want int
	}{
		{"same", base, map[string][]recorded{"a.go": {a}}, 0},
		{"lower", base, nil, 0},
		{"introduced", nil, map[string][]recorded{"a.go": {a, b}}, 0},
		{"added by hand", base, map[string][]recorded{"a.go": {a, b}}, 1},
		{"moved to another file", base, map[string][]recorded{"b.go": {a}}, 1},
		{"with a reason, not where", base, map[string][]recorded{"a.go": {a, unplaced}}, 1},
		{"with a reason", base, map[string][]recorded{"a.go": {a, reasoned}}, 0},
	} {
		if got := checkBase(tc.base, snapshot{CarriedRuns: tc.now}); len(got) != tc.want {
			t.Errorf("%s: %q, want %d", tc.name, got, tc.want)
		}
	}
}

const notices = "# source\tfile, * for every other one\tcopyright notices of its header\n" +
	"matter.js\t*\t2022-2026 Matter.js Authors\nmatter.js\tpackages/x/src/H.ts\t2020 Somebody Else\nconnectedhomeip\t*\tProject CHIP Authors\nmatterjs-server\t*\t2025-2026 Open Home Foundation\n" +
	"zigbee-herdsman-converters\t*\t2018 Koen Kanters\ncie-rgb-converter\t*\t2017 www.usolved.net\naioesphomeapi\t*\t2018 Otto Winter\ngrandcat/zeroconf\t*\t2016 Stefan Smarzly; 2014 Oleksandr Lobunets\n"

// fixture is a module and the clones of its three sources, each a git
// repository. commitModule commits what put wrote; the module's first commit
// has no record.
func fixture(t *testing.T) (root string, dirs clones, put func(name, text string), commitModule func()) {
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
	const usual = "// Copyright 2022-2026 Matter.js Authors\n\n// "
	write(filepath.Join(base, "matter.js"), "packages/x/src/H.ts", "// Copyright 2020 Somebody Else\n\n// "+held+"\n")
	write(filepath.Join(base, "matter.js"), "packages/x/src/Y.ts", usual+"nothing\n")
	write(filepath.Join(base, "matter.js"), "packages/x/src/T.ts", usual+"nothing\nthrow new Error(`The payload of ${n} carries more bytes than ${m}`);\n")
	mjs, pin := commit("matter.js", "packages/x/src/X.ts", usual+sentence+" twelve thirteen\n\n// "+second+"\n")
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
	put(fileheader.DecidedFile, "")
	put(exemptFile, "")
	put(parallelFile, "")
	put(plantsFile, "")
	put(wordedFile, "")
	put(fileheader.ComparedFile, "")
	put(fileheader.ReadsFile, "")
	put(fileheader.WordsFile, "")
	put(specFile, "")
	put(senseFile, "")
	put(fileheader.NoticesPage, noticesPage)
	put(fileheader.CHIPFile, "")
	put(fileheader.NoticesFile, notices)
	put(fileheader.ProjectsFile, "matter.js\t-\tApache-2.0\nconnectedhomeip\t-\tApache-2.0\nmatterjs-server\t-\tApache-2.0\nzigbee-herdsman-converters\t-\tMIT\ncie-rgb-converter\t-\tMIT\naioesphomeapi\t-\tMIT\ngrandcat/zeroconf\t-\tMIT\n")
	put("script/testparity/register.json", `{"entries":[]}`)
	put("script/testparity/matterjsserver_register.json", `{"entries":[]}`)
	put(fileheader.ZigbeeConverters.LicenceFile(), "Copyright (c) 2018 Koen Kanters\n")
	put(fileheader.CIERGBConverter.LicenceFile(), "Copyright (c) 2017 www.usolved.net\n")
	put(fileheader.AioESPHomeAPI.LicenceFile(), "Copyright (c) 2018 Otto Winter\n")
	put(fileheader.Zeroconf.LicenceFile(), "Copyright (c) 2016 Stefan Smarzly\nCopyright (c) 2014 Oleksandr Lobunets\n")
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\tdata\n*.tsv\theader,overlap\tdata\tdata\n*.txt\theader,overlap\tdata\tdata\nMakefile\theader\tdata\ttest\n")
	commitModule = func() { git(root, "commit", "-q", "--allow-empty", "-m", "x") }
	commitModule()
	put(snapshotFile, `{"carriedRuns":{},"carriedShort":{},"carriedTexts":{}}`)
	commitModule()
	return root, dirs, put, commitModule
}

// amend adds a file to the repository at dir and returns its new commit.
func amend(t *testing.T, dir, name, text string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var out []byte
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "x"}, {"rev-parse", "HEAD"}} {
		var err error
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec,noctx // G204: fixed arguments
		if out, err = cmd.Output(); err != nil {
			t.Fatal(err)
		}
	}
	return strings.TrimSpace(string(out))
}

const noticesPage = "matter.js, connectedhomeip and others\n" +
	"<!-- files with portions of connectedhomeip: written by `make headers` -->\n<!-- end of the files with portions of connectedhomeip -->\n"

const goHead = "// SPDX-License-Identifier: Apache-2.0\n// Copyright (C) 2026 SukramJ.\n\n"

// TestOverlapEndToEnd runs the check on a module: the attribution, the lists
// and the record, each wrong in every direction.
func TestOverlapEndToEnd(t *testing.T) {
	t.Parallel()
	root, dirs, put, commit := fixture(t)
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
	check := func(step string, want ...string) { t.Helper(); run(step, overlapMode{}, want...) }
	const xts, port, fresh = "packages/x/src/X.ts", "// A port of matter.js X.ts.\n\n", "the record does not hold"
	source := func(statement, comment string) string {
		return goHead + "package a\n\n" + statement + "// " + comment + "\n"
	}
	put("a/a.go", source("", "Own words."))
	check("clean")
	put("a/a.go", source("", sentence))
	check("unnamed run", "the file does not name the source of a/a.go:6: 11 words of matter.js "+xts, fresh)
	put("a/a.go", source(port, sentence))
	check("named, but new", fresh)
	run("an update takes no new run", overlapMode{update: true}, fresh)
	run("the introduction", overlapMode{accept: "introduced"})
	check("on the record")
	commit()
	commit() // the record is the base's
	put("a/a.go", source(port, sentence+" twelve thirteen"))
	check("a grown run", fresh)
	put("a/a.go", source(port, second))
	check("a swapped run", fresh, "text that is gone")
	run("accepted without a reason", overlapMode{update: true}, fresh)
	run("accepted with a reason", overlapMode{accept: "the file follows X.ts"})
	check("accepted")
	var printed bytes.Buffer
	put("a/b.go", source(port, second))
	if err := runOverlap(&printed, root, dirs, overlapMode{accept: "a second file"}); err != nil {
		t.Fatal(err)
	}
	if want := "taken into the record: a/b.go:8 has 13 words of matter.js " + xts + ":5\n    " + second + "\n"; !strings.Contains(printed.String(), want) {
		t.Errorf("accepted: no %q in\n%s", want, printed.String())
	}
	if raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(snapshotFile))); err != nil || !strings.Contains(string(raw), `"at": "8",`) || !strings.Contains(string(raw), `"from": "5"`) {
		t.Errorf("the record does not say where the run stands (%v):\n%s", err, raw)
	}
	put("a/b.go", source("", "Own words."))
	run("without the second file", overlapMode{update: true})
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(snapshotFile)))
	if err != nil {
		t.Fatal(err)
	}
	put(snapshotFile, strings.Replace(string(raw), "the file follows X.ts", "", 1))
	check("the record edited by hand", "is not in the record this branch starts from")
	put("a/a.go", source("", "Own words."))
	check("a drop", "a/a.go: the record holds text that is gone")
	run("the update lowers", overlapMode{update: true})
	check("lowered")

	// The lists name the file the text stands in.
	put("a/a.go", source("", sentence))
	run("record it", overlapMode{accept: "test"}, "the file does not name the source")
	put(fileheader.CarriedFile, "a/a.go\tmatter.js\t"+xts+"\n")
	check("listed")
	put(fileheader.CarriedFile, "a/a.go\tmatter.js\tpackages/x/src/Gone.ts\n")
	check("listed with another source file", "a/a.go has no text of packages/x/src/Gone.ts; it stands in "+xts, "carried.tsv has no row for a/a.go")
	put(fileheader.CarriedFile, "a/a.go\tmatter.js\t"+xts+"\nb/b.go\tmatter.js\t"+xts+"\n")
	check("listed without text", "b/b.go carries no text of matter.js")
	put(fileheader.CarriedFile, "")
	hash := fileheader.HashWords(fileheader.Words(sentence))
	put(exemptFile, "a/a.go\tmatter.js\t"+xts+"\t"+hash+"\ta quotation\n")
	check("exempt")
	put(exemptFile, "a/a.go\tmatter.js\t"+xts+"\t"+hash+"\ta quotation\na/a.go\tmatter.js\t"+xts+"\t0\tnone\n")
	check("a row no run needs", "a/a.go has no unnamed run 0")
	run("the update drops it", overlapMode{update: true})
	check("exempt still")
	put("a/a.go", source("", second))
	check("other text under the exemption", "the file does not name the source of a/a.go", "has no unnamed run "+hash, fresh)
	put(exemptFile, "")
	put("a/a.go", source("", "Own words."))
	run("back", overlapMode{update: true})

	// A holder the line does not name, by the source file's own header.
	put("a/a.go", source("// A port of matter.js Y.ts.\n\n", held))
	run("another holder", overlapMode{accept: "test"}, "the copyright line does not name Somebody Else")
	put("a/a.go", source("// A port of matter.js packages/x/src/H.ts.\n\n", held))
	check("its file named")
	put("a/a.go", source("", "Own words."))
	run("back again", overlapMode{update: true})

	// A text in a string literal: production code of both sides only.
	const text, xt = "%w: the payload of %d carries more bytes than %d", "packages/x/src/T.ts"
	literal := func(name string) { put(name, goHead+"package a\n\nvar x = \"pkg: \" + \""+text+"\"\n") }
	literal("a/a_test.go")
	check("a text in a test")
	literal("a/a.go")
	check("a text of the source", "the file does not name the source of a/a.go:6: 7 words of matter.js "+xt, fresh)
	peer := "a/a.go\tmatter.js\t" + xt + "\t" + fileheader.HashWords(strings.Fields("the payload of carries more bytes than")) + "\ta peer reads it\n"
	put(exemptFile, peer)
	check("a text, exempt")
	put("a/a.go", goHead+"package a\n\n// A port of matter.js T.ts.\nvar x = \"pkg: \" + \""+text+"\"\n")
	check("a text, exempt in a file that names the source")
	run("the update keeps its row", overlapMode{update: true})
	if raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(exemptFile))); err != nil || string(raw) != peer {
		t.Errorf("exempt.tsv holds %q (%v), want %q", raw, err, peer)
	}
	put(exemptFile, "")
	check("the same text without the row", fresh)
	literal("a/a.go")
	put(fileheader.CarriedFile, "a/a.go\tmatter.js\t"+xt+"\n")
	check("a text, listed and not on the record", fresh)
	printed.Reset()
	if err := runOverlap(&printed, root, dirs, overlapMode{accept: "the texts of T.ts"}); err != nil || !strings.Contains(printed.String(), "a/a.go:6 has 7 words of matter.js "+xt+":4") {
		t.Errorf("accepting a text: %v\n%s", err, printed.String())
	}
	check("a text, listed")
	put(fileheader.CarriedFile, "")
	put("a/a.go", goHead+"package a\n\nvar x = \""+sentence+"\"\n")
	check("a comment of the source in a literal", "the file does not name the source of a/a.go:6: 11 words of matter.js "+xts)
	put("a/a.go", source("", "Own words."))
	run("the texts are gone", overlapMode{update: true})

	put("a/new.xyz", "?")
	check("a file of an unknown type", "a/new.xyz: a file the measurement cannot read", "1 not measured")
	put("a/new.xyz.ts", "/* no end\n")
	check("a file that cannot be read", "a/new.xyz.ts: its comments cannot be read", "2 not measured")
	put(fileheader.UncheckedFile, "*.json\theader,overlap\tdata\tdata\n*.tsv\toverlap\tdata\tdata\n*.txt\toverlap\tdata\tdata\n*.xyz\toverlap\tdata\ttest\n*.gone\toverlap\tdata\ttest\n")
	put("a/new.xyz.ts", "/* an end */\n")
	check("a row that leaves out nothing", "the overlap row *.gone leaves out no file")
	put(fileheader.UncheckedFile, "*.json\toverlap\tdata\tdata\n*.tsv\toverlap\tdata\tdata\n*.txt\toverlap\tdata\tdata\n*.xyz\toverlap\tdata\ttest\n")
	check("a row for it")

	put(fileheader.NoticesFile, strings.Replace(notices, "2022-2026", "2022-2025", 1))
	check("notices the sources no longer state", `2022-2025 Matter.js Authors" is not what the sources state`, `2022-2026 Matter.js Authors" is missing`)
	run("the update writes them", overlapMode{update: true})
	check("written")
	put(fileheader.CHIPFile, "a/a.go\tsrc/gone-cpp\n")
	check("a connectedhomeip file that is not there", "connectedhomeip has no src/gone-cpp")

	// A text the source takes on after the pin is a finding of the next lift.
	put(fileheader.CHIPFile, "")
	put("a/a.go", source("", "Seven blue lamps hang above the narrow door of the old boat house."))
	upstream := func(step, rev, want string) {
		t.Helper()
		var out bytes.Buffer
		if err := runUpstream(&out, root, dirs, rev); (err != nil) != (want != "") || !strings.Contains(out.String(), want) {
			t.Errorf("%s: %v, want %q\n%s", step, err, want, out.String())
		}
	}
	upstream("nothing new", "HEAD", "")
	amend(t, dirs[fileheader.MatterJS], "packages/x/src/N.ts", "// seven blue lamps hang above the narrow door of the old boat house\n")
	upstream("a text at the head", "HEAD", "a/a.go would have 13 more words of matter.js packages/x/src/N.ts")
	check("not at the pin")
	if err := runUpstream(&bytes.Buffer{}, root, dirs, "gone"); !errors.Is(err, errEnv) {
		t.Errorf("a revision that is not there gives %v, want errEnv", err)
	}

	dirs[fileheader.CHIP] = filepath.Join(root, "missing")
	if err := runOverlap(&bytes.Buffer{}, root, dirs, overlapMode{}); !errors.Is(err, errEnv) {
		t.Errorf("a missing clone gives %v, want errEnv", err)
	}
}

// TestBaseNeedsACommit: without a commit to compare the record with, the
// check does not run, rather than pass.
func TestBaseNeedsACommit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, _, err := baseSnapshot(root); !errors.Is(err, errEnv) {
		t.Errorf("no repository: %v, want errEnv", err)
	}
}

// TestHeaders: the run sets the line of every source file and the examples of
// a page in docs/ in place, leaves generated files to their generators and a
// note as it is, drops a redundant row and changes nothing a second time.
func TestHeaders(t *testing.T) {
	t.Parallel()
	root, _, put, _ := fixture(t)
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
