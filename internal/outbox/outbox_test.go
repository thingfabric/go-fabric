// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package outbox_test

import (
	"context"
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

// TestHoldKeepsTheCalls: nothing is delivered until the last of the holds that
// run is released, and a caller that awaits meanwhile waits for that.
func TestHoldKeepsTheCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		q.Hold()
		q.Hold()
		q.Add(j.add("a"))
		q.Deliver(false)
		awaited := false
		go func() { q.Await(t.Context()); awaited = true }()
		synctest.Wait()
		q.Release()
		q.Deliver(false)
		synctest.Wait()
		j.is(t)
		if awaited {
			t.Error("the caller that awaits returned while a hold runs")
		}
		q.Release()
		j.is(t)
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "a")
		if !awaited {
			t.Error("the caller that awaits still waits")
		}
	})
}

// TestAPortHoldsBackNoOtherAct: while a port runs in a hold, the owner's own calls
// wait for the hold, and another act's take what is queued along, on a goroutine
// that ends with it. Once the port returned, the hold holds again.
func TestAPortHoldsBackNoOtherAct(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		q.Hold()
		q.AddCall(outbox.Func(j.add("before the port")), nil, true)
		q.OpenPort()
		q.Add(j.add("own"))
		q.Deliver(false)
		synctest.Wait()
		j.is(t)

		q.AddCall(outbox.Func(j.add("other")), nil, true)
		synctest.Wait()
		j.is(t) // whoever adds holds a lock still
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "before the port", "own", "other")

		q.Add(j.add("own again"))
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "before the port", "own", "other")

		blocked := make(chan struct{})
		q.AddCall(outbox.Func(func() { <-blocked }), nil, true)
		q.Add(j.add("behind the port"))
		q.Deliver(false)
		synctest.Wait()
		q.ClosePort()
		close(blocked)
		synctest.Wait()
		j.is(t, "before the port", "own", "other", "own again")
		// The next port of the hold is not waited for either.
		q.OpenPort()
		synctest.Wait()
		q.ClosePort()
		j.is(t, "before the port", "own", "other", "own again", "behind the port")
		q.Release()
		q.Deliver(false)
	})
}

// TestADebtIsItsCalls: what one act is owed does not go with the end of the delivery
// that told another's call, however the two meet; nor is anything owed where nothing
// is queued.
func TestADebtIsItsCalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		var b outbox.Batch
		q.Hold()
		q.OpenPort()
		q.Owe()
		q.Add(j.add("own"))
		q.Deliver(false)
		synctest.Wait()
		j.is(t)

		blocked := make(chan struct{})
		q.AddCall(outbox.Func(func() { <-blocked }), nil, true)
		q.Deliver(false)
		synctest.Wait()
		q.Owe() // with the last call running: nothing is queued
		close(blocked)
		synctest.Wait()
		q.AddCall(outbox.Func(j.add("after the end")), nil, true)
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "own", "after the end")

		grows := &call{j.add("grown by another act")}
		q.AddCall(grows, &b, false)
		if !q.Extends(grows, &b) {
			t.Fatal("the withheld call is not queued")
		}
		q.Owe()
		q.ReleaseBatch(&b)
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "own", "after the end", "grown by another act")
		q.ClosePort()
		q.Release()
	})
}

// TestAWaitIsNoPortsToHoldUp: who awaits the queue while a port runs in a hold gets
// what is queued told, also what the owner stored ahead of its port, and does not wait
// for the port. So does one that awaited already when the port was called.
func TestAWaitIsNoPortsToHoldUp(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var q outbox.Queue
			var j journal
			awaited := false
			await := func() {
				q.Await(t.Context())
				j.is(t, "stored ahead of the port")
				awaited = true
			}
			q.Hold()
			q.Add(j.add("stored ahead of the port"))
			q.Deliver(false)
			if before {
				go await()
				synctest.Wait()
			}
			q.OpenPort()
			synctest.Wait()
			if !before {
				j.is(t)
				go await()
				synctest.Wait()
			}
			if !awaited {
				t.Errorf("awaiting before the port %t: it waits for the port", before)
			}
			// Nobody waits any more: the owner's next call is its own again.
			q.Add(j.add("own"))
			q.Deliver(false)
			synctest.Wait()
			j.is(t, "stored ahead of the port")
			q.ClosePort()
			q.Release()
			q.Deliver(false)
			synctest.Wait()
			j.is(t, "stored ahead of the port", "own")
		})
	}
}

