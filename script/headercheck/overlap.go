// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"hash/maphash"
	"maps"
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
// row, compared in lower case and without punctuation. Every block is read
// twice, once without its citations and numbers, so neither parts a text in
// two; the reading that finds more counts. A run that stands in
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
//   - the record (snapshot.go) holds every carried run by the hash of its words,
//     attributed, exempt or neither, those in string literals under a key of
//     their own. A run that is not in it, or is longer
//     than there, fails, whatever became of the file's others.
//
// Every tracked file is measured or has a row in unchecked.tsv; one that is
// neither, or whose comments cannot be read to their end, fails.
//
// Runs of seven to nine words are recorded beside those: they need no
// attribution, as some are coincidence, and exempt.tsv takes one that was read
// out of the record.
//
// Measured are the sources with a clone (sources.go): matter.js,
// connectedhomeip and matterjs-server.
//
// The texts of string literals, error and log texts above all, are measured
// beside that, from [literalWords] words on and without what they leave open:
// the three rules hold for them too. A text that has to be the source's, as a
// peer reads it, leaves the record by a row in exempt.tsv, whatever the
// copyright line of its file names. Only production code counts on both sides:
// a test may expect a text of the source, and a text of the specification in
// a source is not its own.
//
// The measurement is sufficient, not necessary: it sees no text of a file
// left out, no shorter or reworded run, and nothing of another commit or
// part of a source. The record names its measure, so another one (names a file
// has in common with its source file, say) stands beside it as a second key.

// runWords is the shortest carried run of a comment, shortWords the shortest
// one counted apart, literalWords that of a string literal. A size tells the
// measure of a run.
const (
	runWords     = 10
	shortWords   = 7
	literalWords = 6
)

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

// windows calls f with the hash of every size consecutive words and the
// index of the first.
func windows(ws []string, size int, f func(hash uint64, at int)) {
	for i := 0; i+size <= len(ws); i++ {
		var h maphash.Hash
		h.SetSeed(seed)
		numbers := 0
		for _, w := range ws[i : i+size] {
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
	file      string
	line, end int
	words     []string
	// found holds, for the window starting at each word, the source files
	// it stands in.
	found map[int][]place
	// text is the same block without its citations and numbers, nil when it
	// has none.
	text *block
}

// readings are the words of a comment as they stand and, when that differs,
// without its citations and numbers.
func readings(text string) [][]string {
	all := [][]string{fileheader.Words(text)}
	if bare := fileheader.TextWords(text); len(bare) != len(all[0]) {
		all = append(all, bare)
	}
	return all
}

// position is a window of the corpus: where it begins, and the next position
// of a window with the same hash, 0 for none.
type position struct{ block, at, next int32 }

// corpus is the module's comment blocks, found by their windows.
type corpus struct {
	size   int // the shortest run
	blocks []*block
	// texts are the blocks and their other readings, windows the first
	// position of each window by its hash, positions all of them from 1 on:
	// there are millions.
	texts     []*block
	windows   map[uint64]int32
	positions []position
	// unread are the source files whose comments were not read to their end.
	unread []string
}

func newCorpus(size int) *corpus {
	return &corpus{size: size, windows: map[uint64]int32{}, positions: make([]position, 1)}
}

// add adds texts of the file called name.
func (c *corpus) add(name string, blocks []fileheader.Block) {
	for _, b := range blocks {
		var first *block
		for _, words := range readings(b.Text) {
			bl := &block{file: name, line: b.Line, end: b.End, words: words}
			n := int32(len(c.texts)) //nolint:gosec // G115: a count of comments
			c.texts = append(c.texts, bl)
			windows(bl.words, c.size, func(h uint64, at int) {
				c.positions = append(c.positions, position{n, int32(at), c.windows[h]}) //nolint:gosec // G115: a count of words
				c.windows[h] = int32(len(c.positions) - 1)                              //nolint:gosec // G115: a count of windows
			})
			if first == nil {
				first = bl
				c.blocks = append(c.blocks, bl)
			} else {
				first.text = bl
			}
		}
	}
}

// match marks every window of the corpus that stands in a comment of file, a
// file of src with the given text, and returns the comments.
func (c *corpus) match(src fileheader.Source, file, text string) []fileheader.Block {
	comments, err := fileheader.Comments(file, []byte(text))
	if err != nil {
		c.unread = append(c.unread, fmt.Sprintf("%s: %s is not read to its end: %v", src, file, err))
	}
	texts := fileheader.Runs(comments)
	c.matchTexts(place{src, file}, texts)
	return texts
}

func (c *corpus) matchTexts(at place, texts []fileheader.Block) {
	for _, comment := range texts {
		for _, words := range readings(comment.Text) {
			windows(words, c.size, func(h uint64, _ int) {
				for i := c.windows[h]; i > 0; i = c.positions[i].next {
					p := c.positions[i]
					b := c.texts[p.block]
					if b.found == nil {
						b.found = map[int][]place{}
					}
					if have := b.found[int(p.at)]; len(have) == 0 || have[len(have)-1] != at {
						b.found[int(p.at)] = append(have, at)
					}
				}
			})
		}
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
	file string
	// line and end are the lines of its comment block.
	line, end int
	from      place
	words     []string
	named     bool // the file names the source in its copyright line
	size      int  // the shortest run of its measure
	// quoted is set for a run of an exemption from another file of
	// connectedhomeip than those the file's row names.
	quoted bool
}

func (r *run) exemption() exemption {
	return exemption{r.file, r.from.source.String(), r.from.file, r.hash()}
}

func (r *run) hash() string { return fileheader.HashWords(r.words) }

func (r *run) String() string {
	return fmt.Sprintf("%s:%d: %d words of %s %s (%s): %q", r.file, r.line, len(r.words), r.from.source, r.from.file, r.hash(),
		strings.Join(r.words[:min(len(r.words), runWords)], " "))
}

// origin is what a file of the module says of itself: the sources its
// copyright line names, and the source files its rows in the lists name.
type origin struct {
	named  fileheader.Sources
	covers func(place) bool
}

// runs are the carried runs of the corpus, by file and line.
func (c *corpus) runs(named func(file string) origin) []run {
	var out []run
	for _, b := range c.blocks {
		own := named(b.file)
		runs := b.runs(own, c.size)
		if b.text != nil {
			if bare := b.text.runs(own, c.size); countWords(bare) > countWords(runs) {
				runs = bare
			}
		}
		out = append(out, runs...)
	}
	slices.SortStableFunc(out, func(a, b run) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line))
	})
	return out
}

