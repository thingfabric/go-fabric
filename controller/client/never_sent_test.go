// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/controller/client"
)

// TestInvokeUnreachablePeerIsNeverSent: an Invoke on a node whose device
// is gone, with no session left, fails with the facade's
// *PeerUnreachableError once the connection timeout runs out — the
// request was never sent, which a host tells apart from a request the
// peer did not answer (matter.js PeerUnreachableError,
// PeerCommunicationError.ts:28-35 at effbe2151).
func TestInvokeUnreachablePeerIsNeverSent(t *testing.T) {
	t.Parallel()
	cp := newClientPair(t, clientPairOptions{})
	id := cp.node.ID()
	if err := cp.pair.Device.Stop(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	c := cp.pair.Controller
	if err := c.Restart(parityCtx(t)); err != nil {
		t.Fatal(err)
	}
	cp.run(t, c.Registry().Start)
	n := c.Registry().Get(id)
	if n == nil {
		t.Fatal("the node is not held after the restart")
	}
	err := cp.toggle(t, n)
	var ue *client.PeerUnreachableError
	if !errors.As(err, &ue) {
		t.Fatalf("Invoke on an unreachable peer: %v, want a *client.PeerUnreachableError", err)
	}
	if !errors.Is(err, exchange.ErrTransient) {
		t.Fatalf("Invoke on an unreachable peer: %v, want it transient", err)
	}
}
