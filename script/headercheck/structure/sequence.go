// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// Weights are how much a member says, in bits: the rarer it is among the files
// of the module and of the sources, the more.
type Weights struct {
	files [Kinds]map[uint64]int32
	n     int
}

// NewWeights begins the count.
func NewWeights() *Weights {
	w := &Weights{}
	for k := range w.files {
		w.files[k] = map[uint64]int32{}
	}
	return w
}

// Add counts the members of one more file.
func (w *Weights) Add(m *[Kinds][]Member) {
	w.n++
	for k, list := range m {
		seen := map[uint64]bool{}
		for i := range list {
			for _, key := range [...]uint64{list[i].Key, list[i].Short} {
				if key != 0 && !seen[key] {
					seen[key] = true
					w.files[k][key]++
				}
			}
		}
	}
}

// maxBits is the weight of a member no other file has.
const maxBits = 10

func (w *Weights) bits(k Kind, key uint64) float64 {
	if key == 0 {
		return maxBits
	}
	n := w.files[k][key]
	if k != Values { // a name that is declared here is called there
		n = max(n, w.files[Declared][key], w.files[Calls][key])
	}
	return min(maxBits, math.Log2(float64(w.n+1)/float64(n+1)))
}

func (w *Weights) of(k Kind, a, b *Member) float64 {
	switch {
	case a.Key == b.Key:
		return w.bits(k, a.Key)
	case a.Short != 0 && (a.Short == b.Short || a.Short == b.Key):
		return w.bits(k, a.Short)
	}
	return w.bits(k, b.Short)
}

// List is a list of a file found in a source file in the same order.
type List struct {
	Mine   string // the module's file
	Source string // the source file
	Kind   Kind
	Pairs  []Pair
	// Bits is what the members say together, less for the ones between them.
	Bits float64
}

// Pair is a member and the source's.
type Pair struct {
	Mine, Source Member
	Bits         float64
}

type spot struct {
	file, at int32
}

// Finder finds the lists of the module's files in those of the sources.
type Finder struct {
	files   []string
	members [][Kinds][]Member
	weights *Weights
	// byName are the places of an informative name, byValues of three values
	// in a row.
	byName   map[uint64][]spot
	byValues map[uint64][]spot
}

const (
	seedBits  = 5   // of a name that is looked up
	rareBits  = 7   // of a value that is looked up alone
	seedSpots = 120 // a name with more places is none
	window    = 40  // members between two that belong together
)

// NewFinder indexes the module's files.
func NewFinder(files []string, members [][Kinds][]Member, weights *Weights) *Finder {
	f := &Finder{files: files, members: members, weights: weights, byName: map[uint64][]spot{}, byValues: map[uint64][]spot{}}
	for i, own := range members {
		for _, k := range [...]Kind{Declared, Calls} {
			list := own[k]
			for at := range list {
				m := &list[at]
				for _, key := range [...]uint64{m.Key, m.Short} {
					if key != 0 && weights.bits(k, key) >= seedBits {
						f.byName[key] = append(f.byName[key], spot{int32(i)<<1 | int32(k), int32(at)}) //nolint:gosec // G115: far below the limit
					}
				}
			}
		}
		list := own[Values]
		for at := range list {
			if key := list[at].Key; weights.bits(Values, key) >= rareBits {
				f.byValues[key] = append(f.byValues[key], spot{int32(i), int32(at)}) //nolint:gosec // G115: far below the limit
			}
		}
		for at := 0; at+2 < len(list); at++ {
			key := threeValues(list[at:])
			f.byValues[key] = append(f.byValues[key], spot{int32(i), int32(at)}) //nolint:gosec // G115: far below the limit
		}
	}
	return f
}

func threeValues(list []Member) uint64 {
	h := list[0].Key
	h = h*1099511628211 ^ list[1].Key
	return h*1099511628211 ^ list[2].Key
}

type hit struct{ mine, source int32 }

// Find returns the lists of the source file called name with at least bits of
// weight and want members that differ. skip leaves a file of the module out.
func (f *Finder) Find(name string, m *[Kinds][]Member, bits float64, want int, skip func(file string) bool) []List {
	var out []List
	for k := Declared; k < Kinds; k++ {
		hits := map[int32][]hit{}
		add := func(spots []spot, at int) {
			if len(spots) <= seedSpots {
				for _, s := range spots {
					hits[s.file] = append(hits[s.file], hit{s.at, int32(at)}) //nolint:gosec // G115: far below the limit
				}
			}
		}
		list := m[k]
		if k == Values {
			for at := range list {
				add(f.byValues[list[at].Key], at)
				if at+2 < len(list) {
					add(f.byValues[threeValues(list[at:])], at)
				}
			}
		} else {
			for at := range list {
				add(f.byName[list[at].Key], at)
				if s := list[at].Short; s != 0 && s != list[at].Key {
					add(f.byName[s], at)
				}
			}
		}
		for key, spots := range hits {
			file, mine := key, Values
			if k != Values {
				file, mine = key>>1, Kind(key&1) //nolint:gosec // G115: one bit
			}
			if len(spots) < 2 && k != Values || skip(f.files[file]) {
				continue
			}
			for _, l := range f.align(spots, f.members[file][mine], list, mine, bits, want) {
				l.Mine, l.Source = f.files[file], name
				out = append(out, l)
			}
		}
	}
	return out
}

