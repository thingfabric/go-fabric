// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"path"
	"regexp"
	"strings"
)

// The outline of a cited source file: its declarations and tests with their
// first and last line. A tolerant scanner, no parser: it masks comments and
// literals, matches brackets and reads the head of each statement.
//
// What it cannot do: TypeScript members of object literals and names bound
// by destructuring have no entry, nor have declarations a macro of C++
// generates; of a C++ #if only the first branch is read; a C++ macro used
// without a semicolon joins the declaration after it; C++ locals are not
// listed; a Python step is the code from its self.step call to the next.
// A name without an entry is still found by its occurrences (nameIndex).

// decl is one construct of an outline, its lines 1-based and inclusive.
type decl struct {
	Kind, Name string
	// In is the innermost named construct around it, or the class a
	// qualified name gives.
	In     string
	Lo, Hi int
	// Doc is where the comment directly above it begins; Lo without one.
	Doc int
}

// outlineOf returns the outline of the file named file with lines, nil for a
// language it does not read.
func outlineOf(file string, lines []string) []decl {
	s := &scanner{lines: lines, src: strings.Join(lines, "\n")}
	s.starts = make([]int, 0, len(lines))
	at := 0
	for _, l := range lines {
		s.starts = append(s.starts, at)
		at += len(l) + 1
	}
	switch path.Ext(file) {
	case ".ts":
		s.text = maskTS(s.src)
		s.typescript(tsModule, 0, len(s.text), "")
		if stem := strings.TrimSuffix(file, ".ts"); strings.HasSuffix(stem, ".element") || strings.HasSuffix(stem, ".resource") {
			s.elements()
		}
	case ".cpp", ".h", ".hpp", ".cc", ".c", ".mm", ".ipp":
		s.text = maskCpp(s.src)
		s.macros()
		s.cpp(cppNamespace, 0, len(s.text), "")
	case ".py":
		s.python()
	case ".yaml":
		s.yaml()
	default:
		return nil
	}
	for i := range s.out {
		s.out[i].Doc = docStart(lines, s.out[i].Lo)
	}
	return s.out
}

type scanner struct {
	lines  []string
	src    string
	text   string // src with comments and literals blanked, byte for byte
	starts []int  // the offset of each line
	out    []decl
}

// lineAt is the 1-based line of offset at.
func (s *scanner) lineAt(at int) int {
	lo, hi := 0, len(s.starts)
	for lo+1 < hi {
		if mid := (lo + hi) / 2; s.starts[mid] <= at {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo + 1
}

// emit adds the construct in the bytes [lo, hi).
func (s *scanner) emit(kind, name, in string, lo, hi int) {
	s.out = append(s.out, decl{Kind: kind, Name: name, In: in, Lo: s.lineAt(lo), Hi: s.lineAt(max(lo, hi-1))})
}

// docStart is the first line of the comment that ends directly above line
// lo, lo itself without one.
func docStart(lines []string, lo int) int {
	doc := lo
	for doc > 1 {
		l := strings.TrimSpace(lines[doc-2])
		if !strings.HasPrefix(l, "//") && !strings.HasPrefix(l, "/*") && !strings.HasPrefix(l, "*") && (!strings.HasPrefix(l, "#") || strings.HasPrefix(l, "#include") || strings.HasPrefix(l, "#define") || strings.HasPrefix(l, "#endif")) {
			break
		}
		doc--
	}
	return doc
}

// blank overwrites b[lo:hi] with spaces, keeping newlines.
func blank(b []byte, lo, hi int) {
	for i := lo; i < hi && i < len(b); i++ {
		if b[i] != '\n' {
			b[i] = ' '
		}
	}
}

// skipQuoted returns the offset behind the literal src opens at i with a
// quote; an unterminated one ends with its line.
func skipQuoted(src string, i int) int {
	q := src[i]
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			j++
		case q:
			return j + 1
		case '\n':
			return j
		}
	}
	return len(src)
}

