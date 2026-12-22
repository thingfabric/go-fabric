// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// The columns of a table of reads that `make compared` takes in, by their
// titles in its first line, and what marks a row as final.
const (
	colPath   = "go path"
	colSource = "source project"
	colFile   = "source file"
	colRange  = "source range"
	colKind   = "row kind"
	colClass  = "row class"
	colUse    = "use"
	colWhat   = "what is carried / which layout"

	pairKind   = "pair"
	finalUse   = "final:"
	unused     = "final: not used"
	classOther = "behaviour"
)

var (
	numbers = regexp.MustCompile(`(\d+)(?:-(\d+))?`)
	// layoutNumber is a section, a table or an appendix of a document of the
	// specification as the table names it.
	layoutNumber = regexp.MustCompile(`\b(Core|Application Clusters?|Device Library)\b[^;,.()]{0,30}?(?:§ ?|\bTable |\bAppendix |\s)((?:[A-Z]\.)?\d+(?:\.\d+)*)\b`)
	// remarks are the reader's own, in brackets.
	remarks = regexp.MustCompile(`\s*(?:\[[^\]]*\]|\((?:L-\d+|Addendum \d+|go :[^()]*)\))`)
)

// importCompared takes the table called from in, writes the notices of the
// sources it adds and the copyright lines, and drops the decisions the
// attributions replace.
func importCompared(w *bytes.Buffer, root string, dirs clones, from string) error {
	if err := takeCompared(w, root, from); err != nil {
		return err
	}
	trees, err := sourceTrees(root, dirs)
	if err != nil {
		return err
	}
	heads, err := readSources(w, trees, func(place, string) {})
	if err != nil {
		return err
	}
	wrong, err := checkNotices(w, root, heads, true)
	if err != nil {
		return err
	}
	if len(wrong) > 0 {
		return errors.New(strings.Join(wrong, "; "))
	}
	if err := runHeaders(w, root, false); err != nil {
		return err
	}
	dropped, err := fileheader.DropUnusedDecisions(root)
	fmt.Fprintf(w, "decided.tsv: %d rows dropped that decide nothing any more\n", dropped)
	return err
}

// takeCompared replaces compared.tsv by the final rows of the table called
// from: the rows of one class for the same two files become one. A row that is
// no portion is left out where another list attributes the file already.
func takeCompared(w *bytes.Buffer, root, from string) error {
	raw, err := os.ReadFile(from) //nolint:gosec // G304: the table the caller names
	if err != nil {
		return err
	}
	carried, err := fileheader.ReadList(filepath.Join(root, filepath.FromSlash(fileheader.CarriedFile)))
	if err != nil {
		return err
	}
	chipRows, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(fileheader.CHIPFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return err
	}
	chip, err := fileheader.ParseCHIPSources(string(chipRows))
	if err != nil {
		return err
	}
	rows, waiting, err := finalRows(string(raw))
	if err != nil {
		return fmt.Errorf("%s: %w", from, err)
	}
	kept := slices.DeleteFunc(rows, func(r fileheader.ComparedRow) bool {
		return r.Class != fileheader.ClassPortion && (slices.Contains(carried.Rows, r.Row) || r.Source == fileheader.CHIP && slices.Contains(chip[r.Path], r.File))
	})
	c, err := fileheader.NewCompared(kept)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "compared.tsv: %d rows from the final ones of %s; %d are not final and were left out\n", len(c.Rows), filepath.Base(from), waiting)
	return writeFile(filepath.Join(root, filepath.FromSlash(fileheader.ComparedFile)), c.Text())
}

