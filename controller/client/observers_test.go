// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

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
// nothing more.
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
		n.OnSubscriptionAlive(func(_ context.Context) { own.Add(1); order = append(order, "node") })
		sr.reg.OnNodeSubscriptionAlive(func(context.Context, *client.Node) { first.Add(1); order = append(order, "registry") })
		sr.reg.OnNodeSubscriptionAlive(func(context.Context, *client.Node) { panic("an observer's panic") })
		sr.reg.OnNodeSubscriptionAlive(func(context.Context, *client.Node) { afterPanic.Add(1) })
		stop := sr.reg.OnNodeSubscriptionAlive(func(context.Context, *client.Node) { stopped.Add(1) })
		stop()
		stop()
		sr.reg.OnNodeSubscriptionAlive(func(context.Context, *client.Node) { second.Add(1) })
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

// TestNodeObserversOfTheLifecycle: a node's own lifecycle registrations
// return their stop — a stopped observer hears nothing — and the deleted
// observer runs once when the registry forgets the node.
func TestNodeObserversOfTheLifecycle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sr := newScriptedRegistry(t, seedCommissioned(3), nil)
		n := sr.reg.Get("peer1")
		var deleted, stopped atomic.Int32
		n.OnDeleted(func(_ context.Context) { deleted.Add(1) })
		for _, stop := range []func(){
			n.OnDeleted(func(_ context.Context) { stopped.Add(1) }),
			n.OnCommissioned(func(_ context.Context) { stopped.Add(1) }),
			n.OnCommissioningUnfinished(func(_ context.Context) { stopped.Add(1) }),
			n.OnDecommissioned(func(_ context.Context) { stopped.Add(1) }),
			n.OnConfigurationVersionChanged(func(context.Context, *client.Endpoint) { stopped.Add(1) }),
		} {
			stop()
			stop()
		}
		if err := sr.reg.Forget(context.Background(), n); err != nil {
			t.Fatal(err)
		}
		client.WaitRegistry(sr.reg)
		if deleted.Load() != 1 || stopped.Load() != 0 {
			t.Fatalf("deleted %d (want 1), stopped observers %d (want 0)", deleted.Load(), stopped.Load())
		}
	})
}