// skipTemplate returns the offset behind the template literal at i.
func skipTemplate(src string, i int) int {
	for j := i + 1; j < len(src); j++ {
		switch {
		case src[j] == '\\':
			j++
		case src[j] == '`':
			return j + 1
		case src[j] == '$' && j+1 < len(src) && src[j+1] == '{':
			depth := 1
			for j += 2; j < len(src) && depth > 0; j++ {
				switch src[j] {
				case '{':
					depth++
				case '}':
					depth--
				case '`':
					j = skipTemplate(src, j) - 1
				case '"', '\'':
					j = skipQuoted(src, j) - 1
				}
			}
			j--
		}
	}
	return len(src)
}

// skipComment returns the offset behind the comment at i, i when none is.
func skipComment(src string, i int) int {
	switch {
	case strings.HasPrefix(src[i:], "//"):
		if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
			return i + n
		}
		return len(src)
	case strings.HasPrefix(src[i:], "/*"):
		if n := strings.Index(src[i+2:], "*/"); n >= 0 {
			return i + n + 4
		}
		return len(src)
	}
	return i
}

var regexAfterRE = regexp.MustCompile(`(?:[(,=:\[!&|?{};>]|\breturn)\s*$`)

func maskTS(src string) string {
	b := []byte(src)
	for i := 0; i < len(src); {
		end := i
		switch src[i] {
		case '/':
			end = skipComment(src, i)
			if end == i && regexAfterRE.Match(b[max(0, i-20):i]) {
				end = skipRegex(src, i)
			}
		case '"', '\'':
			end = skipQuoted(src, i)
		case '`':
			end = skipTemplate(src, i)
		}
		if end == i {
			i++
			continue
		}
		if src[i] == '/' {
			blank(b, i, end)
		} else {
			blank(b, i+1, end-1) // the quotes stay: something stands there
		}
		i = end
	}
	return string(b)
}

func skipRegex(src string, i int) int {
	class := false
	for j := i + 1; j < len(src) && src[j] != '\n'; j++ {
		switch src[j] {
		case '\\':
			j++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return j + 1
			}
		}
	}
	return i
}

