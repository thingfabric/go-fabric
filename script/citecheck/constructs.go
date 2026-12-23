// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// What a citation's sentence names, against what its lines show (-constructs).
//
// The check of the ratchets asks whether some name of the sentence stands
// within fifteen lines of the cited ones. This one asks which construct the
// sentence ties to the citation and whether the cited lines meet it, at the
// commit the citation is of. Its findings:
const (
	// classElsewhere: the construct is in the cited file, the lines do not
	// touch it (how "apart") or start before it and end inside it ("cuts").
	classElsewhere = "NAMED-ELSEWHERE"
	// classNowhere: a name written as a source name is not in the cited file.
	classNowhere = "NAMED-NOWHERE"
	// classNear: as classElsewhere, but the construct is only the nearest one
	// of the sentence, not tied to the citation. A hint for a reader: such a
	// sentence often names one thing and cites another.
	classNear = "NAMED-NEAR"
	// classEmpty: the lines hold nothing but blank lines and brackets, or a
	// part of a block comment that shares no word with the sentence.
	classEmpty = "EMPTY"
	// classMixed: the lines do not fit the commit they are cited at (the
	// sentence's, the paragraph's, the one the head of the file gives, else
	// the pin) and fit another commit followed.
	classMixed = "MIXED-PIN"
	// classNothing: the sentence names no construct; only counted.
	classNothing = "NAMES-NOTHING"
)

// Kinds of a named construct.
const (
	namedIdent = "name"
	namedTitle = "title" // a quoted text of two words or more
	namedCode  = "code"  // a backticked or quoted fragment that is no name
)

// named is a construct a sentence names.
type named struct {
	kind, text string
	in         string // the class of Class::method, Class.method
	pos, end   int
	// marked is set on a form only a source name has: #x, X::y, x().
	marked bool
	// ours is set on a name this module declares, or a Go doc link.
	ours bool
	// tied is set when nothing but punctuation stands between the name and
	// its citation.
	tied bool
	// behind is set on a name that follows its file directly, a space or a
	// colon between them: a name of that file, whoever else has it.
	behind bool
	// subtest is set on a title the Go subtest gives, not the sentence.
	subtest bool
}

func (n *named) String() string {
	if n.in != "" {
		return n.in + "." + n.text
	}
	return n.text
}

var (
	quotedRE   = regexp.MustCompile(`"([^"\n]{6,240})"|“([^”\n]{6,240})”`)
	plainRE    = regexp.MustCompile(`#?[A-Za-z_$][\w$]*(?:(?:\.|::)[#~]?[A-Za-z_$][\w$]*)*(?:\(\))?`)
	humpRE     = regexp.MustCompile(`[a-z0-9][A-Z]|[A-Z]{2}[a-z]{2}|^k[A-Z][a-z]`)
	snakeRE    = regexp.MustCompile(`[A-Za-z0-9]_[A-Za-z0-9]`)
	capsRE     = regexp.MustCompile(`^[A-Z][A-Z0-9]*_[A-Z0-9_]+$`)
	shaLikeRE  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	fileNameRE = regexp.MustCompile(`\.(?:go|js|mjs|cjs|tsx|json|md|yml|yaml|sh|xml|zap|sql|mod|dev|com|org|io|local|txt|png|html|toml)$`)
	spacesRE   = regexp.MustCompile(`\s+`)
)

