// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package node

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/internal/bridgeseam"
)

// TestCaseAdapterTTLIsABackstop: the CASE provider's reaper TTL lies above
// the longest the node's bridge holds a CASE handshake by its own events,
// so the reaper never ends a handshake those events still hold (#692,
// owner decision D2), and it is never below the PASE adapters' TTL. The
// TTL is read when the reaper starts, so an ICD's MRP pad set after New —
// which lengthens the handshake lifetime — is above it too.
func TestCaseAdapterTTLIsABackstop(t *testing.T) {
	t.Parallel()
	cfg := mdnsTestConfig(t)
	cfg.Network.MDNS.Off = true
	n := newMDNSTestNode(t, cfg)
	check := func(label string) time.Duration {
		t.Helper()
		life, ok := bridgeseam.CaseHandshakeLifetime(n.br)
		if !ok {
			t.Fatal("the bridge seam does not report the CASE handshake lifetime")
		}
		ttl := n.sec.caseReaperTTL()
		if ttl <= life {
			t.Fatalf("%s: CASE adapter TTL %v, want above the bridge's handshake lifetime %v", label, ttl, life)
		}
		if ttl < handshakeAdapterTTL {
			t.Fatalf("%s: CASE adapter TTL %v below the PASE adapters' %v", label, ttl, handshakeAdapterTTL)
		}
		return life
	}
	plain := check("no pad")
	n.br.SetLocalFixedMRPBackoff(200 * time.Millisecond)
	if padded := check("ICD pad 200 ms"); padded <= plain {
		t.Fatalf("handshake lifetime %v with the 200 ms pad, want above %v without it", padded, plain)
	}
	if got := caseAdapterTTL(nil); got != handshakeAdapterTTL {
		t.Fatalf("without a bridge the TTL is %v, want %v", got, handshakeAdapterTTL)
	}
}
