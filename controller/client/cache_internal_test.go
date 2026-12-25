// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// manualClock is the test clock, a [clocktest.Fake] whose timers fire in
// Advance.
type manualClock struct{ *clocktest.Fake }

func newManualClock() *manualClock { return &manualClock{clocktest.New(time.Time{})} }

func (c *manualClock) armed() int { return c.Pending() }

// failingStore fails Save while fail is set.
type failingStore struct {
	MemoryStore
	mu    sync.Mutex
	fail  bool
	saves int
}

func (s *failingStore) Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	s.mu.Lock()
	s.saves++
	fail := s.fail
	s.mu.Unlock()
	if fail {
		return errors.New("store down")
	}
	return s.MemoryStore.Save(ctx, nodeID, ep, cluster, values, version)
}

func (s *failingStore) setFail(f bool) {
	s.mu.Lock()
	s.fail = f
	s.mu.Unlock()
}

func uintNode(v uint64) spec.Node {
	return spec.Node{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Uint: v}}
}

func boolNode(v bool) spec.Node {
	t := tlv.TypeBoolFalse
	if v {
		t = tlv.TypeBoolTrue
	}
	return spec.Node{El: tlv.Element{Type: t, Bool: v}}
}

func listNode(vs ...uint64) spec.Node {
	n := spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}}
	for _, v := range vs {
		n.Children = append(n.Children, uintNode(v))
	}
	return n
}

func ptr[T any](v T) *T { return &v }

// stored loads one cluster of the store.
func stored(t *testing.T, st Store, ep datatype.EndpointNumber, cluster datatype.ClusterID) (values map[datatype.AttributeID]spec.Node, version *datatype.DataVersion, ok bool) {
	t.Helper()
	eps, err := st.Load(context.Background(), "n")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range eps {
		if e.Number != ep {
			continue
		}
		for _, c := range e.Clusters {
			if c.ID != cluster {
				continue
			}
			out := map[datatype.AttributeID]spec.Node{}
			for k, b := range c.Values {
				n, err := decodeValue(b)
				if err != nil {
					t.Fatal(err)
				}
				out[k] = n
			}
			return out, c.Version, true
		}
	}
	return nil, nil, false
}

func newTestPersister(st Store, interval time.Duration, clk clock.Clock) (*persister, *sync.Mutex) {
	var image sync.Mutex
	return &persister{store: st, nodeID: "n", interval: interval, clock: clk, log: slog.New(slog.DiscardHandler), image: &image}, &image
}

// TestCacheWriteThrough: without an interval every externalSet is written
// at once (#persistInOrder, DatasourceCache.ts:206-210); a nil value deletes
// its key (EndpointStore.ts:86-87); the version follows
// (DatasourceCache.ts:191-194).
func TestCacheWriteThrough(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	p, image := newTestPersister(st, 0, newManualClock())
	image.Lock()
	c := newCache(p, 1, 6, nil, nil)
	p.addLocked(c.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(true)), 0xFFFB: ptr(listNode(0, 0xFFFB))}, new(datatype.DataVersion(7))))
	image.Unlock()
	_ = p.writes.drain(t.Context())
	values, version, ok := stored(t, st, 1, 6)
	if !ok || version == nil || *version != 7 || !values[0].El.Bool || len(values[0xFFFB].Children) != 2 {
		t.Fatalf("stored %v version %v", values, version)
	}
	image.Lock()
	p.addLocked(c.externalSet(map[datatype.AttributeID]*spec.Node{0: nil}, nil))
	c.invalidateVersion()
	p.addLocked(c.externalSet(map[datatype.AttributeID]*spec.Node{0xFFFC: ptr(uintNode(1))}, nil))
	image.Unlock()
	_ = p.writes.drain(t.Context())
	values, version, _ = stored(t, st, 1, 6)
	if _, has := values[0]; has || version != nil || values[0xFFFC].El.Uint != 1 {
		t.Fatalf("after delete and invalidation: %v version %v", values, version)
	}
	image.Lock()
	c.erase()
	p.addLocked(c.externalSet(map[datatype.AttributeID]*spec.Node{1: ptr(uintNode(1))}, nil))
	image.Unlock()
	_ = p.writes.drain(t.Context())
	if _, _, ok := stored(t, st, 1, 6); ok {
		t.Fatal("an erased cache is still stored, or wrote again")
	}
}

