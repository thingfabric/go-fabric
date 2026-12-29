// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/channel"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestRefusedSubscribeTearsDownFirst pins the order of matter.js
// InteractionServer.handleSubscribeRequest at 2fc8945be: the path count is
// checked first (:645-651), then a KeepSubscriptions=false request cancels
// the peer's subscriptions (:657-675), and only then is a request naming no
// path (:677-682) or an illegal one (validateReadPaths, :709) refused. So
// the last two cost the peer its subscriptions; a request over the path
// ceiling does not.
func TestRefusedSubscribeTearsDownFirst(t *testing.T) {
	t.Parallel()
	const (
		bridgeNode, peerNode uint64 = 0x1111, 0xAAAA
		sess                 uint16 = 10
	)
	good := im.ConcreteAttributePath{HasEndpoint: true, Endpoint: 0, HasCluster: true, Cluster: 0x001D, HasAttribute: true, Attribute: 0}
	// A wildcard cluster with a concrete non-global attribute: illegal.
	illegal := im.ConcreteAttributePath{HasEndpoint: true, Endpoint: 0, HasAttribute: true, Attribute: 0}
	tooMany := make([]im.ConcreteAttributePath, im.MaxReadPaths+1)
	for i := range tooMany {
		tooMany[i] = good
	}
	for _, tc := range []struct {
		name     string
		paths    []im.ConcreteAttributePath
		tornDown bool
	}{
		{"illegal path", []im.ConcreteAttributePath{illegal}, true},
		{"no path", nil, true},
		{"over the path ceiling", tooMany, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b, nw := newStartedBridgeWithSnapshotterNet(t, manyTempSensorsSnapshotterForTest())
				bs, _ := identityTestPair(t, bridgeNode, peerNode, 0x10, 0x20)
				b.AttachSessionLookup(identityTestLookup{
					sess:    map[datatype.SessionID]*channel.Session{datatype.SessionID(sess): bs},
					fabric:  map[datatype.SessionID]uint8{datatype.SessionID(sess): 1},
					subject: map[datatype.SessionID]uint64{datatype.SessionID(sess): peerNode},
				})
				mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
				b.AttachSubscriptionManager(mgr)
				earlier, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: 1, PeerNodeID: datatype.NodeID(peerNode), SessionID: datatype.SessionID(sess), MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{good}})
				if err != nil {
					t.Fatal(err)
				}
				peerConn, peerAddr := openPeerSocket(t, nw)
				t.Cleanup(func() { _ = peerConn.Close() })
				proto := message.ProtocolHeader{ProtocolID: im.InteractionModelProtocolID, Opcode: im.OpcodeSubscribeRequest, ExchangeID: 77, Initiator: true, NeedsAck: true}
				req := im.SubscribeRequest{KeepSubscriptions: false, MaxIntervalCeiling: 60, AttributeRequests: tc.paths}
				_ = b.handleSubscribeRequest(context.Background(), inbound{src: peerAddr, hdr: &message.Header{SessionID: datatype.SessionID(sess)}, proto: proto}, req)

				_, getErr := mgr.Get(earlier.ID)
				if gone := getErr != nil; gone != tc.tornDown {
					t.Fatalf("earlier subscription gone=%v after the refused KeepSubscriptions=false request, want %v", gone, tc.tornDown)
				}
				if n := len(mgr.Snapshot()); n > 1 {
					t.Fatalf("%d subscriptions after a refused request", n)
				}
			})
		})
	}
}
