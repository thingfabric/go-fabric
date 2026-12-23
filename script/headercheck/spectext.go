// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// This file compares the tracked text with the Matter specification. A comment
// or a page gives the section number, the names the specification defines, the
// values, and the obligation in the module's own words; it gives no sentence
// of the specification.
//
// The specification is not in the repository, and its text enters neither a
// file nor an output: a finding names the file, its line, the number of words
// and the section. [specEnv] names the directory with the text of the
// documents; without it, or with one missing, the check does not run (exit 2).
//
// What it found is on record by file (specFile), bound to the words of each:
// TestHeadercheckSpecText fails for a file whose words are others, so a text
// changes with a run of the check. The record of two branches merges as the
// files do.

// specEnv is the environment variable that names the directory with the
// specification's documents as text files.
const specEnv = "MATTER_SPEC_TEXT"

// specFile is the record: a comment for each document with its hash, then
// path, the hash of the file's words and the number of runs, separated by
// tabs. A file that is no text has none, nor has by its row of unchecked.tsv a
// third party's text kept verbatim or a list a program writes from files that
// are compared.
const specFile = "script/headercheck/spectext.tsv"

// specWords is the shortest run that counts.
const specWords = 8

// specSource stands for the specification in exempt.tsv, where the source
// file is a section number.
const specSource = "specification"

// specDocuments are the documents the check needs, as the line "Document:" on
// the title page names them, with the version the module implements.
var specDocuments = []string{
	"Matter-1.6.1-Core-Specification", "Matter-1.6.1-Application-Cluster-Specification",
	"Matter-1.6.1-Device-Library-Specification", "Matter-1.6.1-Standard-Namespaces",
}

// titleWithin is how far into a document its title is looked for.
const titleWithin = 1000

type specDocument struct {
	title, hash string
	words       []string
	// section is the section each word stands in.
	section []string
	text    string
}

// heading is a line that opens a section; one of a table of contents ends in
// leaders and a page number.
var (
	heading = regexp.MustCompile(`^\s*(\d+(?:\.\d+)+)\.?\s+\p{Lu}`)
	leaders = regexp.MustCompile(`(?:\. ?){4,}\s*\d+\s*$`)
)

func readDocument(raw []byte) specDocument {
	sum := sha256.Sum256(raw)
	d := specDocument{hash: hex.EncodeToString(sum[:]), text: string(raw)}
	head := string(raw[:min(len(raw), titleWithin)])
	for _, t := range specDocuments {
		if strings.Contains(head, t) {
			d.title = t
		}
	}
	at := "front matter"
	for line := range strings.Lines(string(raw)) {
		if leaders.MatchString(line) {
			continue
		}
		if m := heading.FindStringSubmatch(line); m != nil {
			at = "§" + m[1]
		}
		for _, w := range fileheader.Words(line) {
			d.words, d.section = append(d.words, w), append(d.section, at)
		}
	}
	return d
}

func readDocuments(dir string) ([]specDocument, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: %s names no directory with the text of the specification: the check was not run", errEnv, specEnv)
	}
	names, err := filepath.Glob(filepath.Join(dir, "*.txt"))
	if err != nil {
		return nil, err
	}
	var out []specDocument
	for _, name := range names {
		raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the directory the caller names
		if err != nil {
			return nil, err
		}
		d := readDocument(raw)
		if d.title != "" && !slices.ContainsFunc(out, func(o specDocument) bool { return o.hash == d.hash }) {
			out = append(out, d)
		}
	}
	for _, t := range specDocuments {
		if !slices.ContainsFunc(out, func(d specDocument) bool { return d.title == t }) {
			return nil, fmt.Errorf("%w: %s has no text of the %s: the check was not run", errEnv, specEnv, t)
		}
	}
	return out, nil
}

// quotedText is a string of a JSON file.
var quotedText = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

