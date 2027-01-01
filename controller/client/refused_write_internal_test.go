// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// reportTo applies values at version to c and adds their write, as a report of the
// peer does.
func reportTo(p *persister, c *cache, version uint32, values map[datatype.AttributeID]uint64) {
	nodes := map[datatype.AttributeID]*spec.Node{}
	for k, v := range values {
		nodes[k] = ptr(uintNode(v))
	}
	p.image.Lock()
	defer p.image.Unlock()
	p.addLocked(c.externalSet(nodes, new(datatype.DataVersion(version))))
}

// TestRefusedWriteIsCarriedByTheNext: a value the store refused is stored with
// the next write of its cluster. Alone that write would put its version over the
// old value, and the peer, asked for what changed since that version, would never
// send the value again.
func TestRefusedWriteIsCarriedByTheNext(t *testing.T) {
	t.Parallel()
	for name, queued := range map[string]bool{"a write after the refusal": false, "a write that was waiting": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &failNth{}
			p, _ := newTestPersister(st, 0, newManualClock())
			c := newCache(p, 1, 6, nil, nil)
			reportTo(p, c, 4, map[datatype.AttributeID]uint64{0: 1, 1: 1})
			_ = p.writes.drain(t.Context())
			st.refuse = 2
			hold, release := make(chan struct{}), func() {}
			if queued { // both writes are collected before the first is refused
				p.writes.add(func(context.Context) error { <-hold; return nil })
				release = func() { close(hold) }
			}
			reportTo(p, c, 5, map[datatype.AttributeID]uint64{0: 2})
			if !queued {
				_ = p.writes.drain(t.Context())
			}
			reportTo(p, c, 6, map[datatype.AttributeID]uint64{1: 2})
			release()
			_ = p.writes.drain(t.Context())
			values, version, _ := stored(t, st, 1, 6)
			if version == nil || *version != 6 || values[0].El.Uint != 2 || values[1].El.Uint != 2 {
				t.Fatalf("stored %v at version %v, want both attributes 2 at 6", values, version)
			}
			if len(c.dirty) != 0 || c.versionDirty {
				t.Errorf("still owed: %v, the version %v", c.dirty, c.versionDirty)
			}
		})
	}
}

// failNth refuses the refuse-th Save, counted from 1.
type failNth struct {
	MemoryStore
	refuse, saves int
}

func (s *failNth) Save(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID, values map[datatype.AttributeID][]byte, version *datatype.DataVersion) error {
	s.saves++
	if s.saves == s.refuse {
		return errors.New("store full")
	}
	return s.MemoryStore.Save(ctx, nodeID, ep, cluster, values, version)
}

// TestRefusedWriteIsTriedAgain: where no other write of the cluster comes, the
// refused one is made again on a timer, after a minute and then after twice as
// long each time, an hour at most; a write that succeeds begins anew.
func TestRefusedWriteIsTriedAgain(t *testing.T) {
	t.Parallel()
	st, clk := &failingStore{}, newManualClock()
	p, _ := newTestPersister(st, 0, clk)
	c := newCache(p, 1, 6, nil, nil)
	st.setFail(true)
	reportTo(p, c, 5, map[datatype.AttributeID]uint64{0: 2})
	_ = p.writes.drain(t.Context())
	saves := 1
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		clk.Advance(wait - time.Second)
		if st.saves != saves {
			t.Fatalf("tried again before %v", wait)
		}
		clk.Advance(time.Second)
		saves++
		if st.saves != saves {
			t.Fatalf("%d writes, want %d after %v", st.saves, saves, wait)
		}
	}
	st.setFail(false)
	clk.Advance(time.Hour)
	if values, version, _ := stored(t, st, 1, 6); version == nil || *version != 5 || values[0].El.Uint != 2 {
		t.Fatalf("stored %v at version %v", values, version)
	}
	if clk.armed() != 0 {
		t.Error("a timer is armed with nothing to write")
	}
	st.setFail(true)
	reportTo(p, c, 6, map[datatype.AttributeID]uint64{0: 3})
	_ = p.writes.drain(t.Context())
	st.setFail(false)
	clk.Advance(time.Minute)
	if values, _, _ := stored(t, st, 1, 6); values[0].El.Uint != 3 {
		t.Fatalf("stored %v a minute after the next refusal", values)
	}
}