// shortRuns are the runs of the corpus too short for the other measure.
func (c *corpus) shortRuns(named func(file string) origin) []run {
	return slices.DeleteFunc(c.runs(named), func(r run) bool { return len(r.words) >= runWords })
}

// settle parts runs from those exempt has a row for: short runs, and texts of
// string literals. Neither depends on what the file names.
func settle(runs []run, exempt []exemption) (out []run, settled []exemption) {
	for _, r := range runs {
		if e := r.exemption(); slices.Contains(exempt, e) {
			settled = append(settled, e)
		} else {
			out = append(out, r)
		}
	}
	return out, settled
}

func countWords(runs []run) int {
	n := 0
	for i := range runs {
		n += len(runs[i].words)
	}
	return n
}

// runs are the carried runs of the block; own are the sources its file names.
func (b *block) runs(own origin, size int) []run {
	var out []run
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
		r := run{file: b.file, line: b.line, end: b.end, words: b.words[start : at-1+size], size: size}
		most := 0
		for p, n := range held {
			if most == 0 || betterPlace(p, r.from, own, n, most) {
				r.from, most = p, n
			}
		}
		r.named = own.named[r.from.source]
		out = append(out, r)
	}
	return out
}

// betterPlace reports whether a run is a's rather than b's: of a source the
// file names, of the first source, of a file its rows name, of the one that
// holds the most of it.
func betterPlace(a, b place, own origin, na, nb int) bool {
	switch {
	case a.source != b.source:
		if own.named[a.source] != own.named[b.source] {
			return own.named[a.source]
		}
		return a.source < b.source
	case own.covers(a) != own.covers(b):
		return own.covers(a)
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

// measurement is what the module below a root has in common with the sources.
type measurement struct {
	root  string
	names []string
	tree  *fileheader.Tree
	trees []sourceTree
	heads [fileheader.SourceCount]map[string]string
	// exempt are the rows of [exemptFile], settled those a short run or a
	// text needed.
	exempt, settled []exemption
	found           []run
	pairs           map[string][]parallel
	lists           []carriedList
	listRates       map[rateKey]rate
	ref             *reference
	planted         *plants
	// findings are the files that could not be read.
	findings []string
}

// measureAll measures the module below root against trees.
func measureAll(w *bytes.Buffer, root string, trees []sourceTree) (*measurement, error) {
	m := &measurement{root: root, trees: trees, ref: newReference(), planted: newPlants()}
	var err error
	if m.exempt, err = readExempt(filepath.Join(root, filepath.FromSlash(exemptFile))); err != nil {
		return nil, err
	}
	if m.names, err = fileheader.Tracked(root); err != nil {
		return nil, err
	}
	if m.tree, err = fileheader.ReadTracked(root, m.names); err != nil {
		return nil, err
	}
	c, short, texts := newCorpus(runWords), newCorpus(shortWords), newCorpus(literalWords)
	if m.findings, err = c.fill(w, short, root, m.names, m.tree); err != nil {
		return nil, err
	}
	if err := texts.fillLiterals(c, root, m.names, m.tree); err != nil {
		return nil, err
	}
	m.heads, err = readSources(w, trees, func(at place, text string) {
		short.matchTexts(at, c.match(at.source, at.file, text))
		m.ref.add(at.source, at.file, text)
		m.planted.add(at, text)
		if isProduction(at.file) {
			texts.matchTexts(at, fileheader.Literals(at.file, []byte(text)))
		}
	})
	if err != nil {
		return nil, err
	}
	m.findings = append(m.findings, c.unread...)
	named := func(name string) origin {
		return origin{m.tree.Verdict(name).Sources(), func(p place) bool { return m.tree.Covers(name, p.source, p.file) }}
	}
	rest, settled := settle(slices.Concat(texts.runs(named), short.shortRuns(named)), m.exempt)
	m.found, m.settled = slices.Concat(c.runs(named), rest), settled
	if m.lists, m.listRates, err = m.ref.lists(root, m.names, m.tree); err != nil {
		return nil, err
	}
	m.pairs, err = m.ref.parallels(root, m.names, m.tree, m.found) // which lets go of the texts
	return m, err
}

// runOverlap measures the module below root and holds it to the committed
// lists and the record.
func runOverlap(w *bytes.Buffer, root string, dirs clones, mode overlapMode) error {
	trees, err := sourceTrees(root, dirs)
	if err != nil {
		return err
	}
	m, err := measureAll(w, root, trees)
	if err != nil {
		return err
	}
	for i := range m.found {
		r := &m.found[i]
		r.quoted = r.named && r.from.source == fileheader.CHIP && !m.tree.HasCHIPRow(r.file, r.from.file) && slices.Contains(m.exempt, r.exemption())
	}
	list, err := fileheader.ReadList(filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile)))
	if err != nil {
		return err
	}
	stale, err := checkNotices(w, root, m.heads, mode.writes())
	if err != nil {
		return err
	}
	held, err := holdParallels(w, root, m.pairs, m.tree, mode.writes())
	if err != nil {
		return err
	}
	lists, err := holdLists(w, root, m.lists, m.tree.Compared().Rows, mode)
	if err != nil {
		return err
	}
	lost, err := heldNotices(root, m.tree)
	if err != nil {
		return err
	}
	rates, err := m.planted.hold(w, root, trees, m, mode)
	if err != nil {
		return err
	}
	record, err := holdRecord(w, root, m.found, trees, mode)
	if err != nil {
		return err
	}
	if mode.writes() {
		if m.exempt, err = dropExempt(w, root, m); err != nil {
			return err
		}
	}
	noted := func(r *run) bool { return isNote(r.file) && m.tree.Mentions(r.file, r.from.source) }
	findings := slices.Concat(m.findings, judge(m.found, m.exempt, m.settled, noted), checkList(list, m.found),
		checkPlaces(list, m.found, m.tree, m.heads), stale, checkCompared(m.tree, m.heads), held, lists, lost, rates, record)
	for _, f := range findings {
		fmt.Fprintln(w, f)
	}
	if len(findings) > 0 {
		return fmt.Errorf("%d findings: write the comment in own words and cite the source; %s and overlap.go state the rules", len(findings), snapshotFile)
	}
	return nil
}

