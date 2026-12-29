// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// rearmingServer is an EVSE-shaped server: MatterClose stops its timer,
// and the SetEndpoint of a reassembly that puts it back re-arms it
// (cluster/energy EvseServer.SetEndpoint, cluster/thermo
// ThermostatServer.SetEndpoint). afterSetEndpoint, when set, runs after
// each SetEndpoint did its work.
type rearmingServer struct {
	mu               sync.Mutex
	quiesced         bool
	armed            bool
	afterSetEndpoint func()
}

func (*rearmingServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return uint8(0), true
}

func (*rearmingServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*rearmingServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *rearmingServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0099)
	return d
}

func (*rearmingServer) SetMatterEventEmitter(contract.EventEmitter) {}
func (s *rearmingServer) setAfterSetEndpoint(fn func()) {
	s.mu.Lock()
	s.afterSetEndpoint = fn
	s.mu.Unlock()
}

func (s *rearmingServer) state() (quiesced, armed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.quiesced, s.armed
}

func (s *rearmingServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	s.quiesced, s.armed = true, false
	s.mu.Unlock()
	return nil
}

// MatterStart implements [contract.Lifecycle]: rearmingServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*rearmingServer) MatterStart(context.Context) error { return nil }

func (s *rearmingServer) SetEndpoint(datatype.EndpointNumber) {
	s.mu.Lock()
	if s.quiesced {
		s.quiesced, s.armed = false, true
	}
	after := s.afterSetEndpoint
	s.mu.Unlock()
	if after != nil {
		after()
	}
}

// switchedSnapshotter returns the root, the aggregator and, while with is
// set, the endpoint carrying srv. A call numbered hold (1-based) waits for
// release after closing entered.
type switchedSnapshotter struct {
	ep               *endpointpkg.Endpoint
	mu               sync.Mutex
	with             bool
	calls, hold      int
	entered, release chan struct{}
}

func newSwitchedSnapshotter(srv contract.ClusterServer) *switchedSnapshotter {
	return &switchedSnapshotter{
		ep: &endpointpkg.Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: 0x0101, SourceKey: endpointpkg.StringKey("evse"), Scope: "s", Source: &serverSource{servers: []contract.ClusterServer{srv}},
		},
		with: true, entered: make(chan struct{}), release: make(chan struct{}),
	}
}

func (s *switchedSnapshotter) set(with bool, hold int) {
	s.mu.Lock()
	s.with, s.hold, s.calls = with, hold, 0
	s.mu.Unlock()
}

func (s *switchedSnapshotter) snapshot(context.Context) (*endpointpkg.Topology, error) {
	s.mu.Lock()
	s.calls++
	held, with := s.calls == s.hold, s.with
	s.mu.Unlock()
	if held {
		close(s.entered)
		<-s.release
	}
	eps := []*endpointpkg.Endpoint{{Version: versiontest.Profile(), ID: 0, DeviceType: 0x0016}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}}
	if with {
		eps = append(eps, s.ep)
	}
	return &endpointpkg.Topology{Version: versiontest.Profile(), Endpoints: eps}, nil
}

// await waits for ch or fails the test when ctx ends first.
func await(ctx context.Context, t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s: %v", what, ctx.Err())
	}
}

// TestReassembleOverlappingStopLeavesNoTimerArmed: the host removes an
// EVSE-shaped server (the reassembly quiesces it) and adds it back; that
// Reassemble passed its started check before a Stop ran. Its SetEndpoint
// re-arms the server — then it finds the run over and returns
// ErrNotStarted. The server must not be left running on the stopped
// bridge.
func TestReassembleOverlappingStopLeavesNoTimerArmed(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &rearmingServer{armed: true}
		snap := newSwitchedSnapshotter(srv)
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		snap.set(false, 0)
		if err := b.Reassemble(ctx); err != nil {
			t.Fatalf("the Reassemble removing the server: %v", err)
		}
		if q, _ := srv.state(); !q {
			t.Fatal("the removed server was not quiesced")
		}

		snap.set(true, 1)
		reassembled := make(chan error, 1)
		go func() { reassembled <- b.Reassemble(ctx) }()
		await(ctx, t, snap.entered, "the Reassemble never reached its snapshot")
		if err := b.Stop(ctx); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		close(snap.release)
		if err := <-reassembled; !errors.Is(err, ErrNotStarted) {
			t.Fatalf("the Reassemble overlapping Stop returned %v, want ErrNotStarted", err)
		}
		if q, armed := srv.state(); armed || !q {
			t.Fatalf("the server after a Reassemble that found its run over: quiesced %v, armed %v; want quiesced on the stopped bridge", q, armed)
		}
	})
}

// TestConcurrentReassemblesLeaveTheLiveServerRunning: two Reassembles
// overlap — R2 keeps the server and holds in its SetEndpoint, R1 removes
// it. R1 waits for R2's assembly (the assemblies run one at a time from
// the snapshot to the swap) and takes its snapshot after it, so R1's
// topology is installed last, and the server it no longer carries is
// quiesced. Were R1 to swap in first, R2's older snapshot would replace it.
func TestConcurrentReassemblesLeaveTheLiveServerRunning(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &rearmingServer{armed: true}
		snap := newSwitchedSnapshotter(srv)
		b := newStartedBridgeWithSnapshotter(t, snap.snapshot)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		inR2, releaseR2 := make(chan struct{}), make(chan struct{})
		var once sync.Once
		srv.setAfterSetEndpoint(func() {
			once.Do(func() {
				close(inR2)
				<-releaseR2
			})
		})
		r2 := make(chan error, 1)
		go func() { r2 <- b.Reassemble(ctx) }() // keeps the server
		await(ctx, t, inR2, "R2 never reached the server's SetEndpoint")
		snap.set(false, 0)
		r1 := make(chan error, 1)
		go func() { r1 <- b.Reassemble(ctx) }() // removes it, after R2
		close(releaseR2)
		if err := <-r2; err != nil {
			t.Fatalf("R2: %v", err)
		}
		if err := <-r1; err != nil {
			t.Fatalf("R1: %v", err)
		}
		if topologyCarries(b.Topology(), srv) {
			t.Fatal("R1's swap did not come last: the topology installed last is the one snapshotted last")
		}
		if q, armed := srv.state(); !q || armed {
			t.Fatalf("the server the live topology no longer serves: quiesced %v, armed %v; want quiesced", q, armed)
		}
	})
}

// topologyCarries reports whether srv serves on one of topo's endpoints.
func topologyCarries(topo *endpointpkg.Topology, srv contract.Lifecycle) bool {
	for _, q := range lifecycles(topo) {
		if q == srv {
			return true
		}
	}
	return false
}
