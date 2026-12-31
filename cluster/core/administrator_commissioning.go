// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
// The commands arrive as their generated requests; what the server makes of
// one for the port, with who asks and how the node stands, is an
// [OpenWindowParams] (notes/parity/by_design.md
// BD-Matter-AdminCommissioning-OpenWindowParams).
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
	// AdministratorCommissioningServer.ts:46, :92-97).
	maxDiscriminator                = 0xFFF
	matterCmdAdmCommOpenBasicWindow = admdef.CmdOpenBasicCommissioningWindow
	matterCmdAdmCommRevoke          = admdef.CmdRevokeCommissioning
)

// admCommInst is the definition bound to what the server serves without
// the Basic feature: OpenCommissioningWindow and RevokeCommissioning are
// accepted and OpenBasicCommissioningWindow is not. admCommInstBasic is the
// same definition with BC (FeatureMap bit 0), which admits
// OpenBasicCommissioningWindow and the BasicWindowOpen status
// (administrator-commissioning.element.ts:23, :43, :55).
var (
	admCommInst      = derived(admdef.Definition, specserver.Selection{})
	admCommInstBasic = derived(admdef.Definition, specserver.Selection{Features: uint32(admdef.FeatureBasic)})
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
// Matter wire status). ctx of CurrentWindow is the read's or the
// command's, with its cancellation.
//
// OnWindowChange registers fn to run after every change of what
// CurrentWindow answers, whoever caused it, and returns the function that
// removes it: the cluster's DataVersion advances from it. fn neither blocks
// nor calls the controller.
type WindowController interface {
	CurrentWindow(ctx context.Context) WindowStatusSnapshot
	OnWindowChange(fn func()) (stop func())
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
	// own included. ctx is the command's, with its cancellation.
	IsOpen(ctx context.Context) bool
}

// WindowStatusSnapshot is every attribute the cluster's read side surfaces.
// The zero value is no window open: WindowStatus WindowNotOpen, the other two
// null.
type WindowStatusSnapshot struct {
	Status admdef.CommissioningWindowStatusEnum
	// AdminFabricIndex and AdminVendorID are the administrator's who opened
	// the window; 0, which names no fabric and no administrator's vendor,
	// reads as null.
	AdminFabricIndex datatype.FabricIndex
	AdminVendorID    datatype.VendorID
}

// WindowKind is what kind of window an administrator opens.
type WindowKind uint8

const (
	// WindowKindEnhanced is OpenCommissioningWindow's, with the verifier
	// [OpenWindowParams] carries.
	WindowKindEnhanced WindowKind = iota
	// WindowKindBasic is OpenBasicCommissioningWindow's (BC feature), with
	// the node's own passcode.
	WindowKindBasic
	// WindowKindJointFabric is a Joint Fabric administrator's joint
	// commissioning window: an enhanced one advertised CM=3 (connectedhomeip
	// src/app/server/CommissioningWindowManager.cpp:456-462 and
	// src/app/server/CommissioningWindowManager.cpp:534 at 043d5633). The
	// JointFabricAdministrator server opens it.
	WindowKindJointFabric
)

// OpenWindowParams is the window a server asks its [WindowController] to
// open: what the command said, who the administrator is and how the node
// stands. The controller owns the timeout's range and schedule.
type OpenWindowParams struct {
	Kind                        WindowKind
	CommissioningTimeoutSeconds uint16
	// PAKEPasscodeVerifier, Discriminator, Iterations and Salt are the
	// verifier an enhanced and a joint window are opened with; unset for a
	// basic one.
	PAKEPasscodeVerifier []byte
	Discriminator        uint16
	Iterations           uint32
	Salt                 []byte
	// AdminFabricIndex is the FabricIndex of the admin that opened the
	// window, derived from contract.SubjectOf(ctx).FabricView in MatterInvoke.
	// Zero means "not set" (e.g. opened before commissioning).
	AdminFabricIndex datatype.FabricIndex
	// AdminVendorID is the vendor ID of the admin fabric, derived from
	// the fabric's rootVendorId. Zero when not set.
	AdminVendorID datatype.VendorID
	// IsUncommissioned, when true, indicates the bridge has no fabrics
	// installed yet (FabricCount == 0). The timeout upper bound extends
	// from 900 s to 172 800 s (48 h) per Matter §11.19.8.1 — matching
	// chip CommissioningWindowManager.cpp::MaxCommissioningTimeout().
	// The server sets this field itself before calling OpenWindow: true
	// when its FabricCounter ([AdministratorCommissioningConfig].FabricCounter)
	// answers 0. Both open paths refuse a session without a fabric first,
	// so it is true only when the counter does not count the session's
	// fabric. Defaults to false (commissioned), which applies the standard
	// 900-s cap.
	IsUncommissioned bool
}

// AdministratorCommissioning is the cluster server.
type AdministratorCommissioning struct {
	// mu guards controller.
	mu         sync.RWMutex
	controller WindowController

	// vendorResolver, fabricCounter and isFailSafeArmed are the
	// configuration's ([AdministratorCommissioningConfig]): set at
	// construction, read-only after.
	vendorResolver  VendorIDResolver
	fabricCounter   FabricCounter
	isFailSafeArmed func() bool

	// version advances with the window ([WindowController].OnWindowChange).
	version contract.DataVersionTracker

	// basic is the Basic feature (BC): set at construction, read-only after.
	basic bool
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements
}

// AdministratorCommissioningConfig is an AdministratorCommissioning
// server's configuration: its features and the reads it answers its
// commands with. Every field is fixed at construction — no setter
// replaces one — and the window the commands open is attached once
// ([AdministratorCommissioning.AttachWindowController]).
type AdministratorCommissioningConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// BasicCommissioning serves the Basic feature (BC, FeatureMap bit 0):
	// an administrator's OpenBasicCommissioningWindow opens a window
	// against the node's configured passcode, status BasicWindowOpen.
	// matter.js's server implements it for every feature set and expects
	// .with to select the features (AdministratorCommissioningServer.ts:58-59,
	// :115-127); the command's conformance is BC
	// (administrator-commissioning.element.ts:43). Off by default here.
	BasicCommissioning bool
	// FailSafeArmed reports whether the fail-safe is armed
	// (GeneralCommissioning.FailSafeArmed): both open commands answer Busy
	// while it is, the "fail-safe fully disarmed" pre-condition of chip
	// AdministratorCommissioningLogic.cpp:53 (OpenCommissioningWindow) and
	// :94 (OpenBasicCommissioningWindow) at 043d5633:
	// VerifyOrReturnError(IsFailSafeFullyDisarmed(), Busy); matter.js
	// takes the commissioner from its environment, so the check always
	// runs (AdministratorCommissioningServer.ts:216-224 at 2fc8945be,
	// DeviceCommissioner.isFailsafeArmed). Required:
	// [NewAdministratorCommissioning] fails without it
	// ([ErrFailSafeProbeMissing]), so no server opens a window over a
	// commissioning in progress or over one whose rollback still runs:
	// chip's fail-safe is busy until its cleanup is over
	// (`IsFailSafeFullyDisarmed`, src/app/FailSafeContext.h:93 at 043d5633),
	// and matter.js's context exists until its rollback is through
	// (`isFailsafeArmed`,
	// packages/protocol/src/protocol/DeviceCommissioner.ts:201-203 at
	// 2fc8945be).
	FailSafeArmed func() bool
	// VendorIDResolver answers the calling administrator's VendorID for
	// AdminVendorId (matter.js AdministratorCommissioningServer.ts:204,
	// adminFabric.rootVendorId). nil leaves AdminVendorId null
	// on that path.
	VendorIDResolver VendorIDResolver
	// FabricCounter counts the node's fabrics: none means uncommissioned,
	// and the window's timeout may then reach 48 h (Matter §11.19.8.1).
	// nil counts one — the 900-s cap, the safe fallback for a node that
	// may already be paired.
	FabricCounter FabricCounter
}

