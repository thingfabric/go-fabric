// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// TestHeldServerReadsTheServersState: the specserver.Server a self-held server
// routes its commands through answers its attributes — the peers a
// request's or response's conformance names — from the server's own
// read, not from defaults of its own.
func TestHeldServerReadsTheServersState(t *testing.T) {
	t.Parallel()
	sentinel := struct{ held bool }{true}
	srv, err := newHeld(cd.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(cd.FeaturePositioning | cd.FeatureTranslation)}, func(datatype.AttributeID) (any, bool) { return sentinel, true },
		func(context.Context, datatype.CommandID, any) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, id := range srv.MatterDescribe().Attributes {
		if id >= 0xFFF8 {
			continue // the globals are the instance's
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id); v != any(sentinel) {
			t.Errorf("attribute 0x%04X reads %v, want the server's own value", id, v)
		}
		read++
	}
	if read == 0 {
		t.Fatal("no attribute read")
	}
}
