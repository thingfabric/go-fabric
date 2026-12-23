// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// finding is one row of -constructs.
type finding struct {
	class         string
	file          string
	line          int
	citation      string // the file and the lines cited
	construct     string
	right         string
	area          string // code, test, docs, notes
	how           string
	commit, by    string // the commit it was read at and what named it
	source        string // the resolved file
	tree          string
	text          string // the sentence
	first, last   int
	lookup, owner string // NAMED-NOWHERE: the name to look for in the tree
}

// origin is one of the three source trees with the commits followed.
type origin struct {
	name   string
	repo   *gitRepo
	now    *gitTree
	others []*gitTree
	index  map[string]*chipIndex
	names  *chipNames // connectedhomeip only
	views  map[string]*view
	pins   map[string]string // resolved paths by commit and path
	reach  map[string]map[string]bool
}

func (o *origin) resolve(t *gitTree, citing, cited string) string {
	key := t.sha + "\n" + cited
	if o.names != nil {
		key += "\n" + citing
	}
	if got, ok := o.pins[key]; ok {
		return got
	}
	var got string
	if o.names != nil {
		ix := o.index[t.sha]
		if ix == nil {
			ix = newChipIndex(t)
			o.index[t.sha] = ix
		}
		got, _, _ = o.names.resolve(ix, citing, cited)
	} else {
		got, _, _ = resolve(t, cited)
	}
	o.pins[key] = got
	return got
}

// maxViews bounds the files kept read; the citations of one file mostly
// share theirs.
const maxViews = 800

// view returns the file p at t, nil when t has none.
func (o *origin) view(t *gitTree, p string) (*view, error) {
	key := t.sha + ":" + p
	if v, ok := o.views[key]; ok {
		return v, nil
	}
	var v *view
	if o.has(t, p) {
		lines, err := t.content(p)
		if err != nil {
			return nil, err
		}
		v = newView(p, lines)
	}
	if len(o.views) >= maxViews {
		clear(o.views)
	}
	o.views[key] = v
	return v, nil
}

func (o *origin) has(t *gitTree, p string) bool {
	set := o.reach[t.sha]
	if set == nil {
		set = map[string]bool{}
		for _, f := range t.files() {
			set[f] = true
		}
		o.reach[t.sha] = set
	}
	return set[p]
}

func newOrigin(name, dir, env, now string, before []string) (*origin, error) {
	repo, err := openRepo(dir, name, env)
	if err != nil {
		return nil, err
	}
	repo.whole = name != "matter.js"
	o := &origin{name: name, repo: repo, index: map[string]*chipIndex{}, views: map[string]*view{}, pins: map[string]string{}, reach: map[string]map[string]bool{}}
	if o.now, err = repo.at(now); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", errEnv, name, err)
	}
	if o.others, err = earlierTrees(repo, before); err != nil {
		return nil, err
	}
	return o, nil
}

// serverPin is the matterjs-server commit read when a sentence names none,
// the one script/testparity follows (matterjsServerCommit).
const serverPin = "0bd06f222a3d51415980022c5f207705de57b8aa"

// sources are the three clones and the commits read in them beside the ones
// the module itself names.
type sources struct {
	matter, server, chip string
	serverPin            string
	before               earlierCommits
	// pinsOnly judges the citations at the three commits followed alone and
	// opens no other: what a clone that lacks the rest can answer (CI).
	pinsOnly bool
}

// constructRun holds a run of -constructs.
type constructRun struct {
	mjs, chip, server *origin
	pinsOnly          bool
	ours              func(string) bool
	repoFile          func(citing, text string) bool
	findings          []finding
	// The citations with lines read, and how they came out, by area.
	counts map[string]map[string]int
}

func (r *constructRun) count(area, what string) {
	if r.counts[what] == nil {
		r.counts[what] = map[string]int{}
	}
	r.counts[what][area]++
}

// recordFiles are the documents that keep what was read on a day: their line
// numbers hold at the commit they name or that was followed then
// (docs/reference/provenance.md) and are not moved with the pin.
var recordFiles = []string{"docs/history/", "notes/parity/pin-lifts.md", "notes/parity/matter_behaviour_findings_closed.md"}

// areaOf is the part of the module a file belongs to, "" for one not read:
// this program's own files, the records ([recordFiles]) and, for the same
// reason, everything under notes/ but the parity registers.
func areaOf(file string) string {
	switch {
	case strings.HasPrefix(file, "script/citecheck/"):
		return ""
	case strings.HasSuffix(file, "_test.go"):
		return "test"
	case strings.HasSuffix(file, ".go"):
		return "code"
	case !strings.HasSuffix(file, ".md"):
		return ""
	case strings.HasPrefix(file, "notes/") && !strings.HasPrefix(file, "notes/parity/"),
		slices.ContainsFunc(recordFiles, func(r string) bool { return strings.HasPrefix(file, r) }):
		return ""
	}
	return "docs"
}

