// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
)

// fencedCounter serves attribute 0, which its command 0 advances without
// a change notification, and admits a request's read only from fabric 1.
type fencedCounter struct {
	mu sync.Mutex
	n  uint8
}

func (s *fencedCounter) MatterRead(ctx context.Context, attr datatype.AttributeID) (any, bool) {
	if attr != 0 {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n, true
}

func (*fencedCounter) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (s *fencedCounter) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	return nil, nil
}

func (*fencedCounter) readAllowed(ctx context.Context, _ datatype.AttributeID) bool {
	fabric := contract.SubjectOf(ctx).Fabric
	return fabric == 1
}

// MatterDescribe implements [contract.ClusterServer].
func (s *fencedCounter) MatterDescribe() contract.ClusterDescription {
	d := paritytest.Describe(0xFFF1FC08)
	d.Attributes = []datatype.AttributeID{0}
	d.AcceptedCommands = []datatype.CommandID{0}
	d.ReadAccess = s.readAllowed
	return d
}

type fencedSource struct{ srv contract.ClusterServer }

func (fencedSource) MatterDeviceType() datatype.DeviceTypeID { return 0x010A }
func (s fencedSource) MatterClusterServers() []contract.ClusterServer {
	return []contract.ClusterServer{s.srv}
}

// TestInvokeCommitSeesAChangeTheInvokerMayNotRead: the invoke commit's
// before/after snapshot is the bridge's own and is never delivered, so it
// reads without the requester's refusals — a command of a requester a
// ReadAccessDeclarer refuses still advances the DataVersion and reaches
// the subscribers the declarer admits.
func TestInvokeCommitSeesAChangeTheInvokerMayNotRead(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		srv := &fencedCounter{}
		ep := &endpointpkg.Endpoint{Version: versiontest.Profile(), ID: 7, DeviceType: 0x010A, SourceKey: endpointpkg.StringKey("f"), Scope: "s", Source: fencedSource{srv: srv}}
		b := newReachabilityBridge(t, ep)
		spy := &reachAttrReporterSpy{}
		mgr := newSpiedManager(subscription.Config{Version: versiontest.Profile()}, spy.report, nil)
		attr := im.ConcreteAttributePath{Endpoint: 7, Cluster: 0xFFF1FC08, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true}
		if _, err := mgr.Subscribe(subscription.SubscribeArgs{PeerNodeID: 1, SessionID: 1, MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{attr}}); err != nil {
			t.Fatal(err)
		}
		attachSpied(b, mgr)
		topoEP := b.Topology().FindByID(7)
		v0 := topoEP.ClusterDataVersion(0xFFF1FC08)
		d := endpointpkg.NewTopologyDispatcher(b.Topology())
		d.SetACLLister(endpointpkg.UnenforcedACL{}) // the command is granted, the read is not
		refused := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x2222})
		path := im.ConcreteCommandPath{Endpoint: 7, Cluster: 0xFFF1FC08, Command: 0}
		req := im.InvokeRequest{Invokes: []im.CommandInvocation{{Path: path}}}
		before := b.snapshotInvokedClusters(refused, d, req)
		if res := d.Invoke(refused, contract.SubjectOf(refused), path, nil); res.Status != contract.StatusSuccess {
			t.Fatalf("invoke: %+v", res)
		}
		b.reportInvokeChanges(refused, d, before)
		subscriptionseam.Of(mgr).Tick(context.Background(), time.Now().Add(2*time.Second))
		spy.mu.Lock()
		calls := len(spy.calls)
		spy.mu.Unlock()
		if calls != 1 {
			t.Errorf("reports to the subscriber: %d, want 1", calls)
		}
		if v := topoEP.ClusterDataVersion(0xFFF1FC08); v == v0 {
			t.Errorf("DataVersion stayed %d", v)
		}
	})
}
