// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/joint-fabric-administrator-server/joint-fabric-administrator-server.cpp (connectedhomeip) — pin lifts are followed function by function.

package jointfabric

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/caseauth"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/store"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/joint-fabric-administrator-server/joint-fabric-administrator-server.cpp: the commands;
//   - src/app/server/JointFabricAdministrator.h: the rules cited below.

// FabricTable is the node's fabrics and its operational identity on each:
// what the administrator reads of the accessing fabric (connectedhomeip's
// FabricTable). store.Port is one; the node attaches it
// ([Administrator.AttachNode]).
type FabricTable interface {
	GetFabric(ctx context.Context, fabricIndex datatype.FabricIndex) (store.FabricRecord, error)
	ListFabrics(ctx context.Context) ([]store.FabricRecord, error)
	GetIdentity(ctx context.Context, fabricIndex datatype.FabricIndex) (store.IdentityRecord, error)
}

// The window bounds of a commissioned node
// (CommissioningWindowManager.h:82-86, .cpp:361-373 at 043d5633) and the
// PAKE bounds (kSpake2p_Min/Max_PBKDF_Iterations,
// kSpake2p_Min/Max_PBKDF_Salt_Length, kSpake2p_VerifierSerialized_Length,
// kMaxDiscriminatorValue).
const (
	minWindowSeconds  = 3 * 60
	maxWindowSeconds  = 15 * 60
	minIterations     = 1000
	maxIterations     = 100000
	minSaltLength     = 16
	maxSaltLength     = 32
	verifierLength    = 97
	maxDiscriminator  = 0xFFF
	invalidFabricByte = 0
)

func statusErr(s contract.Status, format string, args ...any) error {
	return spec.Errorf(s, "JointFabricAdministrator: "+format, args...)
}

// AdministratorConfig carries the construction parameters of an
// [Administrator].
type AdministratorConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port holds the administrator key; without one ICACCSRRequest
	// answers FAILURE and AddICAC's public key check fails, as
	// connectedhomeip whose GetDelegate has none
	// (joint-fabric-administrator-server.cpp:470, :709 at 043d5633).
	Port jfadef.AdministratorPort
	// Reach reads the announcing commissioner; without one
	// AnnounceJointFabricAdministrator fails.
	Reach jfadef.CommissionerReach
	// TrustAnchors finds the globally trusted root of a vendor (the DCL's
	// Operational Trust Anchors). nil fails the Vendor ID Verification
	// closed: a joint commissioning answers VendorIDVerificationFailed.
	// jcm.SelfAnchored, the commissioner's own RCAC, is connectedhomeip's
	// placeholder (JCMCommissionee.cpp:71-81 at 043d5633) and verifies
	// nothing about the vendor — an explicit opt-in for tests and
	// self-minted fabrics.
	TrustAnchors jcm.TrustAnchorLookup
	// Datastore is the endpoint's JointFabricDatastore: when a fabric
	// whose NOC carries the administrator and anchor CATs completes
	// commissioning, the administrator takes it as its
	// AdministratorFabricIndex and the datastore records the anchor.
	Datastore *Datastore
}

// Administrator implements [contract.ClusterServer] for
// JointFabricAdministrator: AdministratorFabricIndex (set by the host,
// or taken when the anchor fabric completes commissioning), the joint
// commissioning window, the ICAC CSR and the ICAC check under the
// fail-safe, the trust verification of a commissioner that announces
// itself, and the anchor transfer connectedhomeip answers without effect.
// The rules are connectedhomeip's joint-fabric-administrator-server.cpp
// (:176-802) and JointFabricAdministrator.h at 043d5633; matter.js's
// JointFabricAdministratorServer is the generated behaviour
// (JointFabricAdministratorServer.ts:14 at 2fc8945be).
type Administrator struct {
	*specserver.Elements
	specserver.SelfHeld

	srv          *specserver.Server
	port         jfadef.AdministratorPort
	reach        jfadef.CommissionerReach
	trustAnchors jcm.TrustAnchorLookup
	datastore    *Datastore

	// mu guards what follows.
	mu sync.Mutex
	// fabrics and window are the node's, attached as the topology is
	// assembled; failSafe reports the node's fail-safe and its fabric.
	fabrics  FabricTable
	window   core.WindowController
	failSafe func() (datatype.FabricIndex, bool)
	// vidVerified is the fabric whose VID verification succeeded
	// (JointFabricAdministrator.h:76-92 at 043d5633), 0 none.
	vidVerified datatype.FabricIndex
	// peerEndpoint is the announcing commissioner's
	// JointFabricAdministrator endpoint (JointFabricAdministrator.h:71-74, :102).
	peerEndpoint datatype.EndpointNumber
	// addICACInvoked is the fail-safe's AddICAC flag
	// (FailSafeContext::AddICACCommandHasBeenInvoked).
	addICACInvoked bool
	// announce is the AnnounceJointFabricAdministrator in progress
	// (mActiveCommissionee); each announcement clears only its own.
	announce *announcement
	// attempt is the joint commissioning in progress, joined the fabric one
	// completed on, 0 for none (mJCMOwner, mJCMCompleted, joint-fabric-administrator-server.cpp:107-114).
	attempt jcmAttempt
	joined  datatype.FabricIndex
}

