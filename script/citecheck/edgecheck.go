// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A cited range that starts on a closing bracket, on the end of a block
// comment or on an empty line starts behind something: it stayed where it
// was when the code moved, or it takes a line too many. Such references are
// listed in edges.json, those of all trees and the bare line parts together,
// and held by citecheckEdgeRatchet.

// The lines a cited range should not start on.
const (
	edgeBracket = "closing bracket"
	edgeComment = "end of a comment"
	edgeEmpty   = "empty line"
)

// closingRE is a line of closing brackets and what may follow them there.
var closingRE = regexp.MustCompile(`^[)\]}][)\]};,(]*$`)

// edgeOf names what line lo of lines is when no range should start there,
// "" otherwise.
func edgeOf(lines []string, lo int) string {
	switch s := strings.TrimSpace(lines[lo-1]); {
	case s == "":
		return edgeEmpty
	case s == "*/":
		return edgeComment
	case closingRE.MatchString(s):
		return edgeBracket
	}
	return ""
}

// edgeEntry is one row of edges.json.
type edgeEntry struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Citation string `json:"citation"`
	Resolved string `json:"resolved"`
	Starts   string `json:"startsOn"`
}

// allEdges are the rows of the three checks, sorted.
func (s *summary) allEdges() []edgeEntry {
	all := slices.Concat(s.edges, s.chip.edges, s.bareParts.edges)
	slices.SortStableFunc(all, func(a, b edgeEntry) int {
		return cmp.Or(strings.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), strings.Compare(a.Citation, b.Citation))
	})
	return all
}

func writeEdges(dir string, rows []edgeEntry) error {
	if rows == nil {
		rows = []edgeEntry{}
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "edges.json"), append(data, '\n'), 0o644) //nolint:gosec // G306: a committed artefact
}

// edgeRow is the summary row citecheckEdgeRatchet holds.
const edgeRow = "**References that start behind something**"

func writeEdgeSummary(b *strings.Builder, rows []edgeEntry) {
	fmt.Fprintf(b, "\n## Where the cited ranges start\n\nCitations and bare line parts of all trees whose first line is none of the code or text they mean; listed in edges.json.\n\n")
	fmt.Fprintf(b, "| Starts on | Count |\n|---|---|\n")
	by := map[string]int{}
	for i := range rows {
		by[rows[i].Starts]++
	}
	for _, k := range []string{edgeBracket, edgeComment, edgeEmpty} {
		fmt.Fprintf(b, "| %s | %d |\n", k, by[k])
	}
	fmt.Fprintf(b, "| %s | %d |\n", edgeRow, len(rows))
}
