// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/im/subscription"
	"thingfabric.dev/go-fabric/mdns"
)

// subscribeOn opens a subscription of fabricIndex on sessionID in m.
func subscribeOn(t *testing.T, m *subscription.Manager, fabricIndex datatype.FabricIndex, peerNodeID datatype.NodeID, sessionID datatype.SessionID) *subscription.Subscription {
	t.Helper()
	sub, err := m.Subscribe(subscription.SubscribeArgs{
		FabricIndex: fabricIndex, PeerNodeID: peerNodeID, SessionID: sessionID,
		MinIntervalFloor: 1, MaxIntervalCeiling: 60, KeepSubscriptions: true,
		AttributePaths: []im.ConcreteAttributePath{{HasEndpoint: true, Endpoint: 1}},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	return sub
}

// TestSubscriptionTerminated_StartsTheFabricsReconnect pins matter.js
// packages/protocol/src/protocol/DeviceAdvertiser.ts:181-186 at 2fc8945be:
// a subscription that ends for good (isTerminated) starts the "reconnect"
// broadcast of its session's fabric — the peer's error status
// (closeSubscriptionByExchange) and the ack pump's abandonment of the
// third report in a row (noteReportUndelivered) each start one for that fabric's
// operational service only. A released subscription (Release, not
// terminated) starts none, nor does one that ends with its session, whose
// changes the session manager no longer tells
// (packages/protocol/src/session/SessionManager.ts:325-327, session.isClosing), nor the
// CloseFabric of a fabric whose service was already withdrawn.
func TestSubscriptionTerminated_StartsTheFabricsReconnect(t *testing.T) {
	t.Parallel()
	op := func(instance string) []string { return []string{instance + "|" + mdns.ServiceTypeOperational} }

	t.Run("closed by the peer's error status", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			b, adv, _, op2 := startedEventBridge(t, nw)
			m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			b.AttachSubscriptionManager(m)
			sub := subscribeOn(t, m, 2, 0xC2, 0x20)
			b.plantTarget(sub.ID, subTarget{sessionID: 0x20})
			b.plantReport(sub.ID, 0x20, 5, 1)
			b.closeSubscriptionByExchange(0x20, 5, contract.StatusFailure)
			b.reannounces.Wait()
			if d, _ := adv.events(); !slices.Equal(d, op(op2)) {
				t.Errorf("disconnected events %v, want %v", d, op(op2))
			}
		})
	})

	t.Run("abandoned by the ack pump", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			b, adv, op1, _ := startedEventBridge(t, nw)
			m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			b.AttachSubscriptionManager(m)
			sub := subscribeOn(t, m, 1, 0xC1, 0x10)
			b.plantTarget(sub.ID, subTarget{sessionID: 0x10, subject: contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}})
			b.setFailedUpdates(sub.ID, sendErrorRetryLimit)
			b.plantReport(sub.ID, 0x10, 5, 77)
			b.noteReportUndelivered(0x10, 5, 77)
			b.reannounces.Wait()
			if d, _ := adv.events(); !slices.Equal(d, op(op1)) {
				t.Errorf("disconnected events %v, want %v", d, op(op1))
			}
		})
	})

	t.Run("released is not terminated", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			b, adv, _, _ := startedEventBridge(t, nw)
			m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			b.AttachSubscriptionManager(m)
			sub := subscribeOn(t, m, 1, 0xC1, 0x10)
			b.plantTarget(sub.ID, subTarget{sessionID: 0x10})
			if err := m.Release(sub.ID); err != nil {
				t.Fatalf("Release: %v", err)
			}
			b.reannounces.Wait()
			if d, _ := adv.events(); len(d) != 0 {
				t.Errorf("disconnected events %v, want none", d)
			}
		})
	})

	t.Run("ended with its session, whose own close announces", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			b, adv, _, _ := startedEventBridge(t, nw)
			m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			b.AttachSubscriptionManager(m)
			sub := subscribeOn(t, m, 1, 0xC1, 0x10)
			b.plantTarget(sub.ID, subTarget{sessionID: 0x10})
			m.CloseSession(0x10)
			b.reannounces.Wait()
			if d, _ := adv.events(); len(d) != 0 {
				t.Errorf("disconnected events %v, want none", d)
			}
		})
	})

	t.Run("a removed fabric has no service left", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			nw := newTestNet()
			b, adv, _, _ := startedEventBridge(t, nw)
			m := subscription.NewManager(subscription.Config{Version: versiontest.Profile()}, nil)
			b.AttachSubscriptionManager(m)
			b.plantTarget(subscribeOn(t, m, 2, 0xC2, 0x20).ID, subTarget{sessionID: 0x20})
			b.WithdrawFabric(t.Context(), 2, [8]byte{0x02}, 0x22)
			m.CloseFabric(2)
			b.reannounces.Wait()
			if d, _ := adv.events(); len(d) != 0 {
				t.Errorf("disconnected events %v, want none", d)
			}
		})
	})
}
