// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// TestSubscriptionsCloseInRegistrationOrder: the subscriptions an address change
// or a close ends close in the order they were added, and Active lists them in
// it — the order matter.js walks its tables in
// (packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:166
// and packages/protocol/src/action/client/ClientInteraction.ts:294-299
// at effbe2151). Of those that time out together the test holds only that each
// closes, once: each has a timer of its own, and on the system clock their
// order is open.
func TestSubscriptionsCloseInRegistrationOrder(t *testing.T) {
	t.Parallel()
	ids := []uint32{9, 2, 7, 1, 8, 3}
	for _, tc := range []struct {
		name string
		// unordered: the order they close in is not part of the case.
		unordered bool
		end       func(s *scripted, reg *interaction.Subscriptions, c *interaction.Interaction, sub *interaction.Subscription, timeout time.Duration)
	}{
		{"timeout", true, func(s *scripted, _ *interaction.Subscriptions, _ *interaction.Interaction, _ *interaction.Subscription, timeout time.Duration) {
			s.clock.Advance(timeout)
		}},
		{"address change", false, func(_ *scripted, reg *interaction.Subscriptions, _ *interaction.Interaction, sub *interaction.Subscription, _ time.Duration) {
			reg.CloseForPeer(sub.Peer())
		}},
		{"close", false, func(_ *scripted, reg *interaction.Subscriptions, _ *interaction.Interaction, _ *interaction.Subscription, _ time.Duration) {
			_ = reg.Close(context.Background())
		}},
		{"close of the interaction", false, func(_ *scripted, _ *interaction.Subscriptions, c *interaction.Interaction, _ *interaction.Subscription, _ time.Duration) {
			c.Close(nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newScripted(t)
				reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
				c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
				closed := make(chan uint32, len(ids))
				var last *interaction.Subscription
				for _, id := range ids {
					last = subscribed(t, s, c, interaction.SubscribeRequest{
						Attributes: []im.ConcreteAttributePath{onOff},
						Closed:     func(context.Context) { closed <- id },
					}, id)
				}
				active := make([]uint32, 0, len(ids))
				for _, sub := range reg.Active() {
					active = append(active, sub.ID())
				}
				if !slices.Equal(active, ids) {
					t.Errorf("active %v, want %v", active, ids)
				}
				tc.end(s, reg, c, last, 30*time.Second+2*c.MaximumPeerResponseTime(interaction.SubscriptionProcessingTime, false))
				synctest.Wait()
				close(closed)
				got := make([]uint32, 0, len(ids))
				for id := range closed {
					got = append(got, id)
				}
				want := slices.Clone(ids)
				if tc.unordered {
					slices.Sort(got)
					slices.Sort(want)
				}
				if !slices.Equal(got, want) {
					t.Errorf("closed %v, want %v", got, want)
				}
			})
		})
	}
}

// TestSubscriptionTimesOutAfterItsOwnSilence: a report of one subscription
// starts its timeout anew and leaves that of another as it is.
func TestSubscriptionTimesOutAfterItsOwnSilence(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newScripted(t)
		reg := interaction.NewSubscriptions(interaction.SubscriptionsConfig{Clock: s.clock})
		reg.Register(s.mgr)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{Subscriptions: reg})
		reporting := subscribed(t, s, c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}}, 5)
		silent := subscribed(t, s, c, interaction.SubscribeRequest{Attributes: []im.ConcreteAttributePath{onOff}}, 6)
		timeout := 30*time.Second + 2*c.MaximumPeerResponseTime(interaction.SubscriptionProcessingTime, false)

		s.clock.Advance(timeout / 2)
		s.push(t, 0x7201, im.OpcodeReportData, pushedReport(t, 5, true, false, false, true))
		s.ackPushed(t, expectStatus(t, s, contract.StatusSuccess))
		synctest.Wait()
		s.clock.Advance(timeout - timeout/2)
		synctest.Wait()
		if isClosed(reporting) || !isClosed(silent) {
			t.Fatalf("after the silent one's timeout: reporting closed %v, silent closed %v", isClosed(reporting), isClosed(silent))
		}
		s.clock.Advance(timeout/2 - time.Millisecond)
		synctest.Wait()
		if isClosed(reporting) {
			t.Fatal("the reporting subscription timed out before its own silence lasted")
		}
		s.clock.Advance(time.Millisecond)
		synctest.Wait()
		if !isClosed(reporting) {
			t.Fatal("the reporting subscription outlived its timeout")
		}
	})
}
