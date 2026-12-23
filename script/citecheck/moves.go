// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A commit label ("at <sha>") moves to the commit the module follows —
// matter.js's pin, connectedhomeip's harness commit — when every reference
// it stands for cites text that is the same there. What "the same" means is
// read from git's diff of the two commits, never from the numbers:
//
//   - The file is the one the reference resolves to at its own commit,
//     followed through a rename.
//   - No cited line is touched by the diff, and the smallest block around
//     them that stands once in the file at both commits is untouched too:
//     a lone closing brace proves nothing by itself.
//   - A file named without a line is the same when its content is.
//
// The label and the references it stands for move together or not at all:
// the reader applies one label to all of them. A sentence naming two
// commits of the same project compares them, and is never rewritten.

// verdict is what became of a reference's text at the commit followed.
type verdict string

const (
	verdictSame    verdict = "identical"     // same text, same lines, same path
	verdictShifted verdict = "shifted"       // same text at other lines or in a renamed file
	verdictChanged verdict = "changed"       // the diff touches the cited text, or nothing distinct stands around it
	verdictGone    verdict = "gone"          // no such file at the commit followed
	verdictUnread  verdict = "not decidable" // the reference does not resolve at its own commit
)

// hunk is one change of a zero-context diff: oldLen lines from oldLo became
// newLen lines from newLo. An empty side stands after its line.
type hunk struct{ oldLo, oldLen, newLo, newLen int }

// fileDiff is what a diff did to one file.
type fileDiff struct {
	newPath string // empty when the file is gone
	hunks   []hunk
}

// treePair is one project's tree at a citation's commit and at the commit
// followed, with the diff between them.
type treePair struct {
	from, to *gitTree
	changed  map[string]*fileDiff // by path at from; a missing path is unchanged
}

