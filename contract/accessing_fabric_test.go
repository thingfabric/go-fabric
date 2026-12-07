// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract_test

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAccessingFabricIsAPeers (Fable W7 C6 A60-R): only a peer reports an
// accessing fabric; the node itself, the zero value and a subject nobody
// authenticated report (0, false) whatever their Fabric field holds. A
// PASE subject reports its fabric — 0 before AddNOC, the adopted one
// after — with ok true.
func TestAccessingFabricIsAPeers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		s      contract.Subject
		fabric datatype.FabricIndex
		ok     bool
	}{
		{"zero value", contract.Subject{}, 0, false},
		{"no authentication naming fabric 2", contract.Subject{AuthMode: contract.AuthModeNone, Fabric: 2}, 0, false},
		{"the node itself", contract.InternalSubject(), 0, false},
		{"the node itself naming fabric 2", contract.Subject{AuthMode: contract.AuthModeInternal, Fabric: 2}, 0, false},
		{"PASE before AddNOC", contract.Subject{AuthMode: contract.AuthModePASE}, 0, true},
		{"PASE adopted onto fabric 2", contract.Subject{AuthMode: contract.AuthModePASE, Fabric: 2}, 2, true},
		{"CASE of fabric 2", contract.Subject{AuthMode: contract.AuthModeCASE, Fabric: 2, NodeID: 7}, 2, true},
		{"group of fabric 2", contract.Subject{AuthMode: contract.AuthModeGroup, Fabric: 2}, 2, true},
	} {
		fabric, ok := tc.s.AccessingFabric()
		if fabric != tc.fabric || ok != tc.ok {
			t.Errorf("%s: AccessingFabric() = (%d, %v), want (%d, %v)", tc.name, fabric, ok, tc.fabric, tc.ok)
		}
	}
}
