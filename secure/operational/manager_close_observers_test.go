// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
)

// closeLog records the close observers' calls in the order they ran.
type closeLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *closeLog) observer(tag string) func(datatype.SessionID) {
	return func(id datatype.SessionID) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.calls = append(l.calls, tag+":"+string(rune('0'+int(id)%10)))
	}
}

func (l *closeLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.calls
	l.calls = nil
	return out
}

// TestOnSessionCloseObserversRunInRegistrationOrderOnEveryPath pins the
// observer contract of [operational.Manager.OnSessionClose]: every close
// path reaches every observer exactly once per session, in the order the
// observers were registered, and a removed observer is not called again.
// The paths are the direct closes, the idle reaper (on a fake clock), the
// per-peer eviction of a peer's sixth session, the eviction of a full
// table by AllocateStake and ClosePASESessions (C3 L4).
func TestOnSessionCloseObserversRunInRegistrationOrderOnEveryPath(t *testing.T) {
	t.Parallel()
	keys := testKeys()
	type closer func(t *testing.T, m *operational.Manager, clk *clocktest.Fake, e *operational.Entry, peer datatype.NodeID)
	paths := []struct {
		name  string
		pase  bool
		close closer
	}{
		{"Close", false, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			_ = m.Close(e.SessionID())
		}},
		{"CloseEntry", false, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			m.CloseEntry(e)
		}},
		{"CloseFabric", false, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			m.CloseFabric(e.FabricIndex())
		}},
		{"CloseFabricExcept", false, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			m.CloseFabricExcept(e.FabricIndex(), 0)
		}},
		{"ClosePeerLostBefore", false, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, peer datatype.NodeID) {
			m.ClosePeerLostBefore(e.FabricIndex(), peer, m.RegistrationCount())
		}},
		{"CloseAllGraceful", false, func(_ *testing.T, m *operational.Manager, clk *clocktest.Fake, _ *operational.Entry, _ datatype.NodeID) {
			m.CloseAllGraceful(clk.Now().Add(time.Second))
		}},
		{"ClosePASESessions", true, func(_ *testing.T, m *operational.Manager, _ *clocktest.Fake, _ *operational.Entry, _ datatype.NodeID) {
			m.ClosePASESessions()
		}},
		// The reaper sweeps on the fake clock, poll by poll, until the
		// idle session is gone; StopReaper waits for the sweep that
		// closed it, observers included.
		{"idle reaper", false, func(t *testing.T, m *operational.Manager, clk *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			t.Helper()
			m.StartReaper(context.Background(), 30*time.Second, 10*time.Second)
			defer m.StopReaper()
			for range 10_000 {
				if _, err := m.Get(e.SessionID()); err != nil {
					return
				}
				clk.Advance(10 * time.Second)
				clk.Yield()
			}
			t.Fatalf("session %d was not reaped", e.SessionID())
		}},
		// The peer opens MaxSessionsPerPeer more sessions, each active
		// once opened: the last one evicts e, the least recently active.
		{"per-peer eviction", false, func(t *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, peer datatype.NodeID) {
			t.Helper()
			for range operational.MaxSessionsPerPeer {
				x, err := openSigmaFresh(m, e.FabricIndex(), 0x10, peer, keys)
				if err != nil {
					t.Fatal(err)
				}
				x.MarkActiveRx()
			}
		}},
		// Every other id held by an active session of e's fabric: the
		// stake takes e's, the least recently active.
		{"full-table eviction", false, func(t *testing.T, m *operational.Manager, _ *clocktest.Fake, e *operational.Entry, _ datatype.NodeID) {
			t.Helper()
			drop := operational.FillTableForTest(t, m, e.FabricIndex())
			defer drop()
			stake, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			if stake.ID != e.SessionID() {
				t.Fatalf("AllocateStake took id %d, want e's %d", stake.ID, e.SessionID())
			}
			m.ReleaseStake(stake)
		}},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			m := operational.NewManager()
			clk := clocktest.New(time.UnixMilli(1_700_000_000_000))
			m.SetClock(clk)
			var log closeLog
			m.OnSessionClose(log.observer("a"))
			stopB := m.OnSessionClose(log.observer("b"))
			m.OnSessionClose(log.observer("c"))
			// Each round opens its session for its own peer, so what a
			// round leaves open (the per-peer eviction's newer sessions)
			// is not the next round's peer.
			open := func(peer datatype.NodeID) *operational.Entry {
				var e *operational.Entry
				var err error
				if p.pase {
					e, err = openPaseFresh(m, 0x10, peer, 0x30, []byte("shared-secret"))
				} else {
					e, err = openSigmaFresh(m, 1, 0x10, peer, keys)
				}
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			e := open(0x20)
			tag := string(rune('0' + int(e.SessionID())%10))
			p.close(t, m, clk, e, 0x20)
			if got, want := log.take(), []string{"a:" + tag, "b:" + tag, "c:" + tag}; !slices.Equal(got, want) {
				t.Fatalf("observer calls = %v, want %v", got, want)
			}

			stopB()
			stopB()
			e2 := open(0x21)
			tag = string(rune('0' + int(e2.SessionID())%10))
			p.close(t, m, clk, e2, 0x21)
			if got, want := log.take(), []string{"a:" + tag, "c:" + tag}; !slices.Equal(got, want) {
				t.Fatalf("after stop: observer calls = %v, want %v", got, want)
			}
		})
	}
}