// constructs returns what text names, leaving out the spans in skip. ours
// says whether this module declares a name.
func constructs(text string, skip [][2]int, ours func(string) bool) []named {
	b := []byte(text)
	for _, sp := range skip {
		blank(b, sp[0], sp[1])
	}
	var out []named
	take := func(n named, lo, hi int) {
		out = append(out, n)
		blank(b, lo, hi)
	}
	for _, m := range tickRE.FindAllSubmatchIndex(b, -1) {
		inner := string(b[m[2]:m[3]])
		if n, ok := identOf(strings.TrimSpace(inner), true, ours); ok {
			n.pos, n.end = m[2], m[3]
			take(n, m[0], m[1])
		} else if len(strings.Join(strings.Fields(inner), "")) >= 8 && strings.ContainsAny(inner, "(){}=.<>:;[]") {
			take(named{kind: namedCode, text: inner, pos: m[2], end: m[3]}, m[0], m[1])
		} else {
			blank(b, m[0], m[1])
		}
	}
	for _, m := range quotedRE.FindAllSubmatchIndex(b, -1) {
		lo, hi := m[2], m[3]
		if lo < 0 {
			lo, hi = m[4], m[5]
		}
		inner := string(b[lo:hi])
		if strings.TrimSpace(inner) == "" || strings.Contains(inner, "   ") {
			continue // a reference stood in it: the quotes are not a pair
		}
		if strings.Contains(strings.TrimSpace(inner), " ") {
			take(named{kind: namedTitle, text: inner, pos: lo, end: hi}, m[0], m[1])
		} else {
			take(named{kind: namedCode, text: inner, pos: lo, end: hi}, m[0], m[1])
		}
	}
	for _, m := range plainRE.FindAllIndex(b, -1) {
		if m[0] > 0 && (isWordByte(b[m[0]-1]) || strings.ContainsRune("-/.@", rune(b[m[0]-1]))) || m[1] < len(b) && (b[m[1]] == '/' || b[m[1]] == '-') {
			continue
		}
		n, ok := identOf(string(b[m[0]:m[1]]), false, ours)
		if !ok {
			continue
		}
		n.pos, n.end = m[0], m[1]
		if m[0] > 0 && b[m[0]-1] == '[' && m[1] < len(b) && b[m[1]] == ']' {
			n.ours = true
		}
		out = append(out, n)
	}
	slices.SortStableFunc(out, func(a, b named) int { return cmp.Compare(a.pos, b.pos) })
	return out
}

// identOf reads word as an identifier, qualified or not. A bare word counts
// only when it looks like code: a hump, an underscore, capitals, a marked
// form; in backticks every identifier of three letters does.
func identOf(word string, ticked bool, ours func(string) bool) (named, bool) {
	call := strings.HasSuffix(word, "()")
	word = strings.TrimSuffix(word, "()")
	if plainRE.FindString(word) != word || word == "" || fileNameRE.MatchString(word) || shaLikeRE.MatchString(word) {
		return named{}, false
	}
	parts := strings.Split(strings.ReplaceAll(word, "::", "."), ".")
	last := parts[len(parts)-1]
	n := named{kind: namedIdent, text: last, marked: call || strings.Contains(word, "::") || strings.HasPrefix(last, "#")}
	if len(parts) > 1 {
		n.in = parts[len(parts)-2]
	}
	if len(strings.TrimLeft(last, "#~")) < 3 && !n.marked {
		return n, false
	}
	looks := ticked || n.marked || humpRE.MatchString(last) || snakeRE.MatchString(last) || capsRE.MatchString(last) ||
		len(parts) > 1 && (humpRE.MatchString(word) || strings.Contains(word, "#"))
	if !looks {
		return n, false
	}
	pkg := len(parts) == 2 && n.in == strings.ToLower(n.in) && last[0] >= 'A' && last[0] <= 'Z' && !strings.Contains(word, "::")
	n.ours = pkg || !strings.HasPrefix(last, "#") && ours(last) && !strings.Contains(word, "::")
	return n, true
}

// cite is one reference of a paragraph to a source file.
type cite struct {
	place
	first, last int // the cited lines; 0 for a file named without
	names       []named
}

var lineWordRE = regexp.MustCompile(`^((?:::|[:# ])[#A-Za-z_$][\w.$]*(?:\(\))?)?,?\s*\(?(?:at )?lines?\s+(\d+)(?:\s*[-–]\s*(\d+))?`)

var tickedPartRE = regexp.MustCompile("`(:\\d)")

// citesOf returns the references of seg, a line part written as "line 12"
// or "lines 12-14" behind the file read as one.
func citesOf(seg segment) []cite {
	text := seg.text
	// A bare line part in backticks (`:12`) is one too.
	refs := places(tickedPartRE.ReplaceAllString(text, " $1"))
	out := make([]cite, 0, len(refs))
	comment := strings.Index(text, "//")
	for _, r := range refs {
		if seg.code && (comment < 0 || r.lo < comment) {
			if _, _, ok := literalBounds(text, r.lo, r.hi); !ok {
				continue
			}
		}
		c := cite{place: r}
		if r.numHi > 0 {
			c.first, c.last = lineRange(text[r.numLo:r.numHi])
		} else if m := lineWordRE.FindStringSubmatch(text[r.hi:]); m != nil {
			c.first, _ = strconv.Atoi(m[2])
			c.last = c.first
			if m[3] != "" {
				c.last, _ = strconv.Atoi(m[3])
			}
		}
		out = append(out, c)
	}
	return out
}

