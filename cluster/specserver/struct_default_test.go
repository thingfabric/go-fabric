// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
)

// TestStructDefaultIsServed: a server of a generated definition starts a
// struct attribute at the default its fields state — OperationalError at
// {ErrorStateId: 0} (ErrorStateStruct, operational-state.element.ts:110-111
// at 2fc8945be).
func TestStructDefaultIsServed(t *testing.T) {
	t.Parallel()
	srv, err := specserver.New(opdef.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{Unimplemented: true})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalError)
	if got, isStruct := v.(opdef.ErrorStateStruct); !ok || !isStruct || got.ErrorStateId != 0 {
		t.Fatalf("OperationalError = %#v (%v), want ErrorStateStruct{ErrorStateId: 0}", v, ok)
	}
}
