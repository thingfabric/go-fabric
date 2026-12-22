// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"fmt"
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"strings"
)

// Block is one comment block: consecutive comment lines with no code
// between them.
type Block struct {
	// Line and End are the block's first and last line, from 1.
	Line, End int
	// Text is the block as one line: the comment markers dropped, the line
	// wraps joined, a path broken after a '/' rejoined.
	Text string
	// PackageDoc is set for the comment of a Go file's package clause.
	PackageDoc bool
	// trailing is set for a comment after code.
	trailing bool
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
	first, last, code := 0, 0, 0
	flush := func(packageLine int) {
		if len(lines) > 0 {
			if text := joinLines(lines); text != "" {
				blocks = append(blocks, Block{Line: first, End: last, Text: text, PackageDoc: packageLine == last+1, trailing: code == first})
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
			if tok != token.SEMICOLON || lit == ";" {
				code = at
			}
		}
	}
}

// Runs joins the comments after code on successive lines to one text each,
// beside the other blocks: a text can stand there line by line.
func Runs(blocks []Block) []Block {
	out := make([]Block, 0, len(blocks))
	last := 0
	for _, b := range blocks {
		if n := len(out); b.trailing && n > 0 && out[n-1].trailing && b.Line == last+1 {
			out[n-1].Text += " " + b.Text
			out[n-1].End = b.End
		} else {
			out = append(out, b)
		}
		last = b.Line
	}
	return out
}

// inHead reports whether line, from 1, of the file called name is a comment
// of its head: in Go a line comment above the package clause.
func inHead(name string, src []byte, line int) bool {
	if !isGo(name) {
		return true
	}
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)
	for {
		pos, tok, lit := sc.Scan()
		if tok != token.COMMENT {
			return false
		}
		if file.Line(pos) == line {
			return strings.HasPrefix(lit, "//")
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

// lineReader reads the comments of a file that is not Go: line comments,
// consecutive ones as one block, and block comments, each wherever it
// stands on its line outside of a string. A string ends with its line, a
// template literal and a Python string of three quotes do not.
type lineReader struct {
	marker string
	// open and closing are the block comment's marks, "" for none.
	open, closing string
	python        bool
	// regexps is set for a language with regular expression literals.
	regexps bool
	// until ends the block comment or the literal being read.
	until   string
	literal bool

	first  int
	last   int
	lines  []string
	blocks []Block
	// strings are the texts of the string literals ([Literals]).
	strings []Block
	// between is the code since the last of them.
	between []byte
	// trailing is set while the lines are comments after code.
	trailing bool
}

func newLineReader(name string) lineReader {
	r := lineReader{marker: leader(name)}
	switch r.marker {
	case "//", "--":
		r.open, r.closing = "/*", "*/"
		r.regexps = scripts[path.Ext(name)]
	default:
		r.python = path.Ext(name) == ".py"
	}
	return r
}

func lineComments(name, src string) ([]Block, error) {
	r := newLineReader(name)
	if r.marker == "" {
		return nil, fmt.Errorf("the comments of %s are of no known form", path.Base(name))
	}
	for i, l := range strings.Split(src, "\n") {
		r.line(i+1, strings.TrimSpace(l))
	}
	r.flush()
	if r.until != "" {
		return r.blocks, fmt.Errorf("line %d: a comment or a literal without its end", r.first)
	}
	return r.blocks, nil
}

func (r *lineReader) flush() {
	if text := joinLines(r.lines); text != "" {
		r.blocks = append(r.blocks, Block{Line: r.first, End: r.last, Text: text, trailing: r.trailing})
	}
	r.lines, r.trailing = nil, false
}

func (r *lineReader) add(at int, text string) {
	if len(r.lines) == 0 {
		r.first = at
	}
	r.last = at
	r.lines = append(r.lines, text)
}

// line reads one line, its white space trimmed.
func (r *lineReader) line(at int, t string) {
	if r.until != "" {
		body, rest, closed := strings.Cut(t, r.until)
		if !r.literal {
			r.add(at, body)
		} else if n := len(r.strings); n > 0 {
			r.strings[n-1].Text += " " + body
			r.strings[n-1].End = at
		}
		if !closed {
			return
		}
		if !r.literal {
			r.flush()
		}
		r.until, r.literal, t = "", false, strings.TrimSpace(rest)
		if t == "" {
			return
		}
	} else if rest, ok := strings.CutPrefix(t, r.marker); ok {
		if r.trailing {
			r.flush()
		}
		r.add(at, rest)
		return
	}
	r.flush()
	r.code(at, t)
}

// code reads a line that does not begin with a comment.
func (r *lineReader) code(at int, t string) {
	for i := 0; i < len(t); {
		rest := t[i:]
		switch {
		case r.python && (strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''")):
			// A string of three quotes is a docstring, or data that reads
			// like one.
			body, after, closed := strings.Cut(rest[3:], rest[:3])
			r.add(at, body)
			if !closed {
				r.until = rest[:3]
				return
			}
			r.flush()
			i = len(t) - len(after)
		case r.open != "" && strings.HasPrefix(rest, r.open):
			body, after, closed := strings.Cut(rest[2:], r.closing)
			r.add(at, body)
			if !closed {
				r.until = r.closing
				return
			}
			r.flush()
			i = len(t) - len(after)
		case strings.HasPrefix(rest, r.marker) && (r.marker == "//" || i == 0 || t[i-1] == ' '):
			r.add(at, rest[len(r.marker):])
			r.trailing = true
			r.flush()
			return
		case r.regexps && rest[0] == '/' && beforeRegexp.MatchString(t[:i]):
			i += regexpEnd(rest)
		case rest[0] == '`' && r.marker == "//":
			end := strings.IndexByte(rest[1:], '`')
			if end < 0 {
				r.until, r.literal, r.first = "`", true, at
				r.text(at, rest[1:])
				return
			}
			r.text(at, rest[1:end+1])
			i += end + 2
		case rest[0] == '"' || rest[0] == '\'':
			end := stringEnd(rest)
			if end > 1 {
				r.text(at, rest[1:end-1])
			}
			i += end
		default:
			if t[i] != ' ' && t[i] != '\t' {
				r.between = append(r.between, t[i])
			}
			i++
		}
	}
}

// text adds a string literal; one joined to the last with "+", or that C and
// Python join as it follows it, goes on with that.
func (r *lineReader) text(at int, s string) {
	if n := len(r.strings); n > 0 && (len(r.between) == 0 || string(r.between) == "+") {
		r.strings[n-1].Text += s
		r.strings[n-1].End = at
	} else {
		r.strings = append(r.strings, Block{Line: at, End: at, Text: s})
	}
	r.between = r.between[:0]
}

// stringEnd is the length of the string literal rest begins with; one that
// does not end on the line is read as a single character, an apostrophe.
func stringEnd(rest string) int {
	for i := 1; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			i++
		case rest[0]:
			return i + 1
		}
	}
	return 1
}

// scripts are the extensions of the languages with regular expression
// literals.
var scripts = map[string]bool{".js": true, ".mjs": true, ".mts": true, ".cjs": true, ".cts": true, ".ts": true, ".tsx": true}

// beforeRegexp is the code before a "/" that opens a regular expression, not
// a division: an operator, an opening bracket or a keyword.
var beforeRegexp = regexp.MustCompile(`(?:^|[-(,=:[!&|?{};+*%~<>]|\b(?:return|typeof|case|in|of|do|else))\s*$`)

// regexpEnd is the length of the regular expression rest begins with; a "/"
// in a character class does not end it. One without an end on the line is
// read as a single character.
func regexpEnd(rest string) int {
	class := false
	for i := 1; i < len(rest); i++ {
		switch rest[i] {
		case '\\':
			i++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return i + 1
			}
		}
	}
	return 1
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
		if l == "" || l == "*" {
			continue
		}
		if s := b.String(); s != "" && !strings.HasSuffix(s, "/") {
			b.WriteByte(' ')
		}
		b.WriteString(strings.Join(strings.Fields(l), " "))
	}
	return b.String()
}