// handOver moves the names of a file named without lines to the nearest
// citation of the same file in the sentence: a file and a title first, the
// lines at the end.
func handOver(refs []*cite) {
	for i, c := range refs {
		if c.first > 0 {
			continue
		}
		var to *cite
		for j, o := range refs {
			if o.first > 0 && o.path == c.path && (to == nil || j < i || to.lo < c.lo) {
				to = o
				if j > i {
					break
				}
			}
		}
		if to == nil {
			continue
		}
		for _, n := range c.names {
			n.behind = false
			n.tied = n.tied && n.kind == namedTitle
			to.names = append(to.names, n)
		}
		c.names = nil
	}
}

// goTitleRE is the title of a Go subtest or table row.
var goTitleRE = regexp.MustCompile(`(?:t\.Run\(|\bname:\s*|^\s*\{?|case\s+)"((?:[^"\\]|\\.)*\s(?:[^"\\]|\\.)*)"`)

// subtest is the title the line of Go code gives its test, nil for none.
func subtest(code string) *named {
	if at := strings.Index(code, "// "); at >= 0 {
		code = code[:at]
	}
	m := goTitleRE.FindStringSubmatch(code)
	if m == nil {
		return nil
	}
	return &named{kind: namedTitle, text: unescape(m[1]), tied: true, subtest: true}
}

// tieRE is what may stand between a construct and the citation it is tied
// to; behind a citation no comma, which opens the next clause.
var (
	tieBeforeRE = regexp.MustCompile("^(?:[\\s(\"'“”`:,*—–]|\\b(?:in|at|of|is|are|does|see|from|matter\\.js|chip|connectedhomeip|chip's|matter\\.js's|its|the|function|method|test|class)\\b)*$")
	tieAfterRE  = regexp.MustCompile("^(?:[\\s(\"'“”`:*—–#]|\\b(?:lines?|\\d+|the|test|function|method|its|provides|declares|defines|matter\\.js|chip)\\b)*$")
)

// assign gives each construct of the sentence [s, e) of text to the
// citation nearest it, a comma, semicolon or closing parenthesis between
// them counting as distance.
func assign(text string, s, e int, cites []*cite, ours func(string) bool) {
	skip := make([][2]int, 0, len(cites))
	for _, c := range cites {
		skip = append(skip, [2]int{c.lo - s, c.hi - s})
	}
	skip = append(skip, shaSpans(text[s:e])...)
	for _, m := range otherFileRE.FindAllStringIndex(text[s:e], -1) {
		for m[0] > 0 && (isWordByte(text[s+m[0]-1]) || strings.ContainsRune("/.-", rune(text[s+m[0]-1]))) {
			m[0]--
		}
		skip = append(skip, m2(m))
	}
	for _, n := range constructs(text[s:e], skip, ours) {
		n.pos, n.end = n.pos+s, n.end+s
		var best *cite
		bestCost := 0
		for _, c := range cites {
			between := betweenOf(text, n.pos, n.end, c.lo, c.hi)
			cost := len(between) + 3*strings.Count(between, ",") + 4*strings.Count(between, ";") + 4*strings.Count(between, ")")
			if best == nil || cost < bestCost {
				best, bestCost = c, cost
			}
		}
		if best == nil {
			continue
		}
		if stem := strings.TrimSuffix(path.Base(best.path), path.Ext(best.path)); n.kind == namedIdent && (n.text == stem || strings.TrimSuffix(stem, ".element") == strings.ToLower(n.text)) {
			continue // the file, named by its class
		}
		between := betweenOf(text, n.pos, n.end, best.lo, best.hi)
		if n.end <= best.lo {
			n.tied = tieBeforeRE.MatchString(between)
		} else {
			n.tied = tieAfterRE.MatchString(between)
			n.behind = behindRE.MatchString(between)
		}
		best.names = append(best.names, n)
	}
}

var behindRE = regexp.MustCompile("^(?: `?|::?`?|#)$")