// declaredNames returns the names the Go files of the module declare.
func declaredNames(files map[string]string) map[string]bool {
	out := map[string]bool{}
	for name, src := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if f == nil || err != nil {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch d := n.(type) {
			case *ast.FuncDecl:
				out[d.Name.Name] = true
			case *ast.TypeSpec:
				out[d.Name.Name] = true
			case *ast.ValueSpec:
				for _, id := range d.Names {
					out[id.Name] = true
				}
			case *ast.Field:
				for _, id := range d.Names {
					out[id.Name] = true
				}
			case *ast.AssignStmt:
				for _, e := range d.Lhs {
					if id, ok := e.(*ast.Ident); ok && d.Tok == token.DEFINE {
						out[id.Name] = true
					}
				}
			}
			return true
		})
	}
	return out
}

// runConstructs reads every citation of the module's Go files and documents
// against the constructs its sentence names, writes one list per class to
// dir and the counts to out.
func runConstructs(root string, from sources, dir string, sample int, seed int64, out io.Writer) error {
	run, done, err := judgeAll(root, from)
	defer done()
	if err != nil {
		return err
	}
	if err := run.lookUp(); err != nil {
		return err
	}
	if err := run.write(dir); err != nil {
		return err
	}
	run.summary(out)
	if sample > 0 {
		return run.sample(dir, sample, seed)
	}
	return nil
}

// judgeAll judges every citation of the module; done closes the clones.
func judgeAll(root string, from sources) (run *constructRun, done func(), err error) {
	run = &constructRun{pinsOnly: from.pinsOnly, counts: map[string]map[string]int{}}
	var repos []*gitRepo
	done = func() {
		for _, r := range repos {
			r.close()
		}
	}
	pin, err := readPin(root)
	if err != nil {
		return run, done, err
	}
	for _, o := range []struct {
		to                  **origin
		name, dir, env, now string
		before              []string
	}{
		{&run.mjs, "matter.js", from.matter, "MATTERJS_DIR", pin, from.before.matter},
		{&run.server, serverName, from.server, "MATTERJS_SERVER_DIR", from.serverPin, nil},
		{&run.chip, chipTreeName, from.chip, "CHIP_ROOT", readHarness(root), from.before.chip},
	} {
		if from.pinsOnly {
			o.before = nil
		}
		got, err := newOrigin(o.name, o.dir, o.env, o.now, o.before)
		if err != nil {
			return run, done, err
		}
		*o.to = got
		repos = append(repos, got.repo)
	}
	files, err := run.paragraphs(root)
	if err != nil {
		return run, done, err
	}
	err = run.read(files)
	return run, done, err
}

// paragraphs reads the module: the paragraphs that cite, by file, and what
// it declares and holds itself.
func (r *constructRun) paragraphs(root string) (map[string][]segment, error) {
	goFiles, files := map[string]string{}, map[string][]segment{}
	seen, err := walk(root, func(file, src string) error {
		goFiles[file] = src
		if areaOf(file) != "" {
			files[file] = speaking(segments(src))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, f := range seen {
		if strings.HasSuffix(f, ".md") && areaOf(f) != "" {
			src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f))) //nolint:gosec // G304: a document of the walked module
			if err != nil {
				return nil, err
			}
			files[f] = speaking(markdownSegments(string(src)))
		}
	}
	declared := declaredNames(goFiles)
	r.ours = func(name string) bool { return declared[name] }
	known := map[string]bool{}
	r.repoFile = func(citing, text string) bool {
		key := path.Dir(citing) + "\n" + text
		is, ok := known[key]
		if !ok {
			is = isRepoFile(root, seen, citing, text)
			known[key] = is
		}
		return is
	}
	return files, nil
}

// speaking keeps the paragraphs that cite a file or give a qualified name.
func speaking(segs []segment) []segment {
	return slices.Clip(slices.DeleteFunc(segs, func(s segment) bool {
		return len(places(s.text)) == 0 && !qualifiedRE.MatchString(s.text) && !memberOfRE.MatchString(s.text) &&
			!followedRE.MatchString(s.text) && (!s.code || subtest(s.text) == nil)
	}))
}

// read judges every citation of files.
func (r *constructRun) read(files map[string][]segment) error {
	names := slices.Sorted(maps.Keys(files))
	all := map[string][][]cite{}
	var ments []mention
	for _, f := range names {
		for _, seg := range files[f] {
			cs := citesOf(seg)
			all[f] = append(all[f], cs)
			for _, c := range cs {
				if c.chip && !c.bare {
					ments = append(ments, mention{File: f, Kind: mentionChip, Path: c.path})
				}
			}
		}
	}
	r.chip.names = newChipNames(ments)
	for _, f := range names {
		heads := r.heads(f, files[f], all[f])
		for i, seg := range files[f] {
			if strings.HasSuffix(f, "_test.go") {
				r.titled(files[f], i, all[f][i])
			}
			if err := r.segment(f, seg, all[f][i], heads); err != nil {
				return err
			}
		}
	}
	return nil
}

