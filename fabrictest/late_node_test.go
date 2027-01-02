// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/fabrictest"
)

// TestNodeAwayAtTheControllersStart: a node that was away when the controller
// started has its subscription within five minutes of its return, however long
// it was away. The pauses between the controller's attempts have grown to an
// hour by then; the connection process and the session the node opens for its
// old subscription are what tell of the return.
func TestNodeAwayAtTheControllersStart(t *testing.T) {
	for _, away := range []time.Duration{2 * time.Hour, 24 * time.Hour} {
		t.Run(away.String(), func(t *testing.T) {
			site := fabrictest.NewSite(t, fabrictest.Options{})
			ctx := testContext(t)
			p := site.CommissionedPair(fabrictest.PairOptions{})
			n, err := p.Node()
			if err != nil {
				t.Fatal(err)
			}
			run := func(fn func(ctx context.Context) error) {
				t.Helper()
				if err := site.Run(ctx, fn); err != nil {
					t.Fatal(err)
				}
			}
			advance := func(d time.Duration) {
				t.Helper()
				if err := site.Advance(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			run(func(ctx context.Context) error { return n.SetAutoSubscribe(ctx, true) })
			run(n.Start)
			advance(time.Minute)
			if !n.SubscriptionActive() {
				t.Fatal("no subscription before the node left")
			}
			if err := p.Device.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if err := p.Controller.Restart(ctx); err != nil {
				t.Fatal(err)
			}
			n = p.Controller.Registry().Get(n.ID())
			run(n.Start)
			advance(away)
			if n.SubscriptionActive() {
				t.Fatal("a subscription with a node that is away")
			}
			if err := p.Device.Start(ctx); err != nil {
				t.Fatal(err)
			}
			for back := time.Duration(0); !n.SubscriptionActive(); back += 30 * time.Second {
				if back >= 5*time.Minute {
					t.Fatalf("no subscription %v after the node's return; it is %v", back, n.ConnectionState())
				}
				advance(30 * time.Second)
			}
		})
	}
}
