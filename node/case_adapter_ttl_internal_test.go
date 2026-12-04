// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
)

// TestCaseAdapterTTLIsABackstop: the CASE provider's reaper TTL lies above
// the longest the node's bridge holds a CASE handshake by its own events,
// so the reaper never ends a handshake those events still hold (#692,
// owner decision D2), and it is never below the PASE adapters' TTL.
func TestCaseAdapterTTLIsABackstop(t *testing.T) {
	t.Parallel()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS.Off = true
	n := newMDNSTestNode(t, cfg)
	life, ok := bridgeseam.CaseHandshakeLifetime(n.br)
	if !ok {
		t.Fatal("the bridge seam does not report the CASE handshake lifetime")
	}
	if n.sec.caseTTL <= life {
		t.Fatalf("CASE adapter TTL %v, want above the bridge's handshake lifetime %v", n.sec.caseTTL, life)
	}
	if n.sec.caseTTL < handshakeAdapterTTL {
		t.Fatalf("CASE adapter TTL %v below the PASE adapters' %v", n.sec.caseTTL, handshakeAdapterTTL)
	}
	if got := caseAdapterTTL(nil); got != handshakeAdapterTTL {
		t.Fatalf("without a bridge the TTL is %v, want %v", got, handshakeAdapterTTL)
	}
}
