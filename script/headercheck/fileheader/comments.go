// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"go/scanner"
	"go/token"
	"path"
	"strings"
)

// Block is one comment block: consecutive comment lines with no code
// between them.
type Block struct {
	// Line is the block's first line, from 1.
	Line int
	// Text is the block as one line: the comment markers dropped, the line
	// wraps joined, a path broken after a '/' rejoined. The two header
	// lines are left out, so no reading of a file depends on the line that
	// is decided from it.
	Text string
	// PackageDoc is set for the comment of a Go file's package clause.
	PackageDoc bool
}

// Comments reads the comment blocks of the file called name. An error says
// that the file was not read to its end: what it returns is then no
// measurement of the file.
func Comments(name string, src []byte) ([]Block, error) {
	switch {
	case isGo(name):
		return goComments(src)
	case isPage(name):
		return paragraphs(string(src)), nil
	}
	return lineComments(name, string(src))
}

// isPage reports whether name is a Markdown page, whose text is all prose.
func isPage(name string) bool { return strings.HasSuffix(name, ".md") }

// paragraphs are the runs of lines of a page without a blank line between.
func paragraphs(src string) []Block {
	var r lineReader
	for i, l := range strings.Split(src, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			r.flush()
		} else {
			r.add(i+1, l)
		}
	}
	r.flush()
	return r.blocks
}

// isGo reports whether name is Go source: a .go file, a generator's golden
// or a program kept as text.
func isGo(name string) bool {
	return strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".go.golden") || strings.HasSuffix(name, ".go.txt")
}

// goComments reads the comments with go/scanner, which needs no file that
// parses and never takes a string literal for a comment.
func goComments(src []byte) ([]Block, error) {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	var failed error
	sc.Init(file, src, func(pos token.Position, msg string) {
		if failed == nil {
			failed = fmt.Errorf("line %d: %s", pos.Line, msg)
		}
	}, scanner.ScanComments)

	var blocks []Block
	var lines []string
	first, last := 0, 0
	flush := func(packageLine int) {
		if len(lines) > 0 {
			if text := joinLines(lines); text != "" {
				blocks = append(blocks, Block{Line: first, Text: text, PackageDoc: packageLine == last+1})
			}
		}
		lines = nil
	}
	packageSeen := false
	for {
		pos, tok, lit := sc.Scan()
		at := file.Line(pos)
		switch {
		case tok == token.EOF:
			flush(-1)
			return blocks, failed
		case tok == token.COMMENT:
			if len(lines) > 0 && at > last+1 {
				flush(-1)
			}
			if len(lines) == 0 {
				first = at
			}
			body := strings.Split(lit, "\n")
			last = at + len(body) - 1
			lines = append(lines, body...)
		case tok == token.PACKAGE && !packageSeen:
			packageSeen = true
			flush(at)
		default:
			flush(-1)
		}
	}
}

// leaders are the line comment markers of the files that are not Go, by
// extension or name. A file with "//" has /* */ comments as well, a .py file
// docstrings.
var leaders = map[string]string{
	".sql": "--", ".sh": "#", ".py": "#", ".yml": "#", ".yaml": "#", ".gn": "#", ".gni": "#",
	".js": "//", ".mjs": "//", ".mts": "//", ".cjs": "//", ".cts": "//", ".ts": "//", ".tsx": "//",
	".c": "//", ".cc": "//", ".cpp": "//", ".h": "//", ".hpp": "//", ".ipp": "//", ".m": "//", ".mm": "//",
	".java": "//", ".kt": "//", ".proto": "//", ".swift": "//",
	"Makefile": "#", "Dockerfile": "#",
}

// IsReadable reports whether name is a file [Comments] reads.
func IsReadable(name string) bool { return isGo(name) || isPage(name) || leader(name) != "" }

func leader(name string) string {
	if l, ok := leaders[path.Ext(name)]; ok {
		return l
	}
	return leaders[path.Base(name)]
}

// lineReader reads the comments of a file that is not Go line by line: a
// block comment that opens its line, consecutive line comments, and a line
// comment after code.
type lineReader struct {
	marker string
	// closing ends the block comment being read; "" outside of one.
	closing string
	first   int
	lines   []string
	blocks  []Block
}

func lineComments(name, src string) ([]Block, error) {
	r := lineReader{marker: leader(name)}
	if r.marker == "" {
		return nil, fmt.Errorf("the comments of %s are of no known form", path.Base(name))
	}
	openings := map[string]string{}
	switch {
	case r.marker == "//":
		openings["/*"] = "*/"
	case path.Ext(name) == ".py":
		openings[`"""`], openings["'''"] = `"""`, "'''"
	}
	for i, l := range strings.Split(src, "\n") {
		r.line(i+1, strings.TrimSpace(l), openings)
	}
	r.flush()
	if r.closing != "" {
		return r.blocks, fmt.Errorf("line %d: a comment without its end", r.first)
	}
	return r.blocks, nil
}

func (r *lineReader) flush() {
	if text := joinLines(r.lines); text != "" {
		r.blocks = append(r.blocks, Block{Line: r.first, Text: text})
	}
	r.lines = nil
}

func (r *lineReader) add(at int, text string) {
	if len(r.lines) == 0 {
		r.first = at
	}
	r.lines = append(r.lines, text)
}

func (r *lineReader) line(at int, t string, openings map[string]string) {
	if r.closing != "" {
		body, _, closed := strings.Cut(t, r.closing)
		r.add(at, body)
		if closed {
			r.closing = ""
			r.flush()
		}
		return
	}
	for opening, closing := range openings {
		before, rest, ok := strings.Cut(t, opening)
		if ok && (before == "" || opening != "/*" && !strings.HasPrefix(t, r.marker)) { // a Python string may open after code
			r.flush()
			body, _, closed := strings.Cut(rest, closing)
			r.add(at, body)
			if closed {
				r.flush()
			} else {
				r.closing = closing
			}
			return
		}
	}
	if rest, ok := strings.CutPrefix(t, r.marker); ok {
		r.add(at, rest)
		return
	}
	r.flush()
	if _, after, ok := strings.Cut(t, " "+r.marker+" "); ok {
		r.add(at, after)
		r.flush()
	}
}

// joinLines is the text of a block's lines.
func joinLines(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		l = strings.TrimSpace(l)
		l = strings.TrimPrefix(l, "//")
		l = strings.TrimPrefix(l, "/*")
		l = strings.TrimSuffix(l, "*/")
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "* "))
		if l == "" || l == "*" || l == SPDX || strings.HasPrefix(l, "Copyright (C) 2026 ") {
			continue
		}
		if s := b.String(); s != "" && !strings.HasSuffix(s, "/") {
			b.WriteByte(' ')
		}
		b.WriteString(strings.Join(strings.Fields(l), " "))
	}
	return b.String()
}
