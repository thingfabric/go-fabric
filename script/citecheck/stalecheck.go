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
)

// A citation keeps its line numbers when a lift moves the code under them,
// and reads like a good one afterwards: the file exists, the lines exist,
// and a name of the sentence may even stand near them. What tells it apart
// is the commit it was written at. A citation is stale when none of its
// names stands in the cited lines at the commit followed, while at an
// earlier one the first line of code of the range declares it, and that
// line still stands in the file once, elsewhere. stale.json lists them with
// the line the code has now; citecheckStaleRatchet holds their number.
//
// Not every row is wrong: a sentence may name one thing and cite another.
// Such a sentence gives the name of what it cites, and the row goes. Bare line parts have no names of their own here
// and are not compared.
//
// Only -earlier (make cite-report) compares: it reads the files at every
// earlier commit, which the clones of ci.yml do not hold — matter.js's
// would fetch them blob by blob, connectedhomeip's has one commit. The
// ratchet reads the committed list and runs everywhere.

// The commits followed before, newest first: parity/schema.json's
// matter.sourceCommit and the Makefile's CHIP_TEST_IMAGE_COMMIT of the
// lifts. A lift puts the commit it leaves in front.
var earlier = earlierCommits{
	matter: []string{
		"effbe215178f50e654c72b67f8f1df3b32d4b258",
		"db91886cbe742f28d2d6ae513dfc33988436bf02",
		"b25ed9604f2825857b8de28a3c29cae8124a7e49",
		"db021da06bafe6766cd1a05d505cea03b9ec5081",
		"862ad75f4d3c7ab528b8a3954168146082cad8a6",
		"0ceb202d28edc82f1ce131afde06e18a87c58a11",
		"85cf66472b02763fe3b9c736ebab443b999a95a1",
	},
	chip: []string{"6170af8461b10b1766044122ac83332c6d00ab20"},
}

// earlierCommits are the commits of the two sources followed before.
type earlierCommits struct{ matter, chip []string }

// staleEntry is one row of stale.json.
type staleEntry struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Citation   string `json:"citation"`
	Resolved   string `json:"resolved"`
	Identifier string `json:"identifier"`
	Fits       string `json:"fitsAt"`
	Now        int    `json:"now"`
}

// writeStale compares every citation at the commits followed with the
// earlier ones and writes stale.json to dir.
func writeStale(root, matterDir, chipDir, dir string, before earlierCommits) error {
	pin, err := readPin(root)
	if err != nil {
		return err
	}
	cites, ments, err := collect(root)
	if err != nil {
		return err
	}
	matter, err := openRepo(matterDir, "matter.js", "MATTERJS_DIR")
	if err != nil {
		return err
	}
	defer matter.close()
	rows, err := staleMatter(matter, pin, before.matter, cites)
	if err != nil {
		return err
	}
	if harness := readHarness(root); chipDir != "" && harness != "" {
		chip, err := openRepo(chipDir, chipTreeName, "CHIP_ROOT")
		if err != nil {
			return err
		}
		defer chip.close()
		chip.whole = true
		more, err := staleChip(chip, harness, before.chip, ments, matterCommits(matter))
		if err != nil {
			return err
		}
		rows = append(rows, more...)
	}
	slices.SortStableFunc(rows, func(a, b staleEntry) int {
		if a.File != b.File {
			return strings.Compare(a.File, b.File)
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Citation, b.Citation)
	})
	if rows == nil {
		rows = []staleEntry{}
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "stale.json"), append(data, '\n'), 0o644) //nolint:gosec // G306: a committed artefact
}

