// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package wire

import (
	"context"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// AdministratorCommissioning implements Matter cluster 0x003C
// (Matter 1.6.1 §11.19). The cluster surfaces the "open commissioning
// window" command-set Matter controllers use to share a fabric with
// another commissioner.
//
// The read-only attribute surface mirrors the bridge's current PASE
// state; commands route to a programmatic [WindowController] hook the
// host plumbs in (typically the bridge's `bridge.CommissioningWindow`).
// When no controller is wired a command answers FAILURE with the cluster
// status Busy (0x02, [ErrAdmCommBusy]), so a commissioner can retry.
//
// Mandatory attributes (Matter §11.19.5):
//
//   - 0x0000 WindowStatus      (CommissioningWindowStatus enum, mandatory)
//   - 0x0001 AdminFabricIndex  (FabricIndex, nullable, mandatory)
//   - 0x0002 AdminVendorId     (VendorId, nullable, mandatory)
//   - 0xFFFC FeatureMap        (uint32; bit 0 BC when
//     [AdministratorCommissioningConfig].BasicCommissioning selects it,
//     else 0)
//   - 0xFFFD ClusterRevision   (the generated definition's)
//
// Commands (Matter §11.19.8):
//
//   - 0x00 OpenCommissioningWindow      (enhanced; verifier-driven)
//   - 0x01 OpenBasicCommissioningWindow (BC feature: served when
//     selected, UnsupportedCommand without it)
//   - 0x02 RevokeCommissioning          (no fields)
//
// The cluster's identity is its generated definition (cluster/spec/
// administratorcommissioning, ADR 0013, from matter.js
// administrator-commissioning.element.ts): ids, revision, FeatureMap, the
// attribute and command lists, the write statuses and the invoke
// privileges. The window state, the PAKE checks, the session and
// fail-safe gates and the [WindowController] port stay here.
// OpenCommissioningWindow keeps the bridge's hand-written decoder into
// [OpenWindowParams], the struct the WindowController port takes
// (notes/parity/by_design.md BD-Matter-AdminCommissioning-OpenWindowParams).
const (
	matterClusterAdminCommissioning = admdef.ClusterID

	matterAttrAdmCommWindowStatus    = admdef.AttrWindowStatus
	matterAttrAdmCommAdminFabric     = admdef.AttrAdminFabricIndex
	matterAttrAdmCommAdminVendorID   = admdef.AttrAdminVendorId
	matterAttrAdmCommFeatureMap      = spec.AttrFeatureMap
	matterAttrAdmCommClusterRevision = spec.AttrClusterRevision

	matterCmdAdmCommOpenWindow = admdef.CmdOpenCommissioningWindow
	// maxDiscriminator is the 12-bit discriminator's upper bound; above
	// it OpenCommissioningWindow is INVALID_COMMAND (matter.js
	// AdministratorCommissioningServer.ts:46, :92-97 at db021da0).
	maxDiscriminator                = 0xFFF
	matterCmdAdmCommOpenBasicWindow = admdef.CmdOpenBasicCommissioningWindow
	matterCmdAdmCommRevoke          = admdef.CmdRevokeCommissioning

	admCommClusterRevision = admdef.Revision
)

// admCommInst is the definition bound to what the server serves without
// the Basic feature: OpenCommissioningWindow and RevokeCommissioning are
// accepted and OpenBasicCommissioningWindow is not. admCommInstBasic is the
// same definition with BC (FeatureMap bit 0), which admits
// OpenBasicCommissioningWindow and the BasicWindowOpen status
// (administrator-commissioning.element.ts:23, :43, :55 at db021da0).
var (
	admCommInst      = mustAdmCommInstance(0)
	admCommInstBasic = mustAdmCommInstance(uint32(admdef.FeatureBasic))
)

func mustAdmCommInstance(features uint32) *specserver.Elements {
	inst, err := specserver.NewElements(admdef.Definition, specserver.Selection{Features: features})
	if err != nil {
		panic(fmt.Sprintf("wire: AdministratorCommissioning: %v", err))
	}
	return inst
}

// CommissioningWindowStatus mirrors the Matter §11.19.6.1 enum.
type CommissioningWindowStatus uint8

// CommissioningWindowStatus values.
const (
	// WindowStatusClosed — no commissioning window open.
	WindowStatusClosed CommissioningWindowStatus = 0
	// WindowStatusEnhanced — enhanced (verifier-driven) window open.
	WindowStatusEnhanced CommissioningWindowStatus = 1
	// WindowStatusBasic — basic-commissioning-method window open.
	WindowStatusBasic CommissioningWindowStatus = 2
)

// WindowController is the bridge-side surface
// AdministratorCommissioning routes its commands through. The host
// wires this to the bridge's commissioning window
// (bridge.CommissioningWindow, whose OpenWindow opens it) — the
// cluster server itself owns no PASE / verifier state.
//
// CurrentWindow returns the live status the cluster reports back via
// [AdministratorCommissioning.MatterRead]. Open / Revoke drive the
// state transition; both return spec-mapped Status codes (encoded as
// errors here — the bridge's invoke dispatcher converts them to the
// Matter wire status).
type WindowController interface {
	CurrentWindow() WindowStatusSnapshot
	OpenWindow(ctx context.Context, params OpenWindowParams) error
	RevokeWindow(ctx context.Context) error
}

// AnyWindowReporter is the optional capability of a [WindowController]
// that also tracks a commissioning window the node opened itself — one
// WindowStatus does not report. RevokeCommissioning closes such a window
// instead of answering WindowNotOpen. bridge.CommissioningWindow implements
// it.
type AnyWindowReporter interface {
	// IsOpen reports whether any commissioning window is open, the node's
	// own included.
	IsOpen() bool
}

// WindowStatusSnapshot captures every attribute the cluster's read
// side surfaces. AdminFabricIsNull / AdminVendorIsNull encode "not
// applicable" (Matter NULL TLV) — controllers expect both to be null
// while no window is open or the window was opened by a non-fabric
// (commissioning-mode) caller.
type WindowStatusSnapshot struct {
	Status            CommissioningWindowStatus
	AdminFabricIndex  datatype.FabricIndex
	AdminFabricIsNull bool
	AdminVendorID     datatype.VendorID
	AdminVendorIsNull bool
}

// OpenWindowParams are the fields decoded from the §11.19.8.1
// OpenCommissioningWindow command. The cluster passes them through
// verbatim; the bridge implementation owns verifier validation +
// timeout scheduling.
//
// AdminFabricIndex / AdminVendorID are populated by the cluster server
// from the IM dispatcher's fabric context so the bridge can reflect
// them back via [AdministratorCommissioning.MatterRead]. Mirrors
// matter.js AdministratorCommissioningServer.ts:200 at db021da0
// `this.state.adminFabricIndex = adminFabric.fabricIndex`.
type OpenWindowParams struct {
	CommissioningTimeoutSeconds uint16
	PAKEPasscodeVerifier        []byte
	Discriminator               uint16
	Iterations                  uint32
	Salt                        []byte
	// AdminFabricIndex is the FabricIndex of the admin that opened the
	// window, derived from im.FabricFilterFromContext in MatterInvoke.
	// Zero means "not set" (e.g. opened before commissioning).
	AdminFabricIndex datatype.FabricIndex
	// AdminVendorID is the vendor ID of the admin fabric, derived from
	// the fabric's rootVendorId. Zero when not set.
	AdminVendorID datatype.VendorID
	// IsBasicWindow indicates the window was opened via
	// OpenBasicCommissioningWindow (BC feature). When false (default)
	// the window is Enhanced (verifier-based).
	IsBasicWindow bool
	// IsUncommissioned, when true, indicates the bridge has no fabrics
	// installed yet (FabricCount == 0). The timeout upper bound extends
	// from 900 s to 172 800 s (48 h) per Matter §11.19.8.1 — matching
	// chip CommissioningWindowManager.cpp::MaxCommissioningTimeout().
	// The server sets this field itself before calling OpenWindow: true
	// when its FabricCounter ([AdministratorCommissioning.SetFabricCounter])
	// answers 0. Both open paths refuse a session without a fabric first,
	// so it is true only when the counter does not count the session's
	// fabric. Defaults to false (commissioned), which applies the standard
	// 900-s cap.
	IsUncommissioned bool
	// JointFabric opens the window as a Joint Fabric administrator's
	// joint commissioning window: an enhanced window advertised CM=3
	// (connectedhomeip CommissioningWindowManager.cpp:413-419, :491 at
	// 6170af84). The JointFabricAdministrator server sets it.
	JointFabric bool
}

// AdministratorCommissioning is the cluster server.
type AdministratorCommissioning struct {
	// mu guards controller, fabricCounter, isFailSafeArmed and vendorResolver.
	mu             sync.RWMutex
	controller     WindowController
	vendorResolver VendorIDResolver
	fabricCounter  FabricCounter
	// isFailSafeArmed is an optional hook the daemon wires from
	// GeneralCommissioning.FailSafeArmed. When non-nil it is called
	// before OpenCommissioningWindow to enforce the "FailSafe must be
	// fully disarmed" pre-condition per chip
	// AdministratorCommissioningLogic.cpp:53 (OpenCommissioningWindow) and
	// :94 (OpenBasicCommissioningWindow) at 6170af84:
	// VerifyOrReturnError(IsFailSafeFullyDisarmed(), Busy).
	isFailSafeArmed func() bool

	// versionMu guards lastSnapshot.
	versionMu    sync.Mutex
	version      contract.DataVersionTracker
	lastSnapshot string

	// basic is the Basic feature (BC): set at construction, read-only after.
	basic bool
}

// AdministratorCommissioningConfig selects the cluster's features.
type AdministratorCommissioningConfig struct {
	// BasicCommissioning serves the Basic feature (BC, FeatureMap bit 0):
	// an administrator's OpenBasicCommissioningWindow opens a window
	// against the node's configured passcode, status BasicWindowOpen.
	// matter.js serves it only through AdministratorCommissioningServer
	// .with("Basic") (AdministratorCommissioningServer.ts:59-61, :115-127
	// at db021da0); off by default here too.
	BasicCommissioning bool
}

// VendorIDResolver returns the rootVendorId of a fabric. The daemon
// wires this to the fabric store so a Multi-Admin OpenCommissioningWindow
// over CASE reflects the calling admin's VendorID in AdminVendorId per
// matter.js AdministratorCommissioningServer.ts:201 at db021da0
// (`adminFabric.rootVendorId`). Return 0 if the fabric is unknown.
type VendorIDResolver func(ctx context.Context, fabricIndex datatype.FabricIndex) datatype.VendorID

// FabricCounter is an optional hook the daemon wires to the fabric store
// so AdministratorCommissioning can determine whether the bridge has any
// fabrics installed before opening a commissioning window. When
// FabricCount returns 0 the bridge is uncommissioned and the 48-h timeout
// upper bound applies per Matter §11.19.8.1.
type FabricCounter func(ctx context.Context) (int, error)

// MatterDataVersion implements [contract.ClusterDataVersion]. The window
// state lives in the controller, which changes it without a write this
// server sees, so the version is derived from the content the way
// cluster/core Descriptor derives its own: it advances whenever the
// observed window snapshot differs from the last one. Without a version the
// cluster answered every read with the sentinel, which a controller's
// DataVersionFilter can never match.
func (a *AdministratorCommissioning) MatterDataVersion() datatype.DataVersion {
	a.mu.RLock()
	c := a.controller
	a.mu.RUnlock()
	var snap WindowStatusSnapshot
	if c != nil {
		snap = c.CurrentWindow()
	}
	rendered := fmt.Sprintf("%+v", snap)
	a.versionMu.Lock()
	defer a.versionMu.Unlock()
	if a.lastSnapshot != "" && a.lastSnapshot != rendered {
		a.version.Bump()
	}
	a.lastSnapshot = rendered
	return a.version.Current()
}

// NewAdministratorCommissioning constructs the cluster with no
// controller wired — every command answers FAILURE with the cluster status
// Busy until the daemon plumbs a [WindowController] in via
// [SetController].
func NewAdministratorCommissioning() *AdministratorCommissioning {
	return NewAdministratorCommissioningWith(AdministratorCommissioningConfig{})
}

// NewAdministratorCommissioningWith constructs the cluster with cfg's
// features and no controller wired (see [NewAdministratorCommissioning]).
func NewAdministratorCommissioningWith(cfg AdministratorCommissioningConfig) *AdministratorCommissioning {
	return &AdministratorCommissioning{basic: cfg.BasicCommissioning}
}

// BasicCommissioning reports whether the Basic feature (BC) is served.
func (a *AdministratorCommissioning) BasicCommissioning() bool { return a.basic }

// instance is the definition instance of the served feature set.
func (a *AdministratorCommissioning) instance() *specserver.Elements {
	if a.basic {
		return admCommInstBasic
	}
	return admCommInst
}

// SetController wires the bridge-side window controller. Pass nil to
// detach (commands then answer FAILURE with the cluster status Busy).
func (a *AdministratorCommissioning) SetController(c WindowController) {
	a.mu.Lock()
	a.controller = c
	a.mu.Unlock()
}

// SetVendorIDResolver wires the fabric-store-backed VendorID lookup so
// Multi-Admin OpenCommissioningWindow invocations over CASE populate
// AdminVendorId from the calling admin's fabric record. Pass nil to
// detach (AdminVendorId then stays null in that path).
func (a *AdministratorCommissioning) SetVendorIDResolver(r VendorIDResolver) {
	a.mu.Lock()
	a.vendorResolver = r
	a.mu.Unlock()
}

// SetFabricCounter wires the fabric-store FabricCount query used to
// determine whether the bridge is uncommissioned before opening a window.
// Pass nil to detach (FabricCount then defaults to 1, applying the 900-s
// cap, which is the safe fallback for a bridge that may already be paired).
func (a *AdministratorCommissioning) SetFabricCounter(fc FabricCounter) {
	a.mu.Lock()
	a.fabricCounter = fc
	a.mu.Unlock()
}

// SetIsFailSafeArmed wires the FailSafe-armed accessor from
// GeneralCommissioning.FailSafeArmed so OpenCommissioningWindow can
// enforce the pre-condition that the FailSafe window is fully disarmed
// before a new commissioning window may be opened. Pass nil to detach
// (the check is then skipped — safe for test setups).
func (a *AdministratorCommissioning) SetIsFailSafeArmed(fn func() bool) {
	a.mu.Lock()
	a.isFailSafeArmed = fn
	a.mu.Unlock()
}

// MatterClusterID identifies the cluster.
func (a *AdministratorCommissioning) MatterClusterID() datatype.ClusterID {
	return matterClusterAdminCommissioning
}

// MinInvokePrivilege implements [contract.ClusterCommandInvokePrivilege]:
// every command carries access "A T" (Administer) in the definition;
// any other id answers Operate.
func (a *AdministratorCommissioning) MinInvokePrivilege(cmdID datatype.CommandID) uint8 {
	return a.instance().MinInvokePrivilege(cmdID)
}

// MatterRead resolves attribute reads.
func (a *AdministratorCommissioning) MatterRead(attrID datatype.AttributeID) (any, bool) {
	a.mu.RLock()
	c := a.controller
	a.mu.RUnlock()

	var snap WindowStatusSnapshot
	if c != nil {
		snap = c.CurrentWindow()
	} else {
		snap = WindowStatusSnapshot{
			Status:            WindowStatusClosed,
			AdminFabricIsNull: true,
			AdminVendorIsNull: true,
		}
	}

	switch attrID {
	case matterAttrAdmCommWindowStatus:
		return uint8(snap.Status), true
	case matterAttrAdmCommAdminFabric:
		if snap.AdminFabricIsNull {
			// Caller (bridge wire encoder) interprets a nil any as
			// "encode TLV null" — see AttributeValueWriter implementations.
			return nil, true
		}
		return snap.AdminFabricIndex, true
	case matterAttrAdmCommAdminVendorID:
		if snap.AdminVendorIsNull {
			return nil, true
		}
		return snap.AdminVendorID, true
	case matterAttrAdmCommFeatureMap, matterAttrAdmCommClusterRevision:
		// FeatureMap bit 0 (BC) only with [AdministratorCommissioningConfig]
		// .BasicCommissioning; enhanced commissioning needs no feature bit.
		return a.instance().ReadGlobal(attrID)
	default:
		return nil, false
	}
}

// MatterWrite rejects every attribute write — every attribute is access
// "R V", so a served one answers UNSUPPORTED_WRITE and any other
// UNSUPPORTED_ATTRIBUTE, as the definition judges them (matter.js
// AttributeWriteResponse).
func (a *AdministratorCommissioning) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) error {
	_, err := a.instance().ValidateWrite(attrID, value, nil)
	return err
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// server stores no written value, so no write changes it.
func (a *AdministratorCommissioning) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return false, a.MatterWrite(ctx, attrID, value)
}

