// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ordered_test

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/internal/ordered"
)

func keys(m *ordered.Map[string, int]) []string { return slices.Collect(m.Keys()) }

func TestMapKeepsTheOrderOfTheFirstSet(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	for i, k := range []string{"c", "a", "b"} {
		m.Set(k, i)
	}
	m.Set("a", 9)
	if got, want := keys(&m), []string{"c", "a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	if got, want := slices.Collect(m.Values()), []int{0, 9, 2}; !slices.Equal(got, want) {
		t.Fatalf("values %v, want %v", got, want)
	}
	if v, ok := m.Delete("c"); !ok || v != 0 {
		t.Fatalf("Delete = %d, %v", v, ok)
	}
	m.Set("c", 3)
	if got, want := keys(&m), []string{"a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v after a delete and a set, want %v", got, want)
	}
	if v, ok := m.Get("c"); !ok || v != 3 || !m.Has("b") || m.Len() != 3 {
		t.Fatalf("Get %d, %v; Len %d", v, ok, m.Len())
	}
}

func TestZeroMapIsEmpty(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	if _, ok := m.Get("a"); ok || m.Has("a") || m.Len() != 0 || len(keys(&m)) != 0 {
		t.Fatal("the zero map holds something")
	}
	if _, ok := m.Delete("a"); ok {
		t.Fatal("the zero map deleted something")
	}
}

// TestMapMayChangeInTheLoop: the loop leaves out what was deleted before its
// turn, a key set again included, and what was added.
func TestMapMayChangeInTheLoop(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	for _, k := range []string{"a", "b", "c", "d"} {
		m.Set(k, 1)
	}
	var seen []string
	for k, v := range m.All() {
		seen = append(seen, k)
		if k == "a" {
			m.Delete("a")
			m.Delete("b")
			m.Delete("c")
			m.Set("c", 1)
			m.Set("d", 2)
			m.Set("e", 1)
		}
		if k == "d" && v != 2 {
			t.Errorf("d = %d, want the value set meanwhile", v)
		}
	}
	if want := []string{"a", "d"}; !slices.Equal(seen, want) {
		t.Fatalf("seen %v, want %v", seen, want)
	}
	if got, want := keys(&m), []string{"d", "c", "e"}; !slices.Equal(got, want) {
		t.Fatalf("keys %v, want %v", got, want)
	}
	for range m.All() {
		break
	}
	for range m.Keys() {
		break
	}
	for range m.Values() {
		break
	}
}

func TestCloneIsItsOwnMap(t *testing.T) {
	t.Parallel()
	var m ordered.Map[string, int]
	m.Set("b", 1)
	m.Set("a", 2)
	c := m.Clone()
	c.Delete("b")
	c.Set("z", 3)
	if got := keys(&m); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("the clone changed the map: %v", got)
	}
	if got := keys(c); !slices.Equal(got, []string{"a", "z"}) {
		t.Fatalf("clone %v", got)
	}
}
