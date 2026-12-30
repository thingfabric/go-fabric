// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/parity"
)

// TestBaseIsModelledWhole: a base decoded into the shape of this package and
// written back is the base, so that a merge drops nothing.
func TestBaseIsModelledWhole(t *testing.T) {
	b, err := DecodeBase(parity.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Encode(map[string]any{"clusters": b.Clusters, "deviceTypes": b.DeviceTypes})
	if err != nil {
		t.Fatal(err)
	}
	var want, have map[string]any
	for data, into := range map[*[]byte]*map[string]any{ptr(parity.SchemaJSON()): &want, &got: &have} {
		d := json.NewDecoder(bytes.NewReader(*data))
		d.UseNumber()
		if err := d.Decode(into); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"clusters", "deviceTypes"} {
		a, b := want[key].([]any), have[key].([]any)
		for i := range a {
			if !reflect.DeepEqual(a[i], b[i]) {
				t.Errorf("%s[%d] does not survive: %v", key, i, a[i].(map[string]any)["name"])
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }

// TestQualityText holds the letters and their order to every attribute of the
// base that states its quality.
func TestQualityText(t *testing.T) {
	b, err := DecodeBase(parity.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range b.Clusters {
		for _, a := range c.Attributes {
			if a.Quality == "" {
				continue
			}
			n++
			if got, err := QualityText(a.Effective.Quality); err != nil || got != a.Quality {
				t.Errorf("%s.%s: %q, %v, want %q", c.Name, a.Name, got, err, a.Quality)
			}
		}
	}
	if n == 0 {
		t.Fatal("no quality compared")
	}
}

func merged(t *testing.T, version string) *Base {
	t.Helper()
	data, err := Snapshot(version)
	if err != nil {
		t.Fatal(err)
	}
	b, err := DecodeBase(data)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReferencesResolve: a requirement, a response and an attribute order of a
// merged snapshot name something the snapshot has. Merge itself holds the types.
func TestReferencesResolve(t *testing.T) {
	for _, version := range Versions() {
		b := merged(t, version)
		for _, c := range b.Clusters {
			ids := []uint32{}
			for _, a := range c.Attributes {
				ids = append(ids, a.ID)
			}
			for _, id := range ids {
				if !slices.Contains(c.AttributeOrder, id) {
					t.Errorf("%s: %s orders its attributes without 0x%04X", version, c.Name, id)
				}
			}
			for _, id := range c.AttributeOrder {
				if id < firstGlobalAttribute && !slices.Contains(ids, id) {
					t.Errorf("%s: %s orders the attribute 0x%04X, which it does not have", version, c.Name, id)
				}
			}
			for _, e := range c.Commands {
				if r := e.Effective.Response; r != "" && r != "status" && !slices.ContainsFunc(c.Commands, func(q *Element) bool { return q.Name == r }) {
					t.Errorf("%s: %s.%s is answered by %s, which the cluster does not have", version, c.Name, e.Name, r)
				}
			}
		}
		for _, d := range b.DeviceTypes {
			for _, r := range d.Effective.Requirements {
				switch r.Element {
				case "serverCluster", "clientCluster":
					if !slices.ContainsFunc(b.Clusters, func(c *Cluster) bool { return c.ID == *r.ID && c.Name == r.Name }) {
						t.Errorf("%s: %s requires the cluster %s, which the version does not have", version, d.Name, r.Name)
					}
				case "deviceType":
					if !slices.ContainsFunc(b.DeviceTypes, func(q *DeviceType) bool { return q.ID == *r.ID }) {
						t.Errorf("%s: %s requires the device type %s, which the version does not have", version, d.Name, r.Name)
					}
				}
			}
		}
	}
}

// TestSourcesAreComplete: a changed element differs from the base only in what
// its sources name, and a new one names where it is from.
func TestSourcesAreComplete(t *testing.T) {
	base, err := DecodeBase(parity.SchemaJSON())
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range Versions() {
		o, err := LoadOverlay(version)
		if err != nil {
			t.Fatal(err)
		}
		check := func(path string, was, is any, src Sources) {
			if src["*"] == "" {
				t.Errorf("%s: %s does not say where it is from", version, path)
			}
			if src["*"] != "base" {
				return
			}
			for _, key := range differing(t, was, is) {
				if !named(src, key) {
					t.Errorf("%s: %s differs from the base in %s and names no source for it", version, path, key)
				}
			}
		}
		for _, c := range o.Clusters {
			b := base.Cluster(c.Name)
			if c.New {
				b = &Cluster{}
			} else if c.Revision != 0 && c.Sources["revision"] == "" {
				t.Errorf("%s: the revision of %s has no source", version, c.Name)
			}
			for _, f := range c.Features {
				i := slices.IndexFunc(b.Features, func(q *Feature) bool { return q.Bit == f.Bit })
				check(c.Name+"."+f.Name, at(b.Features, i), f, f.Sources)
			}
			for _, lists := range [][2][]*Element{{b.Attributes, c.Attributes}, {b.Commands, c.Commands}, {b.Events, c.Events}} {
				for _, e := range lists[1] {
					i := slices.IndexFunc(lists[0], func(q *Element) bool { return elementKey(q) == elementKey(e) })
					check(c.Name+"."+e.Name, at(lists[0], i), e, e.Sources)
				}
			}
			for _, d := range c.Datatypes {
				i := slices.IndexFunc(b.Datatypes, func(q *Datatype) bool { return q.Name == d.Name })
				check(c.Name+"."+d.Name, at(b.Datatypes, i), d, d.Sources)
			}
		}
		for _, d := range o.DeviceTypes {
			i := slices.IndexFunc(base.DeviceTypes, func(q *DeviceType) bool { return q.ID == d.ID })
			check(d.Name, at(base.DeviceTypes, i), d, d.Sources)
		}
	}
}

func at[T any](list []*T, i int) *T {
	if i < 0 {
		return nil
	}
	return list[i]
}

// differing lists where two values differ, by the name of the aspect.
func differing(t *testing.T, was, is any) []string {
	t.Helper()
	var a, b any
	for from, into := range map[*any]*any{&was: &a, &is: &b} {
		data, err := json.Marshal(*from)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatal(err)
		}
	}
	var out []string
	var walk func(path string, a, b any)
	walk = func(path string, a, b any) {
		m, okA := a.(map[string]any)
		n, okB := b.(map[string]any)
		if okA && okB {
			keys := map[string]bool{}
			for _, x := range []map[string]any{m, n} {
				for k := range x {
					keys[k] = true
				}
			}
			for k := range keys {
				if k != "sources" {
					walk(strings.TrimPrefix(path+"."+k, "."), m[k], n[k])
				}
			}
			return
		}
		l, okA := a.([]any)
		q, okB := b.([]any)
		if (okA || a == nil) && (okB || b == nil) && (strings.HasSuffix(path, "fields") || strings.HasSuffix(path, "requirements")) {
			byName := map[string][2]any{}
			for side, list := range [][]any{l, q} {
				for _, e := range list {
					m := e.(map[string]any)
					key := m["name"].(string)
					if el, ok := m["element"].(string); ok {
						key += "|" + el
					}
					pair := byName[key]
					pair[side] = e
					byName[key] = pair
				}
			}
			for name, pair := range byName {
				name, _, _ = strings.Cut(name, "|")
				walk(path+"."+name, pair[0], pair[1])
			}
			return
		}
		if !reflect.DeepEqual(a, b) {
			out = append(out, path)
		}
	}
	walk("", a, b)
	return out
}

// named reports whether the sources name an aspect of the encoded form, which
// has each aspect twice (the text and the resolved layer).
func named(src Sources, path string) bool {
	path = strings.TrimPrefix(path, "effective.")
	for key := range src {
		k := strings.NewReplacer("requirements.", "", "fields.", "", "conditions.", "conditions").Replace(key)
		p := strings.NewReplacer("requirements.", "", "fields.", "").Replace(path)
		if strings.HasPrefix(p, k) || strings.HasPrefix(k, p) {
			return true
		}
		for aspect, of := range map[string][]string{
			"type": {"metatype", "primitive", "scope", "entry"}, "quality": {"quality"}, "access": {"access"}, "conditions": {"conditions"},
		} {
			head, leaf, _ := cutLast(p)
			keyHead, keyLeaf, _ := cutLast(k)
			if strings.HasPrefix(keyLeaf, aspect) && head == keyHead && slices.Contains(of, leaf) ||
				strings.HasPrefix(k, aspect) && strings.HasPrefix(p, aspect) {
				return true
			}
		}
	}
	return false
}

func cutLast(s string) (head, leaf string, ok bool) {
	i := strings.LastIndex(s, ".")
	if i < 0 {
		return "", s, false
	}
	return s[:i], s[i+1:], true
}

// TestTextOfTheFiles: prose stands in a reason or a note only, the words of this
// package, and nothing has the key of a description.
func TestTextOfTheFiles(t *testing.T) {
	prose := regexp.MustCompile(`[A-Za-z]{2,}(?:[,;]? [A-Za-z]{2,}){3}`)
	entries, err := files.ReadDir(".")
	if err != nil || len(entries) == 0 {
		t.Fatalf("%d files, %v", len(entries), err)
	}
	for _, e := range entries {
		data, err := files.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		var tree any
		if err := json.Unmarshal(data, &tree); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		var walk func(at, key string, v any)
		walk = func(at, key string, v any) {
			switch v := v.(type) {
			case map[string]any:
				for k, x := range v {
					if l := strings.ToLower(k); strings.Contains(l, "description") || l == "summary" || l == "details" {
						t.Errorf("%s: %s has the key %s", e.Name(), at, k)
					}
					walk(at+"."+k, k, x)
				}
			case []any:
				for _, x := range v {
					walk(at, key, x)
				}
			case string:
				if key != "reason" && key != "note" && prose.MatchString(v) {
					t.Errorf("%s: %s is prose: %q", e.Name(), at, v)
				}
			}
		}
		walk("", "", tree)
	}
}
