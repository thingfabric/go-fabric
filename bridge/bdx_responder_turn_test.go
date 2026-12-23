// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/transport/message"
)

// gatedResponder reads its exchange to the end once ready is closed.
type gatedResponder struct{ ready chan struct{} }

func (r gatedResponder) HandleExchange(ctx context.Context, _ bdx.Peer, _ bdx.Message, ex bdx.Exchange) {
	<-r.ready
	for {
		if _, err := ex.Receive(ctx); err != nil {
			return
		}
	}
}

// TestABDXMessageWaitsForItsOwnTurnOnly: the session goes on with its next
// message as soon as the responder is through with one, at the latest after
// [responderTurnBound] — also once a message found the responder's queue full
// and was dropped, which the responder never takes.
func TestABDXMessageWaitsForItsOwnTurnOnly(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		b := newStartedBridge(t)
		attachPASETestPeer(t, b)
		r := gatedResponder{make(chan struct{})}
		b.AttachBDXResponder(r)
		takes := func(op uint8) time.Duration {
			t.Helper()
			began := time.Now()
			if !b.deliverRespondedBDX(t.Context(), &message.Header{SessionID: paseTestSessionID},
				message.ProtocolHeader{Initiator: true, ExchangeID: gateExchange, ProtocolID: bdx.ProtocolID, Opcode: op}, nil) {
				t.Fatal("the message was not the responder's")
			}
			return time.Since(began)
		}
		for i := range 17 { // the first message, and a queue's worth
			if got := takes(uint8(bdx.MessageReceiveInit)); got != responderTurnBound {
				t.Fatalf("message %d: the session waited %v for a responder that takes nothing, want %v", i, got, responderTurnBound)
			}
		}
		if got := takes(uint8(bdx.MessageBlockAck)); got != 0 {
			t.Fatalf("a dropped message held the session for %v", got)
		}
		close(r.ready)
		synctest.Wait()
		if got := takes(uint8(bdx.MessageBlockAck)); got != 0 {
			t.Errorf("after a dropped message the session waited %v for a responder that is ready, want no time", got)
		}
	})
}
