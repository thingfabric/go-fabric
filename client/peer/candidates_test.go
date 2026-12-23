// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package peer

import "testing"

// TestExemptionsAreGrantedOnceEach: an address that starts by one exemption
// from the stagger and later by the other has used up both; neither is there
// for a further address.
func TestExemptionsAreGrantedOnceEach(t *testing.T) {
	t.Parallel()
	for _, order := range [][2]exemption{{exemptAnchor, exemptHint}, {exemptHint, exemptAnchor}} {
		var table candidates
		ap := addressOf(udpAddr(addr1)).AddrPort()
		if table.granted(exemptAnchor) || table.granted(exemptHint) {
			t.Fatal("an exemption is used before an address started")
		}
		table.grant(ap, exemptNone)
		if table.known.Len() != 0 {
			t.Fatal("an address that waited is noted as exempt")
		}
		table.grant(ap, order[0])
		if table.granted(order[1]) {
			t.Fatalf("exemption %d is used by a start by %d", order[1], order[0])
		}
		table.grant(ap, order[1])
		if !table.granted(exemptAnchor) || !table.granted(exemptHint) {
			t.Fatalf("after %d and %d: anchor used %v, hint used %v; want both", order[0], order[1], table.granted(exemptAnchor), table.granted(exemptHint))
		}
	}
}
