// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestKeepSubscriptionsFalseTearsDownOnlyWithAFabric: a SubscribeRequest
// with KeepSubscriptions=false cancels the peer's subscriptions on a
// session with a fabric, and nothing on a session without one (PASE).
// Mirrors matter.js packages/node/src/node/server/InteractionServer.ts:657
// at 2fc8945be, `if (fabric !== undefined && !keepSubscriptions)`; the walk
// over the peer's sessions is :658-668.
func TestKeepSubscriptionsFalseTearsDownOnlyWithAFabric(t *testing.T) {
	t.Parallel()
	path := im.ConcreteAttributePath{HasEndpoint: true, Endpoint: 0, HasCluster: true, Cluster: 0x001D, HasAttribute: true, Attribute: 0}
	for _, tc := range []struct {
		name     string
		fabric   datatype.FabricIndex
		peer     uint64
		tornDown bool
	}{
		{"a session with a fabric", 1, 0xAAAA, true},
		{"a session without a fabric", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				const sess uint16 = 12
				b := newStartedBridge(t)
				lookup := identityTestLookup{fabric: map[datatype.SessionID]uint8{datatype.SessionID(sess): uint8(tc.fabric)}, subject: map[datatype.SessionID]uint64{}}
				if tc.peer != 0 {
					lookup.subject[datatype.SessionID(sess)] = tc.peer
				}
				b.AttachSessionLookup(lookup)
				mgr := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
				b.AttachSubscriptionManager(mgr)
				earlier, err := mgr.Subscribe(subscription.SubscribeArgs{FabricIndex: tc.fabric, PeerNodeID: datatype.NodeID(tc.peer), SessionID: datatype.SessionID(sess), MaxIntervalCeiling: 60, AttributePaths: []im.ConcreteAttributePath{path}})
				if err != nil {
					t.Fatal(err)
				}

				b.teardownForSubscribe(inbound{src: loopbackSrc(), hdr: &message.Header{SessionID: datatype.SessionID(sess)}}, im.SubscribeRequest{KeepSubscriptions: false, MaxIntervalCeiling: 60, AttributeRequests: []im.ConcreteAttributePath{path}})

				_, getErr := mgr.Get(earlier.ID)
				if gone := getErr != nil; gone != tc.tornDown {
					t.Fatalf("earlier subscription gone=%v after KeepSubscriptions=false, want %v", gone, tc.tornDown)
				}
			})
		})
	}
}