// textOf are all the texts of a tracked file: its comments or paragraphs and
// its string literals, or, of a file of no known form, its paragraphs. ok is
// false for a file that is no text, a third party's or a written list.
func textOf(tree *fileheader.Tree, kept *fileheader.Unchecked, name string, raw []byte) (texts []fileheader.Block, ok bool, err error) {
	if name == specFile || bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) || slices.Contains([]fileheader.Class{fileheader.ClassThirdParty, fileheader.ClassWritten}, kept.Class(name)) {
		return nil, false, nil
	}
	if tree.Has(name) {
		blocks, err := tree.Blocks(name)
		if err != nil {
			return nil, true, err
		}
		return slices.Concat(fileheader.Runs(blocks), fileheader.Literals(name, raw)), true, nil
	}
	if strings.HasSuffix(name, ".json") {
		line, last := 1, 0
		for _, m := range quotedText.FindAllSubmatchIndex(raw, -1) {
			line += bytes.Count(raw[last:m[0]], []byte("\n"))
			last = m[0]
			texts = append(texts, fileheader.Block{Line: line, End: line, Text: string(raw[m[2]:m[3]])})
		}
		return texts, true, nil
	}
	blocks, err := fileheader.Comments("text.md", raw)
	return blocks, true, err
}

// specHash is the hash of the words of the texts.
func specHash(texts []fileheader.Block) string {
	h := sha256.New()
	for _, b := range texts {
		_, _ = h.Write([]byte(strings.Join(fileheader.Words(b.Text), " ") + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// specRow is one row of the record.
type specRow struct {
	hash string
	runs int
}

func readSpecRecord(root string) (map[string]specRow, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(specFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	out := map[string]specRow{}
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 {
			return nil, fmt.Errorf("%s:%d: want path, hash and the number of runs, separated by tabs", specFile, i+1)
		}
		n, err := strconv.ParseUint(cols[2], 10, 31)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", specFile, i+1, err)
		}
		out[cols[0]] = specRow{cols[1], int(n)}
	}
	return out, nil
}

// specIndex finds the words of the documents.
type specIndex struct {
	docs []specDocument
	at   map[uint64][2]int32
}

func newSpecIndex(docs []specDocument) *specIndex {
	x := &specIndex{docs: docs, at: map[uint64][2]int32{}}
	for d := range docs {
		windows(docs[d].words, specWords, func(h uint64, at int) {
			if _, ok := x.at[h]; !ok {
				x.at[h] = [2]int32{int32(d), int32(at)} //nolint:gosec // G115: a count of words
			}
		})
	}
	return x
}

// specRun is a run of the specification's words in a file. It holds the words
// for their hash only, which no output shows in clear.
type specRun struct {
	line, words   int
	hash          string
	title, number string
}

func (x *specIndex) runs(texts []fileheader.Block) []specRun {
	out := make([]specRun, 0, 4) // nearly always none
	for _, b := range texts {
		var best []specRun
		most := 0
		for _, words := range readings(b.Text) {
			found := map[int][2]int32{}
			windows(words, specWords, func(h uint64, at int) {
				if p, ok := x.at[h]; ok {
					found[at] = p
				}
			})
			var list []specRun
			n := 0
			for i := 0; i < len(words) && len(found) > 0; i++ {
				p, ok := found[i]
				if !ok {
					continue
				}
				start := i
				for ok {
					i++
					_, ok = found[i]
				}
				run := words[start : i-1+specWords]
				n += len(run)
				d := x.docs[p[0]]
				list = append(list, specRun{b.Line, len(run), fileheader.HashWords(run), d.title, d.section[p[1]]})
			}
			if n > most {
				best, most = list, n
			}
		}
		out = append(out, best...)
	}
	return out
}

// specOutcome is what the check says of one file; row is nil for one that was
// not compared.
type specOutcome struct {
	row  *specRow
	runs []specRun
	used []exemption
	// capitals are the lines with a keyword in capitals.
	capitals []int
}

// compareSpec compares every file.
func compareSpec(x *specIndex, root string, names []string, tree *fileheader.Tree, kept *fileheader.Unchecked, exempt []exemption) ([]specOutcome, error) {
	all, errs := make([]specOutcome, len(names)), make([]error, len(names))
	fileheader.Each(len(names), func(i int) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(names[i]))) //nolint:gosec // G304: a tracked file
		if err != nil {
			errs[i] = err
			return
		}
		texts, ok, err := textOf(tree, kept, names[i], raw)
		if !ok || err != nil {
			errs[i] = err
			return
		}
		for _, r := range x.runs(texts) {
			if e := (exemption{names[i], specSource, r.number, r.hash}); slices.Contains(exempt, e) {
				all[i].used = append(all[i].used, e)
			} else {
				all[i].runs = append(all[i].runs, r)
			}
		}
		all[i].capitals = capitals(texts)
		all[i].row = &specRow{specHash(texts), len(all[i].runs)}
	})
	return all, cmpErr(errs)
}

