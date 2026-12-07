// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver_test

import (
	"context"
	"testing"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestStructDefaultIsServed: the generated server starts a struct
// attribute at the default its fields state — OperationalError at
// {ErrorStateId: 0} (operational-state.element.ts:110-111 at db91886c).
func TestStructDefaultIsServed(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(opdef.Definition, specserver.Selection{}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := srv.MatterRead(context.Background(), opdef.AttrOperationalError)
	if got, isStruct := v.(opdef.ErrorStateStruct); !ok || !isStruct || got.ErrorStateId != 0 {
		t.Fatalf("OperationalError = %#v (%v), want ErrorStateStruct{ErrorStateId: 0}", v, ok)
	}
}
