// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// ---- attribute ID constants ----

const (
	admCommClusterID   datatype.ClusterID   = 0x003C
	admCommAttrWindow  datatype.AttributeID = 0x0000
	admCommAttrFabric  datatype.AttributeID = 0x0001
	admCommAttrVendor  datatype.AttributeID = 0x0002
	admCommAttrFeatMap datatype.AttributeID = 0xFFFC
	admCommAttrRev     datatype.AttributeID = 0xFFFD

	admCommCmdOpenWindow      datatype.CommandID = 0x00
	admCommCmdOpenBasicWindow datatype.CommandID = 0x01
	admCommCmdRevoke          datatype.CommandID = 0x02
)

// ---- fakeWindowController ----

type fakeWindowController struct {
	snapshot        core.WindowStatusSnapshot
	openWindowErr   error
	revokeErr       error
	capturedParams  core.OpenWindowParams
	openWindowCalls int
	revokeCalls     int
}

func (f *fakeWindowController) CurrentWindow(context.Context) core.WindowStatusSnapshot {
	return f.snapshot
}

func (f *fakeWindowController) OpenWindow(_ context.Context, params core.OpenWindowParams) error {
	f.openWindowCalls++
	f.capturedParams = params
	return f.openWindowErr
}

func (f *fakeWindowController) RevokeWindow(_ context.Context) error {
	f.revokeCalls++
	return f.revokeErr
}

// ---- helper ----

// neverArmed is the FailSafeArmed probe of a server whose fail-safe is
// never armed.
func neverArmed() bool { return false }

func newAdmComm() *core.AdministratorCommissioning {
	return core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
}

// ---- Tests ----

func TestAdmComm_ClusterID(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	if got := ac.MatterDescribe().ID; got != admCommClusterID {
		t.Errorf("description ID = 0x%04X, want 0x%04X", got, admCommClusterID)
	}
}

func TestAdmComm_Read_ClusterRevision_IsOne(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrRev)
	if !ok {
		t.Fatal("MatterRead(ClusterRevision) returned ok=false")
	}
	if rev, _ := v.(uint16); rev != 1 {
		t.Errorf("ClusterRevision = %v, want 1", v)
	}
}

func TestAdmComm_Read_FeatureMap_IsZero(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrFeatMap)
	if !ok {
		t.Fatal("MatterRead(FeatureMap) returned ok=false")
	}
	if fm, _ := v.(uint32); fm != 0 {
		t.Errorf("FeatureMap = 0x%04X, want 0x0000", fm)
	}
}

func TestAdmComm_Read_WindowStatus_NoController_ReturnsClosed(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrWindow)
	if !ok {
		t.Fatal("MatterRead(WindowStatus) returned ok=false")
	}
	if status, _ := v.(uint8); status != uint8(admdef.CommissioningWindowStatusWindowNotOpen) {
		t.Errorf("WindowStatus (no controller) = %v, want %v (Closed)", v, uint8(admdef.CommissioningWindowStatusWindowNotOpen))
	}
}

func TestAdmComm_Read_AdminFabricIndex_NoController_ReturnsNull(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrFabric)
	if !ok {
		t.Fatal("MatterRead(AdminFabricIndex) returned ok=false")
	}
	if v != nil {
		t.Errorf("AdminFabricIndex (no controller) = %v, want nil (NULL)", v)
	}
}

func TestAdmComm_Read_AdminVendorID_NoController_ReturnsNull(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrVendor)
	if !ok {
		t.Fatal("MatterRead(AdminVendorID) returned ok=false")
	}
	if v != nil {
		t.Errorf("AdminVendorID (no controller) = %v, want nil (NULL)", v)
	}
}

func TestAdmComm_Read_UnknownAttr_ReturnsFalse(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	_, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xDEAD)
	if ok {
		t.Error("MatterRead(unknown) returned ok=true, want false")
	}
}

func TestAdmComm_Read_WindowStatus_WithController_Enhanced(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{
		snapshot: core.WindowStatusSnapshot{
			Status:            admdef.CommissioningWindowStatusEnhancedWindowOpen,
			AdminFabricIsNull: true,
			AdminVendorIsNull: true,
		},
	}
	ac.SetControllerForTest(ctrl)

	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrWindow)
	if !ok {
		t.Fatal("MatterRead(WindowStatus) returned ok=false")
	}
	if status, _ := v.(uint8); status != uint8(admdef.CommissioningWindowStatusEnhancedWindowOpen) {
		t.Errorf("WindowStatus = %v, want %v (Enhanced)", v, uint8(admdef.CommissioningWindowStatusEnhancedWindowOpen))
	}
}

