// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// heldSet is a firstFree over a set of held numbers, as a store answers
// it; it fails the test when called with lo > hi, which AllocateNumber
// promises not to do.
func heldSet(t *testing.T, held map[datatype.EndpointNumber]bool) func(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error) {
	t.Helper()
	return func(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error) {
		if lo > hi {
			t.Fatalf("firstFree(%d, %d) called with lo > hi", lo, hi)
		}
		for n := int(lo); n <= int(hi); n++ {
			if !held[datatype.EndpointNumber(n)] {
				return datatype.EndpointNumber(n), nil
			}
		}
		return 0, nil
	}
}

func heldRange(lo, hi datatype.EndpointNumber, except ...datatype.EndpointNumber) map[datatype.EndpointNumber]bool {
	m := make(map[datatype.EndpointNumber]bool, int(hi-lo)+1)
	for n := int(lo); n <= int(hi); n++ {
		m[datatype.EndpointNumber(n)] = true
	}
	for _, e := range except {
		delete(m, e)
	}
	return m
}

// TestAllocateNumber pins the allocation rule at the edges of the counter
// and of the highest held number: the counter's floor and top, the lift
// past the highest number, the wrap, a held number skipped, the full range
// and a failing firstFree (review #71).
func TestAllocateNumber(t *testing.T) {
	const top = endpoint.LastBridgedEndpoint
	tests := []struct {
		name             string
		counter, highest datatype.EndpointNumber
		held             map[datatype.EndpointNumber]bool
		want             datatype.EndpointNumber
		wantErr          error
	}{
		{name: "fresh store", counter: 2, highest: 0, want: 2},
		{name: "counter below the range", counter: 0, highest: 0, want: 2},
		{name: "counter past the top wraps", counter: top + 1, highest: 0, want: 2},
		{name: "counter at the top", counter: top, highest: 0, want: top},
		{name: "lifted past the highest", counter: 2, highest: 40, held: map[datatype.EndpointNumber]bool{40: true}, want: 41},
		{name: "counter above the highest", counter: 50, highest: 40, want: 50},
		{name: "held numbers skipped", counter: 10, highest: 0, held: map[datatype.EndpointNumber]bool{10: true, 11: true}, want: 12},
		{name: "highest at the top wraps to the lowest free", counter: 2, highest: top, held: map[datatype.EndpointNumber]bool{2: true, top: true}, want: 3},
		{name: "highest 65535 wraps", counter: 2, highest: 65535, want: 2},
		{name: "wrap ends below the start", counter: 100, highest: 0, held: heldRange(2, top, 7), want: 7},
		{name: "wrap finds the start itself held only", counter: 100, highest: 0, held: heldRange(2, top, 99), want: 99},
		{name: "full range", counter: 2, highest: top, held: heldRange(2, top), wantErr: endpoint.ErrEndpointsExhausted},
		{name: "full range from the middle", counter: 300, highest: 0, held: heldRange(2, top), wantErr: endpoint.ErrEndpointsExhausted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := endpoint.AllocateNumber(tc.counter, tc.highest, heldSet(t, tc.held))
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("AllocateNumber(%d, %d) err = %v, want %v", tc.counter, tc.highest, err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("AllocateNumber(%d, %d) = %d, want %d", tc.counter, tc.highest, got, tc.want)
			}
		})
	}
}

// TestAllocateNumberFirstFreeError: a firstFree error is returned as is,
// with no number, on the first pass and on the wrapped one.
func TestAllocateNumberFirstFreeError(t *testing.T) {
	boom := errors.New("store down")
	for _, failOn := range []int{1, 2} {
		calls := 0
		got, err := endpoint.AllocateNumber(100, 0, func(lo, hi datatype.EndpointNumber) (datatype.EndpointNumber, error) {
			calls++
			if calls == failOn {
				return 0, boom
			}
			return 0, nil // nothing free on the first pass: wrap
		})
		if !errors.Is(err, boom) || got != 0 {
			t.Fatalf("fail on call %d: AllocateNumber = %d, %v; want 0, %v", failOn, got, err, boom)
		}
		if calls != failOn {
			t.Fatalf("fail on call %d: firstFree called %d times", failOn, calls)
		}
	}
}
