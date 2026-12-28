// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package refresh

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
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
	t    *testing.T
	name string

	mu       sync.Mutex
	away     bool
	selected int // how many attributes the rules select of it
	reads    [][]client.AttributePath
	err      error
	slow     bool
	reading  int
}

func (n *fakeNode) id() string { return n.name }

func (n *fakeNode) connected() bool { n.mu.Lock(); defer n.mu.Unlock(); return !n.away }

func (n *fakeNode) offline() bool { return false }

func (n *fakeNode) deferred() bool { return false }

func (n *fakeNode) selects(Rule) (paths []client.AttributePath) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range n.selected {
		paths = append(paths, client.AttributeAt(1, 0xFFF1FC21, 0xFFF10000+datatype.AttributeID(i)))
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
func (n *fakeNode) after(d time.Duration, want int) {
	n.t.Helper()
	time.Sleep(d)
	synctest.Wait()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.reads) != want {
		n.t.Errorf("after %v: %d reads of %s, want %d", d, len(n.reads), n.name, want)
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

func closes(t *testing.T, s *Service) {
	t.Helper()
	if err := s.Close(context.Background()); err != nil {
		t.Error(err)
	}
}

// TestServiceParityMatterjsServer are the polling cases of matterjs-server's
// packages/ws-controller/test/CustomClusterPollerTest.ts and
// ThreadDetailsPollerTest.ts at 9df552b, by name. Both pollers are rules of
// one service here, so a case they share is one.
func TestServiceParityMatterjsServer(t *testing.T) {
	t.Parallel()
	run := func(name string, rule Rule, f func(s *Service, a, b *fakeNode)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				a, b := &fakeNode{t: t, name: "a", selected: 1}, &fakeNode{t: t, name: "b", selected: 1}
				s := newFakeService([]Rule{rule}, a, b)
				defer closes(t, s)
				f(s, a, b)
			})
		})
	}
	run("polls a registered node once the initial delay elapses", minute, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(0, 0)
		a.after(pastFirst, 1)
	})
	run("skips a node that is not connected", minute, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.set(func() { a.away = true })
		a.after(pastFirst, 0)
		a.set(func() { a.away = false })
		a.after(MinInterval, 1)
	})
	run("ignores a node the rule selects nothing of", minute, func(s *Service, a, _ *fakeNode) {
		a.set(func() { a.selected = 0 })
		s.update(a)
		a.after(pastFirst+MinInterval, 0)
	})
	// "does not return from stop() while a read is still in flight": here
	// Close ends the read, and none runs once it returned.
	run("ends a read in flight on Close", minute, func(s *Service, a, _ *fakeNode) {
		a.set(func() { a.slow = true })
		s.update(a)
		a.after(pastFirst, 1)
		if a.reading != 1 {
			a.t.Fatal("no read in flight")
		}
		closes(a.t, s)
		if a.reading != 0 {
			a.t.Error("a read outlived Close")
		}
	})
	run("keeps polling the remaining nodes after a read fails", minute, func(s *Service, a, b *fakeNode) {
		a.set(func() { a.err = errors.New("no") })
		s.update(a)
		s.update(b)
		a.after(pastFirst, 1)
		b.after(3*time.Second, 1)
		a.after(MinInterval, 2)
	})
	run("polls at the default one minute interval when none is configured", minute, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(pastFirst, 1)
		a.after(time.Minute, 2)
	})
	run("polls at a configured interval instead of the default", Rule{Interval: 5 * time.Minute, First: 2 * time.Minute, Select: minute.Select}, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(119*time.Second, 0)
		a.after(2*time.Second, 1)
		a.after(time.Minute, 1)
		a.after(4*time.Minute, 2)
	})
	run("holds a configured interval below the minimum at the minimum", Rule{Interval: time.Millisecond, First: time.Millisecond, Select: minute.Select}, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(time.Second, 0)
		a.after(pastFirst, 1)
		a.after(time.Second, 1)
		a.after(time.Minute, 2)
	})
	run("stops polling a node that unregisters", minute, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.after(pastFirst, 1)
		s.remove("a")
		a.after(3*time.Minute, 1)
	})
	run("drops a node that re-registers as a non-Thread node", minute, func(s *Service, a, _ *fakeNode) {
		s.update(a)
		a.set(func() { a.selected = 0 })
		s.update(a)
		a.after(pastFirst, 0)
	})
}

// TestServiceReads: a read asks for nine attributes at most, and what the
// rule selects then, not as the node connected.
func TestServiceReads(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		n := &fakeNode{t: t, name: "a", selected: 1}
		s := newFakeService([]Rule{minute}, n)
		defer closes(t, s)
		s.update(n)
		n.set(func() { n.selected = 20 })
		n.after(pastFirst, 3)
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
		n := &fakeNode{t: t, name: "a", selected: 1}
		s := newFakeService([]Rule{{Name: "empty"}}, n)
		s.update(n)
		n.after(time.Hour, 0)
		closes(t, s)
		closes(t, s)
	})
}

// TestServiceWarnsOfARule: a rule the service changes or leaves out is in the
// log once, one that states no times is not.
func TestServiceWarnsOfARule(t *testing.T) {
	t.Parallel()
	sel := minute.Select
	for _, c := range []struct {
		rule Rule
		want string
	}{
		{Rule{Name: "none"}, "matter.controller.refresh.rule_without_select rule=none"},
		{Rule{Name: "often", Interval: time.Second, First: time.Minute, Select: sel}, "matter.controller.refresh.rule_slowed rule=often delay=1m0s interval=1m0s"},
		{Rule{Name: "early", Interval: time.Hour, First: time.Second, Select: sel}, "matter.controller.refresh.rule_slowed rule=early delay=30s interval=1h0m0s"},
		{Rule{Name: "both", Interval: -1, First: 1, Select: sel}, "matter.controller.refresh.rule_slowed rule=both delay=30s interval=1m0s"},
		{Rule{Name: "shortest", Select: sel}, ""},
		{Rule{Name: "at them", Interval: MinInterval, First: MinFirst, Select: sel}, ""},
	} {
		var log strings.Builder
		s := newService(Config{Rules: []Rule{c.rule}, Clock: clock.System{}, Logger: slog.New(slog.NewTextHandler(&log, nil))}, func(string) member { return nil })
		closes(t, s)
		_, got, _ := strings.Cut(log.String(), "msg=")
		if strings.TrimSpace(got) != c.want {
			t.Errorf("%s: logged %q, want %q", c.rule.Name, got, c.want)
		}
	}
}
