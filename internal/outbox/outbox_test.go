// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox_test

import (
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/internal/outbox"
)

// journal collects what the calls of a queue wrote.
type journal struct {
	mu  sync.Mutex
	log []string
}

func (j *journal) add(s string) func() {
	return func() {
		j.mu.Lock()
		j.log = append(j.log, s)
		j.mu.Unlock()
	}
}

func (j *journal) is(t *testing.T, want ...string) {
	t.Helper()
	j.mu.Lock()
	defer j.mu.Unlock()
	if !slices.Equal(j.log, want) {
		t.Errorf("log %v, want %v", j.log, want)
	}
}

func TestCallsRunInTheOrderAdded(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Add(func() {
		j.add("a")()
		// A listener that calls the server back: its call comes after the
		// ones already queued.
		q.Add(j.add("c"))
		q.Deliver(false)
	})
	q.Add(j.add("b"))
	q.Deliver(false)
	j.is(t, "a", "b", "c")
	q.Deliver(false)
	j.is(t, "a", "b", "c")
}

func TestHoldKeepsTheCalls(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Hold()
	q.Add(j.add("a"))
	q.Deliver(true)
	j.is(t)
	q.Release()
	j.is(t)
	q.Deliver(false)
	j.is(t, "a")
}

// TestAwaitWaitsForTheOwnCalls: beside a running delivery a caller that
// awaits returns once its own calls ran, any other at once.
func TestAwaitWaitsForTheOwnCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		release := make(chan struct{})
		q.Add(func() { <-release })
		go q.Deliver(false)
		synctest.Wait()

		q.Add(j.add("host"))
		q.Deliver(false) // leaves it
		j.is(t)

		answered := false
		go func() {
			q.Add(j.add("peer"))
			q.Deliver(true)
			answered = true
		}()
		synctest.Wait()
		if answered {
			t.Error("the peer was answered before its call ran")
		}
		close(release)
		synctest.Wait()
		if !answered {
			t.Error("the peer still waits")
		}
		j.is(t, "host", "peer")
	})
}

// TestAPanickingCallLeavesTheRest: the calls behind a panicking one run all the
// same — another goroutine may have left them to this delivery —, and the first
// panic reaches the delivering goroutine at the end.
func TestAPanickingCallLeavesTheRest(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Add(func() { panic("first") })
	q.Add(j.add("b"))
	q.Add(func() { panic("second") })
	q.Add(j.add("c"))
	func() {
		defer func() {
			if p := recover(); p != "first" {
				t.Errorf("the caller recovered %v, want the first panic", p)
			}
		}()
		q.Deliver(false)
	}()
	j.is(t, "b", "c")
	q.Add(j.add("d"))
	q.Deliver(true)
	j.is(t, "b", "c", "d")
}

// TestCloseDropsWhatHasNotBegun: Close returns under the owner's lock; no
// call begins after it, one that awaits gives up, and the channel tells
// when the call in progress has returned.
func TestCloseDropsWhatHasNotBegun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		release := make(chan struct{})
		q.Add(func() { <-release; j.add("in progress")() })
		go q.Deliver(false)
		synctest.Wait()
		q.Add(j.add("waiting"))
		awaited := make(chan struct{})
		go func() { q.Deliver(true); close(awaited) }()
		synctest.Wait()

		idle := q.Close()
		<-awaited
		q.Add(j.add("later"))
		q.Deliver(true)
		select {
		case <-idle:
			t.Error("idle with a call in progress")
		default:
		}
		close(release)
		<-idle
		<-q.Close()
		j.is(t, "in progress")
	})
}
