// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"path"
	"strings"
)

// kind is what a token is.
type kind uint8

const (
	ident kind = iota
	number
	text // a string literal, without its quotes
	mark // an operator or a bracket
)

// token is one token of a source file, comments left out.
type token struct {
	kind  kind
	first bool // it is the first of its line
	s     string
	line  int
}

func (t token) is(s string) bool { return t.kind != text && t.s == s }

// language is a family of languages read the same way.
type language uint8

const (
	noLanguage language = iota
	goLang
	typeScript
	cFamily
	python
)

func languageOf(name string) language {
	switch path.Ext(name) {
	case ".go":
		return goLang
	case ".ts", ".tsx", ".mts", ".js", ".mjs", ".cjs":
		return typeScript
	case ".cpp", ".cc", ".c", ".h", ".hpp", ".ipp", ".mm", ".m":
		return cFamily
	case ".py":
		return python
	}
	return noLanguage
}

// Readable reports whether the functions of the file called name are read.
func Readable(name string) bool { return languageOf(name) != noLanguage }

func isLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c == '$' || c >= 0x80
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// pairs are the operators of two characters the readers look for.
var pairs = map[string]bool{"::": true, "=>": true, "->": true, "==": true, "!=": true, "<=": true, ">=": true, "&&": true, "||": true, ":=": true, "?.": true, "??": true}

// tokenize splits src into tokens. It never fails: a literal without its end
// goes to the end of its line, or of the file where it may span lines.
func tokenize(src string, lang language) []token { //nolint:gocyclo // one case per kind of token
	out := make([]token, 0, len(src)/6)
	line, last := 1, 0
	add := func(k kind, s string) {
		out = append(out, token{kind: k, s: s, line: line, first: line != last})
		last = line
	}
	for i := 0; i < len(src); {
		c := src[i]
		rest := src[i:]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case lang == python && c == '#':
			i += lineEnd(rest)
		case lang != python && strings.HasPrefix(rest, "//"):
			i += lineEnd(rest)
		case lang != python && strings.HasPrefix(rest, "/*"):
			n := len(rest)
			if end := strings.Index(rest[2:], "*/"); end >= 0 {
				n = end + 4
			}
			line += strings.Count(rest[:n], "\n")
			i += n
		case lang == python && (strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''")):
			n := len(rest)
			if end := strings.Index(rest[3:], rest[:3]); end >= 0 {
				n = end + 6
			}
			line += strings.Count(rest[:n], "\n") // a docstring, or data: no token
			i += n
		case c == '`' && (lang == goLang || lang == typeScript):
			n := templateEnd(rest, lang == typeScript)
			add(text, strings.Trim(rest[:n], "`"))
			line += strings.Count(rest[:n], "\n")
			i += n
		case c == '"' || c == '\'':
			n := quotedEnd(rest)
			add(text, strings.Trim(rest[:n], rest[:1]))
			i += n
		case c == '/' && lang == typeScript && opensRegexp(out):
			i += regexpEnd(rest)
		case isLetter(c) || c == '#' && lang == typeScript && len(rest) > 1 && isLetter(rest[1]):
			n := 1
			for n < len(rest) && (isLetter(rest[n]) || isDigit(rest[n])) {
				n++
			}
			add(ident, rest[:n])
			i += n
		case isDigit(c):
			n := 1
			for n < len(rest) && (isLetter(rest[n]) || isDigit(rest[n]) || rest[n] == '.' && n+1 < len(rest) && isDigit(rest[n+1])) {
				n++
			}
			add(number, rest[:n])
			i += n
		case len(rest) > 1 && pairs[rest[:2]]:
			add(mark, rest[:2])
			i += 2
		default:
			add(mark, rest[:1])
			i++
		}
	}
	return out
}

func lineEnd(s string) int {
	if end := strings.IndexByte(s, '\n'); end >= 0 {
		return end
	}
	return len(s)
}

func quotedEnd(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\n':
			return i
		case s[0]:
			return i + 1
		}
	}
	return len(s)
}

// templateEnd is the length of the literal between backticks s begins with;
// the expressions of a template literal can hold further ones.
func templateEnd(s string, expressions bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case !expressions && s[i] == '`':
			return i + 1
		case !expressions:
		case s[i] == '\\':
			i++
		case s[i] == '`':
			return i + 1
		case s[i] == '$' && i+1 < len(s) && s[i+1] == '{':
			i++
			for depth := 1; depth > 0 && i+1 < len(s); {
				i++
				switch s[i] {
				case '{':
					depth++
				case '}':
					depth--
				case '`':
					i += templateEnd(s[i:], true) - 1
				case '"', '\'':
					i += quotedEnd(s[i:]) - 1
				}
			}
		}
	}
	return len(s)
}

// opensRegexp reports whether a "/" after the tokens read is no division.
func opensRegexp(before []token) bool {
	if len(before) == 0 {
		return true
	}
	switch t := before[len(before)-1]; t.kind {
	case ident:
		return t.s == "return" || t.s == "typeof" || t.s == "case" || t.s == "in" || t.s == "of"
	case mark:
		return t.s != ")" && t.s != "]" && t.s != "}"
	case number, text:
	}
	return false
}

func regexpEnd(s string) int {
	class := false
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\n':
			return 1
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