// needed reports whether a run needs an exemption: its file does not name the
// source, or only another file of it.
func needed(r *run) bool { return (!r.named || r.quoted) && r.size != shortWords }

// exemptible reports whether a row of [exemptFile] may be for the run: one that
// needs it, or one of a note, whose runs the ledger counts until a row says why
// they stay, whatever the note names.
func exemptible(r *run) bool { return needed(r) || isNote(r.file) }

// dropExempt takes the rows out of [exemptFile] that no run needs any more,
// and returns the others: a file that got an attribution needs none.
func dropExempt(w *bytes.Buffer, root string, m *measurement) ([]exemption, error) {
	used := map[exemption]bool{}
	for _, e := range m.settled {
		used[e] = true
	}
	for i := range m.found {
		if r := &m.found[i]; exemptible(r) {
			used[r.exemption()] = true
		}
	}
	gone := func(e exemption) bool { return e.source != specSource && !used[e] }
	if !slices.ContainsFunc(m.exempt, gone) {
		return m.exempt, nil
	}
	name := filepath.Join(root, filepath.FromSlash(exemptFile))
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	lines := slices.DeleteFunc(strings.Split(string(raw), "\n"), func(l string) bool {
		cols := strings.Split(l, "\t")
		if len(cols) != 5 || strings.HasPrefix(l, "#") || !gone(exemption{cols[0], cols[1], cols[2], cols[3]}) {
			return false
		}
		fmt.Fprintf(w, "exempt.tsv: the row of %s for %s %s is not needed any more and dropped\n", cols[0], cols[1], cols[2])
		return true
	})
	return slices.DeleteFunc(m.exempt, gone), writeFile(name, strings.Join(lines, "\n"))
}

