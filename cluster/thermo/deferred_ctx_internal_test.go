// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package thermo

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

type deferredHostKey struct{}

// TestDeferredContextKeepsHostValuesAndOrigin: deferred work runs under
// the arming call's host values and its origin, none of its request's
// other values (concept v15 A15; review #811 fix2 F5).
func TestDeferredContextKeepsHostValuesAndOrigin(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), deferredHostKey{}, "host"))
	ctx = contract.WithOrigin(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7}), contract.OriginCommand)
	got := deferredContext(ctx)
	cancel()
	if got.Err() != nil {
		t.Error("the deferred context ended with the request")
	}
	if v := got.Value(deferredHostKey{}); v != "host" {
		t.Errorf("host value %v, want host", v)
	}
	if o := contract.OriginFrom(got); o != contract.OriginCommand {
		t.Errorf("origin %v, want the request's OriginCommand", o)
	}
	if s := contract.SubjectOf(got); s.AuthMode != datatype.AuthModeNone {
		t.Errorf("subject %+v, want none", s)
	}
}