func m2(m []int) [2]int { return [2]int{m[0], m[1]} }

func betweenOf(text string, a0, a1, b0, b1 int) string {
	switch {
	case a1 <= b0:
		return text[a1:b0]
	case b1 <= a0:
		return text[b1:a0]
	}
	return ""
}

// view is a cited file at one commit, read for constructs.
type view struct {
	file  string
	lines []string
	decls []decl
	words map[string][]int // every word of the file and its lines
	// folded are the words in lower case without underscores.
	folded map[string][]int
	lower  []string // the lines folded: lower case, no underscore
	flat   string   // the text without white space
	flats  []int    // where each line begins in flat
	code   []bool   // whether a line holds more than comment and brackets
	// masked are the lines without their comments and literals.
	masked []string
}

var wordRE = regexp.MustCompile(`#?[A-Za-z_$][\w$]*`)

func newView(file string, lines []string) *view {
	v := &view{file: file, lines: lines, decls: outlineOf(file, lines), words: map[string][]int{}, folded: map[string][]int{}, lower: make([]string, len(lines))}
	v.code, v.masked = codeLines(file, lines)
	var flat strings.Builder
	for i, l := range lines {
		for _, w := range wordRE.FindAllString(l, -1) {
			if at := v.words[w]; len(at) == 0 || at[len(at)-1] != i+1 {
				v.words[w] = append(at, i+1)
			}
			if k := fold(w); len(k) >= 6 {
				if at := v.folded[k]; len(at) == 0 || at[len(at)-1] != i+1 {
					v.folded[k] = append(at, i+1)
				}
			}
		}
		v.lower[i] = fold(l)
		v.flats = append(v.flats, flat.Len())
		for j := range len(l) {
			if l[j] != ' ' && l[j] != '\t' && l[j] != '\r' {
				flat.WriteByte(l[j])
			}
		}
	}
	v.flat = flat.String()
	return v
}

// flatLine is the line of the byte of flat at offset at.
func (v *view) flatLine(at int) int {
	i, ok := slices.BinarySearch(v.flats, at)
	if !ok {
		return i
	}
	for i+1 < len(v.flats) && v.flats[i+1] == at {
		i++ // the lines before hold white space only
	}
	return i + 1
}

// folder drops what sets an event's handler apart from the event.
var folder = strings.NewReplacer("_", "", "$", "")

func fold(t string) string { return strings.ToLower(folder.Replace(t)) }

// codeLines says of each line whether it holds code, and returns the lines
// with comments blanked.
func codeLines(file string, lines []string) (code []bool, masked []string) {
	src := strings.Join(lines, "\n")
	hash := false
	switch path.Ext(file) {
	case ".ts":
		src = maskTS(src)
	case ".cpp", ".h", ".hpp", ".cc", ".c", ".mm", ".ipp", ".java", ".kt":
		b := []byte(src)
		for i := 0; i < len(src); i++ {
			if end := skipComment(src, i); end > i {
				blank(b, i, end)
				i = end - 1
			} else if src[i] == '"' {
				i = skipQuoted(src, i) - 1
			}
		}
		src = string(b)
	default:
		hash = true
	}
	out := make([]bool, len(lines))
	masked = strings.Split(src, "\n")
	for i, l := range masked {
		if hash && strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		out[i] = !blankRE.MatchString(l)
	}
	return out, masked
}

// stand is how a construct stands to the lines cited in a view.
type stand struct {
	present bool
	met     bool   // the lines touch it, or name it
	exact   bool   // they are its first and last line
	cuts    bool   // they start before it and end inside it
	right   string // where it is
	near    int    // the distance to it
	places  int    // in how many places it stands
}

// spelled are the spellings of an identifier in the sources: as written, in
// lower camel case, with C++'s k.
func spelled(name string) []string {
	out := []string{name}
	if name[0] >= 'A' && name[0] <= 'Z' {
		out = append(out, strings.ToLower(name[:1])+name[1:], "k"+name)
	}
	return out
}