// align follows the hits of two files and aligns the members around each
// bundle of them.
func (f *Finder) align(hits []hit, mine, source []Member, k Kind, bits float64, want int) []List {
	slices.SortFunc(hits, func(a, b hit) int { return cmp.Or(cmp.Compare(a.source, b.source), cmp.Compare(a.mine, b.mine)) })
	var out []List
	used := make([]bool, len(hits))
	for i := range hits {
		if used[i] {
			continue
		}
		loM, hiM, loS, hiS := hits[i].mine, hits[i].mine, hits[i].source, hits[i].source
		sum, n := 0.0, 0
		last := int32(-1)
		for j := i; j < len(hits); j++ {
			h := hits[j]
			if h.source > hiS+window {
				break
			}
			if used[j] || h.mine < loM-window || h.mine > hiM+window || hiS-loS > 400 {
				continue
			}
			used[j] = true
			loM, hiM, hiS = min(loM, h.mine), max(hiM, h.mine), h.source
			if h.source != last {
				sum += f.weights.bits(k, source[h.source].Key)
				n++
				last = h.source
			}
		}
		if k != Values && (n < 3 || sum < bits/2) {
			continue
		}
		margin := int32(24)
		a, b := mine[max(0, loM-margin):min(int32(len(mine)), hiM+margin+3)], source[max(0, loS-margin):min(int32(len(source)), hiS+margin+3)] //nolint:gosec // G115: far below the limit
		if l := f.local(a, b, k); l.Bits >= bits && distinct(l.Pairs) >= want {
			out = append(out, l)
		}
	}
	return out
}

func distinct(pairs []Pair) int {
	seen := map[uint64]bool{}
	for i := range pairs {
		seen[pairs[i].Mine.Key] = true
	}
	return len(seen)
}

// skipBits is what a member between two costs.
const skipBits = 1.2

// local is the best run of members both sides have in the same order.
func (f *Finder) local(a, b []Member, k Kind) List {
	w := len(b) + 1
	score := make([]float32, (len(a)+1)*w)
	from := make([]uint8, len(score)) // 0 begins, 1 pair, 2 skip mine, 3 skip source
	best, at := float32(0), 0
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			c := i*w + j
			s, d := float32(0), uint8(0)
			if a[i-1].equal(&b[j-1]) {
				if v := score[c-w-1] + float32(f.weights.of(k, &a[i-1], &b[j-1])); v > s {
					s, d = v, 1
				}
			}
			if v := score[c-w] - skipBits; v > s {
				s, d = v, 2
			}
			if v := score[c-1] - skipBits; v > s {
				s, d = v, 3
			}
			score[c], from[c] = s, d
			if s > best {
				best, at = s, c
			}
		}
	}
	l := List{Kind: k, Bits: float64(best)}
	for at > 0 && from[at] != 0 {
		switch from[at] {
		case 1:
			i, j := at/w-1, at%w-1
			l.Pairs = append(l.Pairs, Pair{a[i], b[j], f.weights.of(k, &a[i], &b[j])})
			at -= w + 1
		case 2:
			at -= w
		case 3:
			at--
		}
	}
	slices.Reverse(l.Pairs)
	if k == Values {
		l.countOff()
	}
	return l
}

// countOff takes the weight from the numbers that only go on counting: 2, 3,
// 4 or 10, 20, 30.
func (l *List) countOff() {
	p := l.Pairs
	for i := 1; i < len(p); i++ {
		a, b := p[i-1].Mine.number, p[i].Mine.number
		if p[i].Mine.Key == p[i-1].Mine.Key || b-a == 1 && a >= 0 && strings.Trim(p[i].Mine.Text, "0123456789xXabcdefABCDEF") == "" ||
			i > 1 && b > a && a-p[i-2].Mine.number == b-a {
			l.Bits -= p[i].Bits
			p[i].Bits = 0
		}
	}
	l.Pairs = slices.DeleteFunc(p, func(q Pair) bool { return q.Bits == 0 })
}
