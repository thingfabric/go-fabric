// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
	"thingfabric.dev/go-fabric/transport/message"
)

// heldResponder is a BDX responder that holds its exchange until its
// context ends — a transfer still running when the bridge stops.
type heldResponder struct {
	entered  chan struct{}
	returned atomic.Bool
}

func (r *heldResponder) HandleExchange(ctx context.Context, _ bdx.Peer, _ bdx.Message, _ bdx.Exchange) {
	close(r.entered)
	<-ctx.Done()
	r.returned.Store(true)
}

// TestStopWaitsForTheBDXResponder pins the bridge as the owner of the
// per-exchange BDX responder goroutine (ADR 0026 principle 5): Stop cancels it
// with the handler context and returns only after it returned.
func TestStopWaitsForTheBDXResponder(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		responder := &heldResponder{entered: make(chan struct{})}
		fab := newResumeFabric(t)
		nw := newTestNet()
		peer := newFakeController(t, nw, fab)
		peer.mu.Lock()
		peer.secureHook = func(*message.Header, message.ProtocolHeader, []byte) bool { return false }
		peer.mu.Unlock()
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), func(br *Bridge, sessions *operational.Manager) {
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: peer.addr})
			br.AttachBDXResponder(responder)
		})
		peer.setBridge(dev.addr(t))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := connectPeerForTest(ctx, dev.br, resumeFabricIndex, datatype.NodeID(resumeCtrlNode)); err != nil {
			t.Fatalf("CASE to the peer: %v", err)
		}
		init, err := bdx.Init{
			TransferControl: bdx.TransferControl{ReceiverDrive: true},
			MaxBlockSize:    1024,
			FileDesignator:  []byte("ota/image.bin"),
		}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		sendBDX(peer, 0x4243, bdx.MessageReceiveInit, init)
		<-responder.entered
		if err := dev.br.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if !responder.returned.Load() {
			t.Fatal("Stop returned while the BDX responder still ran")
		}
	})
}