// announcement is an AnnounceJointFabricAdministrator in progress: the
// cancel of its run.
type announcement struct{ cancel context.CancelFunc }

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Administrator)(nil)
	_ contract.ClusterDataVersion      = (*Administrator)(nil)
	_ contract.AttributeChangeNotifier = (*Administrator)(nil)
	_ contract.FabricScopedState       = (*Administrator)(nil)
	_ specserver.AttributeSetter       = (*Administrator)(nil)
	_ specserver.CommandRegistrar      = (*Administrator)(nil)
)

// NewAdministrator builds a JointFabricAdministrator server.
func NewAdministrator(cfg AdministratorConfig) (*Administrator, error) {
	if err := versiondef.Check(cfg.Version, "jointfabric.AdministratorConfig"); err != nil {
		return nil, err
	}
	a := &Administrator{port: cfg.Port, reach: cfg.Reach, trustAnchors: cfg.TrustAnchors, datastore: cfg.Datastore, peerEndpoint: jcm.InvalidEndpointID}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		jfadef.CmdOpenJointCommissioningWindow:     a.openJointCommissioningWindow,
		jfadef.CmdAnnounceJointFabricAdministrator: a.announceJointFabricAdministrator,
		jfadef.CmdIcaccsrRequest:                   a.icacCSRRequest,
		jfadef.CmdAddIcac:                          a.addICAC,
		jfadef.CmdTransferAnchorRequest:            a.transferAnchorRequest,
		jfadef.CmdTransferAnchorComplete:           a.transferAnchorComplete,
	}
	srv, err := specserver.New(jfadef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("jointfabric: %w", err)
	}
	a.srv, a.Elements, a.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	return a, nil
}

// AttachNode hands the administrator the node's fabric table and its
// commissioning window; the node calls it as the endpoint joins the
// topology. A null AdministratorFabricIndex is derived then
// ([Administrator.restoreFabricIndex]).
func (a *Administrator) AttachNode(fabrics FabricTable, window core.WindowController) {
	a.mu.Lock()
	a.fabrics, a.window = fabrics, window
	a.mu.Unlock()
	a.restoreFabricIndex(context.Background(), fabrics)
}

// restoreFabricIndex derives a null AdministratorFabricIndex after a
// restart, which keeps the attribute in memory only ([Administrator.takeAnchor]).
func (a *Administrator) restoreFabricIndex(ctx context.Context, fabrics FabricTable) {
	if fabrics == nil || a.administratorFabricIndex() != 0 {
		return
	}
	a.takeAnchor(ctx, fabrics)
}