var headRE = regexp.MustCompile("^[`)]*,?\\s*\\(?(?:at|\\()\\s*`?([0-9a-f]{7,40})\\b")

// A commit governs a file's other citations of the source when it stands in
// the first headLines lines, or in a paragraph that calls itself a port.
const headLines = 60

var portRE = regexp.MustCompile(`(?i)\b(?:a )?ports?\b`)

// heads returns the commits a file gives its sources in "<file> at <sha>",
// by the resolved file: what a citation of it without a commit is of.
func (r *constructRun) heads(file string, segs []segment, cites [][]cite) map[string]*gitTree {
	out := map[string]*gitTree{}
	for i, seg := range segs {
		for _, c := range cites[i] {
			if c.first > 0 || c.path == "" || c.bare || seg.lines[c.lo] > headLines && (!strings.HasSuffix(file, ".go") || !portRE.MatchString(seg.text)) {
				continue
			}
			m := headRE.FindStringSubmatch(seg.text[c.hi:])
			if m == nil {
				continue
			}
			o := r.originOf(file, seg.text, &c)
			if o == nil {
				continue
			}
			if t := r.treeAt(o, m[1]); t != nil {
				if p := o.resolve(o.now, file, c.path); p != "" && out[p] == nil {
					out[p] = t
				}
			}
		}
	}
	return out
}

// originOf is the tree a citation in text is of, nil for none.
func (r *constructRun) originOf(file, text string, c *cite) *origin {
	if c.path == "" {
		return nil
	}
	s, e := sentenceBounds(text, c.lo, c.hi)
	if strings.Contains(text[s:e], serverName) {
		return r.server
	}
	if !c.chip {
		if r.mjs.resolve(r.mjs.now, file, c.path) == "" && strings.Contains(text, serverName) {
			return r.server
		}
		return r.mjs
	}
	if r.repoFile(file, c.path) && !chipWordRE.MatchString(text[s:c.lo]+text[c.hi:e]) {
		return nil
	}
	return r.chip
}

var tagRE = regexp.MustCompile("\\bat\\s+(?:`?(v\\d+\\.\\d+[\\w.-]*\\w)|commit\\s+`?([0-9a-f]{7,40})\\b)")

// tagSpans returns the spans of the release tags text reads a source at, and
// of the commits it gives as "at commit <sha>".
func tagSpans(text string) [][2]int {
	tags := tagRE.FindAllStringSubmatchIndex(text, -1)
	out := make([][2]int, 0, len(tags))
	for _, m := range tags {
		out = append(out, [2]int{max(m[2], m[4]), max(m[3], m[5])})
	}
	return out
}

// elsewhere is the tree of a commit this run does not read.
var elsewhere = &gitTree{sha: "another commit"}

// treeAt is the tree of o at sha, nil when sha is no commit of it. With the
// pins alone every other commit is [elsewhere]; one that is no commit of
// matter.js or matterjs-server may be connectedhomeip's, whose clone in CI has
// the harness commit only.
func (r *constructRun) treeAt(o *origin, sha string) *gitTree {
	if !r.pinsOnly {
		t, err := o.repo.at(sha)
		if err != nil {
			return nil
		}
		return t
	}
	if strings.HasPrefix(o.now.sha, sha) {
		return o.now
	}
	if o != r.chip {
		if _, err := o.repo.commit(sha); err != nil {
			return nil
		}
		return elsewhere
	}
	for _, other := range []*origin{r.mjs, r.server} {
		if _, err := other.repo.commit(sha); err == nil {
			return nil
		}
	}
	return elsewhere
}

// commitOf is the commit a citation is of and what says so.
func (r *constructRun) commitOf(o *origin, file string, seg segment, c *cite, heads map[string]*gitTree) (t *gitTree, by string) {
	s, e := sentenceAt(seg, c.lo, c.hi)
	var in, before *gitTree
	dist := 0
	for _, sp := range append(shaSpans(seg.text), tagSpans(seg.text)...) {
		t := r.treeAt(o, seg.text[sp[0]:sp[1]])
		if t == nil {
			continue
		}
		switch {
		case sp[0] >= s && sp[1] <= e:
			if d := gap(sp[0], sp[1], c.lo, c.hi); in == nil || d < dist {
				in, dist = t, d
			}
		case sp[1] <= s:
			before = t
		}
	}
	if in != nil {
		return in, "sentence"
	}
	if before != nil {
		return before, "paragraph"
	}
	if t := heads[o.resolve(o.now, file, c.path)]; t != nil {
		return t, "head"
	}
	return o.now, "pin"
}

