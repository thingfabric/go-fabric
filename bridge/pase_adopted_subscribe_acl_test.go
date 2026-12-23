// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"

	"thingfabric.dev/go-fabric/store"
)

// TestReadAuthorizedResults_AdoptedPASEKeepsAdminister covers the subscribe
// half of the auth-mode keying. After AddNOC the commissioner's PASE session
// carries fabric N, so the fabricIndex==0 bypass no longer fires and the
// default `[CaseAdminSubject]` ACE does not cover subject node-id 0 — the
// initial ReportData would silently drop AccessControl.ACL. matter.js grants
// Administer off the auth mode instead
// (packages/protocol/src/interaction/FabricAccessControl.ts:189-191).
func TestReadAuthorizedResults_AdoptedPASEKeepsAdminister(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		fake := &aclStoreFake{entries: []store.ACLEntry{
			{FabricIndex: 2, Privilege: datatype.PrivilegeAdminister, AuthMode: datatype.AuthModeCASE, Subjects: []uint64{0x1122334455667788}},
		}}
		b := newACLTestBridge(t, fake)

		ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2, FabricFiltered: true})

		got := b.readAuthorizedResults(ctx, b.Dispatcher(), accessControlACLPath())
		if len(got) != 1 {
			t.Fatalf("adopted PASE subscribe read: want 1 result, got %d: %+v", len(got), got)
		}

		// Negative control: the same fabric and node-id 0 over CASE stays denied.
		caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, FabricFiltered: true})
		if got := b.readAuthorizedResults(caseCtx, b.Dispatcher(), accessControlACLPath()); len(got) != 0 {
			t.Fatalf("CASE node-id 0 subscribe read: want 0 results, got %d: %+v", len(got), got)
		}
	})
}