// assertNoCommissioningInProgress is Busy while the fail-safe is armed
// or an administrator's window is open, and without a controller to
// open one. Mirrors matter.js
// AdministratorCommissioningServer.ts:213-221 at db021da0
// (#assertNoCommissioningInProgress: isFailsafeArmed, then
// isAdministratorWindowOpen).
func assertNoCommissioningInProgress(c WindowController, failSafeCheck func() bool) error {
	if failSafeCheck != nil && failSafeCheck() {
		return errAdmCommBusy
	}
	if c == nil {
		return errAdmCommBusy
	}
	if c.CurrentWindow().Status != WindowStatusClosed {
		return errAdmCommBusy
	}
	return nil
}

// MatterInvoke routes the OpenCommissioningWindow / RevokeCommissioning
// commands.
func (a *AdministratorCommissioning) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	a.mu.RLock()
	c := a.controller
	vr := a.vendorResolver
	fc := a.fabricCounter
	failSafeCheck := a.isFailSafeArmed
	a.mu.RUnlock()

	switch cmdID {
	case matterCmdAdmCommOpenWindow:
		params, ok := openWindowParams(fields)
		if !ok {
			return nil, errAdmCommInvalidFields
		}
		// The check order of matter.js's openCommissioningWindow
		// (AdministratorCommissioningServer.ts:70-97 at db021da0, #4878):
		// the administrator's fabric first — a session without one (PASE
		// before AddNOC) answers PAKEParameterError as chip does
		// (#adminFabric, :164-177) — then Busy for an armed fail-safe or
		// an administrator's open window (#assertNoCommissioningInProgress,
		// :213-221), then the PAKE parameters (:82-90, each
		// PAKEParameterError), then the timeout (INVALID_COMMAND,
		// #windowTimeout :223-235) and the discriminator (:92-97,
		// INVALID_COMMAND). Ours checks the discriminator here and the
		// timeout in the controller's OpenWindow, bound to the commissioned
		// state — both INVALID_COMMAND, so the order between the two is not
		// observable. A malformed-and-busy request surfaces Busy, not the
		// parameter error.
		_, fabIdx := im.FabricFilterFromContext(ctx)
		if fabIdx == 0 {
			return nil, fmt.Errorf("%w: opening a commissioning window requires a session on a fabric", errAdmCommPakeParameter)
		}
		if err := assertNoCommissioningInProgress(c, failSafeCheck); err != nil {
			return nil, err
		}
		if n := len(params.PAKEPasscodeVerifier); n != pakeVerifierBytes {
			return nil, fmt.Errorf("%w: PAKEPasscodeVerifier length=%d, want %d", errAdmCommPakeParameter, n, pakeVerifierBytes)
		}
		if params.Iterations < pakeIterationsMin || params.Iterations > pakeIterationsMax {
			return nil, fmt.Errorf("%w: Iterations=%d not in [%d, %d]", errAdmCommPakeParameter, params.Iterations, pakeIterationsMin, pakeIterationsMax)
		}
		if n := len(params.Salt); n < pakeSaltMinBytes || n > pakeSaltMaxBytes {
			return nil, fmt.Errorf("%w: Salt length=%d not in [%d, %d]", errAdmCommPakeParameter, n, pakeSaltMinBytes, pakeSaltMaxBytes)
		}
		if params.Discriminator > maxDiscriminator {
			return nil, fmt.Errorf("%w: Discriminator %d exceeds the maximum of %d", errAdmCommInvalidFields, params.Discriminator, maxDiscriminator)
		}
		// Populate AdminFabricIndex from IM dispatcher context per
		// Matter §11.19.5.2 and matter.js
		// AdministratorCommissioningServer.ts:200 at db021da0
		// `this.state.adminFabricIndex = adminFabric.fabricIndex`.
		// AdminVendorID comes from the daemon-wired VendorIDResolver
		// (fabric store lookup; matter.js :201 takes the admin fabric's
		// rootVendorId). A session without a fabric never gets here — it
		// was refused above (#adminFabric) — so fabIdx is never 0; a
		// VendorID left at zero (no resolver wired, or one that answers
		// 0) is what the bridge controller surfaces as AdminVendorIsNull.
		params.AdminFabricIndex = fabIdx
		if vr != nil && params.AdminVendorID == 0 {
			params.AdminVendorID = vr(ctx, fabIdx)
		}
		// Determine whether the bridge is uncommissioned (FabricCount == 0)
		// so the window controller applies the 48-h timeout upper bound for
		// a first-time pairing scenario per Matter §11.19.8.1. Default to
		// false (commissioned, 900-s cap) when no counter is wired.
		if fc != nil {
			if n, err := fc(ctx); err == nil && n == 0 {
				params.IsUncommissioned = true
			}
		}
		if err := c.OpenWindow(ctx, params); err != nil {
			return nil, err
		}
		return nil, nil
	case matterCmdAdmCommOpenBasicWindow:
		return a.openBasicWindow(ctx, fields, c, vr, fc, failSafeCheck)
	case matterCmdAdmCommRevoke:
		if c == nil {
			return nil, errAdmCommBusy
		}
		// Matter §11.19.8.3 Step 1 closes any active PASE session
		// unconditionally; Step 2 fails the command with kWindowNotOpen
		// (cluster-specific 0x04) if no window is open. Snapshot the
		// window state BEFORE calling RevokeWindow so the PASE close still
		// fires when the window is already closed — matter.js
		// AdministratorCommissioningServer.ts:140-147 + chip
		// AdministratorCommissioningLogic.cpp:108-119.
		//
		// A window the node opened itself counts as open although
		// WindowStatus reads WindowNotOpen for it (matter.js
		// revokeCommissioning consults DeviceCommissioner.windowStatus,
		// 9397828d): a controller that reports it through
		// [AnyWindowReporter] has it closed here, not answered
		// WindowNotOpen.
		wasOpen := c.CurrentWindow().Status != WindowStatusClosed
		if r, ok := c.(AnyWindowReporter); ok {
			wasOpen = r.IsOpen()
		}
		if err := c.RevokeWindow(ctx); err != nil {
			return nil, err
		}
		if !wasOpen {
			return nil, ErrAdmCommWindowNotOpen
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("%w: 0x%02X", errAdmCommUnsupportedCommand, cmdID)
	}
}

