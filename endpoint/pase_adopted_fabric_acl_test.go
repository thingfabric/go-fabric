// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package endpoint

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// privAdminister5 is the Matter Administer privilege level (§9.10.5.2).
const privAdminister5 = datatype.PrivilegeAdminister

// TestCheckACL_AdoptedPASESessionKeepsAdminister pins the auth-mode keying
// of the implicit commissioning grant. After AddNOC the daemon adopts the
// PASE session onto the new fabric, so CheckACL sees fabricIndex=N with
// subject node-id 0 — and the default `[CaseAdminSubject]` ACE never covers
// node-id 0. matter.js grants Administer off the session's auth mode
// instead: packages/protocol/src/interaction/FabricAccessControl.ts:189-191.
func TestCheckACL_AdoptedPASESessionKeepsAdminister(t *testing.T) {
	// Over a real topology: NewTopologyDispatcher(nil) is nil, ignores the
	// lister, and denies every CASE call — the negative control below then
	// held nothing.
	d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile()})
	// The post-AddNOC ACL table: one CASE ACE for a real admin subject.
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{
		caseEntryWithSubjects(2, datatype.PrivilegeAdminister, []uint64{0x1122334455667788}, nil),
	}})

	paseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	if got := d.CheckACL(paseCtx, contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: 2}, 0, 0x001F, privAdminister5); !got.IsSuccess() {
		t.Fatalf("CheckACL(adopted PASE, fabric 2) = %v, want Success", got)
	}

	// Positive control: the admin subject itself over CASE is granted, so
	// the table is the one CheckACL evaluates.
	if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x1122334455667788}, 0, 0x001F, privAdminister5); !got.IsSuccess() {
		t.Fatalf("CheckACL(CASE, admin subject, fabric 2) = %v, want Success", got)
	}

	// Negative control: the same fabric and the same node-id 0, but a CASE
	// session. The bypass must not widen to non-PASE sessions.
	if got := d.CheckACL(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2}, 0, 0x001F, privAdminister5); got.IsSuccess() {
		t.Fatalf("CheckACL(CASE, node-id 0, fabric 2) = %v, want UnsupportedAccess", got)
	}
}
