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

// Literals are the texts of the string literals of the file called name,
// read without their placeholders, as a comment is without its citations: a
// value left open parts no text in two. Text is one literal, or several joined
// into one. A file of no known form has none.
func Literals(name string, src []byte) []Block {
	var all []Block
	switch {
	case isGo(name):
		all = goLiterals(src)
	case leader(name) == "//", path.Ext(name) == ".py":
		r := newLineReader(name)
		for i, l := range strings.Split(string(src), "\n") {
			r.line(i+1, strings.TrimSpace(l))
		}
		all = r.strings
	}
	var out []Block
	for _, b := range all {
		text := strings.Join(strings.Fields(placeholder.ReplaceAllString(b.Text, " ")), " ")
		if strings.Contains(text, " ") {
			out = append(out, Block{Line: b.Line, End: b.End, Text: text})
		}
	}
	return out
}

// goLiterals joins the literals of one statement that stand on one line, in one
// pair of parentheses or beside a "+": a text can be put together from several.
func goLiterals(src []byte) []Block {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc scanner.Scanner
	sc.Init(file, src, func(token.Position, string) {}, 0)
	var out []Block
	open := false // the last literal stands in this statement
	depth := 0    // of parentheses
	inner := 0    // the least depth since the last literal
	after := token.ILLEGAL
	for {
		pos, tok, lit := sc.Scan()
		switch tok {
		case token.EOF:
			return out
		case token.STRING:
			text, err := strconv.Unquote(lit)
			if err != nil {
				text = lit
			}
			at := file.Line(pos)
			end := at + strings.Count(lit, "\n")
			switch n := len(out); {
			case open && after == token.ADD:
				out[n-1].Text += text
				out[n-1].End = end
			case open && (inner > 0 || at == out[n-1].End):
				out[n-1].Text += " " + text
				out[n-1].End = end
			default:
				out = append(out, Block{Line: at, End: end, Text: text})
			}
			open, inner = true, depth
		case token.SEMICOLON:
			open = false
		case token.LPAREN:
			depth++
		case token.RPAREN:
			depth--
			inner = min(inner, depth)
		case token.LBRACE:
			// The body of a function literal is no argument: its statements
			// end at their own semicolons.
		}
		after = tok
	}
}
