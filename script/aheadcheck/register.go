// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// registerHeading opens the register section in by_design.md.
const registerHeading = "## Ahead of matter.js — register"

// notRecorded is the cell text of a row without a marker.
const notRecorded = "not recorded"

// marker is one file and the text that holds in it while the gap exists.
// A class marker names a class instead; its text is the class's body as
// it stands at the pin, read by resolve.
type marker struct {
	file, text string
	class      string
}

// row is one register row.
type row struct {
	entry   string
	line    int // 1-based line in the register file
	markers []marker
	// noMarker is set when both marker cells read "not recorded".
	noMarker bool
	// problem is a malformed marker cell, reported as a finding.
	problem string
	// surface is the row's measured surface column: "yes", "no", or ""
	// when the table has no such column.
	surface string
}

var (
	codeSpan  = regexp.MustCompile("`([^`]+)`")
	className = regexp.MustCompile(`^class ([A-Za-z_$][A-Za-z0-9_$]*)$`)
)

// parseRegister reads the register table out of by_design.md.
func parseRegister(doc string) ([]row, error) {
	lines := strings.Split(doc, "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == registerHeading {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("no heading %q", registerHeading)
	}
	var rows []row
	colEntry, colFile, colText, colSurface := -1, -1, -1, -1
	inTable := false
	for i := start + 1; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "## ") || (inTable && !strings.HasPrefix(l, "|")) {
			break
		}
		if !strings.HasPrefix(l, "|") {
			continue
		}
		cells := splitRow(l)
		if !inTable {
			for c, name := range cells {
				switch strings.ToLower(name) {
				case "entry":
					colEntry = c
				case "marker file":
					colFile = c
				case "marker text":
					colText = c
				case "surface":
					colSurface = c
				}
			}
			if colEntry < 0 || colFile < 0 || colText < 0 {
				return nil, fmt.Errorf("line %d: the register table names no %q, %q and %q columns", i+1, "Entry", "marker file", "marker text")
			}
			inTable = true
			continue
		}
		if isSeparator(cells) {
			continue
		}
		if len(cells) <= max(colEntry, colFile, colText) {
			return nil, fmt.Errorf("line %d: %d cells, want at least %d", i+1, len(cells), max(colEntry, colFile, colText)+1)
		}
		r := parseRow(cells[colEntry], cells[colFile], cells[colText], i+1)
		if colSurface >= 0 {
			r.surface = surfaceCell(&r, cells, colSurface)
		}
		rows = append(rows, r)
	}
	if !inTable {
		return nil, errors.New("no register table after " + registerHeading)
	}
	if len(rows) == 0 {
		return nil, errors.New("the register table has no rows")
	}
	return rows, nil
}

func parseRow(entry, fileCell, textCell string, line int) row {
	r := row{entry: strings.Trim(entry, "` "), line: line}
	if strings.EqualFold(fileCell, notRecorded) && strings.EqualFold(textCell, notRecorded) {
		r.noMarker = true
		return r
	}
	var files []string
	for _, m := range codeSpan.FindAllStringSubmatch(fileCell, -1) {
		files = append(files, m[1])
	}
	var texts []marker
	for _, m := range codeSpan.FindAllStringSubmatch(textCell, -1) {
		span := m[1]
		if c := className.FindStringSubmatch(span); c != nil {
			texts = append(texts, marker{class: c[1]})
			continue
		}
		if !strings.HasPrefix(span, `"`) {
			r.problem = fmt.Sprintf("marker text %s is neither a Go-quoted string nor \"class <Name>\"", span)
			return r
		}
		t, err := strconv.Unquote(span)
		if err != nil {
			r.problem = fmt.Sprintf("marker text %s is no Go-quoted string: %v", span, err)
			return r
		}
		texts = append(texts, marker{text: t})
	}
	switch {
	case len(files) == 0 || len(texts) == 0:
		r.problem = "marker file or marker text is neither \"not recorded\" nor a backticked path and a backticked Go-quoted string or class name"
	case len(files) != len(texts):
		r.problem = fmt.Sprintf("%d marker files but %d marker texts", len(files), len(texts))
	}
	if r.problem != "" {
		return r
	}
	for i := range files {
		if texts[i].class == "" && strings.TrimSpace(texts[i].text) == "" {
			r.problem = "an empty marker text holds in every file"
			return r
		}
		texts[i].file = files[i]
		r.markers = append(r.markers, texts[i])
	}
	return r
}

