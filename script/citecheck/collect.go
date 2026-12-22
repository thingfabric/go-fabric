// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// A citation is one `<path>.ts:<line>[-<line>]` found in a Go file, with
// the names of its sentence that belong to it.
type citation struct {
	// File is the Go file, slash-separated and relative to the module
	// root; Line the Go line on which the citation's line number stands
	// (the file name stands there too: a path breaks across comment lines
	// after a '/' only).
	File string
	Line int
	// Text is the citation as written ("DescriptorServer.ts:227-254").
	Text string
	// Path is the cited path as written, without the line part — for a
	// citation by an alias ([citeAliases]) the path the alias stands for.
	Path string
	// Alias is the abbreviation the citation names its file by ("DAV"),
	// empty for a citation that names the path.
	Alias string
	// Lo and Hi are the cited lines (Hi == Lo for a single line).
	Lo, Hi int
	// Sha is the commit the citation is checked at, set by run; empty for
	// the pin. Shas are every `at <sha>` of the sentence, nearest to the
	// citation first: run keeps the first that is a matter.js commit,
	// since a sentence may name a chip commit too.
	Sha  string
	Shas []string
	// Server is set when the sentence names matterjs-server: the
	// citation is then checked against MATTERJS_SERVER_DIR at the
	// sentence's `at <sha>`, never against matter.js (brief M9-module §1).
	Server bool
	// Bare is set for a bare line part (":441-443") that the sentence
	// binds to the .ts file it names last before it without a line part
	// ("<file> at <sha>: :441-443, :481-488"): Path is that file's, Text
	// the part as written. It is checked like any citation but counted on its own and
	// kept out of drift.json, the hard errors and the off-pin ratchet
	// (R2-P6-test-3202, decision 123: printed, not ratcheted).
	Bare bool
	// Chip is set for a connectedhomeip citation checked at the harness
	// commit (chipcheck.go): its drift row names that tree.
	Chip bool
	// Idents are the names of the sentence nearer to this citation than
	// to any other reference of the sentence, nearest first; the stems of
	// the files the sentence cites are not among them. Attached are those
	// of them the sentence ties to the citation by its parentheses: in the
	// citation's own group, just before it ("Foo.bar (Foo.ts:<n>)"), or
	// just after it ("Foo.ts:<n> (`bar`)").
	Idents   []string
	Attached []string
}

// citeRE matches a cited TypeScript path and its line or line range.
var citeRE = regexp.MustCompile(`((?:[A-Za-z0-9_.@-]+/)*[A-Za-z0-9_.@-]*[A-Za-z0-9_@-]\.ts):(\d+)(?:[-–](\d+))?`)

// citeAliases are the abbreviations the Go code cites a matter.js file by,
// with the path each stands for: `<alias>:<line>[-<line>]` is a citation
// of that file, checked like one written with the path — at the pin, or at
// the commit its sentence names. An alias is defined where it is used: the
// package doc of controller/attestation binds DAV to
// DeviceAttestationValidator.ts (review II, phase 6b, the wave-4 boundary
// read).
var citeAliases = map[string]string{
	"DAV": "packages/protocol/src/certificate/DeviceAttestationValidator.ts",
}

// aliasRE matches an alias citation; its groups are those of citeRE (the
// alias, the line, the end of the range), so the two are read alike.
var aliasRE = regexp.MustCompile(`\b(` + strings.Join(slices.Sorted(maps.Keys(citeAliases)), "|") + `):(\d+)(?:[-–](\d+))?`)

// citeMatches returns the citations of text, those by path and those by an
// alias, in text order.
func citeMatches(text string) [][]int {
	out := citeRE.FindAllStringSubmatchIndex(text, -1)
	if aliases := aliasRE.FindAllStringSubmatchIndex(text, -1); len(aliases) > 0 {
		out = append(out, aliases...)
		sort.Slice(out, func(a, b int) bool { return out[a][0] < out[b][0] })
	}
	return out
}

// The other references a sentence may carry: a bare line part (":108-112",
// whose file the reader takes from the context, so it is not checked) and
// a citation of a file in another language ("foo.go:12"). Neither is
// checked, but each takes the names nearest to it, so a name given for
// one of them is not read as the matter.js citation's.
var (
	bareLineRE  = regexp.MustCompile(`(?:^|[\s(,;])(:\d+(?:[-–]\d+)?)\b`)
	otherCiteRE = regexp.MustCompile(`[A-Za-z0-9_-]\.(?:go|cpp|h|py|yaml|json|md|js|mts):\d+(?:[-–]\d+)?`)
)

