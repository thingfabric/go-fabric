// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// eventsOf are count events from number on, each a list of elements numbers.
func eventsOf(from, count, elements int) []interaction.EventData {
	out := make([]interaction.EventData, count)
	for i := range out {
		out[i] = interaction.EventData{
			Number:   datatype.EventNumber(from + i), //nolint:gosec // a small test count
			Path:     im.ConcreteEventPath{Endpoint: 2, Cluster: onoff.ClusterID, HasEndpoint: true, HasCluster: true, HasEvent: true},
			Value:    listNode(make([]uint64, elements)...),
			HasValue: true,
		}
	}
	return out
}

// countingStore counts the writes of a node's settings.
type countingStore struct {
	Store
	settings atomic.Int64
}

func (s *countingStore) SaveEntries(ctx context.Context, id string, entries map[store.SettingKey]map[uint32][]byte) error {
	if _, ok := entries[entrySettings]; ok {
		s.settings.Add(1)
	}
	return s.Store.SaveEntries(ctx, id, entries)
}

// TestEventCursorIsStoredOncePerReport: the highest event number of a report
// is stored with one write when its events are delivered, as matter.js's
// subscription raises it once per report (SustainedSubscription.ts:339-364 at
// 2fc8945be), and none is when no number is new.
func TestEventCursorIsStoredOncePerReport(t *testing.T) {
	t.Parallel()
	st := &countingStore{Store: &MemoryStore{}}
	n, _, _ := testNode(t, st)
	n.apply(wildcard, &bridge(1).r, true)
	before := st.settings.Load()
	report := func(events []interaction.EventData) {
		r := (&report{}).attr(2, onoff.ClusterID, 0, boolNode(true), 10)
		r.r.Events = events
		n.applyDeferred(context.Background(), wildcard, &r.r, true, nil)
		n.jobs.wait()
		_ = n.persist.writes.drain(context.Background())
	}
	report(eventsOf(1, 200, 1))
	if got := st.settings.Load() - before; got != 1 {
		t.Errorf("a report of 200 events wrote the settings %d times, want once", got)
	}
	values, err := loadEntries(t.Context(), st, "n", entrySettings)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := decodeSettings(values); err != nil || s.maxEventNumber != 200 {
		t.Errorf("stored cursor %d, %v, want 200", s.maxEventNumber, err)
	}
	report(eventsOf(1, 200, 1))
	if got := st.settings.Load() - before; got != 1 {
		t.Errorf("a report without a new number wrote the settings, %d writes in all", got)
	}
}

// TestWaitingReportsAreWeighed: the consumer of a subscription's reports waits
// once the ones applied and not delivered yet hold too much, long before
// there are too many of them, and goes on when they are delivered.
func TestWaitingReportsAreWeighed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n, _, _ := testNode(t, &MemoryStore{})
		n.apply(wildcard, &bridge(1).r, true)
		n.jobs.wait()
		hold := make(chan struct{})
		n.jobs.add(func() { <-hold }) // a host's observer that takes its time
		const reports, events, elements = 40, 10, 1000
		var applied atomic.Int64
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range reports {
				r := &interaction.Report{Events: eventsOf(1+i*events, events, elements)}
				n.applyDeferred(context.Background(), wildcard, r, true, nil)
				applied.Add(1)
			}
		}()
		synctest.Wait()
		// One report more than fits: the one that waits is in the queue.
		held := int(applied.Load()+1) * events * elements * imageElementBytes
		one := events * elements * imageElementBytes * 2
		if limit := interaction.DefaultMaxReportBytesPerSession; held > limit+one || held < limit/2 {
			t.Errorf("%d reports wait with some %d bytes, want the consumer to wait at %d", applied.Load(), held, limit)
		}
		close(hold)
		<-done
		n.jobs.wait()
		if got := len(n.EventHistory(0, 0)); got == 0 {
			t.Error("no event was delivered")
		}
	})
}

// TestEventHistoryIsBoundedInBytes: large events leave the history before its
// number of events is reached, the oldest first, and ordinary ones do not.
func TestEventHistoryIsBoundedInBytes(t *testing.T) {
	t.Parallel()
	h := newEventHistory(0)
	for _, e := range eventsOf(1, DefaultEventHistory, 10) {
		h.record(RecordedEvent{EventData: e})
	}
	if got := len(h.query(0, 0)); got != DefaultEventHistory {
		t.Fatalf("%d ordinary events kept, want %d", got, DefaultEventHistory)
	}
	for _, e := range eventsOf(1000, DefaultEventHistory, 1000) {
		h.record(RecordedEvent{EventData: e})
	}
	kept := h.query(0, 0)
	held := 0
	for _, e := range kept {
		held += elements(e.Value) * imageElementBytes
	}
	if limit := DefaultEventHistory * eventHistoryBytes; held > limit || held < limit/2 {
		t.Errorf("%d events with %d bytes kept, want up to %d bytes", len(kept), held, limit)
	}
	if last := kept[len(kept)-1].Number; last != 1000+DefaultEventHistory-1 {
		t.Errorf("the newest event kept is %d", last)
	}
	for i := 1; i < len(kept); i++ {
		if kept[i].Number != kept[i-1].Number+1 {
			t.Fatalf("event %d follows %d", kept[i].Number, kept[i-1].Number)
		}
	}
	// One larger than the whole history has no place in it.
	h.record(RecordedEvent{EventData: interaction.EventData{Number: 5000, Value: spec.Node{Children: make([]spec.Node, 20000)}, HasValue: true}})
	if got := h.query(5000, 0); len(got) != 0 {
		t.Error("an event above the bound is kept")
	}
}