// segment judges the citations of one paragraph, sentence by sentence.
func (r *constructRun) segment(file string, seg segment, cites []cite, heads map[string]*gitTree) error {
	for i := 0; i < len(cites); {
		s, e := sentenceAt(seg, cites[i].lo, cites[i].hi)
		j := i
		var refs []*cite
		for ; j < len(cites) && (j == i || cites[j].lo < e); j++ {
			refs = append(refs, &cites[j])
			e = max(e, cites[j].hi)
		}
		if at := strings.Index(seg.text, "//"); seg.code && at > s && at < cites[i].lo {
			s = at // the comment, not the code before it
		}
		assign(seg.text, s, e, refs, r.ours)
		handOver(refs)
		if err := r.sentence(file, seg, s, e, refs, heads); err != nil {
			return err
		}
		i = j
	}
	r.followed(file, seg)
	if !r.pinsOnly {
		r.unfiled(file, seg, cites) // it needs the whole trees
	}
	return nil
}

// titled gives the citations of a comment above a Go subtest, or behind one
// on its line, the subtest's title: a port keeps the title of its source,
// and one the cited file does not have changes nothing.
func (r *constructRun) titled(segs []segment, i int, cites []cite) {
	if len(cites) == 0 {
		return
	}
	n := (*named)(nil)
	switch seg := &segs[i]; {
	case seg.code:
		n = subtest(seg.text)
	case i+1 < len(segs) && segs[i+1].code && segs[i+1].lines[0] == seg.lines[len(seg.lines)-1]+1:
		n = subtest(segs[i+1].text)
	}
	if n == nil {
		return
	}
	for k := range cites {
		if c := &cites[k]; c.first > 0 && testFileRE.MatchString(c.path) {
			t := *n
			t.pos, t.end = c.lo, c.lo
			c.names = append(c.names, t)
			return // the first test cited is the one the title is of
		}
	}
}

// target is a citation with its file read at its commit.
type target struct {
	*cite
	o    *origin
	tree *gitTree
	by   string
	view *view
	// sentence is the paragraph the names' positions count in.
	sentence string
	found    finding // the row's common part
}

func (r *constructRun) sentence(file string, seg segment, s, e int, refs []*cite, heads map[string]*gitTree) error {
	area := areaOf(file)
	targets := make([]target, 0, len(refs))
	for _, c := range refs {
		o := r.originOf(file, seg.text, c)
		if o == nil {
			continue
		}
		t, by := r.commitOf(o, file, seg, c, heads)
		if t == elsewhere {
			continue
		}
		p := o.resolve(t, file, c.path)
		if p == "" {
			if c.first > 0 && !c.chip {
				r.count(area, "with lines, file not resolved (the hard check's)")
			}
			continue
		}
		v, err := o.view(t, p)
		if err != nil {
			return err
		}
		text := seg.text[c.lo:c.hi]
		if c.first > 0 && (c.bare || c.numHi == 0) {
			text = path.Base(c.path) + ":" + span2(c.first, c.last)
		}
		targets = append(targets, target{cite: c, o: o, tree: t, by: by, view: v, sentence: seg.text, found: finding{
			file: file, line: seg.lines[c.hi-1], citation: text, area: area, commit: t.sha[:8], by: by, source: p, tree: o.name,
			text: spacesRE.ReplaceAllString(strings.TrimSpace(seg.text[s:e]), " "), first: c.first, last: c.last,
		}})
	}
	for i := range targets {
		if err := r.judge(&targets[i], targets); err != nil {
			return err
		}
	}
	return nil
}

func (r *constructRun) add(t *target, class, how, construct, right string) {
	f := t.found
	f.class, f.how, f.construct, f.right = class, how, construct, right
	r.findings = append(r.findings, f)
}

func (r *constructRun) judge(t *target, all []target) error {
	r.nowhere(t, all)
	if t.first == 0 {
		return nil
	}
	r.count(t.found.area, "citations with lines")
	if t.first < 1 || t.last < t.first || t.last > len(t.view.lines) {
		return r.beyond(t)
	}
	w := weigh(t, all)
	switch {
	case w.met:
		r.count(t.found.area, "a construct named stands in the lines")
	case len(t.names) == 0:
		r.count(t.found.area, classNothing)
	case !slices.ContainsFunc(w.stands, func(st stand) bool { return st.present }):
		r.count(t.found.area, "names nothing the cited file holds")
	}
	bad, how := w.pick(t)
	mixed, err := r.mixed(t, bad, &w)
	if err != nil || mixed {
		return err
	}
	if bad >= 0 {
		n, st := &t.names[bad], &w.stands[bad]
		class, tie := classElsewhere, "near"
		if n.tied {
			tie = "tied"
		}
		if n.ours {
			tie += " ours"
		}
		apart := w.met && how == "apart"
		if apart {
			tie += " othermet"
		}
		if !strict(t, n, st) || apart && (n.kind == namedIdent || !n.tied) && !n.behind {
			class = classNear
		}
		r.add(t, class, fmt.Sprintf("%s %s %s %d", how, tie, n.kind, st.near), n.String(), st.right)
	}
	if t.view.empty(t.first, t.last) {
		return r.empty(t, &w, bad)
	}
	return nil
}

