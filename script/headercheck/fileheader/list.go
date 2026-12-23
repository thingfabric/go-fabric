// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
)

// CarriedFile is the committed list of the files that carry text of a
// source without saying so themselves.
const CarriedFile = "script/headercheck/carried.tsv"

// KeptFile lists the files that keep the notice a comment gave them, from the
// root of the module: their own or their package's comment said that they are a
// port and says so no more. The notice stays, as the more careful choice, also
// when a read found that the file has the source's behaviour only: such a read
// judged the file as a whole and compared no function with the source's. A row
// goes when that comparison is made: with nothing in its place when it found no
// portion, and with one in compared.tsv when it did. The third column is what
// the comment named, a file or a directory.
const KeptFile = "script/headercheck/kept.tsv"

// Row is one row of the list: Path has a portion of File, a path in
// Source's tree.
type Row struct {
	Path   string
	Source Source
	File   string
}

// List is the committed list, sorted.
type List struct {
	Rows   []Row
	byPath map[string]origins
}

const listHead = "# path\tsource\tsource file"

// ParseList reads the list from its text. A row is a path, a source's name
// and the source file, separated by tabs; the rows are sorted and none is
// there twice.
func ParseList(text string) (*List, error) {
	l := &List{byPath: map[string]origins{}}
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || cols[0] == "" || cols[2] == "" {
			return nil, fmt.Errorf("line %d: want path, source and source file, separated by tabs", i+1)
		}
		src, ok := ParseSource(cols[1])
		if !ok {
			return nil, fmt.Errorf("line %d: %q is no source", i+1, cols[1])
		}
		r := Row{Path: cols[0], Source: src, File: cols[2]}
		if n := len(l.Rows); n > 0 && compareRows(l.Rows[n-1], r) >= 0 {
			return nil, fmt.Errorf("line %d: %s is not in order, or is there twice", i+1, r.Path)
		}
		l.Rows = append(l.Rows, r)
		s := l.byPath[r.Path]
		s[src] = append(s[src], cols[2])
		l.byPath[r.Path] = s
	}
	return l, nil
}

func compareRows(a, b Row) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Source, b.Source), cmp.Compare(a.File, b.File))
}

// ReadList reads the list from the file called name.
func ReadList(name string) (*List, error) {
	raw, err := os.ReadFile(name) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	l, err := ParseList(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return l, nil
}

// Without is the list's text with rows left out.
func (l *List) Without(rows []Row) string {
	var b strings.Builder
	b.WriteString(listHead + "\n")
	for _, r := range l.Rows {
		if !slices.Contains(rows, r) {
			fmt.Fprintf(&b, "%s\t%s\t%s\n", r.Path, r.Source, r.File)
		}
	}
	return b.String()
}

func (l *List) origins(name string) origins { return l.byPath[name] }
