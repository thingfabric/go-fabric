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
	successor, told := s.successors[kind]
	if !told {
		return "nobody"
	}
	next, running := successor()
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

func (l loggedState) Drop(context.Context) { l.s.log.add(l.s.name + " " + string(l.kind) + " drops") }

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
// start. The place is the stable key's, whatever the number. By the number alone only a
// lockout goes on: it refuses, and anything else would move another device. A state
// without a successor leaves with its device, and what is left of it goes to the server
// that has the place at the device's return. Who has the place is told later as well,
// and Stop hands over nothing.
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
		serve(8, "", server("seventh", timed, lockout), "sixth close", "seventh start", "sixth timed leaves")
		serve(8, "", server("eighth", timed, lockout), "seventh lockout precedes eighth", "seventh close", "seventh lockout to eighth", "eighth start", "seventh timed leaves")
		later(sixth, "nobody")
		if !b.HoldsKeptState("evse", 0x0099, timed) || b.HoldsKeptState("never", 0x0099, timed) || b.HoldsKeptState("", 0x0099, timed) {
			t.Error("the bridge holds the states of those that left, and no other")
		}
		last := server("last", timed, lockout)
		serve(9, "evse", last, "second lockout precedes last", "fourth timed precedes last", "eighth close",
			"second lockout to last", "fourth timed to last", "last start", "eighth timed leaves", "eighth lockout leaves")
		b.DropKeptStates(t.Context(), "")
		b.DropKeptStates(t.Context(), "another")
		if got, want := log.take(), []string{"fifth timed drops"}; !slices.Equal(got, want) || b.HoldsKeptState("another", 0x0099, timed) {
			t.Errorf("a forgotten device calls %q, want %q", got, want)
		}
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"last close"}; !slices.Equal(got, want) {
			t.Errorf("Stop calls %q, want %q", got, want)
		}
		later(first, "last, stopped")
	})
}

// TestStopForgetsWhatANumberFinds: in the next run a number may be another device's, so
// what a device without a key left ends with the run; that of one with a key goes on
// until a factory reset.
func TestStopForgetsWhatANumberFinds(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		log := &callLog{}
		kinds := []contract.KeptStateKind{contract.KeptSession, contract.KeptLockout}
		snap := newSwitchedSnapshotter(&keepingServer{name: "first", log: log, kinds: kinds})
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		for _, name := range []string{"", "last"} {
			ep := &endpointpkg.Endpoint{
				Version: snap.ep.Version, ID: 8, DeviceType: snap.ep.DeviceType, Scope: snap.ep.Scope,
				Source: &serverSource{servers: []contract.ClusterServer{&keepingServer{name: "numbered" + name, log: log, kinds: kinds}}},
			}
			if name != "" {
				ep.SourceKey = endpointpkg.StringKey(name)
			}
			snap.ep = ep
			if err := b.Reassemble(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		log.take()
		b.DropAllKeptStates(t.Context())
		if got, want := log.take(), []string{"first session drops", "first lockout drops"}; !slices.Equal(got, want) {
			t.Errorf("the reset calls %q, want %q", got, want)
		}
		b.DropAllKeptStates(t.Context())
		if b.HoldsKeptState("evse", 0x0099, contract.KeptSession) || len(log.take()) != 0 {
			t.Error("the bridge holds a state after the reset")
		}
	})
}
