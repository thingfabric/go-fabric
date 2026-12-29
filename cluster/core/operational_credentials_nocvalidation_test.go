// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021-2022 Project CHIP Authors, Apache-2.0.

package core_test

// Behaviour tests for the NOC-validation parity added to AddNOC /
// UpdateNOC / RemoveFabric: subject-public-key verification against the
// pending CSR key, the (FabricID, RootPublicKey) fabric-conflict guard,
// UpdateNOC's chain-verification-against-the-stored-root + FabricID-pin
// checks, and the onFabricWithdraw hook fired on a NodeID-changing
// UpdateNOC and on RemoveFabric.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAddNOC_MintedOverWrongKeyRejectedAsInvalidPublicKey verifies that
// AddNOC rejects a NOC minted over a key other than the pending CSR key
// with NodeOperationalCertStatusInvalidPublicKey. Mirrors matter.js Fabric.ts:623-625 at 2fc8945be
// (PublicKeyError → InvalidPublicKey) and chip FabricTable.cpp:890
// `existingOpKey->Pubkey().Matches(nocPubKey)`.
func TestAddNOC_MintedOverWrongKeyRejectedAsInvalidPublicKey(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	oc := newOpcreds(t)

	// buildTestNOCAndRoot mints nocRaw over a throwaway key that is NOT
	// the pending CSR key CSRRequest below installs — the exact shape
	// this guard exists to reject.
	rootRaw, nocRaw, _ := buildTestNOCAndRoot(t)

	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate: %v", err)
	}
	if _, err := oc.MatterInvoke(sessionChallengeCtx(ctx), 0x04, opcredsdef.CsrRequestRequest{CsrNonce: make([]byte, 32)}); err != nil {
		t.Fatalf("CSRRequest: %v", err)
	}

	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw,
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidPublicKey {
		t.Fatalf("StatusCode = %d (%s), want NodeOperationalCertStatusInvalidPublicKey (%d)",
			nr.StatusCode, nr.DebugText, opcredsdef.NodeOperationalCertStatusInvalidPublicKey)
	}
}

// TestAddNOC_SameFabricIDAndRootTwiceRejectedAsFabricConflict verifies
// that installing a second NOC for the same (FabricID, RootPublicKey)
// pair is rejected with NodeOperationalCertStatusFabricConflict, even from a fresh
// FailSafe/CSR cycle. Mirrors matter.js FailsafeContext.ts:247-251
// (globalId hash over fabricId + root public key) and chip's
// pre-AddFabric duplicate check.
func TestAddNOC_SameFabricIDAndRootTwiceRejectedAsFabricConflict(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	rootRaw, rootPriv, _ := commissionTestFabric(ctx, t, oc)

	// A fabric-conflict retry starts a fresh FailSafe window in
	// production (GeneralCommissioning.ArmFailSafe calls
	// ClearPendingState); simulate that directly since this test does
	// not wire GeneralCommissioning.
	commitForTest(t, oc)
	oc.ClearPendingState()

	if _, err := oc.MatterInvoke(ctx, 0x0B, opcredsdef.AddTrustedRootCertificateRequest{
		RootCaCertificate: rootRaw,
	}); err != nil {
		t.Fatalf("AddTrustedRootCertificate (round 2): %v", err)
	}
	pendingPub := issueCSRPendingPubKey(ctx, t, oc, false)
	nocRaw2 := buildCoreSignedCertForPubKey(t, pendingPub, false, rootPriv, testDefaultFabricID, testDefaultNodeID)

	resp, err := oc.MatterInvoke(ctx, 0x06, opcredsdef.AddNocRequest{
		NocValue:         nocRaw2,
		IpkValue:         make([]byte, 16),
		CaseAdminSubject: 0xABCD,
		AdminVendorId:    0x1234,
	})
	if err != nil {
		t.Fatalf("AddNOC (round 2): %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusFabricConflict {
		t.Fatalf("StatusCode = %d (%s), want NodeOperationalCertStatusFabricConflict (%d)",
			nr.StatusCode, nr.DebugText, opcredsdef.NodeOperationalCertStatusFabricConflict)
	}
}

// TestUpdateNOC_SignedByDifferentRootRejectedAsInvalidNOC verifies that
// UpdateNOC validates the new NOC's chain against the fabric's STORED
// root — a NOC signed by an unrelated root fails chain verification and
// is rejected with NodeOperationalCertStatusInvalidNoc. Mirrors matter.js
// FailsafeContext.ts:220-226 buildUpdatedFabric → Fabric.ts:588-590
// updateOperationalCert, which verifies the NOC against the fabric's own
// root (#verifyOperationalCert, :607-636), the error mapped to InvalidNoc
// (OperationalCredentialsServer.ts:185-194), all at 2fc8945be; and chip
// FabricTable.cpp:854-882 at 043d5633.
func TestUpdateNOC_SignedByDifferentRootRejectedAsInvalidNOC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	_, _, fabricIndex := commissionTestFabric(ctx, t, oc)

	otherRootPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey other root: %v", err)
	}

	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	nocRaw := mintUpdateNOC(fabCtx, t, oc, otherRootPriv, testDefaultFabricID, testDefaultNodeID)

	resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidNoc {
		t.Fatalf("StatusCode = %d (%s), want NodeOperationalCertStatusInvalidNoc (%d)",
			nr.StatusCode, nr.DebugText, opcredsdef.NodeOperationalCertStatusInvalidNoc)
	}
}

// TestUpdateNOC_MintedOverWrongKeyRejectedAsInvalidPublicKey verifies
// that UpdateNOC rejects a NOC minted over a key other than the pending
// IsForUpdateNOC CSR key, even when correctly signed by the fabric's
// real root. Mirrors matter.js Fabric.ts:623-625 at 2fc8945be
// (#verifyOperationalCert, PublicKeyError) and chip FabricTable.cpp:890, :900
// at 043d5633.
func TestUpdateNOC_MintedOverWrongKeyRejectedAsInvalidPublicKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	_, rootPriv, fabricIndex := commissionTestFabric(ctx, t, oc)

	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	// A real UpdateNOC opens a fresh FailSafe window (ArmFailSafe →
	// ClearPendingState) before its CSRRequest; without the reset the CSR
	// lands in the AddNOC window and is rejected with ConstraintError
	// (matter.js OperationalCredentialsServer.ts:132-138). The fabric
	// that updates its NOC armed the new window.
	oc.ReplaceFailSafeForTest(armedFailSafe(fabricIndex))
	commitForTest(t, oc)
	oc.ClearPendingState()
	// Issue the update CSR (sets a pending key) but mint the NOC over an
	// unrelated throwaway key instead of the one the CSR carried.
	if _, err := oc.MatterInvoke(sessionChallengeCtx(fabCtx), 0x04, opcredsdef.CsrRequestRequest{
		CsrNonce:       make([]byte, 32),
		IsForUpdateNoc: new(true),
	}); err != nil {
		t.Fatalf("CSRRequest (IsForUpdateNOC): %v", err)
	}
	wrongPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey wrong key: %v", err)
	}
	nocRaw := buildCoreSignedCert(t, wrongPriv, false, rootPriv)

	resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidPublicKey {
		t.Fatalf("StatusCode = %d (%s), want NodeOperationalCertStatusInvalidPublicKey (%d)",
			nr.StatusCode, nr.DebugText, opcredsdef.NodeOperationalCertStatusInvalidPublicKey)
	}
}

// TestUpdateNOC_DifferentFabricIDRejectedAsInvalidNOC verifies that
// UpdateNOC rejects a NOC whose subject FabricID differs from the
// fabric being updated. Matter §11.18.6.9 forbids UpdateNOC from moving
// a fabric to a different FabricID; mirrors chip FabricTable.cpp:854
// (fabricIdToValidate pins the existing FabricId).
func TestUpdateNOC_DifferentFabricIDRejectedAsInvalidNOC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	_, rootPriv, fabricIndex := commissionTestFabric(ctx, t, oc)

	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	const differentFabricID = testDefaultFabricID + 1
	nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, differentFabricID, testDefaultNodeID)

	resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusInvalidNoc {
		t.Fatalf("StatusCode = %d (%s), want NodeOperationalCertStatusInvalidNoc (%d)",
			nr.StatusCode, nr.DebugText, opcredsdef.NodeOperationalCertStatusInvalidNoc)
	}
}

// TestUpdateNOC_NewNodeIDUpdatesStoreAndFiresWithdraw verifies that an
// UpdateNOC whose new NOC carries a different operational NodeID (a)
// updates the fabric row's NodeID via [store.Store.UpdateFabricNodeID]
// and (b) fires onFabricWithdraw with the OLD (CompressedID, NodeID) so
// the stale mDNS operational instance is retracted. Mirrors matter.js
// Fabric.ts:611-614, :645 (nodeId lifted from the new NOC) +
// DeviceAdvertiser.ts:87-114 at 2fc8945be (close the fabric's advertisement
// when nodeId changed, then re-advertise).
func TestUpdateNOC_NewNodeIDUpdatesStoreAndFiresWithdraw(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var withdrawFired bool
	var withdrawnCompressedID [8]byte
	var withdrawnNodeID datatype.NodeID

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:          versiontest.Profile(),
		Store:            fs,
		FailSafe:         armedFailSafe(0),
		SupportedFabrics: 5,
		OnFabricWithdraw: func(_ context.Context, compressedID [8]byte, nodeID datatype.NodeID) {
			withdrawFired = true
			withdrawnCompressedID = compressedID
			withdrawnNodeID = nodeID
		},
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	_, rootPriv, fabricIndex := commissionTestFabric(ctx, t, oc)

	fabBefore, err := fs.GetFabric(ctx, fabricIndex)
	if err != nil {
		t.Fatalf("GetFabric before UpdateNOC: %v", err)
	}

	const newNodeID = testDefaultNodeID + 1
	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, newNodeID)

	resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
	if err != nil {
		t.Fatalf("UpdateNOC: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("UpdateNOC StatusCode = %d (%s), want OK", nr.StatusCode, nr.DebugText)
	}

	fabAfter, err := fs.GetFabric(ctx, fabricIndex)
	if err != nil {
		t.Fatalf("GetFabric after UpdateNOC: %v", err)
	}
	if fabAfter.NodeID != newNodeID {
		t.Errorf("fabric NodeID after UpdateNOC = 0x%016X, want 0x%016X", fabAfter.NodeID, newNodeID)
	}
	// Everything else on the fabric row must be untouched by the NodeID
	// update.
	if fabAfter.FabricID != fabBefore.FabricID {
		t.Errorf("fabric FabricID changed: got 0x%016X, want unchanged 0x%016X", fabAfter.FabricID, fabBefore.FabricID)
	}
	if fabAfter.CompressedID != fabBefore.CompressedID {
		t.Errorf("fabric CompressedID changed: got %x, want unchanged %x", fabAfter.CompressedID, fabBefore.CompressedID)
	}

	if !withdrawFired {
		t.Fatal("OnFabricWithdraw did not fire after a NodeID-changing UpdateNOC")
	}
	if withdrawnNodeID != fabBefore.NodeID {
		t.Errorf("OnFabricWithdraw nodeID = 0x%016X, want the OLD nodeID 0x%016X", withdrawnNodeID, fabBefore.NodeID)
	}
	if withdrawnCompressedID != fabBefore.CompressedID {
		t.Errorf("OnFabricWithdraw compressedID = %x, want %x", withdrawnCompressedID, fabBefore.CompressedID)
	}
}

// TestRemoveFabric_WithdrawsTheRemovedFabricOnly verifies that
// RemoveFabric fires onFabricWithdraw once, with the removed fabric's
// (CompressedID, NodeID). Mirrors matter.js
// DeviceAdvertiser.ts:116-118 at 2fc8945be (fabrics.events.deleting →
// Advertisement.cancelAll of that fabric's operational advertisements;
// no reannounce of the remaining set).
func TestRemoveFabric_WithdrawsTheRemovedFabricOnly(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var order []string
	var withdrawnCompressedID [8]byte
	var withdrawnNodeID datatype.NodeID

	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{
		Version:          versiontest.Profile(),
		Store:            fs,
		FailSafe:         armedFailSafe(0),
		SupportedFabrics: 5,
		OnFabricWithdraw: func(_ context.Context, compressedID [8]byte, nodeID datatype.NodeID) {
			order = append(order, "withdraw")
			withdrawnCompressedID = compressedID
			withdrawnNodeID = nodeID
		},
	})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}

	_, _, fabricIndex := commissionTestFabric(ctx, t, oc)

	fabBefore, err := fs.GetFabric(ctx, fabricIndex)
	if err != nil {
		t.Fatalf("GetFabric before RemoveFabric: %v", err)
	}

	resp, err := oc.MatterInvoke(ctx, 0x0A, opcredsdef.RemoveFabricRequest{FabricIndex: fabricIndex})
	if err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
	nr := nocAnswer(resp)
	if nr.StatusCode != opcredsdef.NodeOperationalCertStatusOk {
		t.Fatalf("RemoveFabric StatusCode = %d, want OK", nr.StatusCode)
	}

	if len(order) != 1 || order[0] != "withdraw" {
		t.Fatalf("hooks fired = %v, want exactly one withdraw", order)
	}
	if withdrawnNodeID != fabBefore.NodeID {
		t.Errorf("OnFabricWithdraw nodeID = 0x%016X, want 0x%016X", withdrawnNodeID, fabBefore.NodeID)
	}
	if withdrawnCompressedID != fabBefore.CompressedID {
		t.Errorf("OnFabricWithdraw compressedID = %x, want %x", withdrawnCompressedID, fabBefore.CompressedID)
	}
}