func (v *view) declsOf(n *named) []decl {
	pick := func(ok func(d *decl) bool) []decl {
		var out []decl
		for i := range v.decls {
			if ok(&v.decls[i]) {
				out = append(out, v.decls[i])
			}
		}
		return out
	}
	if n.kind == namedTitle {
		want := titleKey(n.text)
		if len(want) < 8 {
			return nil
		}
		return pick(func(d *decl) bool { return d.Kind == "test" && strings.Contains(titleKey(d.Name), want) })
	}
	if n.kind != namedIdent {
		return nil
	}
	for _, s := range spelled(n.text) {
		out := pick(func(d *decl) bool { return d.Name == s })
		if in := slices.DeleteFunc(slices.Clone(out), func(d decl) bool { return d.In != n.in }); n.in != "" && len(in) > 0 {
			return in
		}
		if len(out) > 0 {
			return out
		}
	}
	if key := fold(n.text); len(key) >= 6 { // NodeID, nodeId
		return pick(func(d *decl) bool { return fold(d.Name) == key })
	}
	return nil
}

// titleKey folds a title: letters and digits in lower case, the longest
// piece of one that leaves words out.
func titleKey(t string) string {
	best := ""
	for _, p := range strings.FieldsFunc(strings.ReplaceAll(t, "...", "…"), func(r rune) bool { return r == '…' }) {
		p = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(p))
		if len(p) > len(best) {
			best = p
		}
	}
	return best
}

func span2(lo, hi int) string {
	if lo == hi {
		return strconv.Itoa(lo)
	}
	return strconv.Itoa(lo) + "-" + strconv.Itoa(hi)
}

// linesOf returns the lines that hold the word name, in the spelling
// nearest to it that the file has.
func (v *view) linesOf(name string) []int {
	for _, s := range spelled(name) {
		if at := v.words[s]; len(at) > 0 {
			return at
		}
	}
	if key := fold(name); len(key) >= 6 {
		return v.folded[key]
	}
	return nil
}

// passages returns where the text of n stands, white space aside.
func (v *view) passages(n *named) [][2]int {
	text := strings.Join(strings.Fields(n.text), "")
	if n.kind == namedTitle {
		text = longest(n.text)
	}
	if len(text) < 8 {
		return nil
	}
	var out [][2]int
	for from := 0; ; {
		i := strings.Index(v.flat[from:], text)
		if i < 0 {
			return out
		}
		i += from
		from = i + len(text)
		out = append(out, [2]int{v.flatLine(i), v.flatLine(from - 1)})
	}
}

// standOf reads how n stands to the lines first to last.
func (v *view) standOf(n *named, first, last int) stand {
	var st stand
	var where [][2]int
	add := func(doc, lo, hi int) {
		st.present = true
		where = append(where, [2]int{lo, hi})
		if doc <= last && first <= hi {
			st.met = true
			st.exact = st.exact || (first == lo || first == doc) && last == hi
			st.cuts = st.cuts || first < last && first < doc && last >= lo && last < hi
		}
	}
	decls := v.declsOf(n)
	for i := range decls {
		add(decls[i].Doc, decls[i].Lo, decls[i].Hi)
	}
	st.cuts = st.cuts && len(decls) == 1 && !v.startsAt(first)
	if len(decls) == 0 {
		if n.kind == namedIdent {
			for _, l := range v.linesOf(n.text) {
				add(l, l, l)
			}
		} else {
			for _, w := range v.passages(n) {
				add(w[0], w[0], w[1])
			}
			st.met = st.met || st.present && n.kind == namedCode && v.saysAll(n.text, first, last)
		}
	}
	if n.kind == namedIdent {
		key := fold(n.text)
		for l := max(1, first-1); l <= min(len(v.lines), last+1); l++ {
			st.met = st.met || strings.Contains(v.lower[l-1], key)
		}
	}
	slices.SortStableFunc(where, func(a, b [2]int) int {
		return cmp.Compare(gap(a[0], a[1], first, last), gap(b[0], b[1], first, last))
	})
	var right []string
	for i, w := range where {
		if i == 0 {
			st.near = gap(w[0], w[1], first, last)
		}
		if i == 3 {
			right = append(right, "…")
			break
		}
		right = append(right, span2(w[0], w[1]))
	}
	st.right, st.places = strings.Join(right, ","), len(where)
	return st
}

