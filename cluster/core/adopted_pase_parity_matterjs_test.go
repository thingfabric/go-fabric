// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// A PASE session AddNOC adopted carries the new fabric (AuthModePASE,
// Fabric X) and is still a PASE session. matter.js asks `session.isPase`
// in both places these tests cover, not the session's fabric:
// GeneralCommissioningServer.ts:82-86 at 2fc8945be (the test is :85) and
// OperationalCredentialsServer.ts:128-130 at 2fc8945be. chip asks the
// subject's AuthMode the same way, GeneralCommissioningCluster.cpp:424-425
// at 043d5633.

// adoptedPASE is a PASE session after AddNOC adopted it onto fabric 1.
func adoptedPASE() contract.Subject {
	return contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 1}
}

// TestArmFailSafeWhileWindowOpenAsksIsPASE: an open commissioning window
// is the PASE commissioner's. The adopted PASE
// session arms an unarmed fail-safe while a window is open; a CASE
// session of the same fabric is BusyWithOtherAdmin.
func TestArmFailSafeWhileWindowOpenAsksIsPASE(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		subject contract.Subject
		want    gencommdef.CommissioningErrorEnum
		armed   bool
	}{
		{"PASE adopted onto fabric 1", adoptedPASE(), gencommdef.CommissioningErrorOk, true},
		{"CASE of fabric 1", contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 7}, gencommdef.CommissioningErrorBusyWithOtherAdmin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gc := defaultGencomm(t)
			gc.SetIsCommissioningWindowOpenForTest(func() bool { return true })
			resp, err := gc.MatterInvoke(contract.WithSubject(context.Background(), tc.subject), 0x00,
				gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 60})
			if err != nil {
				t.Fatalf("ArmFailSafe: %v", err)
			}
			if got := resp.(gencommdef.ArmFailSafeResponse).ErrorCode; got != tc.want {
				t.Fatalf("ErrorCode = %d, want %d", got, tc.want)
			}
			if gc.FailSafeArmed() != tc.armed {
				t.Fatalf("FailSafeArmed = %v, want %v", gc.FailSafeArmed(), tc.armed)
			}
		})
	}
}

// TestCSRRequestForUpdateNOCAsksIsPASE: a CSRRequest for an UpdateNOC over
// the adopted PASE session is INVALID_COMMAND, although its fabric holds
// the armed fail-safe.
func TestCSRRequestForUpdateNOCAsksIsPASE(t *testing.T) {
	t.Parallel()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: newFakeStore(), SupportedFabrics: 5, FailSafe: core.FixedFailSafe(1, true)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := core.WithInvokeAttestationChallenge(contract.WithSubject(context.Background(), adoptedPASE()), make([]byte, 16))
	_, err = oc.MatterInvoke(ctx, 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32), IsForUpdateNoc: new(true)})
	if got := specserver.StatusOf(err); got != contract.StatusInvalidCommand {
		t.Fatalf("CSRRequest(IsForUpdateNOC) over the adopted PASE session = %v (%v), want InvalidCommand", got, err)
	}
}
