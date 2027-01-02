// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestSetFabricLabel: Registry.SetFabricLabel renames our fabric on the
// connected node at once, keeps the label across a controller restart, and
// refuses a label of 33 characters.
func TestSetFabricLabel(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	pair := site.UncommissionedPair(fabrictest.PairOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	n, err := pair.Controller.CommissionNode(ctx, pair.Device, client.CommissionOptions{OnAttestationFailure: unjudged})
	if err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the node is connected", func() bool { return n.ConnectionState() == client.Connected }); err != nil {
		t.Fatal(err)
	}
	reg := pair.Controller.Registry()
	if err := reg.SetFabricLabel(ctx, strings.Repeat("x", 33)); !errors.Is(err, commissioner.ErrLabel) {
		t.Fatalf("a 33-character label: %v, want ErrLabel", err)
	}
	if err := site.Run(ctx, func(ctx context.Context) error { return reg.SetFabricLabel(ctx, "living room") }); err != nil {
		t.Fatal(err)
	}
	fabrics, err := pair.Device.Node().FabricInfos(ctx)
	if err != nil || len(fabrics) != 1 || fabrics[0].Label != "living room" {
		t.Fatalf("the device's fabrics %+v (%v), want the label living room", fabrics, err)
	}
	if got := pair.Controller.Fabric().CurrentLabel(); got != "living room" {
		t.Fatalf("CurrentLabel %q", got)
	}
	if err := pair.Controller.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pair.Controller.Fabric().CurrentLabel(); got != "living room" {
		t.Fatalf("CurrentLabel after a restart %q, want the stored living room", got)
	}
}

// TestFabricLabelAfterAReconnect: a label set while a node is away is on the
// node once its subscription is live again, without a stop and a start; so is
// one set back to the label the node was last brought to.
func TestFabricLabelAfterAReconnect(t *testing.T) {
	t.Parallel()
	cp, _ := connectedPair(t)
	reg := cp.pair.Controller.Registry()
	set := func(label string) {
		t.Helper()
		cp.run(t, func(ctx context.Context) error { return reg.SetFabricLabel(ctx, label) })
	}
	back := func(label string) {
		t.Helper()
		cp.run(t, cp.pair.Device.Start)
		cp.eventually(t, "the label "+label+" on the device", func() bool { return cp.deviceFabricLabel(t) == label })
	}
	set("before")
	cp.loseSubscription(t)
	set("while away")
	back("while away")
	cp.loseSubscription(t)
	set("again")
	set("while away")
	back("while away")
}

// TestFabricLabelUpdatesOfOneNode: the updates of a node run one after the
// other and the last label is the one that stays, whatever the image shows
// of it yet; a failed one is made again at the next SubscriptionAlive, once.
func TestFabricLabelUpdatesOfOneNode(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*scriptedRegistry, func(label string) chan error, func()) {
		t.Helper()
		sr := newScriptedRegistry(t, seedCommissioned(3), nil)
		sr.subscribe(t, sr.reg.Get("peer1"), sr.imageWithOpCreds("ours"), 33)
		synctest.Wait()
		client.WaitRegistry(sr.reg)
		set := func(label string) chan error {
			done := make(chan error, 1)
			go func() { done <- sr.reg.SetFabricLabel(context.Background(), label) }()
			return done
		}
		alives := 1
		alive := func() {
			t.Helper()
			sr.pushEvents(t, 33)
			alives++
			waitUntil(t, "the keepalive", func() bool { sr.hooks.mu.Lock(); defer sr.hooks.mu.Unlock(); return sr.hooks.alive >= alives })
		}
		return sr, set, alive
	}
	ok := func(t *testing.T, done chan error) {
		t.Helper()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	t.Run("set back before the report", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			sr, set, alive := setup(t)
			done := set("other")
			sr.nocResponse(t, sr.expectLabel(t, "other"), 0)
			ok(t, done)
			// The image still shows "ours".
			done = set("ours")
			sr.nocResponse(t, sr.expectLabel(t, "ours"), 0)
			ok(t, done)
			alive()
			client.WaitRegistry(sr.reg)
			sr.noInvoke(t)
		})
	})
	t.Run("changed beside an update", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			sr, set, alive := setup(t)
			first := set("first")
			inv := sr.expectLabel(t, "first")
			second := set("second")
			synctest.Wait()
			alive()        // takes the try for the new label, and waits for its turn
			sr.noInvoke(t) // one at a time
			sr.nocResponse(t, inv, 0)
			sr.nocResponse(t, sr.expectLabel(t, "second"), 0)
			ok(t, first)
			ok(t, second)
			client.WaitRegistry(sr.reg)
			sr.noInvoke(t)
		})
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			sr, set, alive := setup(t)
			done := set("taken")
			sr.nocResponse(t, sr.expectLabel(t, "taken"), 10)
			if err := <-done; !errors.Is(err, commissioner.ErrFabricLabelConflict) {
				t.Fatalf("SetFabricLabel = %v, want ErrFabricLabelConflict", err)
			}
			alive()
			sr.nocResponse(t, sr.expectLabel(t, "taken"), 10)
			client.WaitRegistry(sr.reg)
			alive()
			client.WaitRegistry(sr.reg)
			sr.noInvoke(t)
		})
	})
}
