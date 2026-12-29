// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/transport/message"
)

// idleResponder takes nothing off its exchange until the run ends.
type idleResponder struct{}

func (idleResponder) HandleExchange(ctx context.Context, _ bdx.Peer, _ bdx.Message, _ bdx.Exchange) {
	<-ctx.Done()
}

// TestABDXResponderDoesNotHoldItsSession: the session goes on with its next
// message whatever the responder does — after the first message, after the ones
// queued for it and after one its full queue drops.
func TestABDXResponderDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		attachPASETestPeer(t, b)
		b.AttachBDXResponder(idleResponder{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		began := time.Now()
		for i := range 20 {
			if !b.deliverRespondedBDX(ctx, &message.Header{SessionID: paseTestSessionID},
				message.ProtocolHeader{Initiator: true, ExchangeID: gateExchange, ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit)}, nil) {
				t.Fatalf("message %d was not the responder's", i)
			}
		}
		if held := time.Since(began); held != 0 {
			t.Fatalf("the session waited %v for a responder that takes nothing", held)
		}
	})
}

// TestAWaitForTheRespondersLeavesNothingBehind: a wait that runs out of time
// ends whole. It left a goroutine that waited on for the last responder.
func TestAWaitForTheRespondersLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	release := make(chan struct{})
	b.goResponder(func() { <-release })
	synctest.Test(t, func(t *testing.T) { // a goroutine left at its end fails the test
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if b.waitBDXResponders(ctx) {
			t.Error("the wait ended while a responder runs")
		}
	})
	close(release)
	if !b.waitBDXResponders(context.Background()) {
		t.Error("the released responder did not end")
	}
}