// MatterReportable lists the attributes that emit Matter reports.
// WindowStatus changes whenever a commissioning window opens / closes;
// AdminFabricIndex + AdminVendorId track the active commissioner.
func (a *AdministratorCommissioning) MatterReportable() []datatype.AttributeID {
	return []datatype.AttributeID{
		matterAttrAdmCommWindowStatus,
		matterAttrAdmCommAdminFabric,
		matterAttrAdmCommAdminVendorID,
	}
}

// MatterAttributes lists the AdministratorCommissioning (0x003C)
// attributes, all mandatory: WindowStatus, AdminFabricIndex,
// AdminVendorId. The globals are the dispatcher's.
func (a *AdministratorCommissioning) MatterAttributes() []datatype.AttributeID {
	return a.instance().MatterAttributes()
}

// openBasicWindow is OpenBasicCommissioningWindow (BC), MatterInvoke's
// case split out with the collaborators it read under the lock.
func (a *AdministratorCommissioning) openBasicWindow(ctx context.Context, fields any, c WindowController, vr VendorIDResolver,
	fc FabricCounter, failSafeCheck func() bool,
) (any, error) {
	if !a.basic {
		// Without the BC feature the command is UnsupportedCommand
		// (conformance "BC", administrator-commissioning.element.ts:43).
		return nil, errAdmCommUnsupportedCommand
	}
	timeout, ok := openBasicWindowTimeout(fields)
	if !ok {
		return nil, errAdmCommInvalidFields
	}
	// The basic window takes the enhanced window's gates minus the
	// PAKE parameters it does not carry: a session on a fabric
	// (PAKEParameterError without one), no armed fail-safe and no open
	// administrator window (Busy), a controller; the window's own
	// timeout bounds are the controller's
	// (bridge.CommissioningWindow.OpenWindow), as matter.js's
	// openBasicCommissioningWindow runs #adminFabric and
	// #assertNoCommissioningInProgress like openCommissioningWindow
	// (AdministratorCommissioningServer.ts:116-127, :164-177, :213-221
	// at db021da0) and opens through DeviceCommissioner
	// .allowBasicCommissioning with the node's own passcode.
	_, fabIdx := im.FabricFilterFromContext(ctx)
	if fabIdx == 0 {
		return nil, fmt.Errorf("%w: opening a commissioning window requires a session on a fabric", errAdmCommPakeParameter)
	}
	if err := assertNoCommissioningInProgress(c, failSafeCheck); err != nil {
		return nil, err
	}
	params := OpenWindowParams{
		CommissioningTimeoutSeconds: timeout,
		IsBasicWindow:               true,
		AdminFabricIndex:            fabIdx,
	}
	if vr != nil {
		params.AdminVendorID = vr(ctx, fabIdx)
	}
	if fc != nil {
		if n, err := fc(ctx); err == nil && n == 0 {
			params.IsUncommissioned = true
		}
	}
	if err := c.OpenWindow(ctx, params); err != nil {
		return nil, err
	}
	return nil, nil
}