// refusingErases refuses the erases while fail is set.
type refusingErases struct {
	MemoryStore
	fail bool
}

func (s *refusingErases) EraseCluster(ctx context.Context, nodeID string, ep datatype.EndpointNumber, cluster datatype.ClusterID) error {
	if s.fail {
		return errors.New("store full")
	}
	return s.MemoryStore.EraseCluster(ctx, nodeID, ep, cluster)
}

func (s *refusingErases) EraseEndpoint(ctx context.Context, nodeID string, ep datatype.EndpointNumber) error {
	if s.fail {
		return errors.New("store full")
	}
	return s.MemoryStore.EraseEndpoint(ctx, nodeID, ep)
}

// TestRefusedEraseIsMadeAgain: a cluster or an endpoint the peer removed leaves
// the store once the store works again, by itself or ahead of the next write: an
// endpoint that came back keeps what it reported then.
func TestRefusedEraseIsMadeAgain(t *testing.T) {
	t.Parallel()
	st, clk := &refusingErases{}, newManualClock()
	p, image := newTestPersister(st, 0, clk)
	gone, back := newCache(p, 1, 6, nil, nil), newCache(p, 2, 6, nil, nil)
	reportTo(p, gone, 1, map[datatype.AttributeID]uint64{0: 1})
	reportTo(p, back, 1, map[datatype.AttributeID]uint64{0: 1, 1: 1})
	_ = p.writes.drain(t.Context())
	st.fail = true
	image.Lock()
	gone.erase()
	back.discard()
	p.eraseEndpoint(2)
	image.Unlock()
	_ = p.writes.drain(t.Context())
	if _, _, ok := stored(t, st, 1, 6); !ok {
		t.Fatal("the store erased what it refused to")
	}
	reportTo(p, newCache(p, 2, 6, nil, nil), 2, map[datatype.AttributeID]uint64{0: 7})
	_ = p.writes.drain(t.Context())
	st.fail = false
	clk.Advance(time.Hour)
	if _, _, ok := stored(t, st, 1, 6); ok {
		t.Error("the erased cluster is still stored")
	}
	values, version, ok := stored(t, st, 2, 6)
	if !ok || len(values) != 1 || values[0].El.Uint != 7 || version == nil || *version != 2 {
		t.Errorf("the endpoint that came back: %v at version %v, want attribute 0 alone, 7 at 2", values, version)
	}
	if clk.armed() != 0 {
		t.Error("a timer is armed with nothing to erase")
	}
}

// refusingEntries refuses the entries while fail is set.
type refusingEntries struct {
	MemoryStore
	fail atomic.Bool
}

func (s *refusingEntries) SaveEntries(ctx context.Context, nodeID string, entries map[store.SettingKey]map[uint32][]byte) error {
	if s.fail.Load() {
		return errors.New("store full")
	}
	return s.MemoryStore.SaveEntries(ctx, nodeID, entries)
}

// TestRefusedSaveOfAnErasedNodeIsNotMadeAgain: it would bring back rows of a node
// that is gone.
func TestRefusedSaveOfAnErasedNodeIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	st, clk := &refusingEntries{}, newManualClock()
	p, _ := newTestPersister(st, 0, clk)
	e := entryWrites{writes: &p.writes, clock: clk, log: p.log}
	st.fail.Store(true)
	w := e.save(recordEntry, func(io context.Context) error {
		return st.SaveEntries(io, "n", map[store.SettingKey]map[uint32][]byte{entryRecord: {recHostname: {1}}})
	})
	if err := w.wait(t.Context()); err == nil || clk.armed() != 1 {
		t.Fatalf("the save: %v, %d timers, want it refused and one", err, clk.armed())
	}
	e.end()
	st.fail.Store(false)
	clk.Advance(time.Hour)
	if ids, _ := st.NodeIDs(t.Context()); len(ids) != 0 || clk.armed() != 0 {
		t.Errorf("rows of %v, %d timers, want none", ids, clk.armed())
	}
}