// beyond judges a citation whose lines the file does not have.
func (r *constructRun) beyond(t *target) error {
	now, err := t.o.view(t.o.now, t.found.source)
	if err != nil {
		return err
	}
	if now != nil && t.tree != t.o.now && t.first >= 1 && t.first <= t.last && t.last <= len(now.lines) {
		r.add(t, classMixed, "beyond the file "+t.by+" fits "+t.o.now.sha[:8], "", "")
		return nil
	}
	r.count(t.found.area, "lines beyond the file (the hard check's)")
	return nil
}

// weights is how the constructs of a citation stand to its lines.
type weights struct {
	stands []stand
	// others are met by another citation of the file in the sentence.
	others []bool
	met    bool
}

func weigh(t *target, all []target) weights {
	w := weights{stands: make([]stand, len(t.names)), others: make([]bool, len(t.names))}
	for i := range t.names {
		n := &t.names[i]
		w.stands[i] = t.view.standOf(n, t.first, t.last)
		w.met = w.met || w.stands[i].met
		w.others[i] = slices.ContainsFunc(all, func(o target) bool {
			return o.cite != t.cite && o.first > 0 && o.found.source == t.found.source && o.last <= len(o.view.lines) && o.view.standOf(n, o.first, o.last).met
		})
	}
	return w
}

// pick returns the construct the lines miss, -1 for none, and how: one tied
// to the citation, else, when nothing of the sentence stands in the lines,
// the nearest that the file has; else one whose bounds the lines cut.
func (w *weights) pick(t *target) (bad int, how string) {
	first := func(ok func(i int, n *named, st *stand) bool) int {
		for i := range t.names {
			if ok(i, &t.names[i], &w.stands[i]) {
				return i
			}
		}
		return -1
	}
	missed := func(i int) bool { return w.stands[i].present && !w.stands[i].met && !w.others[i] }
	bad = first(func(i int, n *named, _ *stand) bool {
		return (n.tied || n.kind == namedTitle) && (!n.subtest || !w.met) && missed(i)
	})
	if bad < 0 && !w.met {
		bad = first(func(i int, n *named, _ *stand) bool { return !n.ours && missed(i) })
	}
	if bad >= 0 {
		return bad, "apart"
	}
	return first(func(_ int, n *named, st *stand) bool { return n.tied && st.cuts }), "cuts"
}

// empty judges a citation whose lines hold no code.
func (r *constructRun) empty(t *target, w *weights, bad int) error {
	kind := "comment"
	switch {
	case t.view.blankOnly(t.first, t.last):
		kind = "blank"
		if w.met && t.first == t.last && strings.TrimSpace(t.view.lines[t.first-1]) == "{" {
			return nil // the brace below the head of what is named
		}
	case w.met || !t.view.inBlockComment(t.first, t.last) || ofProseRE.MatchString(t.found.text) || t.view.sharesWord(t.first, t.last, t.found.text):
		return nil
	}
	if kind == "blank" && t.tree != t.o.now {
		now, err := t.o.view(t.o.now, t.found.source)
		if err != nil {
			return err
		}
		if now != nil && t.last <= len(now.lines) && !now.empty(t.first, t.last) {
			r.add(t, classMixed, "blank "+t.by+" fits "+t.o.now.sha[:8], "", "")
			return nil
		}
	}
	right, construct := "", ""
	if bad >= 0 {
		right = w.stands[bad].right
	}
	if len(t.names) > 0 {
		construct = t.names[0].String()
	}
	r.add(t, classEmpty, kind, construct, right)
	return nil
}

// strict reports whether the sentence gives n as what the citation shows: a
// name tied to it that the cited file declares, the title of one of its
// tests, or a line of code quoted for itself. A name the file only uses says
// little: the sentence may speak of the caller, a status, a type.
func strict(t *target, n *named, st *stand) bool {
	declared := t.view.declsOf(n) != nil
	switch n.kind {
	case namedCode:
		return len(n.text) >= 12 && strings.ContainsAny(n.text, "=(.") && st.places <= 3
	case namedTitle:
		return declared && n.tied && testFileRE.MatchString(t.found.source)
	}
	if !declared || !n.tied || n.ours && !n.behind || n.pos <= len(t.sentence) && absentRE.MatchString(t.sentence[:n.pos]) {
		return false
	}
	// matter.js's types and errors are named where they are used.
	return st.cuts || t.chip || n.text[0] < 'A' || n.text[0] > 'Z' || capsRE.MatchString(n.text)
}

var testFileRE = regexp.MustCompile(`(?i)(?:test|tests/|tc[-_])`)