// takeAnchor sets a null AdministratorFabricIndex from the anchor. With a
// Datastore that records an anchor, that fabric, when the fabric table
// still holds it with the recorded identity (a reused index with another
// root wipes the datastore, [Datastore.checkAnchor]) — an anchored datastore is never re-pointed to another
// fabric, whatever CATs its NOC carries; its stale anchor is the
// reconcile's to wipe. With a Datastore that records none, the fabric
// whose NOC carries the administrator and anchor CATs, recorded in the
// datastore first; the attribute is set only once the datastore took it,
// so the attribute never names an anchor the datastore refuses. Without
// a Datastore, that fabric.
func (a *Administrator) takeAnchor(ctx context.Context, fabrics FabricTable) {
	d := a.datastore
	if d != nil {
		// The anchor is held against the table — its index and identity;
		// a stale anchor of a reused index is wiped there (checkAnchor).
		if anchor := d.checkAnchor(ctx, fabrics); anchor != 0 {
			_ = a.srv.SetAttributes(ctx, specbase.Values{jfadef.AttrAdministratorFabricIndex: anchor})
			return
		}
		if d.AnchorFabricIndex() != 0 {
			return
		}
	}
	f, ok := anchorFabric(ctx, fabrics)
	if !ok {
		return
	}
	if d != nil {
		if err := d.recordAnchor(ctx, f); err != nil {
			return
		}
	}
	_ = a.srv.SetAttributes(ctx, specbase.Values{jfadef.AttrAdministratorFabricIndex: f.FabricIndex})
}

// anchorFabric is the first fabric whose NOC carries the administrator
// and the anchor CAT (JFAManagerBase.cpp:72-87 at 043d5633).
func anchorFabric(ctx context.Context, fabrics FabricTable) (store.FabricRecord, bool) {
	list, err := fabrics.ListFabrics(ctx)
	if err != nil {
		return store.FabricRecord{}, false
	}
	for i := range list {
		id, err := fabrics.GetIdentity(ctx, list[i].FabricIndex)
		if err != nil {
			continue
		}
		cats := nocCATs(id.NOC)
		if hasCATIdentifier(cats, AdminCATIdentifier) && hasCATIdentifier(cats, AnchorCATIdentifier) {
			return list[i], true
		}
	}
	return store.FabricRecord{}, false
}

// AttachCommissionerReach gives the administrator the node's reach of
// the announcing commissioner when its configuration ([AdministratorConfig].Reach)
// names none; the node calls it as the endpoint joins the topology, with
// its client stack ([thingfabric.dev/go-fabric/node]). A configured
// reach stays.
func (a *Administrator) AttachCommissionerReach(r jfadef.CommissionerReach) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reach == nil {
		a.reach = r
	}
}

// reachPort is the reach an announcement reads through.
func (a *Administrator) reachPort() jfadef.CommissionerReach {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reach
}

// AttachFailSafe hands the administrator the node's fail-safe state; the
// node calls it as the endpoint joins the topology. The Breadcrumb is not
// the administrator's to write.
func (a *Administrator) AttachFailSafe(failSafe func() (datatype.FabricIndex, bool), _ func(uint64)) {
	a.mu.Lock()
	a.failSafe = failSafe
	a.mu.Unlock()
}

// armedFor reports whether the node's fail-safe is armed for the
// accessing fabric. Mirrors joint-fabric-administrator-server.cpp:457,
// :501 at 043d5633
// (`failSafeContext.IsFailSafeArmed(ctx.mCommandHandler.GetAccessingFabricIndex())`).
func (a *Administrator) armedFor(fabricIndex datatype.FabricIndex) bool {
	a.mu.Lock()
	failSafe := a.failSafe
	a.mu.Unlock()
	if failSafe == nil {
		return false
	}
	fabric, armed := failSafe()
	return armed && fabric == fabricIndex
}

// OnFailSafeExpired ends the joint commissioning of the fabric whose
// fail-safe expired: the announcement in progress, the VID verification and
// the commissioner's endpoint. The expiry of any other fabric's fail-safe
// leaves them; the AddICAC mark is the fail-safe's own and ends with every
// one. Mirrors OnFailSafeTimerExpired
// (joint-fabric-administrator-server.cpp:389-421 at 043d5633).
func (a *Administrator) OnFailSafeExpired(_ context.Context, fabricIndex datatype.FabricIndex) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addICACInvoked = false
	if a.attempt.end(fabricIndex) {
		a.discardLocked()
	}
}

// discardLocked forgets what an attempt that did not complete recorded.
func (a *Administrator) discardLocked() {
	if a.announce != nil {
		a.announce.cancel()
		a.announce = nil
	}
	a.vidVerified, a.peerEndpoint = 0, jcm.InvalidEndpointID
}