// The references a sentence names without a line part. tsPathRE is a .ts
// path as citeRE spells it; a match followed by ":<digit>" is a citation
// and one followed by a word byte (".tsx") no path, so the caller drops
// both. otherFileRE is a file of another language named without a line
// (a chip source, a Go file): a bare part after it is that file's, not a
// .ts file's. A ".js" name is not among them: "matter.js"
// names the project far more often than a file.
var (
	tsPathRE    = regexp.MustCompile(`(?:[A-Za-z0-9_.@-]+/)*[A-Za-z0-9_.@-]*[A-Za-z0-9_@-]\.ts`)
	otherFileRE = regexp.MustCompile(`[A-Za-z0-9_-]\.(?:go|cpp|h|hpp|cc|py|yaml|xml|zap|json|md|mts)\b`)
)

// The chip citations the summary counts (decision 123): a file of a chip
// language, with or without a line part, bound to connectedhomeip per Go
// file (certification wave F1): a Go file with a sentence that names chip
// or connectedhomeip beside such a file binds every such file its prose
// names (a comment or a string literal), whatever its own sentence says.
// The forms are the cite unit's (review II, phase 6b).
var (
	chipWordRE = regexp.MustCompile(`(?i)\b(chip|connectedhomeip)\b`)
	chipFileRE = regexp.MustCompile(`(?:[A-Za-z0-9_.@-]+/)*[A-Za-z0-9_@-]+\.(?:cpp|h|hpp|cc|c|mm|py|yaml|gni|gn|zapt|zap|xml|java|kt|sh|txt|json|matter|ipp)(?::\d+(?:[-–]\d+)?)?`)
)

// serverName routes a citation to the second tree: a sentence that names
// it cites matterjs-server (github.com/matter-js/matterjs-server), whose
// packages/ layout a matter.js path could otherwise collide with.
const serverName = "matterjs-server"

// shaRE matches the forms in which a sentence names a commit: `at <sha>`
// (or `at` before a backticked sha), a sha opening a parenthesis
// ("(0ceb202d, packages/…)"), "matter.js <sha>" (R2-P6-test-3202 (b)), a
// sha closing a parenthesis after a comma or semicolon ("(packages/…/,
// 0ceb202d)"), "pin <sha>" and "HEAD <sha>" (Fable's wave-4 read, F3). Each
// alternative has one group, the sha.
var shaRE = regexp.MustCompile("\\bat\\s+`?([0-9a-f]{7,40})`?(?:[^0-9A-Za-z]|$)" +
	"|\\(`?([0-9a-f]{7,40})`?[,;)]" +
	"|\\bmatter\\.js\\s+`?([0-9a-f]{7,40})`?(?:[^0-9A-Za-z]|$)" +
	"|[,;]\\s*`?([0-9a-f]{7,40})`?\\)" +
	"|\\bpin\\s+`?([0-9a-f]{7,40})`?(?:[^0-9A-Za-z]|$)" +
	"|\\bHEAD\\s+`?([0-9a-f]{7,40})`?(?:[^0-9A-Za-z]|$)")

// shaSpans returns the span of the sha of every shaRE match in text. Every
// form but `at <sha>` takes a sha only when it has a letter: those forms
// frame plain numbers too ("(1000000)", ", 1000000)", "pin 12345678"), and
// git would resolve a number that happens to abbreviate a commit. A sha of
// digits only is still read in the `at <sha>` form.
func shaSpans(text string) [][2]int {
	var out [][2]int
	for _, m := range shaRE.FindAllStringSubmatchIndex(text, -1) {
		for g := 1; g < len(m)/2; g++ {
			if m[2*g] < 0 {
				continue
			}
			if g > 1 && strings.Trim(text[m[2*g]:m[2*g+1]], "0123456789") == "" {
				break
			}
			out = append(out, [2]int{m[2*g], m[2*g+1]})
			break
		}
	}
	return out
}

// mention is a reference the summary counts but the checker does not
// check line by line: a .ts path named without a line, a bare line part
// bound to no .ts file, or a chip citation (decision 123).
type mention struct {
	File string
	Line int
	Kind string
	Text string
	// Shas are the sentence's commits, nearest first, as a citation's.
	Shas   []string
	Server bool
	// ByFile is set on a chip citation whose own sentence names neither
	// chip nor connectedhomeip: the file binds it (chipMentions), and
	// collect drops it when it names a file of this repository.
	ByFile bool
	// A chip citation's path as written without its line part, the lines
	// it cites (HasLine false when it cites none) and the names of its
	// sentence nearer to it than to any other reference, nearest first,
	// as a citation's Idents: what the chip check reads (chipcheck.go).
	Path    string
	HasLine bool
	Lo, Hi  int
	Idents  []string
	// Defines is the file a chip citation says it stands for: the path
	// after the dash of "Cluster — src/…/EnergyEvseCluster", both
	// with their extension.
	Defines string
	// Repo is set on a chip citation that names a file of this repository
	// too: it is chip's only when chip's tree has it.
	Repo bool
}

