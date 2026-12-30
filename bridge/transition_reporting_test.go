// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	endpointpkg "thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// transitioningServer is a LevelControl-shaped server that reports
// CurrentLevel itself (contract.ClusterDescription) and runs a
// timer of its own (contract.Lifecycle).
type transitioningServer struct {
	mu       sync.Mutex
	quiesced int
}

func (*transitioningServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return uint8(0), true
}

func (*transitioningServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*transitioningServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *transitioningServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0x0008)
	d.SelfReported = []datatype.AttributeID{0x0000}
	return d
}

func (s *transitioningServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	s.quiesced++
	s.mu.Unlock()
	return nil
}

// MatterStart implements [contract.Lifecycle]: transitioningServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*transitioningServer) MatterStart(context.Context) error { return nil }

func (s *transitioningServer) quiesceCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.quiesced
}

// serverSource is an endpoint source carrying fixed servers.
type serverSource struct{ servers []contract.ClusterServer }

func (*serverSource) MatterDeviceType() datatype.DeviceTypeID          { return 0x0101 }
func (s *serverSource) MatterClusterServers() []contract.ClusterServer { return s.servers }

// levelDispatcher answers a read of endpoint 7's LevelControl with a
// CurrentLevel and an OnLevel that both move when a command runs.
type levelDispatcher struct {
	paritytest.DispatcherCapabilities
	level, onLevel uint8
}

// Version implements [im.Dispatcher].
func (*levelDispatcher) Version() *schema.VersionProfile { return versiontest.Profile() }

func (d *levelDispatcher) Read(_ context.Context, subject contract.Subject, p im.ConcreteAttributePath) []im.ReadResult {
	mk := func(attr datatype.AttributeID, v any) im.ReadResult {
		return im.ReadResult{Path: im.ConcreteAttributePath{
			Endpoint: p.Endpoint, Cluster: p.Cluster, Attribute: attr,
			HasEndpoint: true, HasCluster: true, HasAttribute: true,
		}, Value: im.AttributeValue{Value: v}, Status: contract.StatusSuccess}
	}
	return []im.ReadResult{mk(0x0000, d.level), mk(0x0011, d.onLevel)}
}

func (d *levelDispatcher) Write(context.Context, contract.Subject, im.ConcreteAttributePath, im.AttributeValue) []im.WriteResult {
	return nil
}

func (d *levelDispatcher) Invoke(_ context.Context, subject contract.Subject, p im.ConcreteCommandPath, _ any) im.InvokeResult {
	d.level++
	d.onLevel++
	return im.InvokeResult{Path: p, Status: contract.StatusSuccess}
}

// TestCommandLeavesSelfReportedAttributesToTheServer: a command's
// before/after comparison reports every attribute it changed except the
// ones the server reports itself — CurrentLevel moves by the quieter rules
// of its "Q" quality, which matter.js ServerBehaviorBacking applies to a
// command's change too.
func TestCommandLeavesSelfReportedAttributesToTheServer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &transitioningServer{}
		ep := &endpointpkg.Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: 0x0101, SourceKey: endpointpkg.StringKey("lamp"), Scope: "s", Source: &serverSource{servers: []contract.ClusterServer{srv}},
		}
		b := newReachabilityBridge(t, ep)
		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
		currentLevel := im.ConcreteAttributePath{Endpoint: 7, Cluster: 0x0008, Attribute: 0x0000, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		onLevel := currentLevel
		onLevel.Attribute = 0x0011
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{currentLevel, onLevel},
		}); err != nil {
			t.Fatal(err)
		}
		attachSpied(b, mgr)

		d := &levelDispatcher{}
		req := im.InvokeRequest{Invokes: []im.CommandInvocation{{
			Path: im.ConcreteCommandPath{Endpoint: 7, Cluster: 0x0008, Command: 0x00},
		}}}
		before := b.snapshotInvokedClusters(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE}), d, req)
		_ = im.HandleInvokeRequest(context.Background(), d, contract.Subject{AuthMode: datatype.AuthModePASE}, req)
		b.reportInvokeChanges(context.Background(), d, before)

		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		spy.mu.Lock()
		defer spy.mu.Unlock()
		if len(spy.calls) != 1 || len(spy.calls[0]) != 1 || spy.calls[0][0] != onLevel {
			t.Fatalf("reported %+v, want OnLevel alone (CurrentLevel is the server's to report)", spy.calls)
		}
	})
}

// TestQuiescedOnRemovalAndStop: a server the new topology no longer
// carries stops its timers, a server it keeps does not, and Stop stops
// every one — as matter.js closes a removed endpoint's, and an offline
// node's, behaviors.
func TestQuiescedOnRemovalAndStop(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		removed, kept := &transitioningServer{}, &transitioningServer{}
		keptEP := &endpointpkg.Endpoint{
			Version: versiontest.Profile(),
			ID:      8, DeviceType: 0x0101, SourceKey: endpointpkg.StringKey("kept"), Scope: "s", Source: &serverSource{servers: []contract.ClusterServer{kept}},
		}
		ep := &endpointpkg.Endpoint{
			Version: versiontest.Profile(),
			ID:      7, DeviceType: 0x0101, SourceKey: endpointpkg.StringKey("gone"), Scope: "s", Source: &serverSource{servers: []contract.ClusterServer{removed}},
		}
		b := newReachabilityBridge(t, ep)
		b.mu.Lock()
		b.topology.Endpoints = append(b.topology.Endpoints, keptEP)
		b.snapshotter = func(context.Context) (*endpointpkg.Topology, error) {
			return &endpointpkg.Topology{Version: versiontest.Profile(), Endpoints: []*endpointpkg.Endpoint{
				{Version: versiontest.Profile(), ID: 0, DeviceType: 0x0016}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, keptEP,
			}}, nil
		}
		b.mu.Unlock()

		if err := b.Reassemble(context.Background()); err != nil {
			t.Fatal(err)
		}
		if removed.quiesceCount() != 1 || kept.quiesceCount() != 0 {
			t.Fatalf("after the reassembly: removed quiesced %d, kept %d; want 1, 0", removed.quiesceCount(), kept.quiesceCount())
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := b.Stop(stopCtx); err != nil {
			t.Fatal(err)
		}
		if kept.quiesceCount() != 1 {
			t.Errorf("Stop quiesced the kept server %d times, want 1", kept.quiesceCount())
		}
	})
}
