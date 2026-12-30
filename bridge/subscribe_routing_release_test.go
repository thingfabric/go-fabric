// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// What the bridge keeps of a subscription's reports ends with the subscription,
// whichever path closes it: the exchange index is the one table beside it.

import (
	"net"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// subscribeAndCapture registers one subscription through the manager
// the bridge holds and records its routing target the same way a
// successful SubscribeRequest does.
func subscribeAndCapture(t *testing.T, b *Bridge, m *subscription.Manager, sessionID, endpoint datatype.EndpointNumber) uint32 {
	t.Helper()
	sub, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex:        1,
		PeerNodeID:         0xBEEF,
		SessionID:          datatype.SessionID(sessionID),
		MinIntervalFloor:   1,
		MaxIntervalCeiling: 60,
		AttributePaths: []im.ConcreteAttributePath{{
			Endpoint: endpoint, HasEndpoint: true,
			Cluster: 0x0006, HasCluster: true,
			Attribute: 0x0000, HasAttribute: true,
		}},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	b.plantTarget(sub.ID, subscribeTarget(inbound{src: routeOf(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5555}), hdr: &message.Header{SessionID: datatype.SessionID(sessionID)}}, contract.Subject{}))
	return sub.ID
}

// TestSubscriptionCloseReleasesBridgeRouting pins that every manager
// close path releases the bridge-side routing entry. The manager is
// handed to the bridge exactly as the daemon does it, and the
// assertion is on the effect (entry gone) rather than on any hook
// being called.
func TestSubscriptionCloseReleasesBridgeRouting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		close func(m *subscription.Manager, subID uint32)
	}{
		{"Close", func(m *subscription.Manager, subID uint32) { _ = m.Close(subID) }},
		{"CloseSession", func(m *subscription.Manager, _ uint32) { m.CloseSession(9) }},
		{"ClosePeer", func(m *subscription.Manager, _ uint32) { m.ClosePeer(1, 0xBEEF) }},
		{"CloseFabric", func(m *subscription.Manager, _ uint32) { m.CloseFabric(1) }},
		{"CloseFabricExcept", func(m *subscription.Manager, _ uint32) { m.CloseFabricExcept(1, 0) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				b := newStartedBridge(t)
				m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
				b.AttachSubscriptionManager(m)

				subID := subscribeAndCapture(t, b, m, 9, 4)
				b.plantReport(subID, 9, 5, 4242)
				sub := b.subscriptionByID(subID)

				tc.close(m, subID)

				if _, ok := b.plantedTarget(subID); ok {
					t.Errorf("subTarget for subscription %d survived %s", subID, tc.name)
				}
				if keys := b.reports.exchangesOf(sub); len(keys) != 0 {
					t.Errorf("exchanges %v of subscription %d survived %s", keys, subID, tc.name)
				}
			})
		})
	}
}