// TestCacheBuffered: with an interval the changes wait for the node's flush
// timer (ClientCacheBuffer.ts:166-180) and are written in one pass
// (:110-160); a failing write keeps its keys for the next cycle
// (:129-157); stop flushes (:101-108).
func TestCacheBuffered(t *testing.T) {
	t.Parallel()
	st := &failingStore{}
	clk := newManualClock()
	p, image := newTestPersister(st, 5*time.Second, clk)
	image.Lock()
	a := newCache(p, 1, 6, nil, nil)
	b := newCache(p, 2, 6, nil, nil)
	a.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(true))}, new(datatype.DataVersion(1)))
	b.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(false))}, nil)
	a.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(false))}, nil)
	image.Unlock()
	if clk.armed() != 1 {
		t.Fatalf("%d timers armed, want one per node", clk.armed())
	}
	if _, _, ok := stored(t, st, 1, 6); ok {
		t.Fatal("written before the flush")
	}
	st.setFail(true)
	clk.Advance(5 * time.Second)
	if _, _, ok := stored(t, st, 1, 6); ok || clk.armed() != 1 {
		t.Fatalf("a failed flush wrote, or was not re-armed (%d timers)", clk.armed())
	}
	st.setFail(false)
	clk.Advance(5 * time.Second)
	values, version, ok := stored(t, st, 1, 6)
	if !ok || values[0].El.Bool || version == nil || *version != 1 {
		t.Fatalf("after the retry: %v version %v", values, version)
	}
	if _, _, ok := stored(t, st, 2, 6); !ok {
		t.Fatal("the second cache was not flushed")
	}
	saves := st.saves
	clk.Advance(5 * time.Second)
	if st.saves != saves || clk.armed() != 0 {
		t.Fatal("a clean flush wrote again or re-armed")
	}
	image.Lock()
	a.externalSet(map[datatype.AttributeID]*spec.Node{1: ptr(uintNode(3))}, nil)
	b.externalSet(map[datatype.AttributeID]*spec.Node{1: ptr(uintNode(3))}, nil)
	b.discard()
	image.Unlock()
	_ = p.stop(context.Background())
	if values, _, _ := stored(t, st, 1, 6); values[1].El.Uint != 3 {
		t.Fatal("stop did not flush")
	}
	if values, _, _ := stored(t, st, 2, 6); len(values) != 1 {
		t.Fatal("a discarded cache was flushed")
	}
	image.Lock()
	a.externalSet(map[datatype.AttributeID]*spec.Node{2: ptr(uintNode(3))}, nil)
	image.Unlock()
	if clk.armed() != 0 {
		t.Fatal("a stopped persister armed its timer")
	}
	p.restart()
	if clk.armed() != 1 {
		t.Fatal("restart did not re-arm for the pending change")
	}
}

// blockingStore holds its first Save until release is closed.
type blockingStore struct {
	MemoryStore
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingStore) Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	s.once.Do(func() { close(s.entered) })
	<-s.release
	return s.MemoryStore.Save(ctx, nodeID, ep, cluster, values, version)
}

// TestPersisterStopWaitsForTheRunningFlush: a flush the timer started
// finishes before stop returns, so the erase that follows a stop cannot be
// overwritten by it — ClientCacheBuffer.close awaits the timer loop and
// drains the mutex the flushes run through (ClientCacheBuffer.ts:101-108,
// :166-180). The flush writes outside the node's lock, so without the wait a
// decommissioned node could be stored again.
func TestPersisterStopWaitsForTheRunningFlush(t *testing.T) {
	t.Parallel()
	st := &blockingStore{entered: make(chan struct{}), release: make(chan struct{})}
	clk := newManualClock()
	p, image := newTestPersister(st, 5*time.Second, clk)
	image.Lock()
	c := newCache(p, 1, 6, nil, nil)
	c.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(true))}, nil)
	image.Unlock()
	advanced := make(chan struct{})
	go func() {
		defer close(advanced)
		clk.Advance(5 * time.Second) // the timer's flush, held in Save
	}()
	<-st.entered
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = p.stop(context.Background())
	}()
	select {
	case <-stopped:
		t.Fatal("stop returned while the timer's flush was still writing")
	case <-time.After(50 * time.Millisecond):
	}
	close(st.release)
	<-stopped
	<-advanced
	if _, _, ok := stored(t, st, 1, 6); !ok {
		t.Fatal("the flush did not write")
	}
	if clk.armed() != 0 {
		t.Fatal("a timer stayed armed after stop")
	}
}

