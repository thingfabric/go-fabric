// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestRequestFabricOfHandBuiltSubjectHasNoFabric: access_control_auxiliary.go
// requestFabricOf reads the fabric through contract.Subject.FabricView
// (wave v0.36.0, A60): a hand-built subject that is no peer names no
// request fabric; a CASE peer of the same fabric does.
func TestRequestFabricOfHandBuiltSubjectHasNoFabric(t *testing.T) {
	t.Parallel()
	hand := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeNone, Fabric: 1})
	if f, ok := requestFabricOf(hand); ok {
		t.Fatalf("requestFabricOf(hand-built) = %d, true; want no fabric", f)
	}
	peer := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1})
	if f, ok := requestFabricOf(peer); !ok || f != 1 {
		t.Fatalf("requestFabricOf(CASE peer of fabric 1) = %d, %v; want 1, true", f, ok)
	}
}
