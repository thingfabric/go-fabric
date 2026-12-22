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
// row, compared in lower case and without punctuation. A run that stands in several sources is counted once, for the
// source the file names if it names one of them.
//
// Two rules hold the result (`make header-check`):
//
//   - a file with a carried run names the source in its copyright line, or
//     stands in exempt.tsv with the reason (a quotation, marked as one and
//     cited);
//   - overlap.json records the carried runs of every file, attributed,
//     exempt or neither. No file gets more, and no file without any gets
//     one.
//
// Every tracked file is measured or has a row in unchecked.tsv; one that is
// neither, or whose comments cannot be read to their end, fails.
//
// Measured are the sources with a clone (sources.go): matter.js,
// connectedhomeip and matterjs-server.
//
// The measurement is sufficient, not necessary: it sees no code, no string
// literal, no text of a file left out, no shorter or reworded run, and
// nothing of another commit or part of a source. overlap.json names its measure, so another one
// (names a file has in common with its source file, say) stands beside it
// as a second key.

// runWords is the shortest carried run.
const runWords = 10

// exemptFile lists the files that do not name the source of their carried
// runs: path, source and reason, separated by tabs.
const exemptFile = "script/headercheck/exempt.tsv"

// exemption is one row of [exemptFile] without its reason.
type exemption struct {
	file   string
	source string
}

var seed = maphash.MakeSeed()

// words are the words of a comment, in lower case. White space, a slash, a
// hyphen and a dash end a word; other punctuation is dropped from it, so a
// name or a version stays one word.
func words(text string) []string {
	out := make([]string, 0, len(text)/6)
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("/-–—", r) }) {
		w := strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, f)
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}

// maxNumbers is how many words of a run may be numbers: a list of versions,
// sections or object identifiers is no text.
const maxNumbers = 2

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

// block is one comment block of the module.
type block struct {
	file  string
	line  int
	words []string
	// found holds, for the window starting at each word, the source file
	// it stands in, per source; "" for none.
	found map[int]*[fileheader.SourceCount]string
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
	for _, b := range blocks {
		bl := &block{file: name, line: b.Line, words: words(b.Text), found: map[int]*[fileheader.SourceCount]string{}}
		c.blocks = append(c.blocks, bl)
		windows(bl.words, func(h uint64, at int) { c.windows[h] = append(c.windows[h], position{bl, at}) })
	}
}

// match marks every window of the corpus that stands in a comment of
// file, a file of src with the given text.
func (c *corpus) match(src fileheader.Source, file, text string) {
	comments, _ := fileheader.Comments(file, []byte(text)) // a comment without its end is read to the file's
	for _, comment := range comments {
		windows(words(comment.Text), func(h uint64, _ int) {
			for _, p := range c.windows[h] {
				found := p.block.found[p.at]
				if found == nil {
					found = new([fileheader.SourceCount]string)
					p.block.found[p.at] = found
				}
				if found[src] == "" || preferred(file, found[src]) {
					found[src] = file
				}
			}
		})
	}
}

// preferred orders the files of a source one window stands in: a written
// file before one generated from the data model, then by path.
func preferred(a, b string) bool {
	if ga, gb := isModelOutput(a), isModelOutput(b); ga != gb {
		return gb
	}
	return a < b
}

func isModelOutput(name string) bool {
	return strings.HasSuffix(name, ".d.ts") || strings.Contains(name, "zap-generated/")
}

// run is one carried run.
type run struct {
	file   string
	line   int // of its comment block
	source fileheader.Source
	from   string // the source file
	text   string // its first words
	named  bool   // the file names the source in its copyright line
}