// TestMemoryStore: Load returns copies in order; the erase paths.
func TestMemoryStore(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	if eps, err := st.Load(context.Background(), "n"); err != nil || len(eps) != 0 {
		t.Fatalf("empty store: %v %v", eps, err)
	}
	b, _ := encodeValue(uintNode(9))
	for _, ep := range []uint16{2, 0, 1} {
		for _, c := range []uint32{6, 0x1D} {
			if err := st.Save(context.Background(), "n", datatype.EndpointNumber(ep), datatype.ClusterID(c), map[datatype.AttributeID][]byte{0: b}, new(datatype.DataVersion(ep))); err != nil {
				t.Fatal(err)
			}
		}
	}
	eps, _ := st.Load(context.Background(), "n")
	if len(eps) != 3 || eps[0].Number != 0 || eps[2].Number != 2 || eps[1].Clusters[0].ID != 6 || *eps[2].Clusters[1].Version != 2 {
		t.Fatalf("load %+v", eps)
	}
	eps[0].Clusters[0].Values[0][0] = 0xFF
	if again, _ := st.Load(context.Background(), "n"); again[0].Clusters[0].Values[0][0] == 0xFF {
		t.Fatal("Load does not copy")
	}
	_ = st.EraseCluster(context.Background(), "n", 2, 6)
	_ = st.EraseEndpoint(context.Background(), "n", 1)
	eps, _ = st.Load(context.Background(), "n")
	if len(eps) != 2 || len(eps[1].Clusters) != 1 {
		t.Fatalf("after the erases %+v", eps)
	}
	_ = st.Save(context.Background(), "m", 0, 6, map[datatype.AttributeID][]byte{0: b}, nil)
	if ids, err := st.NodeIDs(context.Background()); err != nil || !slices.Equal(ids, []string{"m", "n"}) {
		t.Fatalf("NodeIDs %v %v", ids, err)
	}
	_ = st.EraseNode(context.Background(), "n")
	if eps, _ := st.Load(context.Background(), "n"); len(eps) != 0 {
		t.Fatal("EraseNode left endpoints")
	}
	if ids, _ := st.NodeIDs(context.Background()); !slices.Equal(ids, []string{"m"}) {
		t.Fatalf("NodeIDs after EraseNode %v", ids)
	}
}

// TestMemoryStoreConcurrent exercises the store from many goroutines (run
// it under -race).
func TestMemoryStoreConcurrent(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	b, _ := encodeValue(uintNode(1))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprint("n", i%2)
			for j := range 50 {
				_ = st.Save(context.Background(), id, datatype.EndpointNumber(j%3), 6, map[datatype.AttributeID][]byte{datatype.AttributeID(j): b}, nil) //nolint:gosec // a test index
				_, _ = st.Load(context.Background(), id)
				if j%10 == 0 {
					_ = st.EraseEndpoint(context.Background(), id, 1)
				}
			}
		}()
	}
	wg.Wait()
}

// TestSettingsRoundTrip: the settings and the default subscription survive
// their stored form.
func TestSettingsRoundTrip(t *testing.T) {
	t.Parallel()
	floor := 2 * time.Second
	in := settings{disabled: true, autoSubscribe: true, maxEventNumber: 1 << 40, defaultSubscription: &SubscribeOptions{
		Attributes:       []im.ConcreteAttributePath{{Endpoint: 1, HasEndpoint: true, Cluster: 6, HasCluster: true}, {}},
		Events:           []im.ConcreteEventPath{},
		NoFabricFilter:   true,
		MinIntervalFloor: Interval(floor),
	}}
	values, err := in.encode()
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeSettings(values)
	if err != nil {
		t.Fatal(err)
	}
	ds := out.defaultSubscription
	if !out.disabled || !out.autoSubscribe || out.maxEventNumber != 1<<40 || ds == nil || len(ds.Attributes) != 2 ||
		ds.Attributes[0] != in.defaultSubscription.Attributes[0] || ds.Events == nil || len(ds.Events) != 0 ||
		!ds.NoFabricFilter || ds.KeepSubscriptions || ds.MinIntervalFloor != Interval(floor) || ds.MaxIntervalCeiling != (peer.Setting[time.Duration]{}) {
		t.Fatalf("round trip %+v %+v", out, ds)
	}
	ev := &SubscribeOptions{Events: []im.ConcreteEventPath{{Node: 1, HasNode: true, Event: 2, HasEvent: true, IsUrgent: true}}, MaxIntervalCeiling: Interval(floor)}
	b, _ := encodeSubscribeOptions(ev)
	n, _ := decodeValue(b)
	back, err := decodeSubscribeOptions(n)
	if err != nil || back.Attributes != nil || back.Events[0] != ev.Events[0] || back.MaxIntervalCeiling != Interval(floor) {
		t.Fatalf("event paths %+v %v", back, err)
	}
	if _, err := decodeSettings(entryFields{settingDisabled: {0x04, 0x01}}); err == nil {
		t.Fatal("a malformed setting decoded")
	}
	if _, err := decodeSettings(entryFields{settingDisabled: {0x15}}); err == nil {
		t.Fatal("a truncated setting decoded")
	}
}