// TestACommandBehindAnothersPort: a command whose hold ended while the next one's
// runs leaves its calls queued; its request, which settles then, has them told and
// does not wait for the next command's port.
func TestACommandBehindAnothersPort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		q.Hold()
		q.OpenPort()
		q.Add(j.add("first"))
		q.ClosePort()
		q.Hold() // the next command's
		q.Release()
		q.Deliver(false)
		q.OpenPort()
		synctest.Wait()
		j.is(t)
		q.Await(t.Context())
		j.is(t, "first")
		q.ClosePort()
		q.Release()
	})
}

// TestAPanicBehindAPortIsContained: a call the port is not waited for runs on a
// goroutine nobody recovers above; its panic ends neither the process nor the queue.
func TestAPanicBehindAPortIsContained(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		q.Hold()
		q.OpenPort()
		q.AddCall(outbox.Func(func() { panic("a listener's") }), nil, true)
		q.Add(j.add("next"))
		q.Deliver(false)
		synctest.Wait()
		j.is(t, "next")
		q.ClosePort()
		q.Release()
		q.Deliver(false)
	})
}

// TestAPortInNoHoldChangesNothing: without a hold the goroutine that adds tells.
func TestAPortInNoHoldChangesNothing(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.OpenPort()
	q.AddCall(outbox.Func(j.add("a")), nil, true)
	j.is(t)
	q.OpenPort()
	j.is(t)
	q.Deliver(false)
	j.is(t, "a")
	q.ClosePort()
	q.ClosePort()
}

// TestAHoldLeavesARunningDeliveryAlone: a hold taken while a call runs, by it or
// by another goroutine, does not end the delivery.
func TestAHoldLeavesARunningDeliveryAlone(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	q.Add(func() { q.Hold(); j.add("a")() })
	q.Add(j.add("b"))
	q.Deliver(false)
	j.is(t, "a", "b")
	q.Release()
	defer func() {
		if recover() == nil {
			t.Error("a release without its hold did not panic")
		}
	}()
	q.Release()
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

type call struct{ run func() }

func (c *call) Run() { c.run() }

// TestAWithheldBatchKeepsItsPlace: what a batch withholds is told when it is
// released, at the place it was added, and what was added behind it waits.
func TestAWithheldBatchKeepsItsPlace(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	var j journal
	var b outbox.Batch
	first := &call{j.add("b1")}
	q.Add(j.add("a"))
	q.AddCall(first, &b, false)
	if !q.Extends(first, &b) {
		t.Error("the last call of a withheld batch cannot be extended")
	}
	q.AddCall(&call{j.add("b2")}, &b, false)
	if !q.Extends(first, &b) {
		t.Error("a call with only its own batch behind it cannot be extended")
	}
	q.Add(j.add("c"))
	if q.Extends(first, &b) {
		t.Error("a call with another one behind its batch can be extended")
	}
	q.Deliver(false)
	j.is(t, "a")
	q.ReleaseBatch(&b)
	j.is(t, "a")
	if q.Extends(first, &b) {
		t.Error("a released call can be extended")
	}
	q.Deliver(false)
	j.is(t, "a", "b1", "b2", "c")
	q.AddCall(&call{j.add("late")}, &b, false)
	q.Deliver(false)
	j.is(t, "a", "b1", "b2", "c", "late")
}

// TestAwaitGivesUpWithItsContext: two callers wait for a call behind a
// withheld one; the one whose context ends returns, the other when it ran.
func TestAwaitGivesUpWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		var b outbox.Batch
		q.AddCall(&call{j.add("withheld")}, &b, false)
		q.Add(j.add("behind"))
		ctx, cancel := context.WithCancel(t.Context())
		gaveUp, ran := false, false
		go func() { q.Await(ctx); gaveUp = true }()
		go func() { q.Await(t.Context()); ran = true }()
		synctest.Wait()
		if gaveUp || ran {
			t.Fatalf("returned with the call withheld: %v, %v", gaveUp, ran)
		}
		cancel()
		synctest.Wait()
		if !gaveUp || ran {
			t.Fatalf("after the first context ended: returned %v, %v; want true, false", gaveUp, ran)
		}
		q.ReleaseBatch(&b)
		q.Deliver(false)
		synctest.Wait()
		if !ran {
			t.Error("the second caller still waits")
		}
		j.is(t, "withheld", "behind")
	})
}