// ErrFailSafeProbeMissing answers [NewAdministratorCommissioning] with
// a configuration whose FailSafeArmed is nil: the open commands' Busy
// pre-condition would be skipped.
var ErrFailSafeProbeMissing = errors.New("core: AdministratorCommissioning: FailSafeArmed is required: without it a window opens over an armed fail-safe")

// ErrWindowControllerAttached answers
// [AdministratorCommissioning.AttachWindowController] with another
// controller than the one attached: the first stays.
var ErrWindowControllerAttached = errors.New("core: AdministratorCommissioning: a window controller is attached already; it is not replaced")

// VendorIDResolver returns the rootVendorId of a fabric. The daemon
// wires this to the fabric store so a Multi-Admin OpenCommissioningWindow
// over CASE reflects the calling admin's VendorID in AdminVendorId per
// matter.js AdministratorCommissioningServer.ts:204
// (`adminFabric.rootVendorId`). Return 0 if the fabric is unknown.
type VendorIDResolver func(ctx context.Context, fabricIndex datatype.FabricIndex) datatype.VendorID

// FabricCounter is an optional hook the daemon wires to the fabric store
// so AdministratorCommissioning can determine whether the bridge has any
// fabrics installed before opening a commissioning window. When
// FabricCount returns 0 the bridge is uncommissioned and the 48-h timeout
// upper bound applies per Matter §11.19.8.1.
type FabricCounter func(ctx context.Context) (int, error)