// saysAll reports whether the lines first to last, one more on either side,
// hold every word of the fragment text.
func (v *view) saysAll(text string, first, last int) bool {
	lines := strings.Join(v.lower[max(0, first-2):min(len(v.lower), last+1)], " ")
	words := wordRE.FindAllString(text, -1)
	for i := range v.decls {
		if d := &v.decls[i]; d.Doc <= last && first <= d.Hi && len(d.Name) >= 8 && slices.Contains(words, d.Name) {
			return true // a call of what the lines declare
		}
	}
	return len(words) > 1 && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(lines, fold(w)) })
}

// longest is the longest piece of a title without its dots, white space out.
func longest(t string) string {
	best := ""
	for _, p := range strings.Split(strings.ReplaceAll(t, "...", "…"), "…") {
		if p = strings.Join(strings.Fields(p), ""); len(p) > len(best) {
			best = p
		}
	}
	return best
}

// holds reports whether the file names n in any spelling.
func (v *view) holds(n *named) bool {
	key := strings.TrimLeft(fold(n.text), "#~")
	return slices.ContainsFunc(v.lower, func(l string) bool { return strings.Contains(l, key) })
}

func (v *view) startsAt(line int) bool {
	return slices.ContainsFunc(v.decls, func(d decl) bool { return d.Lo == line || d.Doc == line })
}

// aligned returns the declaration the lines first to last begin with, when
// they end where one ends: a range written for this commit.
func (v *view) aligned(first, last int) *decl {
	if first < 1 || last-first < 2 || last > len(v.lines) {
		return nil
	}
	if !slices.ContainsFunc(v.decls, func(d decl) bool { return d.Hi == last && d.Doc >= first }) {
		return nil
	}
	i := slices.IndexFunc(v.decls, func(d decl) bool { return (d.Lo == first || d.Doc == first) && d.Hi <= last })
	if i < 0 {
		return nil
	}
	return &v.decls[i]
}

// empty reports whether the lines first to last hold no code.
func (v *view) empty(first, last int) bool {
	return first >= 1 && last <= len(v.lines) && first <= last && !slices.Contains(v.code[first-1:last], true)
}

// blankRE is a line of nothing but brackets and white space.
var blankRE = regexp.MustCompile(`^[\s(){}\[\];,]*$`)

// blankOnly reports whether the lines first to last hold not even a comment.
func (v *view) blankOnly(first, last int) bool {
	return !slices.ContainsFunc(v.lines[first-1:last], func(l string) bool { return !blankRE.MatchString(l) })
}

// inBlockComment reports whether the lines first to last are all of a block
// comment. A line comment is no finding: it stands at the statement meant.
func (v *view) inBlockComment(first, last int) bool {
	return !slices.ContainsFunc(v.lines[first-1:last], func(l string) bool {
		l = strings.TrimSpace(l)
		return l != "" && !strings.HasPrefix(l, "*") && !strings.HasPrefix(l, "/*")
	})
}

var proseWordRE = regexp.MustCompile(`[A-Za-z]{5,}`)

// sharesWord reports whether the lines first to last use a word of text,
// told by its first five letters.
func (v *view) sharesWord(first, last int, text string) bool {
	stems := map[string]bool{}
	for _, w := range proseWordRE.FindAllString(text, -1) {
		stems[strings.ToLower(w[:5])] = true
	}
	for _, l := range v.lines[first-1 : last] {
		for _, w := range proseWordRE.FindAllString(l, -1) {
			if stems[strings.ToLower(w[:5])] {
				return true
			}
		}
	}
	return false
}

// whole reports whether the lines first to last are a run of statements of
// their own: they open and close the same brackets and neither begin nor end
// with nothing. A range that fits its commit is one, a shifted one seldom.
func (v *view) whole(first, last int) bool {
	if edgeOf(v.lines, first) != "" || strings.TrimSpace(v.lines[last-1]) == "" {
		return false
	}
	depth := 0
	for _, l := range v.masked[first-1 : last] {
		for i := range len(l) {
			switch l[i] {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				depth--
				if depth < 0 {
					return false
				}
			}
		}
	}
	return depth == 0
}

// ofProseRE is a sentence that cites a comment for what it says.
var ofProseRE = regexp.MustCompile(`(?i)\b(?:comments?|commented|docs?|documents|documented|documentation|says|said|notes?|todo|fixme|remarks?|explains?|describes?|states?|jsdoc|wording|reads|quotes?|calls it|header|licen[cs]e|reason|why)\b`)
