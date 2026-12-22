// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagevent

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
)

type valueKey struct{}

// TestObserversRunInOrder: the observers run in the order they were
// registered, under the recording's values without its cancellation; one
// that registers another or removes a later one while they run changes the
// next recording, not this one.
func TestObserversRunInOrder(t *testing.T) {
	t.Parallel()
	r := NewRing(8)
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), valueKey{}, "v"))
	cancel()
	var got []string
	observe := func(tag string, then func()) func() {
		return r.Observe(func(ctx context.Context, e Event) {
			if ctx.Err() != nil || ctx.Value(valueKey{}) != "v" {
				t.Errorf("%s ran under %v", tag, ctx)
			}
			got = append(got, tag)
			then()
		})
	}
	var stopLast func()
	for i := range 12 {
		observe(fmt.Sprintf("o%02d", i), func() {
			if i == 5 && stopLast != nil {
				stopLast()
				stopLast()
				stopLast = nil
				observe("new", func() {})
			}
		})
	}
	stopLast = observe("last", func() {})
	r.Record(ctx, Event{Message: "m"})
	want := make([]string, 0, 13)
	for i := range 12 {
		want = append(want, fmt.Sprintf("o%02d", i))
	}
	if !slices.Equal(got, append(slices.Clone(want), "last")) {
		t.Fatalf("ran %v", got)
	}
	got = nil
	r.Record(ctx, Event{Message: "m"})
	if !slices.Equal(got, append(want, "new")) {
		t.Fatalf("ran %v", got)
	}
}

// TestAPanickingObserver: a panic in an observer unwinds the recording
// goroutine; the event is in the ring, the observers after it do not run.
func TestAPanickingObserver(t *testing.T) {
	t.Parallel()
	r := NewRing(2)
	ran := false
	r.Observe(func(context.Context, Event) { panic("boom") })
	r.Observe(func(context.Context, Event) { ran = true })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		r.Record(t.Context(), Event{Message: "m"})
	}()
	if ran || len(r.Snapshot()) != 1 {
		t.Fatalf("ran %v, ring %v", ran, r.Snapshot())
	}
}

// TestObserveUnderConcurrentRecording: registering, removing and recording
// run side by side (the race detector judges).
func TestObserveUnderConcurrentRecording(t *testing.T) {
	t.Parallel()
	r := NewRing(4)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 50 {
				stop := r.Observe(func(_ context.Context, e Event) { e.Detail["k"] = "w" })
				r.Record(t.Context(), Event{Message: "m", Detail: map[string]string{"k": "v"}})
				stop()
			}
		})
	}
	wg.Wait()
	for _, e := range r.Snapshot() {
		if e.Detail["k"] != "v" {
			t.Fatalf("an observer changed the ring: %v", e)
		}
	}
}
