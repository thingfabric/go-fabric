// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/store"
)

func icdTestClient(t *testing.T, st Store, table *icd.PeerTable) *ICDClient {
	t.Helper()
	n, err := NewNode(context.Background(), NodeConfig{ID: "n", Store: st, Interaction: interaction.Bind(nil, interaction.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	return newICDClient(n, icdEnv{
		table:     func(datatype.FabricIndex) *icd.PeerTable { return table },
		ownNodeID: func(datatype.FabricIndex) (datatype.NodeID, bool) { return 1, true },
	})
}

// TestICDClientCloseRefusesNewWork (review II, R2-P6-conc-2308): once close
// returned, no operation starts on the client — its doc says it waits for
// the operations, so none may begin after the wait. Before, startLocked
// started the operation's goroutine after close, an Add after Wait.
func TestICDClientCloseRefusesNewWork(t *testing.T) {
	t.Parallel()
	c := icdTestClient(t, &MemoryStore{}, nil)
	c.close()
	ran := make(chan struct{}, 1)
	c.mu.Lock()
	op, err := c.startLocked(icdRefreshing, nil, func(*icdOperation) error { ran <- struct{}{}; return nil })
	c.mu.Unlock()
	if err == nil || op != nil {
		t.Fatalf("startLocked after close = %v, %v; want a refusal", op, err)
	}
	if !errors.Is(err, ErrICDAbandoned) {
		t.Fatalf("startLocked after close = %v, want ErrICDAbandoned", err)
	}
	select {
	case <-ran:
		t.Fatal("an operation ran after close")
	default:
	}
}

// icdSaveBlocker blocks the first ICD Save until release is closed.
type icdSaveBlocker struct {
	*MemoryStore
	saving  chan struct{}
	release chan struct{}
}

func (s *icdSaveBlocker) SaveEntries(ctx context.Context, id string, entries map[store.SettingKey]map[uint32][]byte) error {
	if _, ok := entries[entryICD]; ok && s.saving != nil {
		close(s.saving)
		s.saving = nil
		<-s.release
	}
	return s.MemoryStore.SaveEntries(ctx, id, entries)
}

// TestICDDecommissionDuringACommitRemovesThePeer (review II,
// R2-P6-conc-2353): a decommission that runs while a registration's commit
// stores it — past its ownership check, before it feeds the peer table —
// still removes the peer the commit fed. Before, onDecommissioned read the
// fed peer before it took the state lock, found none, and the table kept
// the decommissioned peer with its key and handler.
func TestICDDecommissionDuringACommitRemovesThePeer(t *testing.T) {
	t.Parallel()
	table := icd.NewPeerTable(clock.System{}, slog.New(slog.DiscardHandler))
	st := &icdSaveBlocker{MemoryStore: &MemoryStore{}, saving: make(chan struct{}), release: make(chan struct{})}
	saving := st.saving
	c := icdTestClient(t, st, table)
	addr := PeerAddress{FabricIndex: 1, NodeID: 0x42}
	op := &icdOperation{kind: icdRegistering, done: make(chan struct{})}
	op.ctx, op.cancel = t.Context(), func() {}
	c.mu.Lock()
	c.op = op
	c.mu.Unlock()
	committed := make(chan bool, 1)
	go func() {
		owned, _ := c.commitIfOwned(op, func() *storeWrite {
			reg := &ICDRegistration{Key: make([]byte, 16), CounterStart: 1}
			w := c.persist(reg)
			c.feed(table, addr, reg, true)
			return w
		})
		committed <- owned
	}()
	<-saving
	decommissioned := make(chan struct{})
	go func() { _ = c.onDecommissioned(context.Background()); close(decommissioned) }()
	// Before the fix the decommission ran ahead of the commit and ended
	// here; the fixed order waits for the commit, so it is given the
	// scheduler for a while and the commit is released either way.
	for i := 0; i < 10_000; i++ {
		select {
		case <-decommissioned:
			i = 10_000
		default:
			runtime.Gosched()
		}
	}
	close(st.release)
	if !<-committed {
		t.Fatal("the commit did not run")
	}
	<-decommissioned
	if _, ok := table.PeerFor(addr.NodeID); ok {
		t.Fatal("the fabric's ICD table keeps the decommissioned peer")
	}
	c.mu.Lock()
	fed := c.fed
	c.mu.Unlock()
	if fed != nil {
		t.Fatalf("fed = %v after decommission, want nil", fed)
	}
}

// TestICDClientRefusesWorkOnceDeleted (review II, R2-P6-store-2354,
// fable-read-6b-ctl item 4): a node the registry deletes refuses ICD work
// from onDeleted on — before its Close, which runs after the node's stop —
// so no operation can commit and feed the fabric's ICD table again.
func TestICDClientRefusesWorkOnceDeleted(t *testing.T) {
	t.Parallel()
	c := icdTestClient(t, &MemoryStore{}, nil)
	c.onDeleted()
	ran := make(chan struct{}, 1)
	c.mu.Lock()
	op, err := c.startLocked(icdRegistering, &ICDRegisterOptions{}, func(*icdOperation) error { ran <- struct{}{}; return nil })
	c.mu.Unlock()
	if op != nil || !errors.Is(err, ErrICDAbandoned) {
		t.Fatalf("startLocked after onDeleted = %v, %v; want ErrICDAbandoned", op, err)
	}
	select {
	case <-ran:
		t.Fatal("an operation ran after onDeleted")
	default:
	}
	c.close()
}

// TestICDAnnouncementsOfTwoCommitsAreOrdered: a listener is told of a
// second commit only after the first one's listeners returned, whichever
// goroutine committed it.
func TestICDAnnouncementsOfTwoCommitsAreOrdered(t *testing.T) {
	t.Parallel()
	c := icdTestClient(t, &MemoryStore{}, nil)
	commit := func(reg *ICDRegistration) {
		op := &icdOperation{ctx: t.Context()}
		c.mu.Lock()
		c.op = op
		c.mu.Unlock()
		_, _ = c.commitIfOwned(op, func() *storeWrite { return c.persist(reg) })
	}
	told := make(chan string, 2)
	second := make(chan struct{})
	c.OnRegistered(func(context.Context) {
		go func() { commit(nil); close(second) }()
		select {
		case <-second:
		case <-time.After(10 * time.Second): // names the failure only: the second commit waits for nobody
			t.Error("the second commit waits for the first one's listener")
		}
		told <- "registered"
	})
	c.OnUnregistered(func(context.Context) { told <- "unregistered" })
	commit(&ICDRegistration{Key: make([]byte, 16)})
	if a, b := <-told, <-told; a != "registered" || b != "unregistered" {
		t.Fatalf("told %s, then %s", a, b)
	}
}