// Mention kinds.
const (
	mentionFileOnly = "file-only"
	mentionBare     = "bare"
	mentionChip     = "chip"
)

// Identifier forms the drift check reads in a sentence: a `#name`, a
// backticked name, and a CamelCase word (upper with two humps or more, or
// lower with one or more).
var (
	hashIdentRE  = regexp.MustCompile(`#[A-Za-z_$][A-Za-z0-9_$]*`)
	tickRE       = regexp.MustCompile("`([^`\n]+)`")
	tickIdentRE  = regexp.MustCompile(`^#?[A-Za-z_$][A-Za-z0-9_$]*(?:\.#?[A-Za-z_$][A-Za-z0-9_$]*)*(?:\(\))?$`)
	camelIdentRE = regexp.MustCompile(`\b(?:[A-Z][a-z0-9]+(?:[A-Z][A-Za-z0-9]*)+|[a-z][a-z0-9]*[A-Z][A-Za-z0-9]*)\b`)
)

// segment is a run of text a sentence cannot cross: one paragraph of
// consecutive full-line comments, or one line of anything else. lines[i]
// is the Go line of text byte i,
// offs[i] the offset of byte i in the file, -1 for a separator the join
// put in.
type segment struct {
	text  string
	lines []int
	offs  []int
	code  bool // a line of code: a citation's sentence is its string literal
	// part is set on a line of code whose string literal goes on in the
	// line before or after it: its sentence may be cut.
	part bool
}

// noOffset is the offset of a text whose place in its file nobody asks for.
const noOffset = -1 << 30

func (s *segment) add(text string, line, off int, sep string) {
	s.text += sep + text
	for i := range len(sep) + len(text) { // bytes, not runes
		s.lines = append(s.lines, line)
		if i < len(sep) {
			s.offs = append(s.offs, -1)
			continue
		}
		s.offs = append(s.offs, off+i-len(sep))
	}
}

// lineStartRE is a comment line opening with a citation's line part.
var lineStartRE = regexp.MustCompile(`^:\d`)

