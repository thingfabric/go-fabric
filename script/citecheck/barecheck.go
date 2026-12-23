// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The bare line parts (":12-14") of the comments: each means the file named
// last before it in its paragraph, and is checked there — at the commit its
// sentence names, else the one named last before it, else the commit
// followed. One no file stands before is a finding as well: a reader cannot
// tell what it cites. The findings are counted per Go file in bare.json,
// which citecheck_test.go holds exactly, so a new one fails; the count of a
// file does not move with its lines.

// bareFindings are a Go file's bare line parts nothing can be read at.
type bareFindings struct {
	File string `json:"file"`
	// NoFile: no file is named before it in the paragraph.
	NoFile int `json:"noFile,omitempty"`
	// Gone: the file is not in the tree, or its name is ambiguous.
	Gone int `json:"fileNotFound,omitempty"`
	// Beyond: the file is shorter.
	Beyond int `json:"beyondEnd,omitempty"`
}

func (b *bareFindings) sum() int { return b.NoFile + b.Gone + b.Beyond }

// bareSummary is the outcome of the check.
type bareSummary struct {
	read  int // the bare parts of Go files that cite a source
	other int // of them, those after a file of another language or tree
	files []bareFindings
	edges []edgeEntry // the references of [edgeOf]
}

func (s *bareSummary) findings() int {
	n := 0
	for i := range s.files {
		n += s.files[i].sum()
	}
	return n
}

// readBare opens the trees and runs checkBare.
func readBare(root, pin, matterDir, chipDir string, ments []mention) (bareSummary, error) {
	if chipDir != "" && readHarness(root) == "" {
		chipDir = ""
	}
	mv := &mover{cited: map[string][]string{}}
	done, err := mv.open(root, pin, matterDir, chipDir)
	defer done()
	if err != nil {
		return bareSummary{}, err
	}
	if mv.chip != nil {
		mv.chip.names = newChipNames(ments)
	}
	return mv.checkBare(root)
}

// checkBare reads the bare line parts of every Go file that cites one of
// the two trees. Without a chip clone the parts after a chip file are not
// checked and count as another tree's.
func (mv *mover) checkBare(root string) (bareSummary, error) {
	var sum bareSummary
	_, err := walk(root, func(name, src string) error {
		if strings.HasPrefix(name, "script/citecheck/") {
			return nil
		}
		row := bareFindings{File: name}
		segs := segments(src)
		cites := false
		for i := range segs {
			for _, r := range places(segs[i].text) {
				cites = cites || !r.bare && r.numHi > 0
			}
		}
		if !cites {
			return nil
		}
		for i := range segs {
			if err := mv.bareOf(name, segs[i], &row, &sum); err != nil {
				return err
			}
		}
		if row.sum() > 0 {
			sum.files = append(sum.files, row)
		}
		return nil
	})
	return sum, err
}

// bareOf reads the bare line parts of one paragraph.
func (mv *mover) bareOf(name string, seg segment, row *bareFindings, sum *bareSummary) error {
	if strings.Contains(seg.text, serverName) {
		return nil
	}
	refs := places(seg.text)
	labels := mv.bareLabels(seg.text)
	for i := range refs {
		r := &refs[i]
		if !r.bare || seg.code && !strings.Contains(seg.text[:r.lo], "//") && len(refs) == 1 {
			continue // a slice expression is no line part
		}
		sum.read++
		if r.path == "" {
			if r.sure {
				sum.other++
				continue
			}
			row.NoFile++
			continue
		}
		p := mv.mjs
		if r.chip {
			p = mv.chip
		}
		if p == nil {
			sum.other++
			continue
		}
		t := p.to
		if l := labelOf(seg, labels, r); l != nil {
			t = l.tree
		}
		if t == nil {
			sum.other++ // at another chip commit: not a tree the guard reads
			continue
		}
		file := p.resolve(t, name, r.path)
		if file == "" {
			row.Gone++
			continue
		}
		lines, err := t.content(file)
		if err != nil {
			return err
		}
		if lo, hi := lineRange(seg.text[r.numLo:r.numHi]); lo < 1 || hi < lo || hi > len(lines) {
			row.Beyond++
		} else if e := edgeOf(lines, lo); e != "" {
			sum.edges = append(sum.edges, edgeEntry{File: name, Line: seg.lines[r.numHi-1], Citation: seg.text[r.numLo:r.numHi], Resolved: file, Starts: e})
		}
	}
	return nil
}

// bareLabel is a commit a paragraph names, with its tree; nil for a chip
// commit other than the harness one, which CI's clone does not have.
type bareLabel struct {
	lo, hi int
	chip   bool
	tree   *gitTree
}

func (mv *mover) bareLabels(text string) []bareLabel {
	var out []bareLabel
	for _, sp := range shaSpans(text) {
		sha := text[sp[0]:sp[1]]
		if t, err := mv.mjs.repo.at(sha); err == nil {
			out = append(out, bareLabel{sp[0], sp[1], false, t})
			continue
		}
		l := bareLabel{sp[0], sp[1], true, nil}
		if mv.chip != nil && strings.HasPrefix(mv.chip.to.sha, sha) {
			l.tree = mv.chip.to
		}
		out = append(out, l)
	}
	return out
}

// labelOf is the label a bare part reads by: the nearest of its sentence,
// else the last before it, nil for none.
func labelOf(seg segment, labels []bareLabel, r *place) *bareLabel {
	s, e := sentenceAt(seg, r.lo, r.hi)
	var in, before *bareLabel
	for i := range labels {
		l := &labels[i]
		if l.chip != r.chip {
			continue
		}
		switch {
		case l.lo >= s && l.hi <= e:
			if in == nil || gap(l.lo, l.hi, r.lo, r.hi) < gap(in.lo, in.hi, r.lo, r.hi) {
				in = l
			}
		case l.hi <= s:
			before = l
		}
	}
	if in != nil {
		return in
	}
	return before
}

func writeBare(dir string, s bareSummary) error {
	if s.files == nil {
		s.files = []bareFindings{}
	}
	var b strings.Builder
	b.WriteString("[")
	for i := range s.files {
		row, err := json.Marshal(&s.files[i])
		if err != nil {
			return err
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "\n  %s", row)
	}
	b.WriteString("\n]\n")
	return os.WriteFile(filepath.Join(dir, "bare.json"), []byte(b.String()), 0o644) //nolint:gosec // G306: a committed artefact
}

// bareRow is the summary row citecheckBareRatchet holds.
const bareRow = "**Bare line parts that cite nothing a reader can open**"

func writeBareSummary(b *strings.Builder, s bareSummary) {
	fmt.Fprintf(b, "\n## Bare line parts\n\nRead by paragraph: each means the file named last before it, at its sentence's commit. The findings are counted per Go file in bare.json.\n\n")
	fmt.Fprintf(b, "| Metric | Count |\n|---|---|\n")
	row := func(k string, v int) { fmt.Fprintf(b, "| %s | %d |\n", k, v) }
	noFile, gone, beyond := 0, 0, 0
	for i := range s.files {
		noFile += s.files[i].NoFile
		gone += s.files[i].Gone
		beyond += s.files[i].Beyond
	}
	row("Bare line parts in Go files that cite a source", s.read)
	row("… after a file of another language or tree (not checked)", s.other)
	row("… no file named before it in the paragraph", noFile)
	row("… file not found or ambiguous", gone)
	row("… beyond the end of the file", beyond)
	row(bareRow, s.findings())
}
