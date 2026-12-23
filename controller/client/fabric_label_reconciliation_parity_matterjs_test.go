// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/behavior/system/network/FabricLabelReconciliationTest.ts
// at effbe2151.
//
// matter.js re-runs the once-per-start reconciliation by clearing
// NetworkClient's fabricLabelReconciled latch and emitting subscriptionAlive
// (reconcile, FabricLabelReconciliationTest.ts:12-18); the Go latch is the
// node's per start (client.Node latchLabel), so the port starts the
// registry's node again, whose first SubscriptionAlive reconciles
// (Registry.reconcileLabel). The controller's fabric label is the
// commissioner fabric's Label, a field the registry's work reads; matter.js's
// controllerFabric.setLabel has no Go setter, so the label is set between a
// controller restart (which waits for the registry's work) and the node's
// start. The device's label is the one its store holds for the fabric.
package client_test

import (
	"testing"
	"time"
)

// deviceFabricLabel is the device's label of its one fabric.
func (cp *clientPair) deviceFabricLabel(t *testing.T) string {
	t.Helper()
	fabrics, err := cp.pair.Device.Node().FabricInfos(parityCtx(t))
	if err != nil || len(fabrics) != 1 {
		t.Fatalf("device fabrics %+v, %v", fabrics, err)
	}
	return fabrics[0].Label
}

// reconcile is reconcile (FabricLabelReconciliationTest.ts:12-18): a new
// start of the node, whose first SubscriptionAlive runs the reconciliation,
// settled; relabel, when not empty, is the controller's new fabric label
// (setLabel).
func (cp *clientPair) reconcile(t *testing.T, relabel string, until func() bool) {
	t.Helper()
	id := cp.node.ID()
	if err := cp.pair.Controller.Restart(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	if relabel != "" {
		if err := cp.pair.Controller.Fabric().SetLabel(parityCtx(t), relabel); err != nil {
			t.Fatal(err)
		}
	}
	cp.node = cp.pair.Controller.Registry().Get(id)
	if cp.node == nil {
		t.Fatal("the restarted registry does not know the node")
	}
	cp.run(t, cp.node.Start)
	cp.eventually(t, "the default subscription again", cp.node.SubscriptionActive)
	cp.eventually(t, "the reconciliation", until)
}

// TestFabricLabelReconciliationParityMatterJS ports the describe
// "FabricLabelReconciliation" (FabricLabelReconciliationTest.ts:20-52).
func TestFabricLabelReconciliationParityMatterJS(t *testing.T) {
	// FabricLabelReconciliationTest.ts:23-38.
	t.Run("pushes a drifted controller fabric label to the peer on start", func(t *testing.T) {
		cp := newClientPair(t, clientPairOptions{})
		fabric := cp.pair.Controller.Fabric()
		if got := cp.deviceFabricLabel(t); got != fabric.CurrentLabel() {
			t.Fatalf("device label %q, controller label %q at the start", got, fabric.CurrentLabel())
		}
		cp.reconcile(t, "Relabelled", func() bool { return cp.deviceFabricLabel(t) == "Relabelled" })
	})

	// FabricLabelReconciliationTest.ts:40-51.
	t.Run("leaves the peer untouched when the label already matches", func(t *testing.T) {
		cp := newClientPair(t, clientPairOptions{})
		before := cp.deviceFabricLabel(t)
		cp.reconcile(t, "", func() bool { return true })
		cp.advance(t, 20*time.Second)
		if got := cp.deviceFabricLabel(t); got != before {
			t.Errorf("device label %q, want %q untouched", got, before)
		}
	})
}