// OnCommissioningComplete ends the fail-safe's AddICAC and, on the fabric of
// the joint commissioning in progress, completes that: its state stays and
// no other begins (OnCommissioningComplete,
// joint-fabric-administrator-server.cpp:423-434 at 043d5633). A fabric whose
// NOC carries the administrator and anchor CATs, while no
// AdministratorFabricIndex is set, becomes the administrator's fabric
// and, with a Datastore that records no anchor, its anchor: the fabric
// index, root certificate, node id and vendor id, recorded before the
// attribute is set. A Datastore that records an anchor is never
// re-pointed ([Administrator.takeAnchor]). Mirrors the administrator application's
// HandleCommissioningCompleteEvent
// (examples/jf-admin-app/jfa-common/src/JFAManagerBase.cpp:380-403 at
// 043d5633); the rest of its setup (friendly name, status, default groups,
// key set and admin entry, :405-468) stays the host's.
func (a *Administrator) OnCommissioningComplete(ctx context.Context, fabricIndex datatype.FabricIndex) {
	a.mu.Lock()
	a.addICACInvoked = false
	if a.attempt.end(fabricIndex) {
		a.joined = fabricIndex
	}
	fabrics := a.fabrics
	a.mu.Unlock()
	if fabrics == nil || a.administratorFabricIndex() != 0 {
		return
	}
	a.takeAnchor(ctx, fabrics)
}

// MatterDropFabric implements [contract.FabricScopedState], the one way
// a removed fabric leaves the server: it forgets the VID verification of
// the removed fabric (JointFabricAdministrator.h:82-88 at 043d5633), ends
// its joint commissioning, in progress or completed — connectedhomeip keeps
// both, and refuses every later announcement until it restarts —, sets
// AdministratorFabricIndex null when the removed fabric is its, so that no
// command passes the "index set" check on a fabric that is gone
// (the recording of the anchor is the module's, so is its end), and hands
// the removal to the Datastore — a host that wires the two outside the node
// reaches the datastore through this call. The node also reaches the
// datastore as a [contract.FabricScopedState]; its removal is idempotent
// ([Datastore.MatterDropFabric]), so the second call changes nothing. The
// error is the datastore's, or a refused clear of AdministratorFabricIndex.
func (a *Administrator) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	a.mu.Lock()
	if a.vidVerified == fabricIndex {
		a.vidVerified = 0
	}
	if a.attempt.end(fabricIndex) {
		a.discardLocked()
	}
	if a.joined == fabricIndex {
		a.joined, a.peerEndpoint = 0, jcm.InvalidEndpointID
	}
	a.mu.Unlock()
	var errs []error
	if fabricIndex != invalidFabricByte && a.administratorFabricIndex() == fabricIndex {
		if err := a.srv.SetAttributes(ctx, specbase.Values{jfadef.AttrAdministratorFabricIndex: nil}); err != nil {
			errs = append(errs, fmt.Errorf("jointfabric: clear AdministratorFabricIndex %d: %w", fabricIndex, err))
		}
	}
	if a.datastore != nil {
		errs = append(errs, a.datastore.MatterDropFabric(ctx, fabricIndex))
	}
	return errors.Join(errs...)
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabric
// whose VID verification the server keeps, the fabrics of the joint
// commissioning in progress and of the completed one, and the fabric
// AdministratorFabricIndex names, each when set. The datastore states its
// own.
func (a *Administrator) MatterHeldFabrics() []datatype.FabricIndex {
	var out []datatype.FabricIndex
	a.mu.Lock()
	for _, idx := range []datatype.FabricIndex{a.vidVerified, a.attempt.fabric, a.joined} {
		if idx != 0 && !slices.Contains(out, idx) {
			out = append(out, idx)
		}
	}
	a.mu.Unlock()
	if idx := a.administratorFabricIndex(); idx != invalidFabricByte && !slices.Contains(out, idx) {
		out = append(out, idx)
	}
	return out
}

// nocCATs are the CASE Authenticated Tags of a NOC's subject.
func nocCATs(noc []byte) []uint32 {
	c, err := mattercert.Decode(noc)
	if err != nil {
		return nil
	}
	return c.Subject.CASEAuthTags()
}

// hasCATIdentifier is CATValues::ContainsIdentifier (CASEAuthTag.h:168-179).
func hasCATIdentifier(cats []uint32, identifier uint16) bool {
	return slices.ContainsFunc(cats, func(c uint32) bool { return c>>16 == uint32(identifier) })
}

