// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction_test

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/im"
)

// TestSubscriptionsTimeoutsInRegistrationOrder: several subscriptions that
// time out together, or that an address change or a close ends, close in the
// order they were added, and Active lists them in it — the order matter.js
// walks its tables in
// (packages/protocol/src/action/client/subscription/ClientSubscriptions.ts:166,
// :236-249 and packages/protocol/src/action/client/ClientInteraction.ts:294-299
// at effbe2151).
func TestSubscriptionsTimeoutsInRegistrationOrder(t *testing.T) {
	t.Parallel()
	ids := []uint32{9, 2, 7, 1, 8, 3}
	for _, tc := range []struct {
		name string
		end  func(s *scripted, reg *interaction.Subscriptions, c *interaction.Interaction, sub *interaction.Subscription, timeout time.Duration)
	}{
		{"timeout", func(s *scripted, _ *interaction.Subscriptions, _ *interaction.Interaction, _ *interaction.Subscription, timeout time.Duration) {
			s.clock.Advance(timeout)
		}},
		{"address change", func(_ *scripted, reg *interaction.Subscriptions, _ *interaction.Interaction, sub *interaction.Subscription, _ time.Duration) {
			reg.CloseForPeer(sub.Peer())
		}},
		{"close", func(_ *scripted, reg *interaction.Subscriptions, _ *interaction.Interaction, _ *interaction.Subscription, _ time.Duration) {
			_ = reg.Close(context.Background())
		}},
		{"close of the interaction", func(_ *scripted, _ *interaction.Subscriptions, c *interaction.Interaction, _ *interaction.Subscription, _ time.Duration) {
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
				if !slices.Equal(got, ids) {
					t.Errorf("closed %v, want %v", got, ids)
				}
			})
		})
	}
}
