// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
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

func (l loggedState) Leave(context.Context) { l.s.log.add(l.s.name + " " + string(l.kind) + " leaves") }
func (loggedState) Drop(context.Context)    {}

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
// start. The place is the stable key's, whatever the number, and the number's where
// neither has a key. A state of a kind the successor does not keep leaves with its
// device, and so does every one without a successor. Who has the place is told later as
// well, and Stop hands over nothing.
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
		serve := func(number uint16, key string, srv *keepingServer, want ...string) {
			t.Helper()
			ep := &endpointpkg.Endpoint{
				Version: snap.ep.Version, ID: datatype.EndpointNumber(number), DeviceType: snap.ep.DeviceType,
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
				t.Errorf("serving %s as %d %q calls %q, want %q", srv.name, number, key, got, want)
			}
		}
		later := func(s *keepingServer, want string) {
			t.Helper()
			if got := s.successor(timed); got != want {
				t.Errorf("the place of %s is later said to have %s, want %s", s.name, got, want)
			}
		}
		serve(7, "evse", second, "first timed precedes second", "first lockout precedes second",
			"first close", "first timed to second", "first lockout to second", "second start")
		serve(7, "evse", second, "second start") // the same one: nothing changes hands
		third := server("third", timed)
		serve(7, "evse", third, "second timed precedes third", "second close", "second timed to third", "third start", "second lockout leaves")
		later(first, "third")
		fourth := server("fourth", timed)
		serve(8, "evse", fourth, "third timed precedes fourth", "third close", "third timed to fourth", "fourth start")
		later(first, "fourth")
		serve(8, "another", server("fifth", timed), "fourth close", "fifth start", "fourth timed leaves")
		later(first, "nobody")
		sixth := server("sixth", timed)
		serve(8, "", sixth, "fifth close", "sixth start", "fifth timed leaves")
		serve(8, "", server("seventh", timed), "sixth timed precedes seventh", "sixth close", "sixth timed to seventh", "seventh start")
		serve(9, "", server("eighth", timed), "seventh close", "eighth start", "seventh timed leaves")
		later(sixth, "nobody")
		last := server("last", timed)
		serve(9, "evse", last, "eighth close", "last start", "eighth timed leaves")
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"last close"}; !slices.Equal(got, want) {
			t.Errorf("Stop calls %q, want %q", got, want)
		}
		later(first, "last, stopped")
	})
}