func TestAdmComm_Read_AdminFabricIndex_NotNull_ReturnsFabricIndex(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{
		snapshot: core.WindowStatusSnapshot{
			Status:            admdef.CommissioningWindowStatusEnhancedWindowOpen,
			AdminFabricIndex:  7,
			AdminFabricIsNull: false,
			AdminVendorIsNull: true,
		},
	}
	ac.SetControllerForTest(ctrl)

	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrFabric)
	if !ok {
		t.Fatal("MatterRead(AdminFabricIndex) returned ok=false")
	}
	if idx, _ := v.(datatype.FabricIndex); idx != 7 {
		t.Errorf("AdminFabricIndex = %v, want 7", v)
	}
}

func TestAdmComm_Read_AdminVendorID_NotNull_ReturnsVendorID(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{
		snapshot: core.WindowStatusSnapshot{
			Status:            admdef.CommissioningWindowStatusEnhancedWindowOpen,
			AdminFabricIsNull: true,
			AdminVendorID:     0x1234,
			AdminVendorIsNull: false,
		},
	}
	ac.SetControllerForTest(ctrl)

	v, ok := ac.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommAttrVendor)
	if !ok {
		t.Fatal("MatterRead(AdminVendorID) returned ok=false")
	}
	if vid, _ := v.(datatype.VendorID); vid != 0x1234 {
		t.Errorf("AdminVendorID = 0x%04X, want 0x1234", vid)
	}
}

func TestAdmComm_Write_ReturnsErrorForEveryAttr(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	// The three served attributes are read-only, and so are FeatureMap and
	// ClusterRevision: a global is UNSUPPORTED_WRITE, as on the wire.
	for attrID, want := range map[uint32]contract.Status{
		uint32(admCommAttrWindow): contract.StatusUnsupportedWrite, uint32(admCommAttrFabric): contract.StatusUnsupportedWrite,
		uint32(admCommAttrVendor):  contract.StatusUnsupportedWrite,
		uint32(admCommAttrFeatMap): contract.StatusUnsupportedWrite, uint32(admCommAttrRev): contract.StatusUnsupportedWrite,
	} {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			_, err := ac.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID), uint8(0))
			if specserver.StatusOf(err) != want {
				t.Errorf("MatterWrite(0x%04X): status %v (%v), want %v", attrID, specserver.StatusOf(err), err, want)
			}
		})
	}
}

func TestAdmComm_Invoke_OpenWindow_NoController_ReturnsBusy(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(ctx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if !errors.Is(err, core.ErrAdmCommBusy) {
		t.Errorf("MatterInvoke(OpenWindow, no controller): want ErrAdmCommBusy, got %v", err)
	}
}

func TestAdmComm_Invoke_OpenWindow_WithController_ForwardsParams(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	params := core.OpenWindowParams{
		CommissioningTimeoutSeconds: 600,
		Discriminator:               0xABC,
		// PAKE params per Matter §11.19.8.1.
		Iterations:           1000,
		Salt:                 make([]byte, 16),
		PAKEPasscodeVerifier: make([]byte, 97),
	}
	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, params)
	if err != nil {
		t.Errorf("MatterInvoke(OpenWindow) with controller: unexpected error: %v", err)
	}
	if ctrl.openWindowCalls != 1 {
		t.Errorf("OpenWindow call count = %d, want 1", ctrl.openWindowCalls)
	}
	// Compare the scalar fields forwarded by the cluster (slices are not
	// comparable with ==, but the cluster passes them through verbatim).
	got := ctrl.capturedParams
	if got.CommissioningTimeoutSeconds != params.CommissioningTimeoutSeconds ||
		got.Discriminator != params.Discriminator {
		t.Errorf("captured params = %+v, want %+v", got, params)
	}
}

func TestAdmComm_Invoke_OpenWindow_WithController_PropagatesError(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	sentinelErr := errors.New("test controller error")
	ctrl := &fakeWindowController{openWindowErr: sentinelErr}
	ac.SetControllerForTest(ctrl)

	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if !errors.Is(err, sentinelErr) {
		t.Errorf("MatterInvoke(OpenWindow) error = %v, want sentinel %v", err, sentinelErr)
	}
}

