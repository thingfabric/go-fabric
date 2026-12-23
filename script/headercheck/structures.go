// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"fmt"
	"go/scanner"
	"go/token"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// This file is the list of the declared files (`make structure-list`): which
// file has the structure of which source file, for which of rule 4's reasons,
// and how much its source moves.

// movingMonths is the time before a source's commit whose commits are counted.
const movingMonths = 6

// structureHead names the columns.
const structureHead = "file\tsource\tproject\treason\tcode lines\tsource commits in 6 months\n"

// runStructures prints a row of tab-separated columns for every declaration
// whose reason contains reason, the ones whose source moves most first.
func runStructures(w *bytes.Buffer, root string, dirs clones, reason string) error {
	s, err := readStanding(root)
	if err != nil {
		return err
	}
	trees, err := sourceTrees(root, dirs)
	if err != nil {
		return err
	}
	type line struct {
		file        string
		declared    fileheader.Declaration
		code, moved int
	}
	var lines []line
	for _, name := range s.names {
		if !s.tree.Has(name) {
			continue
		}
		for _, d := range s.tree.Declarations(name) {
			if !strings.Contains(d.Reason, reason) {
				continue
			}
			src, err := s.source(name)
			if err != nil {
				return err
			}
			at := slices.IndexFunc(trees, func(t sourceTree) bool { return t.source == d.Source })
			if at < 0 {
				return fmt.Errorf("%s: line %d: %s has no clone", name, d.Line, d.Source)
			}
			moved, err := trees[at].commitsBefore(d.File, movingMonths)
			if err != nil {
				return err
			}
			lines = append(lines, line{name, d, codeLines(name, src), moved})
		}
	}
	slices.SortFunc(lines, func(a, b line) int {
		return cmp.Or(cmp.Compare(b.moved, a.moved), strings.Compare(a.file, b.file), strings.Compare(a.declared.File, b.declared.File))
	})
	w.WriteString(structureHead)
	for _, l := range lines {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\n", l.file, l.declared.File, l.declared.Source, l.declared.Reason, l.code, l.moved)
	}
	return nil
}

// commitsBefore counts the commits that changed file in the months before the
// commit of the tree, that one included.
func (t *sourceTree) commitsBefore(file string, months int) (int, error) {
	if err := exec.Command("git", "-C", t.dir, "cat-file", "-e", t.commit+":"+file).Run(); err != nil { //nolint:gosec,noctx // G204: plumbing on the clone the caller names
		return 0, fmt.Errorf("%w: %s has no %s at %s: %w", errEnv, t.dir, file, t.commit, err)
	}
	out, err := exec.Command("git", "-C", t.dir, "log", "-1", "--format=%cI", t.commit).Output() //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %w", errEnv, t.dir, err)
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(out)))
	if err != nil {
		return 0, err
	}
	since := "--since=" + at.AddDate(0, -months, 0).Format(time.RFC3339)
	out, err = exec.Command("git", "-C", t.dir, "log", "--format=%H", since, t.commit, "--", file).Output() //nolint:gosec,noctx // G204: plumbing on the clone the caller names
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %w", errEnv, t.dir, err)
	}
	return len(strings.Fields(string(out))), nil
}

// codeLines counts the lines of src that hold more than a comment; of a file
// that is not Go, those that are not blank.
func codeLines(name string, src []byte) int {
	if path.Ext(name) != ".go" {
		n := 0
		for l := range bytes.Lines(src) {
			if len(bytes.TrimSpace(l)) > 0 {
				n++
			}
		}
		return n
	}
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, src, func(token.Position, string) {}, 0)
	held := map[int]bool{}
	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			return len(held)
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue // the scanner's own, at the end of a line
		}
		for at := range 1 + strings.Count(lit, "\n") {
			held[file.Line(pos)+at] = true
		}
	}
}