// segments cuts a Go file into [segment]s. A full-line `//` comment
// continues the paragraph of the comment line before it; an empty comment
// line or any other line ends it. Every other line is a segment of its
// own, so string literals and trailing comments are read too. A path the
// comment broke after a '/', or between ".ts" and its ":<line>", is
// rejoined without a space.
func segments(src string) []segment {
	var out []segment
	var cur *segment
	flush := func() {
		if cur != nil && strings.TrimSpace(cur.text) != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	next := 0
	rows := strings.Split(src, "\n")
	for i, raw := range rows {
		line, at := i+1, next
		next += len(raw) + 1
		trimmed := strings.TrimSpace(raw)
		if !strings.HasPrefix(trimmed, "//") {
			flush()
			out = append(out, segment{code: true, part: i > 0 && literalGoesOn(rows[i-1], raw) || i+1 < len(rows) && literalGoesOn(raw, rows[i+1])})
			out[len(out)-1].add(raw, line, at, "")
			continue
		}
		body := strings.TrimSpace(strings.TrimPrefix(trimmed, "//"))
		if body == "" {
			flush()
			continue
		}
		at += strings.Index(raw, "//") + 2
		at += strings.Index(src[at:], body)
		if cur == nil {
			cur = &segment{}
			cur.add(body, line, at, "")
			continue
		}
		sep := " "
		if strings.HasSuffix(cur.text, "/") || strings.HasSuffix(cur.text, ".ts") && lineStartRE.MatchString(body) {
			sep = ""
		}
		cur.add(body, line, at, sep)
	}
	flush()
	return out
}

// literalGoesOn reports whether a string literal at the end of the line a
// may go on in the line b: concatenated, or the next string of a list.
func literalGoesOn(a, b string) bool {
	a, b = strings.TrimRight(a, " \t"), strings.TrimLeft(b, " \t")
	return strings.HasSuffix(a, `" +`) || strings.HasSuffix(a, "` +") ||
		strings.HasSuffix(a, `",`) && strings.HasPrefix(b, `"`)
}

// sentenceBounds returns the sentence of text around [lo, hi): it ends at
// a '.', '!' or '?' followed by white space (not after "e.g", "i.e", "cf",
// "vs", "etc") or at the end of the segment.
func sentenceBounds(text string, lo, hi int) (start, end int) {
	isEnd := func(i int) bool { // text[i] is a terminator followed by space
		if i+1 >= len(text) || !strings.ContainsRune(".!?", rune(text[i])) {
			return false
		}
		if text[i+1] != ' ' && text[i+1] != '\t' {
			return false
		}
		head := text[:i]
		for _, abbr := range []string{"e.g", "i.e", "cf", "vs", "etc"} {
			if strings.HasSuffix(head, abbr) && (len(head) == len(abbr) || !isWordByte(head[len(head)-len(abbr)-1])) {
				return false
			}
		}
		return true
	}
	start = 0
	for i := lo - 1; i >= 0; i-- {
		if isEnd(i) {
			start = i + 1
			break
		}
	}
	end = len(text)
	for i := hi; i < len(text); i++ {
		if isEnd(i) {
			end = i + 1
			break
		}
	}
	return start, end
}

func isWordByte(b byte) bool {
	return b == '_' || b == '$' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// nameHit is a name the sentence gives, at [pos, end).
type nameHit struct {
	name     string
	pos, end int
}

// names returns the names text gives — `#name`s, backticked names (a
// dotted one by its last segment), CamelCase words — leaving out the
// spans in blank (the citations, so a file name is not read as a name).
func names(text string, blank [][2]int) []nameHit {
	b := []byte(text)
	for _, sp := range blank {
		for i := sp[0]; i < sp[1]; i++ {
			b[i] = ' '
		}
	}
	text = string(b)
	var hits []nameHit
	for _, m := range hashIdentRE.FindAllStringIndex(text, -1) {
		hits = append(hits, nameHit{text[m[0]:m[1]], m[0], m[1]})
	}
	for _, m := range tickRE.FindAllStringSubmatchIndex(text, -1) {
		inner := strings.TrimSpace(text[m[2]:m[3]])
		if !tickIdentRE.MatchString(inner) {
			continue
		}
		inner = strings.TrimSuffix(inner, "()")
		if dot := strings.LastIndexByte(inner, '.'); dot >= 0 {
			inner = inner[dot+1:]
		}
		if len(strings.TrimPrefix(inner, "#")) >= 3 {
			hits = append(hits, nameHit{inner, m[2], m[3]})
		}
	}
	for _, m := range camelIdentRE.FindAllStringIndex(text, -1) {
		if m[0] > 0 && text[m[0]-1] == '#' {
			continue // read as a #name above
		}
		hits = append(hits, nameHit{text[m[0]:m[1]], m[0], m[1]})
	}
	return hits
}

// gap is the distance between two spans; 0 when they overlap.
func gap(a0, a1, b0, b1 int) int {
	switch {
	case a1 <= b0:
		return b0 - a1
	case b1 <= a0:
		return a0 - b1
	}
	return 0
}

// span is one reference of a sentence before its names are assigned; only
// a spanCite one is emitted as a citation, every kind takes the names
// nearest to it.
type span struct {
	start, end int // in the sentence
	kind       int
	unbound    bool // a bare part after a .ts citation or after no file
	c          citation
}

// collectFile returns the citations in one Go file's source and the
// references the summary counts beside them.
func collectFile(file, src string) ([]citation, []mention) {
	var out []citation
	var ments, unkeyed []mention
	for _, seg := range segments(src) {
		matches := citeMatches(seg.text)
		paths := filesWithoutLine(seg.text)
		// The sentences hold a citation or a .ts file named without a line.
		anchors := make([][2]int, 0, len(matches)+len(paths))
		for _, m := range matches {
			anchors = append(anchors, [2]int{m[0], m[1]})
		}
		anchors = append(anchors, paths...)
		sort.Slice(anchors, func(a, b int) bool { return anchors[a][0] < anchors[b][0] })
		for i := 0; i < len(anchors); {
			s, e := sentenceAt(seg, anchors[i][0], anchors[i][1])
			j := i
			for j < len(anchors) && anchors[j][0] < e {
				j++
			}
			var ms [][]int
			for _, m := range matches {
				if m[0] >= anchors[i][0] && m[0] < e {
					ms = append(ms, m)
				}
			}
			var ps [][2]int
			for _, p := range paths {
				if p[0] >= anchors[i][0] && p[0] < e {
					ps = append(ps, p)
				}
			}
			c, m := collectSentence(file, seg, s, e, ms, ps)
			out = append(out, c...)
			ments = append(ments, m...)
			i = j
		}
		chip, byFile := chipMentions(file, seg)
		ments = append(ments, chip...)
		unkeyed = append(unkeyed, byFile...)
	}
	if anyChip(ments) {
		ments = append(ments, unkeyed...)
	}
	return out, ments
}

// anyChip reports whether ments holds a chip citation its own sentence
// binds: the evidence that the Go file cites connectedhomeip.
func anyChip(ments []mention) bool {
	for i := range ments {
		if ments[i].Kind == mentionChip && !ments[i].ByFile {
			return true
		}
	}
	return false
}

// sentenceAt is the sentence of seg around [lo, hi): on a line of code the
// string literal that holds it, else the sentence of the text.
func sentenceAt(seg segment, lo, hi int) (start, end int) {
	s, e := sentenceBounds(seg.text, lo, hi)
	if seg.code {
		if ls, le, ok := literalBounds(seg.text, lo, hi); ok {
			s, e = ls, le
		}
	}
	return s, e
}

// filesWithoutLine returns the spans of the .ts paths text names without
// a line part.
func filesWithoutLine(text string) [][2]int {
	var out [][2]int
	for _, m := range tsPathRE.FindAllStringIndex(text, -1) {
		after := text[m[1]:]
		if after != "" && isWordByte(after[0]) {
			continue // ".tsx", or the path runs on
		}
		if len(after) > 1 && after[0] == ':' && after[1] >= '0' && after[1] <= '9' {
			continue // a citation
		}
		out = append(out, [2]int{m[0], m[1]})
	}
	return out
}

// chipMentions returns the chip citations of seg: a file of a chip
// language, with or without a line part. bound are those in a sentence that
// names chip or connectedhomeip; byFile those in a sentence that names
// neither, which the Go file binds when it has a bound one (collectFile).
// A file named on a line of code outside a string literal is no citation
// of the prose, and a sentence naming matterjs-server cites that tree:
// neither is bound by the file.
func chipMentions(file string, seg segment) (bound, byFile []mention) {
	type hit struct{ lo, hi, s, e int }
	var hits []hit
	for _, m := range chipFileRE.FindAllStringIndex(seg.text, -1) {
		if m[0] > 0 && (isWordByte(seg.text[m[0]-1]) || seg.text[m[0]-1] == '.') {
			continue
		}
		if m[1] < len(seg.text) && isWordByte(seg.text[m[1]]) {
			continue // a name such as "Server.commitAll", not a file
		}
		if m[0] > 0 && seg.text[m[0]-1] == '/' && (m[0] == 1 || !isWordByte(seg.text[m[0]-2]) && seg.text[m[0]-2] != '/') {
			continue // an absolute path: a file of the harness image, not of the tree
		}
		s, e := sentenceAt(seg, m[0], m[1])
		hits = append(hits, hit{m[0], m[1], s, e})
	}
	// The hits of one sentence stand together: matches and sentences run
	// in text order.
	for i := 0; i < len(hits); {
		j := i + 1
		for j < len(hits) && hits[j].s == hits[i].s && hits[j].e == hits[i].e {
			j++
		}
		s, e := hits[i].s, hits[i].e
		sentence := seg.text[s:e]
		if strings.Contains(sentence, serverName) {
			i = j
			continue
		}
		spans := make([][2]int, 0, j-i)
		for _, h := range hits[i:j] {
			spans = append(spans, [2]int{h.lo - s, h.hi - s})
		}
		keyed := chipWordRE.MatchString(blankSpans(sentence, spans))
		idents := chipIdents(sentence, spans)
		for k, h := range hits[i:j] {
			if !keyed && seg.code {
				if _, _, ok := literalBounds(seg.text, h.lo, h.hi); !ok {
					continue
				}
			}
			text := seg.text[h.lo:h.hi]
			ment := mention{
				File: file, Line: seg.lines[h.hi-1], Kind: mentionChip, Text: text,
				Shas: nearestShas(sentence, h.lo-s, h.hi-s), Path: text, Idents: idents[k],
			}
			if lp := lineSuffixRE.FindString(text); lp != "" {
				ment.Path = strings.TrimSuffix(text, lp)
				ment.Lo, ment.Hi = lineRange(lp[1:])
				ment.HasLine = true
			}
			if next := i + k + 1; next < j && !ment.HasLine && strings.TrimSpace(seg.text[h.hi:hits[next].lo]) == "—" {
				ment.Defines = lineSuffixRE.ReplaceAllString(seg.text[hits[next].lo:hits[next].hi], "")
			}
			if keyed {
				bound = append(bound, ment)
				continue
			}
			ment.ByFile = true
			byFile = append(byFile, ment)
		}
		i = j
	}
	return bound, byFile
}

// blankSpans returns text with spans replaced by spaces: a chip word inside
// a file's own name ("chip-cases.golden.json") names no tree.
func blankSpans(text string, spans [][2]int) string {
	b := []byte(text)
	for _, sp := range spans {
		for k := sp[0]; k < sp[1]; k++ {
			b[k] = ' '
		}
	}
	return string(b)
}

// chipIdents gives each chip file of sentence (spans) the names nearer to
// it than to any other reference of the sentence — its other chip files,
// its .ts citations, its bare line parts — nearest first, without the
// stems of the chip files it names: the names a chip citation's drift
// check reads, assigned as a .ts citation's are (assignNames).
func chipIdents(sentence string, chip [][2]int) [][]string {
	all := make([]span, 0, len(chip))
	stems := map[string]bool{}
	for _, c := range chip {
		all = append(all, span{start: c[0], end: c[1], kind: spanCite})
		base := path.Base(lineSuffixRE.ReplaceAllString(sentence[c[0]:c[1]], ""))
		stems[strings.TrimSuffix(base, path.Ext(base))] = true
	}
	for _, m := range citeMatches(sentence) {
		all = append(all, span{start: m[0], end: m[1], kind: spanOther})
	}
	for _, m := range bareLineRE.FindAllStringSubmatchIndex(sentence, -1) {
		all = append(all, span{start: m[2], end: m[3], kind: spanBare})
	}
	own := assignNames(sentence, all, stems)
	out := make([][]string, len(chip))
	for k := range chip {
		sort.SliceStable(own[k], func(a, b int) bool { return own[k][a].dist < own[k][b].dist })
		seen := map[string]bool{}
		for _, o := range own[k] {
			if !seen[o.name] {
				seen[o.name] = true
				out[k] = append(out[k], o.name)
			}
		}
	}
	return out
}

// nearestShas returns the commits sentence names, nearest to [lo, hi)
// first.
func nearestShas(sentence string, lo, hi int) []string {
	spans := shaSpans(sentence)
	sort.SliceStable(spans, func(a, b int) bool {
		return gap(spans[a][0], spans[a][1], lo, hi) < gap(spans[b][0], spans[b][1], lo, hi)
	})
	out := make([]string, 0, len(spans))
	for _, sp := range spans {
		out = append(out, sentence[sp[0]:sp[1]])
	}
	return out
}

// literalBounds returns the inside of the Go string literal of the code
// line text that holds [lo, hi), if one does: on a line of code the
// sentence of a citation in a message is that message, not the code
// around it.
func literalBounds(text string, lo, hi int) (start, end int, ok bool) {
	for i := 0; i < len(text); i++ {
		q := text[i]
		if q != '"' && q != '`' {
			continue
		}
		j := i + 1
		for j < len(text) && text[j] != q {
			if q == '"' && text[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(text) {
			return 0, 0, false
		}
		if i < lo && hi <= j {
			return i + 1, j, true
		}
		i = j
	}
	return 0, 0, false
}

// parenGroups returns, for every byte of text, the index of the '(' of the
// innermost parenthesis group around it (-1 outside any), and for each
// group the '(' of the group around it (-1 for none).
func parenGroups(text string) (inner []int, parent map[int]int) {
	inner = make([]int, len(text))
	parent = map[int]int{}
	stack := []int{}
	for i := range len(text) {
		top := -1
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch text[i] {
		case '(':
			inner[i] = top
			parent[i] = top
			stack = append(stack, i)
		case ')':
			inner[i] = top
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			inner[i] = top
		}
	}
	return inner, parent
}

// attached reports whether the name at [n0, n1) is tied to the citation
// at [c0, c1) by the parentheses of text (see [citation.Attached]).
func attached(text string, inner []int, parent map[int]int, n0, n1, c0, c1 int) bool {
	gc, gn := inner[c0], inner[n0]
	switch {
	case gc >= 0 && gc == gn:
		return true
	case gc >= 0 && n1 <= gc && gn == parent[gc] && strings.Trim(text[n1:gc], " `") == "":
		return true
	case gn >= 0 && c1 <= gn && gc == parent[gn] && strings.Trim(text[c1:gn], " `:,") == "":
		return true
	}
	return false
}

// Span kinds of a sentence.
const (
	spanCite  = iota // a citation: emitted
	spanBare         // a bare line part
	spanPath         // a .ts file named without a line
	spanOther        // another language's citation or file
)

// collectSentence builds the citations of the sentence text[s:e], whose
// citations are matches and whose .ts files named without a line are
// paths: each with the names nearer to it than to any other reference of
// the sentence. A bare line part whose nearest reference before it is
// such a file is bound to it ([citation.Bare]); the other bare parts and
// the files are returned as mentions.
func collectSentence(file string, seg segment, s, e int, matches [][]int, paths [][2]int) ([]citation, []mention) {
	sentence := seg.text[s:e]
	spans := make([]span, 0, len(matches)+len(paths))
	stems := map[string]bool{}
	for _, m := range matches {
		lo, _ := strconv.Atoi(seg.text[m[4]:m[5]])
		hi := lo
		if m[6] >= 0 {
			hi, _ = strconv.Atoi(seg.text[m[6]:m[7]])
		}
		p, alias := seg.text[m[2]:m[3]], ""
		if full, ok := citeAliases[p]; ok {
			p, alias = full, p
		}
		stems[strings.TrimSuffix(path.Base(p), ".ts")] = true
		spans = append(spans, span{start: m[0] - s, end: m[1] - s, c: citation{
			File: file, Line: seg.lines[m[1]-1], Text: seg.text[m[0]:m[1]], Path: p, Alias: alias, Lo: lo, Hi: hi,
		}})
	}
	for _, p := range paths {
		text := seg.text[p[0]:p[1]]
		stems[strings.TrimSuffix(path.Base(text), ".ts")] = true
		spans = append(spans, span{start: p[0] - s, end: p[1] - s, kind: spanPath, c: citation{
			File: file, Line: seg.lines[p[1]-1], Text: text, Path: text,
		}})
	}
	for _, m := range bareLineRE.FindAllStringSubmatchIndex(sentence, -1) {
		spans = append(spans, span{start: m[2], end: m[3], kind: spanBare})
	}
	for _, m := range otherCiteRE.FindAllStringIndex(sentence, -1) {
		spans = append(spans, span{start: m[0], end: m[1], kind: spanOther})
	}
	bindBareParts(file, seg, s, sentence, spans)
	own := assignNames(sentence, spans, stems)
	server := strings.Contains(sentence, serverName)
	out := make([]citation, 0, len(spans))
	at := make([]int, 0, len(spans)) // each citation's place in the sentence
	var ments []mention
	for k := range spans {
		sp := &spans[k]
		shas := nearestShas(sentence, sp.start, sp.end)
		switch {
		case sp.kind == spanPath:
			ments = append(ments, mention{File: file, Line: sp.c.Line, Kind: mentionFileOnly, Text: sp.c.Text, Shas: shas, Server: server})
			continue
		case sp.kind == spanBare && sp.unbound:
			ments = append(ments, mention{File: file, Line: seg.lines[s+sp.end-1], Kind: mentionBare, Text: sentence[sp.start:sp.end], Shas: shas, Server: server})
			continue
		case sp.kind != spanCite:
			continue
		}
		c := sp.c
		sort.SliceStable(own[k], func(a, b int) bool { return own[k][a].dist < own[k][b].dist })
		seen := map[string]bool{}
		for _, o := range own[k] {
			if !seen[o.name] {
				seen[o.name] = true
				c.Idents = append(c.Idents, o.name)
			}
			if o.attached && !slices.Contains(c.Attached, o.name) {
				c.Attached = append(c.Attached, o.name)
			}
		}
		c.Shas = shas
		c.Server = server
		out = append(out, c)
		at = append(at, sp.start)
	}
	order := make([]int, len(out))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := order[a], order[b]
		if out[x].Line != out[y].Line {
			return out[x].Line < out[y].Line
		}
		return at[x] < at[y]
	})
	sorted := make([]citation, len(out))
	for i, k := range order {
		sorted[i] = out[k]
	}
	return sorted, ments
}

// owned is a name of a sentence assigned to one of its spans.
type owned struct {
	name     string
	dist     int
	attached bool
}

// assignNames gives every name of sentence to the span nearest it, leaving
// out the stems of the files the sentence cites: own[k] are span k's.
func assignNames(sentence string, spans []span, stems map[string]bool) [][]owned {
	blank := make([][2]int, 0, len(spans))
	for i := range spans {
		blank = append(blank, [2]int{spans[i].start, spans[i].end})
	}
	inner, parent := parenGroups(sentence)
	own := make([][]owned, len(spans))
	for _, h := range names(sentence, blank) {
		if stems[h.name] {
			continue // a file the sentence cites, named as such
		}
		best, bestGap := -1, 0
		for k := range spans {
			if g := gap(h.pos, h.end, spans[k].start, spans[k].end); best < 0 || g < bestGap {
				best, bestGap = k, g
			}
		}
		if best < 0 {
			continue
		}
		sp := &spans[best]
		own[best] = append(own[best], owned{h.name, bestGap, attached(sentence, inner, parent, h.pos, h.end, sp.start, sp.end)})
	}
	return own
}

// bindBareParts binds each bare part of spans to the reference nearest
// before it in sentence (seg.text[s:]), when that is a .ts file named
// without a line or a part already bound: the part becomes a citation of
// that file ([citation.Bare]). Another language's file named without a line
// (no span of its own: it never took names) ends the run. A part after a
// .ts citation, or after no file at all, is marked unbound.
func bindBareParts(file string, seg segment, s int, sentence string, spans []span) {
	others := otherFileRE.FindAllStringIndex(sentence, -1)
	for k := range spans {
		b := &spans[k]
		if b.kind != spanBare {
			continue
		}
		prev, prevEnd := -1, -1
		for q := range spans {
			if sp := &spans[q]; sp.kind != spanBare && sp.end <= b.start && sp.end > prevEnd {
				prev, prevEnd = q, sp.end
			}
		}
		for _, o := range others {
			if o[1] <= b.start && o[1] > prevEnd {
				prev, prevEnd = -1, o[1]
			}
		}
		// A part after a part already bound continues its file.
		bindable := prev >= 0 && (spans[prev].kind == spanPath || spans[prev].c.Bare)
		if !bindable {
			if prev >= 0 && spans[prev].kind == spanCite || prevEnd < 0 {
				b.unbound = true // after a .ts citation, or after no file at all
			}
			continue
		}
		lo, hi := lineRange(sentence[b.start+1 : b.end])
		b.kind = spanCite
		b.c = citation{
			File: file, Line: seg.lines[s+b.end-1], Text: sentence[b.start:b.end],
			Path: spans[prev].c.Path, Lo: lo, Hi: hi, Bare: true,
		}
	}
}

// lineRange parses "12" or "12-14" (or an en dash).
func lineRange(part string) (lo, hi int) {
	a, b, ok := strings.Cut(strings.ReplaceAll(part, "–", "-"), "-")
	lo, _ = strconv.Atoi(a)
	hi = lo
	if ok {
		hi, _ = strconv.Atoi(b)
	}
	return lo, hi
}

// walk calls source for every Go file under root — skipping every directory
// whose name starts with "." (.git, .claude and its worktrees) and vendor —
// and returns every file it saw, slash-separated and relative to root.
func walk(root string, source func(file, src string) error) ([]string, error) {
	var seen []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		seen = append(seen, rel)
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := os.ReadFile(p) //nolint:gosec // G304: a file of the walked module
		if err != nil {
			return err
		}
		return source(rel, string(src))
	})
	return seen, err
}