// openWindowParams takes the OpenCommissioningWindow fields: the
// [OpenWindowParams] the bridge decodes, by value or pointer, or the
// generated request a caller in process may hand over.
func openWindowParams(fields any) (OpenWindowParams, bool) {
	switch f := fields.(type) {
	case OpenWindowParams:
		return f, true
	case *OpenWindowParams:
		if f != nil {
			return *f, true
		}
	case admdef.OpenCommissioningWindowRequest:
		return OpenWindowParams{
			CommissioningTimeoutSeconds: f.CommissioningTimeout,
			PAKEPasscodeVerifier:        f.PakePasscodeVerifier,
			Discriminator:               f.Discriminator,
			Iterations:                  f.Iterations,
			Salt:                        f.Salt,
		}, true
	case *admdef.OpenCommissioningWindowRequest:
		if f != nil {
			return openWindowParams(*f)
		}
	}
	return OpenWindowParams{}, false
}

// openBasicWindowTimeout reads OpenBasicCommissioningWindow's one field.
func openBasicWindowTimeout(fields any) (uint16, bool) {
	switch f := fields.(type) {
	case admdef.OpenBasicCommissioningWindowRequest:
		return f.CommissioningTimeout, true
	case *admdef.OpenBasicCommissioningWindowRequest:
		if f != nil {
			return f.CommissioningTimeout, true
		}
	case OpenWindowParams:
		return f.CommissioningTimeoutSeconds, true
	case *OpenWindowParams:
		if f != nil {
			return f.CommissioningTimeoutSeconds, true
		}
	}
	return 0, false
}

