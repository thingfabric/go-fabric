// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"hash/maphash"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// This file measures the comment text the module's files share with their
// sources: a carried run is a stretch of a comment block whose words
// stand in one comment block of a source as well, [runWords] or more in a
// row, compared in lower case and without punctuation. A run that stands in
// several sources is counted once, for the source the file names if it
// names one of them; its source file is the one that holds the most of it.
//
// Three rules hold the result (`make header-check`):
//
//   - a file with a carried run names the source in its copyright line, or
//     the run has a row in exempt.tsv (a quotation, marked as one and
//     cited), which holds for these words of this source file only;
//   - the copyright line and the lists beside it fit the source file the
//     text stands in: its holder, its row in carried.tsv or chip.tsv;
//   - overlap.json records every carried run by the hash of its words,
//     attributed, exempt or neither. A run that is not in it, or is longer
//     than there, fails, whatever became of the file's others (snapshot.go).
//
// Every tracked file is measured or has a row in unchecked.tsv; one that is
// neither, or whose comments cannot be read to their end, fails.
//
// Measured are the sources with a clone (sources.go): matter.js,
// connectedhomeip and matterjs-server.
//
// The measurement is sufficient, not necessary: it sees no code, no string
// literal, no text of a file left out, no shorter or reworded run, and
// nothing of another commit or part of a source. overlap.json names its
// measure, so another one (names a file has in common with its source file,
// say) stands beside it as a second key.

// runWords is the shortest carried run.
const runWords = 10

// maxNumbers is how many words of a run may be numbers: a list of versions,
// sections or object identifiers is no text.
const maxNumbers = 2

// exemptFile lists the carried runs whose source the file does not name:
// path, source, source file, the run's hash and the reason, separated by
// tabs.
const exemptFile = "script/headercheck/exempt.tsv"

// exemption is one row of [exemptFile] without its reason.
type exemption struct{ file, source, from, hash string }

var seed = maphash.MakeSeed()

// windows calls f with the hash of every [runWords] consecutive words and
// the index of the first.
func windows(ws []string, f func(hash uint64, at int)) {
	for i := 0; i+runWords <= len(ws); i++ {
		var h maphash.Hash
		h.SetSeed(seed)
		numbers := 0
		for _, w := range ws[i : i+runWords] {
			if !strings.ContainsFunc(w, unicode.IsLetter) {
				numbers++
			}
			_, _ = h.WriteString(w)
			_ = h.WriteByte(' ')
		}
		if numbers <= maxNumbers {
			f(h.Sum64(), i)
		}
	}
}

// place is a file of a source.
type place struct {
	source fileheader.Source
	file   string
}

// block is one comment block of the module.
type block struct {
	file  string
	line  int
	words []string
	// found holds, for the window starting at each word, the source files
	// it stands in.
	found map[int][]place
}

type position struct {
	block *block
	at    int
}

// corpus is the module's comment blocks, found by their windows.
type corpus struct {
	blocks  []*block
	windows map[uint64][]position
}

func newCorpus() *corpus { return &corpus{windows: map[uint64][]position{}} }

// add adds the comment blocks of the file called name.
func (c *corpus) add(name string, blocks []fileheader.Block) {
	for _, b := range fileheader.Runs(blocks) {
		bl := &block{file: name, line: b.Line, words: fileheader.Words(b.Text), found: map[int][]place{}}
		c.blocks = append(c.blocks, bl)
		windows(bl.words, func(h uint64, at int) { c.windows[h] = append(c.windows[h], position{bl, at}) })
	}
}

// match marks every window of the corpus that stands in a comment of
// file, a file of src with the given text.
func (c *corpus) match(src fileheader.Source, file, text string) {
	comments, _ := fileheader.Comments(file, []byte(text)) // a comment without its end is read to the file's
	at := place{src, file}
	for _, comment := range fileheader.Runs(comments) {
		windows(fileheader.Words(comment.Text), func(h uint64, _ int) {
			for _, p := range c.windows[h] {
				if have := p.block.found[p.at]; len(have) == 0 || have[len(have)-1] != at {
					p.block.found[p.at] = append(have, at)
				}
			}
		})
	}
}

// preferred orders two files that hold as much of a run: a written file
// before one generated from the data model, a source before a test, then by
// path.
func preferred(a, b string) bool {
	if ga, gb := isModelOutput(a), isModelOutput(b); ga != gb {
		return gb
	}
	if ta, tb := isSourceTest(a), isSourceTest(b); ta != tb {
		return tb
	}
	return a < b
}

func isSourceTest(name string) bool {
	return strings.Contains(name, "/test/") || strings.Contains(name, "/tests/")
}

func isModelOutput(name string) bool {
	return strings.HasSuffix(name, ".d.ts") || strings.Contains(name, "zap-generated/")
}

// run is one carried run.
type run struct {
	file  string
	line  int // of its comment block
	from  place
	words []string
	named bool // the file names the source in its copyright line
}

func (r *run) hash() string { return fileheader.HashWords(r.words) }

