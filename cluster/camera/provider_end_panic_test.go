// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/datatype"
)

// panickingPeers panics on the first connection and hands the others to endPeers.
type panickingPeers struct {
	*endPeers
	panicked bool
}

func (p *panickingPeers) ConnectPeer(ctx context.Context, fabric datatype.FabricIndex, node datatype.NodeID) (camera.PeerSession, error) {
	if !p.panicked {
		p.panicked = true
		panic("the connector is broken")
	}
	return p.endPeers.ConnectPeer(ctx, fabric, node)
}

// TestAPanicOfTheConnectorStaysInItsEnd: the sender of the Ends runs on a goroutine of
// the server's. An End whose connector panics gives its slot back, and the next one is
// sent.
func TestAPanicOfTheConnectorStaysInItsEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p, _, peers := capProvider(t, 1, 0)
		broken := &panickingPeers{endPeers: peers}
		p.AttachPeerConnector(broken)
		ctx := peer(1, 0x55)
		if _, err := solicitNew(ctx, t, p, 1); err != nil {
			t.Fatal(err)
		}
		for i := range 2 { // each refused with an End, the first of which panics
			if _, err := solicitNew(ctx, t, p, 1); err != nil {
				t.Fatalf("refused offer %d: %v", i, err)
			}
			synctest.Wait()
		}
		if len(peers.calls) != 1 || !broken.panicked {
			t.Errorf("%d Ends sent, want the one after the panic", len(peers.calls))
		}
	})
}
