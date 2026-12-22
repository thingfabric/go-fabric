// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/controller/client"
)

// untilLatched waits, on the wall clock, until n's default subscription
// latched its ActiveChanged(true): the subscription's loop runs on its own
// goroutine, so the interceptor that spins here holds the subscription
// between its establishment and its adoption until its going live reached
// the node. Waiting for the latch rather than for the subscription's
// Active is exact: Active turns true before the loop calls ActiveChanged.
func untilLatched(t *testing.T, n *client.Node) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !client.DefaultSubscriptionLatched(n) {
		if time.Now().After(deadline) {
			t.Error("the subscription's going active did not reach the node before its adoption")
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
				untilLatched(t, fp.node)
				r.Closed(context.Background())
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
				untilLatched(t, fp.node)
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

	t.Run("stopped while its adoption announces", func(t *testing.T) {
		fp := newFilterPair(t, false)
		fp.hooksSeen()
		client.InterceptSubscribe(fp.node, func(_ interaction.SubscribeRequest, subscribe func() (*interaction.Subscription, error)) (*interaction.Subscription, error) {
			s, err := subscribe()
			if err == nil {
				untilLatched(t, fp.node)
			}
			return s, err
		})
		// Between the adoption and its announcement a Stop starts, and the
		// adoption goes on once the Stop is about to take the owner's
		// announce lock — or has announced the end, as it did while the
		// enders did not take that lock.
		stopped := make(chan error, 1)
		client.OnAdoptAnnouncing(fp.node, func() {
			var lockOnce, endOnce sync.Once
			locking, ended := make(chan struct{}), make(chan struct{})
			client.OnSubOwnerLocking(fp.node, func() { lockOnce.Do(func() { close(locking) }) })
			stopEnded := fp.node.OnSubscriptionStatusChanged(func(_ context.Context, active bool) {
				if !active {
					endOnce.Do(func() { close(ended) })
				}
			})
			defer stopEnded()
			go func() { stopped <- fp.node.Stop(context.Background()) }()
			select {
			case <-locking:
			case <-ended:
			}
		})
		fp.setAuto(t, true)
		client.InterceptSubscribe(fp.node, nil)
		client.OnAdoptAnnouncing(fp.node, nil)
		client.OnSubOwnerLocking(fp.node, nil)
		var err error
		fp.eventually(t, "the stop", func() bool {
			select {
			case err = <-stopped:
				return true
			default:
				return false
			}
		})
		if err != nil {
			t.Fatalf("Stop: %v", err)
		}
		fp.settle(t)
		if statuses, _ := fp.hooksSeen(); !slices.Equal(statuses, []bool{true, false}) {
			t.Fatalf("statuses %v, want [true false]: the end announced last", statuses)
		}
	})
}