// runSpecText compares the tracked text below root with the documents in dir.
// A write takes a lower number of runs into the record, never a higher one: one
// that has to stay has its row in exempt.tsv. A keyword in capitals is no matter
// of the record.
func runSpecText(w *bytes.Buffer, root, dir string, write bool) error {
	docs, err := readDocuments(dir)
	if err != nil {
		return err
	}
	x := newSpecIndex(docs)
	names, err := fileheader.Tracked(root)
	if err != nil {
		return err
	}
	tree, err := fileheader.ReadTracked(root, names)
	if err != nil {
		return err
	}
	exempt, err := readExempt(filepath.Join(root, filepath.FromSlash(exemptFile)))
	if err != nil {
		return err
	}
	kept, err := fileheader.ReadUnchecked(root, fileheader.HeaderCheck)
	if err != nil {
		return err
	}
	was, err := readSpecRecord(root)
	if err != nil {
		return err
	}
	all, err := compareSpec(x, root, names, tree, kept, exempt)
	if err != nil {
		return err
	}
	r := specReport{w: w, was: was}
	r.text.WriteString("# path\thash of its words\truns\n")
	for _, d := range docs {
		fmt.Fprintf(&r.text, "# %s\t%s\n", d.title, d.hash)
	}
	for i := range all {
		if all[i].row != nil {
			r.add(names[i], &all[i])
		}
	}
	r.unused(exempt)
	fmt.Fprintf(w, "spectext: %d of %d tracked files are text; %d runs of %d words or more of the specification\n", r.files, len(names), r.runs, specWords)
	switch {
	case write && (r.failed == 0 || len(was) == 0): // empty: its introduction
		return os.WriteFile(filepath.Join(root, filepath.FromSlash(specFile)), []byte(r.text.String()), 0o644) //nolint:gosec // G306: a committed file
	case r.failed+r.capitals > 0:
		return fmt.Errorf("%d findings", r.failed+r.capitals)
	case r.stale > 0 || len(was) != r.files:
		return fmt.Errorf("%s holds the words of other texts for %d files: run `make spectext-report` and commit it", specFile, max(r.stale, len(was)-r.files))
	}
	return nil
}

// specReport is what a run says of the files, and the record it would write.
type specReport struct {
	w    *bytes.Buffer
	was  map[string]specRow
	text strings.Builder
	// used are the rows of [exemptFile] a text has the run of.
	used []exemption

	files, runs, failed, stale, capitals int
}

// add reports the outcome of the file called name.
func (r *specReport) add(name string, o *specOutcome) {
	r.used = append(r.used, o.used...)
	r.files, r.runs, r.capitals = r.files+1, r.runs+o.row.runs, r.capitals+len(o.capitals)
	fmt.Fprintf(&r.text, "%s\t%s\t%d\n", name, o.row.hash, o.row.runs)
	before := r.was[name]
	if before != *o.row {
		r.stale++
	}
	for _, run := range o.runs {
		fmt.Fprintf(r.w, "%s:%d: %d words of the %s, %s (%s)\n", name, run.line, run.words, run.title, run.number, run.hash)
	}
	if o.row.runs > before.runs {
		r.failed++
		fmt.Fprintf(r.w, "%s has %d runs, the record %d: state the section and the obligation in own words\n", name, o.row.runs, before.runs)
	}
	for _, l := range o.capitals {
		fmt.Fprintf(r.w, "%s:%d: a keyword in capitals: %s\n", name, l, inLowerCase)
	}
}

// unused reports the rows of [exemptFile] that no text needs.
func (r *specReport) unused(exempt []exemption) {
	for _, e := range exempt {
		if e.source == specSource && !slices.Contains(r.used, e) {
			r.failed++
			fmt.Fprintf(r.w, "exempt.tsv: %s has no run %s of the specification's %s\n", e.file, e.hash, e.from)
		}
	}
}
