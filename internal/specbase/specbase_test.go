// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specbase

import "testing"

// TestUnderlying holds the unwrapping of named scalar types.
func TestUnderlying(t *testing.T) {
	t.Parallel()
	type (
		u8  uint8
		i16 int16
		f32 float32
		b   bool
		s   string
	)
	bytes := []byte{1}
	cases := []struct{ in, want any }{
		{u8(3), uint64(3)},
		{i16(-3), int64(-3)},
		{f32(0.5), 0.5},
		{b(true), true},
		{s("x"), "x"},
		{nil, nil},
	}
	for _, c := range cases {
		if got := Underlying(c.in); got != c.want {
			t.Errorf("Underlying(%#v) = %#v, want %#v", c.in, got, c.want)
		}
	}
	if got, ok := Underlying(bytes).([]byte); !ok || &got[0] != &bytes[0] {
		t.Errorf("a slice is returned as given: %#v", got)
	}
}

// TestBitWidth holds the clamp of a bit width to 1..64.
func TestBitWidth(t *testing.T) {
	t.Parallel()
	for _, w := range []struct {
		bits, want int
	}{{0, 64}, {65, 64}, {8, 8}} {
		if got := BitWidth(w.bits); got != w.want {
			t.Errorf("BitWidth(%d) = %d, want %d", w.bits, got, w.want)
		}
	}
}