func TestAdmComm_Invoke_OpenBasicWindow_ReturnsUnsupported(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdOpenBasicWindow, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("MatterInvoke(OpenBasicCommissioningWindow) without BC: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

func TestAdmComm_Invoke_RevokeCommissioning_NoController_ReturnsBusy(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdRevoke, nil)
	if !errors.Is(err, core.ErrAdmCommBusy) {
		t.Errorf("MatterInvoke(RevokeCommissioning, no controller): want ErrAdmCommBusy, got %v", err)
	}
}

func TestAdmComm_Invoke_RevokeCommissioning_WithController_ForwardsCall(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	// fakeWindowController defaults to CommissioningWindowStatusWindowNotOpen, so the wire
	// handler forwards to the controller for the unconditional PASE-close
	// (Matter §11.19.8.3 Step 1) and then surfaces ErrAdmCommWindowNotOpen
	// (Step 2). The Forwards-Call invariant is the call
	// count — the WindowNotOpen error is the Step-2 spec path.
	_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdRevoke, nil)
	if err != nil && !errors.Is(err, core.ErrAdmCommWindowNotOpen) {
		t.Errorf("MatterInvoke(RevokeCommissioning) with controller: unexpected error: %v", err)
	}
	if ctrl.revokeCalls != 1 {
		t.Errorf("RevokeWindow call count = %d, want 1", ctrl.revokeCalls)
	}
}

func TestAdmComm_Invoke_UnknownCommand_ReturnsUnsupported(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFF, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
		t.Errorf("MatterInvoke(unknown cmdID): status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
	}
}

// TestAdmComm_Invoke_OpenWindow_StampsAdminFabricIndexFromContext locks the
// matter.js parity: AdministratorCommissioningServer.ts:203 at effbe2151 sets
// `this.state.adminFabricIndex = adminFabric.fabricIndex` on every
// OpenCommissioningWindow invoke. go-fabric mirrors that by reading the
// IM dispatcher's FabricFilterFromContext.
func TestAdmComm_Invoke_OpenWindow_StampsAdminFabricIndexFromContext(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 7, FabricFiltered: true})
	_, err := ac.MatterInvoke(ctx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if err != nil {
		t.Fatalf("MatterInvoke(OpenWindow): %v", err)
	}
	if got := ctrl.capturedParams.AdminFabricIndex; got != 7 {
		t.Errorf("AdminFabricIndex = %d, want 7 (from FabricFilterFromContext)", got)
	}
}

// TestAdmComm_Invoke_OpenWindow_ResolvesAdminVendorIDFromFabricStore locks
// the contract: when a Multi-Admin OpenCommissioningWindow arrives over
// CASE (fabricIndex != 0) and the daemon wired a VendorIDResolver, the
// cluster server populates AdminVendorID from the resolver before forwarding
// to the controller. Mirrors matter.js
// AdministratorCommissioningServer.ts:204 at effbe2151 (`adminFabric.rootVendorId`).
func TestAdmComm_Invoke_OpenWindow_ResolvesAdminVendorIDFromFabricStore(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	var resolverCalls int
	var resolverFabric uint8
	ac.SetVendorIDResolverForTest(func(_ context.Context, fabricIndex datatype.FabricIndex) datatype.VendorID {
		resolverCalls++
		resolverFabric = uint8(fabricIndex)
		return 0x1349 // matter.js test vendor
	})

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 4, FabricFiltered: true})
	_, err := ac.MatterInvoke(ctx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if err != nil {
		t.Fatalf("MatterInvoke(OpenWindow): %v", err)
	}
	if resolverCalls != 1 {
		t.Errorf("resolver call count = %d, want 1", resolverCalls)
	}
	if resolverFabric != 4 {
		t.Errorf("resolver fabricIndex = %d, want 4", resolverFabric)
	}
	if got := ctrl.capturedParams.AdminVendorID; got != 0x1349 {
		t.Errorf("AdminVendorID = 0x%04X, want 0x1349 (resolved)", got)
	}
}