// Typed error values that implement [im.StatusCodeError]: the dispatcher
// maps them to their status by type.
// Mirrors matter.js AdministratorCommissioningServer.ts
// StatusResponseError usage.

// admCommBusyErr is the typed backing value for [ErrAdmCommBusy].
type admCommBusyErr struct{}

func (admCommBusyErr) Error() string {
	return "wire: AdministratorCommissioning busy (no controller wired)"
}

// MatterStatusCode / MatterClusterStatus: FAILURE with the cluster-specific
// Busy (0x02), as matter.js throws AdministratorCommissioning.BusyError in
// #assertNoCommissioningInProgress (AdministratorCommissioningServer.ts:216-224
// at b25ed960: :218 with a fail-safe armed, :222 with an administrator
// window open) — not the IM-level BUSY.
// TC-CADMIN-1.5 step 14 reads the cluster status from the error.
func (admCommBusyErr) MatterStatusCode() im.StatusCode { return im.StatusFailure }
func (admCommBusyErr) MatterClusterStatus() uint8      { return 0x02 } // Busy

// admCommPakeErr is the typed backing value for [ErrAdmCommPakeParameter].
// Matter §11.19.7.3 mandates a cluster-specific status code for
// PAKEParameterError returned via StatusIB.ClusterStatus alongside
// the generic IM Status code. matter.js packages/model/src/standard/elements/
// administrator-commissioning.element.ts:61 defines PakeParameterError with
// id 0x3. The wire result is Status=Failure(0x01), ClusterStatus=0x03.
type admCommPakeErr struct{}