// TestAwaitWaitsForWhatItsCallsAdd: a caller that waits for a call another
// goroutine runs waits as well for what that call adds, and for what those add in
// turn.
func TestAwaitWaitsForWhatItsCallsAdd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		first, second, last := make(chan struct{}), make(chan struct{}), make(chan struct{})
		q.Add(func() { <-first })
		go q.Deliver(false)
		synctest.Wait()

		answered := false
		q.Add(func() {
			j.add("change")()
			q.Add(func() {
				<-second
				j.add("report")()
				q.Add(func() { <-last; j.add("follower")() })
			})
		})
		go func() { q.Await(t.Context()); answered = true }()
		synctest.Wait()

		close(first)
		synctest.Wait()
		if answered {
			t.Fatal("returned before the report ran")
		}
		close(second)
		synctest.Wait()
		if answered {
			t.Fatal("returned before what the report added ran")
		}
		close(last)
		synctest.Wait()
		if !answered {
			t.Error("still waits")
		}
		j.is(t, "change", "report", "follower")
	})
}

// TestAwaitCoversWhatItRanItself: a caller that delivers, and whose call adds
// one behind a withheld call, waits for that one.
func TestAwaitCoversWhatItRanItself(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		var b outbox.Batch
		q.Add(func() {
			q.AddCall(outbox.Func(j.add("withheld")), &b, false)
			q.Add(j.add("report"))
		})
		answered := false
		go func() { q.Await(t.Context()); answered = true }()
		synctest.Wait()
		if answered {
			t.Fatal("returned before what its call added ran")
		}
		q.ReleaseBatch(&b)
		q.Deliver(false)
		synctest.Wait()
		if !answered {
			t.Error("still waits")
		}
		j.is(t, "withheld", "report")
	})
}

// TestAwaitOfNothingWaitsForNoHold: where everything added has run, or nothing
// ever was, there is nothing to wait for, also while a hold runs. A request that
// changed nothing would wait for a stranger's command otherwise.
func TestAwaitOfNothingWaitsForNoHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var q outbox.Queue
		var j journal
		for _, add := range []func(){func() {}, func() { q.Add(j.add("told")); q.Deliver(false) }} {
			add()
			q.Hold()
			awaited := false
			go func() { q.Await(t.Context()); awaited = true }()
			synctest.Wait()
			if !awaited {
				t.Error("an await of nothing waits for the hold")
			}
			q.Release()
			q.Deliver(false)
			synctest.Wait()
		}
		j.is(t, "told")
	})
}

// TestAnEndWithoutItsPortPanics: a port ended twice would let the next one run
// uncounted, and what waits for its hold would wait for the port.
func TestAnEndWithoutItsPortPanics(t *testing.T) {
	t.Parallel()
	var q outbox.Queue
	q.Hold()
	q.OpenPort()
	q.ClosePort()
	defer func() {
		if recover() == nil {
			t.Error("the second end of a port passed")
		}
	}()
	q.ClosePort()
}
