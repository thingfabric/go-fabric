// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/operational"
)

// TestFabricUpdateAbortsPendingInitiation: UpdateNOC's session teardown
// ([Bridge.CloseFabricSessionsAfterUpdate]) ends a CASE handshake this
// node opened on the updated fabric and that has not finished — the peer
// here never answers its Sigma1 — while an update of another fabric
// leaves it running. connectedhomeip aborts a pending establishment on the
// updated fabric in either role (src/protocols/secure_channel/CASESession.cpp:507,
// :560, :454-464 at 043d5633).
func TestFabricUpdateAbortsPendingInitiation(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fab := newResumeFabric(t)
		nw := newTestNet()
		silent := silentPeer(t, nw)
		dev := startResumeDevice(t, nw, newMemSubscriptionStore(), func(br *Bridge, sessions *operational.Manager) {
			br.AttachCaseInitiatorProvider(resumeInitiatorProvider(fab, sessions))
			br.AttachOperationalResolver(staticResolver{addr: silent.UDPAddr})
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := connectPeerForTest(ctx, dev.br, resumeFabricIndex, datatype.NodeID(resumeCtrlNode))
			result <- err
		}()
		initiating := func() int {
			dev.br.initiations.mu.Lock()
			defer dev.br.initiations.mu.Unlock()
			return len(dev.br.initiations.running)
		}
		settle(t, "the initiation to begin", func() bool { return initiating() > 0 })
		// The abort cancels synchronously (abortFabricInitiations); the yields
		// give a wrongly cancelled initiation its chance to return.
		dev.br.CloseFabricSessionsAfterUpdate(context.Background(), resumeFabricIndex+1)
		for range 100 {
			runtime.Gosched()
		}
		select {
		case err := <-result:
			t.Fatalf("an update of another fabric ended the initiation: %v", err)
		default:
		}
		dev.br.CloseFabricSessionsAfterUpdate(context.Background(), resumeFabricIndex)
		var ended error
		settle(t, "the initiation on the updated fabric to end", func() bool {
			select {
			case ended = <-result:
				return true
			default:
				return false
			}
		})
		if !errors.Is(ended, errFabricUpdated) {
			t.Fatalf("the initiation ended with %v, want errFabricUpdated", ended)
		}
		if n := initiating(); n != 0 {
			t.Fatalf("%d initiations still registered", n)
		}
	})
}
