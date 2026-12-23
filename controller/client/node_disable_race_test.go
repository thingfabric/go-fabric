// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/im"
)

// TestStartDuringDisableIsRefused: while Disable's Stop is under way the
// node is disabling, so a Start that runs then — here from the
// SubscriptionStatusChanged(false) hook Stop calls, on another goroutine
// — is refused with ErrDisabled instead of starting a node that ends up
// persisted as disabled but online.
func TestStartDuringDisableIsRefused(t *testing.T) {
	t.Parallel()
	testDuringDisable(t, (*client.Node).Start, client.ErrDisabled)
}

// TestEnableDuringDisableIsANoOp: an Enable that runs while Disable's Stop
// is under way finds the node not yet disabled and returns without
// starting it, and the node ends disabled — as matter.js, whose disable
// flips isDisabled only after the cancel and whose enable returns while
// isDisabled is false (packages/node/src/node/ClientNode.ts:274-288,
// :295-302 at effbe2151).
func TestEnableDuringDisableIsANoOp(t *testing.T) {
	t.Parallel()
	testDuringDisable(t, (*client.Node).Enable, nil)
}

// testDuringDisable runs during on another goroutine from inside
// Disable's Stop and wants its error to be want, and the node disabled
// and disconnected afterwards.
func testDuringDisable(t *testing.T, during func(*client.Node, context.Context) error, want error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		hl := newHookLog()
		var sn *scriptedNode
		armed := false
		restarted := make(chan error, 1)
		gate := make(chan struct{})
		sn = newScriptedNode(t, client.NodeConfig{ID: "peer1", Store: &client.MemoryStore{}, AutoSubscribe: true, NewlyCommissioned: true}, hl.observe, func(n *client.Node) {
			n.OnSubscriptionStatusChanged(func(_ context.Context, active bool) {
				if active || !armed {
					return
				}
				armed = false
				go func() { restarted <- during(sn.node, ctx) }()
				<-gate
			})
		})
		started := make(chan error, 1)
		go func() { started <- sn.node.Start(ctx) }()
		read := sn.next(t)
		sn.reply(t, read, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 0, image(5)))
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		sub := sn.next(t)
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeReportData, dataReport(t, 33, nil))
		sn.reply(t, sub, im.InteractionModelProtocolID, im.OpcodeSubscribeResponse, subscribeResponse(t, 33))
		hl.wait(t, client.Connected)

		armed = true
		disabled := make(chan error, 1)
		go func() { disabled <- sn.node.Disable(ctx) }()
		synctest.Wait()
		select {
		case err := <-restarted:
			close(gate)
			if !errors.Is(err, want) {
				t.Fatalf("during Disable = %v, want %v", err, want)
			}
		default:
			// The call passed its decision and is bringing the node online
			// while Disable's Stop runs.
			close(gate)
			if err := <-disabled; err != nil {
				t.Fatal(err)
			}
			t.Fatalf("a call during Disable started the node (disabled %v, state %v)", sn.node.Disabled(), sn.node.ConnectionState())
		}
		if err := <-disabled; err != nil {
			t.Fatal(err)
		}
		if !sn.node.Disabled() || sn.node.ConnectionState() != client.Disconnected {
			t.Fatalf("after Disable: disabled %v, state %v", sn.node.Disabled(), sn.node.ConnectionState())
		}
	})
}
