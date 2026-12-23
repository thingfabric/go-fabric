// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"fmt"
	"hash/fnv"
	"math/big"
	"strconv"
	"strings"
)

// Kind is what the members of a list are.
type Kind uint8

// The kinds of member, each read as one sequence per file.
const (
	Declared Kind = iota // names declared, assigned or named by a case, in a string too
	Calls                // names called
	Values               // numbers and strings
	Kinds                // their number
)

func (k Kind) String() string { return [...]string{"names", "calls", "values"}[k] }

// Member is one member of a sequence of a file.
type Member struct {
	// Key is the name without its case, its marks and the words that say
	// only what is done with it; Short leaves out what it shares with the
	// name beside it too, 0 when that is nothing.
	Key, Short uint64
	Line       int32
	// Text is the member as the file has it.
	Text string
	// number is the value of a small whole number, -1 for none.
	number int64
	name   bool
}

// equal reports whether two members are the same but for their spelling.
func (m *Member) equal(o *Member) bool {
	return m.Key == o.Key || m.Short != 0 && (m.Short == o.Short || m.Short == o.Key) || o.Short != 0 && o.Short == m.Key
}

// Members are the sequences of the file called name; a file of a language
// this package does not read has none.
func Members(name, src string) [Kinds][]Member {
	var out [Kinds][]Member
	lang := languageOf(name)
	if lang == noLanguage {
		return out
	}
	toks := withInner(tokenize(src, lang), lang)
	inList := listed(toks)
	var words [][]string // of the names
	addName := func(t token, s string) {
		if w := nameWords(s); len(w) > 0 {
			words = append(words, w)
			out[Declared] = append(out[Declared], Member{Key: hashWords(w), name: true, Line: int32(t.line), Text: s}) //nolint:gosec // G115: a line of a file
		}
	}
	bytesEnd := 0 // of a run of bytes, which is one value
	for i, t := range toks {
		if t.kind == text && at(toks, i+1).is(":") && !at(toks, i-1).is("case") {
			addName(t, strings.TrimSpace(t.s)) // the key of a record
		}
		switch t.kind {
		case number:
			if i < bytesEnd {
				continue
			}
			if end := byteRun(toks, i); end > 0 {
				bytesEnd = end
				out[Values] = append(out[Values], Member{Key: hash("x" + hexOf(toks[i:end])), Line: int32(t.line), Text: "bytes " + t.s + "…"}) //nolint:gosec // G115: a line of a file
				continue
			}
			if v := numberValue(t.s); v != "" {
				out[Values] = append(out[Values], Member{Key: hash("n" + v), number: small(v), Line: int32(t.line), Text: t.s}) //nolint:gosec // G115: a line of a file
			}
		case text:
			if s := strings.Join(strings.Fields(strings.ToLower(t.s)), " "); len(s) > 1 && len(s) < 200 {
				key := "s" + s
				if hex := strings.ReplaceAll(s, ":", ""); len(hex) >= 24 && strings.Trim(hex, "0123456789abcdef") == "" {
					key = "x" + hex // the same bytes in another form
				}
				out[Values] = append(out[Values], Member{Key: hash(key), Line: int32(t.line), Text: t.s}) //nolint:gosec // G115: a line of a file
			}
			if s := nameInText(t.s); s != "" {
				addName(t, s)
			}
		case ident:
			if keywords[t.s] {
				continue
			}
			switch {
			case declares(toks, i, lang), inList[i]:
				addName(t, t.s)
			case at(toks, i+1).is("("):
				if w := nameWords(t.s); len(w) > 0 {
					out[Calls] = append(out[Calls], Member{Key: hashWords(w), name: true, Line: int32(t.line), Text: t.s}) //nolint:gosec // G115: a line of a file
				}
			}
		case mark:
		}
	}
	for i := range words {
		shared := 0
		for _, d := range [...]int{-2, -1, 1, 2} {
			if j := i + d; j >= 0 && j < len(words) {
				shared = max(shared, sharedWords(words[i], words[j]))
			}
		}
		if shared > 0 {
			out[Declared][i].Short = hashWords(words[i][shared:])
		}
	}
	return out
}

