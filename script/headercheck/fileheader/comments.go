// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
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

// Comments reads the comment blocks of the file called name.
func Comments(name string, src []byte) []Block {
	if isGo(name) {
		return goComments(src)
	}
	return lineComments(name, string(src))
}

// isGo reports whether name is Go source: a .go file, a generator's golden
// or a program kept as text.
func isGo(name string) bool {
	return strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".go.golden") || strings.HasSuffix(name, ".go.txt")
}

// goComments reads the comments with go/scanner, which needs no file that
// parses and never takes a string literal for a comment.
func goComments(src []byte) []Block {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)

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
			return blocks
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

// leaders are the comment markers of the files that are not Go, by
// extension or name.
var leaders = map[string]string{
	".sql": "--", ".sh": "#", ".py": "#", ".yml": "#", ".yaml": "#", ".mjs": "//", ".js": "//", ".ts": "//",
	"Makefile": "#", "Dockerfile": "#",
}

// IsSource reports whether name is a source file: one whose header the
// module keeps.
func IsSource(name string) bool { return isGo(name) || leader(name) != "" }

func leader(name string) string {
	if l, ok := leaders[path.Ext(name)]; ok {
		return l
	}
	return leaders[path.Base(name)]
}

// lineComments reads the full-line comments of a file that is not Go.
func lineComments(name, src string) []Block {
	marker := leader(name)
	if marker == "" {
		return nil
	}
	var blocks []Block
	var lines []string
	first := 0
	flush := func() {
		if text := joinLines(lines); text != "" {
			blocks = append(blocks, Block{Line: first, Text: text})
		}
		lines = nil
	}
	for i, l := range strings.Split(src, "\n") {
		body, isComment := strings.CutPrefix(strings.TrimSpace(l), marker)
		if !isComment {
			flush()
			continue
		}
		if len(lines) == 0 {
			first = i + 1
		}
		lines = append(lines, body)
	}
	flush()
	return blocks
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