// mixed looks for another commit followed that the lines fit, when they do
// not fit the one they are of: the construct bad stands in them there, or
// they are the bounds of a declaration there.
func (r *constructRun) mixed(t *target, bad int, w *weights) (bool, error) {
	stands := w.stands
	switch {
	case bad >= 0 && w.met && !strict(t, &t.names[bad], &stands[bad]):
		return false, nil // another construct of the sentence stands there
	case bad >= 0 && !t.names[bad].tied && !strict(t, &t.names[bad], &stands[bad]) && t.by != "head":
		return false, nil
	case bad < 0 && (t.by == "sentence" || t.last-t.first < 2 || t.view.whole(t.first, t.last) || t.view.aligned(t.first, t.last) != nil ||
		slices.ContainsFunc(stands, func(s stand) bool { return s.exact })):
		return false, nil
	}
	for _, tree := range append([]*gitTree{t.o.now}, t.o.others...) {
		if tree == t.tree || !t.o.has(tree, t.found.source) {
			continue
		}
		lines, err := tree.content(t.found.source)
		if err != nil {
			return false, err
		}
		if t.last > len(lines) || slices.Equal(lines[t.first-1:t.last], t.view.lines[t.first-1:t.last]) {
			continue
		}
		v, err := t.o.view(tree, t.found.source)
		if err != nil {
			return false, err
		}
		if bad >= 0 {
			n := &t.names[bad]
			st := v.standOf(n, t.first, t.last)
			if st.present && st.met && (!stands[bad].cuts || st.exact) {
				r.add(t, classMixed, "construct "+t.by+" fits "+tree.sha[:8], n.String(), stands[bad].right)
				return true, nil
			}
			continue
		}
		if how, name, right := t.bounds(v, tree == t.o.now); how != "" {
			r.add(t, classMixed, how+" "+t.by+" fits "+tree.sha[:8], name, right)
			return true, nil
		}
	}
	return false, nil
}

// bounds reports how the lines cited fit the file as v has it, "" when they
// do not: the bounds of a declaration there that stands elsewhere now, or, of
// a citation the head of the file dates, a run of whole statements at the
// commit followed.
func (t *target) bounds(v *view, followed bool) (how, name, right string) {
	d := v.aligned(t.first, t.last)
	if d == nil {
		if t.by == "head" && followed && v.whole(t.first, t.last) {
			return "statements", "", ""
		}
		return "", "", ""
	}
	i := slices.IndexFunc(t.view.decls, func(now decl) bool { return now.Name == d.Name && now.Kind == d.Kind && now.In == d.In })
	if i < 0 || t.view.decls[i].Lo == t.first {
		return "", "", "" // it is gone, or stands where it stood
	}
	now := t.view.decls[i].Lo
	return "bounds", d.Name, span2(now+t.first-d.Lo, now+t.last-d.Lo)
}

// absentRE is the text before a name the sentence says is not there.
var absentRE = regexp.MustCompile(`(?i)\b(?:no|not|without|never|nor|lacks|neither)\b[^.;:]{0,40}$`)

// nowhere lists the names tied to the citation as names of its file that
// the file does not hold.
func (r *constructRun) nowhere(t *target, all []target) {
	for i := range t.names {
		n := &t.names[i]
		if n.kind != namedIdent || !n.tied || t.view.holds(n) {
			continue
		}
		upper := n.text[0] >= 'A' && n.text[0] <= 'Z'
		switch text := t.sentence; {
		case strings.HasPrefix(text[n.end:], " is gone"):
			continue
		case n.behind || n.marked:
		case n.ours, !t.chip && (upper || !humpRE.MatchString(n.text)), t.chip && !humpRE.MatchString(n.text):
			continue // a type, a status or an element of the data model, or this module's
		case absentRE.MatchString(text[:n.pos]):
			continue
		}
		if strings.HasPrefix(t.sentence[n.end:], "*") || strings.HasPrefix(t.sentence[n.end:], "`*") {
			continue // a family of names
		}
		if slices.ContainsFunc(all, func(o target) bool { return o.cite != t.cite && o.view.holds(n) }) {
			continue
		}
		how := "plain"
		if n.marked {
			how = "marked"
		}
		r.add(t, classNowhere, how, n.String(), "")
		r.findings[len(r.findings)-1].lookup = n.text
	}
}

var (
	qualifiedRE = regexp.MustCompile(`\b[A-Z]\w*(?:::~?[A-Za-z_]\w*)+`)
	memberOfRE  = regexp.MustCompile(`\b[A-Z][a-z]\w*\.#?[a-z]\w*[A-Z]\w*\b`)
	matterRE    = regexp.MustCompile(`(?i)\bmatter\.js\b`)
)

// followedRE is a sentence that calls a commit the one followed.
var followedRE = regexp.MustCompile("\\b(harness commit|the pin)[\\s,:(]{1,3}`?([0-9a-f]{7,40})\\b")