// PeerAdministratorEndpoint returns the announcing commissioner's
// JointFabricAdministrator endpoint, jcm.InvalidEndpointID when none
// (GetPeerJFAdminClusterEndpointId, JointFabricAdministrator.h:102 at
// 043d5633).
func (a *Administrator) PeerAdministratorEndpoint() datatype.EndpointNumber {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.peerEndpoint
}

// VIDVerifiedFabric returns the fabric whose VID verification succeeded,
// 0 when none (WasVidVerificationExecutedForFabric, JointFabricAdministrator.h:89-92).
func (a *Administrator) VIDVerifiedFabric() datatype.FabricIndex {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.vidVerified
}

// administratorFabricIndex is the attribute, 0 when null — and 0 for a
// value that is no fabric index (a type or a number the attribute cannot
// hold), so a stored value of an unexpected form never matches a fabric.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (a *Administrator) administratorFabricIndex() datatype.FabricIndex {
	v, ok := a.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), jfadef.AttrAdministratorFabricIndex)
	if !ok || v == nil {
		return invalidFabricByte
	}
	i, ok := cluster.AsUint8(v)
	if !ok {
		return invalidFabricByte
	}
	return datatype.FabricIndex(i)
}

// accessing is the accessing fabric and whether the invoke arrived over
// CASE (the checks at joint-fabric-administrator-server.cpp:454, :498 at
// 043d5633), the module's one rule ([caseauth.IsCASE]; a group message
// has a fabric and is not PASE).
func accessing(ctx context.Context) (fabricIndex datatype.FabricIndex, isCASE bool) {
	fabricIndex, _ = contract.SubjectOf(ctx).AccessingFabric()
	return fabricIndex, caseauth.IsCASE(ctx)
}

func (a *Administrator) node() (FabricTable, core.WindowController, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	armed := false
	if a.failSafe != nil {
		_, armed = a.failSafe()
	}
	return a.fabrics, a.window, armed
}

// windowOpen reports whether a commissioning window is open.
func windowOpen(ctx context.Context, w core.WindowController) bool {
	if r, ok := w.(core.AnyWindowReporter); ok {
		return r.IsOpen(ctx)
	}
	return w.CurrentWindow(ctx).Status != admdef.CommissioningWindowStatusWindowNotOpen
}

// openJointCommissioningWindow opens the joint commissioning window: the
// accessing fabric must be one of the node's (PAKEParameterError), the
// AdministratorFabricIndex set (InvalidAdministratorFabricIndex), the
// fail-safe disarmed and no window open (Busy); the timeout, the
// discriminator and the PAKE parameters inside their bounds
// (INVALID_COMMAND). Mirrors HandleOJCW
// (joint-fabric-administrator-server.cpp:190-254 at 043d5633) and
// CommissioningWindowManager::OpenJointCommissioningWindow
// (CommissioningWindowManager.cpp:457-463 at 043d5633).
func (a *Administrator) openJointCommissioningWindow(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[jfadef.OpenJointCommissioningWindowRequest](fields)
	if !ok {
		return nil, statusErr(contract.StatusInvalidCommand, "OpenJointCommissioningWindow payload %T", fields)
	}
	fabricIndex, _ := accessing(ctx)
	fabrics, window, armed := a.node()
	var fabric store.FabricRecord
	var err error
	if fabrics == nil || fabricIndex == 0 {
		err = errors.New("jointfabric: no fabric")
	} else {
		fabric, err = fabrics.GetFabric(ctx, fabricIndex)
	}
	// A JointFabricAdministrator cluster status is FAILURE carrying the
	// code (AddClusterSpecificFailure,
	// joint-fabric-administrator-server.cpp:240-243, :477-480).
	switch {
	case err != nil: // joint-fabric-administrator-server.cpp:214
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodePakeParameterError), "JointFabricAdministrator: the accessing fabric is not the node's")
	case a.administratorFabricIndex() == 0: // joint-fabric-administrator-server.cpp:215-219
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodeInvalidAdministratorFabricIndex), "JointFabricAdministrator: AdministratorFabricIndex is null")
	case armed: // joint-fabric-administrator-server.cpp:220
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodeBusy), "JointFabricAdministrator: the fail-safe is armed")
	case window == nil:
		return nil, statusErr(contract.StatusFailure, "no commissioning window")
	case windowOpen(ctx, window): // joint-fabric-administrator-server.cpp:222
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodeBusy), "JointFabricAdministrator: a commissioning window is open")
	case req.Iterations < minIterations || req.Iterations > maxIterations, // joint-fabric-administrator-server.cpp:223-224
		len(req.Salt) < minSaltLength || len(req.Salt) > maxSaltLength,                             // joint-fabric-administrator-server.cpp:225-226
		req.CommissioningTimeout > maxWindowSeconds || req.CommissioningTimeout < minWindowSeconds, // joint-fabric-administrator-server.cpp:228-229
		req.Discriminator > maxDiscriminator,                                                       // joint-fabric-administrator-server.cpp:230
		len(req.PakePasscodeVerifier) != verifierLength:                                            // joint-fabric-administrator-server.cpp:232-233
		return nil, statusErr(contract.StatusInvalidCommand, "OpenJointCommissioningWindow parameters out of bounds")
	}
	if err := window.OpenWindow(ctx, core.OpenWindowParams{ // joint-fabric-administrator-server.cpp:234-236
		CommissioningTimeoutSeconds: req.CommissioningTimeout, PAKEPasscodeVerifier: req.PakePasscodeVerifier,
		Discriminator: req.Discriminator, Iterations: req.Iterations, Salt: req.Salt,
		AdminFabricIndex: fabricIndex, AdminVendorID: fabric.VendorID, Kind: core.WindowKindJointFabric,
	}); err != nil {
		return nil, statusErr(contract.StatusInvalidCommand, "OpenJointCommissioningWindow: %v", err)
	}
	return nil, nil
}

