// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// JointFabricAdministrator rules: connectedhomeip has no unit test of the
// server file (joint-fabric-administrator-server.cpp at 043d5633); its
// Python cases TC_JFADMIN_1_2 and TC_JFADMIN_1_4 check some of its statuses.
package jointfabric

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/core"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// AdministratorCmdAnnounce is AnnounceJointFabricAdministrator's id.
const AdministratorCmdAnnounce = jfadef.CmdAnnounceJointFabricAdministrator

func announce(endpoint datatype.EndpointNumber) jfadef.AnnounceJointFabricAdministratorRequest {
	return jfadef.AnnounceJointFabricAdministratorRequest{EndpointId: endpoint}
}

func clusterCode(err error) (uint8, bool) {
	var cs im.MatterClusterStatusError
	if errors.As(err, &cs) {
		return cs.MatterClusterStatus()
	}
	return 0, false
}

func ojcw() jfadef.OpenJointCommissioningWindowRequest {
	return jfadef.OpenJointCommissioningWindowRequest{CommissioningTimeout: 180, PakePasscodeVerifier: make([]byte, 97), Discriminator: 3840, Iterations: 1000, Salt: make([]byte, 16)}
}

func setAdminIndex(t *testing.T, a *Administrator, idx datatype.FabricIndex) {
	t.Helper()
	if err := a.SetAttributes(context.Background(), specbase.Values{jfadef.AttrAdministratorFabricIndex: idx}); err != nil {
		t.Fatal(err)
	}
}

// TestOpenJointCommissioningWindowStatuses is HandleOJCW (joint-fabric-administrator-server.cpp:190-254).
func TestOpenJointCommissioningWindowStatuses(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	ctx := caseCtx(t.Context(), 3)
	call := func(ctx context.Context, req jfadef.OpenJointCommissioningWindowRequest) error {
		_, err := fx.a.MatterInvoke(ctx, jfadef.CmdOpenJointCommissioningWindow, req)
		return err
	}
	if code, ok := clusterCode(call(caseCtx(t.Context(), 9), ojcw())); !ok || code != uint8(jfadef.ICACCSRResponseStatusCodePakeParameterError) { // joint-fabric-administrator-server.cpp:214
		t.Errorf("unknown fabric: %d %v", code, ok)
	}
	if code, _ := clusterCode(call(ctx, ojcw())); code != uint8(jfadef.ICACCSRResponseStatusCodeInvalidAdministratorFabricIndex) { // joint-fabric-administrator-server.cpp:218-219
		t.Errorf("null AdministratorFabricIndex: %d", code)
	}
	setAdminIndex(t, fx.a, 3)
	fx.arm(true)
	if code, _ := clusterCode(call(ctx, ojcw())); code != uint8(jfadef.ICACCSRResponseStatusCodeBusy) { // joint-fabric-administrator-server.cpp:220
		t.Errorf("armed fail-safe: %d", code)
	}
	fx.arm(false)
	for name, edit := range map[string]func(*jfadef.OpenJointCommissioningWindowRequest){
		"iterations":    func(r *jfadef.OpenJointCommissioningWindowRequest) { r.Iterations = 999 },
		"salt":          func(r *jfadef.OpenJointCommissioningWindowRequest) { r.Salt = make([]byte, 33) },
		"timeout":       func(r *jfadef.OpenJointCommissioningWindowRequest) { r.CommissioningTimeout = 901 },
		"short timeout": func(r *jfadef.OpenJointCommissioningWindowRequest) { r.CommissioningTimeout = 179 },
		"discriminator": func(r *jfadef.OpenJointCommissioningWindowRequest) { r.Discriminator = 0x1000 },
		"verifier":      func(r *jfadef.OpenJointCommissioningWindowRequest) { r.PakePasscodeVerifier = make([]byte, 96) },
	} {
		req := ojcw()
		edit(&req)
		if got := statusOf(call(ctx, req)); got != contract.StatusInvalidCommand { // joint-fabric-administrator-server.cpp:223-233
			t.Errorf("%s: %#x", name, got)
		}
	}
	if err := call(ctx, ojcw()); err != nil {
		t.Fatalf("open: %v", err)
	}
	if p := fx.window.opened; len(p) != 1 || p[0].Kind != core.WindowKindJointFabric || p[0].AdminFabricIndex != 3 || p[0].AdminVendorID != fx.f.vendorID {
		t.Fatalf("window opened with %+v", p)
	}
	if code, _ := clusterCode(call(ctx, ojcw())); code != uint8(jfadef.ICACCSRResponseStatusCodeBusy) { // joint-fabric-administrator-server.cpp:222
		t.Errorf("window open: %d", code)
	}
}