// followed lists the commits a Go file calls the harness commit or the pin
// that are neither.
func (r *constructRun) followed(file string, seg segment) {
	if !strings.HasSuffix(file, ".go") {
		return
	}
	for _, m := range followedRE.FindAllStringSubmatchIndex(seg.text, -1) {
		sha := seg.text[m[4]:m[5]]
		if slices.ContainsFunc([]*origin{r.mjs, r.chip, r.server}, func(o *origin) bool { return strings.HasPrefix(o.now.sha, sha) }) {
			continue
		}
		right := r.mjs.now.sha[:8]
		if seg.text[m[2]:m[3]] == "harness commit" {
			right = r.chip.now.sha[:8]
		}
		s, e := sentenceAt(seg, m[0], m[1])
		r.findings = append(r.findings, finding{
			class: classMixed, how: "called " + seg.text[m[2]:m[3]], file: file, line: seg.lines[m[5]-1], citation: sha, right: right, area: areaOf(file),
			text: spacesRE.ReplaceAllString(strings.TrimSpace(seg.text[s:e]), " "),
		})
	}
}

// unfiled lists the qualified source names of a paragraph no file is given
// for: X::y, and X.y in a sentence that names matter.js.
func (r *constructRun) unfiled(file string, seg segment, cites []cite) {
	comment := strings.Index(seg.text, "//")
	each := func(m []int) {
		if seg.code && comment < 0 || seg.code && m[0] < comment {
			return
		}
		for _, c := range cites {
			for _, n := range c.names {
				if n.tied && n.pos <= m[0] && m[0] < n.end+4 {
					return // judged with its file
				}
			}
			if c.lo <= m[0] && m[0] < c.hi {
				return
			}
		}
		word := seg.text[m[0]:m[1]]
		name := word[strings.LastIndexAny(word, ".:")+1:]
		owner := word[:strings.IndexAny(word, ".:")]
		if strings.Contains(word, ".") && (r.ours(name) || r.ours(owner)) || fileNameRE.MatchString(word) {
			return
		}
		s, e := sentenceAt(seg, m[0], m[1])
		r.findings = append(r.findings, finding{
			class: classNowhere, how: "no file", file: file, line: seg.lines[m[0]], citation: "-", construct: word, area: areaOf(file),
			lookup: name, owner: owner, text: spacesRE.ReplaceAllString(strings.TrimSpace(seg.text[s:e]), " "),
		})
	}
	for _, m := range qualifiedRE.FindAllStringIndex(seg.text, -1) {
		each(m)
	}
	for _, m := range memberOfRE.FindAllStringIndex(seg.text, -1) {
		s, e := sentenceAt(seg, m[0], m[1])
		if matterRE.MatchString(seg.text[s:e]) {
			each(m)
		}
	}
}

// lookUp searches the trees at their pins for the names of the
// NAMED-NOWHERE rows; a name no file was given for stays a row only when no
// tree has it.
func (r *constructRun) lookUp() error {
	names := map[string]bool{}
	for i := range r.findings {
		if n := r.findings[i].lookup; n != "" {
			for _, s := range spelled(strings.TrimLeft(n, "#~")) {
				names[s] = true
			}
			names[r.findings[i].owner] = true
		}
	}
	if len(names) == 0 {
		return nil
	}
	hits := map[string]map[string][]string{}
	for _, o := range []*origin{r.mjs, r.chip, r.server} {
		h, err := o.grep(slices.Sorted(maps.Keys(names)))
		if err != nil {
			return err
		}
		hits[o.name] = h
	}
	where := func(tree, name string) []string {
		for _, s := range spelled(strings.TrimLeft(name, "#~")) {
			if f := hits[tree][s]; len(f) > 0 {
				return f
			}
		}
		return nil
	}
	// A qualified name without a file is there when one file has both words.
	r.findings = slices.DeleteFunc(r.findings, func(f finding) bool {
		return f.how == "no file" && slices.ContainsFunc([]*origin{r.mjs, r.chip, r.server}, func(o *origin) bool {
			if o != r.chip && strings.Contains(f.construct, "::") {
				return false
			}
			return slices.ContainsFunc(hits[o.name][strings.TrimLeft(f.lookup, "#~")], func(file string) bool { return slices.Contains(hits[o.name][f.owner], file) })
		})
	})
	for i := range r.findings {
		f := &r.findings[i]
		if f.lookup == "" {
			continue
		}
		in := []string(nil)
		if f.tree != "" {
			in = where(f.tree, f.lookup)
		}
		if len(in) == 0 {
			f.right = "in no file of the tree"
			if f.tree == "" {
				f.right = "in no file of the trees beside " + f.owner
			}
			continue
		}
		f.right = fmt.Sprintf("in %d files: %s", len(in), strings.Join(in[:min(3, len(in))], " "))
	}
	return nil
}