// announceJointFabricAdministrator verifies the trust of the commissioner
// that announces its JointFabricAdministrator endpoint
// ([commissionee]): its success marks the accessing fabric's VID
// verified and answers SUCCESS, its failure FAILURE. The announcement makes
// the accessing fabric the owner of the joint commissioning ([jcmAttempt]):
// while another fabric owns one it answers BUSY, once one completed on this
// node INVALID_IN_STATE, and neither touches what that one recorded. Then
// the VID verification is forgotten; the invalid endpoint is a
// ConstraintError, an announcement in progress BUSY. Mirrors
// HandleAnnounceJointFabricAdministrator
// (joint-fabric-administrator-server.cpp:256-381 at 043d5633).
func (a *Administrator) announceJointFabricAdministrator(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[jfadef.AnnounceJointFabricAdministratorRequest](fields)
	if !ok {
		return nil, statusErr(contract.StatusInvalidCommand, "AnnounceJointFabricAdministrator payload %T", fields)
	}
	fabricIndex, _ := accessing(ctx)
	run, cancel := context.WithCancel(ctx)
	tok := &announcement{cancel: cancel}
	if err := a.beginAttempt(fabricIndex, req.EndpointId, tok); err != nil {
		cancel()
		return nil, err
	}
	defer func() {
		cancel()
		a.mu.Lock()
		if a.announce == tok { // the fail-safe's expiry may have ended it, and another begun
			a.announce = nil
		}
		a.mu.Unlock()
	}()
	c := a.newCommissionee(fabricIndex, req.EndpointId)
	// The invoking session names the commissioner (JCMCommissionee.cpp:
	// 46-69 reads over it).
	nodeID := contract.SubjectOf(ctx).NodeID
	c.peer = jfadef.Peer{FabricIndex: fabricIndex, NodeID: nodeID}
	result := c.run(run)
	armed := a.armedFor(fabricIndex)
	a.mu.Lock()
	defer a.mu.Unlock()
	// The check and the mark are one step against the fail-safe's expiry,
	// which ends the announcement under the lock: a verification the
	// expiry ended is not marked after it, and the attempt is not its to
	// end.
	if a.announce != tok {
		return nil, statusErr(contract.StatusFailure, "trust verification: the fail-safe expired")
	}
	if result != jcm.Success || run.Err() != nil {
		a.attempt.verificationFailed(fabricIndex, armed)
		return nil, statusErr(contract.StatusFailure, "trust verification: %s", result)
	}
	a.vidVerified = fabricIndex
	return nil, nil
}