// TestAdmComm_Invoke_OpenWindow_PASEReturnsErrBusy guards that
// OpenCommissioningWindow is rejected when called over a PASE session
// (fabricIndex == 0). Multi-Admin commissioning windows may only be opened
// over a CASE session per chip AdministratorCommissioningCluster.cpp
// VerifyOrExit(session.IsSecureSession(), ...).
func TestAdmComm_Invoke_OpenWindow_PASEReturnsPakeParameterError(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	var resolverCalls int
	ac.SetVendorIDResolverForTest(func(_ context.Context, _ datatype.FabricIndex) datatype.VendorID {
		resolverCalls++
		return 0xBEEF
	})

	// No WithFabricFilter wrapping → FabricFilterFromContext returns fabricIndex == 0 (PASE).
	// The cluster must reject the command with ErrAdmCommPakeParameter
	// (matter.js AdministratorCommissioningServer.ts:167-180 at effbe2151).
	_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Errorf("MatterInvoke(OpenWindow, PASE): want ErrAdmCommPakeParameter, got %v", err)
	}
	// Resolver must not be called when the request was rejected before vendor lookup.
	if resolverCalls != 0 {
		t.Errorf("resolver call count = %d, want 0 (rejected before resolver reached)", resolverCalls)
	}
}

// TestAdmComm_Invoke_OpenWindow_CallerProvidedVendorIDWins guards the
// explicit-caller path: when the controller-side caller pre-populates
// AdminVendorID (test scenario, or alternative wiring), the resolver does
// not overwrite it. This keeps the resolver strictly opt-in.
func TestAdmComm_Invoke_OpenWindow_CallerProvidedVendorIDWins(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)

	ac.SetVendorIDResolverForTest(func(_ context.Context, _ datatype.FabricIndex) datatype.VendorID {
		return 0x1349
	})

	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 4, FabricFiltered: true})
	_, err := ac.MatterInvoke(ctx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
		AdminVendorID:               0xABCD,
	})
	if err != nil {
		t.Fatalf("MatterInvoke(OpenWindow): %v", err)
	}
	if got := ctrl.capturedParams.AdminVendorID; got != 0xABCD {
		t.Errorf("AdminVendorID = 0x%04X, want 0xABCD (caller-provided wins)", got)
	}
}

// TestAdmComm_PakeParameterError_ClusterStatus locks the matter.js element
// definition: administrator-commissioning.element.ts:61 assigns id 0x3 to
// PakeParameterError. The wire ClusterStatus byte must be 0x03.
func TestAdmComm_PakeParameterError_ClusterStatus(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	ctrl := &fakeWindowController{
		openWindowErr: core.ErrAdmCommPakeParameter,
	}
	ac.SetControllerForTest(ctrl)

	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, core.OpenWindowParams{
		CommissioningTimeoutSeconds: 300,
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
		PAKEPasscodeVerifier:        make([]byte, 97),
	})
	if err == nil {
		t.Fatal("expected error from PAKE controller, got nil")
	}
	cse, ok := errors.AsType[im.MatterClusterStatusError](err)
	if !ok {
		t.Fatalf("error %T does not implement MatterClusterStatus(); want 0x03", err)
	}
	if got, _ := cse.MatterClusterStatus(); got != 0x03 {
		t.Errorf("MatterClusterStatus() = 0x%02X, want 0x03 (PakeParameterError)", got)
	}
}

func TestAdmComm_Reportable_ContainsRequiredAttributes(t *testing.T) {
	t.Parallel()
	ac := newAdmComm()
	reportable := ac.MatterDescribe().Reportable

	want := []uint32{uint32(admCommAttrWindow), uint32(admCommAttrFabric), uint32(admCommAttrVendor)}
	for _, id := range want {
		found := slices.Contains(reportable, datatype.AttributeID(id))
		if !found {
			t.Errorf("description Reportable = %v; missing attr 0x%04X", reportable, id)
		}
	}
}

// TestAdmComm_FabricCounter_SetsIsUncommissioned verifies that when a
// FabricCounter returning 0 is wired, OpenCommissioningWindow sets
// IsUncommissioned=true on the params, enabling the 48-h timeout window.
func TestAdmComm_FabricCounter_SetsIsUncommissioned(t *testing.T) {
	t.Parallel()

	ctrl := &fakeWindowController{}
	ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
	ac.SetControllerForTest(ctrl)
	// Wire a FabricCounter that returns 0 (no fabrics yet — uncommissioned).
	ac.SetFabricCounterForTest(func(_ context.Context) (int, error) { return 0, nil })

	params := core.OpenWindowParams{
		CommissioningTimeoutSeconds: 180,
		PAKEPasscodeVerifier:        make([]byte, 97),
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
	}
	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(caseCtx, 0x00, params)
	if err != nil {
		t.Fatalf("MatterInvoke OpenCommissioningWindow: %v", err)
	}
	if !ctrl.capturedParams.IsUncommissioned {
		t.Error("IsUncommissioned = false but FabricCount == 0; expected true")
	}
}

