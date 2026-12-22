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
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/store"
)

// statefulServer is a bridged cluster server that keeps its own state and
// names the attributes that moved.
type statefulServer struct {
	mu  sync.Mutex
	cbs []func(context.Context, contract.Change)
}

func (*statefulServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return uint8(attrID), attrID < 3
}

func (*statefulServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*statefulServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *statefulServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0xFFF1_FC01, []datatype.AttributeID{0, 1, 2}...)
	d.Reportable = []datatype.AttributeID{0, 1, 2}
	return d
}

func (s *statefulServer) OnAttributeChange(cb func(context.Context, contract.Change)) func() {
	s.mu.Lock()
	s.cbs = append(s.cbs, cb)
	s.mu.Unlock()
	return func() {}
}

func (s *statefulServer) fire(attrs ...datatype.AttributeID) {
	s.mu.Lock()
	cbs := slices.Clone(s.cbs)
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background(), contract.Change{Attributes: attrs})
	}
}

var _ contract.AttributeChangeNotifier = (*statefulServer)(nil)

// TestAttributeChangeNotifierMarksOnlyTheNamedAttributes: a bridged server
// that names its changed attributes gets them — and only them — marked
// dirty, with the cluster's DataVersion advanced, although the host's
// source is no ChangeNotifier. An empty fire changes nothing.
func TestAttributeChangeNotifierMarksOnlyTheNamedAttributes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &statefulServer{}
		h := newAppHarness(t, appDevice{deviceType: 0x0073, servers: []contract.ClusterServer{srv}})
		ep := h.endpoints[0x0073]
		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{}, spy.report, nil)
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			FabricIndex: h.fabric, PeerNodeID: harnessControllerNodeID, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, HasCluster: true, Endpoint: datatype.EndpointNumber(ep), Cluster: srv.MatterDescribe().ID}},
		}); err != nil {
			t.Fatal(err)
		}
		attachSpied(h.bridge, mgr)
		endpoint := h.bridge.Topology().FindByID(datatype.EndpointNumber(ep))
		before := endpoint.ClusterDataVersion(srv.MatterDescribe().ID)

		srv.fire()
		if endpoint.ClusterDataVersion(srv.MatterDescribe().ID) != before {
			t.Error("an empty fire advanced the DataVersion")
		}
		srv.fire(1)
		if endpoint.ClusterDataVersion(srv.MatterDescribe().ID) == before {
			t.Error("a fire did not advance the DataVersion")
		}
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		spy.mu.Lock()
		defer spy.mu.Unlock()
		var dirty []uint32
		for _, call := range spy.calls {
			for _, p := range call {
				if p.Cluster == srv.MatterDescribe().ID {
					dirty = append(dirty, uint32(p.Attribute))
				}
			}
		}
		if !slices.Equal(dirty, []uint32{1}) {
			t.Errorf("dirty attributes %v, want [1]", dirty)
		}
	})
}

// TestAttributeChangeNotifierOnRootIsReported: a root cluster server that
// names its changed attributes — the OTA requestor's UpdateState is one —
// gets them marked dirty on endpoint 0. Before, only bridged endpoints were
// wired, so TC-SU-2.2's UpdateState subscription saw empty keep-alive
// reports while the requestor moved to DelayedOnQuery (CI families run
// 38136443914, SU_2.2-daemon.log: `paths=0` reports after the Busy answer).
func TestAttributeChangeNotifierOnRootIsReported(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &statefulServer{}
		h := newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
			return nil, []contract.ClusterServer{srv}
		})
		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{}, spy.report, nil)
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{
			FabricIndex: h.fabric, PeerNodeID: harnessControllerNodeID, SessionID: 1, MaxIntervalCeiling: 60,
			AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, HasCluster: true, HasAttribute: true, Endpoint: 0, Cluster: srv.MatterDescribe().ID, Attribute: 2}},
		}); err != nil {
			t.Fatal(err)
		}
		attachSpied(h.bridge, mgr)
		root := h.bridge.Topology().FindByID(0)
		before := root.ClusterDataVersion(srv.MatterDescribe().ID)

		srv.fire(2)
		// The server keeps no tracker of its own, so the root's endpoint-held
		// version is its version and advances with the change (review II,
		// decision 46).
		if after := root.ClusterDataVersion(srv.MatterDescribe().ID); after == before {
			t.Error("a root fire left the endpoint-held DataVersion of a server without a tracker of its own unchanged")
		}
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		spy.mu.Lock()
		defer spy.mu.Unlock()
		var dirty []im.ConcreteAttributePath
		for _, call := range spy.calls {
			for _, p := range call {
				if p.Cluster == srv.MatterDescribe().ID {
					dirty = append(dirty, p)
				}
			}
		}
		if len(dirty) != 1 || dirty[0].Endpoint != 0 || dirty[0].Attribute != 2 {
			t.Errorf("dirty paths %+v, want endpoint 0 attribute 2", dirty)
		}
	})
}