// TestAnnounceJointFabricAdministrator is HandleAnnounceJointFabricAdministrator
// (joint-fabric-administrator-server.cpp:256-381): the trust
// verification of the announcing commissioner marks the accessing
// fabric's VID verified; an invalid endpoint is a ConstraintError, a
// failing verification FAILURE.
func TestAnnounceJointFabricAdministrator(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	ctx := caseCtx(t.Context(), 3)
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(jcm.InvalidEndpointID)); statusOf(err) != contract.StatusConstraintError { // joint-fabric-administrator-server.cpp:360
		t.Fatalf("invalid endpoint: %v", err)
	}
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); err != nil {
		t.Fatalf("announce: %v", err)
	}
	if fx.a.VIDVerifiedFabric() != 3 || fx.a.PeerAdministratorEndpoint() != 1 {
		t.Fatalf("verified %d, endpoint %d", fx.a.VIDVerifiedFabric(), fx.a.PeerAdministratorEndpoint())
	}
	// Another fabric's administrator over this fabric: the cross-check
	// fails (CrossCheckAdministratorIds JCMCommissionee.cpp:332-347).
	other := newJFFabric(t, 3, adminCAT)
	fx.a.reach = &fakeReach{f: other, adminIndex: 3}
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); statusOf(err) != contract.StatusFailure {
		t.Fatalf("mismatched administrator: %v", err)
	}
	if fx.a.VIDVerifiedFabric() != 0 { // joint-fabric-administrator-server.cpp:314-315
		t.Fatal("the failed announcement kept the VID verified")
	}
	// Without a reach, the announcement fails.
	fx.a.reach = nil
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); statusOf(err) != contract.StatusFailure {
		t.Fatalf("no reach: %v", err)
	}
}

// TestAnnounceBusy: a second announcement while one runs is Busy (joint-fabric-administrator-server.cpp:364).
func TestAnnounceBusy(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	reach := &fakeReach{f: fx.f, adminIndex: 3, block: true, waiting: make(chan struct{})}
	fx.a.reach = reach
	ctx, cancel := context.WithCancel(caseCtx(context.Background(), 3))
	done := make(chan struct{})
	go func() { _, _ = fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); close(done) }()
	<-reach.waiting
	if _, err := fx.a.MatterInvoke(caseCtx(t.Context(), 3), AdministratorCmdAnnounce, announce(1)); statusOf(err) != contract.StatusBusy {
		t.Errorf("second announcement: %v", err)
	}
	cancel()
	<-done
}

// TestICACCSRRequestStatuses is HandleICACCSRRequest (joint-fabric-administrator-server.cpp:436-485).
func TestICACCSRRequestStatuses(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	ctx := caseCtx(t.Context(), 3)
	call := func(ctx context.Context) (any, error) {
		return fx.a.MatterInvoke(ctx, jfadef.CmdIcaccsrRequest, jfadef.IcaccsrRequestRequest{})
	}
	if _, err := call(contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }())); statusOf(err) != contract.StatusInvalidCommand { // joint-fabric-administrator-server.cpp:453
		t.Errorf("PASE: %v", err)
	}
	if _, err := call(ctx); statusOf(err) != contract.StatusFailsafeRequired { // joint-fabric-administrator-server.cpp:456
		t.Errorf("unarmed: %v", err)
	}
	fx.arm(true)
	if _, err := call(ctx); err == nil {
		t.Error("an unverified fabric got the CSR")
	} else if code, _ := clusterCode(err); code != uint8(jfadef.ICACCSRResponseStatusCodeVidNotVerified) { // joint-fabric-administrator-server.cpp:461-462
		t.Errorf("unverified: %d", code)
	}
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); err != nil {
		t.Fatal(err)
	}
	if _, err := call(ctx); err == nil {
		t.Error("CSR without AdministratorFabricIndex")
	} else if code, _ := clusterCode(err); code != uint8(jfadef.ICACCSRResponseStatusCodeInvalidAdministratorFabricIndex) { // joint-fabric-administrator-server.cpp:467-468
		t.Errorf("null index: %d", code)
	}
	setAdminIndex(t, fx.a, 3)
	resp, err := call(ctx)
	if err != nil {
		t.Fatalf("CSR: %v", err)
	}
	if r, ok := resp.(jfadef.IcaccsrResponse); !ok || r.StatusCode != jfadef.ICACCSRResponseStatusCodeOk || r.Icaccsr == nil || len(*r.Icaccsr) == 0 {
		t.Fatalf("response %+v", resp)
	}
	fx.a.port = &fakePort{err: errors.New("no key")}
	if _, err := call(ctx); statusOf(err) != contract.StatusFailure { // joint-fabric-administrator-server.cpp:471
		t.Errorf("port failure: %v", err)
	}
	// A port's refusal that names its status — a host's
	// contract.StatusError — answers it (docs/guides/ports.md).
	fx.a.port = &fakePort{err: contract.StatusError{Status: contract.StatusBusy, Message: "key store locked"}}
	if _, err := call(ctx); specserver.StatusOf(err) != contract.StatusBusy {
		t.Errorf("port refusal with a host status answered %v, want BUSY", err)
	}
}

