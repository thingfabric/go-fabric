// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package serverlife_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/serverlife"
)

type key struct{}

// TestCloseEndsTheDetachedWorkAndWaitsForIt: work under Detach keeps the
// request's values, outlives the request's cancellation, ends at Close,
// and Close returns once its goroutine did; the next use arms again.
func TestCloseEndsTheDetachedWorkAndWaitsForIt(t *testing.T) {
	t.Parallel()
	var l serverlife.Life
	l.Start()
	l.Start() // idempotent
	req, cancelReq := context.WithCancel(context.WithValue(context.Background(), key{}, "v"))
	work, cancel := l.Detach(req)
	defer cancel()
	cancelReq()
	if work.Err() != nil || work.Value(key{}) != "v" {
		t.Fatalf("detached: err %v value %v; want running with the request's value", work.Err(), work.Value(key{}))
	}
	ended := make(chan struct{})
	l.Go(func() {
		<-work.Done()
		close(ended)
	})
	if err := l.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the goroutine ended")
	}
	again, cancelAgain := l.Detach(context.Background())
	defer cancelAgain()
	if again.Err() != nil {
		t.Fatal("a use after Close is not armed again")
	}
	if err := l.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	var idle serverlife.Life
	if err := idle.Close(context.Background()); err != nil || idle.Wait(context.Background()) != nil {
		t.Fatal("an unarmed Life does not close at once")
	}
}

// TestCloseAndWaitReturnTheDeadline: a goroutine that ignores the context
// costs Close and Wait their ctx, and both say so.
func TestCloseAndWaitReturnTheDeadline(t *testing.T) {
	t.Parallel()
	var l serverlife.Life
	release := make(chan struct{})
	defer close(release)
	l.Go(func() { <-release })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := l.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait: %v, want the deadline", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel2()
	if err := l.Close(ctx2); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close: %v, want the deadline", err)
	}
}
