// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/clock/clocktest"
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

// TestICDClientCloseRefusesNewWork: once close returned, no operation
// starts on the client — its doc says it waits for the operations, so none
// may begin after the wait.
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

// TestICDDecommissionDuringACommitRemovesThePeer: a decommission that runs
// while a registration's commit stores it — past its ownership check,
// before it feeds the peer table — still removes the peer the commit fed.
// Before, onDecommissioned read the fed peer before it took the state
// lock, found none, and the table kept the decommissioned peer with its
// key and handler.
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
		ch := c.commit(op)
		if ch != nil {
			reg := &ICDRegistration{Key: make([]byte, 16), CounterStart: 1}
			ch.persist(reg)
			c.feed(table, addr, reg, true)
			_ = ch.end(op.ctx)
		}
		committed <- ch != nil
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

// TestICDClientRefusesWorkOnceDeleted: a node the registry deletes refuses
// ICD work from onDeleted on — before its Close, which runs after the
// node's stop — so no operation can commit and feed the fabric's ICD table
// again.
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
		ch := c.commit(op)
		ch.persist(reg)
		_ = ch.end(op.ctx)
	}
	told := make(chan string, 2)
	second := make(chan struct{})
	c.OnRegistered(func(context.Context) {
		go func() { commit(nil); close(second) }()
		<-second // the second commit waits for nobody
		told <- "registered"
	})
	c.OnUnregistered(func(context.Context) { told <- "unregistered" })
	commit(&ICDRegistration{Key: make([]byte, 16)})
	if a, b := <-told, <-told; a != "registered" || b != "unregistered" {
		t.Fatalf("told %s, then %s", a, b)
	}
}

// sleepingICDClient is a client with a registered LIT peer that sleeps.
func sleepingICDClient(t *testing.T) (*ICDClient, *icd.PeerWakefulness, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Unix(1_000_000, 0))
	table := icd.NewPeerTable(fake, slog.New(slog.DiscardHandler))
	table.AddPeer(icd.Peer{PeerNodeID: 7, Key: make([]byte, 16)}, nil)
	w := table.WakefulnessFor(7)
	w.SetRequiresAwait(true)
	c := icdTestClient(t, &MemoryStore{}, table)
	c.fed = &PeerAddress{FabricIndex: 1, NodeID: 7}
	c.n.icd = c
	return c, w, fake
}

// TestUnregisterHoldThatRunsOutAfterTheClear: a caller whose hold runs out
// once the run may change the registration waits for the run's end.
func TestUnregisterHoldThatRunsOutAfterTheClear(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, _, fake := sleepingICDClient(t)
		answered := make(chan struct{})
		c.mu.Lock()
		op, err := c.startLocked(icdUnregistering, nil, func(op *icdOperation) error {
			select {
			case <-answered:
				return nil
			case <-op.ctx.Done():
				return op.ctx.Err()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		op.callers, op.committed = 1, true
		c.mu.Unlock()
		out := make(chan error, 1)
		go func() { out <- c.awaitUnregister(WithICDAwaitTimeout(t.Context(), time.Second), op) }()
		synctest.Wait()
		fake.Advance(time.Second)
		synctest.Wait()
		select {
		case err := <-out:
			t.Fatalf("the caller ended with its hold: %v", err)
		default:
		}
		close(answered)
		if err := <-out; err != nil {
			t.Fatal(err)
		}
	})
}

// TestAHoldThatPassesOnARemovedNodeSendsNothing: a node removed while a
// request's hold passes is refused after the hold; one whose delete failed
// takes requests again.
func TestAHoldThatPassesOnARemovedNodeSendsNothing(t *testing.T) {
	t.Parallel()
	c, w, _ := sleepingICDClient(t)
	w.NoteActive()
	table := c.env.table
	var was icdReception
	// The removal runs between the hold's first look and its end.
	c.env.table = func(f datatype.FabricIndex) *icd.PeerTable {
		c.env.table = table
		was = c.onDeleted()
		return table(f)
	}
	if err := c.n.AwaitAwake(t.Context()); !errors.Is(err, ErrClosed) {
		t.Errorf("the hold of a removed node: %v, want ErrClosed", err)
	}
	c.reopen(was)
	if err := c.n.AwaitAwake(t.Context()); err != nil {
		t.Errorf("after the delete failed: %v", err)
	}
}
