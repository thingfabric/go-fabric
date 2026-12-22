// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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

func peer() context.Context {
	return contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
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
		q.Deliver(context.Background())
	})
	q.Add(j.add("b"))
	q.Deliver(context.Background())
	j.is(t, "a", "b", "c")
	q.Deliver(context.Background())
	j.is(t, "a", "b", "c")
}

func TestHoldKeepsTheCalls(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Hold()
	q.Add(j.add("a"))
	q.Deliver(peer())
	j.is(t)
	q.Release()
	j.is(t)
	q.Deliver(context.Background())
	j.is(t, "a")
}

// TestAPeerWaitsForItsCalls: beside a running delivery a peer's request
// returns once its own calls ran, any other caller at once.
func TestAPeerWaitsForItsCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		release := make(chan struct{})
		q.Add(func() { <-release })
		go q.Deliver(context.Background())
		synctest.Wait()

		q.Add(j.add("host"))
		q.Deliver(context.Background()) // leaves it
		j.is(t)

		answered := false
		go func() {
			q.Add(j.add("peer"))
			q.Deliver(peer())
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

func TestAPanickingCallLeavesTheRest(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Add(func() { panic("listener") })
	q.Add(j.add("b"))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		q.Deliver(context.Background())
	}()
	j.is(t)
	q.Deliver(peer())
	j.is(t, "b")
}
