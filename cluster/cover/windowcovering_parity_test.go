// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package cover_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/cover"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
)

// TestParity_WindowCovering_ConfigStatus_Bitmap verifies that
// ConfigStatus (0x0007) advertises Operational and LiftPositionAware —
// the bitmap matter.js derives for a position-aware lift-only cover
// (packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:121-125
// sets operational and liftPositionAware in initialize()) — and does not
// claim LiftMovementReversed, which matter.js only sets from
// Mode.MotorDirectionReversed (WindowCoveringServer.ts:189).
//
// Bit positions come from the ConfigStatusBitmap datatype in
// packages/model/src/standard/elements/window-covering-cluster.element.ts:109-116:
// Operational constraint "0", OnlineReserved "1", LiftMovementReversed "2",
// LiftPositionAware "3". The bits are read from each field's constraint,
// not counted from the field order.
func TestParity_WindowCovering_ConfigStatus_Bitmap(t *testing.T) {
	t.Parallel()
	srv := mustServer(cover.New(cover.Config{
		Version:        versiontest.Profile(),
		Type:           0,
		EndProductType: 0,
		Features:       0x05, // LF (bit 0) + PA_LF (bit 2)
	}))

	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), wcdef.AttrConfigStatus)
	if !ok {
		t.Fatal("ConfigStatus: ok=false")
	}
	got := v.(uint8)
	const (
		bitOperational          uint8 = 1 << 0 // window-covering-cluster.element.ts:110 constraint "0"
		bitLiftMovementReversed uint8 = 1 << 2 // window-covering-cluster.element.ts:112 constraint "2"
		bitLiftPosAware         uint8 = 1 << 3 // window-covering-cluster.element.ts:113 constraint "3"
		wantConfigStatus              = bitOperational | bitLiftPosAware
	)
	if got != wantConfigStatus {
		t.Errorf("ConfigStatus = 0x%02X, want 0x%02X (Operational | LiftPositionAware)", got, wantConfigStatus)
	}
	if got&bitLiftMovementReversed != 0 {
		t.Errorf("ConfigStatus = 0x%02X claims LiftMovementReversed (bit 2); matter.js sets that only from Mode.MotorDirectionReversed", got)
	}
}