func (r *run) String() string {
	return fmt.Sprintf("%s:%d: %d words of %s %s (%s): %q", r.file, r.line, len(r.words), r.from.source, r.from.file, r.hash(),
		strings.Join(r.words[:runWords], " "))
}

// runs are the carried runs of the corpus, by file and line; named are the
// sources a file's copyright line names.
func (c *corpus) runs(named func(file string) fileheader.Sources) []run {
	var out []run
	for _, b := range c.blocks {
		for at := 0; at < len(b.words); at++ {
			if len(b.found[at]) == 0 {
				continue
			}
			start := at
			held := map[place]int{}
			for ; len(b.found[at]) > 0; at++ {
				for _, p := range b.found[at] {
					held[p]++
				}
			}
			r := run{file: b.file, line: b.line, words: b.words[start : at-1+runWords]}
			own := named(b.file)
			most := 0
			for p, n := range held {
				if most == 0 || betterPlace(p, r.from, own, n, most) {
					r.from, most = p, n
				}
			}
			r.named = own[r.from.source]
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b run) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	return out
}

// betterPlace reports whether a run is a's rather than b's: of a source the
// file names, of the first source, of the file that holds the most of it.
func betterPlace(a, b place, named fileheader.Sources, na, nb int) bool {
	switch {
	case a.source != b.source:
		if named[a.source] != named[b.source] {
			return named[a.source]
		}
		return a.source < b.source
	case na != nb:
		return na > nb
	}
	return preferred(a.file, b.file)
}

// clones are the directories of the sources' clones.
type clones [fileheader.SourceCount]string

// overlapMode is what a run does with the committed record.
type overlapMode struct {
	// update writes the notices and takes out of the record what is gone.
	update bool
	// accept also takes new runs into the record, with this reason.
	accept string
}

func (m overlapMode) writes() bool { return m.update || m.accept != "" }

// runOverlap measures the module below root and holds it to the committed
// lists and the record.
func runOverlap(w *bytes.Buffer, root string, dirs clones, mode overlapMode) error {
	exempt, err := readExempt(filepath.Join(root, filepath.FromSlash(exemptFile)))
	if err != nil {
		return err
	}
	names, err := fileheader.Tracked(root)
	if err != nil {
		return err
	}
	tree, err := fileheader.ReadTracked(root, names)
	if err != nil {
		return err
	}
	c := newCorpus()
	findings, err := c.fill(w, root, names, tree)
	if err != nil {
		return err
	}
	trees, err := sourceTrees(root, dirs)
	if err != nil {
		return err
	}
	var heads [fileheader.SourceCount]map[string]string
	for _, st := range trees {
		heads[st.source] = map[string]string{}
		unread, err := st.read(func(name, text string) {
			c.match(st.source, name, text)
			heads[st.source][name] = strings.Clone(text[:min(len(text), 1000)])
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "headercheck: read %d files of %s at %.8s, below %v; %d have no comments of a known form\n",
			len(heads[st.source]), st.source, st.commit, st.roots, unread)
	}
	found := c.runs(func(name string) fileheader.Sources { return tree.Verdict(name).Sources() })
	findings = append(findings, judge(found, exempt)...)

	list, err := fileheader.ReadList(filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile)))
	if err != nil {
		return err
	}
	findings = append(findings, checkList(list, found)...)
	findings = append(findings, checkPlaces(list, found, tree, heads)...)
	stale, err := checkNotices(w, root, heads, mode.writes())
	if err != nil {
		return err
	}
	findings = append(findings, stale...)
	record, err := holdRecord(w, root, found, mode)
	if err != nil {
		return err
	}
	findings = append(findings, record...)
	for _, f := range findings {
		fmt.Fprintln(w, f)
	}
	if len(findings) > 0 {
		return fmt.Errorf("%d findings: write the comment in own words and cite the source; %s and overlap.go state the rules", len(findings), snapshotFile)
	}
	return nil
}

// checkList holds each row of carried.tsv to where the text of its file
// stands: it names the source file of one of its runs.
func checkList(list *fileheader.List, found []run) []string {
	var out []string
	for _, row := range list.Rows {
		var in []string
		for _, r := range found {
			if r.file == row.Path && r.from.source == row.Source {
				in = append(in, r.from.file)
			}
		}
		slices.Sort(in)
		in = slices.Compact(in)
		switch {
		case len(in) == 0:
			out = append(out, fmt.Sprintf("carried.tsv: %s carries no text of %s; remove the row and run `make headers`", row.Path, row.Source))
		case !slices.Contains(in, row.File):
			out = append(out, fmt.Sprintf("carried.tsv: %s has no text of %s; it stands in %s", row.Path, row.File, strings.Join(in, ", ")))
		}
	}
	return out
}

