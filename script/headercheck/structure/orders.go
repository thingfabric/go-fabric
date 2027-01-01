// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import "strings"

// A list says something of its origin only where its order is nobody's but the
// source's. A step from one member to the next is therefore looked up: in the
// data model, whose lists every implementation has in their order; in the
// files of the other project, which has a protocol's order from the protocol
// too; and in the source itself, where an idiom is in many files.

// Orders are the lists of names a data model gives, each in its order.
type Orders struct {
	at map[uint64][][2]int32 // the lists that have a name, and its place in each
}

// NewOrders reads every list of named things of a JSON document.
func NewOrders(model any) *Orders {
	o := &Orders{at: map[uint64][][2]int32{}}
	n := int32(0)
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		case []any:
			n++
			list := n
			for i, x := range v {
				names := []any{x}
				if m, ok := x.(map[string]any); ok {
					names = []any{m["name"], m["title"]} // a feature has both
				}
				for _, n := range names {
					name, _ := n.(string)
					if w := nameWords(name); len(w) > 0 {
						key := hashWords(w)
						o.at[key] = append(o.at[key], [2]int32{list, int32(i)}) //nolint:gosec // G115: far below the limit
					}
				}
				walk(x)
			}
		}
	}
	walk(model)
	return o
}

// steps reports whether a list of the model has the names of a before those
// of b.
func (o *Orders) steps(a, b *Member) bool {
	for _, x := range a.names() {
		for _, y := range b.names() {
			if o.before(x, y) {
				return true
			}
		}
	}
	return false
}

// Before reports whether a list of the model has the name a before the name b,
// close to it.
func (o *Orders) Before(a, b string) bool {
	x, y := nameWords(a), nameWords(b)
	return len(x) > 0 && len(y) > 0 && o.before(hashWords(x), hashWords(y))
}

// names are the names a member goes by, a string included.
func (m *Member) names() []uint64 {
	if w := nameWords(m.Text); len(w) > 0 && !m.name {
		return []uint64{hashWords(w)}
	}
	return m.keysOf()
}

func (o *Orders) before(a, b uint64) bool {
	for _, x := range o.at[a] {
		for _, y := range o.at[b] {
			if x[0] == y[0] && x[1] < y[1] && y[1] <= x[1]+reach {
				return true
			}
		}
	}
	return false
}

type step struct{ a, b uint64 }

// Steps are the files of the sources that have the steps of a set of lists.
type Steps struct {
	files map[step][]int32
	of    []int // the project of a file
}

// keysOf are the names a member goes by.
func (m *Member) keysOf() []uint64 {
	if m.Short != 0 && m.Short != m.Key {
		return []uint64{m.Key, m.Short}
	}
	return []uint64{m.Key}
}

// NewSteps collects the steps of lists that are to be looked up; project is
// that of each file that is counted later.
func NewSteps(lists []List, project []int) *Steps {
	s := &Steps{files: map[step][]int32{}, of: project}
	for i := range lists {
		p := lists[i].Pairs
		for j := 1; j < len(p); j++ {
			for _, st := range stepsOf(&p[j-1], &p[j]) {
				s.files[st] = nil
			}
		}
	}
	return s
}

func stepsOf(a, b *Pair) []step {
	from, to := a.Source.keysOf(), b.Source.keysOf()
	out := make([]step, 0, len(from)*len(to))
	for _, x := range from {
		for _, y := range to {
			out = append(out, step{x, y})
		}
	}
	return out
}

// reach is how far apart two members of a step stand at most.
const reach = 4

// Seen are the steps of a file.
type Seen map[step]bool

// Seen returns the steps to look up that a file has.
func (s *Steps) Seen(m *[Kinds][]Member) Seen {
	out := Seen{}
	for k := range m {
		list := m[k]
		for i := range list {
			for j := i + 1; j < len(list) && j <= i+reach; j++ {
				for _, x := range list[i].keysOf() {
					for _, y := range list[j].keysOf() {
						if _, ok := s.files[step{x, y}]; ok {
							out[step{x, y}] = true
						}
					}
				}
			}
		}
	}
	return out
}

// Add records the steps of the file with this number.
func (s *Steps) Add(file int, seen Seen) {
	for st := range seen {
		s.files[st] = append(s.files[st], int32(file)) //nolint:gosec // G115: far below the limit
	}
}

const (
	commonShare = 0.1 // of the weight of a step a protocol gives
	idiomFiles  = 40  // of a source, from which on a step is an idiom of it
	otherShare  = 0.4 // of the steps, from which on a file of another project has the list
)

// Weigh takes the weight from every member whose place after the one before is
// not the source's own, and returns the number of the others.
func (s *Steps) Weigh(l *List, project int, model *Orders) int {
	n := len(l.Pairs) - 1
	others := map[int32]int{} // the steps a file of another project has
	for j := 1; j <= n; j++ {
		has := map[int32]bool{}
		for _, st := range stepsOf(&l.Pairs[j-1], &l.Pairs[j]) {
			for _, f := range s.files[st] {
				if independent(s.of[f], project) && !has[f] {
					has[f] = true
					others[f]++
				}
			}
		}
	}
	own := 0
	for j := 1; j <= n; j++ {
		a, b := &l.Pairs[j-1], &l.Pairs[j]
		common := model.steps(&a.Mine, &b.Mine) || model.steps(&a.Source, &b.Source)
		for _, st := range stepsOf(&l.Pairs[j-1], &l.Pairs[j]) {
			files := s.files[st]
			common = common || len(files) >= idiomFiles
			for _, f := range files {
				common = common || float64(others[f]) >= otherShare*float64(n) && others[f] > 1
			}
		}
		if !common {
			own++
			continue
		}
		l.Bits -= (1 - commonShare) * l.Pairs[j].Bits
		l.Pairs[j].Bits *= commonShare
	}
	return own
}

// independent reports whether a list of project says something of the protocol
// when a file of the other project has it too: matterjs-server is written with
// matter.js and has its names.
func independent(other, project int) bool {
	const chip = 1
	return other != project && (other == chip || project != 0)
}

// Sorted reports whether the members of a list stand in the order of the
// alphabet, which is nobody's, whatever separates the words of a name.
func Sorted(pairs []Pair) bool {
	for i := 1; i < len(pairs); i++ {
		if sortKey(pairs[i-1].Mine.Text) > sortKey(pairs[i].Mine.Text) {
			return false
		}
	}
	return true
}

var separators = strings.NewReplacer("_", "", "-", "")

func sortKey(name string) string { return separators.Replace(strings.ToLower(name)) }

// Distinct is the number of members of pairs that differ.
func Distinct(pairs []Pair) int { return distinct(pairs) }
