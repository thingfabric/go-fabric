// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// surfaceCluster is the cluster the counted endpoint serves: two
// attributes and one event, manufacturer-specific so no schema rule
// applies to it.
const surfaceCluster = datatype.ClusterID(0xFFF1FC01)

// surfaceEndpoint is the counted endpoint's number.
const surfaceEndpoint = datatype.EndpointNumber(3)

// countingSurfaceSource counts its materialisations: every
// endpoint.ClusterServers of its endpoint asks it once, for a fresh server.
type countingSurfaceSource struct{ calls *atomic.Int32 }

func (s countingSurfaceSource) MatterDeviceType() datatype.DeviceTypeID { return 0x0302 }

func (s countingSurfaceSource) MatterClusterServers() []contract.ClusterServer {
	s.calls.Add(1)
	return []contract.ClusterServer{&surfaceServer{}}
}

// surfaceServer serves attributes 0 and 1 and event 0 of surfaceCluster.
type surfaceServer struct{}

func (*surfaceServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: surfaceCluster, Attributes: []datatype.AttributeID{0, 1}, Events: []datatype.EventID{0}}
}

func (*surfaceServer) MatterRead(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID > 1 {
		return nil, false
	}
	return uint8(attrID), true
}

func (*surfaceServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (*surfaceServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// surfacePaths are the counted endpoint's two attributes.
func surfacePaths() []im.ConcreteAttributePath {
	return []im.ConcreteAttributePath{
		{Endpoint: surfaceEndpoint, Cluster: surfaceCluster, Attribute: 0, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		{Endpoint: surfaceEndpoint, Cluster: surfaceCluster, Attribute: 1, HasEndpoint: true, HasCluster: true, HasAttribute: true},
	}
}

// TestSubscriptionPassMaterialisesEachEndpointOnce, on the subscription
// side: the Subscribe request with its priming report, every later
// attribute report, every event report with the attribute changes due
// with it, and the flush report are one request each — one
// materialisation of the endpoint's cluster servers per pass, so the
// subject check, the access verdicts and the data of one report come
// from the same instances — and the next pass materialises afresh, so no
// surface outlives its report.
func TestSubscriptionPassMaterialisesEachEndpointOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		var calls atomic.Int32
		snap := func(context.Context) (*endpoint.Topology, error) {
			return &endpoint.Topology{Version: versiontest.Profile(), Endpoints: []*endpoint.Endpoint{
				{Version: versiontest.Profile(), ID: 0},
				{Version: versiontest.Profile(), ID: surfaceEndpoint, Source: countingSurfaceSource{calls: &calls}},
			}}, nil
		}
		b, nw := newStartedBridgeWithSnapshotterNet(t, snap)
		mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
		b.AttachSubscriptionManager(mgr)
		attachPASETestPeer(t, b) // a PASE subscriber passes the ACL gate
		peerConn, peerAddr := newSubscribeTestPeer(t, nw)

		pass := func(name string, run func()) {
			t.Helper()
			before := calls.Load()
			opcodes := answerReportChunks(b, peerConn)
			run()
			sawReport := false
			for op := range opcodes {
				sawReport = sawReport || op == im.OpcodeReportData
			}
			if !sawReport {
				t.Fatalf("%s: the peer saw no ReportData", name)
			}
			if got := calls.Load() - before; got != 1 {
				t.Errorf("%s materialised the endpoint %d times, want 1", name, got)
			}
		}

		hdr := &message.Header{SessionID: paseTestSessionID, MessageCounter: 102}
		proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 1}
		req := im.SubscribeRequest{AttributeRequests: surfacePaths(), MaxIntervalCeiling: 60}
		pass("the Subscribe request and its priming report", func() {
			if err := b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: hdr, proto: proto}, req); err != nil {
				t.Fatalf("handleSubscribeRequest: %v", err)
			}
		})
		var subID uint32
		for sub := range b.subscriptionManagerLocked().All() {
			subID = sub.ID
		}
		if subID == 0 {
			t.Fatal("no subscription was routed")
		}
		sub := b.subscriptionByID(subID)

		for range 2 {
			pass("an attribute report", func() { b.reportSubscription(context.Background(), sub, surfacePaths()) })
		}
		event := []im.EventReport{{
			Path:      im.ConcreteEventPath{HasEndpoint: true, HasCluster: true, HasEvent: true, Endpoint: surfaceEndpoint, Cluster: surfaceCluster},
			Number:    1,
			Priority:  im.EventPriorityInfo,
			Timestamp: 1_700_000_000_000,
			Data:      im.AttributeValue{Value: uint64(1)},
		}}
		pass("an event report with the attributes due", func() {
			b.reportEventsWith(context.Background(), sub, event, surfacePaths)
		})
		pass("a flush report", func() {
			b.reportSubscriptionFlush(context.Background(), sub, event, surfacePaths())
		})
	})
}