// checkPlaces holds the attribution of each run to the file it stands in:
// every run of a file only the list attributes has its row, a run of
// connectedhomeip stands in a file of the row in chip.tsv, and the copyright
// line names the holder the source file states.
func checkPlaces(list *fileheader.List, found []run, tree *fileheader.Tree, heads [fileheader.SourceCount]map[string]string) []string {
	var out []string
	for i := range found {
		r := &found[i]
		if !r.named || strings.HasSuffix(r.file, ".md") { // a page has no copyright line
			continue
		}
		src, file := r.from.source, r.from.file
		if tree.OnlyListed(r.file, src) && !slices.Contains(list.Rows, fileheader.Row{Path: r.file, Source: src, File: file}) {
			out = append(out, fmt.Sprintf("carried.tsv has no row for %s", r))
		}
		if src == fileheader.CHIP && !tree.HasCHIPRow(r.file, file) {
			out = append(out, fmt.Sprintf("chip.tsv: the row leaves out the source file of %s", r))
		}
		want, err := tree.Want(r.file)
		if err != nil {
			continue // the header test says so
		}
		for _, n := range fileheader.HeadNotices(heads[src][file]) {
			if !strings.Contains(want, n.Holder) {
				out = append(out, fmt.Sprintf("the copyright line does not name %s, the holder of the source file: %s", n.Holder, r))
			}
		}
	}
	return out
}

// checkNotices holds the committed notices to the heads of the source
// files. With update it writes them.
func checkNotices(w *bytes.Buffer, root string, heads [fileheader.SourceCount]map[string]string, update bool) ([]string, error) {
	chip, err := fileheader.ReadCHIPSources(root)
	if err != nil {
		return nil, err
	}
	for i := range heads {
		src := fileheader.Source(i) //nolint:gosec // G115: an index of the array of sources
		if file := src.LicenceFile(); file != "" {
			raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file))) //nolint:gosec // G304: a file of the checkout
			if err != nil {
				return nil, err
			}
			heads[i] = map[string]string{file: string(raw)}
		}
	}
	now, gone := fileheader.CollectNotices(heads, chip.Files())
	var out []string
	if gone != nil {
		out = strings.Split(gone.Error(), "\n")
	}
	name := filepath.Join(root, filepath.FromSlash(fileheader.NoticesFile))
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	was, want := strings.Split(string(raw), "\n"), strings.Split(now.Text(), "\n")
	stale := false
	for _, d := range []struct {
		have, other []string
		what        string
	}{{was, want, "is not what the sources state"}, {want, was, "is missing"}} {
		for _, line := range d.have {
			if slices.Contains(d.other, line) {
				continue
			}
			stale = true
			if !update {
				out = append(out, fmt.Sprintf("notices.tsv: the row %q %s: run `make header-report`, then `make headers`", line, d.what))
			}
		}
	}
	if stale && update {
		fmt.Fprintln(w, "headercheck: notices.tsv written; run `make headers`")
		return out, os.WriteFile(name, []byte(now.Text()), 0o644) //nolint:gosec // G306: a committed file
	}
	return out, nil
}

// fill reads the comments of the tracked files into the corpus and reports
// each it could not.
func (c *corpus) fill(w *bytes.Buffer, root string, names []string, tree *fileheader.Tree) ([]string, error) {
	unchecked, err := fileheader.ReadUnchecked(root, fileheader.OverlapCheck)
	if err != nil {
		return nil, err
	}
	var findings []string
	cov := fileheader.NewCoverage(names)
	for _, name := range names {
		if unchecked.Excludes(name) {
			cov.Set(name, "left out by a row")
			continue
		}
		if !tree.Has(name) {
			cov.Set(name, "not measured")
			findings = append(findings, name+": a file the measurement cannot read: it needs a row in "+fileheader.UncheckedFile+" with the reason")
			continue
		}
		blocks, err := tree.Blocks(name)
		if err != nil {
			cov.Set(name, "not measured")
			findings = append(findings, fmt.Sprintf("%s: its comments cannot be read: %v", name, err))
			continue
		}
		cov.Set(name, "measured")
		c.add(name, blocks)
	}
	for _, p := range unchecked.Unused() {
		findings = append(findings, fmt.Sprintf("unchecked.tsv: the overlap row %s leaves out no file", p))
	}
	if p := cov.Problem(); p != "" {
		findings = append(findings, p)
	}
	fmt.Fprintf(w, "headercheck: %s\n", cov)
	return findings, nil
}

// judge finds the runs whose source the file does not name and that have no
// exemption of their own, and the exemptions no run needs.
func judge(found []run, exempt []exemption) []string {
	var findings []string
	used := map[exemption]bool{}
	for i := range found {
		r := &found[i]
		if r.named {
			continue
		}
		if e := (exemption{r.file, r.from.source.String(), r.from.file, r.hash()}); slices.Contains(exempt, e) {
			used[e] = true
			continue
		}
		findings = append(findings, fmt.Sprintf("the file does not name the source of %s", r))
	}
	for _, e := range exempt {
		if !used[e] {
			findings = append(findings, fmt.Sprintf("exempt.tsv: %s has no unnamed run %s of %s %s", e.file, e.hash, e.source, e.from))
		}
	}
	return findings
}

func readExempt(name string) ([]exemption, error) {
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	var out []exemption
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 5 || strings.TrimSpace(cols[4]) == "" {
			return nil, fmt.Errorf("%s:%d: want path, source, source file, hash and reason, separated by tabs", name, i+1)
		}
		out = append(out, exemption{cols[0], cols[1], cols[2], cols[3]})
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
