// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package lock

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestRequestFabricNeedsAPeer (Fable W7 C6 A60-R, outside cluster/core):
// users.go requestFabric reads the accessing fabric through
// contract.Subject.AccessingFabric — a subject that is not a peer has
// none, also when it names fabric 1; a CASE peer of fabric 1 has 1.
func TestRequestFabricNeedsAPeer(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]contract.Subject{
		"the node itself naming fabric 1":   {AuthMode: datatype.AuthModeInternal, Fabric: 1},
		"no authentication naming fabric 1": {AuthMode: datatype.AuthModeNone, Fabric: 1},
	} {
		if _, err := requestFabric(contract.WithSubject(context.Background(), s)); specserver.StatusOf(err) != im.StatusUnsupportedAccess {
			t.Errorf("requestFabric for %s = %v, want UnsupportedAccess", name, err)
		}
	}
	fabric, err := requestFabric(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7}))
	if err != nil || fabric != 1 {
		t.Fatalf("requestFabric for a CASE peer of fabric 1 = %d, %v; want 1", fabric, err)
	}
}