// beginAttempt makes tok the announcement in progress and fabricIndex the
// owner of the joint commissioning, or refuses it in the order
// [Administrator.announceJointFabricAdministrator] states.
func (a *Administrator) beginAttempt(fabricIndex datatype.FabricIndex, endpointID datatype.EndpointNumber, tok *announcement) error {
	a.mu.Lock()
	owner := a.attempt.fabric
	a.mu.Unlock()
	ownerArmed := a.armedFor(owner)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.joined != 0 {
		return statusErr(contract.StatusInvalidInState, "a joint commissioning completed on fabric %d", a.joined)
	}
	if !a.attempt.open(fabricIndex) {
		if a.attempt.fabric != owner || !a.attempt.giveWay(ownerArmed, a.announce != nil) {
			return statusErr(contract.StatusBusy, "fabric %d is in a joint commissioning", a.attempt.fabric)
		}
		a.peerEndpoint = jcm.InvalidEndpointID
	}
	a.vidVerified = 0
	if endpointID == jcm.InvalidEndpointID {
		return statusErr(contract.StatusConstraintError, "AnnounceJointFabricAdministrator: invalid endpoint")
	}
	if a.announce != nil {
		return statusErr(contract.StatusBusy, "an announcement is in progress")
	}
	a.announce = tok
	a.attempt.begin(fabricIndex)
	return nil
}

// icacCSRRequest answers the administrator key's CSR: over CASE only
// (INVALID_COMMAND), under the fail-safe (FAILSAFE_REQUIRED), before
// AddICAC (CONSTRAINT_ERROR), after the accessing fabric's VID
// verification (VIDNotVerified) and with an AdministratorFabricIndex
// (InvalidAdministratorFabricIndex). Mirrors HandleICACCSRRequest
// (joint-fabric-administrator-server.cpp:436-485 at 043d5633).
func (a *Administrator) icacCSRRequest(ctx context.Context, _ any) (any, error) {
	fabricIndex, isCASE := accessing(ctx)
	armed := a.armedFor(fabricIndex)
	a.mu.Lock()
	invoked, verified := a.addICACInvoked, a.vidVerified == fabricIndex && fabricIndex != 0
	a.mu.Unlock()
	switch {
	case !isCASE:
		return nil, statusErr(contract.StatusInvalidCommand, "ICACCSRRequest outside CASE")
	case !armed:
		return nil, statusErr(contract.StatusFailsafeRequired, "ICACCSRRequest without the fail-safe")
	case invoked:
		return nil, statusErr(contract.StatusConstraintError, "AddICAC was invoked")
	case !verified:
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodeVidNotVerified), "JointFabricAdministrator: the accessing fabric's VID is not verified")
	case a.administratorFabricIndex() == 0:
		return nil, spec.ClusterErrorf(contract.StatusFailure, uint8(jfadef.ICACCSRResponseStatusCodeInvalidAdministratorFabricIndex), "JointFabricAdministrator: AdministratorFabricIndex is null")
	case a.port == nil:
		return nil, statusErr(contract.StatusFailure, "no AdministratorPort")
	}
	csr, err := a.port.IcacCsr(ctx)
	if err != nil {
		// The status a host's contract.StatusError or an
		// im.StatusCodeError names, FAILURE for any other error
		// (docs/guides/ports.md).
		if specserver.CarriesStatus(err) {
			return nil, err
		}
		return nil, statusErr(contract.StatusFailure, "IcacCsr: %v", err)
	}
	return jfadef.IcaccsrResponse{StatusCode: jfadef.ICACCSRResponseStatusCodeOk, Icaccsr: &csr}, nil
}