func (admCommPakeErr) Error() string {
	return "wire: AdministratorCommissioning PAKE parameter out of range"
}
func (admCommPakeErr) MatterStatusCode() im.StatusCode { return im.StatusFailure }
func (admCommPakeErr) MatterClusterStatus() uint8      { return 0x03 } // PAKEParameterError

// admCommWindowNotOpenErr is the typed backing value for
// [ErrAdmCommWindowNotOpen]. Matter §11.19.8.3 Step 2 mandates returning
// a cluster-specific failure when RevokeCommissioning is called while no
// window is open. Both matter.js
// AdministratorCommissioningServer.ts:157-160 at db91886c (throws
// WindowNotOpenError)
// and chip AdministratorCommissioningLogic.cpp:115-119
// (ClusterStatusCode::kWindowNotOpen = 0x04) require ClusterStatus=0x04.
type admCommWindowNotOpenErr struct{}

func (admCommWindowNotOpenErr) Error() string {
	return "wire: AdministratorCommissioning window not open"
}
func (admCommWindowNotOpenErr) MatterStatusCode() im.StatusCode { return im.StatusFailure }
func (admCommWindowNotOpenErr) MatterClusterStatus() uint8      { return 0x04 } // WindowNotOpen

// admCommInvalidFieldsErr is the typed backing value for
// [ErrAdmCommInvalidFields]. A malformed command field is
// InvalidCommand (0x85) per Matter §10.6.7.4 — matter.js
// AdministratorCommissioningServer.ts validates the same fields and
// raises StatusResponseError(InvalidCommand). Typed rather than plain so
// the dispatcher maps it by type instead of by matching prose.
type admCommInvalidFieldsErr struct{}

