// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import (
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/channel"
)

// evictions collects the eviction hook's calls.
type evictions struct {
	mu    sync.Mutex
	ids   []datatype.SessionID
	cause []EvictionCause
}

func (e *evictions) hook(id datatype.SessionID, c EvictionCause) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ids, e.cause = append(e.ids, id), append(e.cause, c)
}

func (e *evictions) snapshot() ([]datatype.SessionID, []EvictionCause) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]datatype.SessionID(nil), e.ids...), append([]EvictionCause(nil), e.cause...)
}

// TestOnSessionEvictedNamesThePerPeerCap: a session beyond a peer's cap
// evicts the peer's least recently active session, and the eviction hook
// names it with EvictedPerPeer before its close.
func TestOnSessionEvictedNamesThePerPeerCap(t *testing.T) {
	t.Parallel()
	m := NewManager(newMinimalFakeStore())
	ev := &evictions{}
	var order []string
	var mu sync.Mutex
	// Several observers each hear the eviction; a removed one does not,
	// and one that panics stops neither the others nor the close.
	stopped := &evictions{}
	stop := m.OnSessionEvicted(stopped.hook)
	stop()
	stop()
	m.OnSessionEvicted(func(datatype.SessionID, EvictionCause) { panic("observer fails") })
	m.OnSessionEvicted(func(id datatype.SessionID, c EvictionCause) {
		mu.Lock()
		order = append(order, "evicted")
		mu.Unlock()
		ev.hook(id, c)
	})
	m.OnSessionClose(func(datatype.SessionID) {
		mu.Lock()
		order = append(order, "closed")
		mu.Unlock()
	})
	first, err := m.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openStaked(m, first, 1, 0xB0B, 0xA11, 0x1000, nil, closeParityKeys(0)); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= MaxSessionsPerPeer; i++ {
		stake, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		e, err := openStaked(m, stake, 1, 0xB0B, 0xA11, datatype.SessionID(0x1000+uint16(i)), nil, closeParityKeys(byte(i)))
		if err != nil {
			t.Fatal(err)
		}
		e.MarkActiveRx()
	}
	ids, causes := ev.snapshot()
	if len(ids) != 1 || ids[0] != first.ID || causes[0] != EvictedPerPeer {
		t.Fatalf("evicted %v %v, want [%d] [%s]", ids, causes, first.ID, EvictedPerPeer)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) < 2 || order[0] != "evicted" || order[1] != "closed" {
		t.Errorf("hook order %v, want the eviction before the close", order)
	}
	if ids, _ := stopped.snapshot(); len(ids) != 0 {
		t.Errorf("a removed observer heard %v", ids)
	}
}

// TestOnSessionEvictedNamesTheFullTable: a stake at a full table evicts a
// session, named EvictedTableFull.
func TestOnSessionEvictedNamesTheFullTable(t *testing.T) {
	t.Parallel()
	m := NewManager(newMinimalFakeStore())
	ev := &evictions{}
	m.OnSessionEvicted(ev.hook)
	keys := lifecycleKeys(1)
	sess, err := channel.New(channel.Config{EncryptKey: keys.R2IKey[:], DecryptKey: keys.I2RKey[:], LocalNodeID: 1, PeerNodeID: 2})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	m.mu.Lock()
	for id := uint16(1); id <= SessionIDSpace; id++ {
		m.sessions[datatype.SessionID(id)] = &Entry{
			sessionID: datatype.SessionID(id), fabricIndex: 1, session: sess,
			lastActivity: base, lastActivityMono: time.Duration(id) * time.Second, createdAt: base,
		}
	}
	m.mu.Unlock()
	if _, err := m.AllocateStake(); err != nil {
		t.Fatal(err)
	}
	ids, causes := ev.snapshot()
	if len(ids) != 1 || causes[0] != EvictedTableFull {
		t.Fatalf("evicted %v %v, want one %s", ids, causes, EvictedTableFull)
	}
}

// TestEvictionCauseString holds the causes' names, which the device-side
// reachability report records as close reasons.
func TestEvictionCauseString(t *testing.T) {
	for c, want := range map[EvictionCause]string{EvictedPerPeer: "evicted-per-peer", EvictedTableFull: "evicted-table-full", EvictedIdle: "idle"} {
		if got := c.String(); got != want {
			t.Errorf("%d: %q, want %q", c, got, want)
		}
	}
}