// surfaceCell reads the row's surface column: "yes" or "no". Any other
// value, or a missing cell, is a problem of the row (the marker cells'
// problem stays first).
func surfaceCell(r *row, cells []string, col int) string {
	v := ""
	if col < len(cells) {
		v = strings.ToLower(strings.Trim(cells[col], "` "))
	}
	if v != "yes" && v != "no" && r.problem == "" {
		r.problem = fmt.Sprintf("surface is %q, want yes or no", v)
	}
	return v
}

// splitRow splits a Markdown table row into trimmed cells. A '|' inside a
// code span is not escaped by Markdown either, so the column contract
// forbids it in a marker text.
func splitRow(l string) []string {
	l = strings.TrimSpace(l)
	l = strings.TrimPrefix(l, "|")
	l = strings.TrimSuffix(l, "|")
	parts := strings.Split(l, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isSeparator(cells []string) bool {
	for _, c := range cells {
		if strings.Trim(c, "-: ") != "" {
			return false
		}
	}
	return true
}

// revision is a commit of the matter.js clone with the name it is
// reported under.
type revision struct{ name, sha string }

// showFunc returns a file's content at a commit, wrapping errNoFile when
// the path does not exist there.
type showFunc func(sha, path string) (string, error)

// caughtUp is a line of caught-up.txt: a row whose marker no longer holds
// at the pin it names, open until the pin-lift unit it names reconciles
// the implementations and closes the row.
type caughtUp struct {
	pin, unit string
}

// check returns one line per finding, in register order, then the
// allowance's and caught-up.txt's own findings sorted; and one note per
// caught-up row that holds as listed.
func check(rows []row, allow map[string]bool, caught map[string]caughtUp, show showFunc, pin, ref revision) (findings, notes []string) {
	var out []string
	seen := map[string]bool{}
	for _, r := range rows {
		seen[r.entry] = true
		at := fmt.Sprintf("aheadcheck: %s (by_design.md:%d)", r.entry, r.line)
		c, isCaught := caught[r.entry]
		switch {
		case r.problem != "":
			out = append(out, fmt.Sprintf("%s: %s", at, r.problem))
			continue
		case r.noMarker && isCaught:
			out = append(out, at+": has no marker but is in caught-up.txt — a row without a marker cannot have been caught up")
			continue
		case r.noMarker && !allow[r.entry]:
			out = append(out, at+": no marker, and the row is not in todo-marker.txt — read it from the tree at the pin and record it")
			continue
		case r.noMarker:
			continue
		case allow[r.entry]:
			out = append(out, at+": has a marker but is still in todo-marker.txt — remove its line")
		}
		if isCaught {
			if f, ok := checkCaught(r, c, show, pin); ok {
				notes = append(notes, fmt.Sprintf("%s: caught up at %s, reconciled by %s", at, c.pin, c.unit))
			} else {
				out = append(out, at+": "+f)
			}
			continue
		}
		for _, m := range r.markers {
			m, f := resolve(show, pin, m)
			if f == "" {
				f = holds(show, pin, m)
			}
			if f != "" {
				out = append(out, fmt.Sprintf("%s: the row is wrong: %s", at, f))
				continue
			}
			if ref.sha == pin.sha {
				continue
			}
			if f := holds(show, ref, m); f != "" {
				out = append(out, fmt.Sprintf("%s: caught up? %s", at, f))
			}
		}
	}
	var stale []string
	for name := range allow {
		if !seen[name] {
			stale = append(stale, "aheadcheck: todo-marker.txt names "+name+", which is no row of the register — remove its line")
		}
	}
	for name := range caught {
		if !seen[name] {
			stale = append(stale, "aheadcheck: caught-up.txt names "+name+", which is no row of the register — remove its line")
		}
	}
	sort.Strings(stale)
	return append(out, stale...), notes
}

// checkCaught holds a row listed in caught-up.txt: the line names the
// current pin (a caught-up row closes within its lift's waves and does not
// ride across another lift), and at the pin the row's marker no longer
// holds — at least one of its markers is absent, or a class marker's
// class is gone. ok is false with the finding when either fails. The ref
// is not read: the row is already known caught up.
func checkCaught(r row, c caughtUp, show showFunc, pin revision) (finding string, ok bool) {
	if !strings.HasPrefix(pin.sha, c.pin) {
		return fmt.Sprintf("caught-up.txt lists it caught up at %s, but the pin is %s — close the row with %s, or re-read it at the new pin and record the verdict there", c.pin, short(pin.sha), c.unit), false
	}
	for _, m := range r.markers {
		m, f := resolve(show, pin, m)
		if f == "" {
			f = holds(show, pin, m)
		}
		if f != "" {
			return "", true
		}
	}
	return fmt.Sprintf("listed caught up in caught-up.txt but the marker still holds at %s (%s) — remove its line", pin.name, short(pin.sha)), false
}

// resolve turns a class marker into a text marker: the class's body as it
// stands at the pin, from its declaration line through the first line
// that is a lone '}' (or the declaration line alone when it ends in
// "{}"). A text marker is returned as it is. The second result says why
// the class could not be read, or is "".
func resolve(show showFunc, pin revision, m marker) (resolved marker, finding string) {
	if m.class == "" {
		return m, ""
	}
	content, err := show(pin.sha, m.file)
	if errors.Is(err, errNoFile) {
		return m, fmt.Sprintf("%s does not exist at %s (%s)", m.file, pin.name, short(pin.sha))
	}
	if err != nil {
		return m, fmt.Sprintf("%s at %s (%s): %v", m.file, pin.name, short(pin.sha), err)
	}
	body, ok := classBody(content, m.class)
	if !ok {
		return m, fmt.Sprintf("no class %s in %s at %s (%s)", m.class, m.file, pin.name, short(pin.sha))
	}
	m.text = body
	return m, ""
}

// classBody returns the body of the top-level class name in a TypeScript
// file: matter.js formats a class's closing brace alone at column 0.
func classBody(content, name string) (string, bool) {
	lines := strings.SplitAfter(content, "\n")
	for i, l := range lines {
		decl := strings.TrimPrefix(l, "export ")
		if !strings.HasPrefix(decl, "class "+name+" ") && !strings.HasPrefix(decl, "class "+name+"{") {
			continue
		}
		if strings.HasSuffix(strings.TrimRight(l, "\r\n"), "{}") {
			return l, true
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimRight(lines[j], "\r\n") == "}" {
				return strings.Join(lines[i:j+1], ""), true
			}
		}
		return "", false
	}
	return "", false
}

// holds reports why m does not hold at rev, or "" when it does.
func holds(show showFunc, rev revision, m marker) string {
	content, err := show(rev.sha, m.file)
	if errors.Is(err, errNoFile) {
		return fmt.Sprintf("%s does not exist at %s (%s)", m.file, rev.name, short(rev.sha))
	}
	if err != nil {
		return fmt.Sprintf("%s at %s (%s): %v", m.file, rev.name, short(rev.sha), err)
	}
	if !strings.Contains(content, m.text) {
		if m.class != "" {
			return fmt.Sprintf("the body of class %s in %s differs from the pin's at %s (%s)", m.class, m.file, rev.name, short(rev.sha))
		}
		return fmt.Sprintf("the marker text %s is not in %s at %s (%s)", strconv.Quote(firstLine(m.text)), m.file, rev.name, short(rev.sha))
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}