// TestOnSessionClosePanickingObserverLeavesTheCloseComplete pins that an
// observer's panic is contained: the session is out of the table, the
// observers after it run, and every other session of the same close is
// still reported to all of them.
func TestOnSessionClosePanickingObserverLeavesTheCloseComplete(t *testing.T) {
	t.Parallel()
	keys := testKeys()
	m := operational.NewManager()
	var log closeLog
	m.OnSessionClose(log.observer("a"))
	m.OnSessionClose(func(datatype.SessionID) { panic("observer") })
	m.OnSessionClose(log.observer("c"))
	e1, err := openSigmaFresh(m, 3, 0x10, 0x20, keys)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := openSigmaFresh(m, 3, 0x10, 0x30, keys)
	if err != nil {
		t.Fatal(err)
	}
	m.CloseFabric(3)
	got := log.take()
	if len(got) != 4 {
		t.Fatalf("observer calls = %v, want a and c for both sessions", got)
	}
	for _, id := range []datatype.SessionID{e1.SessionID(), e2.SessionID()} {
		if _, err := m.Get(id); err == nil {
			t.Fatalf("session %d still in the table after its close", id)
		}
	}
}

// TestOnSessionCloseObserverMayCallBackIntoTheManager pins that observers
// run outside the manager's locks: an observer that reads the table and
// closes another session does not deadlock, and the second close reaches
// the observers too (a deadlock shows as the test's timeout).
func TestOnSessionCloseObserverMayCallBackIntoTheManager(t *testing.T) {
	t.Parallel()
	keys := testKeys()
	m := operational.NewManager()
	e1, err := openSigmaFresh(m, 1, 0x10, 0x20, keys)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := openSigmaFresh(m, 2, 0x10, 0x30, keys)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var closed []datatype.SessionID
	m.OnSessionClose(func(id datatype.SessionID) {
		mu.Lock()
		closed = append(closed, id)
		mu.Unlock()
		if id == e1.SessionID() {
			_, _ = m.Get(e2.SessionID())
			_ = m.Close(e2.SessionID())
		}
	})
	// A deadlock here hangs the test until the package's -timeout.
	_ = m.Close(e1.SessionID())
	mu.Lock()
	defer mu.Unlock()
	if want := []datatype.SessionID{e1.SessionID(), e2.SessionID()}; !slices.Equal(closed, want) {
		t.Fatalf("closed = %v, want %v", closed, want)
	}
}