// TestAdmComm_FabricCounter_CommissionedBridgeUses900sLimit verifies that
// when FabricCounter returns > 0, IsUncommissioned is not set, so the
// standard 900-s cap applies.
func TestAdmComm_FabricCounter_CommissionedBridgeUses900sLimit(t *testing.T) {
	t.Parallel()

	ctrl := &fakeWindowController{}
	ac := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
	ac.SetControllerForTest(ctrl)
	// Wire a FabricCounter that returns 1 (bridge already commissioned).
	ac.SetFabricCounterForTest(func(_ context.Context) (int, error) { return 1, nil })

	params := core.OpenWindowParams{
		CommissioningTimeoutSeconds: 180,
		PAKEPasscodeVerifier:        make([]byte, 97),
		Iterations:                  1000,
		Salt:                        make([]byte, 16),
	}
	// OpenCommissioningWindow requires a CASE session (fabricIndex > 0).
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	_, err := ac.MatterInvoke(caseCtx, 0x00, params)
	if err != nil {
		t.Fatalf("MatterInvoke OpenCommissioningWindow: %v", err)
	}
	if ctrl.capturedParams.IsUncommissioned {
		t.Error("IsUncommissioned = true but FabricCount == 1; expected false")
	}
}

func TestAdmComm_MatterAttributes_NonEmpty(t *testing.T) {
	t.Parallel()
	ctrl := &fakeWindowController{}
	a := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
	a.SetControllerForTest(ctrl)
	attrs := a.MatterDescribe().Attributes
	if len(attrs) == 0 {
		t.Error("description Attributes: want non-empty")
	}
}

func TestAdmComm_MatterAcceptedCommands_NonEmpty(t *testing.T) {
	t.Parallel()
	a := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
	cmds := a.MatterDescribe().AcceptedCommands
	if len(cmds) == 0 {
		t.Error("description AcceptedCommands: want non-empty")
	}
}

func TestAdmComm_MatterGeneratedCommands_IsNilOrEmpty(t *testing.T) {
	t.Parallel()
	a := core.NewAdministratorCommissioningForTest(core.AdministratorCommissioningConfig{FailSafeArmed: neverArmed})
	cmds := a.MatterDescribe().GeneratedCommands
	// AdministratorCommissioning has no generated response commands.
	if len(cmds) != 0 {
		t.Errorf("description GeneratedCommands: want empty, got %v", cmds)
	}
}

// TestAdmComm_TypedErrors_Interface exercises the Error() and MatterStatusCode()
// methods on the three typed error sentinels exposed by the package.
func TestAdmComm_TypedErrors_Interface(t *testing.T) {
	t.Parallel()
	// ErrAdmCommBusy
	if core.ErrAdmCommBusy == nil {
		t.Fatal("ErrAdmCommBusy is nil")
	}
	if core.ErrAdmCommBusy.Error() == "" {
		t.Error("ErrAdmCommBusy.Error() is empty")
	}
	if core.ErrAdmCommBusy.MatterStatusCode() == 0 {
		t.Error("ErrAdmCommBusy.MatterStatusCode() is 0 — want non-zero status code")
	}

	// ErrAdmCommPakeParameter
	if core.ErrAdmCommPakeParameter == nil {
		t.Fatal("ErrAdmCommPakeParameter is nil")
	}
	if core.ErrAdmCommPakeParameter.Error() == "" {
		t.Error("ErrAdmCommPakeParameter.Error() is empty")
	}
	if core.ErrAdmCommPakeParameter.MatterStatusCode() == 0 {
		t.Error("ErrAdmCommPakeParameter.MatterStatusCode() is 0")
	}

	// ErrAdmCommWindowNotOpen
	if core.ErrAdmCommWindowNotOpen == nil {
		t.Fatal("ErrAdmCommWindowNotOpen is nil")
	}
	if core.ErrAdmCommWindowNotOpen.Error() == "" {
		t.Error("ErrAdmCommWindowNotOpen.Error() is empty")
	}
	if core.ErrAdmCommWindowNotOpen.MatterStatusCode() == 0 {
		t.Error("ErrAdmCommWindowNotOpen.MatterStatusCode() is 0")
	}
}

