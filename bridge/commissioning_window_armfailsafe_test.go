// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/failsafetest"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
)

// TestWireCommissioned_ArmFailSafeOverCASEWhileWindowOpen mirrors matter.js
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:82-88
// at 2fc8945be (#armFailSafe): the first arm of a fail-safe over CASE answers
// BusyWithOtherAdmin while a commissioning window is open. The bridge's port
// ([commissioningSessions], attached by attachGeneralCommissioning) hands the
// window's state to GeneralCommissioning.
func TestWireCommissioned_ArmFailSafeOverCASEWhileWindowOpen(t *testing.T) {
	t.Parallel()
	gc, _ := failsafetest.GeneralCommissioning(t, core.GeneralCommissioningConfig{Version: versiontest.Profile()})
	w := NewDisarmedWindowForTest()
	b := &Bridge{cfg: Config{Version: versiontest.Profile()}}
	b.gate.setAttemptWindow(w)
	if err := gc.AttachCommissioningSessions(commissioningSessions{b}); err != nil {
		t.Fatal(err)
	}
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2})
	arm := func() gencommdef.ArmFailSafeResponse {
		t.Helper()
		resp, err := gc.MatterInvoke(caseCtx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(gencommdef.ArmFailSafeResponse)
	}
	if err := w.OpenWindow(context.Background(), core.OpenWindowParams{CommissioningTimeoutSeconds: 600}); err != nil {
		t.Fatal(err)
	}
	if r := arm(); r.ErrorCode != gencommdef.CommissioningErrorBusyWithOtherAdmin {
		t.Fatalf("CASE ArmFailSafe while a window is open: %+v, want BusyWithOtherAdmin", r)
	}
	if err := w.RevokeWindow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := arm(); r.ErrorCode != gencommdef.CommissioningErrorOk {
		t.Fatalf("CASE ArmFailSafe with the window closed: %+v, want OK", r)
	}
}
