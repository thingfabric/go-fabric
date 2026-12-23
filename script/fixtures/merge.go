// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// state is one version of the fixtures: the golden file's bytes and the PICS
// slices by path.
type state struct {
	golden []byte
	slices map[string]string
}

// group is one group's artefact.
type group struct {
	name string
	state
}

// result is a merge: the fixtures after it, what it did, and what it could
// not decide. With a conflict the state is empty.
type result struct {
	state
	// changes and conflicts are lines for the reader, sorted.
	changes, conflicts []string
	// measured counts, per group, the entries that differ from the run's
	// commit; present the measured ones the tree already has.
	measured map[string]int
	present  int
}

// outcomes are the golden file's sections that say what a run found for a
// case. A case is in one of them, a per-endpoint case under <id>@ep<N> in the
// first; they are taken together, by case.
var outcomes = []string{"cases", "notApplicable", "hostSkipped", "failed"}

// merge applies to ours what the groups measured against base.
func merge(base, ours state, groups []group) (*result, error) {
	baseG, err := parseGolden(base.golden)
	if err != nil {
		return nil, fmt.Errorf("the run commit's golden file: %w", err)
	}
	oursG, err := parseGolden(ours.golden)
	if err != nil {
		return nil, fmt.Errorf("the working tree's golden file: %w", err)
	}
	res := &result{measured: map[string]int{}}
	groupsG := make([]version, len(groups))
	groupsS := make([]version, len(groups))
	order := oursG.order
	for i, g := range groups {
		gg, err := parseGolden(g.golden)
		if err != nil {
			return nil, fmt.Errorf("group %s's golden file: %w", g.name, err)
		}
		groupsG[i], groupsS[i] = version{g.name, gg.units()}, version{g.name, g.slices}
		order = mergeOrder(order, gg.order)
	}
	units := res.mergeUnits(baseG.units(), oursG.units(), groupsG)
	res.slices = res.mergeUnits(base.slices, ours.slices, groupsS)
	slices.Sort(res.changes)
	slices.Sort(res.conflicts)
	if len(res.conflicts) > 0 {
		res.state = state{}
		return res, nil
	}
	if maps.Equal(units, oursG.units()) {
		res.golden = ours.golden
		return res, nil
	}
	res.golden, err = renderGolden(units, order)
	return res, err
}

// version is one group's entries.
type version struct {
	name    string
	entries map[string]string
}

// mergeUnits is the three-way merge, entry by entry; an entry a map lacks
// does not exist in that version.
func (r *result) mergeUnits(base, ours map[string]string, groups []version) map[string]string {
	out := maps.Clone(ours)
	all := map[string]bool{}
	for k := range base {
		all[k] = true
	}
	for _, g := range groups {
		for k := range g.entries {
			all[k] = true
		}
	}
	for k := range all {
		was := entry(base, k)
		var got *string
		var by []string
		clash := false
		for _, g := range groups {
			v := entry(g.entries, k)
			if equal(v, was) {
				continue
			}
			r.measured[g.name]++
			clash = clash || len(by) > 0 && !equal(v, got)
			got, by = v, append(by, g.name)
		}
		now := entry(ours, k)
		switch {
		case len(by) == 0:
		case clash:
			r.conflicts = append(r.conflicts, fmt.Sprintf("%s: the groups %s measured it differently", label(k), strings.Join(by, ", ")))
		case equal(now, got):
			r.present++
		case !equal(now, was):
			r.conflicts = append(r.conflicts, fmt.Sprintf("%s: changed on the branch since the run's commit, and by %s", label(k), strings.Join(by, ", ")))
		case got == nil:
			delete(out, k)
			r.changes = append(r.changes, "removed "+label(k)+" ("+by[0]+")")
		default:
			out[k] = *got
			r.changes = append(r.changes, "set "+label(k)+" ("+by[0]+")")
		}
	}
	return out
}

