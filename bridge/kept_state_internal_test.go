// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
)

// keepingServer is a server with a kept state of each of its kinds; log names the calls
// of every server that shares it.
type keepingServer struct {
	rearmingServer
	name  string
	log   *callLog
	kinds []contract.KeptStateKind

	mu         sync.Mutex
	successors map[contract.KeptStateKind]contract.KeptStateSuccessor
}

type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *callLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.calls
	l.calls = nil
	return out
}

func (s *keepingServer) MatterStart(context.Context) error {
	s.log.add(s.name + " start")
	return nil
}

func (s *keepingServer) MatterClose(ctx context.Context) error {
	s.log.add(s.name + " close")
	return s.rearmingServer.MatterClose(ctx)
}

func (s *keepingServer) MatterKeptStates() []contract.KeptState {
	out := make([]contract.KeptState, 0, len(s.kinds))
	for _, k := range s.kinds {
		out = append(out, loggedState{s, k})
	}
	return out
}

// successor names who has the place of the closed server's state now.
func (s *keepingServer) successor(kind contract.KeptStateKind) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, running := s.successors[kind]()
	n, ok := next.(loggedState)
	switch {
	case !ok:
		return "nobody"
	case running:
		return n.s.name
	}
	return n.s.name + ", stopped"
}

type loggedState struct {
	s    *keepingServer
	kind contract.KeptStateKind
}

func (l loggedState) Kind() contract.KeptStateKind                { return l.kind }
func (loggedState) Value() string                                 { return "" }
func (loggedState) OnChange(func(context.Context)) (unsub func()) { return func() {} }
func (loggedState) Restore(context.Context, string) error         { return nil }
func (l loggedState) Precede(_ context.Context, n contract.KeptState) {
	l.s.log.add(l.s.name + " " + string(l.kind) + " precedes " + n.(loggedState).s.name) //nolint:forcetypeassert // the only state here
}

func (l loggedState) HandOver(_ context.Context, successor contract.KeptStateSuccessor) {
	l.s.mu.Lock()
	if l.s.successors == nil {
		l.s.successors = map[contract.KeptStateKind]contract.KeptStateSuccessor{}
	}
	l.s.successors[l.kind] = successor
	l.s.mu.Unlock()
	l.s.log.add(l.s.name + " " + string(l.kind) + " to " + l.s.successor(l.kind))
}

// TestKeptStateGoesToTheSuccessor: a replaced server tells the one of its place of
// itself before the swap, and hands it each state after its close and before that one's
// start; one of a kind the successor does not keep, and every one without a successor,
// with another device there or with no stable key, goes to nobody. Who has the place is
// told later as well, and Stop hands over nothing.
func TestKeptStateGoesToTheSuccessor(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		const timed, lockout = contract.KeptTimed, contract.KeptLockout
		log := &callLog{}
		server := func(name string, kinds ...contract.KeptStateKind) *keepingServer {
			return &keepingServer{name: name, log: log, kinds: kinds}
		}
		first, second := server("first", timed, lockout), server("second", timed, lockout)
		snap := newSwitchedSnapshotter(first)
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		log.take()
		serve := func(key string, srv *keepingServer, want ...string) {
			t.Helper()
			ep := &endpointpkg.Endpoint{
				Version: snap.ep.Version, ID: 7, DeviceType: snap.ep.DeviceType,
				Scope: snap.ep.Scope, Source: &serverSource{servers: []contract.ClusterServer{srv}},
			}
			if key != "" {
				ep.SourceKey = endpointpkg.StringKey(key)
			}
			snap.ep = ep
			if err := b.Reassemble(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := log.take(); !slices.Equal(got, want) {
				t.Errorf("serving %s under %q calls %q, want %q", srv.name, key, got, want)
			}
		}
		later := func(s *keepingServer, want string) {
			t.Helper()
			if got := s.successor(timed); got != want {
				t.Errorf("the place of %s is later said to have %s, want %s", s.name, got, want)
			}
		}
		serve("evse", second, "first timed precedes second", "first lockout precedes second",
			"first close", "first timed to second", "first lockout to second", "second start")
		serve("evse", second, "second start") // the same one: nothing changes hands
		third := server("third", timed)
		serve("evse", third, "second timed precedes third", "second close", "second timed to third", "third start", "second lockout to nobody")
		later(first, "third")
		serve("another", server("fourth", timed), "third close", "fourth start", "third timed to nobody")
		later(first, "nobody")
		serve("", server("fifth", timed), "fourth close", "fifth start", "fourth timed to nobody")
		serve("", server("sixth", timed), "fifth close", "sixth start", "fifth timed to nobody")
		last := server("last", timed)
		serve("evse", last, "sixth close", "last start", "sixth timed to nobody")
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"last close"}; !slices.Equal(got, want) {
			t.Errorf("Stop calls %q, want %q", got, want)
		}
		later(first, "last, stopped")
	})
}