// runUpstream measures the module against the commit rev of every clone, the
// heads of the sources, and reports what a lift of the pins would bring: a run
// the record does not hold, a file closely parallel to a source file it is not
// to at the pin. Nothing is written.
func runUpstream(w *bytes.Buffer, root string, dirs clones, rev string) error {
	trees, err := sourceTrees(root, dirs)
	if err != nil {
		return err
	}
	for i := range trees {
		if trees[i].commit, err = trees[i].resolve(rev); err != nil {
			return err
		}
	}
	m, err := measureAll(w, root, trees)
	if err != nil {
		return err
	}
	committed, err := readSnapshot(filepath.Join(root, filepath.FromSlash(snapshotFile)))
	if err != nil {
		return err
	}
	pairs, err := readParallels(root)
	if err != nil {
		return err
	}
	var findings []string
	for _, k := range measures {
		now, was := recordAll(slices.DeleteFunc(slices.Clone(m.found), func(r run) bool { return r.size != k.size })), *k.of(&committed)
		for _, f := range sortedKeys(now) {
			_, fresh, _ := compare(was[f], now[f])
			for _, r := range fresh {
				findings = append(findings, fmt.Sprintf("%s would have %d more words of %s %s in %s (%s)", f, r.Words, r.Source, r.File, k.name, r.Hash))
			}
		}
	}
	for _, f := range sortedKeys(m.pairs) {
		for _, p := range m.pairs[f] {
			if !slices.ContainsFunc(pairs[f], func(o parallel) bool { return o.place() == p.place() }) {
				findings = append(findings, fmt.Sprintf("%s would be closely parallel to %s %s, by %s", f, p.Source, p.File, p.By))
			}
		}
	}
	read, err := readLists(root)
	if err != nil {
		return err
	}
	unread, _ := unreadLists(m.lists, read, m.tree.Compared().Rows)
	for i := range unread {
		findings = append(findings, fmt.Sprintf("a list nobody has read: %s", &unread[i]))
	}
	for _, f := range findings {
		fmt.Fprintln(w, "headercheck: upstream:", f)
	}
	if len(findings) > 0 {
		return fmt.Errorf("%d findings at the heads of the sources: the next lift rewords the text or records it", len(findings))
	}
	return nil
}