// TestAddICAC is HandleAddICAC (joint-fabric-administrator-server.cpp:487-641): the ICAC of the accessing
// fabric for the CSR's key passes, once per fail-safe.
func TestAddICAC(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	ctx := caseCtx(t.Context(), 3)
	call := func(icac []byte) (any, error) {
		return fx.a.MatterInvoke(ctx, jfadef.CmdAddIcac, jfadef.AddIcacRequest{IcacValue: icac})
	}
	if _, err := fx.a.MatterInvoke(contract.WithSubject(ctx, func() contract.Subject { s := contract.SubjectOf(ctx); s.AuthMode = datatype.AuthModePASE; return s }()), jfadef.CmdAddIcac, jfadef.AddIcacRequest{}); statusOf(err) != contract.StatusInvalidCommand {
		t.Errorf("PASE: %v", err)
	}
	if _, err := call(fx.f.icac); statusOf(err) != contract.StatusFailsafeRequired {
		t.Errorf("unarmed: %v", err)
	}
	fx.arm(true)
	// An ICACResponse with OK, as from chip
	// (joint-fabric-administrator-server.cpp:631-639 at 043d5633).
	if resp, err := call(fx.f.icac); err != nil || resp != (jfadef.IcacResponse{StatusCode: jfadef.ICACResponseStatusOk}) {
		t.Fatalf("AddICAC = %v, %v; want ICACResponse OK", resp, err)
	}
	if _, err := call(fx.f.icac); statusOf(err) != contract.StatusConstraintError { // joint-fabric-administrator-server.cpp:503
		t.Errorf("second AddICAC: %v", err)
	}
	fx.a.OnCommissioningComplete(t.Context(), 3)
	other := newJFFabric(t, 3)
	for name, c := range map[string]struct {
		icac []byte
		want jfadef.ICACResponseStatusEnum
	}{
		"another root":  {other.icac, jfadef.ICACResponseStatusInvalidIcac},
		"not decodable": {[]byte("icac"), jfadef.ICACResponseStatusInvalidIcac},
		"a NOC":         {fx.f.noc, jfadef.ICACResponseStatusInvalidIcac},
	} {
		resp, err := call(c.icac)
		r, ok := resp.(jfadef.IcacResponse)
		if err != nil || !ok || r.StatusCode != c.want {
			t.Errorf("%s: %v %v", name, resp, err)
		}
		fx.a.OnFailSafeExpired(t.Context(), 3)
		fx.arm(true)
	}
	fx.a.port = &fakePort{csr: other.csr(t)}
	if resp, _ := call(fx.f.icac); resp != (jfadef.IcacResponse{StatusCode: jfadef.ICACResponseStatusInvalidPublicKey}) { // joint-fabric-administrator-server.cpp:517-523
		t.Errorf("another key: %v", resp)
	}
}

// TestTransferAnchorAnswersSuccess: connectedhomeip's handlers are empty
// (joint-fabric-administrator-server.cpp:750-760) and answer nothing to mirror. TransferAnchorRequest answers
// its response refusing the transfer with NoUserConsent — no transfer is
// performed; TransferAnchorComplete, status-only, answers SUCCESS.
func TestTransferAnchorAnswersSuccess(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	want := jfadef.TransferAnchorResponse{StatusCode: jfadef.TransferAnchorResponseStatusTransferAnchorStatusNoUserConsent}
	if resp, err := fx.a.MatterInvoke(caseCtx(t.Context(), 3), jfadef.CmdTransferAnchorRequest, nil); err != nil || resp != want {
		t.Errorf("TransferAnchorRequest: %v %v, want %v", resp, err, want)
	}
	if resp, err := fx.a.MatterInvoke(caseCtx(t.Context(), 3), jfadef.CmdTransferAnchorComplete, nil); err != nil || resp != nil {
		t.Errorf("TransferAnchorComplete: %v %v", resp, err)
	}
}