func (admCommInvalidFieldsErr) Error() string {
	return "wire: AdministratorCommissioning fields malformed"
}
func (admCommInvalidFieldsErr) MatterStatusCode() im.StatusCode { return im.StatusInvalidCommand }

// Compile-time assertions: typed errors satisfy [im.StatusCodeError]
// and (for the cluster-specific paths) [im.MatterClusterStatusError].
var (
	_ im.StatusCodeError          = admCommInvalidFieldsErr{}
	_ im.StatusCodeError          = admCommBusyErr{}
	_ im.MatterClusterStatusError = admCommBusyErr{}
	_ im.StatusCodeError          = admCommPakeErr{}
	_ im.MatterClusterStatusError = admCommPakeErr{}
	_ im.StatusCodeError          = admCommWindowNotOpenErr{}
	_ im.MatterClusterStatusError = admCommWindowNotOpenErr{}
)

// Cluster-side errors. The bridge invoke dispatcher maps these to
// Matter wire status codes:
//
//   - [ErrAdmCommBusy]                → FAILURE, cluster status Busy (0x02)
//   - [ErrAdmCommUnsupportedCommand]  → §10.6.7.4 UnsupportedCommand (0x81)
//   - [ErrAdmCommInvalidFields]       → §10.6.7.4 InvalidCommand   (0x85)
//   - [ErrAdmCommWindowNotOpen]       → §11.19.8.3 WindowNotOpen cluster-specific failure
var (
	errAdmCommBusy               = admCommBusyErr{}
	errAdmCommUnsupportedCommand = im.UnsupportedCommandf("wire: AdministratorCommissioning command unsupported")
	errAdmCommInvalidFields      = admCommInvalidFieldsErr{}
	// errAdmCommPakeParameter mirrors Matter §11.19.7.3
	// PakeParameterError (0x03). Surfaces when OpenCommissioningWindow
	// receives Iterations / Salt / PAKEPasscodeVerifier values outside
	// the spec-mandated ranges.
	errAdmCommPakeParameter = admCommPakeErr{}
	// errAdmCommWindowNotOpen mirrors Matter §11.19.8.3 Step 2 WindowNotOpen
	// cluster-specific failure.
	errAdmCommWindowNotOpen = admCommWindowNotOpenErr{}
)