// listed marks the names that are elements of a list in braces or square
// brackets, or of a set of flags: the last part of each.
func listed(toks []token) []bool {
	out := make([]bool, len(toks))
	var stack []string
	for i, t := range toks {
		if t.kind == ident {
			next, prev := at(toks, i+1), at(toks, i-1)
			top := ""
			if len(stack) > 0 {
				top = stack[len(stack)-1]
			}
			if (top == "{" || top == "[") && (next.is(",") || next.is("}") || next.is("]") && !prev.is("[")) || next.is("|") || prev.is("|") && !next.is(".") && !next.is("::") {
				out[i] = true
			}
			if top == "(" && next.is(",") && (prev.is(".") || prev.is("::")) && ownLine(toks, i) {
				out[i] = true // an argument on a line of its own
			}
			continue
		}
		if t.kind != mark {
			continue
		}
		switch t.s {
		case "{", "[", "(":
			stack = append(stack, t.s)
		case "}", "]", ")":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return out
}

// ownLine reports whether the qualified name that ends at i begins its line.
func ownLine(toks []token, i int) bool {
	for i > 0 && !toks[i].first && (at(toks, i-1).is(".") || at(toks, i-1).is("::") || toks[i-1].kind == ident) {
		i--
	}
	return toks[i].first
}

// withInner puts the tokens of a long string in its place when it holds data
// or code: a JSON document, a source a test reads.
func withInner(toks []token, lang language) []token {
	if lang == python {
		return toks
	}
	var out []token
	for i, t := range toks {
		if t.kind != text || len(t.s) < 60 || len(t.s) > 200_000 || !strings.ContainsAny(t.s, "\"{=") || strings.Count(t.s, "\n") < 2 && !strings.Contains(t.s, "\":") {
			if out != nil {
				out = append(out, t)
			}
			continue
		}
		if out == nil {
			out = append(make([]token, 0, len(toks)+len(t.s)/4), toks[:i]...)
		}
		for _, in := range tokenize(strings.ReplaceAll(t.s, `\"`, `"`), cFamily) {
			in.line += t.line - 1
			out = append(out, in)
		}
	}
	if out == nil {
		return toks
	}
	return out
}

// sharedWords is the number of words a and b begin with alike, one of each
// at least left over.
func sharedWords(a, b []string) int {
	n := 0
	for n < len(a)-1 && n < len(b)-1 && a[n] == b[n] {
		n++
	}
	return n
}

// declares reports whether the name at i is a member of a list: declared,
// assigned, a key, or named by a case.
func declares(toks []token, i int, lang language) bool { //nolint:gocyclo // one case per form of a declaration
	prev, next := at(toks, i-1), at(toks, i+1)
	typeBefore := prev.kind == ident && !statement[prev.s] || prev.is("*") || prev.is("&") || prev.is(">")
	switch {
	case prev.is("case"), next.is(":") && lang != cFamily, next.is(":="), next.is("="), next.is("?") && at(toks, i+2).is(":"):
		return true
	case lang == cFamily && prev.is("define"):
		return true
	case next.is("("):
		switch lang {
		case goLang:
			return prev.is("func") || prev.is(")") && toks[i-1].line == toks[i].line && i > 2 || toks[i].first && signature(toks, i+1)
		case python:
			return prev.is("def")
		case typeScript:
			return prev.is("function") || (toks[i].first || modifier[prev.s]) && signature(toks, i+1)
		case cFamily:
			return typeBefore || prev.is("::") && definition(toks, i+1)
		case noLanguage:
		}
	case next.is(","), next.is("}"), next.is(";"):
		// A member of an enumeration, or the last name of a declaration.
		return toks[i].first && !next.is(";") || lang == cFamily && typeBefore && next.is(";")
	case lang == goLang && toks[i].first:
		// A field of a struct: its name, then its type on the same line.
		return next.line == toks[i].line && (next.kind == ident && (!keywords[next.s] || basic[next.s]) || next.is("*") || next.is("[") || next.is("map") || next.is("func"))
	}
	return false
}

// signature reports whether what follows the parameters that open at i is
// that of a declaration, not of a call.
func signature(toks []token, i int) bool {
	end := closing(toks, i)
	next := at(toks, end+1)
	return end > 0 && next.line == toks[end].line && (next.is("{") || next.is(":") || next.is("(") || next.is("[") || next.is("*") || next.kind == ident && next.s != "in")
}

// definition reports whether the parameters that open at i are followed by a
// body, on the next line as C++ is often written.
func definition(toks []token, i int) bool {
	end := closing(toks, i)
	next := at(toks, end+1)
	return end > 0 && (next.is("{") || next.is(":") || next.is("const"))
}

// closing is the index of the bracket that closes the one at i, 0 for none
// nearby.
func closing(toks []token, i int) int {
	depth := 0
	for k := i; k < len(toks) && k < i+120; k++ {
		switch {
		case toks[k].is("("):
			depth++
		case toks[k].is(")"):
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return 0
}

func set(words ...string) map[string]bool {
	out := make(map[string]bool, len(words))
	for _, w := range words {
		out[w] = true
	}
	return out
}

var (
	keywords = set("if", "for", "while", "switch", "return", "sizeof", "catch", "func", "function", "case", "default", "else", "const", "var", "let", "static",
		"new", "delete", "throw", "await", "typeof", "break", "continue", "range", "go", "defer", "type", "struct", "interface", "class", "enum", "public", "private",
		"protected", "using", "namespace", "template", "typename", "import", "export", "from", "package", "nil", "null", "undefined", "true", "false", "this", "self",
		"int", "string", "bool", "void", "auto", "constexpr", "virtual", "override", "final", "inline", "static_cast", "make", "append", "len", "cap", "copy", "panic",
		"assert", "def", "lambda", "not", "and", "or", "in", "is", "None", "True", "False", "err", "error", "ctx", "select", "map", "async", "readonly", "extends", "super", "constructor")
	basic     = set("int", "string", "bool", "error", "struct", "interface") // that a field can be of
	statement = set("return", "new", "throw", "else", "await", "case", "typeof", "delete", "yield", "go", "defer", "in", "of")
	modifier  = set("async", "get", "set", "static", "public", "private", "protected", "override", "abstract", "readonly")
	// lead are the words a name begins with that say only what is done, as
	// stem leaves them.
	lead = set("get", "set", "is", "has", "handl", "on", "k", "m", "g", "s", "a", "p", "do",
		"attr", "cmd", "evt", "initial", "featur")
	// trail are those it ends with.
	trail = set("request", "requests", "callback", "fn")
)

// nameWords are the words of a name, their case and their endings left out.
func nameWords(name string) []string {
	var words []string
	from := 0
	cut := func(end int) {
		if end > from {
			words = append(words, stem(strings.ToLower(name[from:end])))
		}
		from = end
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c == '_' || c == '-' || c == '.' || c == '$' || c == '#' || c == ' ':
			cut(i)
			from = i + 1
		case 'A' <= c && c <= 'Z' && i > from:
			before, after := name[i-1], byte(0)
			if i+1 < len(name) {
				after = name[i+1]
			}
			if before < 'A' || 'Z' < before || 'a' <= after && after <= 'z' {
				cut(i)
			}
		}
	}
	cut(len(name))
	for len(words) > 1 && lead[words[0]] {
		words = words[1:]
	}
	for len(words) > 1 && trail[words[len(words)-1]] {
		words = words[:len(words)-1]
	}
	if len(words) == 1 && len(words[0]) < 2 {
		return nil
	}
	return words
}

// stem leaves out the ending of a word.
func stem(w string) string {
	for _, end := range [...]string{"ions", "ion", "ing", "ed", "e"} {
		if len(w) > len(end)+3 && strings.HasSuffix(w, end) {
			return w[:len(w)-len(end)]
		}
	}
	return w
}

// nameInText is the name a string gives: one of several words, or that of a
// declaration a generator writes.
func nameInText(s string) string {
	if len(s) > 400 {
		return ""
	}
	end := 0
	for end < len(s) && (isLetter(s[end]) || isDigit(s[end]) || s[end] == '-') {
		end++
	}
	switch {
	case end == 0 || end > 60 || !isLetter(s[0]):
		return ""
	case end == len(s) && len(nameWords(s)) > 1, end < len(s) && s[end] == '(' && 'A' <= s[0] && s[0] <= 'Z':
		return s[:end]
	}
	return ""
}

// byteRun is the index behind a run of twelve bytes or more that begins at i,
// 0 for none: a key, a certificate, a message.
func byteRun(toks []token, i int) int {
	k := i
	for ; k < len(toks) && toks[k].kind == number; k += 2 {
		if v := numberValue(toks[k].s); len(v) > 3 || len(v) == 3 && v > "255" {
			return 0
		}
		if !at(toks, k+1).is(",") {
			k += 2
			break
		}
	}
	if k-i < 24 {
		return 0
	}
	return k - 1
}

// hexOf writes a run of bytes and commas as hexadecimal digits.
func hexOf(run []token) string {
	var b strings.Builder
	for k := 0; k < len(run); k += 2 {
		n, _ := strconv.Atoi(numberValue(run[k].s)) // byteRun read it
		fmt.Fprintf(&b, "%02x", n)
	}
	return b.String()
}

// numberValue is the value of a number, however it is written.
func numberValue(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "_", "")
	if !strings.HasPrefix(s, "0x") {
		s = strings.TrimRight(s, "ulfn")
	} else {
		s = strings.TrimRight(s, "uln")
	}
	if n, ok := new(big.Int).SetString(s, 0); ok {
		return n.String()
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return strconv.FormatFloat(f, 'g', -1, 64)
	}
	return ""
}

func small(v string) int64 {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	return -1
}

func hash(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func hashWords(w []string) uint64 { return hash(strings.Join(w, "")) }