// staleMatter reads the matter.js citations checked at the pin.
func staleMatter(repo *gitRepo, pin string, before []string, cites []citation) ([]staleEntry, error) {
	now, err := repo.at(pin)
	if err != nil {
		return nil, fmt.Errorf("%w: the pin %s: %w", errEnv, pin, err)
	}
	old, err := earlierTrees(repo, before)
	if err != nil {
		return nil, err
	}
	var rows []staleEntry
	for i := range cites {
		c := &cites[i]
		if c.Server || c.Bare {
			continue
		}
		r := checkAt(repo, now, *c)
		if r.env != nil {
			return nil, r.env
		}
		if r.hard != "" || r.commit != "" && r.commit != now.sha {
			continue
		}
		row, ok, err := staleAt(now, old, r.resolved, c.Lo, c.Hi, c.Idents)
		if err != nil {
			return nil, err
		}
		if ok {
			row.File, row.Line, row.Citation = c.File, c.Line, c.Text
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// staleChip reads the chip citations checked at the harness commit.
func staleChip(repo *gitRepo, harness string, before []string, ments []mention, matterCommit func(string) string) ([]staleEntry, error) {
	now, err := repo.at(harness)
	if err != nil {
		return nil, fmt.Errorf("%w: the harness commit %s: %w", errEnv, harness, err)
	}
	old, err := earlierTrees(repo, before)
	if err != nil {
		return nil, err
	}
	ix, names := newChipIndex(now), newChipNames(ments)
	var rows []staleEntry
	for i := range ments {
		m := &ments[i]
		if m.Kind != mentionChip || !m.HasLine {
			continue
		}
		if sha := chipCommit(m, matterCommit); sha != "" && !strings.HasPrefix(harness, sha) {
			continue
		}
		resolved, _, _ := names.resolve(ix, m.File, m.Path)
		if resolved == "" {
			continue
		}
		row, ok, err := staleAt(now, old, resolved, m.Lo, m.Hi, m.Idents)
		if err != nil {
			return nil, err
		}
		if ok {
			row.File, row.Line, row.Citation = m.File, m.Line, m.Text
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// earlierTrees opens the trees at commits; a clone without one of them is
// errEnv, since a comparison that did not run is not a clean one.
func earlierTrees(repo *gitRepo, commits []string) ([]*gitTree, error) {
	out := make([]*gitTree, 0, len(commits))
	for _, sha := range commits {
		t, err := repo.at(sha)
		if err != nil {
			return nil, fmt.Errorf("%w: the earlier commit %s: %w", errEnv, sha, err)
		}
		out = append(out, t)
	}
	return out, nil
}

// staleAt compares the lines lo to hi of file p with the earlier trees,
// newest first. ok is set when none of idents stands in them now and the
// range declares one at an earlier commit, on a line p has once now.
func staleAt(now *gitTree, old []*gitTree, p string, lo, hi int, idents []string) (row staleEntry, ok bool, err error) {
	lines, err := now.content(p)
	if err != nil {
		return row, false, err
	}
	if len(idents) == 0 || lo < 1 || hi < lo || hi > len(lines) {
		return row, false, nil
	}
	for _, id := range idents {
		if namedIn(lines[lo-1:hi], id) {
			return row, false, nil
		}
	}
	for _, t := range old {
		if !slices.Contains(t.files(), p) {
			continue
		}
		var was []string
		if was, err = t.content(p); err != nil {
			return row, false, err
		}
		if hi > len(was) {
			continue
		}
		first := firstCode(was[lo-1 : hi])
		if first == "" {
			continue
		}
		at := slices.Index(lines, first)
		if at < 0 || slices.Contains(lines[at+1:], first) {
			continue // gone, or no line to tell it by
		}
		if encloses(lines, at, lo-1) {
			continue // the range is a part of what declares the name
		}
		for _, id := range idents {
			if namedIn([]string{first}, id) {
				return staleEntry{Resolved: p, Identifier: id, Fits: t.sha[:8], Now: at + 1}, true, nil
			}
		}
	}
	return row, false, nil
}

// encloses reports whether the body lines[at] opens still holds line to:
// every line between them stands deeper, or closes the head's parameters.
func encloses(lines []string, at, to int) bool {
	if at >= to {
		return false
	}
	depth := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	head := depth(lines[at])
	for _, l := range lines[at+1 : to+1] {
		if strings.TrimSpace(l) == "" || depth(l) > head {
			continue
		}
		if s := strings.TrimSpace(l); s == "{" || strings.HasPrefix(s, ")") && strings.HasSuffix(s, "{") {
			continue
		}
		return false
	}
	return true
}

// namedIn reports whether one of lines names id, in Go's spelling or in
// lower camel case.
func namedIn(lines []string, id string) bool {
	return len(occurrences(lines, id, true)) > 0 || len(lowerCamel(lines, id)) > 0
}

// firstCode is the first of lines that is neither empty nor a comment nor
// only closing brackets, "" for none.
func firstCode(lines []string) string {
	for i, l := range lines {
		s := strings.TrimSpace(l)
		if edgeOf(lines, i+1) != "" || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*") || strings.HasPrefix(s, "*") {
			continue
		}
		return l
	}
	return ""
}
