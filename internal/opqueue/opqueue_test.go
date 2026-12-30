// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opqueue_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/internal/opqueue"
)

func ended(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// TestTurnsInOrder: the waits get the queue one at a time, in the order they
// came, and one whose context ended is passed over.
func TestTurnsInOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q opqueue.Queue
		q.Lock()
		if q.TryLock() {
			t.Fatal("a held queue was taken")
		}
		var order []int
		given, giveUp := context.WithCancel(t.Context())
		for i := range 4 {
			go func() {
				ctx := t.Context()
				if i == 1 {
					ctx = given
				}
				if err := q.LockContext(ctx); err != nil {
					if i != 1 || !errors.Is(err, context.Canceled) {
						t.Errorf("wait %d: %v", i, err)
					}
					return
				}
				defer q.Unlock()
				order = append(order, i)
			}()
			synctest.Wait()
		}
		giveUp()
		synctest.Wait()
		q.Unlock()
		synctest.Wait()
		if !slices.Equal(order, []int{0, 2, 3}) {
			t.Errorf("the turns went to %v", order)
		}
		if !q.TryLock() {
			t.Error("the queue is held after the last turn")
		}
	})
}

// TestFreeQueueIsTakenUnderAnEndedContext: only the wait is the context's.
func TestFreeQueueIsTakenUnderAnEndedContext(t *testing.T) {
	t.Parallel()
	var q opqueue.Queue
	if err := q.LockContext(ended(t)); err != nil {
		t.Fatal(err)
	}
	if err := q.LockContext(ended(t)); !errors.Is(err, context.Canceled) {
		t.Errorf("a held queue under an ended context: %v", err)
	}
	q.Unlock()
	ran := false
	if err := q.Close(ended(t), func() { ran = true }); err != nil || !ran {
		t.Errorf("a close of a free queue: %v, ran %v", err, ran)
	}
}

// TestCloseLeftToTheHolder: a close whose context ends first is run by the
// operation that held it up, before a later one begins.
func TestCloseLeftToTheHolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q opqueue.Queue
		q.Lock()
		var log []string
		go func() {
			q.Lock()
			defer q.Unlock()
			log = append(log, "later")
		}()
		synctest.Wait()
		if err := q.Close(ended(t), func() { log = append(log, "close") }); !errors.Is(err, context.Canceled) {
			t.Fatalf("a close behind a running operation: %v", err)
		}
		if len(log) != 0 {
			t.Fatalf("ran %q beside the holder", log)
		}
		q.Unlock()
		synctest.Wait()
		if !slices.Equal(log, []string{"close", "later"}) {
			t.Errorf("ran %q", log)
		}
	})
}

// TestUnlockOfAFreeQueue panics, as a mutex's does.
func TestUnlockOfAFreeQueue(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	var q opqueue.Queue
	q.Unlock()
}
