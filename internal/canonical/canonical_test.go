// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package canonical_test

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/internal/canonical"
)

type (
	item struct {
		ID     uint8
		Name   string
		hidden []int
		Decode func()
		Next   *item
		Value  any
	}
	number float64
)

// TestText holds the form: field order, map order, pointers, interfaces,
// functions and zero fields.
func TestText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in   any
		want string
	}{
		{nil, "null"},
		{(*item)(nil), "null"},
		{item{}, "{}"},
		{&item{ID: 1, Name: `a"b`, hidden: []int{-1, 2}}, `{"ID":1,"Name":"a\"b","hidden":[-1,2]}`},
		{item{Decode: func() {}, Next: &item{ID: 2}}, `{"Decode":"func","Next":{"ID":2}}`},
		{item{Value: number(0.5)}, `{"Value":{"canonical_test.number":0.5}}`},
		{map[string]bool{"b": true, "a": false}, `[["a",false],["b",true]]`},
		{map[uint8]struct{}{2: {}}, `[[2,{}]]`},
	} {
		if got := canonical.Text(c.in); got != c.want {
			t.Errorf("Text(%#v) = %s, want %s", c.in, got, c.want)
		}
	}
	if canonical.Digest(item{ID: 1}) == canonical.Digest(item{ID: 2}) {
		t.Error("two values with one digest")
	}
}

// TestTextRefuses holds that a value without a canonical form panics.
func TestTextRefuses(t *testing.T) {
	t.Parallel()
	loop := &item{}
	loop.Next = loop
	for name, v := range map[string]any{"a cycle": loop, "a channel": make(chan int)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s has a text", name)
				}
			}()
			canonical.Text(v)
		}()
	}
}

// TestDifferences holds the three ways a record and the values part.
func TestDifferences(t *testing.T) {
	t.Parallel()
	record := "# a comment\nsame\t1\nmoved\t2\ngone\t3\nbroken\n"
	got := canonical.Differences(record, map[string]string{"same": "1", "moved": "9", "new": "4"})
	want := []string{
		"moved: digest 9, recorded 2",
		"gone: recorded, and gone",
		`the record's line "broken" is no name and digest`,
		"new\t4: not recorded",
	}
	if !slices.Equal(got, want) {
		t.Errorf("differences\n%q\nwant\n%q", got, want)
	}
	if d := canonical.Differences("a\t1\n", map[string]string{"a": "1"}); len(d) != 0 {
		t.Errorf("equal sets differ: %q", d)
	}
}
