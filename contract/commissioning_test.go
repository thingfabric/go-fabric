// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package contract_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

type nopSession struct{}

func (nopSession) AdoptFabric(datatype.FabricIndex) {}
func (nopSession) ClosePASESessions()               {}

// TestCommissioningSessionTravelsInTheContext: what the dispatcher stamps
// a server reads back; a nil session stamps nothing, and a context
// without one reads nil.
func TestCommissioningSessionTravelsInTheContext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if got := contract.CommissioningSessionFromContext(ctx); got != nil {
		t.Fatalf("a bare context carries %v", got)
	}
	if got := contract.WithCommissioningSession(ctx, nil); got != ctx {
		t.Fatal("a nil session changed the context")
	}
	s := nopSession{}
	if got := contract.CommissioningSessionFromContext(contract.WithCommissioningSession(ctx, s)); got != s {
		t.Fatalf("read back %v, want the stamped session", got)
	}
}
