// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package operational_test

import (
	"slices"
	"sync"
	"testing"
	"time"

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
func TestOnSessionCloseObserversRunInRegistrationOrderOnEveryPath(t *testing.T) {
	t.Parallel()
	keys := testKeys()
	paths := []struct {
		name  string
		close func(m *operational.Manager, e *operational.Entry)
	}{
		{"Close", func(m *operational.Manager, e *operational.Entry) { _ = m.Close(e.SessionID) }},
		{"CloseEntry", func(m *operational.Manager, e *operational.Entry) { m.CloseEntry(e) }},
		{"CloseFabric", func(m *operational.Manager, e *operational.Entry) { m.CloseFabric(e.FabricIndex()) }},
		{"CloseFabricExcept", func(m *operational.Manager, e *operational.Entry) { m.CloseFabricExcept(e.FabricIndex(), 0) }},
		{"ClosePeerLostBefore", func(m *operational.Manager, e *operational.Entry) {
			m.ClosePeerLostBefore(e.FabricIndex(), 0x20, m.RegistrationCount())
		}},
		{"CloseAllGraceful", func(m *operational.Manager, _ *operational.Entry) { m.CloseAllGraceful(time.Now().Add(time.Second)) }},
	}
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			m, _ := newTestManager()
			var log closeLog
			m.OnSessionClose(log.observer("a"))
			stopB := m.OnSessionClose(log.observer("b"))
			m.OnSessionClose(log.observer("c"))
			e, err := m.OpenFromSigma(1, 0x10, 0x20, keys)
			if err != nil {
				t.Fatal(err)
			}
			tag := string(rune('0' + int(e.SessionID)%10))
			p.close(m, e)
			if got, want := log.take(), []string{"a:" + tag, "b:" + tag, "c:" + tag}; !slices.Equal(got, want) {
				t.Fatalf("observer calls = %v, want %v", got, want)
			}

			stopB()
			stopB()
			e2, err := m.OpenFromSigma(1, 0x10, 0x20, keys)
			if err != nil {
				t.Fatal(err)
			}
			tag = string(rune('0' + int(e2.SessionID)%10))
			p.close(m, e2)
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
	m, _ := newTestManager()
	var log closeLog
	m.OnSessionClose(log.observer("a"))
	m.OnSessionClose(func(datatype.SessionID) { panic("observer") })
	m.OnSessionClose(log.observer("c"))
	e1, err := m.OpenFromSigma(3, 0x10, 0x20, keys)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := m.OpenFromSigma(3, 0x10, 0x30, keys)
	if err != nil {
		t.Fatal(err)
	}
	m.CloseFabric(3)
	got := log.take()
	if len(got) != 4 {
		t.Fatalf("observer calls = %v, want a and c for both sessions", got)
	}
	for _, id := range []datatype.SessionID{e1.SessionID, e2.SessionID} {
		if _, err := m.Get(id); err == nil {
			t.Fatalf("session %d still in the table after its close", id)
		}
	}
}

// TestOnSessionCloseObserverMayCallBackIntoTheManager pins that observers
// run outside the manager's locks: an observer that reads the table and
// closes another session does not deadlock, and the second close reaches
// the observers too.
func TestOnSessionCloseObserverMayCallBackIntoTheManager(t *testing.T) {
	t.Parallel()
	keys := testKeys()
	m, _ := newTestManager()
	e1, err := m.OpenFromSigma(1, 0x10, 0x20, keys)
	if err != nil {
		t.Fatal(err)
	}
	e2, err := m.OpenFromSigma(2, 0x10, 0x30, keys)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var closed []datatype.SessionID
	m.OnSessionClose(func(id datatype.SessionID) {
		mu.Lock()
		closed = append(closed, id)
		mu.Unlock()
		if id == e1.SessionID {
			_, _ = m.Get(e2.SessionID)
			_ = m.Close(e2.SessionID)
		}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = m.Close(e1.SessionID)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a close observer calling back into the manager deadlocked")
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []datatype.SessionID{e1.SessionID, e2.SessionID}; !slices.Equal(closed, want) {
		t.Fatalf("closed = %v, want %v", closed, want)
	}
}