// readSources calls f with every file of the sources and returns the head of
// each by its path.
func readSources(w *bytes.Buffer, trees []sourceTree, f func(at place, text string)) (heads [fileheader.SourceCount]map[string]string, err error) {
	for _, st := range trees {
		heads[st.source] = map[string]string{}
		unread, err := st.read(func(name, text string) {
			f(place{st.source, name}, text)
			heads[st.source][name] = strings.Clone(text[:min(len(text), fileheader.HeadBytes)])
		})
		if err != nil {
			return heads, err
		}
		fmt.Fprintf(w, "headercheck: read %d files of %s at %.8s, below %v; %d have no comments of a known form\n",
			len(heads[st.source]), st.source, st.commit, st.roots, unread)
	}
	return heads, nil
}

// checkCompared holds each row of compared.tsv to a file of its source. A
// source without a clone (heads has no files of it) is not looked up: its row
// says what a read compared.
func checkCompared(tree *fileheader.Tree, heads [fileheader.SourceCount]map[string]string) []string {
	var out []string
	for _, r := range tree.Compared().Rows {
		if !tree.Has(r.Path) {
			out = append(out, fmt.Sprintf("compared.tsv: %s is gone", r.Path))
		} else if _, ok := heads[r.Source][r.File]; !ok && heads[r.Source] != nil {
			out = append(out, fmt.Sprintf("compared.tsv: %s: %s has no %s at its commit", r.Path, r.Source, r.File))
		}
	}
	return out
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
		if !r.named || r.quoted || r.size == shortWords || strings.HasSuffix(r.file, ".md") { // a page has no copyright line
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
	names, err := fileheader.Tracked(root)
	if err != nil {
		return nil, err
	}
	tree, err := fileheader.ReadTracked(root, names)
	if err != nil {
		return nil, err
	}
	files := append(chip.Files(), tree.CitedCHIP(slices.Collect(maps.Keys(heads[fileheader.CHIP])))...)
	now, gone := fileheader.CollectNotices(heads, files)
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

// isProduction reports whether a source file has texts of its own: no test,
// no example of a test, no text of the specification or its data model.
func isProduction(name string) bool {
	return !isSourceTest(name) && !isModelOutput(name) && !strings.Contains(name, ".test.") &&
		!strings.HasPrefix(name, "support/models/") && !strings.HasPrefix(name, "packages/model/src/standard/")
}

// fillLiterals reads the string literals of the module's production code. A
// generated file has those of its generator and of the model. They go into
// comments as well: a comment of a source can stand in a literal.
func (c *corpus) fillLiterals(comments *corpus, root string, names []string, tree *fileheader.Tree) error {
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") || strings.Contains(name, "/testdata/") || !tree.Has(name) || tree.Verdict(name).Generated {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // G304: a tracked file
		if err != nil {
			return err
		}
		literals := fileheader.Literals(name, raw)
		c.add(name, literals)
		comments.add(name, literals)
	}
	return nil
}

// fill reads the comments of the tracked files into the corpus and reports
// each it could not.
func (c *corpus) fill(w *bytes.Buffer, short *corpus, root string, names []string, tree *fileheader.Tree) ([]string, error) {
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
		texts := fileheader.Runs(blocks)
		c.add(name, texts)
		short.add(name, texts)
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

// judge, with the exemptions of short runs and texts settled, finds the runs
// whose source the file does not name and that have no exemption of their own,
// and the exemptions no run needs.
func judge(found []run, exempt, settled []exemption, noted func(*run) bool) []string {
	var findings []string
	used := map[exemption]bool{}
	for _, e := range settled {
		used[e] = true
	}
	for i := range found {
		r := &found[i]
		if e := r.exemption(); exemptible(r) && slices.Contains(exempt, e) {
			used[e] = true
			continue
		}
		if !needed(r) || noted(r) {
			continue
		}
		findings = append(findings, fmt.Sprintf("the file does not name the source of %s", r))
	}
	for _, e := range exempt {
		if !used[e] && e.source != specSource { // those are of -spectext
			findings = append(findings, fmt.Sprintf("exempt.tsv: %s has no unnamed run %s of %s %s", e.file, e.hash, e.source, e.from))
		}
	}
	return findings
}

// isNote reports whether name is a working note, which quotes its sources
// beside their citations: it names the source, and has no copyright line.
func isNote(name string) bool {
	return strings.HasPrefix(name, "notes/") && strings.HasSuffix(name, ".md")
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
