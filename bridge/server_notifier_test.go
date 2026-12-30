// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/endpoint/endpointtest"
	"thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/subscriptionseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// notifyingServer is a bridged cluster server that notifies its own
// changes ([contract.ChangeNotifier]) and counts its live subscriptions.
type notifyingServer struct {
	id uint32

	mu     sync.Mutex
	value  uint8
	cbs    map[int]func(context.Context)
	next   int
	active int
}

func newNotifyingServer(id uint32) *notifyingServer {
	return &notifyingServer{id: id, cbs: map[int]func(context.Context){}}
}

func (s *notifyingServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != 0 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, true
}

func (*notifyingServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (*notifyingServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s *notifyingServer) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(datatype.ClusterID(s.id), []datatype.AttributeID{0}...)
	d.Reportable = []datatype.AttributeID{0}
	return d
}

func (s *notifyingServer) OnMatterValueChanged(cb func(context.Context)) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.next
	s.next++
	s.cbs[k] = cb
	s.active++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.cbs[k]; ok {
			delete(s.cbs, k)
			s.active--
		}
	}
}

// set changes the value and fires.
func (s *notifyingServer) set(v uint8) {
	s.mu.Lock()
	s.value = v
	cbs := make([]func(context.Context), 0, len(s.cbs))
	for _, cb := range s.cbs {
		cbs = append(cbs, cb)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		cb(context.Background())
	}
}

func (s *notifyingServer) subscriptions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// selfServingSource is an endpoint source that is its own — and only —
// cluster server, and notifies.
type selfServingSource struct{ *notifyingServer }

func (selfServingSource) MatterDeviceType() datatype.DeviceTypeID { return 0x0073 }

func (s selfServingSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.notifyingServer}
}

// newSourceHarness is a secure harness over one bridged endpoint whose
// source is src.
func newSourceHarness(t *testing.T, src contract.EndpointSource) (h *secureHarness, ep datatype.EndpointNumber) {
	t.Helper()
	h = newSecureHarnessWith(t, func(*store.Store, datatype.FabricIndex) (Snapshotter, []contract.ClusterServer) {
		asm, err := endpoint.New(memstore.New(), endpointtest.AssemblerConfig(), nil)
		if err != nil {
			t.Fatalf("endpoint.New: %v", err)
		}
		specs := []endpoint.Spec{{StableKey: endpoint.StringKey("dev"), DeviceType: src.MatterDeviceType(), FriendlyName: "Device", Source: src}}
		return func(ctx context.Context) (*endpoint.Topology, error) {
			return asm.Assemble(ctx, []endpoint.Snapshot{{Scope: "app", Endpoints: specs}})
		}, nil
	})
	h.allowAll()
	bridged := h.bridge.Topology().Bridged()
	if len(bridged) != 1 {
		t.Fatalf("assembled %d endpoints, want 1", len(bridged))
	}
	return h, bridged[0].ID
}

// subscribeTo attaches a subscription manager whose one subscription
// covers the cluster on ep and returns the spy it reports to.
func subscribeTo(t *testing.T, h *secureHarness, ep datatype.EndpointNumber, clusterID datatype.ClusterID) (*subscription.Manager, *reachAttrReporterSpy) {
	t.Helper()
	spy := &reachAttrReporterSpy{}
	mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
	if _, err := mgr.Subscribe(subscription.SubscribeArgs{
		FabricIndex: h.fabric, PeerNodeID: harnessControllerNodeID, SessionID: 1, MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, HasCluster: true, Endpoint: ep, Cluster: clusterID}},
	}); err != nil {
		t.Fatal(err)
	}
	attachSpied(h.bridge, mgr)
	return mgr, spy
}

// reported is every attribute of clusterID the spy saw.
func (s *reachAttrReporterSpy) reported(clusterID datatype.ClusterID) []uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []uint32
	for _, call := range s.calls {
		for _, p := range call {
			if p.Cluster == clusterID {
				out = append(out, uint32(p.Attribute))
			}
		}
	}
	return out
}

// TestServerChangeNotifierIsHeardWithoutASourceNotifier: a mounted server
// that notifies its own change reaches a subscriber although the
// endpoint's source notifies nothing — matter.js reports each behavior's
// change through its own Datasource (Datasource.ts:1527-1531,
// ServerBehaviorBacking.ts:167-172, :212-216 at 2fc8945be).
func TestServerChangeNotifierIsHeardWithoutASourceNotifier(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := newNotifyingServer(0xFFF1_FC02)
		h := newAppHarness(t, appDevice{deviceType: 0x0073, servers: []contract.ClusterServer{srv}})
		ep := h.endpoints[0x0073]
		mgr, spy := subscribeTo(t, h.secureHarness, datatype.EndpointNumber(ep), datatype.ClusterID(srv.id))
		endpointOf := h.bridge.Topology().FindByID(datatype.EndpointNumber(ep))
		before := endpointOf.ClusterDataVersion(datatype.ClusterID(srv.id))

		srv.set(7)
		if endpointOf.ClusterDataVersion(datatype.ClusterID(srv.id)) == before {
			t.Error("the change did not advance the cluster's DataVersion")
		}
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		if got := spy.reported(datatype.ClusterID(srv.id)); !slices.Equal(got, []uint32{0}) {
			t.Errorf("reported attributes %v, want [0]", got)
		}
	})
}

// TestSourceThatIsAServerIsSubscribedOnce: a source that is also its
// endpoint's cluster server is subscribed once, not again as a server.
func TestSourceThatIsAServerIsSubscribedOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := newNotifyingServer(0xFFF1_FC03)
		h, ep := newSourceHarness(t, selfServingSource{srv})
		mgr, spy := subscribeTo(t, h, ep, datatype.ClusterID(srv.id))
		if n := srv.subscriptions(); n != 1 {
			t.Fatalf("the source is subscribed %d times, want 1", n)
		}
		srv.set(9)
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		if got := spy.reported(datatype.ClusterID(srv.id)); !slices.Equal(got, []uint32{0}) {
			t.Errorf("reported attributes %v, want [0]", got)
		}
	})
}
