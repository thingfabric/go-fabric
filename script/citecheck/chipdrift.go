// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// The chip drift (`make chip-drift FROM=<old harness commit>`): which of the
// connectedhomeip files the production code cites changed between two
// commits, the ones that changed most first — the reading list of a harness
// lift (notes/parity/pin-lifts.md, "Every chip lift"). A measurement, no
// guard: it writes to standard output and exits 0 whatever it found.

// chipHunk is the range of old lines a hunk of the difference replaces;
// an insertion has none and stands behind line lo.
type chipHunk struct{ lo, count int }

// chipFileDiff is one file's difference.
type chipFileDiff struct {
	added, removed int
	gone           bool
	hunks          []chipHunk
}

// touches reports whether a hunk changes a line of lo to hi, or inserts
// between two of them.
func (d *chipFileDiff) touches(lo, hi int) bool {
	return slices.ContainsFunc(d.hunks, func(h chipHunk) bool {
		if h.count == 0 {
			return h.lo >= lo && h.lo < hi
		}
		return h.lo <= hi && h.lo+h.count > lo
	})
}

// parseDiff reads `git diff -U0 --no-renames`, with the paths unprefixed.
func parseDiff(out string) (map[string]*chipFileDiff, error) {
	files := map[string]*chipFileDiff{}
	var cur *chipFileDiff
	rest := 0 // lines of the open hunk still to come
	for line := range strings.Lines(out) {
		line = strings.TrimSuffix(line, "\n")
		if rest > 0 {
			if !strings.HasPrefix(line, `\`) {
				rest--
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			// "diff --git <path> <path>": the same path twice, no renames.
			names := strings.TrimPrefix(line, "diff --git ")
			cur = &chipFileDiff{}
			files[names[:len(names)/2]] = cur
		case strings.HasPrefix(line, "deleted file"):
			cur.gone = true
		case strings.HasPrefix(line, "@@ "):
			parts := strings.Fields(line)
			if cur == nil || len(parts) < 3 {
				return nil, fmt.Errorf("git diff: hunk %q", line)
			}
			lo, oldCount, err := hunkRange(parts[1])
			if err != nil {
				return nil, err
			}
			_, newCount, err := hunkRange(parts[2])
			if err != nil {
				return nil, err
			}
			cur.hunks = append(cur.hunks, chipHunk{lo: lo, count: oldCount})
			cur.removed += oldCount
			cur.added += newCount
			rest = oldCount + newCount
		}
	}
	return files, nil
}

// hunkRange reads "-12,3", "+12" and the like.
func hunkRange(s string) (lo, count int, err error) {
	first, n, several := strings.Cut(s[1:], ",")
	count = 1
	if lo, err = strconv.Atoi(first); err == nil && several {
		count, err = strconv.Atoi(n)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("git diff: range %q: %w", s, err)
	}
	return lo, count, nil
}

// chipDriftFile is one changed chip file with what cites it.
type chipDriftFile struct {
	path  string
	diff  *chipFileDiff
	lines int // of the old file
	// open are the citations that do not name the new commit yet; touched
	// those of them whose lines the difference changes.
	open, touched, all int
	by                 map[string]int
}

// chipDrift writes the drift of the chip files the production code cites
// from the commit from to the commit to.
func chipDrift(root, chipDir, from, to string, w io.Writer) error {
	repo, err := openRepo(chipDir, chipTreeName, "CHIP_ROOT")
	if err != nil {
		return err
	}
	defer repo.close()
	repo.whole = true
	var ix [2]*chipIndex
	for i, sha := range []string{from, to} {
		t, err := repo.at(sha)
		if err != nil {
			return fmt.Errorf("%w: %w", errEnv, err)
		}
		ix[i] = newChipIndex(t)
	}
	_, ments, err := collect(root)
	if err != nil {
		return err
	}
	cited, unresolved := citedChipFiles(ments, ix)
	diff, err := diffOf(repo, ix[0].tree.sha, ix[1].tree.sha, cited)
	if err != nil {
		return err
	}
	var rows []*chipDriftFile
	for path, ms := range cited {
		d := diff[path]
		if d == nil {
			continue
		}
		row := &chipDriftFile{path: path, diff: d, by: map[string]int{}}
		if ix[0].exact[path] {
			lines, err := ix[0].tree.content(path)
			if err != nil {
				return err
			}
			row.lines = len(lines)
		}
		for _, m := range ms {
			row.add(m, ix[0].tree.sha, ix[1].tree.sha)
		}
		rows = append(rows, row)
	}
	_, err = io.WriteString(w, chipDriftText(rows, len(cited), unresolved, from, to))
	return err
}

// add counts the citation m.
func (r *chipDriftFile) add(m *mention, from, to string) {
	r.all++
	r.by[m.File]++
	at := func(sha string) bool {
		return slices.ContainsFunc(m.Shas, func(s string) bool { return strings.HasPrefix(sha, s) })
	}
	if at(to) {
		return
	}
	r.open++
	if m.HasLine && (at(from) || len(m.Shas) == 0) && r.diff.touches(m.Lo, m.Hi) {
		r.touched++
	}
}

// citedChipFiles returns the production code's chip citations by the file
// they name, at the old commit or, for a file new since, at the new one,
// and the ones that name no file or several.
func citedChipFiles(ments []mention, ix [2]*chipIndex) (cited map[string][]*mention, unresolved []*mention) {
	cited = map[string][]*mention{}
	for i := range ments {
		m := &ments[i]
		if m.Kind != mentionChip || strings.HasSuffix(m.File, "_test.go") || strings.HasSuffix(m.File, "_gen.go") {
			continue
		}
		path, _, _ := ix[0].resolve(m.Path)
		if path == "" {
			path, _, _ = ix[1].resolve(m.Path)
		}
		switch {
		case path != "":
			cited[path] = append(cited[path], m)
		case !m.ByFile: // one the Go file bound may be another project's
			unresolved = append(unresolved, m)
		}
	}
	return cited, unresolved
}

// diffOf is the difference of the cited files, in one git call.
func diffOf(repo *gitRepo, from, to string, cited map[string][]*mention) (map[string]*chipFileDiff, error) {
	if len(cited) == 0 {
		return nil, nil
	}
	args := []string{"diff", "-U0", "--no-renames", "--no-prefix", "--no-color", "--no-ext-diff", from, to, "--"}
	for path := range cited {
		args = append(args, ":(literal)"+path)
	}
	out, err := repo.git(args...)
	if err != nil {
		return nil, err
	}
	return parseDiff(string(out))
}

// chipDriftText is the reading list and, below it, what could not be
// resolved.
func chipDriftText(rows []*chipDriftFile, cited int, unresolved []*mention, from, to string) string {
	var w strings.Builder
	slices.SortFunc(rows, func(a, b *chipDriftFile) int {
		return cmp.Or(cmp.Compare(b.diff.added+b.diff.removed, a.diff.added+a.diff.removed), cmp.Compare(a.path, b.path))
	})
	fmt.Fprintf(&w, "connectedhomeip %s to %s: %d of the %d files the production code cites changed\n", short(from), short(to), len(rows), cited)
	fmt.Fprintf(&w, "old lines gone, +added -removed, citations not at %s (of them on changed lines), file, cited by\n\n", short(to))
	for _, r := range rows {
		gone := "new"
		switch {
		case r.diff.gone:
			gone = "gone"
		case r.lines > 0:
			gone = strconv.Itoa(100*r.diff.removed/r.lines) + "%"
		}
		by := make([]string, 0, len(r.by))
		for f := range r.by {
			by = append(by, f)
		}
		slices.SortFunc(by, func(a, b string) int { return cmp.Or(cmp.Compare(r.by[b], r.by[a]), cmp.Compare(a, b)) })
		for i, f := range by {
			by[i] = fmt.Sprintf("%s(%d)", f, r.by[f])
		}
		fmt.Fprintf(&w, "%4s  +%d -%d  %d of %d (%d)  %s <- %s\n", gone, r.diff.added, r.diff.removed, r.open, r.all, r.touched, r.path, strings.Join(by, ", "))
	}
	if len(unresolved) == 0 {
		return w.String()
	}
	fmt.Fprintf(&w, "\nNot measured: %d citations name no file, or several, at both commits\n\n", len(unresolved))
	for _, m := range unresolved {
		fmt.Fprintf(&w, "%s:%d %s\n", m.File, m.Line, m.Text)
	}
	return w.String()
}
