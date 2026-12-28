// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// fakeNode is a node that records what is read of it.
type fakeNode struct {
	name string

	mu       sync.Mutex
	offline  bool
	selected int // how many attributes the rules select of it
	reads    [][]client.AttributePath
	err      error
	slow     bool
	reading  int
}

func (n *fakeNode) id() string { return n.name }

func (n *fakeNode) connected() bool { n.mu.Lock(); defer n.mu.Unlock(); return !n.offline }

func (n *fakeNode) deferred() bool { return false }

func (n *fakeNode) selects(Rule) (paths []client.AttributePath) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.selected {
		paths = append(paths, client.AttributeAt(1, 0xFFF1FC21, datatype.AttributeID(0xFFF10000+i)))
	}
	return paths
}

func (n *fakeNode) read(ctx context.Context, paths []client.AttributePath) error {
	n.mu.Lock()
	n.reads = append(n.reads, slices.Clone(paths))
	slow, err := n.slow, n.err
	n.reading++
	n.mu.Unlock()
	if slow {
		<-ctx.Done()
		err = ctx.Err()
	}
	n.mu.Lock()
	n.reading--
	n.mu.Unlock()
	return err
}

func (n *fakeNode) set(f func()) { n.mu.Lock(); defer n.mu.Unlock(); f() }

// after lets d pass and checks how many reads there were until then.
func (n *fakeNode) after(t *testing.T, d time.Duration, want int) {
	t.Helper()
	time.Sleep(d)
	synctest.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.reads) != want {
		t.Errorf("after %v: %d reads of %s, want %d", d, len(n.reads), n.name, want)
	}
}

const pastFirst = 31 * time.Second

// minute is a rule at the shortest times.
var minute = Rule{Name: "test", Select: func(*client.Node) []client.AttributePath { return nil }}

func newFakeService(rules []Rule, nodes ...*fakeNode) *Service {
	return newService(Config{Rules: rules, Clock: clock.System{}}, func(id string) member {
		for _, n := range nodes {
			if n.name == id {
				return n
			}
		}
		return nil
	})
}

// TestServiceParityMatterjsServer are the polling cases of matterjs-server's
// packages/ws-controller/test/CustomClusterPollerTest.ts and
// ThreadDetailsPollerTest.ts at 9df552b, by name. Both pollers are rules of
// one service here, so a case they share is one.
func TestServiceParityMatterjsServer(t *testing.T) {
	t.Parallel()
	run := func(name string, rule Rule, f func(t *testing.T, s *Service, a, b *fakeNode)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, b := &fakeNode{name: "a", selected: 1}, &fakeNode{name: "b", selected: 1}
				s := newFakeService([]Rule{rule}, a, b)
				defer s.Close()
				f(t, s, a, b)
			})
		})
	}
	run("polls a registered node once the initial delay elapses", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(t, 0, 0)
		a.after(t, pastFirst, 1)
	})
	run("skips a node that is not connected", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.set(func() { a.offline = true })
		a.after(t, pastFirst, 0)
		a.set(func() { a.offline = false })
		a.after(t, MinInterval, 1)
	})
	run("ignores a node the rule selects nothing of", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		a.set(func() { a.selected = 0 })
		s.update(a)
		a.after(t, pastFirst+MinInterval, 0)
	})
	// "does not return from stop() while a read is still in flight": here
	// Close ends the read, and none runs once it returned.
	run("ends a read in flight on Close", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		a.set(func() { a.slow = true })
		s.update(a)
		a.after(t, pastFirst, 1)
		if a.reading != 1 {
			t.Fatal("no read in flight")
		}
		s.Close()
		if a.reading != 0 {
			t.Error("a read outlived Close")
		}
	})
	run("keeps polling the remaining nodes after a read fails", minute, func(t *testing.T, s *Service, a, b *fakeNode) {
		a.set(func() { a.err = errors.New("no") })
		s.update(a)
		s.update(b)
		a.after(t, pastFirst, 1)
		b.after(t, 3*time.Second, 1)
		a.after(t, MinInterval, 2)
	})
	run("polls at the default one minute interval when none is configured", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(t, pastFirst, 1)
		a.after(t, time.Minute, 2)
	})
	run("polls at a configured interval instead of the default", Rule{Interval: 5 * time.Minute, First: 2 * time.Minute, Select: minute.Select}, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(t, 119*time.Second, 0)
		a.after(t, 2*time.Second, 1)
		a.after(t, time.Minute, 1)
		a.after(t, 4*time.Minute, 2)
	})
	run("holds a configured interval below the minimum at the minimum", Rule{Interval: time.Millisecond, First: time.Millisecond, Select: minute.Select}, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(t, time.Second, 0)
		a.after(t, pastFirst, 1)
		a.after(t, time.Second, 1)
		a.after(t, time.Minute, 2)
	})
	run("stops polling a node that unregisters", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(t, pastFirst, 1)
		s.remove("a")
		a.after(t, 3*time.Minute, 1)
	})
	run("drops a node that re-registers as a non-Thread node", minute, func(t *testing.T, s *Service, a, _ *fakeNode) {
		s.update(a)
		a.set(func() { a.selected = 0 })
		s.update(a)
		a.after(t, pastFirst, 0)
	})
}

// TestServiceReads: a read asks for nine attributes at most, and what the
// rule selects then, not as the node connected.
func TestServiceReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := &fakeNode{name: "a", selected: 1}
		s := newFakeService([]Rule{minute}, n)
		defer s.Close()
		s.update(n)
		n.set(func() { n.selected = 20 })
		n.after(t, pastFirst, 3)
		for i, want := range []int{9, 9, 2} {
			if len(n.reads[i]) != want {
				t.Errorf("read %d asks for %d attributes, want %d", i, len(n.reads[i]), want)
			}
		}
	})
}

// TestServiceWithoutRules: no rule, or one without a Select, reads nothing.
func TestServiceWithoutRules(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := &fakeNode{name: "a", selected: 1}
		s := newFakeService([]Rule{{Name: "empty"}}, n)
		s.update(n)
		n.after(t, time.Hour, 0)
		s.Close()
		s.Close()
	})
}
