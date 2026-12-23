// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"testing"
	"time"
)

// TestSameSubscribeOptions: two default subscriptions are the same request
// when their stored forms are equal; nil equals only nil.
func TestSameSubscribeOptions(t *testing.T) {
	t.Parallel()
	a := &SubscribeOptions{NoFabricFilter: true}
	cases := []struct {
		name string
		x, y *SubscribeOptions
		want bool
	}{
		{"both nil", nil, nil, true},
		{"one nil", a, nil, false},
		{"nil first", nil, a, false},
		{"equal", a, &SubscribeOptions{NoFabricFilter: true}, true},
		{"different", a, &SubscribeOptions{KeepSubscriptions: true}, false},
	}
	for _, c := range cases {
		if got := sameSubscribeOptions(c.x, c.y); got != c.want {
			t.Errorf("%s: sameSubscribeOptions = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestIntervalIsGiven: Interval gives a bound, 0 included, where the zero value
// leaves the node's default.
func TestIntervalIsGiven(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, 3 * time.Second} {
		if got, given := Interval(d).Get(); !given || got != d {
			t.Errorf("Interval(%v) = %v, given %v", d, got, given)
		}
	}
	if _, given := (SubscribeOptions{}).MinIntervalFloor.Get(); given {
		t.Error("the zero options give a floor")
	}
}