// TestAdmComm_Invoke_OpenWindow_BusyBeatsMalformedPAKE pins the check
// order of matter.js AdministratorCommissioningServer.ts:70-97 at
// effbe2151 (#4878): the Busy gates — an armed fail-safe, an
// administrator's open window — run before the PAKE parameters are
// looked at, so a request that is both malformed (bad verifier length)
// and busy surfaces Busy, not the PAKEParameterError; and a 13-bit
// discriminator, checked last, is INVALID_COMMAND (:92-97).
func TestAdmComm_Invoke_OpenWindow_BusyBeatsMalformedPAKE(t *testing.T) {
	t.Parallel()
	malformed := func() core.OpenWindowParams {
		return core.OpenWindowParams{
			CommissioningTimeoutSeconds: 300,
			Iterations:                  1000,
			Salt:                        make([]byte, 16),
			PAKEPasscodeVerifier:        make([]byte, 10), // wrong length
		}
	}
	// CASE session so the fabric check does not pre-empt anything.
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})

	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)
	ac.SetIsFailSafeArmedForTest(func() bool { return true })
	_, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, malformed())
	if !errors.Is(err, core.ErrAdmCommBusy) {
		t.Fatalf("MatterInvoke(OpenWindow, malformed+fail-safe armed): want ErrAdmCommBusy, got %v", err)
	}

	ac = newAdmComm()
	ctrl = &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusEnhancedWindowOpen, AdminFabricIndex: 2, AdminVendorID: 0xFFF1}}
	ac.SetControllerForTest(ctrl)
	_, err = ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, malformed())
	if !errors.Is(err, core.ErrAdmCommBusy) {
		t.Fatalf("MatterInvoke(OpenWindow, malformed+window open): want ErrAdmCommBusy, got %v", err)
	}
	if ctrl.openWindowCalls != 0 {
		t.Errorf("OpenWindow call count = %d, want 0 (rejected before controller dispatch)", ctrl.openWindowCalls)
	}

	ac = newAdmComm()
	ctrl = &fakeWindowController{}
	ac.SetControllerForTest(ctrl)
	_, err = ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, malformed())
	if !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Fatalf("MatterInvoke(OpenWindow, malformed, idle): want ErrAdmCommPakeParameter, got %v", err)
	}

	wide := malformed()
	wide.PAKEPasscodeVerifier = make([]byte, 97)
	wide.Discriminator = 0x1000
	_, err = ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, wide)
	if sce, ok := errors.AsType[im.StatusCodeError](err); !ok || sce.MatterStatusCode() != contract.StatusInvalidCommand {
		t.Fatalf("MatterInvoke(OpenWindow, discriminator 0x1000): want INVALID_COMMAND, got %v", err)
	}
	if ctrl.openWindowCalls != 0 {
		t.Errorf("OpenWindow call count = %d, want 0 (rejected before controller dispatch)", ctrl.openWindowCalls)
	}
	wide.Discriminator = 0xFFF
	if _, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, wide); err != nil {
		t.Fatalf("MatterInvoke(OpenWindow, discriminator 0xFFF): %v", err)
	}
}

// TestAdmComm_DataVersionFollowsTheWindow pins the content-derived
// DataVersion: stable while the window snapshot is unchanged (so a
// DataVersionFilter matches), advancing when the window opens, never the
// sentinel — with or without a controller.
func TestAdmComm_DataVersionFollowsTheWindow(t *testing.T) {
	t.Parallel()
	a := newAdmComm()
	if v := a.MatterDataVersion(); v <= 1 {
		t.Fatalf("DataVersion without a controller = %d, the sentinel", v)
	}
	ctl := &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusWindowNotOpen, AdminFabricIsNull: true, AdminVendorIsNull: true}}
	a.SetControllerForTest(ctl)
	v1 := a.MatterDataVersion()
	if v2 := a.MatterDataVersion(); v2 != v1 {
		t.Errorf("unchanged window moved the version %d → %d", v1, v2)
	}
	ctl.snapshot = core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusEnhancedWindowOpen, AdminFabricIndex: 1, AdminVendorID: 0xFFF1}
	if v3 := a.MatterDataVersion(); v3 == v1 {
		t.Error("an opened window kept the version")
	}
}

