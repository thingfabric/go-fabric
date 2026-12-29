// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// The Basic feature (BC): served only behind the switch of
// core.AdministratorCommissioningConfig. matter.js serves it only through
// AdministratorCommissioningServer.with("Basic")
// (AdministratorCommissioningServer.ts:59-61 at 2fc8945be). With it,
// OpenBasicCommissioningWindow (:115-127) opens the controller's window as
// a basic one with the command's timeout and the admin fabric, and without
// a PAKE verifier (DeviceCommissioner.allowBasicCommissioning builds the
// PASE server from the node's own passcode, DeviceCommissioner.ts:129-136).

func newBasicAdmComm() *core.AdministratorCommissioning {
	return core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{Version: versiontest.Profile(), BasicCommissioning: true, FailSafeArmed: neverArmed})
}

func TestAdmComm_Basic_FeatureMapAdvertisesBC(t *testing.T) {
	t.Parallel()
	got, ok := newBasicAdmComm().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok || got != uint32(admdef.FeatureBasic) {
		t.Fatalf("FeatureMap = %v, %v; want %d (BC)", got, ok, uint32(admdef.FeatureBasic))
	}
	got, ok = newAdmComm().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok || got != uint32(0) {
		t.Fatalf("FeatureMap without the feature = %v, %v; want 0", got, ok)
	}
	if !newBasicAdmComm().BasicCommissioning() || newAdmComm().BasicCommissioning() {
		t.Fatal("BasicCommissioning() does not report the configured feature")
	}
}

func TestAdmComm_Basic_OpenBasicWindow_ForwardsABasicWindow(t *testing.T) {
	t.Parallel()
	ac := newBasicAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)
	ac.SetVendorIDResolverForTest(func(context.Context, datatype.FabricIndex) datatype.VendorID { return 0xFFF1 })
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3, FabricFiltered: true})
	if _, err := ac.MatterInvoke(caseCtx, admCommCmdOpenBasicWindow, admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180}); err != nil {
		t.Fatalf("OpenBasicCommissioningWindow: %v", err)
	}
	got := ctrl.capturedParams
	if ctrl.openWindowCalls != 1 || got.Kind != core.WindowKindBasic || got.CommissioningTimeoutSeconds != 180 ||
		got.AdminFabricIndex != 3 || got.AdminVendorID != 0xFFF1 || len(got.PAKEPasscodeVerifier) != 0 {
		t.Fatalf("OpenWindow called %d times with %+v; want one basic window of 180 s for fabric 3, vendor 0xFFF1, no verifier", ctrl.openWindowCalls, got)
	}
}

func TestAdmComm_Basic_OpenBasicWindow_GatesLikeTheEnhancedCommand(t *testing.T) {
	t.Parallel()
	req := admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180}
	// Over PASE (no fabric): PAKEParameterError, as OpenCommissioningWindow answers.
	ac := newBasicAdmComm()
	ac.SetControllerForTest(&fakeWindowController{})
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdOpenBasicWindow, req); !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Errorf("over PASE: %v, want ErrAdmCommPakeParameter", err)
	}
	// An administrator's open enhanced window: Busy
	// (AdministratorCommissioningServerTest.ts:458-464 at 2fc8945be).
	ac = newBasicAdmComm()
	ac.SetControllerForTest(&fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusEnhancedWindowOpen, AdminFabricIndex: 2}})
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), admCommCmdOpenBasicWindow, req); !errors.Is(err, core.ErrAdmCommBusy) {
		t.Errorf("window open: %v, want ErrAdmCommBusy", err)
	}
	// An armed fail-safe: Busy.
	ac = newBasicAdmComm()
	ac.SetControllerForTest(&fakeWindowController{})
	ac.SetIsFailSafeArmedForTest(func() bool { return true })
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), admCommCmdOpenBasicWindow, req); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("fail-safe armed: %v, want the Busy failure", err)
	}
	// No controller: Busy.
	if _, err := newBasicAdmComm().MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), admCommCmdOpenBasicWindow, req); specserver.StatusOf(err) != contract.StatusFailure {
		t.Errorf("no controller: %v, want the Busy failure", err)
	}
	// Malformed fields: InvalidCommand.
	ac = newBasicAdmComm()
	ac.SetControllerForTest(&fakeWindowController{})
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), admCommCmdOpenBasicWindow, "not a request"); specserver.StatusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("malformed fields: %v, want InvalidCommand", err)
	}
	// Without the feature the command stays unsupported.
	if _, err := newAdmComm().MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}), admCommCmdOpenBasicWindow, req); specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("without BC: %v, want UnsupportedCommand", err)
	}
}