// runs are the carried runs of the corpus, by file and line; named are the
// sources a file's copyright line names.
func (c *corpus) runs(named func(file string) fileheader.Sources) []run {
	var out []run
	for _, b := range c.blocks {
		for at := 0; at < len(b.words); at++ {
			if b.found[at] == nil {
				continue
			}
			var in [fileheader.SourceCount]string
			start := at
			for ; b.found[at] != nil; at++ {
				for s, f := range b.found[at] {
					if in[s] == "" {
						in[s] = f
					}
				}
			}
			r := run{file: b.file, line: b.line, text: strings.Join(b.words[start:start+runWords], " ")}
			first := true
			for s, f := range in {
				src := fileheader.Source(s) //nolint:gosec // G115: an index of the array of sources
				if own := named(b.file)[s]; f != "" && (first || own && !r.named) {
					r.source, r.from, r.named, first = src, f, own, false
				}
			}
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b run) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	return out
}

// clones are the directories of the sources' clones.
type clones [fileheader.SourceCount]string

// runOverlap measures the module below root. With update it lowers the
// committed snapshot to the measurement; without, a snapshot that is not
// the measurement is a finding.
func runOverlap(w *bytes.Buffer, root string, dirs clones, update bool) error {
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
	present := map[fileheader.Source]map[string]bool{}
	var heads [fileheader.SourceCount]map[string]string
	for _, st := range trees {
		files := map[string]bool{}
		heads[st.source] = map[string]string{}
		unread, err := st.read(func(name, text string) {
			files[name] = true
			c.match(st.source, name, text)
			heads[st.source][name] = strings.Clone(text[:min(len(text), 1000)])
		})
		if err != nil {
			return err
		}
		present[st.source] = files
		fmt.Fprintf(w, "headercheck: read %d files of %s at %.8s, below %v; %d have no comments of a known form\n",
			len(files), st.source, st.commit, st.roots, unread)
	}
	found := c.runs(func(name string) fileheader.Sources { return tree.Verdict(name).Sources() })
	judged, counts := judge(found, exempt)
	findings = append(findings, judged...)

	list, err := fileheader.ReadList(filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile)))
	if err != nil {
		return err
	}
	findings = append(findings, checkList(list, found, present)...)
	stale, err := checkNotices(w, root, heads, update)
	if err != nil {
		return err
	}
	findings = append(findings, stale...)
	name := filepath.Join(root, filepath.FromSlash(snapshotFile))
	committed, err := readSnapshot(name)
	if err != nil {
		return err
	}
	rises, drops := committed.compare(counts)
	findings = append(findings, rises...)
	fmt.Fprintf(w, "headercheck: %d carried runs in %d files; the snapshot holds %d in %d\n",
		total(counts), len(counts), total(committed.CarriedRuns), len(committed.CarriedRuns))
	if update && len(drops) > 0 {
		if err := committed.lowered(counts).write(name); err != nil {
			return err
		}
		fmt.Fprintf(w, "headercheck: %s lowered for %d files; set headercheckRunsRatchet to its total\n", snapshotFile, len(drops))
	} else if !update {
		findings = append(findings, drops...)
	}
	for _, f := range findings {
		fmt.Fprintln(w, f)
	}
	if len(findings) > 0 {
		return fmt.Errorf("%d findings: write the comment in own words and cite the source; %s and overlap.go state the rules", len(findings), snapshotFile)
	}
	return nil
}

// checkList finds the rows of the list whose source file is not there, and
// those whose file carries no run of the source any more.
func checkList(list *fileheader.List, found []run, present map[fileheader.Source]map[string]bool) []string {
	var out []string
	for _, r := range list.Rows {
		if !present[r.Source][r.File] {
			out = append(out, fmt.Sprintf("carried.tsv: %s: %s has no %s at its commit", r.Path, r.Source, r.File))
		}
		if !slices.ContainsFunc(found, func(f run) bool { return f.file == r.Path && f.source == r.Source }) {
			out = append(out, fmt.Sprintf("carried.tsv: %s carries no text of %s; remove the row and run `make headers`", r.Path, r.Source))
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
	cov := &fileheader.Coverage{Total: len(names)}
	for _, name := range names {
		if unchecked.Excludes(name) {
			cov.Count("left out by a row")
			continue
		}
		if !tree.Has(name) {
			cov.Count("not measured")
			findings = append(findings, name+": a file the measurement cannot read: it needs a row in "+fileheader.UncheckedFile+" with the reason")
			continue
		}
		blocks, err := tree.Blocks(name)
		if err != nil {
			cov.Count("not measured")
			findings = append(findings, fmt.Sprintf("%s: its comments cannot be read: %v", name, err))
			continue
		}
		cov.Count("measured")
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

// judge turns the carried runs into findings — a file that does not name
// the source of its run and has no exemption, and an exemption no run
// needs — and counts the runs of every file.
func judge(found []run, exempt []exemption) (findings []string, counts map[string]int) {
	counts = map[string]int{}
	used := map[exemption]bool{}
	for _, r := range found {
		counts[r.file]++
		if r.named {
			continue
		}
		if e := (exemption{r.file, r.source.String()}); slices.Contains(exempt, e) {
			used[e] = true
			continue
		}
		findings = append(findings, fmt.Sprintf("%s:%d: the comment has text of %s %s, which the file does not name: %q",
			r.file, r.line, r.source, r.from, r.text))
	}
	for _, e := range exempt {
		if !used[e] {
			findings = append(findings, fmt.Sprintf("exempt.tsv: %s needs no exemption for %s", e.file, e.source))
		}
	}
	return findings, counts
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
		if len(cols) != 3 || strings.TrimSpace(cols[2]) == "" {
			return nil, fmt.Errorf("%s:%d: want path, source and reason, separated by tabs", name, i+1)
		}
		out = append(out, exemption{cols[0], cols[1]})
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
