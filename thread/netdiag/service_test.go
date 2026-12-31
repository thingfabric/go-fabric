// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package netdiag_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/brdiscovery"
	"thingfabric.dev/go-fabric/thread/netdiag"
)

// xaOf and networkOf are a border router of its own network.
func xaOf(i int) string      { return fmt.Sprintf("%016X", 0xB000+i) }
func networkOf(i int) string { return fmt.Sprintf("%016X", 0xE000+i) }

// TestBorderRoutersWaitForTheirTurn: a link full of border routers that never
// answer costs four requests to open at once, each with its whole time, and a
// bounded queue; one a collection asks for goes before those that merely
// appeared.
func TestBorderRoutersWaitForTheirTurn(t *testing.T) {
	t.Parallel()
	const all = 4 + 64 + 6
	bubble(t, "crowded", func(b *bench) {
		tr := &transport{takes: func(e brdiscovery.Entry) time.Duration {
			if e.ExtAddress == xaOf(all-1) {
				return 0
			}
			return 24 * time.Hour
		}}
		b.start(tr)
		for i := range all {
			b.announce(xaOf(i), networkOf(i), day, "fd00::1")
		}
		if o, _ := tr.counts(); o != 4 {
			b.t.Errorf("%d opened at once", o)
		}
		// The last one found no place; its network's fetch has it asked next.
		start := time.Now()
		if batch := b.fetch(networkOf(all-1), false); batch.Partial != "" || time.Since(start) > time.Minute {
			b.t.Errorf("batch %+v after %s", batch, time.Since(start))
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		opened := tr.history()
		// Four places come free at once, so it is among the next four.
		if !slices.Contains(opened[4:8], xaOf(all-1)) {
			b.t.Errorf("the fetched one was not among the next: %v", opened[:8])
		}
		// 63 of the 64 that waited, the last having made place for it.
		if len(opened) != 4+1+63 || slices.Contains(opened, xaOf(4+63)) || !slices.Contains(opened, xaOf(4+62)) {
			b.t.Errorf("%d opened, the last %s", len(opened), opened[len(opened)-1])
		}
		tr.mu.Lock()
		defer tr.mu.Unlock()
		for i, left := range tr.limits {
			if left != time.Minute {
				b.t.Errorf("number %d had %s", i, left)
			}
		}
	})
	bubble(t, "a waiting one is wanted", func(b *bench) {
		tr := &transport{takes: func(e brdiscovery.Entry) time.Duration {
			if e.ExtAddress == xaOf(12) {
				return 0
			}
			return 24 * time.Hour
		}}
		b.start(tr)
		for i := range 13 {
			b.announce(xaOf(i), networkOf(i), day, "fd00::1")
		}
		if batch := b.fetch(networkOf(12), false); batch.Partial != "" {
			b.t.Errorf("batch %+v", batch)
		}
		synctest.Wait()
		if opened := tr.history(); !slices.Contains(opened[4:8], xaOf(12)) {
			b.t.Errorf("opened %v", opened)
		}
	})
}

// TestUnansweredIsNoAnswer: a border router nobody got to know anything about
// in time is asked again, at the same address and without force.
func TestUnansweredIsNoAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, "asked again", func(b *bench) {
		var mu sync.Mutex
		takes := 24 * time.Hour
		tr := &transport{takes: func(brdiscovery.Entry) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return takes
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		if batch := b.fetch(home, false); batch.Partial != netdiag.ReasonTimeout || batch.NetworkName != "Net-11" {
			b.t.Errorf("batch %+v", batch)
		}
		mu.Lock()
		takes = 0
		mu.Unlock()
		if batch := b.fetch(home, false); batch.Partial != "" {
			b.t.Errorf("batch %+v", batch)
		}
	})
}