// MatterDataVersion implements [contract.ClusterDataVersion]. The window is
// the controller's state, which moves without a write this server sees, so
// the version advances when the controller tells of a change.
func (a *AdministratorCommissioning) MatterDataVersion() datatype.DataVersion {
	return a.version.Current()
}

// NewAdministratorCommissioning returns the server with cfg, or
// [ErrFailSafeProbeMissing] when cfg.FailSafeArmed is nil. Until a
// window controller is attached ([AdministratorCommissioning.AttachWindowController])
// every command answers FAILURE with the cluster status Busy.
func NewAdministratorCommissioning(cfg AdministratorCommissioningConfig) (*AdministratorCommissioning, error) {
	if err := versiondef.Check(cfg.Version, "core.AdministratorCommissioningConfig"); err != nil {
		return nil, err
	}
	if cfg.FailSafeArmed == nil {
		return nil, ErrFailSafeProbeMissing
	}
	bound := admCommInst
	if cfg.BasicCommissioning {
		bound = admCommInstBasic
	}
	inst, err := bound.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	return &AdministratorCommissioning{
		inst:            inst,
		basic:           cfg.BasicCommissioning,
		vendorResolver:  cfg.VendorIDResolver,
		fabricCounter:   cfg.FabricCounter,
		isFailSafeArmed: cfg.FailSafeArmed,
	}, nil
}

// BasicCommissioning reports whether the Basic feature (BC) is served.
func (a *AdministratorCommissioning) BasicCommissioning() bool { return a.basic }

// AttachWindowController attaches the window the commands open, revoke
// and read: the bridge's commissioning window. It is attached once — the
// same controller again is a no-op, another one is
// [ErrWindowControllerAttached] and nil an error, and the attached one
// stays — so no later caller detaches the window or puts another in its
// place.
func (a *AdministratorCommissioning) AttachWindowController(c WindowController) error {
	if c == nil {
		return errors.New("core: AdministratorCommissioning: AttachWindowController: nil controller")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.controller == nil:
		a.controller = c
		// The window stays attached for the server's life, and so does this.
		c.OnWindowChange(func() { a.version.Bump() })
		return nil
	case samePort(a.controller, c):
		return nil
	default:
		return ErrWindowControllerAttached
	}
}

// MatterRead resolves attribute reads.
func (a *AdministratorCommissioning) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	a.mu.RLock()
	c := a.controller
	a.mu.RUnlock()

	var snap WindowStatusSnapshot
	if c != nil {
		snap = c.CurrentWindow(ctx)
	}

	switch attrID {
	case matterAttrAdmCommWindowStatus:
		return uint8(snap.Status), true
	case matterAttrAdmCommAdminFabric:
		if snap.AdminFabricIndex == 0 {
			// Caller (bridge wire encoder) interprets a nil any as
			// "encode TLV null" — see AttributeValueWriter implementations.
			return nil, true
		}
		return snap.AdminFabricIndex, true
	case matterAttrAdmCommAdminVendorID:
		if snap.AdminVendorID == 0 {
			return nil, true
		}
		return snap.AdminVendorID, true
	case matterAttrAdmCommFeatureMap, matterAttrAdmCommClusterRevision:
		// FeatureMap bit 0 (BC) only with [AdministratorCommissioningConfig]
		// .BasicCommissioning; enhanced commissioning needs no feature bit.
		return a.inst.ReadGlobal(attrID)
	default:
		return nil, false
	}
}