// collect returns the citations and mentions of the Go files under root in
// file order.
func collect(root string) ([]citation, []mention, error) {
	var out []citation
	var ments []mention
	repo, err := walk(root, func(file, src string) error {
		c, m := collectFile(file, src)
		out = append(out, c...)
		ments = append(ments, m...)
		return nil
	})
	if err != nil {
		return out, ments, err
	}
	return out, dropRepoFiles(root, repo, ments), nil
}

// dropRepoFiles drops the chip citations the Go file binds (ByFile) that
// name a file of this repository: the path, without its line part, exists
// under root or under the citing file's directory, or is the tail of a
// path the walk saw. A file the sentence binds to chip by name stays,
// marked (Repo): the check drops it when chip's tree has none of the name.
func dropRepoFiles(root string, repo []string, ments []mention) []mention {
	out := ments[:0]
	for i := range ments {
		if m := &ments[i]; m.Kind == mentionChip && isRepoFile(root, repo, m.File, m.Text) {
			if m.ByFile {
				continue
			}
			m.Repo = true
		}
		out = append(out, ments[i])
	}
	return out
}

func isRepoFile(root string, repo []string, citing, text string) bool {
	p := strings.TrimPrefix(lineSuffixRE.ReplaceAllString(text, ""), "./")
	for _, cand := range []string{p, path.Join(path.Dir(citing), p)} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(cand))); err == nil {
			return true
		}
	}
	for _, f := range repo {
		if f == p || strings.HasSuffix(f, "/"+p) {
			return true
		}
	}
	return false
}

// lineSuffixRE is a chip citation's line part.
var lineSuffixRE = regexp.MustCompile(`:\d+(?:[-–]\d+)?$`)