// gatedStore holds Save until release is closed, counting the calls.
type gatedStore struct {
	MemoryStore
	entered chan struct{}
	release chan struct{}
}

func (b *gatedStore) Save(ctx context.Context, node string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	b.entered <- struct{}{}
	<-b.release
	return b.MemoryStore.Save(ctx, node, ep, cluster, values, version)
}

// TestFlushesAreSerialised: a direct flush stops the armed timer instead
// of leaving a second one next to it, and a flush waits for one that is
// writing, so an older snapshot cannot land after a newer one. Mirrors
// matter.js ClientCacheBuffer.ts:24, :79-80, :174-175 (one mutex for
// every flush).
func TestFlushesAreSerialised(t *testing.T) {
	t.Parallel()
	st := &gatedStore{entered: make(chan struct{}, 4), release: make(chan struct{})}
	clk := newManualClock()
	p, image := newTestPersister(st, time.Minute, clk)
	image.Lock()
	c := newCache(p, 1, 6, nil, nil)
	c.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(true))}, nil)
	image.Unlock()
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed, want 1", clk.Pending())
	}
	first := make(chan struct{})
	go func() { p.flush(); close(first) }()
	<-st.entered // the first flush is writing v1
	if clk.Pending() != 0 {
		t.Fatalf("%d timers armed after the direct flush, want 0", clk.Pending())
	}
	image.Lock()
	c.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(boolNode(false))}, nil)
	image.Unlock()
	second := make(chan struct{})
	go func() { p.flush(); close(second) }()
	select {
	case <-st.entered:
		t.Fatal("a second flush wrote while the first was writing")
	case <-time.After(50 * time.Millisecond):
	}
	close(st.release)
	<-first
	<-second
	values, _, _ := stored(t, &st.MemoryStore, 1, 6)
	if values[0].El.Bool {
		t.Fatal("the older flush landed last")
	}
	_ = p.stop(context.Background())
}

// TestHungStoreHasOneFlushWaiting: while the store hangs in a flush no timer
// is armed and nothing more is queued, however much changes; the next flush
// writes it all.
func TestHungStoreHasOneFlushWaiting(t *testing.T) {
	t.Parallel()
	st := &blockingStore{entered: make(chan struct{}), release: make(chan struct{})}
	clk := newManualClock()
	p, image := newTestPersister(st, time.Minute, clk)
	image.Lock()
	c := newCache(p, 1, 6, nil, nil)
	image.Unlock()
	set := func(v uint64) {
		image.Lock()
		c.externalSet(map[datatype.AttributeID]*spec.Node{0: ptr(uintNode(v))}, nil)
		image.Unlock()
	}
	set(1)
	flushed := make(chan struct{})
	go func() { defer close(flushed); clk.Advance(time.Minute) }()
	<-st.entered
	for v := uint64(2); v < 7; v++ {
		set(v)
		if clk.Pending() != 0 {
			t.Fatal("a timer is armed beside the flush that waits")
		}
	}
	p.writes.queue.mu.Lock()
	queued := len(p.writes.queue.jobs)
	p.writes.queue.mu.Unlock()
	if queued != 0 {
		t.Fatalf("%d writes queued behind the hung one", queued)
	}
	close(st.release)
	<-flushed
	if clk.Pending() != 1 {
		t.Fatalf("%d timers armed after the flush, want 1", clk.Pending())
	}
	clk.Advance(time.Minute)
	if values, _, _ := stored(t, &st.MemoryStore, 1, 6); values[0].El.Uint != 6 {
		t.Fatalf("stored %v", values)
	}
}