// inCommon is what the list says of the functions: what the class says, and for
// a layout the sections that lay it down, or the reader's words where they are
// not the Matter specification's.
func inCommon(class fileheader.Class, text string) string {
	text = strings.TrimSpace(remarks.ReplaceAllString(text, ""))
	switch class { //nolint:exhaustive // the classes of a row
	case fileheader.ClassPortion:
		return "the statements of the lines"
	case fileheader.ClassMirrors:
		return "the order and the outcomes of the steps"
	}
	var out []string
	for _, m := range layoutNumber.FindAllStringSubmatch(text, -1) {
		mark := "§"
		if strings.Contains(m[0], "Table ") {
			mark = "Table "
		} else if strings.Contains(m[0], "Appendix ") {
			mark = "Appendix "
		}
		if s := m[1] + " " + mark + m[2]; !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return text
	}
	return "laid down in " + strings.Join(out, ", ")
}

var between = regexp.MustCompile(`\s*(?:;|,|\sand\s)\s*`)

// filesOf are the source files a cell names; a bare name stands in the
// directory of the one before it.
func filesOf(cell string) []string {
	files := between.Split(cell, -1)
	out := make([]string, 0, len(files))
	for _, file := range files {
		if n := len(out); n > 0 && !strings.Contains(file, "/") {
			file = path.Join(path.Dir(out[n-1]), file)
		}
		out = append(out, file)
	}
	return out
}

// finalRows reads the final pairs of the table; waiting is the number of the
// others.
func finalRows(text string) (rows []fileheader.ComparedRow, waiting int, err error) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	at := map[string]int{}
	for i, title := range strings.Split(lines[0], "\t") {
		at[title] = i
	}
	for _, title := range []string{colPath, colSource, colFile, colRange, colKind, colClass, colUse, colWhat} {
		if _, ok := at[title]; !ok {
			return nil, 0, fmt.Errorf("no column %q", title)
		}
	}
	type key struct {
		row   fileheader.Row
		class fileheader.Class
	}
	ranges, what := map[key][][2]int{}, map[key][]string{}
	for i, line := range lines[1:] {
		cols := strings.Split(line, "\t")
		if len(cols) != len(at) {
			return nil, 0, fmt.Errorf("line %d has %d columns, the title %d", i+2, len(cols), len(at))
		}
		if cols[at[colKind]] != pairKind {
			continue
		}
		if !strings.HasPrefix(cols[at[colUse]], finalUse) {
			waiting++
			continue
		}
		if cols[at[colUse]] == unused {
			continue
		}
		src, ok := fileheader.ParseSource(cols[at[colSource]])
		if !ok {
			return nil, 0, fmt.Errorf("line %d: %q is no source", i+2, cols[at[colSource]])
		}
		name, _, _ := strings.Cut(cols[at[colClass]], " (") // a remark on the class
		class := fileheader.Class(name)
		if class == classOther {
			class = fileheader.ClassMirrors
		}
		files := filesOf(cols[at[colFile]])
		parts := strings.Split(cols[at[colRange]], ";")
		for n, file := range files {
			k := key{fileheader.Row{Path: cols[at[colPath]], Source: src, File: file}, class}
			part := cols[at[colRange]]
			if len(parts) == len(files) {
				part = parts[n]
			}
			for _, m := range numbers.FindAllStringSubmatch(part, -1) {
				first, _ := strconv.Atoi(m[1]) // digits
				last := first
				if m[2] != "" {
					last, _ = strconv.Atoi(m[2])
				}
				ranges[k] = append(ranges[k], [2]int{first, last})
			}
			text := inCommon(class, cols[at[colWhat]])
			if !slices.Contains(what[k], text) {
				what[k] = append(what[k], text)
			}
		}
	}
	for k, list := range ranges {
		slices.SortFunc(list, func(a, b [2]int) int { return slices.Compare(a[:], b[:]) })
		var out []string
		for _, r := range slices.Compact(list) {
			out = append(out, lineRange(r[0], r[1]))
		}
		rows = append(rows, fileheader.ComparedRow{Row: k.row, Lines: strings.Join(out, ", "), Class: k.class, What: strings.Join(what[k], "; ")})
	}
	return rows, waiting, nil
}
