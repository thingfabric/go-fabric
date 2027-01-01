// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
)

// timedServer is a server with a timed state; log names the calls of every server
// that shares it.
type timedServer struct {
	rearmingServer
	name  string
	log   *callLog
	state contract.TimedState
	late  func(context.Context, contract.TimedState)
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

func (s *timedServer) MatterStart(context.Context) error { s.log.add(s.name + " start"); return nil }

func (s *timedServer) MatterClose(ctx context.Context) error {
	s.log.add(s.name + " close")
	return s.rearmingServer.MatterClose(ctx)
}

func (s *timedServer) MatterKeptDuration() time.Duration { return s.state.Duration }

func (*timedServer) OnMatterKeptDuration(func(context.Context)) func() { return func() {} }

func (s *timedServer) MatterTakeTimedState(_ context.Context, late func(context.Context, contract.TimedState)) contract.TimedState {
	s.late = late
	s.log.add(s.name + " take")
	out := s.state
	s.state = contract.TimedState{}
	return out
}

func (s *timedServer) MatterContinueTimedState(_ context.Context, state contract.TimedState) {
	s.log.add(s.name + " continue")
	s.state = state
}

// TestTimedStateGoesToTheSuccessor: what a replaced server had left goes to the
// one that serves its cluster on its endpoint now, after the one closed and before
// the other starts; without a successor, or with another device under the number, it is
// gone. Stop leaves it where it is.
func TestTimedStateGoesToTheSuccessor(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		log := &callLog{}
		running := contract.TimedState{Duration: 30 * time.Second, Running: true, Remaining: 20 * time.Second}
		first := &timedServer{name: "first", log: log, state: running}
		second := &timedServer{name: "second", log: log}
		third := &timedServer{name: "third", log: log}
		snap := newSwitchedSnapshotter(first)
		serve := func(id uint16, key string, srv contract.ClusterServer) {
			ep := snap.ep
			snap.ep = &endpointpkg.Endpoint{
				Version: ep.Version, ID: datatype.EndpointNumber(id), DeviceType: ep.DeviceType, SourceKey: endpointpkg.StringKey(key),
				Scope: ep.Scope, Source: &serverSource{servers: []contract.ClusterServer{srv}},
			}
		}
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		log.take()

		serve(7, "evse", second)
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"first close", "first take", "second continue", "second start"}; !slices.Equal(got, want) {
			t.Errorf("a replacement calls %q, want %q", got, want)
		}
		if second.state != running {
			t.Errorf("the successor has %+v, want %+v", second.state, running)
		}

		// A command that outlasted the close.
		late := contract.TimedState{Duration: time.Minute, Running: true, Remaining: time.Minute}
		first.late(t.Context(), late)
		late.Late = true
		if got, want := log.take(), []string{"second continue"}; !slices.Equal(got, want) || second.state != late {
			t.Errorf("a late state calls %q and leaves %+v, want %q and %+v", got, second.state, want, late)
		}

		serve(7, "another", third)
		if err := b.Reassemble(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"second close", "second take", "third start"}; !slices.Equal(got, want) {
			t.Errorf("another device under the number calls %q, want %q", got, want)
		}

		third.state = running
		if err := b.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, want := log.take(), []string{"third close"}; !slices.Equal(got, want) || third.state != running {
			t.Errorf("Stop calls %q and leaves %+v, want %q and %+v", got, third.state, want, running)
		}
		second.late(t.Context(), late) // its endpoint is gone
		if got := log.take(); len(got) != 0 {
			t.Errorf("a late state without a successor calls %q", got)
		}
	})
}

// countingServer is a server with a lockout record.
type countingServer struct {
	rearmingServer
	record any
}

func (*countingServer) MatterKeptLockout() time.Duration { return 0 }
func (*countingServer) OnMatterKeptLockout(func(context.Context)) (unsubscribe func()) {
	return func() {}
}
func (*countingServer) MatterResumeLockout(context.Context, time.Duration) {}
func (s *countingServer) MatterLockoutRecord() any                         { return s.record }

func (s *countingServer) MatterShareLockoutRecord(_ context.Context, record any) { s.record = record }

// TestLockoutRecordGoesToTheSuccessor: the server of the same place shares the
// record, a server without one is left, and one that stays is not touched.
func TestLockoutRecordGoesToTheSuccessor(t *testing.T) {
	t.Parallel()
	first, next, stays := &countingServer{record: "first"}, &countingServer{record: "next"}, &countingServer{record: "stays"}
	plain := &timedServer{}
	for name, c := range map[string]struct {
		from, served []reconciledServer
		record       any
		left         int
	}{
		"the same place":   {[]reconciledServer{{first, 3, "door"}, {stays, 4, "gate"}, {plain, 5, "lamp"}}, []reconciledServer{{next, 3, "door"}, {stays, 4, "gate"}, {plain, 5, "lamp"}}, "first", 0},
		"another device":   {[]reconciledServer{{first, 3, "door"}}, []reconciledServer{{next, 3, "gate"}}, "next", 1},
		"another endpoint": {[]reconciledServer{{first, 3, "door"}}, []reconciledServer{{next, 4, "door"}}, "next", 1},
		"no stable key":    {[]reconciledServer{{first, 3, ""}}, []reconciledServer{{next, 3, ""}}, "next", 1},
	} {
		next.record = "next"
		left := shareLockouts(t.Context(), c.from, c.served)
		if next.record != c.record || stays.record != "stays" || len(left) != c.left {
			t.Errorf("%s: the successor has %v, the one that stays %v, %d left; want %v, %d left", name, next.record, stays.record, len(left), c.record, c.left)
		}
	}
}