// TestAnchorOnCommissioningComplete: a fabric with the administrator and
// anchor CATs (GetJointFabric, JFAManagerBase.cpp:72-87) becomes
// AdministratorFabricIndex and the datastore's anchor
// (RestoreJointFabricState, JFAManagerBase.cpp:89-143); its removal, as
// the node tells it (the administrator's MatterDropFabric, the
// datastore's MatterDropFabric), wipes the datastore and sets the
// attribute null.
func TestAnchorOnCommissioningComplete(t *testing.T) {
	ctx := t.Context()
	d := newStore(t, nil)
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile(), Datastore: d})
	anchor := newJFFabric(t, 4, adminCAT, anchorCAT)
	fx.a.AttachNode(&fakeFabrics{
		fabrics: []store.FabricRecord{fx.f.record(), anchor.record()},
		ids:     map[uint8]store.IdentityRecord{3: {NOC: fx.f.noc}, 4: {NOC: anchor.noc}},
	}, fx.window)
	fx.a.OnCommissioningComplete(ctx, 3)
	if got := fx.a.administratorFabricIndex(); got != 4 {
		t.Fatalf("AdministratorFabricIndex %d", got)
	}
	if d.AnchorFabricIndex() != 4 || d.AnchorNodeID() != anchor.nodeID || d.AnchorVendorID() != anchor.vendorID || !bytes.Equal(d.AnchorRootCA(), anchor.rcac) {
		t.Fatalf("anchor %d %#x %#x", d.AnchorFabricIndex(), d.AnchorNodeID(), d.AnchorVendorID())
	}
	mustOK(t, d.AddPendingNode(ctx, 9, "n"))
	// The administrator is a contract.FabricScopedState: the node's drop
	// and reconcile reach it, and it states the anchor fabric as held.
	if held := fx.a.MatterHeldFabrics(); !slices.Contains(held, 4) {
		t.Fatalf("MatterHeldFabrics %v, want the anchor fabric 4", held)
	}
	if err := fx.a.MatterDropFabric(ctx, 4); err != nil {
		t.Fatalf("MatterDropFabric: %v", err)
	}
	if held := fx.a.MatterHeldFabrics(); slices.Contains(held, 4) {
		t.Fatalf("MatterHeldFabrics %v after the drop of fabric 4", held)
	}
	mustOK(t, d.MatterDropFabric(ctx, 4))
	if len(d.NodeList()) != 0 || d.AnchorFabricIndex() != 0 {
		t.Fatal("the anchor fabric's removal left the datastore")
	}
	if got := fx.a.administratorFabricIndex(); got != 0 {
		t.Fatalf("AdministratorFabricIndex %d after its fabric's removal", got)
	}
}

// TestICACCommandsNeedTheAccessingFabricsFailSafe pins ICACCSRRequest and
// AddICAC under a fail-safe armed for another fabric: FAILSAFE_REQUIRED. chip
// asks for the accessing fabric's in both
// (joint-fabric-administrator-server.cpp:456-457 at 043d5633,
// joint-fabric-administrator-server.cpp:500-501 at 043d5633).
func TestICACCommandsNeedTheAccessingFabricsFailSafe(t *testing.T) {
	fx := newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()})
	fx.a.AttachFailSafe(func() (datatype.FabricIndex, bool) { return 5, true }, nil) // the fixture's CASE fabric is 3
	ctx := caseCtx(t.Context(), 3)
	if _, err := fx.a.MatterInvoke(ctx, jfadef.CmdIcaccsrRequest, jfadef.IcaccsrRequestRequest{}); statusOf(err) != contract.StatusFailsafeRequired {
		t.Errorf("ICACCSRRequest under fabric 5's fail-safe = %v, want FailsafeRequired", err)
	}
	if _, err := fx.a.MatterInvoke(ctx, jfadef.CmdAddIcac, jfadef.AddIcacRequest{IcacValue: fx.f.icac}); statusOf(err) != contract.StatusFailsafeRequired {
		t.Errorf("AddICAC under fabric 5's fail-safe = %v, want FailsafeRequired", err)
	}
}

// TestAnnounceWithoutTrustAnchorsFailsClosed: an administrator built
// without a trust anchor lookup fails the announcing commissioner's Vendor
// ID Verification — the announcement answers FAILURE and no fabric is
// marked verified. It does not take the commissioner's own RCAC as the
// vendor's anchor, which connectedhomeip's OnLookupOperationalTrustAnchor
// does (JCMCommissionee.cpp:71-81 at 043d5633). jcm.SelfAnchored is the
// explicit opt-in.
func TestAnnounceWithoutTrustAnchorsFailsClosed(t *testing.T) {
	fx := adminFixtureOf(t, AdministratorConfig{Version: versiontest.Profile()}, false)
	ctx := caseCtx(t.Context(), 3)
	if _, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(1)); statusOf(err) != contract.StatusFailure {
		t.Fatalf("announce without trust anchors: %v, want FAILURE", err)
	}
	if got := fx.a.VIDVerifiedFabric(); got != 0 {
		t.Fatalf("VID verified for fabric %d without trust anchors", got)
	}
}