func entry(m map[string]string, k string) *string {
	if v, ok := m[k]; ok {
		return &v
	}
	return nil
}

func equal(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// --- the golden file --------------------------------------------------------------

// golden is the golden file by section: an object's entries, or the one value
// of a section that is no object.
type golden struct {
	order   []string
	entries map[string]map[string]json.RawMessage
	values  map[string]json.RawMessage
}

// parseGolden reads a golden file; the sections keep their order.
func parseGolden(data []byte) (*golden, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, err
	}
	g := &golden{entries: map[string]map[string]json.RawMessage{}, values: map[string]json.RawMessage{}}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("section name %v", tok)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		g.order = append(g.order, name)
		if raw[0] != '{' {
			if slices.Contains(outcomes, name) {
				return nil, fmt.Errorf("section %q is no object", name)
			}
			g.values[name] = raw
			continue
		}
		m := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		g.entries[name] = m
	}
	return g, nil
}

// unitEntry is one entry of a section inside a unit. Key is empty for a
// section that is no object.
type unitEntry struct {
	Section string          `json:"section"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
}

// units are the golden file's entries as the merge takes them: a case's
// entries of every section of outcomes together, every other entry alone. The
// value is the entries' canonical encoding.
func (g *golden) units() map[string]string {
	units := map[string][]unitEntry{}
	for section, m := range g.entries {
		for key, v := range m {
			name := section + " " + key
			if slices.Contains(outcomes, section) {
				id, _, _ := strings.Cut(key, "@")
				name = "case " + id
			}
			units[name] = append(units[name], unitEntry{section, key, v})
		}
	}
	for section, v := range g.values {
		units[section] = []unitEntry{{Section: section, Value: v}}
	}
	out := make(map[string]string, len(units))
	for name, es := range units {
		slices.SortFunc(es, func(a, b unitEntry) int {
			return strings.Compare(a.Section+"\x00"+a.Key, b.Section+"\x00"+b.Key)
		})
		out[name] = string(encode(es, ""))
	}
	return out
}

// renderGolden writes the units as the golden file's own writer does
// (internal/chiptool saveGolden): two spaces of indent, '&', '<' and '>'
// literal, the entries of a section sorted. A section without an entry is
// left out.
func renderGolden(units map[string]string, order []string) ([]byte, error) {
	sections := map[string]map[string]json.RawMessage{}
	values := map[string]json.RawMessage{}
	for name, u := range units {
		var es []unitEntry
		if err := json.Unmarshal([]byte(u), &es); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, e := range es {
			if e.Key == "" {
				values[e.Section] = e.Value
				continue
			}
			if sections[e.Section] == nil {
				sections[e.Section] = map[string]json.RawMessage{}
			}
			sections[e.Section][e.Key] = e.Value
		}
	}
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, name := range order {
		var v []byte
		switch {
		case sections[name] != nil:
			v = encode(sections[name], "")
		case values[name] != nil:
			v = values[name]
		default:
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(encode(name, ""))
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	if first {
		return nil, errors.New("the merged golden file is empty")
	}
	return append(encode(json.RawMessage(b.Bytes()), "  "), '\n'), nil
}

// encode is v as JSON without HTML escaping, compact with an empty indent.
func encode(v any, indent string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		// Strings, and raw messages a decoder has read.
		panic(fmt.Sprintf("encode a parsed value: %v", err))
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// mergeOrder adds the sections of theirs that have lacks, each behind the
// one it follows there.
func mergeOrder(have, theirs []string) []string {
	out := slices.Clone(have)
	at := 0
	for _, name := range theirs {
		if i := slices.Index(out, name); i >= 0 {
			at = i + 1
			continue
		}
		out = slices.Insert(out, at, name)
		at++
	}
	return out
}

// label names an entry in a report.
func label(k string) string { return strings.TrimPrefix(k, testdata+"/") }

func sortedKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }
