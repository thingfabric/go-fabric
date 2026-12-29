// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// JCMCommissionee: a port of connectedhomeip
// src/app/clusters/joint-fabric-administrator-server/tests/TestJCMCommissionee.cpp
// at 043d5633, by meaning (its case of the root key's length is in
// jcm_attempt_chip_test.go). Its fixture that records the stages is
// the whole run over a recordingReach, the one that runs a single stage a call
// of the step; its cases of a commissionee freed under a read in flight are
// the end of the verification's context, which the fail-safe brings.
package jointfabric

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// resultOf is the result of one step.
func resultOf(t *testing.T, do func(context.Context) (jcm.Result, error)) jcm.Result {
	t.Helper()
	r, _ := do(t.Context())
	return r
}

// TestNextStageFollowsExpectedOrder and TestSuccessfulProgressionAdvancesAllStages
// (TestJCMCommissionee.cpp:387-457) are TestCommissioneeStageOrder, and
// TestRun of client/jcm for the order of any steps.

// TestErrorDuringStagePropagatesToCompletion is TestJCMCommissionee.cpp:459-484.
func TestErrorDuringStagePropagatesToCompletion(t *testing.T) {
	fx := newExitFixture(t)
	fx.endpoint = jcm.InvalidEndpointID
	fx.attach()
	if r := fx.a.newCommissionee(fx.fabric, fx.endpoint).run(t.Context()); r != jcm.InvalidAdministratorEndpointID || len(fx.reach.calls) != 0 {
		t.Fatalf("result %s after the calls %v", r, fx.reach.calls)
	}
}

// TestStoreEndpointIdSuccess is TestJCMCommissionee.cpp:486-509.
func TestStoreEndpointIdSuccess(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	if r := resultOf(t, fx.a.newCommissionee(3, 55).storeEndpointID); r != jcm.Success {
		t.Fatalf("result %s", r)
	}
	if got := fx.a.PeerAdministratorEndpoint(); got != 55 {
		t.Fatalf("peer endpoint %d", got)
	}
}

// TestStoreEndpointIdError is TestJCMCommissionee.cpp:511-534.
func TestStoreEndpointIdError(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	_ = resultOf(t, fx.a.newCommissionee(3, 55).storeEndpointID)
	if r := resultOf(t, fx.a.newCommissionee(3, jcm.InvalidEndpointID).storeEndpointID); r != jcm.InvalidAdministratorEndpointID {
		t.Fatalf("result %s", r)
	}
	if got := fx.a.PeerAdministratorEndpoint(); got != 55 {
		t.Fatalf("peer endpoint %d, want it kept", got)
	}
}

// TestReadCommissionerAdminFabricIndexSuccess is TestJCMCommissionee.cpp:536-550.
func TestReadCommissionerAdminFabricIndexSuccess(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	fx.a.reach = &fakeReach{f: fx.f, adminIndex: 1}
	c := fx.a.newCommissionee(3, 77)
	if r := resultOf(t, c.readCommissionerAdminFabricIndex); r != jcm.Success || c.info.AdminFabricIndex != 1 {
		t.Fatalf("result %s, index %d", r, c.info.AdminFabricIndex)
	}
	// A failed read and a null index are ReadAdminAttributeFailed, index 0
	// InvalidAdministratorFabricIndex.
	for _, r := range []*fakeReach{{f: fx.f, readErr: errors.New("read")}, {f: fx.f, null: true}} {
		fx.a.reach = r
		if got := resultOf(t, fx.a.newCommissionee(3, 77).readCommissionerAdminFabricIndex); got != jcm.ReadAdminAttributeFailed {
			t.Errorf("result %s", got)
		}
	}
	fx.a.reach = &fakeReach{f: fx.f, adminIndex: 0}
	if got := resultOf(t, fx.a.newCommissionee(3, 77).readCommissionerAdminFabricIndex); got != jcm.InvalidAdministratorFabricIndex {
		t.Errorf("index 0: %s", got)
	}
}

// TestReadAdminFabricsPopulatesCommissionerInfo is TestJCMCommissionee.cpp:552-583.
func TestReadAdminFabricsPopulatesCommissionerInfo(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	c := fx.a.newCommissionee(3, 78)
	c.info.AdminFabricIndex = 3
	if err := c.readAdminFabrics(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c.info.AdminFabricID != fx.f.fabricID || c.info.AdminVendorID != fx.f.vendorID || !bytes.Equal(c.info.RootPublicKey, fx.f.rootPub) {
		t.Fatalf("info %+v", c.info)
	}
	c.info.AdminFabricIndex = 9
	if err := c.readAdminFabrics(t.Context()); !errors.Is(err, errCommissionerInfo) {
		t.Fatalf("another index: %v", err)
	}
}

// TestReadAdminCertsPopulatesCommissionerRcac is TestJCMCommissionee.cpp:615-642.
func TestReadAdminCertsPopulatesCommissionerRcac(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	c := fx.a.newCommissionee(3, 79)
	c.info.RootPublicKey = fx.f.rootPub
	if err := c.readAdminCerts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c.info.AdminRCAC, fx.f.rcac) {
		t.Fatal("RCAC not taken")
	}
	c.info.RootPublicKey = newJFFabric(t, 1).rootPub
	if err := c.readAdminCerts(t.Context()); !errors.Is(err, errCommissionerInfo) {
		t.Fatalf("another root: %v", err)
	}
}

// TestReadAdminNOCsPopulatesCommissionerCerts is TestJCMCommissionee.cpp:644-676.
func TestReadAdminNOCsPopulatesCommissionerCerts(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	c := fx.a.newCommissionee(3, 80)
	c.info.AdminFabricIndex = 3
	if err := c.readAdminNOCs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(c.info.AdminNOC, fx.f.noc) || !bytes.Equal(c.info.AdminICAC, fx.f.icac) {
		t.Fatal("NOC and ICAC not taken")
	}
}

// TestValidateAdministratorIdsMatch is TestJCMCommissionee.cpp:678-717.
func TestValidateAdministratorIdsMatch(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	c := fx.a.newCommissionee(3, 92)
	const fabricID = 0x0123456789ABCDEF
	key := make([]byte, 65)
	key[0] = 0x04
	for i := 1; i < 65; i++ {
		key[i] = byte(i)
	}
	c.info.AdminFabricID, c.info.RootPublicKey = fabricID, key
	if r := c.validateAdministratorIDsMatch(fabricID, key); r != jcm.Success {
		t.Errorf("matching: %s", r)
	}
	other := slices.Clone(key)
	other[64] ^= 0xFF
	if r := c.validateAdministratorIDsMatch(fabricID, other); r != jcm.AdministratorIDMismatched {
		t.Errorf("other key: %s", r)
	}
	if r := c.validateAdministratorIDsMatch(0xFEDCBA9876543210, key); r != jcm.AdministratorIDMismatched {
		t.Errorf("other fabric: %s", r)
	}
	c.info.RootPublicKey = key[:64]
	if r := c.validateAdministratorIDsMatch(fabricID, key); r != jcm.InternalError {
		t.Errorf("short key: %s", r)
	}
}

// TestPerformVendorIdVerificationCompletesOnceOnReadFailure is
// TestJCMCommissionee.cpp:761-778: a failed read of the commissioner ends the
// verification with VendorIDVerificationFailed, and nothing after it runs.
func TestPerformVendorIdVerificationCompletesOnceOnReadFailure(t *testing.T) {
	fx := newExitFixture(t)
	fx.reach.fabricsErr = errors.New("read")
	fx.attach()
	r := fx.a.newCommissionee(fx.fabric, fx.endpoint).run(t.Context())
	if want := []string{"AdministratorFabricIndex", "Fabrics"}; r != jcm.VendorIDVerificationFailed || !slices.Equal(fx.reach.calls, want) {
		t.Fatalf("result %s after the calls %v, want %v", r, fx.reach.calls, want)
	}
}

// TestPerformVendorIdVerificationDoesNotUseFreedCommissioneeOnReadFailure
// is TestJCMCommissionee.cpp:784-801: after the failure nothing of the
// verification runs on; the commissioner is not asked to sign.
func TestPerformVendorIdVerificationDoesNotUseFreedCommissioneeOnReadFailure(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	reach := &fakeReach{f: fx.f, adminIndex: 3, fabricsErr: errors.New("read")}
	fx.a.reach = reach
	if r := resultOf(t, fx.a.newCommissionee(3, 41).performVendorIDVerification); r != jcm.VendorIDVerificationFailed || reach.signs != 0 {
		t.Fatalf("result %s, signs %d", r, reach.signs)
	}
}

// TestFailSafeAsyncReadUseAfterFree is TestJCMCommissionee.cpp:845-873: the
// fail-safe ends an announcement whose read is in flight; the late answer
// completes nothing and the fabric's VID stays unverified.
func TestFailSafeAsyncReadUseAfterFree(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	reach := &fakeReach{f: fx.f, adminIndex: 3, block: true, waiting: make(chan struct{})}
	fx.a.reach = reach
	done := make(chan error, 1)
	go func() {
		_, err := fx.a.MatterInvoke(caseCtx(context.Background(), 3), AdministratorCmdAnnounce, announce(1))
		done <- err
	}()
	<-reach.waiting
	fx.a.OnFailSafeExpired(t.Context(), 3)
	if err := <-done; statusOf(err) != 0x01 {
		t.Fatalf("announce = %v, want FAILURE", err)
	}
	if fx.a.VIDVerifiedFabric() != 0 {
		t.Fatal("the cancelled verification marked the VID verified")
	}
}