// TestAdmComm_OpenWindow_PinDB021da0Cases ports the remaining cases of
// matter.js AdministratorCommissioningServerTest.ts at effbe2151 that the
// command gates decide: the PAKE parameter bounds by value (:306-340 —
// verifier 96 and 98 bytes, iterations 999 and 100001, salt 15 and 33
// bytes refused, the valid boundary pairs accepted), a session without
// fabric that armed the fail-safe (:412-418, PAKEParameterError before
// Busy), no window opened on such a session and the next one accepted
// (:420-430), and Busy for an enhanced open over an administrator's basic
// window (:342-350).
func TestAdmComm_OpenWindow_PinDB021da0Cases(t *testing.T) {
	t.Parallel()
	caseCtx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true})
	params := func(verifier, salt int, iterations uint32) core.OpenWindowParams {
		return core.OpenWindowParams{
			CommissioningTimeoutSeconds: 300,
			Iterations:                  iterations,
			Salt:                        make([]byte, salt),
			PAKEPasscodeVerifier:        make([]byte, verifier),
		}
	}
	for _, tc := range []struct {
		name                string
		verifier, salt      int
		iterations          uint32
		wantPAKEParamStatus bool
	}{
		{"a verifier of 96 bytes", 96, 16, 1000, true},
		{"a verifier of 98 bytes", 98, 16, 1000, true},
		{"999 iterations", 97, 16, 999, true},
		{"100001 iterations", 97, 16, 100001, true},
		{"a salt of 15 bytes", 97, 15, 1000, true},
		{"a salt of 33 bytes", 97, 33, 1000, true},
		{"100000 iterations and a salt of 16 bytes", 97, 16, 100000, false},
		{"1000 iterations and a salt of 32 bytes", 97, 32, 1000, false},
	} {
		ac := newAdmComm()
		ctrl := &fakeWindowController{}
		ac.SetControllerForTest(ctrl)
		_, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, params(tc.verifier, tc.salt, tc.iterations))
		if tc.wantPAKEParamStatus {
			if !errors.Is(err, core.ErrAdmCommPakeParameter) {
				t.Errorf("%s: %v, want ErrAdmCommPakeParameter", tc.name, err)
			}
			if ctrl.openWindowCalls != 0 {
				t.Errorf("%s: the controller was reached", tc.name)
			}
		} else if err != nil || ctrl.openWindowCalls != 1 {
			t.Errorf("%s: %v (controller calls %d), want the window opened", tc.name, err, ctrl.openWindowCalls)
		}
	}

	// A session without fabric that armed the fail-safe: PAKEParameterError,
	// the fabric check before Busy.
	ac := newAdmComm()
	ctrl := &fakeWindowController{}
	ac.SetControllerForTest(ctrl)
	ac.SetIsFailSafeArmedForTest(func() bool { return true })
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdOpenWindow, params(97, 16, 1000)); !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Errorf("no fabric, fail-safe armed: %v, want ErrAdmCommPakeParameter", err)
	}

	// No window on a session without fabric; the next window is accepted.
	ac = newAdmComm()
	ctrl = &fakeWindowController{}
	ac.SetControllerForTest(ctrl)
	if _, err := ac.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), admCommCmdOpenWindow, params(97, 16, 1000)); !errors.Is(err, core.ErrAdmCommPakeParameter) {
		t.Errorf("no fabric: %v, want ErrAdmCommPakeParameter", err)
	}
	if ctrl.openWindowCalls != 0 {
		t.Errorf("no fabric: the controller was reached")
	}
	if _, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, params(97, 16, 1000)); err != nil || ctrl.openWindowCalls != 1 {
		t.Errorf("the next window: %v (controller calls %d), want it opened", err, ctrl.openWindowCalls)
	}

	// An enhanced open over an administrator's basic window: Busy.
	ac = newAdmComm()
	ctrl = &fakeWindowController{snapshot: core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusBasicWindowOpen, AdminFabricIndex: 2}}
	ac.SetControllerForTest(ctrl)
	if _, err := ac.MatterInvoke(caseCtx, admCommCmdOpenWindow, params(97, 16, 1000)); !errors.Is(err, core.ErrAdmCommBusy) {
		t.Errorf("over a basic window: %v, want ErrAdmCommBusy", err)
	}
}