func newTreePair(repo *gitRepo, from, to *gitTree) (*treePair, error) {
	out, err := repo.git("-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "-U0", "-M", from.sha, to.sha)
	if err != nil {
		return nil, err
	}
	changed, err := parseDiff(out)
	if err != nil {
		return nil, err
	}
	return &treePair{from: from, to: to, changed: changed}, nil
}

var hunkRE = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseDiff reads a zero-context git diff into its files. The body lines of
// a hunk are skipped by their number, so a removed line that looks like a
// header is none.
func parseDiff(out []byte) (map[string]*fileDiff, error) {
	files := map[string]*fileDiff{}
	var cur *fileDiff
	skip := 0
	num := func(b []byte) int {
		if b == nil {
			return 1
		}
		n, _ := strconv.Atoi(string(b))
		return n
	}
	for line := range bytes.Lines(out) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		if skip > 0 && !bytes.HasPrefix(line, []byte(`\`)) {
			skip--
			continue
		}
		text := string(line)
		switch {
		case strings.HasPrefix(text, "diff --git a/"):
			// An unrenamed file has the same path twice; a rename is
			// read from its own header lines below.
			rest := strings.TrimPrefix(text, "diff --git a/")
			old, _, ok := strings.Cut(rest, " b/")
			if !ok {
				return nil, fmt.Errorf("diff header %q", text)
			}
			cur = &fileDiff{newPath: old}
			files[old] = cur
		case strings.HasPrefix(text, "rename to "):
			cur.newPath = strings.TrimPrefix(text, "rename to ")
		case strings.HasPrefix(text, "deleted file mode"):
			cur.newPath = ""
		case strings.HasPrefix(text, "@@ "):
			m := hunkRE.FindSubmatch(line)
			if m == nil || cur == nil {
				return nil, fmt.Errorf("diff hunk %q", text)
			}
			h := hunk{num(m[1]), num(m[2]), num(m[3]), num(m[4])}
			cur.hunks = append(cur.hunks, h)
			skip = h.oldLen + h.newLen
		}
	}
	return files, nil
}

// shift returns how far the lines lo..hi moved, and false when a hunk
// touches one of them or changes something between them.
func (d *fileDiff) shift(lo, hi int) (int, bool) {
	by := 0
	for _, h := range d.hunks {
		first, last := h.oldLo, h.oldLo+h.oldLen-1
		if h.oldLen == 0 { // inserted after oldLo
			if h.oldLo >= lo && h.oldLo < hi {
				return 0, false
			}
			first = h.oldLo + 1
			last = h.oldLo
		}
		switch {
		case last < lo:
			by += h.newLen - h.oldLen
		case first > hi:
			return by, true
		default:
			return 0, false
		}
	}
	return by, true
}

// followed is where a cited range stands at the commit followed.
type followed struct {
	verdict verdict
	from    string // the file at the citation's own commit
	path    string // the file at the commit followed; empty when gone
	lo, hi  int
	// near are the lines of path the first and last cited line stand at,
	// where one of them was not touched: a reader's starting point.
	near []int
}

// follow finds lines lo..hi of the file p of the tree from in the tree to;
// lo 0 asks for the whole file.
func (t *treePair) follow(p string, lo, hi int) (followed, error) {
	d := t.changed[p]
	f := followed{from: p, path: p, lo: lo, hi: hi, verdict: verdictSame}
	if d == nil {
		return f, nil
	}
	f.path = d.newPath
	if d.newPath == "" {
		f.verdict = verdictGone
		return f, nil
	}
	if d.newPath != p {
		f.verdict = verdictShifted
	}
	if lo == 0 {
		if len(d.hunks) > 0 {
			f.verdict = verdictChanged
		}
		return f, nil
	}
	before, err := t.from.content(p)
	if err != nil {
		return f, err
	}
	after, err := t.to.content(d.newPath)
	if err != nil {
		return f, err
	}
	by, ok := d.shift(lo, hi)
	if ok {
		ok = d.anchored(before, after, lo, hi)
	}
	if !ok {
		f.verdict = verdictChanged
		for _, l := range []int{lo, hi} {
			if by, ok := d.shift(l, l); ok && !slices.Contains(f.near, l+by) {
				f.near = append(f.near, l+by)
			}
		}
		return f, nil
	}
	if by != 0 {
		f.verdict = verdictShifted
	}
	f.lo, f.hi = lo+by, hi+by
	return f, nil
}

// anchorReach is how many lines either side the block around a citation may
// grow until it stands once.
const anchorReach = 12

// anchored reports whether the smallest block around lines lo..hi that
// stands once in before is untouched by the diff and stands once in after.
func (d *fileDiff) anchored(before, after []string, lo, hi int) bool {
	for k := 0; k <= anchorReach; k++ {
		a, b := max(1, lo-k), min(len(before), hi+k)
		if _, ok := d.shift(a, b); !ok {
			return false
		}
		block := before[a-1 : b]
		if strings.TrimSpace(strings.Join(block, "")) == "" {
			continue
		}
		if standsOnce(before, block) && standsOnce(after, block) {
			return true
		}
		if a == 1 && b == len(before) {
			return false
		}
	}
	return false
}

func standsOnce(lines, block []string) bool {
	n := 0
	for i := 0; i+len(block) <= len(lines); i++ {
		if lines[i] == block[0] && slices.Equal(lines[i:i+len(block)], block) {
			n++
		}
		if n > 1 {
			return false
		}
	}
	return n == 1
}

// project is one of the trees a label may name.
type project struct {
	name string
	repo *gitRepo
	to   *gitTree
	// label is how the commit followed is written, short.
	label string
	pairs map[string]*treePair
	index map[string]*chipIndex
	names *chipNames        // chip only
	found map[string]string // resolved paths by commit and path
	// before are the commits followed before this one, newest first.
	before []string
}

func newProject(name string, repo *gitRepo, sha string, digits int) (*project, error) {
	to, err := repo.at(sha)
	if err != nil {
		return nil, err
	}
	return &project{name: name, repo: repo, to: to, label: to.sha[:digits], pairs: map[string]*treePair{}, index: map[string]*chipIndex{}, found: map[string]string{}}, nil
}

// pair returns the trees for a label, nil when sha is no commit of the
// project.
func (p *project) pair(sha string) (*treePair, error) {
	full, _ := p.repo.commit(sha)
	if full == "" {
		return nil, nil //nolint:nilnil // another project's commit is an answer, not a failure
	}
	if t, ok := p.pairs[full]; ok {
		return t, nil
	}
	from, err := p.repo.at(full)
	if err != nil {
		return nil, err
	}
	t, err := newTreePair(p.repo, from, p.to)
	if err != nil {
		return nil, err
	}
	p.pairs[full] = t
	return t, nil
}

// resolve finds the file cited in the Go file goFile at t, "" for none.
func (p *project) resolve(t *gitTree, goFile, cited string) string {
	if p.names == nil {
		key := t.sha + ":" + cited
		resolved, ok := p.found[key]
		if !ok {
			resolved, _, _ = resolve(t, cited)
			p.found[key] = resolved
		}
		return resolved
	}
	ix := p.index[t.sha]
	if ix == nil {
		ix = newChipIndex(t)
		p.index[t.sha] = ix
	}
	resolved, _, _ := p.names.resolve(ix, goFile, cited)
	return resolved
}

// spell writes the path as cited for the file now at to: unchanged while it
// still resolves there, else as short as it was, and unique.
func (p *project) spell(goFile, cited, to string) string {
	if p.resolve(p.to, goFile, cited) == to {
		return cited
	}
	if !strings.Contains(cited, "/") && p.resolve(p.to, goFile, path.Base(to)) == to {
		return path.Base(to)
	}
	if fromRoot(normalise(cited)) || strings.HasPrefix(cited, "src/") {
		return to
	}
	return uniqueSuffix(p.to.files(), to)
}

// edit replaces Old at a byte offset of File.
type edit struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Off  int    `json:"offset"`
	Old  string `json:"old"`
	New  string `json:"new"`
}

// labelRef is one reference a label stands for.
type labelRef struct {
	Text      string   `json:"text"`
	Line      int      `json:"line"`
	At        string   `json:"at"` // the commit it was read at
	Verdict   verdict  `json:"verdict"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Lo        int      `json:"lo,omitempty"`
	Hi        int      `json:"hi,omitempty"`
	Near      []int    `json:"near,omitempty"`
	Names     []string `json:"names,omitempty"`
	Bare      bool     `json:"bare,omitempty"`
	lineCited bool
	edits     []edit
}

// labelMove is what the rules make of one label: the edits that move it, or
// why it stays.
type labelMove struct {
	File     string     `json:"file"`
	Line     int        `json:"line"`
	Project  string     `json:"project"`
	Sha      string     `json:"sha"`
	Sentence string     `json:"sentence"`
	Refs     []labelRef `json:"refs"`
	Stays    string     `json:"stays,omitempty"`
	Edits    []edit     `json:"edits,omitempty"`
}

// Reasons a label stays.
const (
	staysCompares = "the sentence names several commits"
	staysHistory  = "the sentence tells when something changed"
	staysNoRef    = "no file named in the sentence"
	staysUnsure   = "a line part whose file the sentence does not settle"
	staysText     = "not every cited text is the same"
	staysHeld     = "held: recorded as wrong"
	staysTrailing = "a line part without a commit after a sentence at another one"
	staysPart     = "a string literal over several lines"
	staysBroken   = "the reference breaks across lines"
)

// historyRE is a word that dates something by the commit after it: the
// label is then the statement, not the place it was read at.
var historyRE = regexp.MustCompile("(?i)\\b(since|until|till|before|after|from|between|introduced|new|added|changed|landed|lifted|lift|dropped|removed|renamed|gone|fixed|older|earlier|previous|former)\\b(?:\\s+(?:in|at|by|with|to|matter\\.js|the|pin|commit|HEAD))*\\s*`?$")

// place is a reference while its sentence is read.
type place struct {
	lo, hi         int // the reference, in the sentence
	pathLo, pathHi int // its path; empty for a bare part
	numLo, numHi   int // its line part without the colon; empty for a file
	path           string
	chip           bool // a file of a chip language
	bare, sure     bool
	// covered is a file the sentence cites by its lines, or a short name
	// it defines: what is cited is said elsewhere in it.
	covered bool
}

// places reads the references of a sentence in order, each bare part bound
// to the file named last before it. sure is false when only the reading
// order says so.
func places(sentence string) []place {
	var out []place
	add := func(lo, hi, numLo, numHi int, p string, chip bool) {
		end := hi
		if numHi > 0 {
			end = numLo - 1
		}
		out = append(out, place{lo: lo, hi: hi, pathLo: lo, pathHi: end, numLo: numLo, numHi: numHi, path: p, chip: chip, sure: true})
	}
	for _, m := range citeMatches(sentence) {
		p := sentence[m[2]:m[3]]
		if full, ok := citeAliases[p]; ok {
			p = full
		}
		add(m[0], m[1], m[4], m[1], p, false)
	}
	for _, m := range filesWithoutLine(sentence) {
		add(m[0], m[1], 0, 0, sentence[m[0]:m[1]], false)
	}
	for _, m := range chipFileRE.FindAllStringIndex(sentence, -1) {
		if m[0] > 0 && (isWordByte(sentence[m[0]-1]) || sentence[m[0]-1] == '.') || m[1] < len(sentence) && isWordByte(sentence[m[1]]) {
			continue
		}
		text := sentence[m[0]:m[1]]
		if lp := lineSuffixRE.FindString(text); lp != "" {
			add(m[0], m[1], m[1]-len(lp)+1, m[1], strings.TrimSuffix(text, lp), true)
			continue
		}
		add(m[0], m[1], 0, 0, text, true)
	}
	for _, m := range bareLineRE.FindAllStringSubmatchIndex(sentence, -1) {
		out = append(out, place{lo: m[2], hi: m[3], numLo: m[2] + 1, numHi: m[3], bare: true})
	}
	slices.SortFunc(out, func(a, b place) int { return cmp.Or(cmp.Compare(a.lo, b.lo), cmp.Compare(b.hi, a.hi)) })
	end := 0
	out = slices.DeleteFunc(out, func(r place) bool { // "x.json.ts" is read once
		if r.lo < end {
			return true
		}
		end = r.hi
		return false
	})
	bindBare(sentence, out)
	cover(sentence, out)
	return out
}

// bindBare gives each bare line part the file named last before it.
func bindBare(sentence string, out []place) {
	others := otherFileRE.FindAllStringIndex(sentence, -1)
	files := map[string]bool{}
	last := -1
	for i := range out {
		if !out[i].bare {
			last = i
			files[path.Base(out[i].path)] = true
			continue
		}
		if last < 0 {
			continue
		}
		foreign := false
		for _, o := range others {
			foreign = foreign || o[0] >= out[last].hi && o[1] <= out[i].lo
		}
		if foreign {
			out[i].path = "" // another language's file stands between
			out[i].sure = true
			continue
		}
		out[i].path, out[i].chip = out[last].path, out[last].chip
		between := strings.Trim(sentence[out[i-1].hi:out[i].lo], " ,;/&`and")
		out[i].sure = len(files) == 1 || between == "" && out[i-1].sure
		if out[last].numHi == 0 {
			out[last].covered = true
		}
	}
}

// cover marks the files the sentence cites by their lines, and the short
// names it defines.
func cover(sentence string, out []place) {
	for i := range out {
		r := &out[i]
		if r.bare || r.numHi > 0 {
			continue
		}
		r.covered = r.covered ||
			i+1 < len(out) && !out[i+1].bare && strings.TrimSpace(sentence[r.hi:out[i+1].lo]) == "—" ||
			slices.ContainsFunc(out, func(o place) bool { return !o.bare && o.numHi > 0 && path.Base(o.path) == path.Base(r.path) })
	}
}

// mover reads every label of the module's Go files.
type mover struct {
	mjs, chip *project
	held      map[string][]int    // by file, the Go lines not to touch
	cited     map[string][]string // by Go file, the paths it cites
	known     map[string][]known  // by Go file, what a reader established
	moves     []labelMove
}

// file reads the labels of one Go file.
// The checker's own files are left alone: they cite at other commits as
// samples.
func (mv *mover) file(name, src string) error {
	if strings.HasPrefix(name, "script/citecheck/") {
		return nil
	}
	segs := segments(src)
	for _, seg := range segs {
		for _, r := range places(seg.text) {
			if !r.bare && !slices.Contains(mv.cited[name], r.path) {
				mv.cited[name] = append(mv.cited[name], r.path)
			}
		}
	}
	for _, seg := range segs {
		done := -1
		for _, sp := range shaSpans(seg.text) {
			if sp[0] < done {
				continue
			}
			s, e := sentenceAt(seg, sp[0], sp[1])
			done = e
			if err := mv.sentence(name, seg, s, e); err != nil {
				return err
			}
		}
		if err := mv.trailing(name, seg); err != nil {
			return err
		}
		if err := mv.unlabelled(name, seg); err != nil {
			return err
		}
	}
	return nil
}

// trailing lists the bare line parts of a paragraph whose sentence names
// neither a file nor a commit, after a sentence whose label is at another
// commit: they were read at that commit too, as far as a reader can tell,
// and their text is not the same any more. No rule moves them.
func (mv *mover) trailing(name string, seg segment) error {
	all := places(seg.text)
	labels, err := mv.labels(seg.text)
	if err != nil {
		return err
	}
	for i := range all {
		r := &all[i]
		if !r.bare || r.path == "" {
			continue
		}
		s, e := sentenceAt(seg, r.lo, r.hi)
		var l *label
		for k := range labels {
			if labels[k].lo >= s && labels[k].hi <= e {
				l = nil
				break
			}
			if labels[k].hi <= s && !strings.HasSuffix(r.path, ".ts") == (labels[k].proj == mv.chip) {
				l = &labels[k]
			}
		}
		if l == nil || l.pair.from.sha == l.proj.to.sha || slices.ContainsFunc(all, func(o place) bool { return !o.bare && o.lo >= s && o.hi <= e }) {
			continue
		}
		ref, err := mv.ref(name, seg, 0, l, r)
		if err != nil {
			return err
		}
		if ref.Verdict == verdictSame {
			continue
		}
		mv.moves = append(mv.moves, labelMove{
			File: name, Line: ref.Line, Project: l.proj.name, Sha: seg.text[l.lo:l.hi],
			Sentence: seg.text[s:e], Refs: []labelRef{ref}, Stays: staysTrailing,
		})
	}
	return nil
}

// unlabelled finds the citations without a commit whose lines were left
// behind by a lift: at the commit followed no name of the sentence stands
// on the cited lines, at a commit followed before one does. Where that text
// is the same today the citation moves with it; where the commits followed
// before disagree about the place, or the text changed, it stays.
func (mv *mover) unlabelled(name string, seg segment) error {
	done := -1
	for _, r := range places(seg.text) {
		if r.lo < done {
			continue
		}
		s, e := sentenceAt(seg, r.lo, r.hi)
		done = e
		sentence := seg.text[s:e]
		if strings.Contains(sentence, serverName) {
			continue
		}
		labels, err := mv.labels(sentence)
		if err != nil {
			return err
		}
		refs := places(sentence)
		spans := make([]span, len(refs))
		stems := map[string]bool{}
		for i := range refs {
			spans[i] = span{start: refs[i].lo, end: refs[i].hi, kind: spanCite}
			if !refs[i].bare {
				stems[strings.TrimSuffix(path.Base(refs[i].path), path.Ext(refs[i].path))] = true
			}
		}
		own := assignNames(sentence, spans, stems)
		for i := range refs {
			q := &refs[i]
			k, isKnown := mv.knownOf(name, sentence[q.lo:q.hi], seg.lines[s+q.hi-1])
			if isKnown && q.bare {
				q.path, q.chip, q.sure = k.file, !strings.HasSuffix(k.file, ".ts"), true
			}
			if seg.code && (!isKnown || seg.part) {
				continue // its commit may stand on another line
			}
			p := mv.mjs
			if q.chip {
				p = mv.chip
			}
			if p == nil || q.path == "" || !q.sure || q.numHi == 0 || len(own[i]) == 0 && !isKnown ||
				slices.ContainsFunc(labels, func(l label) bool { return l.proj == p }) {
				continue
			}
			if off, err := mv.afterOther(seg, s, p); err != nil {
				return err
			} else if off {
				continue // read with the label before it, first
			}
			if err := mv.leftBehind(name, seg, s, e, p, q, own[i], k.at); err != nil {
				return err
			}
		}
	}
	return nil
}

// afterOther reports whether the last label of p in seg before s names
// another commit than the one followed.
func (mv *mover) afterOther(seg segment, s int, p *project) (bool, error) {
	labels, err := mv.labels(seg.text[:s])
	if err != nil {
		return false, err
	}
	off := false
	for _, l := range labels {
		if l.proj == p {
			off = l.pair.from.sha != p.to.sha
		}
	}
	return off, nil
}

// nameStands reports whether one of names stands on lines lo..hi of file.
func nameStands(t *gitTree, file string, lo, hi int, names []owned) (bool, error) {
	lines, err := t.content(file)
	if err != nil || lo < 1 || hi < lo || hi > len(lines) {
		return false, err
	}
	for _, o := range names {
		if len(occurrences(lines[lo-1:hi], o.name, false)) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// leftBehind reads one citation without a commit for unlabelled. at is the
// commit a reader established for its lines, "" for none: they are then
// looked for at the commits followed before.
func (mv *mover) leftBehind(name string, seg segment, s, e int, p *project, r *place, own []owned, at string) error {
	lo, hi := lineRange(seg.text[s+r.numLo : s+r.numHi])
	here := false
	if now := p.resolve(p.to, name, r.path); now != "" {
		var err error
		if here, err = nameStands(p.to, now, lo, hi, own); err != nil {
			return err
		}
	}
	if here && at == "" {
		return nil
	}
	var found *labelRef
	before := p.before
	if at != "" {
		before = []string{at}
	}
	for _, sha := range before {
		pair, err := p.pair(sha)
		if err != nil {
			return err
		}
		if pair == nil {
			return fmt.Errorf("%w: no commit %s of %s", errEnv, sha, p.name)
		}
		was := p.resolve(pair.from, name, pair.fileBefore(r.path))
		if was == "" {
			continue
		}
		if r.bare {
			r.path = was
		}
		if ok, err := nameStands(pair.from, was, lo, hi, own); err != nil {
			return err
		} else if !ok && (at == "" || here) {
			continue // what stands there today, not then, was read today
		}
		ref, err := mv.ref(name, seg, s, &label{proj: p, pair: pair}, r)
		if err != nil {
			return err
		}
		for _, o := range own {
			ref.Names = append(ref.Names, o.name)
		}
		if found != nil && (found.To != ref.To || found.Lo != ref.Lo || found.Hi != ref.Hi || found.Verdict != ref.Verdict) {
			found.Verdict = verdictUnread
			break
		}
		found = &ref
	}
	if found == nil {
		return nil
	}
	m := labelMove{File: name, Line: found.Line, Project: p.name, Sentence: seg.text[s:e], Refs: []labelRef{*found}}
	held := mv.stays(&m, m.Sentence, nil, false, false, seg.lines[s], seg.lines[e-1])
	switch {
	case held != "":
		m.Stays = held
	case found.Verdict == verdictSame:
		return nil
	default:
		m.Edits = found.edits
	}
	mv.moves = append(mv.moves, m)
	return nil
}

// known is a citation a reader has established the file of, and that its
// lines are those of the commit at.
type known struct {
	line     int
	text     string // the citation as written, ":12-14" for a bare part
	file, at string
}

// knownOf returns what is known of the citation text on the Go line line.
func (mv *mover) knownOf(name, text string, line int) (known, bool) {
	for _, k := range mv.known[name] {
		if k.line == line && k.text == text {
			return k, true
		}
	}
	return known{}, false
}

// readKnown reads the citations a reader has established: tab-separated
// Go path:line, the citation as written, its file at the commit followed,
// the commit its lines were read at.
func readKnown(name string) (map[string][]known, error) {
	out := map[string][]known{}
	if name == "" {
		return out, nil
	}
	data, err := os.ReadFile(name) //nolint:gosec // G304: the file the caller names
	if err != nil {
		return nil, err
	}
	for row := range strings.Lines(string(data)) {
		f := strings.Split(strings.TrimRight(row, "\n"), "\t")
		if len(f) != 4 {
			return nil, errors.New("known citations: not four columns: " + row)
		}
		file, at, ok := strings.Cut(f[0], ":")
		n, err := strconv.Atoi(at)
		if !ok || err != nil {
			return nil, errors.New("known citations: not path:line: " + f[0])
		}
		out[file] = append(out[file], known{line: n, text: f[1], file: f[2], at: f[3]})
	}
	return out, nil
}

// fileBefore is the path at the pair's older commit of the file now at p.
func (t *treePair) fileBefore(p string) string {
	for old, d := range t.changed {
		if d.newPath == p {
			return old
		}
	}
	return p
}

// label is a commit of a sentence with the project that has it.
type label struct {
	lo, hi int
	proj   *project
	pair   *treePair
}

// labels returns the commits sentence names, each with its project.
func (mv *mover) labels(sentence string) ([]label, error) {
	var out []label
	for _, sp := range shaSpans(sentence) {
		for _, p := range []*project{mv.mjs, mv.chip} {
			if p == nil {
				continue
			}
			pair, err := p.pair(sentence[sp[0]:sp[1]])
			if err != nil {
				return nil, err
			}
			if pair != nil {
				out = append(out, label{sp[0], sp[1], p, pair})
				break
			}
		}
	}
	return out, nil
}

// sentence reads the labels of one sentence. The labels of one project that
// name one commit are read as one: with two of them, which of the two a
// reference belongs to is a matter of reading, that both name one commit is
// not.
func (mv *mover) sentence(name string, seg segment, s, e int) error {
	sentence := seg.text[s:e]
	if strings.Contains(sentence, serverName) {
		return nil // matterjs-server has no commit followed
	}
	labels, err := mv.labels(sentence)
	if err != nil {
		return err
	}
	refs := places(sentence)
	for _, p := range []*project{mv.mjs, mv.chip} {
		var own []label
		several := false
		for _, l := range labels {
			if l.proj == p {
				several = several || len(own) > 0 && l.pair.from.sha != own[0].pair.from.sha
				own = append(own, l)
			}
		}
		if len(own) == 0 || !several && own[0].pair.from.sha == p.to.sha {
			continue
		}
		if several {
			own = slices.DeleteFunc(own, func(l label) bool { return l.pair.from.sha == p.to.sha })
		}
		l := &own[0]
		m := labelMove{File: name, Line: seg.lines[s+l.lo], Project: p.name, Sha: sentence[l.lo:l.hi], Sentence: sentence}
		mine := make([]*place, 0, len(refs))
		for k := range refs {
			if r := &refs[k]; mv.governs(labels, l, r) && !r.covered {
				mine = append(mine, r)
			}
		}
		mv.bindKnown(name, seg, s, l, mine)
		if err := mv.settle(name, sentence, l, refs, mine); err != nil {
			return err
		}
		unsure := false
		for _, r := range mine {
			ref, err := mv.ref(name, seg, s, l, r)
			if err != nil {
				return err
			}
			unsure = unsure || !r.sure
			m.Refs = append(m.Refs, ref)
		}
		m.Stays = mv.stays(&m, sentence, own, several, unsure, seg.lines[s], seg.lines[e-1])
		if m.Stays == "" && seg.part {
			m.Stays = staysPart
		}
		if m.Stays == "" {
			for k := range m.Refs {
				m.Edits = append(m.Edits, m.Refs[k].edits...)
			}
			for _, l := range own {
				to := p.label
				if l.hi-l.lo == len(p.to.sha) {
					to = p.to.sha
				}
				ed, ok := editAt(name, seg, s+l.lo, s+l.hi, to)
				if !ok {
					m.Stays, m.Edits = staysBroken, nil
					break
				}
				m.Edits = append(m.Edits, ed)
			}
		}
		mv.moves = append(mv.moves, m)
	}
	return nil
}

// bindKnown gives the bare parts the file a reader established.
func (mv *mover) bindKnown(name string, seg segment, s int, l *label, mine []*place) {
	for _, r := range mine {
		if k, ok := mv.knownOf(name, seg.text[s+r.lo:s+r.hi], seg.lines[s+r.hi-1]); ok && r.bare {
			r.path, r.chip, r.sure = l.pair.fileBefore(k.file), !strings.HasSuffix(k.file, ".ts"), true
		}
	}
}

// settle finds the file of the bare parts the sentence leaves open: the one
// file the Go file cites that has, at the label's commit, a name of the
// sentence on the cited lines. A part that continues a settled one is that
// file's, and so is every part of a sentence that names no file, once one
// of them is settled and no other disagrees.
func (mv *mover) settle(name, sentence string, l *label, refs []place, mine []*place) error {
	if !slices.ContainsFunc(mine, func(r *place) bool { return !r.sure }) {
		return nil
	}
	spans := make([]span, len(refs))
	stems := map[string]bool{}
	anyFile := false
	for i := range refs {
		spans[i] = span{start: refs[i].lo, end: refs[i].hi, kind: spanCite}
		if !refs[i].bare {
			anyFile = true
			stems[strings.TrimSuffix(path.Base(refs[i].path), path.Ext(refs[i].path))] = true
		}
	}
	own := assignNames(sentence, spans, stems)
	files := map[string]bool{}
	for i := range refs {
		r := &refs[i]
		if r.sure || !slices.Contains(mine, r) {
			continue
		}
		if i > 0 && refs[i-1].bare && refs[i-1].sure && refs[i-1].path != "" &&
			strings.Trim(sentence[refs[i-1].hi:r.lo], " ,;/&`") == "" {
			r.path, r.chip, r.sure = refs[i-1].path, refs[i-1].chip, true
			continue
		}
		lo, hi := lineRange(sentence[r.numLo:r.numHi])
		var hits []string
		for _, f := range mv.cited[name] {
			from := l.proj.resolve(l.pair.from, name, f)
			if from == "" || slices.Contains(hits, from) {
				continue
			}
			lines, err := l.pair.from.content(from)
			if err != nil {
				return err
			}
			if hi > len(lines) || lo < 1 || hi < lo {
				continue
			}
			for _, o := range own[i] {
				if len(occurrences(lines[max(0, lo-2):hi], o.name, false)) > 0 {
					hits = append(hits, from)
					break
				}
			}
		}
		if len(hits) == 1 {
			r.path, r.sure = hits[0], true
			r.chip = !strings.HasSuffix(hits[0], ".ts")
			files[hits[0]] = true
		}
	}
	if !anyFile && len(files) == 1 {
		for f := range files {
			for _, r := range mine {
				if !r.sure {
					r.path, r.chip, r.sure = f, !strings.HasSuffix(f, ".ts"), true
				}
			}
		}
	}
	return mv.anyway(name, sentence, l, refs, mine)
}

// anyway settles the bare parts whose file does not matter: the lines are
// the same, at the same place, in every file they can mean — those the
// sentence names or, when it names none, those the Go file cites — or only
// one of the files the sentence names is long enough to have them.
func (mv *mover) anyway(name, sentence string, l *label, refs []place, mine []*place) error {
	var named []string
	for i := range refs {
		if !refs[i].bare && !slices.Contains(named, refs[i].path) {
			named = append(named, refs[i].path)
		}
	}
	inSentence := len(named) > 0
	if !inSentence {
		named = mv.cited[name]
	}
	for _, r := range mine {
		if r.sure {
			continue
		}
		lo, hi := lineRange(sentence[r.numLo:r.numHi])
		var can []string
		same := true
		for _, f := range named {
			from := l.proj.resolve(l.pair.from, name, f)
			if from == "" || slices.Contains(can, from) {
				continue
			}
			lines, err := l.pair.from.content(from)
			if err != nil {
				return err
			}
			if lo < 1 || hi < lo || hi > len(lines) {
				continue
			}
			got, err := l.pair.follow(from, lo, hi)
			if err != nil {
				return err
			}
			can = append(can, from)
			same = same && got.lo == lo && (got.verdict == verdictSame || got.verdict == verdictShifted)
		}
		if len(can) > 0 && same || len(can) == 1 && inSentence {
			r.path, r.chip, r.sure = can[0], !strings.HasSuffix(can[0], ".ts"), true
		}
	}
	return nil
}

// governs reports whether r is a reference l's project is asked for. A file of a chip
// language belongs to matter.js when only a matter.js commit is named and
// its tree has the path.
func (mv *mover) governs(labels []label, l *label, r *place) bool {
	named := func(p *project) bool {
		return slices.ContainsFunc(labels, func(l label) bool { return l.proj == p })
	}
	switch {
	case r.bare && r.path == "":
		if r.sure {
			return false // the line of a file of another language
		}
		return l.proj == mv.mjs || !named(mv.mjs)
	case !r.chip:
		return l.proj == mv.mjs
	case named(mv.chip):
		return l.proj == mv.chip
	}
	return strings.Contains(r.path, "/") && mv.mjs.resolve(l.pair.from, "", r.path) != ""
}

// ref follows one reference to the commit its project follows.
func (mv *mover) ref(name string, seg segment, s int, l *label, r *place) (labelRef, error) {
	out := labelRef{Text: seg.text[s+r.lo : s+r.hi], Line: seg.lines[s+r.hi-1], At: l.pair.from.sha, Bare: r.bare, Verdict: verdictUnread, lineCited: r.numHi > 0}
	if r.path == "" {
		return out, nil
	}
	if r.bare {
		out.Text = path.Base(r.path) + out.Text
	}
	from := l.proj.resolve(l.pair.from, name, r.path)
	if from == "" {
		return out, nil
	}
	out.From = from
	lo, hi := 0, 0
	if r.numHi > 0 {
		lo, hi = lineRange(seg.text[s+r.numLo : s+r.numHi])
		lines, err := l.pair.from.content(from)
		if err != nil {
			return out, err
		}
		if lo < 1 || hi < lo || hi > len(lines) {
			return out, nil
		}
	}
	f, err := l.pair.follow(from, lo, hi)
	if err != nil {
		return out, err
	}
	out.Verdict, out.To, out.Lo, out.Hi, out.Near = f.verdict, f.path, f.lo, f.hi, f.near
	if f.verdict != verdictShifted {
		if f.verdict == verdictSame && l.proj.spell(name, r.path, f.path) != r.path {
			out.Verdict = verdictShifted // the same file, its short name taken by a second one
		} else {
			return out, nil
		}
	}
	replace := func(a, b int, text string) {
		if seg.text[s+a:s+b] == text {
			return
		}
		ed, ok := editAt(name, seg, s+a, s+b, text)
		if !ok {
			out.Verdict = verdictUnread
			return
		}
		out.edits = append(out.edits, ed)
	}
	if spelt := l.proj.spell(name, r.path, f.path); !r.bare && spelt != r.path {
		replace(r.pathLo, r.pathHi, spelt)
	}
	if r.numHi > 0 && f.lo != lo {
		text := strconv.Itoa(f.lo)
		if strings.ContainsAny(seg.text[s+r.numLo:s+r.numHi], "-–") {
			text += "-" + strconv.Itoa(f.hi)
		}
		replace(r.numLo, r.numHi, text)
	}
	return out, nil
}

// stays decides why a label stays, "" when it moves.
func (mv *mover) stays(m *labelMove, sentence string, own []label, several, unsure bool, first, last int) string {
	switch {
	case slices.ContainsFunc(mv.held[m.File], func(n int) bool { return n >= first && n <= last }):
		return staysHeld
	case several:
		return staysCompares
	case len(m.Refs) == 0:
		return staysNoRef
	case slices.ContainsFunc(own, func(l label) bool {
		return historyRE.MatchString(strings.TrimSuffix(strings.TrimSpace(sentence[:l.lo]), "("))
	}):
		return staysHistory
	case unsure:
		return staysUnsure
	}
	for i := range m.Refs {
		if v := m.Refs[i].Verdict; v != verdictSame && v != verdictShifted {
			return staysText
		}
	}
	return ""
}

// editAt is the edit of text bytes [lo, hi) of seg, false when they do not
// stand together in the file.
func editAt(name string, seg segment, lo, hi int, text string) (edit, bool) {
	if seg.offs[lo] < 0 || seg.offs[hi-1]-seg.offs[lo] != hi-1-lo {
		return edit{}, false
	}
	return edit{File: name, Line: seg.lines[lo], Off: seg.offs[lo], Old: seg.text[lo:hi], New: text}, true
}

// applyEdits rewrites the files under root; an edit whose old text is not
// where it was read fails before its file is written.
func applyEdits(root string, edits []edit) error {
	byFile := map[string][]edit{}
	for _, e := range edits {
		byFile[e.File] = append(byFile[e.File], e)
	}
	for name, list := range byFile {
		p := filepath.Join(root, filepath.FromSlash(name))
		data, err := os.ReadFile(p) //nolint:gosec // G304: a file the walk read
		if err != nil {
			return err
		}
		slices.SortFunc(list, func(a, b edit) int { return cmp.Compare(b.Off, a.Off) })
		end := len(data) + 1
		for _, e := range list {
			if e.Off+len(e.Old) > min(end, len(data)) || string(data[e.Off:e.Off+len(e.Old)]) != e.Old {
				return fmt.Errorf("%s:%d: %q is not at offset %d", name, e.Line, e.Old, e.Off)
			}
			data = slices.Concat(data[:e.Off], []byte(e.New), data[e.Off+len(e.Old):])
			end = e.Off
		}
		if err := os.WriteFile(p, data, 0o644); err != nil { //nolint:gosec // G306: a source file of the module
			return err
		}
	}
	return nil
}

// readHeld reads the lines not to touch: a tab-separated file whose first
// column is path:line.
func readHeld(name string) (map[string][]int, error) {
	held := map[string][]int{}
	if name == "" {
		return held, nil
	}
	data, err := os.ReadFile(name) //nolint:gosec // G304: the file the caller names
	if err != nil {
		return nil, err
	}
	for row := range strings.Lines(string(data)) {
		loc, _, _ := strings.Cut(strings.TrimSpace(row), "\t")
		file, line, ok := strings.Cut(loc, ":")
		n, err := strconv.Atoi(line)
		if !ok || err != nil {
			return nil, errors.New("held lines: not path:line: " + loc)
		}
		held[file] = append(held[file], n)
	}
	return held, nil
}

// open opens the two trees at the commits followed; done closes them.
func (mv *mover) open(root, pin, matterDir, chipDir string) (done func(), err error) {
	var repos []*gitRepo
	done = func() {
		for _, r := range repos {
			r.close()
		}
	}
	repo, err := openRepo(matterDir, "matter.js", "MATTERJS_DIR")
	if err != nil {
		return done, err
	}
	repos = append(repos, repo)
	if mv.mjs, err = newProject("matter.js", repo, pin, 9); err != nil {
		return done, fmt.Errorf("%w: %w", errEnv, err)
	}
	if chipDir == "" {
		return done, nil
	}
	chip, err := openRepo(chipDir, chipTreeName, "CHIP_ROOT")
	if err != nil {
		return done, err
	}
	repos = append(repos, chip)
	chip.whole = true
	if mv.chip, err = newProject(chipTreeName, chip, readHarness(root), 8); err != nil {
		return done, fmt.Errorf("%w: %w", errEnv, err)
	}
	return done, nil
}

// runMoves reads every label at another commit, writes what the rules make
// of it to outFile and, with apply, rewrites the Go files.
func runMoves(root, matterDir, chipDir, heldFile, knownFile, outFile string, before []string, apply bool, log io.Writer) (int, error) {
	pin, err := readPin(root)
	if err != nil {
		return 2, err
	}
	mv := &mover{cited: map[string][]string{}}
	if mv.held, err = readHeld(heldFile); err != nil {
		return 2, err
	}
	if mv.known, err = readKnown(knownFile); err != nil {
		return 2, err
	}
	done, err := mv.open(root, pin, matterDir, chipDir)
	defer done()
	if err != nil {
		return 2, err
	}
	for _, sha := range before {
		for _, p := range []*project{mv.mjs, mv.chip} {
			if p == nil {
				continue
			}
			if pair, err := p.pair(sha); err != nil {
				return 2, err
			} else if pair != nil {
				p.before = append(p.before, sha)
				break
			}
		}
	}
	_, ments, err := collect(root)
	if err != nil {
		return 2, err
	}
	if mv.chip != nil {
		mv.chip.names = newChipNames(ments)
	}
	if _, err := walk(root, mv.file); err != nil {
		return 2, err
	}
	data, err := json.MarshalIndent(mv.moves, "", "  ")
	if err != nil {
		return 2, err
	}
	if err := os.WriteFile(outFile, append(data, '\n'), 0o600); err != nil {
		return 2, err
	}
	mv.count(log)
	if !apply {
		return 0, nil
	}
	var edits []edit
	for i := range mv.moves {
		edits = append(edits, mv.moves[i].Edits...)
	}
	if err := applyEdits(root, edits); err != nil {
		return 2, err
	}
	return 0, nil
}

// count prints the references by verdict and the labels by what becomes of
// them, per project and commit.
func (mv *mover) count(w io.Writer) {
	refs, labels := map[string]int{}, map[string]int{}
	for i := range mv.moves {
		m := &mv.moves[i]
		stays := m.Stays
		if stays == "" {
			stays = "moves"
		}
		at := m.Project + " " + short(m.Sha)
		if m.Sha == "" {
			at = m.Project + " no commit"
		}
		labels[at+": "+stays]++
		for k := range m.Refs {
			r := &m.Refs[k]
			kind := "file"
			switch {
			case r.Bare:
				kind = "bare line part"
			case r.lineCited:
				kind = "line citation"
			}
			refs[at+": "+kind+": "+string(r.Verdict)]++
		}
	}
	for _, m := range []map[string]int{refs, labels} {
		for _, k := range sortedKeys(m) {
			_, _ = fmt.Fprintf(w, "%6d  %s\n", m[k], k)
		}
	}
}
