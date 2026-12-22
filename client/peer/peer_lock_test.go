// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import (
	"context"
	"testing"
	"testing/synctest"
)

// TestAddingASessionDoesNotWaitForTheNetwork: a session is added while the
// discovery cache's connection does not take a query. The addresses the
// adoption reads come without waiting for the send, and without the peer's
// lock held across the read (review II, R2-P6-conc-2112).
func TestAddingASessionDoesNotWaitForTheNetwork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		p, err := h.set.AddKnownPeer(Descriptor{Address: testAddr})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		entered, release := h.mdns.hold()
		defer release()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _, _ = h.names.Browse(ctx, "_held._tcp.local") }()
		<-entered // the browse's query is held
		s := h.secureSession(t, 0x0201, udpAddr("[fd00::1]:5540"))
		if got := h.set.Adopt(s); got != p {
			t.Fatalf("Adopt gave the session to %v, want the known peer", got)
		}
		if got := p.NewestSession(); got != s {
			t.Fatalf("NewestSession = %v, want the adopted session", got)
		}
	})
}