// TestCacheKeepsTheLatest: past the bound the network updated longest ago goes,
// not the one cached first.
func TestCacheKeepsTheLatest(t *testing.T) {
	t.Parallel()
	bubble(t, "full", func(b *bench) {
		b.start(&transport{})
		for i := range 256 {
			b.fetch(networkOf(i), false)
		}
		b.fetch(networkOf(0), true)
		b.fetch(networkOf(256), false)
		batches := b.Cached()
		cached := make([]string, 0, len(batches))
		for _, batch := range batches {
			cached = append(cached, batch.ExtPANID)
		}
		if len(cached) != 256 || !slices.Contains(cached, networkOf(0)) || slices.Contains(cached, networkOf(1)) {
			b.t.Errorf("%d cached, the first %s", len(cached), cached[0])
		}
	})
}

// TestNameOfTheChosenRouter: a batch has the network's name as the border router
// that was asked states it now, not one of a border router passed over.
func TestNameOfTheChosenRouter(t *testing.T) {
	t.Parallel()
	bubble(t, "second in rank", func(b *bench) {
		b.names = map[string]string{"AAAAAAAAAAAAAAAA": "Passed over", "BBBBBBBBBBBBBBBB": "Before"}
		b.start(&transport{serves: func(e brdiscovery.Entry) bool { return e.ExtAddress == "BBBBBBBBBBBBBBBB" }})
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		if batch := b.fetch(home, false); batch.NetworkName != "Before" {
			b.t.Errorf("name %q", batch.NetworkName)
		}
		time.Sleep(2 * time.Second) // records older than a second make way (RFC 6762 §10.2)
		b.names["BBBBBBBBBBBBBBBB"] = "Renamed"
		b.announce("BBBBBBBBBBBBBBBB", home, day, "fd00::2")
		if batch := b.fetch(home, true); batch.NetworkName != "Renamed" {
			b.t.Errorf("name %q after the change", batch.NetworkName)
		}
	})
}

// TestFailureAfterNodes: what a failing source delivered is kept and marked,
// not served as the whole network, and grows old.
func TestFailureAfterNodes(t *testing.T) {
	t.Parallel()
	bubble(t, "marked", func(b *bench) {
		tr := &transport{query: func(_ context.Context, node func(thread.DiagnosticResponse)) error {
			node(nodeAt(1))
			return netdiag.ErrUnreachable
		}}
		b.start(tr)
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		batch := b.fetch(home, false)
		if batch.Partial != netdiag.ReasonUnreachable || len(batch.Nodes) != 1 {
			b.t.Errorf("batch %+v", batch)
		}
		if d, expires := b.Remaining(batch); !expires || d != netdiag.Lifetime {
			b.t.Errorf("remaining %s, %v", d, expires)
		}
		b.fetch(home, false)
		if _, q := tr.counts(); q != 2 {
			b.t.Errorf("%d queried: an incomplete batch was served from the cache", q)
		}
		time.Sleep(netdiag.Lifetime)
		if cached := b.Cached(); len(cached) != 0 {
			b.t.Errorf("cached %+v", cached)
		}
	})
}

// TestNodesOfACollectionAreBounded: a source that delivers without end fills
// a batch up to a bound; a node the batch has is still updated, and the ones
// left out hold off no batch.
func TestNodesOfACollectionAreBounded(t *testing.T) {
	t.Parallel()
	const bound = 1024
	bubble(t, "many", func(b *bench) {
		version := uint16(5)
		b.start(&transport{query: func(ctx context.Context, node func(thread.DiagnosticResponse)) error {
			for i := range uint16(3 * bound) {
				node(nodeAt(i))
			}
			if err := pause(ctx, 6*time.Second); err != nil {
				return err
			}
			first := nodeAt(0)
			first.Version = &version
			node(first)
			for range 100 {
				node(thread.DiagnosticResponse{})
				if err := pause(ctx, time.Second); err != nil {
					return err
				}
			}
			return nil
		}})
		b.announce("AAAAAAAAAAAAAAAA", home, day, "fd00::1")
		b.fetch(home, false)
		time.Sleep(2 * time.Minute)
		told := b.told()
		if len(told) != 3 {
			b.t.Fatalf("%d batches, want the first, one after the update and the last", len(told))
		}
		for i, batch := range told {
			if len(batch.Nodes) != bound || (batch.Nodes[0].Version != nil) != (i > 0) {
				b.t.Errorf("batch %d: %d nodes, the first %+v", i, len(batch.Nodes), batch.Nodes[0])
			}
		}
	})
}
