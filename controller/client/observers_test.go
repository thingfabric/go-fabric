// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package client_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/controller/client"
)

// TestEveryObserverGetsEveryEvent: a node's event reaches each of its
// own observers and each of the registry's, once, the registry's after
// the node's — beside the registry's own reaction to the same report (the
// fabric-label reconciliation the alive latches); an observer that
// panics is contained and the next still runs; a stopped one hears
// nothing more (E20, review #168).
func TestEveryObserverGetsEveryEvent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var live atomic.Bool
		var own, first, second, stopped, afterPanic atomic.Int32
		var order []string
		sr := newScriptedRegistry(t, seedCommissioned(3), func(c *client.RegistryConfig) {
			withHooks(c, nodeHooks{SubscriptionStatusChanged: func(active bool) { live.Store(active) }})
		})
		n := sr.reg.Get("peer1")
		n.OnSubscriptionAlive(func() { own.Add(1); order = append(order, "node") })
		sr.reg.OnNodeSubscriptionAlive(func(*client.Node) { first.Add(1); order = append(order, "registry") })
		sr.reg.OnNodeSubscriptionAlive(func(*client.Node) { panic("an observer's panic") })
		sr.reg.OnNodeSubscriptionAlive(func(*client.Node) { afterPanic.Add(1) })
		stop := sr.reg.OnNodeSubscriptionAlive(func(*client.Node) { stopped.Add(1) })
		stop()
		stop()
		sr.reg.OnNodeSubscriptionAlive(func(*client.Node) { second.Add(1) })
		sr.subscribe(t, n, sr.imageWithOpCreds("ours"), 0x56)
		waitGoneLive(t, &live)
		client.WaitRegistry(sr.reg)
		if own.Load() != 1 || first.Load() != 1 || second.Load() != 1 || afterPanic.Load() != 1 {
			t.Fatalf("alive by observer: node %d, registry %d and %d, after the panic %d; want 1 each", own.Load(), first.Load(), second.Load(), afterPanic.Load())
		}
		if stopped.Load() != 0 {
			t.Fatalf("a stopped observer heard %d alives", stopped.Load())
		}
		if len(order) != 2 || order[0] != "node" || order[1] != "registry" {
			t.Fatalf("order %v, want the node's observer before the registry's", order)
		}
		if err := n.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
