// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
)

// stateServer is a server with a state, which records the calls of a hand-over.
type stateServer struct {
	rearmingServer
	name string
	log  *callLog
}

func (s *stateServer) MatterStart(context.Context) error { s.log.add(s.name + " start"); return nil }

func (s *stateServer) MatterClose(ctx context.Context) error {
	s.log.add(s.name + " close")
	return s.rearmingServer.MatterClose(ctx)
}

func (*stateServer) MatterKeptState() string                          { return "" }
func (*stateServer) OnMatterKeptState(func(context.Context)) func()   { return func() {} }
func (*stateServer) MatterRestoreState(context.Context, string) error { return nil }
func (s *stateServer) MatterHandOver(_ context.Context, to contract.ClusterServer) {
	next, ok := to.(*stateServer)
	if !ok {
		s.log.add(s.name + " to nobody")
		return
	}
	s.log.add(s.name + " to " + next.name)
}

// TestKeptStateGoesToTheSuccessor: a replaced server hands its state to the one of its
// place, after its close and before that one's start; without one, or with another
// device or none under a stable key there, to nobody. Stop hands over nothing.
func TestKeptStateGoesToTheSuccessor(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		log := &callLog{}
		server := func(name string) *stateServer { return &stateServer{name: name, log: log} }
		first := server("first")
		snap := newSwitchedSnapshotter(first)
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		log.take()
		serve := func(key string, srv *stateServer, want ...string) {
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
		second, fourth := server("second"), server("fourth")
		serve("evse", second, "first close", "first to second", "second start")
		serve("evse", second, "second start")
		serve("another", server("third"), "second close", "third start", "second to nobody")
		serve("", fourth, "third close", "fourth start", "third to nobody")
		serve("", server("fifth"), "fourth close", "fifth start", "fourth to nobody")
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"fifth close"}; !slices.Equal(got, want) {
			t.Errorf("Stop calls %q, want %q", got, want)
		}
	})
}