// grep returns the files of the tree followed that hold each of names as a
// word, by name. It reads the tree in one stream: git grep takes minutes for
// a list of this length.
func (o *origin) grep(names []string) (map[string][]string, error) {
	cmd := exec.CommandContext(context.Background(), "git", "-C", o.repo.dir, "archive", "--format=tar", o.now.sha) //nolint:gosec // G204: git plumbing with the tool's own arguments
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%w: git archive in %s: %w", errEnv, o.name, err)
	}
	out := make(map[string][]string, len(names))
	for _, n := range names {
		out[n] = nil
	}
	const big = 8 << 20 // a file larger than this holds no source
	files := tar.NewReader(bufio.NewReaderSize(pipe, 1<<20))
	for {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: git archive in %s: %w", errEnv, o.name, err)
		}
		if h.Typeflag != tar.TypeReg || h.Size > big {
			continue
		}
		data, err := io.ReadAll(files)
		if err != nil {
			return nil, fmt.Errorf("%w: git archive in %s: %w", errEnv, o.name, err)
		}
		if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
			continue
		}
		for i := 0; i < len(data); i++ {
			if !isWordByte(data[i]) {
				continue
			}
			j := i
			for j < len(data) && isWordByte(data[j]) {
				j++
			}
			if at, ok := out[string(data[i:j])]; ok && (len(at) == 0 || at[len(at)-1] != h.Name) {
				out[string(data[i:j])] = append(at, h.Name)
			}
			i = j
		}
	}
	_, _ = io.Copy(io.Discard, pipe)
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%w: git archive in %s: %w", errEnv, o.name, err)
	}
	return out, nil
}

var constructClasses = []string{classElsewhere, classNear, classNowhere, classEmpty, classMixed}

func (f *finding) row() string {
	clean := strings.NewReplacer("\t", " ", "\n", " ")
	cols := []string{f.file, strconv.Itoa(f.line), f.citation, f.construct, f.right, f.area, f.how, f.tree, f.commit, f.by, f.source, f.text}
	for i := range cols {
		cols[i] = clean.Replace(cols[i])
	}
	return strings.Join(cols, "\t")
}

const constructColumns = "file\tline\tcitation\tconstruct\tright\tarea\thow\ttree\tcommit\tby\tsource\tsentence\n"

func (r *constructRun) sort() {
	slices.SortStableFunc(r.findings, func(a, b finding) int {
		return cmp.Or(strings.Compare(a.class, b.class), strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line), strings.Compare(a.citation, b.citation))
	})
}

func (r *constructRun) write(dir string) error {
	r.sort()
	for _, class := range constructClasses {
		var b strings.Builder
		b.WriteString(constructColumns)
		for i := range r.findings {
			if f := &r.findings[i]; f.class == class {
				b.WriteString(f.row() + "\n")
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "cites-"+class+".tsv"), []byte(b.String()), 0o644); err != nil { //nolint:gosec // G306: a list for a reader
			return err
		}
	}
	return nil
}

func (r *constructRun) summary(out io.Writer) {
	for i := range r.findings {
		f := &r.findings[i]
		r.count(f.area, f.class)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-60s %7s %7s %7s\n", "", "code", "test", "docs")
	for _, what := range slices.Sorted(maps.Keys(r.counts)) {
		c := r.counts[what]
		fmt.Fprintf(&b, "%-60s %7d %7d %7d\n", what, c["code"], c["test"], c["docs"])
	}
	_, _ = io.WriteString(out, b.String())
}

// sample writes n rows of each class, drawn with seed, each with the lines
// it cites, for a reader to judge.
func (r *constructRun) sample(dir string, n int, seed int64) error {
	for _, class := range constructClasses {
		var rows []*finding
		for i := range r.findings {
			if r.findings[i].class == class {
				rows = append(rows, &r.findings[i])
			}
		}
		rnd := rand.New(rand.NewSource(seed)) //nolint:gosec // G404: a sample that can be drawn again
		rnd.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		var b strings.Builder
		for i, f := range rows[:min(n, len(rows))] {
			fmt.Fprintf(&b, "### %d %s:%d  %s  [%s] -> %s  (%s; %s %s by %s)\n%s\n", i+1, f.file, f.line, f.citation, f.construct, f.right, f.how, f.source, f.commit, f.by, f.text)
			if f.first > 0 {
				lines, err := r.linesOf(f)
				if err != nil {
					return err
				}
				b.WriteString(lines)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "sample-"+class+".txt"), []byte(b.String()), 0o644); err != nil { //nolint:gosec // G306: a list for a reader
			return err
		}
	}
	return nil
}

// linesOf writes the lines f cites, the middle of a long range left out.
func (r *constructRun) linesOf(f *finding) (string, error) {
	o := map[string]*origin{r.mjs.name: r.mjs, r.chip.name: r.chip, r.server.name: r.server}[f.tree]
	t, err := o.repo.at(f.commit)
	if err != nil {
		return "", err
	}
	lines, err := t.content(f.source)
	if err != nil {
		return "", err
	}
	if f.last > len(lines) {
		return fmt.Sprintf("    | the file has %d lines\n", len(lines)), nil
	}
	var b strings.Builder
	for l := f.first; l <= f.last; l++ {
		if f.last-f.first > 12 && l == f.first+7 {
			fmt.Fprintf(&b, "    |     …\n")
			l = f.last - 3
		}
		fmt.Fprintf(&b, "    |%5d %.140s\n", l, strings.TrimSpace(lines[l-1]))
	}
	return b.String(), nil
}
