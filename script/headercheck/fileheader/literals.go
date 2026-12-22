// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"go/scanner"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// placeholder is what a text leaves open: a format verb of Go or C, an
// expression in a template literal.
var placeholder = regexp.MustCompile(`%[-+# 0-9.*]*(?:\[\d+\])?[a-zA-Z]+|\$\{[^}]*\}`)

// Literals are the texts of the string literals of the file called name, cut
// at their placeholders; Text is one stretch of a literal, or of several
// joined with "+". A file of no known form has none.
func Literals(name string, src []byte) []Block {
	var all []Block
	switch {
	case isGo(name):
		all = goLiterals(src)
	case leader(name) == "//":
		r := lineReader{marker: "//", open: "/*", closing: "*/", regexps: scripts[path.Ext(name)]}
		for i, l := range strings.Split(string(src), "\n") {
			r.line(i+1, strings.TrimSpace(l))
		}
		all = r.strings
	}
	var out []Block
	for _, b := range all {
		for _, text := range placeholder.Split(b.Text, -1) {
			if strings.Contains(strings.TrimSpace(text), " ") {
				out = append(out, Block{Line: b.Line, End: b.End, Text: text})
			}
		}
	}
	return out
}

func goLiterals(src []byte) []Block {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, src, func(token.Position, string) {}, 0)
	var out []Block
	joined := false // the last tokens are a literal and "+"
	after := token.ILLEGAL
	for {
		pos, tok, lit := sc.Scan()
		switch {
		case tok == token.EOF:
			return out
		case tok == token.STRING:
			text, err := strconv.Unquote(lit)
			if err != nil {
				text = lit
			}
			at := file.Line(pos)
			if n := len(out); joined && n > 0 {
				out[n-1].Text += text
				out[n-1].End = at
			} else {
				out = append(out, Block{Line: at, End: at + strings.Count(lit, "\n"), Text: text})
			}
			joined = false
		default:
			joined = tok == token.ADD && after == token.STRING
		}
		after = tok
	}
}
