// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// testWait is the test's own deadline less a margin to name the failure:
// no window of its own (TestSleepRatchet).
func testWait(t *testing.T) context.Context {
	t.Helper()
	ctx := context.Background()
	if dl, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl.Add(-5*time.Second))
		t.Cleanup(cancel)
	}
	return ctx
}

// TestSurfaceObserverReentersAggregator (review II, P10-conc-6505, the
// out-of-delta deadlock, decisions 755 and 768): an inline OnSurfaceChanged
// observer that calls back into the Aggregator — an Add, and a Replace
// that changes another endpoint's surface — from the reassembly that
// announced the change returns: the observers run after the reassembly's
// locks are released. The observer's own change is delivered after the
// observer returned, in announcement order, and its Add is served.
func TestSurfaceObserverReentersAggregator(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "reentry.db"))
	var p surface.Policies
	run := startRun(t, db, p, nil, thermostat(t, "thermo", false, &p), thermostat(t, "thermo2", false, &p))
	defer run.stop(t)
	ctx := context.Background()
	var (
		mu     sync.Mutex
		events []string
		addErr error
		repErr error
	)
	unobserve := run.n.Observe(node.Observers{OnSurfaceChanged: func(_ context.Context, c surface.SurfaceChange) {
		mu.Lock()
		events = append(events, "enter "+c.Endpoint)
		mu.Unlock()
		if c.Endpoint == "thermo" {
			a := run.n.Aggregator().Add(ctx, light(t, "late", &p))
			r := run.n.Aggregator().Replace(ctx, endpoint.StringKey("thermo2"), thermostat(t, "thermo2", true, &p))
			mu.Lock()
			addErr, repErr = a, r
			mu.Unlock()
		}
		mu.Lock()
		events = append(events, "exit "+c.Endpoint)
		mu.Unlock()
	}})
	defer unobserve()
	done := make(chan error, 1)
	go func() {
		done <- run.n.Aggregator().Replace(ctx, endpoint.StringKey("thermo"), thermostat(t, "thermo", true, &p))
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Replace: %v", err)
		}
	case <-testWait(t).Done():
		t.Fatal("Replace did not return: the inline OnSurfaceChanged observer's Aggregator call waits on a lock the announcing reassembly holds")
	}
	mu.Lock()
	defer mu.Unlock()
	if addErr != nil || repErr != nil {
		t.Fatalf("the observer's Add = %v, Replace = %v", addErr, repErr)
	}
	if want := []string{"enter thermo", "exit thermo", "enter thermo2", "exit thermo2"}; !slices.Equal(events, want) {
		t.Errorf("observer events %q, want %q", events, want)
	}
	bridged(t, run.n, "late")
	if rep := run.n.Surface(); len(rep.Changed) != 2 || rep.Changed[0].Endpoint != "thermo" || rep.Changed[1].Endpoint != "thermo2" {
		t.Errorf("changes recorded %+v, want thermo then thermo2", rep.Changed)
	}
}

// TestSurfaceObserverHoldsNoNodeLock (decision 768): while an
// OnSurfaceChanged observer runs, another goroutine's Replace reassembles
// and returns; its change is delivered by the running deliverer once the
// first observer returned — after the call that caused it returned.
func TestSurfaceObserverHoldsNoNodeLock(t *testing.T) {
	db := openDB(t, filepath.Join(t.TempDir(), "nolock.db"))
	var p surface.Policies
	run := startRun(t, db, p, nil, thermostat(t, "a", false, &p), thermostat(t, "b", false, &p))
	defer run.stop(t)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	var (
		mu   sync.Mutex
		seen []string
	)
	unobserve := run.n.Observe(node.Observers{OnSurfaceChanged: func(_ context.Context, c surface.SurfaceChange) {
		if c.Endpoint == "a" {
			close(entered)
			<-release
		}
		mu.Lock()
		seen = append(seen, c.Endpoint)
		mu.Unlock()
	}})
	defer unobserve()
	wait := testWait(t)
	first := make(chan error, 1)
	go func() {
		first <- run.n.Aggregator().Replace(ctx, endpoint.StringKey("a"), thermostat(t, "a", true, &p))
	}()
	select {
	case <-entered:
	case <-wait.Done():
		t.Fatal("a's change was not delivered")
	}
	second := make(chan error, 1)
	go func() {
		second <- run.n.Aggregator().Replace(ctx, endpoint.StringKey("b"), thermostat(t, "b", true, &p))
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("Replace b: %v", err)
		}
	case <-wait.Done():
		close(release)
		t.Fatal("Replace b did not return while a's observer ran: a node lock is held across the observer")
	}
	mu.Lock()
	if len(seen) != 0 {
		t.Errorf("delivered %q before a's observer returned", seen)
	}
	mu.Unlock()
	close(release)
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("Replace a: %v", err)
		}
	case <-wait.Done():
		t.Fatal("Replace a did not return")
	}
	// The first call delivers what was queued behind it before it returns.
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"a", "b"}; !slices.Equal(seen, want) {
		t.Errorf("delivered %q, want %q", seen, want)
	}
}