// MatterWrite rejects every attribute write — every attribute is access
// "R V", so a served one answers UNSUPPORTED_WRITE and any other
// UNSUPPORTED_ATTRIBUTE, as the definition judges them (matter.js
// AttributeWriteResponse).
func (a *AdministratorCommissioning) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := a.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// assertNoCommissioningInProgress is Busy while the fail-safe is armed
// or an administrator's window is open, and without a controller to
// open one. Mirrors matter.js
// AdministratorCommissioningServer.ts:216-224 at 2fc8945be
// (#assertNoCommissioningInProgress: isFailsafeArmed, then
// isAdministratorWindowOpen). The probe is called without the server's
// lock. A server without a probe — the zero value, which
// [NewAdministratorCommissioning] never returns — answers Busy: the
// pre-condition fails closed.
func assertNoCommissioningInProgress(ctx context.Context, c WindowController, failSafeCheck func() bool) error {
	if failSafeCheck == nil || failSafeCheck() {
		return ErrAdmCommBusy
	}
	if c == nil {
		return ErrAdmCommBusy
	}
	if c.CurrentWindow(ctx).Status != admdef.CommissioningWindowStatusWindowNotOpen {
		return ErrAdmCommBusy
	}
	return nil
}

// MatterInvoke routes the OpenCommissioningWindow / RevokeCommissioning
// commands.
func (a *AdministratorCommissioning) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	a.mu.RLock()
	c := a.controller
	a.mu.RUnlock()

	switch cmdID {
	case matterCmdAdmCommOpenWindow:
		req, ok := admCommRequest[admdef.OpenCommissioningWindowRequest](fields)
		if !ok {
			return nil, errAdmCommInvalidFields
		}
		return nil, a.openWindow(ctx, c, OpenWindowParams{
			Kind:                        WindowKindEnhanced,
			CommissioningTimeoutSeconds: req.CommissioningTimeout,
			PAKEPasscodeVerifier:        req.PakePasscodeVerifier,
			Discriminator:               req.Discriminator,
			Iterations:                  req.Iterations,
			Salt:                        req.Salt,
		})
	case matterCmdAdmCommOpenBasicWindow:
		if !a.basic {
			// Without the BC feature the command is UnsupportedCommand
			// (conformance "BC", administrator-commissioning.element.ts:43).
			return nil, errAdmCommUnsupportedCommand
		}
		req, ok := admCommRequest[admdef.OpenBasicCommissioningWindowRequest](fields)
		if !ok {
			return nil, errAdmCommInvalidFields
		}
		return nil, a.openWindow(ctx, c, OpenWindowParams{Kind: WindowKindBasic, CommissioningTimeoutSeconds: req.CommissioningTimeout})
	case matterCmdAdmCommRevoke:
		if c == nil {
			return nil, ErrAdmCommBusy
		}
		// Matter §11.19.8.3 Step 1 closes any active PASE session
		// unconditionally; Step 2 fails the command with kWindowNotOpen
		// (cluster-specific 0x04) if no window is open. Snapshot the
		// window state BEFORE calling RevokeWindow so the PASE close still
		// fires when the window is already closed — matter.js
		// AdministratorCommissioningServer.ts:137-161 at 2fc8945be + chip
		// AdministratorCommissioningLogic.cpp:113-121 at 043d5633.
		//
		// The node's own window is an open one here, although
		// WindowStatus reads WindowNotOpen for it (matter.js
		// revokeCommissioning consults DeviceCommissioner.windowStatus,
		// AdministratorCommissioningServer.ts:139-141 at 2fc8945be): a controller that reports it through
		// [AnyWindowReporter] has it closed here, not answered
		// WindowNotOpen.
		wasOpen := c.CurrentWindow(ctx).Status != admdef.CommissioningWindowStatusWindowNotOpen
		if r, ok := c.(AnyWindowReporter); ok {
			wasOpen = r.IsOpen(ctx)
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

// openWindow opens the window params asks for, for both open commands: params
// carries the command's own fields and its kind, everything else is set here.
//
// The check order is matter.js's openCommissioningWindow
// (AdministratorCommissioningServer.ts:70-113 at 2fc8945be, #4878): the
// administrator's fabric first — a session without one (PASE before AddNOC)
// answers PAKEParameterError as chip does (#adminFabric, :171-180) — then
// Busy for an armed fail-safe or an administrator's open window
// (#assertNoCommissioningInProgress, :216-224), then the PAKE parameters
// (:82-90, each PAKEParameterError), then the timeout (INVALID_COMMAND,
// #windowTimeout called at :91, :229-239) and the discriminator (:92-97,
// INVALID_COMMAND). Ours checks the discriminator here and the timeout in the
// controller's OpenWindow, bound to the commissioned state — both
// INVALID_COMMAND, so the order between the two is not observable. A
// malformed-and-busy request surfaces Busy, not the parameter error. A basic
// window, for which the node's own passcode serves, has the first two gates
// and no PAKE parameters (openBasicCommissioningWindow, :116-127).
func (a *AdministratorCommissioning) openWindow(ctx context.Context, c WindowController, params OpenWindowParams) error {
	fabIdx, _, _ := contract.SubjectOf(ctx).FabricView() // a peer's fabric only
	if fabIdx == 0 {
		return fmt.Errorf("%w: the session is on no fabric, so it opens no commissioning window", ErrAdmCommPakeParameter)
	}
	if err := assertNoCommissioningInProgress(ctx, c, a.isFailSafeArmed); err != nil {
		return err
	}
	if params.Kind != WindowKindBasic {
		if err := checkVerifierParams(params); err != nil {
			return err
		}
	}
	// The administrator is the session's fabric and its vendor, always
	// (AdministratorCommissioningServer.ts:203-204). A vendor of 0 — no
	// resolver, or one that knows none — reads as a null AdminVendorId.
	params.AdminFabricIndex = fabIdx
	if a.vendorResolver != nil {
		params.AdminVendorID = a.vendorResolver(ctx, fabIdx)
	}
	// Without a fabric the window may stay open for 48 h (Matter
	// §11.19.8.1); no counter, or one that fails, counts as commissioned.
	if a.fabricCounter != nil {
		n, err := a.fabricCounter(ctx)
		params.IsUncommissioned = err == nil && n == 0
	}
	return c.OpenWindow(ctx, params)
}

// checkVerifierParams holds the fields of OpenCommissioningWindow a verifier
// is made of, and its discriminator, to their ranges.
func checkVerifierParams(params OpenWindowParams) error {
	if n := len(params.PAKEPasscodeVerifier); n != pakeVerifierBytes {
		return fmt.Errorf("%w: PAKEPasscodeVerifier length=%d, want %d", ErrAdmCommPakeParameter, n, pakeVerifierBytes)
	}
	if params.Iterations < pakeIterationsMin || params.Iterations > pakeIterationsMax {
		return fmt.Errorf("%w: Iterations=%d not in [%d, %d]", ErrAdmCommPakeParameter, params.Iterations, pakeIterationsMin, pakeIterationsMax)
	}
	if n := len(params.Salt); n < pakeSaltMinBytes || n > pakeSaltMaxBytes {
		return fmt.Errorf("%w: Salt length=%d not in [%d, %d]", ErrAdmCommPakeParameter, n, pakeSaltMinBytes, pakeSaltMaxBytes)
	}
	if params.Discriminator > maxDiscriminator {
		return fmt.Errorf("%w: Discriminator %d exceeds the maximum of %d", errAdmCommInvalidFields, params.Discriminator, maxDiscriminator)
	}
	return nil
}

// admCommRequest is the command's generated request, handed over by value or
// by pointer; false for anything else, a nil pointer included.
func admCommRequest[T any](fields any) (req T, ok bool) {
	switch f := fields.(type) {
	case *T:
		if f != nil {
			return *f, true
		}
	case T:
		return f, true
	}
	return req, false
}

// The statuses the commands answer beside the controller's own, each mapped to
// the wire by its type.
//
// The three with a cluster status are FAILURE with one of the cluster's
// StatusCodeEnum beside it, as matter.js throws BusyError,
// PakeParameterError and WindowNotOpenError
// (packages/node/src/behaviors/administrator-commissioning/AdministratorCommissioningServer.ts:216-224,
// AdministratorCommissioningServer.ts:82-90 and
// AdministratorCommissioningServer.ts:157-160 at 2fc8945be). They are exported
// for a [WindowController], which answers with them too.
var (
	// ErrAdmCommBusy: a commissioning is in progress, or none can start. It is
	// the cluster's Busy, not the IM-level BUSY; TC-CADMIN-1.5 step 14 reads
	// it.
	ErrAdmCommBusy = admCommFailure(admdef.StatusCodeBusy, "core: AdministratorCommissioning busy: a commissioning is in progress, or none can start")
	// ErrAdmCommPakeParameter: the verifier, the iterations or the salt of
	// OpenCommissioningWindow is out of range, or the session is on no fabric.
	ErrAdmCommPakeParameter = admCommFailure(admdef.StatusCodePakeParameterError, "core: AdministratorCommissioning PAKE parameter out of range")
	// ErrAdmCommWindowNotOpen: RevokeCommissioning while no window is open.
	ErrAdmCommWindowNotOpen = admCommFailure(admdef.StatusCodeWindowNotOpen, "core: AdministratorCommissioning window not open")

	errAdmCommUnsupportedCommand = im.UnsupportedCommandf("core: AdministratorCommissioning command unsupported")
	// errAdmCommInvalidFields: the fields are no request of the command, or
	// its discriminator is out of range.
	errAdmCommInvalidFields = spec.Errorf(contract.StatusInvalidCommand, "core: AdministratorCommissioning fields malformed")
)

// admCommFailure is FAILURE with the cluster status code.
func admCommFailure(code admdef.StatusCodeEnum, text string) im.StatusCodeError {
	return statusCodeError(spec.ClusterErrorf(contract.StatusFailure, uint8(code), "%s", text))
}

// statusCodeError is err, a spec.Errorf, as the [im.StatusCodeError] the
// exported sentinels are declared as.
func statusCodeError(err error) im.StatusCodeError {
	sce, _ := errors.AsType[im.StatusCodeError](err)
	return sce
}

// Matter §11.19.8.1 OpenCommissioningWindow argument ranges. Values
// outside these bounds must be rejected with PakeParameterError per
// the spec table 11.19.8.1.2.
const (
	pakeIterationsMin uint32 = 1000   // spec lower bound (Matter §3.10)
	pakeIterationsMax uint32 = 100000 // spec upper bound
	pakeSaltMinBytes         = 16     // spec §3.9
	pakeSaltMaxBytes         = 32     // spec §3.9
	pakeVerifierBytes        = 97     // spec §11.19.8.1 — fixed length
)

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID identifies the cluster.
//
// The description's Reportable lists the attributes that emit Matter reports.
// WindowStatus changes whenever a commissioning window opens / closes;
// AdminFabricIndex + AdminVendorId track the active commissioner.
func (a *AdministratorCommissioning) MatterDescribe() contract.ClusterDescription {
	d := a.inst.MatterDescribe()
	d.ID = matterClusterAdminCommissioning
	d.Reportable = []datatype.AttributeID{
		matterAttrAdmCommWindowStatus,
		matterAttrAdmCommAdminFabric,
		matterAttrAdmCommAdminVendorID,
	}
	return d
}

// Compile-time assertions: [AdministratorCommissioning] satisfies the
// bridge's cluster-server contract, the attribute-lister capability,
// and the command-lister capability.
var (
	_ contract.ClusterServer = (*AdministratorCommissioning)(nil)
)