func maskCpp(src string) string {
	b := []byte(src)
	for i := 0; i < len(src); {
		end := i
		switch c := src[i]; {
		case c == '/':
			end = skipComment(src, i)
		case c == '"' && i > 0 && src[i-1] == 'R':
			if open := strings.IndexByte(src[i:], '('); open > 0 {
				closing := ")" + src[i+1:i+open] + `"`
				if n := strings.Index(src[i:], closing); n > 0 {
					end = i + n + len(closing)
				}
			}
		case c == '"', c == '\'' && (i == 0 || !isWordByte(src[i-1])):
			end = skipQuoted(src, i)
		}
		if end == i {
			i++
			continue
		}
		if src[i] == '/' {
			blank(b, i, end)
		} else {
			blank(b, i+1, end-1)
		}
		i = end
	}
	// The preprocessor's lines go, and every branch of an #if but the first.
	var skip []bool
	at, cont := 0, false
	for at < len(b) {
		end := at
		for end < len(b) && b[end] != '\n' {
			end++
		}
		line := strings.TrimSpace(string(b[at:end]))
		directive := cont || strings.HasPrefix(line, "#")
		if strings.HasPrefix(line, "#") {
			switch word := strings.TrimSpace(line[1:]); {
			case strings.HasPrefix(word, "if"):
				skip = append(skip, false)
			case strings.HasPrefix(word, "el") && len(skip) > 0:
				skip[len(skip)-1] = true
			case strings.HasPrefix(word, "endif") && len(skip) > 0:
				skip = skip[:len(skip)-1]
			}
		}
		cont = directive && strings.HasSuffix(line, `\`)
		off := directive
		for _, s := range skip {
			off = off || s
		}
		if off {
			blank(b, at, end)
		}
		at = end + 1
	}
	return string(b)
}

// match returns the offset behind the bracket group that opens at i, or end.
func match(text string, i, end int) int {
	depth := 0
	for ; i < end; i++ {
		switch text[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth <= 0 {
				return i + 1
			}
		}
	}
	return end
}

// next returns the offset of the first byte of text[i:end] that is no space.
func next(text string, i, end int) int {
	for i < end && (text[i] == ' ' || text[i] == '\n' || text[i] == '\t' || text[i] == '\r') {
		i++
	}
	return i
}

type scope int

const (
	tsModule scope = iota
	tsMembers
	tsEnum
	cppNamespace
	cppClass
)

var (
	tsGoesOnRE   = regexp.MustCompile(`^(?:[;,.)=|&\[({>?:]|(?:as|satisfies|else|catch|finally|extends|implements)\b)`)
	tsModifierRE = regexp.MustCompile(`^(?:(?:export|default|declare|abstract|async|public|private|protected|static|override|readonly|accessor)\s+)+`)
	tsHeadRE     = regexp.MustCompile(`^(class|interface|namespace|module|enum|const\s+enum|type|function\s*\*?|const|let|var)\s+([A-Za-z_$][\w$.]*)`)
	tsCallRE     = regexp.MustCompile(`^(describe|it|test|before|after|beforeEach|afterEach)(?:\.\w+)*\s*\(`)
	tsAccessRE   = regexp.MustCompile(`^(?:get|set)\s+(#?[A-Za-z_$][\w$]*)\s*\(`)
	tsMemberRE   = regexp.MustCompile(`^\*?\s*(#?[A-Za-z_$][\w$]*)\s*[?!]?\s*([(<:=;,]|$)`)
	tsStringRE   = regexp.MustCompile("^(?:\"((?:[^\"\\\\\n]|\\\\.)*)\"|'((?:[^'\\\\\n]|\\\\.)*)'|`((?:[^`\\\\]|\\\\.)*)`)")
)

// typescript reads the statements of text[lo:hi].
func (s *scanner) typescript(sc scope, lo, hi int, in string) {
	for i := next(s.text, lo, hi); i < hi; i = next(s.text, i, hi) {
		if c := s.text[i]; c == ';' || c == ',' || c == '}' || c == ')' {
			i++
			continue
		}
		end := s.tsStatement(sc, i, hi)
		s.tsDeclare(sc, i, end, in)
		i = end
	}
}

// tsStatement returns the end of the statement that starts at i.
func (s *scanner) tsStatement(sc scope, i, hi int) int {
	for j := i; j < hi; j++ {
		switch s.text[j] {
		case ';':
			return j + 1
		case ',':
			if sc == tsEnum {
				return j + 1
			}
		case '(', '[':
			j = match(s.text, j, hi) - 1
		case '{':
			j = match(s.text, j, hi) - 1
			if n := next(s.text, j+1, hi); n >= hi || !tsGoesOnRE.MatchString(s.text[n:min(hi, n+12)]) {
				return j + 1
			}
		case '}', ')', ']':
			return j + 1
		}
	}
	return hi
}

func (s *scanner) tsDeclare(sc scope, lo, hi int, in string) {
	at := lo
	for s.text[at] == '@' { // a decorator
		for at++; at < hi && (isWordByte(s.text[at]) || s.text[at] == '.'); at++ {
		}
		if at < hi && s.text[at] == '(' {
			at = match(s.text, at, hi)
		}
		if at = next(s.text, at, hi); at >= hi {
			return
		}
	}
	at += len(tsModifierRE.FindString(s.text[at:hi]))
	head := s.text[at:hi]
	trimmed := lo + len(strings.TrimRight(s.text[lo:hi], " \n\t,"))
	if sc == tsEnum {
		if m := tsMemberRE.FindStringSubmatch(head); m != nil {
			s.emit("member", m[1], in, lo, trimmed)
		}
		return
	}
	if sc == tsMembers {
		if m := tsAccessRE.FindStringSubmatch(head); m != nil {
			s.emit("method", m[1], in, lo, hi)
			s.tsBodies(at, hi, m[1])
		} else if m := tsMemberRE.FindStringSubmatch(head); m != nil {
			kind := "field"
			if m[2] == "(" || m[2] == "<" {
				kind = "method"
			}
			s.emit(kind, m[1], in, lo, hi)
			s.tsBodies(at, hi, m[1])
		}
		return
	}
	if m := tsCallRE.FindStringSubmatchIndex(head); m != nil {
		word, name := head[m[2]:m[3]], head[m[2]:m[3]]
		kind := "call"
		if word == "describe" || word == "it" || word == "test" {
			arg := next(s.src, at+m[1], hi)
			if t := tsStringRE.FindStringSubmatch(s.src[arg:hi]); t != nil {
				kind, name = "test", unescape(t[1]+t[2]+t[3])
			}
		}
		s.emit(kind, name, in, lo, hi)
		s.tsBodies(at, hi, name)
		return
	}
	m := tsHeadRE.FindStringSubmatchIndex(head)
	if m == nil {
		s.tsBodies(at, hi, in)
		return
	}
	word, name := strings.Fields(strings.TrimRight(head[m[2]:m[3]], "*"))[0], head[m[4]:m[5]]
	if strings.Contains(head[m[2]:m[3]], "enum") {
		word = "enum"
	}
	name = name[strings.LastIndexByte(name, '.')+1:]
	inner := tsModule
	switch word {
	case "class", "interface":
		inner = tsMembers
	case "enum":
		inner = tsEnum
	case "namespace", "module":
		word = "namespace"
	case "let", "var":
		word = "const"
	}
	s.emit(word, name, in, lo, hi)
	switch word {
	case "type":
	case "function", "const":
		s.tsBodies(at+m[5], hi, name)
	default:
		if open := s.lastGroup(at, hi); open >= 0 {
			s.typescript(inner, open+1, match(s.text, open, hi)-1, name)
		}
	}
}

func unescape(t string) string {
	return strings.NewReplacer(`\"`, `"`, `\'`, `'`, "\\`", "`").Replace(t)
}

// lastGroup is the last '{' of text[lo:hi] outside any other bracket, -1
// for none.
func (s *scanner) lastGroup(lo, hi int) int {
	open := -1
	for i := lo; i < hi; i++ {
		switch s.text[i] {
		case '{':
			open = i
			i = match(s.text, i, hi) - 1
		case '(', '[':
			i = match(s.text, i, hi) - 1
		}
	}
	return open
}

var tsBodyRE = regexp.MustCompile(`(?:=>|\)|\b(?:else|try|finally|do)|\)\s*:[^;{}=()]*)\s*$`)

// tsBodies reads the code blocks in text[lo:hi]: a '{' behind a parameter
// list, an arrow or a keyword opens one, any other an object.
func (s *scanner) tsBodies(lo, hi int, in string) {
	for i := lo; i < hi; i++ {
		if s.text[i] != '{' {
			continue
		}
		if tsBodyRE.MatchString(s.text[max(lo, i-300):i]) || strings.HasSuffix(strings.TrimRight(s.text[lo:i], " \n"), "}") {
			end := match(s.text, i, hi)
			s.typescript(tsModule, i+1, end-1, in)
			i = end - 1
		}
	}
}

var elementRE = regexp.MustCompile(`\b[A-Z]\w*\(\s*\{\s*(?:[a-z]\w*:[^"{}]*,\s*)*name:\s*"([^"]*)"`)

// elements lists the schema elements of a model file: each call whose
// first argument names it.
func (s *scanner) elements() {
	for _, m := range elementRE.FindAllStringSubmatchIndex(s.src, -1) {
		s.emit("element", s.src[m[2]:m[3]], "", m[0], match(s.text, m[0], len(s.text)))
	}
}

var defineRE = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_]\w*)`)

func (s *scanner) macros() {
	for i := 0; i < len(s.lines); i++ {
		m := defineRE.FindStringSubmatch(s.lines[i])
		if m == nil {
			continue
		}
		lo := i
		for i+1 < len(s.lines) && strings.HasSuffix(strings.TrimRight(s.lines[i], " "), `\`) {
			i++
		}
		s.out = append(s.out, decl{Kind: "macro", Name: m[1], Lo: lo + 1, Hi: i + 1})
	}
}

var (
	cppAccessRE   = regexp.MustCompile(`^(?:public|private|protected)\s*:`)
	cppTemplateRE = regexp.MustCompile(`^template\s*<`)
	cppNamesRE    = regexp.MustCompile(`^(?:inline\s+)?namespace\b\s*([\w:]*)\s*\{`)
	cppExternRE   = regexp.MustCompile(`^extern\s*"\s*"\s*\{`)
	cppClassRE    = regexp.MustCompile(`^(?:(?:typedef|static|constexpr|const|inline)\s+)*(class|struct|union|enum(?:\s+(?:class|struct))?)\s+(?:(?:[A-Z][A-Z0-9_]+|alignas\([^)]*\)|\[\[[^\]]*\]\])\s+)*([A-Za-z_][\w:]*)(?:<[^{;]*>)?\s*(?:final\s*)?(?::[^:{;][^{;]*)?\{`)
	cppEnumRE     = regexp.MustCompile(`^enum\s*(?::[^{;]*)?\{`)
	cppTestRE     = regexp.MustCompile(`^(?:TEST|TEST_F|TEST_P|TYPED_TEST)\s*\(\s*(\w+)\s*,\s*(\w+)\s*\)`)
	cppFuncRE     = regexp.MustCompile(`((?:[A-Za-z_]\w*(?:<[^<>()]*>)?::)*)(~?[A-Za-z_]\w*|operator\s*(?:\(\)|[^\s\w(]+|[\w:]+\s*[*&]?))\s*$`)
	cppVarRE      = regexp.MustCompile(`((?:[A-Za-z_]\w*::)*)([A-Za-z_]\w*)\s*(?:\[[^\]]*\]\s*)*$`)
	cppUsingRE    = regexp.MustCompile(`^using\s+(\w+)\s*=`)
	cppTypedefRE  = regexp.MustCompile(`^typedef\b[^;]*\b(\w+)\s*;`)
	cppNoDeclRE   = regexp.MustCompile(`^(?:using|friend|return|if|for|while|switch|static_assert|extern\s+template|case|else|do|goto)\b`)
)

// cpp reads the declarations of text[lo:hi].
func (s *scanner) cpp(sc scope, lo, hi int, in string) {
	for i := next(s.text, lo, hi); i < hi; i = next(s.text, i, hi) {
		if m := cppAccessRE.FindString(s.text[i:min(hi, i+20)]); m != "" {
			i += len(m)
			continue
		}
		if c := s.text[i]; c == ';' || c == '}' || c == ')' || c == ',' {
			i++
			continue
		}
		at := i
		for cppTemplateRE.MatchString(s.text[at:min(hi, at+40)]) {
			at = next(s.text, s.angle(at, hi), hi)
		}
		i = s.cppDeclare(sc, i, at, hi, in)
	}
}

// angle returns the offset behind the first <…> group from i.
func (s *scanner) angle(i, hi int) int {
	depth := 0
	for ; i < hi; i++ {
		switch s.text[i] {
		case '<':
			depth++
		case '>':
			depth--
			if depth == 0 {
				return i + 1
			}
		case '(':
			i = match(s.text, i, hi) - 1
		case ';', '{':
			return i
		}
	}
	return hi
}

// cppDeclare reads the declaration that starts at lo (its head, behind
// template<…>, at at) and returns its end.
func (s *scanner) cppDeclare(sc scope, lo, at, hi int, in string) int {
	if end := s.cppBlock(lo, at, hi, in); end > 0 {
		return end
	}
	end, paren, assign, body := s.cppStatement(at, hi)
	text := s.text[at:end]
	if m := cppTestRE.FindStringSubmatch(text); m != nil {
		s.emit("test", m[2], m[1], lo, end)
		return end
	}
	if m := cppUsingRE.FindStringSubmatch(text); m != nil {
		s.emit("type", m[1], in, lo, end)
		return end
	}
	if m := cppTypedefRE.FindStringSubmatch(text); m != nil {
		s.emit("type", m[1], in, lo, end)
		return end
	}
	if cppNoDeclRE.MatchString(text) {
		return end
	}
	if paren >= 0 && (assign < 0 || paren < assign) {
		if m := cppFuncRE.FindStringSubmatch(s.text[at:paren]); m != nil {
			kind, owner := "function", in
			if q := strings.TrimSuffix(m[1], "::"); q != "" {
				kind, owner = "method", regexp.MustCompile(`<.*`).ReplaceAllString(q[strings.LastIndex(q, "::")+1:], "")
				owner = strings.TrimPrefix(owner, ":")
			} else if sc == cppClass {
				kind = "method"
			}
			s.emit(kind, strings.Join(strings.Fields(m[2]), " "), owner, lo, end)
		}
		return end
	}
	stop := end - 1
	switch {
	case assign >= 0:
		stop = assign
	case body >= 0:
		stop = body
	}
	if m := cppVarRE.FindStringSubmatch(s.text[at:max(at, stop)]); m != nil {
		kind := "const"
		if sc == cppClass {
			kind = "field"
		}
		s.emit(kind, m[2], in, lo, end)
	}
	return end
}

// cppBlock reads the namespace, class or enumeration whose head stands at at
// and what is in it, and returns its end, 0 when none stands there.
func (s *scanner) cppBlock(lo, at, hi int, in string) int {
	head := s.text[at:hi]
	if m := cppNamesRE.FindStringSubmatchIndex(head); m != nil {
		end := match(s.text, at+m[1]-1, hi)
		name := head[m[2]:m[3]]
		name = name[strings.LastIndexByte(name, ':')+1:]
		if name != "" {
			s.emit("namespace", name, in, lo, end)
			in = name
		}
		s.cpp(cppNamespace, at+m[1], end-1, in)
		return end
	}
	if m := cppExternRE.FindStringIndex(head); m != nil {
		end := match(s.text, at+m[1]-1, hi)
		s.cpp(cppNamespace, at+m[1], end-1, in)
		return end
	}
	if m := cppClassRE.FindStringSubmatchIndex(head); len(m) == 6 && !strings.Contains(head[m[5]:m[1]], "(") {
		open := at + m[1] - 1
		behind := match(s.text, open, hi)
		end := behind
		for end < hi && s.text[end] != ';' {
			end++
		}
		end = min(hi, end+1)
		name := head[m[4]:m[5]]
		name = name[strings.LastIndexByte(name, ':')+1:]
		if strings.HasPrefix(head[m[2]:m[3]], "enum") {
			s.emit("enum", name, in, lo, end)
			s.typescript(tsEnum, open+1, behind-1, name)
			return end
		}
		s.emit("class", name, in, lo, end)
		s.cpp(cppClass, open+1, behind-1, name)
		return end
	}
	if m := cppEnumRE.FindStringIndex(head); m != nil { // without a name
		end := match(s.text, at+m[1]-1, hi)
		s.typescript(tsEnum, at+m[1], end-1, in)
		return end
	}
	return 0
}

// cppStatement returns the end of the statement at i, and where its first
// '(', '=' and '{' outside brackets stand, -1 for none.
func (s *scanner) cppStatement(i, hi int) (end, paren, assign, body int) {
	paren, assign, body = -1, -1, -1
	for j := i; j < hi; j++ {
		switch s.text[j] {
		case ';':
			return j + 1, paren, assign, body
		case '=':
			if assign < 0 && !strings.Contains(s.text[max(i, j-12):j], "operator") {
				assign = j
			}
		case '(':
			if paren < 0 && !strings.HasSuffix(strings.TrimRight(s.text[i:j], " "), "operator") {
				paren = j
			}
			j = match(s.text, j, hi) - 1
		case '[':
			j = match(s.text, j, hi) - 1
		case '{':
			if body < 0 {
				body = j
			}
			j = match(s.text, j, hi) - 1
			if n := next(s.text, j+1, hi); n >= hi || !strings.ContainsRune(",{)=.", rune(s.text[n])) && (s.text[n] != ';' || paren >= 0 && assign < 0) {
				return j + 1, paren, assign, body
			}
		case '}':
			return j + 1, paren, assign, body
		}
	}
	return hi, paren, assign, body
}

var (
	pyDefRE    = regexp.MustCompile(`^(\s*)(?:async\s+)?(def|class)\s+(\w+)`)
	pyConstRE  = regexp.MustCompile(`^(\s*)([A-Za-z_]\w*)\s*(?::[^=]+)?=[^=]`)
	pyStepRE   = regexp.MustCompile(`^\s*self\.step\(\s*(?:f?["']([^"']*)["']|(\w+))`)
	pyLabelRE  = regexp.MustCompile(`\bTestStep\(\s*(?:f?["'][^"']*["']|\w+)\s*,\s*f?(?:"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)')`)
	pyTripleRE = regexp.MustCompile(`(?s)""".*?"""|'''.*?'''`)
	pyStringRE = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|#[^\n]*`)
)

// pyReader reads a Python file line by line.
type pyReader struct {
	*scanner
	stack     []pyBlock // the defs and classes around the line
	step      int       // the test step open, an index of out; -1 for none
	last      int       // the last line of code
	decorator int       // the first line of the decorators above, 0 for none
}

// pyBlock is a def or class, by its index in out.
type pyBlock struct{ indent, at int }

func (s *scanner) python() {
	b := []byte(s.src)
	for _, m := range pyTripleRE.FindAllStringIndex(s.src, -1) {
		blank(b, m[0], m[1])
	}
	for _, m := range pyStringRE.FindAllIndex(b, -1) {
		blank(b, m[0], m[1])
	}
	s.text = string(b)
	r := &pyReader{scanner: s, step: -1}
	depth := 0 // the brackets open
	for i, l := range strings.Split(s.text, "\n") {
		raw := strings.TrimSpace(s.lines[i])
		if strings.TrimSpace(l) == "" { // nothing, a comment or a part of a docstring
			if raw != "" && (depth > 0 || !strings.HasPrefix(raw, "#")) {
				r.last = i + 1
			}
			continue
		}
		if depth == 0 {
			r.closeTo(len(l) - len(strings.TrimLeft(l, " \t")))
			in := r.name()
			r.statement(i, l)
			r.pyLabels(i, in)
		} else {
			r.pyLabels(i, r.name())
		}
		depth += brackets(l)
		r.last = i + 1
	}
	r.closeTo(0)
}

// name is the innermost def or class.
func (r *pyReader) name() string {
	if len(r.stack) == 0 {
		return ""
	}
	return r.out[r.stack[len(r.stack)-1].at].Name
}

func (r *pyReader) inClass() bool {
	return len(r.stack) > 0 && r.out[r.stack[len(r.stack)-1].at].Kind == "class"
}

// closeTo ends the blocks a line of the given indent is not in.
func (r *pyReader) closeTo(indent int) {
	for len(r.stack) > 0 && r.stack[len(r.stack)-1].indent >= indent {
		at := r.stack[len(r.stack)-1].at
		r.out[at].Hi = r.last
		if r.step > at {
			r.out[r.step].Hi = r.last
			r.step = -1
		}
		r.stack = r.stack[:len(r.stack)-1]
	}
}

// statement reads the line with index i, l without its literals.
func (r *pyReader) statement(i int, l string) {
	line, in := i+1, r.name()
	if strings.HasPrefix(strings.TrimSpace(l), "@") {
		if r.decorator == 0 {
			r.decorator = line
		}
		return
	}
	if m := pyDefRE.FindStringSubmatch(l); m != nil {
		kind := m[2]
		if kind == "def" {
			kind = "function"
			if r.inClass() {
				kind = "method"
			}
		}
		lo := line
		if r.decorator > 0 {
			lo = r.decorator
		}
		r.decorator = 0
		r.stack = append(r.stack, pyBlock{len(m[1]), len(r.out)})
		r.out = append(r.out, decl{Kind: kind, Name: m[3], In: in, Lo: lo, Hi: line})
		return
	}
	if m := pyStepRE.FindStringSubmatch(r.lines[i]); m != nil {
		if r.step >= 0 {
			r.out[r.step].Hi = r.last
		}
		r.step = len(r.out)
		r.out = append(r.out, decl{Kind: "step", Name: "step " + m[1] + m[2], In: in, Lo: line, Hi: line})
		return
	}
	if m := pyConstRE.FindStringSubmatch(l); m != nil && (len(r.stack) == 0 || r.inClass()) {
		at := r.starts[i] + len(m[0]) - 1
		end := r.starts[i] + len(r.lines[i])
		if o := strings.IndexAny(r.text[at:end], "([{"); o >= 0 {
			end = max(end, match(r.text, at+o, len(r.text)))
		}
		r.emit("const", m[2], in, r.starts[i], end)
	}
}

// pyLabels lists the TestStep calls that open on line index i.
func (s *scanner) pyLabels(i int, in string) {
	line := s.lines[i]
	for _, m := range pyLabelRE.FindAllStringSubmatchIndex(s.src[s.starts[i]:min(len(s.src), s.starts[i]+len(line)+400)], -1) {
		if m[0] >= len(line) {
			return
		}
		at := s.starts[i]
		label := ""
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				label = s.src[at+m[g] : at+m[g+1]]
			}
		}
		s.emit("test", unescape(label), in, at+m[0], match(s.text, at+m[0], len(s.text)))
	}
}

func brackets(l string) int {
	n := 0
	for i := range len(l) {
		switch l[i] {
		case '(', '[', '{':
			n++
		case ')', ']', '}':
			n--
		}
	}
	return n
}

var (
	yamlKeyRE   = regexp.MustCompile(`^([A-Za-z_]\w*):`)
	yamlLabelRE = regexp.MustCompile(`^(\s*)-\s+label:\s*(.*)$`)
)

func (s *scanner) yaml() {
	// end is the last line of the block that starts at index i and goes on
	// while in holds.
	end := func(i int, in func(string) bool) int {
		last := i
		for j := i + 1; j < len(s.lines); j++ {
			t := strings.TrimSpace(s.lines[j])
			if t == "" || strings.HasPrefix(t, "#") {
				continue
			}
			if !in(s.lines[j]) {
				break
			}
			last = j
		}
		return last + 1
	}
	for i, l := range s.lines {
		if m := yamlKeyRE.FindStringSubmatch(l); m != nil {
			s.out = append(s.out, decl{Kind: "key", Name: m[1], Lo: i + 1, Hi: end(i, func(l string) bool { return l[0] == ' ' || l[0] == '-' })})
			continue
		}
		m := yamlLabelRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		title := m[2]
		q := byte(0)
		if t := strings.TrimSpace(strings.Join(append([]string{title}, s.lines[i+1:min(len(s.lines), i+2)]...), " ")); t != "" && (t[0] == '"' || t[0] == '\'') {
			q = t[0]
		}
		for j := i + 1; q != 0 && j < min(len(s.lines), i+12) && strings.Count(title, string(q)) < 2; j++ {
			title = strings.TrimSpace(title + " " + strings.TrimSpace(s.lines[j]))
		}
		if q != 0 {
			title = strings.TrimPrefix(title, string(q))
			if n := strings.LastIndexByte(title, q); n >= 0 {
				title = title[:n]
			}
		}
		indent := len(m[1])
		s.out = append(s.out, decl{Kind: "test", Name: title, Lo: i + 1, Hi: end(i, func(l string) bool {
			return len(l)-len(strings.TrimLeft(l, " ")) > indent
		})})
	}
}
