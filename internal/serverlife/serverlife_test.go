// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package serverlife_test

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/serverlife"
)

type key struct{}

// TestCloseEndsTheDetachedWorkAndWaitsForIt: work under Detach keeps the
// request's values, outlives the request's cancellation, ends at Close,
// and Close returns once its goroutine did; after Close the Life stays
// closed — Go refuses, Detach returns an ended context — until Start arms
// it again.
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
	if err := l.Go(func() {
		<-work.Done()
		close(ended)
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the goroutine ended")
	}
	closed, cancelClosed := l.Detach(context.Background())
	defer cancelClosed()
	if closed.Err() == nil {
		t.Fatal("Detach after Close returned a live context")
	}
	ran := false
	if err := l.Go(func() { ran = true }); !errors.Is(err, serverlife.ErrClosed) {
		t.Fatalf("Go after Close: %v, want ErrClosed", err)
	}
	if ran || l.Wait(context.Background()) != nil {
		t.Fatal("Go after Close ran its work")
	}
	l.Start()
	again, cancelAgain := l.Detach(context.Background())
	defer cancelAgain()
	if again.Err() != nil {
		t.Fatal("Start after Close does not arm again")
	}
	if err := l.Go(func() {}); err != nil {
		t.Fatalf("Go after Start: %v", err)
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
	if err := l.Go(func() { <-release }); err != nil {
		t.Fatal(err)
	}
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

// TestWaitWhileGoStarts: Wait running while Go starts work is no data
// race — the race detector watches — and Wait returns only once no
// goroutine runs: each started one has finished by then. A starter keeps
// the work's counter dropping to zero and rising again while Wait waits
// on it.
func TestWaitWhileGoStarts(t *testing.T) {
	t.Parallel()
	var l serverlife.Life
	var finished, started atomic.Int64
	stop := make(chan struct{})
	starterDone := make(chan struct{})
	go func() {
		defer close(starterDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			started.Add(1)
			if err := l.Go(func() { busy(); finished.Add(1) }); err != nil {
				t.Error(err)
				return
			}
			busy()
		}
	}()
	for range 300 {
		if err := l.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-starterDone
	if err := l.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f, s := finished.Load(), started.Load(); f != s {
		t.Fatalf("Wait returned with %d of %d goroutines finished", f, s)
	}
	if err := l.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// busy keeps a goroutine running for a few hundred scheduler turns.
func busy() {
	for range 500 {
		runtime.Gosched()
	}
}

// TestCloseAgainWaitsForWhatACloseLeft: work a cut Close left running is waited for
// by the next one.
func TestCloseAgainWaitsForWhatACloseLeft(t *testing.T) {
	t.Parallel()
	var l serverlife.Life
	release := make(chan struct{})
	if err := l.Go(func() { <-release }); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for range 2 {
		if err := l.Close(ended); !errors.Is(err, context.Canceled) {
			t.Errorf("Close = %v, want the context's error while the work runs", err)
		}
	}
	close(release)
	if err := l.Close(t.Context()); err != nil {
		t.Errorf("the Close after the work returned = %v", err)
	}
}

// endingWith is a context that is over, whose end is seen only once the counted work
// has ended too.
type endingWith struct {
	context.Context //nolint:containedctx // the context under test
	work            *serverlife.Count
}

func (c endingWith) Done() <-chan struct{} {
	c.work.Done()
	return c.Context.Done()
}

// TestWorkThatEndsWithTheContextIsNoFailure: when both are over at once, Wait says
// that the work is, in every round and not in every second one.
func TestWorkThatEndsWithTheContextIsNoFailure(t *testing.T) {
	t.Parallel()
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		var c serverlife.Count
		c.Add()
		if err := c.Wait(endingWith{over, &c}); err != nil {
			t.Fatalf("Wait = %v, want nil: nothing runs any more", err)
		}
	}
}