// addICAC checks the ICAC the commissioner issued for the administrator
// key: over CASE only (INVALID_COMMAND), under the fail-safe
// (FAILSAFE_REQUIRED), once per fail-safe (CONSTRAINT_ERROR); an ICAC that
// does not chain to the accessing fabric's root, or does not decode, is
// InvalidICAC, one for another key InvalidPublicKey; an ICAC that passes
// answers an ICACResponse with StatusCode OK. Mirrors HandleAddICAC and its
// checks (joint-fabric-administrator-server.cpp:487-640, :643-748 at
// 043d5633) up to the hand-over: connectedhomeip then gives its delegate the
// ICAC to store and the materials for its commissioner, and answers a
// refusal; the server keeps nothing of the ICAC and [jfadef.AdministratorPort]
// has no method for it.
func (a *Administrator) addICAC(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[jfadef.AddIcacRequest](fields)
	if !ok {
		return nil, statusErr(contract.StatusInvalidCommand, "AddICAC payload %T", fields)
	}
	fabricIndex, isCASE := accessing(ctx)
	fabrics, _, _ := a.node()
	armed := a.armedFor(fabricIndex)
	switch {
	case !isCASE:
		return nil, statusErr(contract.StatusInvalidCommand, "AddICAC outside CASE")
	case !armed:
		return nil, statusErr(contract.StatusFailsafeRequired, "AddICAC without the fail-safe")
	}
	a.mu.Lock()
	if a.addICACInvoked {
		a.mu.Unlock()
		return nil, statusErr(contract.StatusConstraintError, "AddICAC was invoked")
	}
	a.addICACInvoked = true
	a.mu.Unlock()
	respond := func(s jfadef.ICACResponseStatusEnum) (any, error) { return jfadef.IcacResponse{StatusCode: s}, nil }
	var rcac []byte
	if fabrics != nil {
		if f, err := fabrics.GetFabric(ctx, fabricIndex); err == nil {
			rcac = f.RootCert
		}
	}
	if err := verifyICACChain(rcac, req.IcacValue); err != nil {
		return respond(jfadef.ICACResponseStatusInvalidIcac)
	}
	var csr []byte
	if a.port != nil {
		csr, _ = a.port.IcacCsr(ctx)
	}
	if err := verifyICACPublicKey(csr, req.IcacValue); err != nil {
		return respond(jfadef.ICACResponseStatusInvalidPublicKey)
	}
	if _, err := mattercert.Decode(req.IcacValue); err != nil {
		return respond(jfadef.ICACResponseStatusInvalidIcac)
	}
	return respond(jfadef.ICACResponseStatusOk)
}

// transferAnchorRequest answers a TransferAnchorResponse whose StatusCode
// refuses the transfer with TransferAnchorStatusNoUserConsent: the server
// performs no anchor transfer and has no path by which a user consents to
// one. connectedhomeip's HandleTransferAnchorRequest
// (joint-fabric-administrator-server.cpp:750-754 at 043d5633) is an empty body that adds neither a status nor a response, so
// it gives no answer to mirror; the response is the command's own
// (controller-clusters.matter:13132, TransferAnchorRequest():
// TransferAnchorResponse; the enum :13083-13087).
func (a *Administrator) transferAnchorRequest(context.Context, any) (any, error) {
	return jfadef.TransferAnchorResponse{StatusCode: jfadef.TransferAnchorResponseStatusTransferAnchorStatusNoUserConsent}, nil
}

// transferAnchorComplete answers SUCCESS without effect: a status-only
// command (controller-clusters.matter:13134 at 043d5633, DefaultSuccess).
// connectedhomeip's HandleTransferAnchorComplete (:756-760) is an empty
// body that adds no status; the SUCCESS is this module's.
func (a *Administrator) transferAnchorComplete(context.Context, any) (any, error) { return nil, nil }

// SetAttributes implements [specserver.AttributeSetter]: the host's
// AdministratorFabricIndex. ctx is the host's, entered as
// [specserver.Server.SetAttributes] enters it.
func (a *Administrator) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	return a.srv.SetAttributes(ctx, patch)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (a *Administrator) MatterDataVersion() datatype.DataVersion { return a.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier].
//
// cb gets the context of the change, without its cancellation.
func (a *Administrator) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return a.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (a *Administrator) SettleChanges(ctx context.Context) { a.srv.SettleChanges(ctx) }

// MatterRead resolves an attribute.
func (a *Administrator) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return a.srv.MatterRead(ctx, attrID)
}

// MatterWrite refuses a write: AdministratorFabricIndex is read-only.
//
// It names the attributes the generated server's write changed.
func (a *Administrator) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return a.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches the commands; a host's handler runs in its
// place ([specserver.SelfHeld.Handle]).
func (a *Administrator) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &a.SelfHeld, cmdID, fields)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] Administrator wraps, whose lifecycle a type assertion on Administrator
// would not otherwise find.
func (a *Administrator) MatterStart(ctx context.Context) error { return a.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] Administrator wraps, so its quieter attributes' timers end
// with the server.
func (a *Administrator) MatterClose(ctx context.Context) error { return a.srv.MatterClose(ctx) }
