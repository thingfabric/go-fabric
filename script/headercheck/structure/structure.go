// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package structure measures how much of the structure of a source file a Go
// file has: which of its functions it holds.
//
// Two measures look at the functions of both sides. By names: the functions
// of the same name, common verbs left out. By bodies: each Go function has
// the function of the sources its body is most like, by the literals, the
// constants, the functions called and the order of branches, loops and
// returns; the function's own name is not looked at.
//
// A pair of files is closely parallel from the thresholds below on. Both
// measures find only what they find: a function renamed and cut in another way
// is seen by neither, so no result is evidence that a structure is the file's
// own.
//
// The weights of the features come from the sources alone, which stand at a
// commit: a change of one Go file moves the result of no other.
package structure

import (
	"cmp"
	"math"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// The thresholds from which a pair of files is closely parallel. [ByNames]
// has three: [manyNames] common names; [someNames] that are [halfShare] of
// the source file's; [privateNames] the source file keeps to itself.
const (
	manyNames    = 8
	someNames    = 5
	halfShare    = 0.5
	privateNames = 5
	// likeBodies is how many functions of a file have their likest body in
	// the source file, each at likeness or more.
	likeBodies = 3
	likeness   = 0.5
)

const (
	// minFeatures and minShape are the least a body needs to be compared.
	minFeatures = 3
	minShape    = 6
	maxShape    = 80
	// maxHolders is how many functions may share a feature that proposes
	// candidates, maxCandidates how many of those are compared.
	maxHolders    = 400
	maxCandidates = 15
	shapeWindow   = 7
)

// commonNames are names that say nothing of a structure.
var commonNames = words("close start stop string get set new init reset run add delete remove clear encode decode validate update name len error " +
	"handle send read write next done wait tostring initialize destroy construction has size values keys entries open create load save store state " +
	"log key equal equals main type value list find push pop peek index count copy clone apply build parse format marshal unmarshal check process " +
	"emit register unregister")

func normal(name string) string { return strings.ToLower(strings.TrimLeft(name, "#_$")) }

// SameName reports whether two functions have one name, one that says something.
func SameName(a, b string) bool {
	n := normal(a)
	return len(n) > 3 && n == normal(b) && !commonNames[n]
}

// Names is what two files have in common by the names of their functions.
type Names struct{ Common, Private, Source int }

// Parallel reports whether the pair is closely parallel.
func (n Names) Parallel() bool {
	return n.Common >= manyNames || n.Common >= someNames && float64(n.Common) >= halfShare*float64(n.Source) || n.Private >= privateNames
}

// ByNames compares the names of the functions of a Go file and a source file.
func ByNames(goFile, source []Function) Names {
	mine, theirs, private := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range goFile {
		if !f.nested {
			mine[normal(f.Name)] = true
		}
	}
	for _, f := range source {
		if n := normal(f.Name); !f.nested {
			theirs[n] = true
			private[n] = private[n] || f.Private
		}
	}
	out := Names{Source: len(theirs)}
	for n := range theirs {
		if mine[n] && len(n) > 3 && !commonNames[n] {
			out.Common++
			if private[n] {
				out.Private++
			}
		}
	}
	return out
}

// features are a body as the second measure sees it.
type features struct {
	set   []int32 // sorted
	shape string
}

// builtins are called everywhere.
var builtins = words("append make string error errorf sprintf printf println push slice filter foreach includes tostring number boolean array object from " +
	"keys values entries size length delete clear close lock unlock rlock runlock done wait copy clone isinstance range list dict uint8 uint16 uint32 " +
	"uint64 int64 int32 byte float64 bool require expect assert equal noerror fatalf helper verifyorreturn verifyorreturnerror returnerroronfailure " +
	"verifyordie chip_error logerror logprogress logdetail chiplogerror chiplogprogress chiplogdetail span move forward test describe name type value " +
	"data wrap unwrap errors join split trim sort contains equals format debug info warn")

var shapes = map[string]byte{
	"if": 'i', "else": 'e', "for": 'f', "while": 'f', "switch": 's', "case": 'c', "return": 'r', "throw": 'r', "panic": 'r', "continue": 'n',
}

var humps = regexp.MustCompile(`[A-Z]+[a-z0-9]*`)

// read lists the features of a body, each once, and its shape.
func read(body []token, isGo bool) (feats []string, shape string) { //nolint:gocyclo // one case per kind of token
	seen := map[string]bool{}
	add := func(kind, s string) {
		if f := kind + s; !seen[f] {
			seen[f] = true
			feats = append(feats, f)
		}
	}
	var order strings.Builder
	for i := 0; i < len(body); i++ {
		t := body[i]
		switch t.kind {
		case text:
			if s := strings.ToLower(strings.Join(strings.Fields(t.s), " ")); len(s) >= 3 && len(s) <= 80 {
				add("s", s)
			}
		case number:
			if n := numberOf(t.s); n != "" {
				add("n", n)
			}
		case ident:
			called := at(body, i+1).is("(")
			if c := constant(t.s, at(body, i-1)); c != "" && !called && !at(body, i+1).is("<") {
				if l := strings.ToLower(strings.ReplaceAll(c, "_", "")); len(l) >= 4 {
					add("c", l)
				}
				if w := humps.FindAllString(c, -1); isGo && len(w) >= 3 {
					add("c", strings.ToLower(strings.Join(w[1:], "")))
				}
			}
			if n := strings.TrimLeft(strings.ToLower(t.s), "_#"); called && len(n) >= 4 && !builtins[n] && !noFunction[n] {
				add("f", n)
			}
			if s, ok := shapes[t.s]; ok && order.Len() < maxShape && (!isGo || t.s != "if" || !errorCheck(body[i:])) {
				order.WriteByte(s)
			} else if ok && isGo && t.s == "if" && errorCheck(body[i:]) {
				// The return below it is Go's way to pass an error on.
				for i+1 < len(body) && !body[i].is("}") {
					i++
				}
			}
		case mark: // says nothing
		}
	}
	return feats, order.String()
}

// errorCheck reports whether body begins with "if … err != nil {" and a block
// without another one.
func errorCheck(body []token) bool {
	for i, t := range body {
		if i > 60 || t.is("}") {
			return false
		}
		if t.is("{") {
			if i < 4 || !body[i-1].is("nil") || !body[i-2].is("!=") || !body[i-3].is("err") {
				return false
			}
			for _, u := range body[i+1:] {
				if u.is("{") {
					return false
				}
				if u.is("}") {
					return true
				}
			}
			return false
		}
	}
	return false
}

func numberOf(s string) string {
	s = strings.TrimRight(strings.ReplaceAll(s, "_", ""), "uUlLnN")
	if n, err := strconv.ParseUint(s, 0, 64); err == nil {
		if n <= 1 {
			return ""
		}
		return strconv.FormatUint(n, 10)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return ""
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// constant is the name s by which a body names a constant, "" for none: a
// member that begins with a capital, a name in capitals, or C++'s kName.
func constant(s string, before token) string {
	upper := 'A' <= s[0] && s[0] <= 'Z'
	switch {
	case len(s) > 2 && s[0] == 'k' && 'A' <= s[1] && s[1] <= 'Z':
		return s[1:]
	case upper && len(s) > 1 && (before.is(".") || before.is("::")):
		return s
	case upper && strings.Contains(s, "_") && s == strings.ToUpper(s):
		return s
	}
	return ""
}

// holder is one function of the sources.
type holder struct {
	file int32
	f    features
}

// Index holds the functions of the sources, by their features.
type Index struct {
	files   []string
	ids     map[string]int32
	df      []int32
	holders []holder
	lists   map[int32][]int32
}

// unread is a body before its features have numbers.
type unread struct {
	feats []string
	shape string
}

// Source is a file of a source as it goes into an [Index].
type Source struct {
	Name  string
	Text  string
	funcs []Function
	read  []unread
}

// NewIndex reads the functions of the source files, whose names tell the
// sources apart, and drops their texts. The functions of each are returned by
// its name as well.
func NewIndex(sources []Source) (x *Index, byName map[string][]Function) {
	each(len(sources), func(i int) {
		s := &sources[i]
		s.funcs = Functions(s.Name, s.Text)
		for j := range s.funcs {
			if feats, shape := read(s.funcs[j].body, false); len(feats) >= minFeatures || len(shape) >= minShape {
				s.read = append(s.read, unread{feats: feats, shape: shape})
			}
			s.funcs[j].body = nil // the sources are large: neither tokens nor text are kept
		}
		s.Text = ""
	})
	x = &Index{ids: map[string]int32{}, lists: map[int32][]int32{}}
	byName = map[string][]Function{}
	for i := range sources {
		s := &sources[i]
		x.files = append(x.files, s.Name)
		byName[s.Name] = s.funcs
		for _, p := range s.read {
			f := features{shape: p.shape}
			for _, name := range p.feats {
				id := x.id(name, true)
				f.set = append(f.set, id)
				x.df[id]++
			}
			slices.Sort(f.set)
			for _, name := range windowsOf(p.shape) {
				x.df[x.id(name, true)]++
			}
			x.holders = append(x.holders, holder{int32(i), f}) //nolint:gosec // G115: an index of a slice of files
		}
	}
	for h := range x.holders {
		f := &x.holders[h].f
		for _, id := range x.proposers(f) {
			x.lists[id] = append(x.lists[id], int32(h)) //nolint:gosec // G115: an index of a slice of functions
		}
	}
	return x, byName
}

// id is the number of a feature; -1 for one no source has.
func (x *Index) id(name string, add bool) int32 {
	id, ok := x.ids[name]
	if !ok {
		if !add {
			return -1
		}
		id = int32(len(x.ids)) //nolint:gosec // G115: a count of features
		x.ids[name] = id
		x.df = append(x.df, 0)
	}
	return id
}

func windowsOf(shape string) []string {
	var out []string
	for i := 0; i+shapeWindow <= len(shape); i++ {
		if w := "k" + shape[i:i+shapeWindow]; !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// proposers are the features of f few enough functions share.
func (x *Index) proposers(f *features) []int32 {
	var out []int32
	for _, id := range f.set {
		if id >= 0 && x.df[id] <= maxHolders {
			out = append(out, id)
		}
	}
	for _, w := range windowsOf(f.shape) {
		if id := x.id(w, false); id >= 0 && x.df[id] <= maxHolders {
			out = append(out, id)
		}
	}
	return out
}

// weight is that of a feature: the rarer, the more. One no source has weighs
// as much as one that a single function has.
func (x *Index) weight(id int32) float64 {
	n := int32(0)
	if id >= 0 {
		n = x.df[id]
	}
	return math.Log(float64(len(x.holders)+1) / float64(1+n))
}

// likeness is how like two bodies are, from 0 to 1: the share of the smaller
// one's features the other has, and the longest common order of their
// branches. A part that cannot be compared is left out and the other counts
// for less.
func (x *Index) likeness(a, b *features, unknown int) float64 {
	const alone = 0.75
	feats, shape := -1.0, -1.0
	if len(a.set)+unknown >= minFeatures && len(b.set) >= minFeatures {
		var common, wa, wb float64
		shared := 0
		for i, j := 0, 0; i < len(a.set) && j < len(b.set); {
			switch cmp.Compare(a.set[i], b.set[j]) {
			case 0:
				common += x.weight(a.set[i])
				shared++
				i++
				j++
			case -1:
				i++
			default:
				j++
			}
		}
		for _, id := range a.set {
			wa += x.weight(id)
		}
		wa += float64(unknown) * x.weight(-1)
		for _, id := range b.set {
			wb += x.weight(id)
		}
		feats = 0
		if shared >= 2 {
			feats = common / min(wa, wb)
		}
	}
	if la, lb := len(a.shape), len(b.shape); la >= minShape && lb >= minShape {
		shape = float64(commonOrder(a.shape, b.shape)) / float64(max(la, lb))
	}
	switch {
	case feats < 0 && shape < 0:
		return 0
	case feats < 0:
		if min(len(a.shape), len(b.shape)) < 10 {
			return 0
		}
		return alone * shape
	case shape < 0:
		return alone * feats
	}
	return (feats + shape) / 2
}

// commonOrder is the length of the longest common subsequence.
func commonOrder(a, b string) int {
	row := make([]int, len(b)+1)
	for i := range a {
		before := 0
		for j := range b {
			keep := row[j+1]
			if a[i] == b[j] {
				row[j+1] = before + 1
			} else {
				row[j+1] = max(row[j+1], row[j])
			}
			before = keep
		}
	}
	return row[len(b)]
}

// ByBodies is how many functions of a Go file have their likest body in each
// source file, for the files that are closely parallel to it.
func (x *Index) ByBodies(goFile []Function) map[string]int {
	type pair struct{ file, function int32 }
	taken := map[pair]bool{}
	for _, f := range goFile {
		if best := x.likest(f.body); best >= 0 {
			taken[pair{x.holders[best].file, best}] = true
		}
	}
	count := map[string]int{}
	for p := range taken {
		count[x.files[p.file]]++
	}
	for file, n := range count {
		if n < likeBodies {
			delete(count, file)
		}
	}
	return count
}

// likest is the function of the sources a body is most like, -1 for none.
func (x *Index) likest(body []token) int32 {
	feats, shape := read(body, true)
	if len(feats) < minFeatures && len(shape) < minShape {
		return -1
	}
	f := features{shape: shape}
	unknown := 0
	for _, name := range feats {
		if id := x.id(name, false); id >= 0 {
			f.set = append(f.set, id)
		} else {
			unknown++
		}
	}
	slices.Sort(f.set)
	score := map[int32]float64{}
	for _, id := range x.proposers(&f) {
		w := x.weight(id)
		for _, h := range x.lists[id] {
			score[h] += w
		}
	}
	candidates := make([]int32, 0, len(score))
	for h := range score {
		candidates = append(candidates, h)
	}
	slices.SortFunc(candidates, func(a, b int32) int { return cmp.Or(cmp.Compare(score[b], score[a]), cmp.Compare(a, b)) })
	best, most := int32(-1), 0.0
	for _, h := range candidates[:min(len(candidates), maxCandidates)] {
		if l := x.likeness(&f, &x.holders[h].f, unknown); l >= likeness && l > most {
			best, most = h, l
		}
	}
	return best
}

// each calls f with 0 to n-1, on every processor.
func each(n int, f func(i int)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < n; i = int(next.Add(1)) - 1 {
				f(i)
			}
		})
	}
	wg.Wait()
}