// TestAddNOC_SecondInSameFailSafeIsConstraintError pins matter.js
// OperationalCredentialsServer.addNoc / updateNoc: once AddNOC succeeded
// in a fail-safe context, a further AddNOC or UpdateNOC in it fails with
// the IM status ConstraintError: updateNoc's first check
// (OperationalCredentialsServer.ts:324-329 at 2fc8945be), addNoc's first
// after the AdminVendorId (:218-232). TC-OPCREDS-3.1 step 25.
func TestAddNOC_SecondInSameFailSafeIsConstraintError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatalf("NewOperationalCredentials: %v", err)
	}
	_, _, fabricIndex := commissionTestFabric(ctx, t, oc)
	// The AddNOC re-stamped the window onto its fabric
	// (FailSafeControl.SetCurrentFabric in a wired node).
	oc.ReplaceFailSafeForTest(armedFailSafe(fabricIndex))

	assertConstraint := func(name string, cmd datatype.CommandID, req any) {
		t.Helper()
		_, err := oc.MatterInvoke(contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true}), cmd, req)
		var sc interface{ MatterStatusCode() contract.Status }
		if !errors.As(err, &sc) || sc.MatterStatusCode() != contract.StatusConstraintError {
			t.Fatalf("%s after AddNOC: %v, want ConstraintError", name, err)
		}
	}
	assertConstraint("AddNOC", 0x06, opcredsdef.AddNocRequest{IpkValue: make([]byte, 16), CaseAdminSubject: 0xABCD, AdminVendorId: 0x1234})
	assertConstraint("UpdateNOC", 0x07, opcredsdef.UpdateNocRequest{NocValue: []byte{1}})
}

// TestUpdateNOC_RevertedOnFailSafeExpiry pins matter.js FailsafeContext
// rollback of an updated fabric: an UpdateNOC whose fail-safe expires
// (or is disarmed) without CommissioningComplete leaves the original NOC,
// key and node id in force, and the host is told to follow
// (TC-OPCREDS-3.5 step 10). After CommissioningComplete the update stays.
func TestUpdateNOC_RevertedOnFailSafeExpiry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := newFakeStore()
	updated := 0
	oc, err := core.NewOperationalCredentials(core.OpcredsConfig{Version: versiontest.Profile(), Store: fs, SupportedFabrics: 5, FailSafe: armedFailSafe(0)})
	if err != nil {
		t.Fatal(err)
	}
	oc.OnFabricUpdated(func(context.Context, datatype.FabricIndex) { updated++ })
	_, rootPriv, fabricIndex := commissionTestFabric(ctx, t, oc)
	before, _ := fs.GetIdentity(ctx, fabricIndex)
	fabBefore, _ := fs.GetFabric(ctx, fabricIndex)

	fabCtx := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabricIndex, FabricFiltered: true})
	update := func(nodeID datatype.NodeID) {
		t.Helper()
		nocRaw := mintUpdateNOC(fabCtx, t, oc, rootPriv, testDefaultFabricID, nodeID)
		resp, err := oc.MatterInvoke(fabCtx, 0x07, opcredsdef.UpdateNocRequest{NocValue: nocRaw})
		if err != nil || nocAnswer(resp).StatusCode != opcredsdef.NodeOperationalCertStatusOk {
			t.Fatalf("UpdateNOC: %v %+v", err, resp)
		}
	}
	changes := 0
	unsub := oc.OnMatterValueChanged(func(_ context.Context) { changes++ })
	defer unsub()
	update(testDefaultNodeID + 7)
	// A statement set under the pending update goes with it (TC-OPCREDS-3.8).
	if _, err := oc.MatterInvoke(fabCtx, 0x0C, opcredsdef.SetVidVerificationStatementRequest{VidVerificationStatement: new(bytes.Repeat([]byte{7}, 85))}); err != nil {
		t.Fatalf("SetVIDVerificationStatement: %v", err)
	}
	oc.OnFailSafeExpiry(ctx, fabricIndex)
	if v, _ := oc.MatterRead(fabCtx, 0x0001); v.([]opcredsdef.FabricDescriptorStruct)[0].VidVerificationStatement != nil {
		t.Error("a statement set under the expired update survived it")
	}
	if changes != 1 {
		t.Errorf("the revert reported %d changes, want 1", changes)
	}
	after, _ := fs.GetIdentity(ctx, fabricIndex)
	fabAfter, _ := fs.GetFabric(ctx, fabricIndex)
	if !bytes.Equal(after.NOC, before.NOC) || !bytes.Equal(after.PrivateKey, before.PrivateKey) || fabAfter.NodeID != fabBefore.NodeID {
		t.Fatal("the expired fail-safe left the updated NOC in force")
	}
	if updated != 2 {
		t.Fatalf("onFabricUpdated ran %d times, want 2 (update and revert)", updated)
	}

	update(testDefaultNodeID + 8)
	commitForTest(t, oc) // CommissioningComplete
	oc.OnFailSafeExpiry(ctx, fabricIndex)
	if f, _ := fs.GetFabric(ctx, fabricIndex); f.NodeID != testDefaultNodeID+8 {
		t.Fatalf("a committed UpdateNOC was reverted (node 0x%X)", f.NodeID)
	}
}