// ErrAdmCommBusy is exported so a caller can answer the cluster's Busy:
// the dispatcher puts FAILURE with the cluster status Busy (0x02) on the
// wire, not the IM-level BUSY.
var ErrAdmCommBusy im.StatusCodeError = errAdmCommBusy

// ErrAdmCommPakeParameter is exported so the bridge dispatcher can
// translate it into the §11.19.7.3 PakeParameterError (0x03) wire
// status when OpenCommissioningWindow receives invalid PAKE params.
var ErrAdmCommPakeParameter im.StatusCodeError = errAdmCommPakeParameter

// ErrAdmCommWindowNotOpen is exported so the bridge commissioning
// window can return a spec-conformant error when RevokeCommissioning
// is invoked while no window is open. Matter §11.19.8.3 Step 2.
var ErrAdmCommWindowNotOpen im.StatusCodeError = errAdmCommWindowNotOpen

// Matter §11.19.8.1 OpenCommissioningWindow argument ranges. Values
// outside these bounds MUST be rejected with PakeParameterError per
// the spec table 11.19.8.1.2.
const (
	pakeIterationsMin uint32 = 1000   // spec lower bound (Matter §3.10)
	pakeIterationsMax uint32 = 100000 // spec upper bound
	pakeSaltMinBytes         = 16     // spec §3.10.3
	pakeSaltMaxBytes         = 32     // spec §3.10.3
	pakeVerifierBytes        = 97     // spec §3.10.5 — fixed length
)

// MatterAcceptedCommands implements [contract.ClusterCommandLister]:
// OpenCommissioningWindow and RevokeCommissioning, and
// OpenBasicCommissioningWindow (0x01, conformance BC) when the Basic
// feature is selected; without it the command answers UnsupportedCommand.
func (a *AdministratorCommissioning) MatterAcceptedCommands() []datatype.CommandID {
	return a.instance().MatterAcceptedCommands()
}

// MatterGeneratedCommands implements [contract.ClusterCommandLister]:
// none — every command answers with a status.
func (a *AdministratorCommissioning) MatterGeneratedCommands() []datatype.CommandID {
	return a.instance().MatterGeneratedCommands()
}

// Compile-time assertions: [AdministratorCommissioning] satisfies the
// bridge's cluster-server contract, the attribute-lister capability,
// and the command-lister capability.
var (
	_ contract.ClusterServer                 = (*AdministratorCommissioning)(nil)
	_ contract.ClusterAttributeLister        = (*AdministratorCommissioning)(nil)
	_ contract.ClusterCommandLister          = (*AdministratorCommissioning)(nil)
	_ contract.ClusterCommandInvokePrivilege = (*AdministratorCommissioning)(nil)
)
