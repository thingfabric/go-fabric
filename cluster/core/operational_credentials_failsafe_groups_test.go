// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
)

// TestFailSafeExpiryRevertRunsTheFabricRemovalFanOut: a fail-safe that
// expires after AddNOC reverts the fabric as a RemoveFabric
// would (Core §11.10.7.2 step 7; matter.js
// FailsafeContext.rollback deletes the fabric, and FabricManager's deleted
// events reach every fabric-scoped holder). The revert therefore runs the
// OnFabricRemoved hook — the one surface through which the host forgets
// the fabric's sessions, subscriptions and group state. Without it, a
// controller that provisioned groups ahead of CommissioningComplete would
// leave the reverted fabric's keys and group table loaded in the group state.
func TestFailSafeExpiryRevertRunsTheFabricRemovalFanOut(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	st := newFakeStore()
	mgr, err := groups.NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: st, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	var removed []uint8
	oc.OnFabricRemoved(func(_ context.Context, idx datatype.FabricIndex) {
		removed = append(removed, uint8(idx))
		mgr.ForgetFabric(idx) // what Bridge.EmitFabricRemoved does with it
	})

	rootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: buildCoreSignedCert(t, rootPriv, true, rootPriv),
	}); err != nil {
		t.Fatal(err)
	}
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID),
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0x0001_0203_0405_0607,
		AdminVendorId:    0x1234,
	})
	if err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("AddNOC: %+v, %v", resp, err)
	}
	idx := nocAnswer(resp).FabricIndex

	// The controller provisions a group before CommissioningComplete.
	gkm, err := core.NewGroupKeyManagement(core.GroupKeyMgmtConfig{Version: versiontest.Profile(), Store: st, Groups: mgr})
	if err != nil {
		t.Fatal(err)
	}
	fctx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: idx, FabricFiltered: true})
	if _, err := gkm.MatterInvoke(fctx, 0x00, keySetWrite(keySet{
		GroupKeySetID: 0x10, EpochKey0: make([]byte, 16), EpochStartTime0: 1,
	})); err != nil {
		t.Fatal(err)
	}
	if _, err := gkm.MatterWrite(fctx, 0x0000, []gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 0x10}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddEndpointForGroup(ctx, idx, 1, 3, new("")); err != nil {
		t.Fatal(err)
	}

	oc.OnFailSafeExpiry(ctx, idx)
	if len(removed) != 1 || datatype.FabricIndex(removed[0]) != idx {
		t.Fatalf("OnFabricRemoved ran for %v, want once for the reverted fabric %d", removed, idx)
	}
	if _, err := mgr.GroupTable(ctx, idx); !errors.Is(err, groups.ErrNoFabric) {
		t.Fatalf("group state of the reverted fabric still loaded (GroupTable err = %v)", err)
	}

	// A clean expiry with nothing pending reverts nothing and removes nothing.
	oc.OnFailSafeExpiry(ctx, 0)
	if len(removed) != 1 {
		t.Fatalf("an expiry without a pending fabric ran OnFabricRemoved again: %v", removed)
	}
}
