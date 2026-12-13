// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client_test

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller/client"
)

// untilActive waits, on the wall clock, until s went active: the
// subscription's loop runs on its own goroutine, so the interceptor that
// spins here holds the default subscription between its establishment and
// its adoption while it goes live.
func untilActive(t *testing.T, s *interaction.Subscription) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !s.Active() {
		if time.Now().After(deadline) {
			t.Error("the subscription did not go active before its adoption")
			return
		}
		runtime.Gosched()
	}
}

// TestDefaultSubscriptionActiveBeforeAdoption pins the hand-off of a
// default subscription that went active before the node adopted it: one
// that closes before its adoption is reported neither subscribed nor not
// subscribed, and one that is adopted is reported subscribed exactly once.
// The parity case "does not install a default subscription that closed
// while it was established" meets the first only when the subscription
// happens to go live before its Closed; here the interceptor forces it.
func TestDefaultSubscriptionActiveBeforeAdoption(t *testing.T) {
	t.Run("closed before adoption", func(t *testing.T) {
		fp := newFilterPair(t, false)
		fp.hooksSeen()
		var created []*interaction.Subscription
		client.InterceptSubscribe(fp.node, func(r interaction.SubscribeRequest, subscribe func() (*interaction.Subscription, error)) (*interaction.Subscription, error) {
			s, err := subscribe()
			if err == nil {
				created = append(created, s)
				untilActive(t, s)
				r.Closed()
			}
			return s, err
		})
		fp.setAuto(t, true)
		client.InterceptSubscribe(fp.node, nil)
		if len(created) != 1 {
			t.Fatalf("%d subscriptions created, want 1", len(created))
		}
		fp.eventually(t, "the closed subscription done", func() bool {
			select {
			case <-created[0].Done():
				return true
			default:
				return false
			}
		})
		fp.settle(t)
		if client.DefaultSubscriptionOf(fp.node) != nil {
			t.Fatal("the closed subscription was installed")
		}
		if statuses, _ := fp.hooksSeen(); len(statuses) != 0 {
			t.Fatalf("statuses %v, want none", statuses)
		}
	})

	t.Run("adopted after it went active", func(t *testing.T) {
		fp := newFilterPair(t, false)
		fp.hooksSeen()
		client.InterceptSubscribe(fp.node, func(_ interaction.SubscribeRequest, subscribe func() (*interaction.Subscription, error)) (*interaction.Subscription, error) {
			s, err := subscribe()
			if err == nil {
				untilActive(t, s)
			}
			return s, err
		})
		fp.setAuto(t, true)
		client.InterceptSubscribe(fp.node, nil)
		fp.eventually(t, "the default subscription", fp.node.SubscriptionActive)
		fp.settle(t)
		if statuses, _ := fp.hooksSeen(); !slices.Equal(statuses, []bool{true}) {
			t.Fatalf("statuses %v, want [true]", statuses)
		}
	})
}
