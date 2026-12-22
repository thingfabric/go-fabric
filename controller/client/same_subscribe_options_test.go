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

// TestIntervalIsThePointerOfD: Interval returns a pointer to d.
func TestIntervalIsThePointerOfD(t *testing.T) {
	t.Parallel()
	if p := Interval(3 * time.Second); p == nil || *p != 3*time.Second {
		t.Fatalf("Interval(3s) = %v, want a pointer to 3s", p)
	}
}
