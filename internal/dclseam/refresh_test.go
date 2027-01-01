// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclseam

import (
	"slices"
	"testing"
	"time"
)

func TestRefresh(t *testing.T) {
	t.Parallel()
	r := NewRefresh(24*time.Hour, func() float64 { return 0 })
	got := make([]time.Duration, 8)
	for i := range got {
		got[i] = r.Next(true)
	}
	m := time.Minute
	if want := []time.Duration{m, 2 * m, 4 * m, 8 * m, 16 * m, 32 * m, 60 * m, 60 * m}; !slices.Equal(got, want) {
		t.Fatalf("pauses after failures %v, want %v", got, want)
	}
	if d := r.Next(false); d != 24*time.Hour {
		t.Fatalf("%v after a good refresh, want the period", d)
	}
	if d := r.Next(true); d != m {
		t.Fatalf("%v after the next failure, want the first pause", d)
	}
	if d := NewRefresh(24*time.Hour, func() float64 { return 0.999 }).Next(true); d <= 74*time.Second || d >= 75*time.Second {
		t.Fatalf("first pause with the most jitter %v, want just below 75 s", d)
	}
	if d := NewRefresh(10*time.Second, nil).Next(true); d != 10*time.Second {
		t.Fatalf("%v with a period of 10 s, want the period", d)
	}
}
