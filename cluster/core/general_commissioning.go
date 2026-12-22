// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/pairsignal"
	"thingfabric.dev/go-fabric/store"
)

// GeneralCommissioning implements the Matter GeneralCommissioning
// cluster (0x0030) per Matter Core Specification 1.5.1 §11.10.
// Mandatory on the Root endpoint.
//
// Lifecycle:
//
//   - During PASE the commissioner calls ArmFailSafe — the bridge
//     enters a fail-safe window during which configuration writes
//     (NOC install, network setup) are reversible if the window
//     expires without a CommissioningComplete.
//   - SetRegulatoryConfig records the country / regulatory locale
//     so the bridge picks the right radio profiles (no-op for an
//     Ethernet-only bridge).
//   - CommissioningComplete locks the configuration in.
//
// go-fabric ships an Ethernet-only bridge so the regulatory
// surface is purely informational; the FailSafe state machine
// reflects what the spec mandates.
type GeneralCommissioning struct {
	// mu guards the fields below (the breadcrumb, the fail-safe and the
	// regulatory values); clock and log are set once.
	mu sync.RWMutex

	// changes are the listeners [GeneralCommissioning.OnAttributeChange]
	// registers; a Breadcrumb another server writes is reported through it.
	changes cluster.AttributeChanges

	clock clock.Clock
	// log is [GeneralCommissioningConfig.Logger]; slog.Default() when nil.
	log *slog.Logger
	// pairSink is the node's pairing recorder (internal/coreseam
	// ObserveFailSafe); nil records nothing.
	pairSink atomic.Pointer[pairsignal.Sink]

	breadcrumb                   uint64
	regulatoryConfig             gencommdef.RegulatoryLocationTypeEnum
	locationCapability           gencommdef.RegulatoryLocationTypeEnum
	supportsConcurrentConnection bool

	// failSafe is the fail-safe's state (failsafe.go).
	failSafe failSafe
	// failSafeCtx is the role the server was built with
	// ([GeneralCommissioningConfig].FailSafeContext): the start, the
	// commit and the rollback of a fail-safe context. Set once, never nil.
	failSafeCtx FailSafeContext

	// Static config.
	failSafeMaxSeconds uint16

	// inst is the definition bound to the served features: gencommInst, or
	// gencommInstTC with the terms-and-conditions feature.
	inst *specserver.Elements
	// The TermsAndConditions feature (general_commissioning_tc.go): the
	// requirement, the store the committed acceptance lives in, the
	// committed and the tentative acceptance, and whether the armed
	// fail-safe window set one (chip
	// FailSafeContext::UpdateTermsAndConditionsHasBeenInvoked).
	tc          *TermsAndConditionsConfig
	tcSettings  store.Settings
	tcCommitted *termsAcceptance
	tcTemporal  *termsAcceptance
	tcTouched   bool

	// dataVersion tracks the per-cluster monotonic counter per Matter
	// §7.10.3. Bumped after every successful ArmFailSafe, SetRegulatoryConfig,
	// and CommissioningComplete so DataVersionFilter evaluation correctly
	// detects that the cluster changed.
	// Satisfies [contract.ClusterDataVersion].
	// chip reports a Breadcrumb that moved with NotifyAttributeChanged
	// (src/app/clusters/general-commissioning-server/
	// GeneralCommissioningCluster.cpp:377-382 at 043d5633); matter.js
	// advances the version when a commit changed the state
	// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
	// effbe2151). go-fabric does it with an explicit DataVersionTracker
	// (same pattern as OperationalCredentials).
	dataVersion contract.DataVersionTracker

	// commissioningComplete are the callbacks a successful
	// CommissioningComplete runs ([GeneralCommissioning.OnCommissioningComplete]),
	// in registration order. chip's `CommissioningWindowManager` revokes
	// the open commissioning window automatically at this point; the
	// bridge's port ends it (sessions.EndCommissioning) after these.
	commissioningComplete fabricHooks
	// sessions is the session owner's port
	// ([GeneralCommissioning.AttachCommissioningSessions]): it closes the
	// PASE sessions when the fail-safe ends or the commissioning
	// completes, counts the commissioning attempts, ends the window and
	// says whether one is open. nil until attached; once attached, never
	// replaced.
	sessions contract.CommissioningSessions
}

// Cluster ID, revision, attribute and command ids: the generated
// definition's (cluster/spec/generalcommissioning, ADR 0013, from matter.js
// general-commissioning.element.ts). The lists, the read, write and invoke
// privileges and the statuses of a refused write come from it as well, and
// the requests decode through it into the generated request structs (O6);
// the fail-safe is this server's.
const (
	gencommClusterID       = gencommdef.ClusterID
	gencommClusterRevision = gencommdef.Revision

	gencommAttrBreadcrumb                   = gencommdef.AttrBreadcrumb
	gencommAttrBasicCommissioningInfo       = gencommdef.AttrBasicCommissioningInfo
	gencommAttrRegulatoryConfig             = gencommdef.AttrRegulatoryConfig
	gencommAttrLocationCapability           = gencommdef.AttrLocationCapability
	gencommAttrSupportsConcurrentConnection = gencommdef.AttrSupportsConcurrentConnection

	gencommCmdArmFailSafe                   = gencommdef.CmdArmFailSafe
	gencommCmdArmFailSafeResponse           = gencommdef.CmdArmFailSafeResponse
	gencommCmdSetRegulatoryConfig           = gencommdef.CmdSetRegulatoryConfig
	gencommCmdSetRegulatoryConfigResponse   = gencommdef.CmdSetRegulatoryConfigResponse
	gencommCmdCommissioningComplete         = gencommdef.CmdCommissioningComplete
	gencommCmdCommissioningCompleteResponse = gencommdef.CmdCommissioningCompleteResponse
)

// gencommInst is the definition bound to what the server serves: no
// feature (TC, the terms-and-conditions flow, is not advertised, so
// SetTCAcknowledgements and the TC attributes stay out).
var gencommInst = mustInstance(gencommdef.Definition, specserver.Selection{})

// errGencommInvalidArg is returned for a payload of the wrong Go type,
// which answers INVALID_COMMAND — the one status of that class on the
// security-path servers, [errOpcredsInvalidArg]'s (review
// II, W6-test-17, R2-P6-err-3112).
var errGencommInvalidArg error = spec.Errorf(contract.StatusInvalidCommand, "core: GeneralCommissioning invalid argument")

// errGencommInvalidValue is returned for an attribute write's value of the
// wrong Go type: INVALID_DATA_TYPE (owner decision 234).
var errGencommInvalidValue error = spec.Errorf(contract.StatusInvalidDataType, "core: GeneralCommissioning invalid value")

// GeneralCommissioningConfig drives [NewGeneralCommissioning].
type GeneralCommissioningConfig struct {
	// LocationCapability is the fixed regulatory capability (Indoor /
	// Outdoor / IndoorOutdoor) the bridge supports.
	LocationCapability gencommdef.RegulatoryLocationTypeEnum
	// SupportsConcurrentConnection reports whether the device can be
	// commissioned over one channel while keeping another active.
	// go-fabric answers "true" — the bridge runs over Ethernet.
	SupportsConcurrentConnection bool
	// FailSafeExpiryLengthSeconds is BasicCommissioningInfo's
	// FailSafeExpiryLengthSeconds: the fail-safe length the node suggests
	// to a commissioner. It does not bound ArmFailSafe, which arms with
	// the length it is sent. 0 is 60 s, as matter.js seeds the field only
	// when it is undefined (GeneralCommissioningServer.ts:40-43 at
	// effbe2151); every other value is served as set.
	FailSafeExpiryLengthSeconds uint16
	// MaxCumulativeFailsafeSeconds bounds the *total* time a
	// commissioner may spend across multiple ArmFailSafe calls in
	// one commissioning attempt, and is BasicCommissioningInfo's
	// MaxCumulativeFailsafeSeconds. 0 is 900 s
	// (GeneralCommissioningServer.ts:45-48 at effbe2151). Below
	// FailSafeExpiryLengthSeconds (after both defaults) [NewGeneralCommissioning]
	// fails, as chip asserts the pair at compile time
	// (GeneralCommissioningCluster.cpp:186 at 043d5633).
	MaxCumulativeFailsafeSeconds uint16
	// FailSafeContext is the role of the party that composes the server
	// in its fail-safe ([FailSafeContext]): the start of a fail-safe
	// context, its commit at CommissioningComplete and its rollback.
	// Required: [NewGeneralCommissioning] fails without it, so no node
	// runs a fail-safe that rolls nothing back. It receives the
	// fail-safe's control ([FailSafeControl]) before the constructor
	// returns.
	FailSafeContext FailSafeContext
	// TermsAndConditions serves the TC feature: the terms a commissioner
	// acknowledges before CommissioningComplete succeeds
	// ([TermsAndConditionsConfig]); nil leaves the feature off.
	TermsAndConditions *TermsAndConditionsConfig
	// Settings keeps the committed terms acceptance across restarts
	// ([store.SettingTermsAcceptance]); nil keeps it in memory. Read by
	// [FailSafeControl.RestoreTermsAcceptance].
	Settings store.Settings
	// Clock is the fail-safe's clock: its expiry, the cumulative limit and
	// the expiry watcher. nil is [clock.System].
	Clock clock.Clock
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// The BasicCommissioningInfo defaults of [GeneralCommissioningConfig]
// (GeneralCommissioningServer.ts:40-43, :45-48 at effbe2151).
const (
	defaultFailSafeExpiryLengthSeconds  = 60
	defaultMaxCumulativeFailsafeSeconds = 900
)

// ErrFailSafeLimitsContradict answers [NewGeneralCommissioning] with a
// MaxCumulativeFailsafeSeconds below FailSafeExpiryLengthSeconds, after both
// defaults.
var ErrFailSafeLimitsContradict = errors.New("core: GeneralCommissioning: the cumulative fail-safe limit is below the fail-safe expiry length")

// NewGeneralCommissioning constructs the cluster.
func NewGeneralCommissioning(cfg GeneralCommissioningConfig) (*GeneralCommissioning, error) {
	if cfg.FailSafeContext == nil {
		return nil, errNoFailSafeContext
	}
	if cfg.LocationCapability > gencommdef.RegulatoryLocationTypeIndoorOutdoor {
		return nil, fmt.Errorf("core: GeneralCommissioning LocationCapability=%d", cfg.LocationCapability)
	}
	// Mirrors matter.js packages/node/src/behaviors/general-commissioning/
	// GeneralCommissioningServer.ts:initialize (:40-43, :45-48 at
	// effbe2151): failSafeExpiryLengthSeconds is 60 and
	// maxCumulativeFailsafeSeconds 900 only where unset (here: 0); no
	// other value is raised or refused.
	if cfg.FailSafeExpiryLengthSeconds == 0 {
		cfg.FailSafeExpiryLengthSeconds = defaultFailSafeExpiryLengthSeconds
	}
	if cfg.MaxCumulativeFailsafeSeconds == 0 {
		cfg.MaxCumulativeFailsafeSeconds = defaultMaxCumulativeFailsafeSeconds
	}
	// A cumulative limit below the suggested length contradicts itself:
	// chip static_asserts MAX_CUMULATIVE >= EXPIRY_LENGTH
	// (GeneralCommissioningCluster.cpp:186 at 043d5633). The server used
	// to raise the cumulative limit silently; it refuses the configuration.
	if cfg.MaxCumulativeFailsafeSeconds < cfg.FailSafeExpiryLengthSeconds {
		return nil, fmt.Errorf("%w: MaxCumulativeFailsafeSeconds=%d < FailSafeExpiryLengthSeconds=%d",
			ErrFailSafeLimitsContradict, cfg.MaxCumulativeFailsafeSeconds, cfg.FailSafeExpiryLengthSeconds)
	}
	inst := gencommInst
	if cfg.TermsAndConditions != nil {
		inst = gencommInstTC
	}
	g := &GeneralCommissioning{
		inst:                         inst,
		tc:                           cfg.TermsAndConditions,
		tcSettings:                   cfg.Settings,
		log:                          cmp.Or(cfg.Logger, slog.Default()),
		regulatoryConfig:             cfg.LocationCapability,
		locationCapability:           cfg.LocationCapability,
		supportsConcurrentConnection: cfg.SupportsConcurrentConnection,
		failSafeMaxSeconds:           cfg.FailSafeExpiryLengthSeconds,
		clock:                        clock.Or(cfg.Clock),
		failSafeCtx:                  cfg.FailSafeContext,
	}
	g.failSafe = failSafe{clock: g.clock, maxCumulative: time.Duration(cfg.MaxCumulativeFailsafeSeconds) * time.Second}
	cfg.FailSafeContext.BindFailSafe(&FailSafeControl{state: g, g: g})
	return g, nil
}

// FailSafeExpiry is what [FailSafeContext].FailSafeExpired
// receives when the fail-safe expires without a CommissioningComplete.
type FailSafeExpiry struct {
	// ArmedFabric is the fabric of the session whose arm started the
	// fail-safe context; 0 when a PASE session armed it.
	ArmedFabric datatype.FabricIndex
	// AddedFabric is the fabric an AddNOC under the fail-safe installed,
	// which the rollback removes; 0 when none was added, and 0 for an
	// AddNOC the expiry overtook before it re-stamped the fail-safe — its
	// row is pending and the rollback removes it all the same.
	AddedFabric datatype.FabricIndex
	// OverPASE is whether the fail-safe was armed over a PASE session.
	OverPASE bool
}

// AttachCommissioningSessions attaches the session owner's port
// ([contract.CommissioningSessions]): what closes the PASE sessions when
// the fail-safe ends without a CommissioningComplete and when one
// succeeds, what counts a commissioning attempt, what ends the
// commissioning window after a CommissioningComplete and what says
// whether one is open. The bridge attaches it
// ([bridge.Bridge.AttachRootClusters]). It is attached once: the same
// port again is a no-op, another port — or nil — is
// [contract.ErrCommissioningSessionsAttached] resp. an error, and the
// attached one stays, so no later caller detaches the close of the
// commissioning channel's sessions. A port of a type that is not
// comparable is never the same port: a second attach of one is refused.
func (g *GeneralCommissioning) AttachCommissioningSessions(s contract.CommissioningSessions) error {
	if s == nil {
		return errors.New("core: GeneralCommissioning: AttachCommissioningSessions: nil port")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.sessions == nil:
		g.sessions = s
		return nil
	case samePort(g.sessions, s):
		return nil
	default:
		return contract.ErrCommissioningSessionsAttached
	}
}

// OnCommissioningComplete registers fn to run after a successful
// CommissioningComplete — the bridge's port ends the open commissioning
// window there, so a pair-completion closes it — has committed
// ([FailSafeContext].FailSafeCommit) and disarmed the fail-safe, and
// returns the function that removes it.
// Mirrors chip's CommissioningComplete handler, which commits the pending
// fabric, disarms the fail-safe and then posts the commissioning-complete
// event
// (src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:545,
// :559-560 at 043d5633).
//
// The callbacks run inline on the invoke's goroutine, without the
// cluster's lock, in registration order; a callback that panics is logged
// and the next one still runs (ADR 0025 principles 8 and 10). A second
// registration adds to the first, never replaces it: the node facade
// registers its own at construction, before a host can reach the server
// ([node.Node.Root]), so the facade's runs first and a host cannot remove
// it. A nil fn registers nothing; stop is idempotent.
func (g *GeneralCommissioning) OnCommissioningComplete(fn func(ctx context.Context, fabricIndex datatype.FabricIndex)) (stop func()) {
	return g.commissioningComplete.add(fn)
}

// Compile-time assertions.
var (
	_ contract.ClusterServer              = (*GeneralCommissioning)(nil)
	_ contract.GeneralCommissioningServer = (*GeneralCommissioning)(nil)
	_ contract.ClusterDataVersion         = (*GeneralCommissioning)(nil)
	_ contract.AttributeChangeNotifier    = (*GeneralCommissioning)(nil)
)

// MatterDataVersion implements [contract.ClusterDataVersion].
// Mirrors chip src/app/clusters/general-commissioning-server/
// GeneralCommissioningCluster.cpp:377-382 at 043d5633 (SetBreadCrumb,
// NotifyAttributeChanged) and matter.js, where a committed change of
// GeneralCommissioningServer's state advances the version
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// effbe2151).
func (g *GeneralCommissioning) MatterDataVersion() datatype.DataVersion {
	return g.dataVersion.Current()
}

// BasicCommissioningInfoStruct mirrors Matter §11.10.5.4.
type BasicCommissioningInfoStruct struct {
	FailSafeExpiryLengthSeconds  uint16
	MaxCumulativeFailsafeSeconds uint16
}

// MatterRead implements [contract.ClusterServer].
func (g *GeneralCommissioning) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	switch attrID {
	case gencommAttrBreadcrumb:
		return g.breadcrumb, true
	case gencommAttrBasicCommissioningInfo:
		return BasicCommissioningInfoStruct{
			FailSafeExpiryLengthSeconds:  g.failSafeMaxSeconds,
			MaxCumulativeFailsafeSeconds: uint16(g.failSafe.maxCumulative / time.Second), //nolint:gosec // set from a uint16
		}, true
	case gencommAttrRegulatoryConfig:
		return g.regulatoryConfig, true
	case gencommAttrLocationCapability:
		return g.locationCapability, true
	case gencommAttrSupportsConcurrentConnection:
		return g.supportsConcurrentConnection, true
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return g.inst.ReadGlobal(attrID)
	}
	return g.readTermsLocked(attrID)
}

// writeChanged applies the write, changed when it moved
// Breadcrumb — the comparison that advances the server's own version.
func (g *GeneralCommissioning) writeChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	if attrID != gencommAttrBreadcrumb {
		// UNSUPPORTED_WRITE for a served read-only attribute,
		// UNSUPPORTED_ATTRIBUTE otherwise, as the definition judges them.
		_, err := g.inst.ValidateWrite(attrID, value, nil)
		return false, refusedWrite(fmt.Errorf("core: GeneralCommissioning attribute 0x%04X is read-only", attrID), err)
	}
	v, ok := value.(uint64)
	if !ok {
		return false, fmt.Errorf("%w: Breadcrumb expected, got %T", errGencommInvalidValue, value)
	}
	g.mu.Lock()
	changed := g.breadcrumb != v
	g.breadcrumb = v
	if changed {
		// A changed attribute advances the cluster's DataVersion
		// (matter.js Datasource.ts:1672-1673 at effbe2151; review II,
		// R2-P1-core-02).
		g.dataVersion.Bump()
	}
	g.mu.Unlock()
	if changed {
		g.changes.NotifyFrom(ctx, contract.OriginFrom(ctx), gencommAttrBreadcrumb)
	}
	return changed, nil
}

// MatterWrite handles Breadcrumb writes (Matter §11.10.6.1). Other
// attributes are read-only.
//
// It names the written attribute when [GeneralCommissioning.writeChanged] reports a change.
func (g *GeneralCommissioning) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	changed, err := g.writeChanged(ctx, attrID, value)
	if err != nil || !changed {
		return nil, err
	}
	return []datatype.AttributeID{attrID}, nil
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: a
// Breadcrumb written through [GeneralCommissioning.MatterWrite] is
// reported. That is how another cluster's command moves it — the Wi-Fi
// NetworkCommissioning commands write their Breadcrumb here (chip
// UpdateBreadcrumb, NetworkCommissioningCluster.cpp:589-593 at 043d5633) —
// and the bridge's invoke comparison sees only the invoked cluster; in
// matter.js the commissioning state is one behavior's Datasource, which
// reports every committed change (Datasource.ts:1494-1530 at effbe2151). Found by
// TC-CNET-4.4 and 4.9, whose subscription cache missed the Breadcrumb a
// ScanNetworks wrote.
//
// cb gets the context of the change, without its cancellation.
func (g *GeneralCommissioning) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return g.changes.OnAttributeChange(cb)
}

// MatterInvoke implements [contract.ClusterServer].
func (g *GeneralCommissioning) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	cmdName := gencommCmdName(cmdID)
	g.logger().InfoContext(ctx, "matter.gencomm.cmd",
		slog.String("command_name", cmdName),
		slog.String("command", fmt.Sprintf("0x%02X", cmdID)))
	var (
		resp      any
		err       error
		completed func()
	)
	if cmdID == gencommCmdCommissioningComplete {
		resp, completed, err = g.handleCommissioningComplete(ctx)
	} else {
		resp, err = g.dispatchCmd(ctx, cmdID, fields)
	}
	if err != nil {
		g.logger().WarnContext(ctx, "matter.gencomm.cmd_err",
			slog.String("command_name", cmdName),
			slog.Any("err", err))
	} else {
		g.logger().InfoContext(ctx, "matter.gencomm.cmd_ok",
			slog.String("command_name", cmdName),
			slog.String("response_type", fmt.Sprintf("%T", resp)))
	}
	// A successful CommissioningComplete's completion — the host's hook,
	// the window's end, the PASE sessions' close — runs after the command
	// logged its success and before the response goes out: the reference
	// daemon's log then reads in the order a commissioning runs
	// (CommissioningComplete answered OK, then
	// matter.session.pase_close reason=commissioning_complete), the order
	// TC-DD-3.5 steps 14 and 15 read it in (internal/chiptool,
	// caseDD35). Run inside the handler, the close logged before cmd_ok,
	// and step 15, which reads on from step 14's line, missed it
	// (chip-tool run 47657946577).
	if completed != nil {
		completed()
	}
	return resp, err
}

func (g *GeneralCommissioning) dispatchCmd(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	switch cmdID {
	case gencommCmdArmFailSafe:
		return g.handleArmFailSafe(ctx, fields)
	case gencommCmdSetRegulatoryConfig:
		return g.handleSetRegulatoryConfig(fields)
	case gencommdef.CmdSetTcAcknowledgements:
		if g.tc != nil {
			return g.handleSetTCAcknowledgements(ctx, fields)
		}
	}
	return nil, im.UnsupportedCommandf("core: GeneralCommissioning command 0x%02X not supported", cmdID)
}

func gencommCmdName(cmdID datatype.CommandID) string {
	switch cmdID {
	case gencommCmdArmFailSafe:
		return "ArmFailSafe"
	case gencommCmdSetRegulatoryConfig:
		return "SetRegulatoryConfig"
	case gencommCmdCommissioningComplete:
		return "CommissioningComplete"
	default:
		return fmt.Sprintf("Cmd0x%02X", cmdID)
	}
}

// The description's Reportable lists the subscribe-able attributes.
func (g *GeneralCommissioning) describeReportable() []datatype.AttributeID {
	if g.tc != nil {
		return append([]datatype.AttributeID{gencommAttrBreadcrumb, gencommAttrRegulatoryConfig}, gencommTCAttrs...)
	}
	return []datatype.AttributeID{gencommAttrBreadcrumb, gencommAttrRegulatoryConfig}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the subscribe-able attributes.
func (g *GeneralCommissioning) MatterDescribe() contract.ClusterDescription {
	d := g.inst.MatterDescribe()
	d.ID = gencommClusterID
	d.Reportable = g.describeReportable()
	return d
}

// handleArmFailSafe answers ArmFailSafe: a length arms or extends the
// fail-safe, 0 ends it with its rollback — the request's Breadcrumb is not
// taken then, as the end resets it (matter.js
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:89-99
// at effbe2151). The length is not bounded by the one the node advertises:
// the cumulative limit alone ends a long one.
//
// Only a PASE session or a fabric's CASE session holds a fail-safe
// ([failSafeHolder]); the node itself or a subject nobody stated is refused
// before anything is looked at, for a host that calls the server directly.
func (g *GeneralCommissioning) handleArmFailSafe(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[gencommdef.ArmFailSafeRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: ArmFailSafeRequest expected, got %T", errGencommInvalidArg, fields)
	}
	subject := contract.SubjectOf(ctx)
	fabric, holder := failSafeHolder(subject)
	if !holder {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: ArmFailSafe needs a PASE or CASE session")
	}
	arm := failSafeArm{
		via: failSafeByCommand, seconds: uint32(req.ExpiryLengthSeconds), fabric: fabric,
		pase: subject.IsPASE(), paseSession: InvokeSessionIDFromContext(ctx), breadcrumb: &req.Breadcrumb,
	}
	var refused *failSafeRefusal
	if req.ExpiryLengthSeconds == 0 {
		refused = g.disarmFailSafe(ctx, arm)
	} else {
		var err error
		if refused, err = g.armFailSafe(ctx, arm); err != nil {
			return nil, err
		}
	}
	if refused != nil {
		return gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorBusyWithOtherAdmin, DebugText: refused.text}, nil
	}
	return gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorOk}, nil
}

func (g *GeneralCommissioning) handleSetRegulatoryConfig(fields any) (any, error) {
	in, ok := specserver.RequestOf[gencommdef.SetRegulatoryConfigRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: SetRegulatoryConfigRequest expected, got %T", errGencommInvalidArg, fields)
	}
	// The definition held CountryCode to its length before the server runs; the
	// server checks it again and does not store it.
	req := struct {
		NewRegulatoryConfig gencommdef.RegulatoryLocationTypeEnum
		CountryCode         string
		Breadcrumb          uint64
	}{in.NewRegulatoryConfig, in.CountryCode, in.Breadcrumb}
	if req.NewRegulatoryConfig > gencommdef.RegulatoryLocationTypeIndoorOutdoor {
		return gencommdef.SetRegulatoryConfigResponse{
			ErrorCode: gencommdef.CommissioningErrorValueOutsideRange,
			DebugText: fmt.Sprintf("NewRegulatoryConfig=%d", req.NewRegulatoryConfig),
		}, nil
	}
	if req.CountryCode != "" && len(req.CountryCode) != 2 {
		return gencommdef.SetRegulatoryConfigResponse{
			ErrorCode: gencommdef.CommissioningErrorValueOutsideRange,
			DebugText: fmt.Sprintf("CountryCode length=%d (want 0 or 2)", len(req.CountryCode)),
		}, nil
	}
	// The new configuration must be one the LocationCapability allows:
	// Indoor or Outdoor alone, or any of the three for IndoorOutdoor.
	// Mirrors matter.js GeneralCommissioningServer.setRegulatoryConfig
	// (validValues per locationCapability → ValueOutsideRange);
	// TC-CGEN-2.4 step 19.
	g.mu.RLock()
	capability := g.locationCapability
	g.mu.RUnlock()
	if capability != gencommdef.RegulatoryLocationTypeIndoorOutdoor && req.NewRegulatoryConfig != capability {
		return gencommdef.SetRegulatoryConfigResponse{
			ErrorCode: gencommdef.CommissioningErrorValueOutsideRange,
			DebugText: fmt.Sprintf("NewRegulatoryConfig=%d not allowed by LocationCapability=%d", req.NewRegulatoryConfig, capability),
		}, nil
	}
	g.mu.Lock()
	g.regulatoryConfig = req.NewRegulatoryConfig
	g.breadcrumb = req.Breadcrumb
	// Bump DataVersion on successful config change.
	// Mirrors chip MarkAttributeDirty(RegulatoryConfig) and matter.js
	// GeneralCommissioningServer.ts state.regulatoryConfig mutation.
	g.dataVersion.Bump()
	g.mu.Unlock()
	return gencommdef.SetRegulatoryConfigResponse{ErrorCode: gencommdef.CommissioningErrorOk}, nil
}

// handleCommissioningComplete answers CommissioningComplete; completed,
// non-nil on success, is what completes the commissioning — the caller
// runs it after logging the answer and before the response goes out.
func (g *GeneralCommissioning) handleCommissioningComplete(ctx context.Context) (resp any, completed func(), err error) {
	// The durable commit holds off what it must not interleave with — the
	// NOC commands, RemoveFabric, the fail-safe's rollback — before this
	// cluster's lock is taken, so the lock order is the commit's, then
	// g.mu (FailSafeControl.CommitCredentials).
	//
	// A window past its deadline whose watcher has not run yet is expired
	// first, its rollback run by this command, as an arm does
	// (settleExpiryLocked): CommissioningComplete judges the fail-safe as
	// FailSafeFabric reports it, armed and not due (review II,
	// R2-P2-comm-09). The settle runs before the commit's hold, which the
	// rollback takes itself.
	// The settle releases and re-takes the lock around the rollback it
	// runs, and holds it again on a panic of that rollback: the deferred
	// unlock frees it on every path (review II, R2-P2-rr-dev-03).
	role, err := func() (FailSafeContext, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if err := g.settleExpiryLocked(ctx); err != nil {
			return nil, err
		}
		return g.failSafeCtx, nil
	}()
	if err != nil {
		return nil, nil, err
	}
	ran := false
	role.FailSafeCommit(ctx, func(commit func(ctx context.Context) error) {
		ran = true
		resp, completed, err = g.completeCommissioning(ctx, commit)
	})
	if !ran {
		// A role that breaks its contract: nothing was judged or written,
		// and the fail-safe is still armed.
		return nil, nil, spec.Errorf(contract.StatusFailure, "core: CommissioningComplete: the fail-safe role's commit did not run the completion")
	}
	return resp, completed, err
}

// completeCommissioning is CommissioningComplete under the durable
// commit's hold: the checks, then every store write in an order where the
// commit of the fabric row is the last (review II, R2-P2-comm-07):
//
//  1. a tentative terms acceptance is persisted — a failure answers
//     FAILURE and has written nothing;
//  2. commit — the Wi-Fi network list (R2-P2-store-01), then the fabric
//     row — a failure has undone its own writes; the terms acceptance is
//     written back to the committed one, and the command answers FAILURE;
//
// on a FAILURE the fail-safe stays armed and nothing in memory moved, so
// its end rolls the window back as if CommissioningComplete never came. A
// write-back that fails too is logged: the store then holds the window's
// acceptance while the fail-safe's end reverts it in memory — what a crash
// between the writes leaves as well. On success the acceptance is
// committed in memory and the fail-safe disarmed; hooks is what runs
// after the commit's hold and this cluster's lock are released.
func (g *GeneralCommissioning) completeCommissioning(ctx context.Context, commit func(ctx context.Context) error) (resp any, hooks func(), err error) {
	// Mirrors matter.js packages/node/src/behaviors/general-commissioning/
	// GeneralCommissioningServer.ts:219-269 at effbe2151:
	//   1. Reject PASE (and Group) sessions with InvalidAuthentication.
	//   2. Reject when no fail-safe is armed → NoFailSafe.
	//   3. Reject when the requesting CASE fabric does not match the
	//      fabric that armed the fail-safe → InvalidAuthentication.
	//   4. On success: clear fail-safe state, reset Breadcrumb to 0
	//      (D-56), and report OK.
	//
	// The bridge stamps the active session's subject into the invoke
	// context ([contract.SubjectOf]); FabricIndex==0 signals a
	// PASE session (or unsecured channel) — Apple Home, Google Home,
	// and chip-tool always send CommissioningComplete over CASE, so
	// the PASE branch is purely a defence-in-depth.
	// Only a CASE subject with a fabric passes: a PASE session adopted onto
	// the fabric AddNOC installed has a fabric and is still PASE
	// (TC-CGEN-2.4 step kSendNOC), a group subject has a fabric and is no
	// session at all, and a subject that is not a peer reads fabric 0
	// ([contract.Subject.AccessingFabric]). On the wire the IM gate keeps a
	// group from it already (CommissioningComplete needs Administer, which
	// a group entry never grants); the check here holds for a host that
	// calls the server directly (A-4 of the PR 2 review).
	subject := contract.SubjectOf(ctx)
	sessFabric, _ := subject.AccessingFabric()
	g.mu.Lock()
	if sessFabric == 0 || subject.AuthMode != datatype.AuthModeCASE {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{
			ErrorCode: gencommdef.CommissioningErrorInvalidAuthentication,
			DebugText: "Command must be executed over CASE session.",
		}, nil, nil
	}
	// Armed and not due: a deadline that passed between the settle and
	// this hold is not committed either; the watcher rolls it back.
	if !g.failSafe.open() {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{
			ErrorCode: gencommdef.CommissioningErrorNoFailSafe,
			DebugText: "fail-safe not armed",
		}, nil, nil
	}
	// The fabric the fail-safe is armed for completes it, and no other: both
	// references compare the two for equality (connectedhomeip
	// src/app/FailSafeContext.h:95-99 at 043d5633; matter.js
	// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:240-246
	// at effbe2151). A first pairing passes too, since AddNOC re-stamps the
	// window with the fabric it installed
	// ([FailSafeControl.SetCurrentFabric]).
	if armed := g.failSafe.window.fabric; sessFabric != armed {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{
			ErrorCode: gencommdef.CommissioningErrorInvalidAuthentication,
			DebugText: fmt.Sprintf("session fabric %d != failsafe fabric %d", sessFabric, armed),
		}, nil, nil
	}
	// The terms-and-conditions gate, then the commit of a tentative
	// acceptance (chip GeneralCommissioningCluster.cpp:476-525 at 043d5633;
	// general_commissioning_tc.go).
	if code := g.termsGateLocked(); code != gencommdef.CommissioningErrorOk {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{ErrorCode: code, DebugText: "terms and conditions not accepted"}, nil, nil
	}
	termsWritten := false
	if g.tcTouched && g.tcTemporal != nil {
		if err := g.persistTermsLocked(ctx, g.tcTemporal); err != nil {
			// The window's flag stays: the acceptance is still tentative,
			// and the fail-safe's expiry reverts it (chip keeps
			// UpdateTermsAndConditionsHasBeenInvoked on a failed commit,
			// GeneralCommissioningCluster.cpp:512-526).
			g.mu.Unlock()
			return nil, nil, err
		}
		termsWritten = true
	}
	if commit != nil {
		if err := commit(ctx); err != nil {
			if termsWritten {
				if werr := g.persistTermsLocked(context.WithoutCancel(ctx), g.tcCommitted); werr != nil {
					g.logger().ErrorContext(ctx, "matter.gencomm.terms.write_back_failed", slog.Any("err", werr))
				}
			}
			g.mu.Unlock()
			return nil, nil, fmt.Errorf("core: GeneralCommissioning: commit the commissioning: %w", err)
		}
	}
	after := g.endFailSafeLocked(failSafeEnd{kind: failSafeCommitted, cause: pairsignal.FailSafeCommissioned, silentBreadcrumb: true})
	sessions := g.sessions
	// The hooks run without the lock — they may take arbitrary locks
	// (commissioning window mutex, mDNS unpublish, …) — and after the
	// commit's hold is released.
	g.mu.Unlock()
	after(ctx)
	return gencommdef.CommissioningCompleteResponse{ErrorCode: gencommdef.CommissioningErrorOk}, func() {
		// The window's end and the PASE sessions' clearing are deferred,
		// in that order, so they run after the commissioning-complete
		// callbacks whatever those do — the fail-safe is already disarmed
		// and its closer will not run. A callback's panic is contained by
		// the emission and logged (review of PR A, low 2 of Fable's read).
		//
		// Step 4 of the commissioning's completion: the PASE sessions
		// still established are cleared, at once and before the response
		// goes out, after the window ended (onCommissioned) — through
		// the closer the bridge wired
		// (contract.GeneralCommissioningServer).
		//
		// Mirrors matter.js packages/protocol/src/common/FailsafeContext.ts:138-160
		// at effbe2151 (completeCommission), which
		// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:255
		// awaits before :268 builds the response. Its step 4 at :156-157 (the
		// PASE sessions left are ended) calls :191-196 (closePaseSession →
		// initiateForceClose, no current exchange).
		if sessions != nil {
			defer sessions.CloseCommissioningSessions()
			defer sessions.EndCommissioning()
		}
		// chip's CommissioningWindowManager auto-closes the open
		// enhanced-commissioning window on a successful
		// CommissioningComplete (Matter §11.10.7.6). Wire the same
		// behaviour via the daemon-supplied hook so the window does
		// not stay open until its full timeout (typ. 180s) and admit
		// a second, unintended fabric.
		g.commissioningComplete.emit(ctx, g.logger(), "commissioning_complete", sessFabric)
	}, nil
}

// armFailSafeFor is [FailSafeControl.ArmFailSafeFor]. A fail-safe another
// fabric holds is an error: an arm that took it over would report the
// other's added fabric as this one's at the end, and let this one's
// CommissioningComplete commit the other's row.
func (g *GeneralCommissioning) armFailSafeFor(ctx context.Context, seconds uint32, fabricIndex datatype.FabricIndex) error {
	if seconds == 0 {
		g.resetFailSafe(ctx)
		return nil
	}
	refused, err := g.armFailSafe(ctx, failSafeArm{via: failSafeByHost, seconds: seconds, fabric: fabricIndex, pase: fabricIndex == 0})
	if refused != nil {
		return fmt.Errorf("%w: armed for fabric %d, not %d", errGencommArmedForAnotherFabric, refused.holder, fabricIndex)
	}
	return err
}

// resetFailSafe drops the fail-safe, armed or not, without the role's
// rollback, so a caller inside that rollback does not enter it again.
func (g *GeneralCommissioning) resetFailSafe(ctx context.Context) {
	g.mu.Lock()
	after := g.endFailSafeLocked(failSafeEnd{kind: failSafeReset, silentBreadcrumb: true})
	g.mu.Unlock()
	after(ctx)
}

// expireFailSafe expires an armed fail-safe at once, with the cleanup its
// timeout runs (the role's FailSafeExpired: the pending NOC and fabric are rolled
// back), and does nothing when none is armed. RevokeCommissioning uses it
// — Matter §11.19.8.3 step 1 expires the fail-safe, which matter.js
// AdministratorCommissioningServer.revokeCommissioning does with
// failsafeContext.close(), rolling back what the commissioning installed.
// Without the rollback a fabric an aborted commissioning had added over
// PASE survived the revoke and the next attempt failed FabricConflict
// (TC-CGEN-2.4). The fail-safe is disarmed before the hook runs, so a hook
// that revokes the window again finds nothing to expire.
func (g *GeneralCommissioning) expireFailSafe(ctx context.Context) {
	g.expireFailSafeIf(ctx, pairsignal.FailSafeShutdown, func(*failSafeWindow) bool { return true })
}

// expireFailSafeArmedOverPASE is [GeneralCommissioning.expireFailSafe] for
// a fail-safe armed over a PASE session only — the commissioner's own,
// whether or not its AddNOC re-stamped it since; one an administrator
// armed over CASE is left alone. RevokeCommissioning uses it (Matter
// §11.19.8.3 step 1). This is the owner's rule (decision 42), a deliberate
// divergence: matter.js closes whatever fail-safe context is open
// (AdministratorCommissioningServer.ts:149-154 at effbe2151, under a
// comment that speaks of the "PASE-held fail-safe"), and connectedhomeip's
// ExpireFailSafeIfHeldByOpenPASESession
// (src/app/clusters/administrator-commissioning-server/AdministratorCommissioningLogic.cpp:113)
// expires whatever fail-safe is armed while a PASE session exists
// (src/app/server/CommissioningWindowManager.cpp:704-711 at 043d5633).
func (g *GeneralCommissioning) expireFailSafeArmedOverPASE(ctx context.Context) {
	g.expireFailSafeIf(ctx, pairsignal.FailSafeRevoked, func(w *failSafeWindow) bool { return w.overPASE })
}

// expireFailSafeOfPASESession is
// [GeneralCommissioning.expireFailSafeArmedOverPASE] for the fail-safe
// whose context the PASE session id started. The bridge calls it for a
// session it closes because its window went: a pairing of the next window
// can have armed its own by then.
func (g *GeneralCommissioning) expireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID) {
	g.expireFailSafeIf(ctx, pairsignal.FailSafeRevoked, func(w *failSafeWindow) bool { return w.overPASE && id != 0 && w.paseSession == id })
}

// expireFailSafeOnPASEClosed ends a fail-safe armed over a PASE session
// once the peer closed that session with CloseSession, with the rollback
// its timeout runs. matter.js ends the fail-safe context when the session
// it was armed over is closed by the peer, unless the fail-safe completed
// (packages/protocol/src/common/FailsafeContext.ts:77-86 at effbe2151) —
// for an administrator's CASE session too (:54, :85). The exemption of a
// fail-safe armed over CASE follows connectedhomeip, whose
// CommissioningWindowManager::OnSessionReleased → ExpireFailSafeIfArmed is
// the PASE session's delegate only
// (src/app/server/CommissioningWindowManager.cpp:676-690 at 043d5633):
// a deliberate divergence, notes/parity/by_design.md BD-chip-FailSafeEndsOnPASECloseOnly.
// The trigger is the peer's CloseSession only, as in matter.js;
// connectedhomeip expires on any release of the PASE session.
func (g *GeneralCommissioning) expireFailSafeOnPASEClosed(ctx context.Context) {
	g.expireFailSafeIf(ctx, pairsignal.FailSafeSessionClosed, func(w *failSafeWindow) bool { return w.overPASE })
}

// fabricRemoved expires the fail-safe armed for fabricIndex, a fabric
// whose row is gone, with the rollback its timeout runs; a fail-safe armed
// for another fabric, or over PASE before an AddNOC, is left alone. The
// node calls it after every removal of a fabric. Before, the fail-safe
// stayed armed for the removed index until it ran out, every other
// fabric's ArmFailSafe answered BusyWithOtherAdmin and
// OpenCommissioningWindow Busy meanwhile (review II, R2-P3-admin-06). This
// is the owner's rule; connectedhomeip's
// GeneralCommissioningCluster::OnFabricRemoved resets the terms only and
// leaves the fail-safe as it is
// (src/app/clusters/general-commissioning-server/GeneralCommissioningCluster.cpp:357-375
// at 043d5633).
func (g *GeneralCommissioning) fabricRemoved(ctx context.Context, fabricIndex datatype.FabricIndex) {
	g.expireFailSafeIf(ctx, pairsignal.FailSafeFabricRemoved, func(w *failSafeWindow) bool { return fabricIndex != 0 && w.fabric == fabricIndex })
}

// setCurrentFabric re-stamps the armed fail-safe with the fabric AddNOC
// just installed ([FailSafeControl.SetCurrentFabric]), so the expiry
// reports it as [FailSafeExpiry.AddedFabric]. It does nothing while no
// fail-safe is armed: a fail-safe that expired before the re-stamp has
// already reported its expiry, and its rollback removes the AddNOC's
// pending row all the same (review II, R2-P6-fsm-1024).
func (g *GeneralCommissioning) setCurrentFabric(idx datatype.FabricIndex) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if w := g.failSafe.window; w != nil {
		w.fabric, w.fabricAdded = idx, idx != 0
	}
}

// FailSafeArmed reports whether a fail-safe window is currently
// active. Used by the OperationalCredentials cluster (Stufe 4) to
// gate AddNOC / AddTrustedRootCertificate.
func (g *GeneralCommissioning) FailSafeArmed() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.failSafe.open()
}

// FailSafeFabric reports whether a fail-safe window is active and, when
// it is, the fabric it is armed for — 0 for a window armed over PASE
// before AddNOC re-stamped it. It is the node's fail-safe port: a server
// answers connectedhomeip's IsFailSafeArmed(accessingFabricIndex) with
// [FailSafeArmedFor] over it (src/app/FailSafeContext.h:79-82 at
// 043d5633), and a check that needs the armed state alone reads armed.
func (g *GeneralCommissioning) FailSafeFabric() (fabricIndex datatype.FabricIndex, armed bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if !g.failSafe.open() {
		return 0, false
	}
	return g.failSafe.window.fabric, true
}

// FailSafeArmedFor is connectedhomeip's
// FailSafeContext::IsFailSafeArmed(accessingFabricIndex)
// (src/app/FailSafeContext.h:79-82, :95-99 at 043d5633) over a fail-safe
// port, for the subject s of a command: armed, and armed for the fabric
// s holds a fail-safe from ([failSafeHolder]) — a PASE session before
// AddNOC matches a window armed over PASE. A subject that holds none, and
// a nil port, read as disarmed. Stricter than connectedhomeip for a group
// subject, which chip judges by its fabric alone (FailSafeContext.h:79-82
// at 043d5633): a group holds no fail-safe here.
func FailSafeArmedFor(failSafe func() (datatype.FabricIndex, bool), s contract.Subject) bool {
	accessing, ok := failSafeHolder(s)
	if failSafe == nil || !ok {
		return false
	}
	fabric, armed := failSafe()
	return armed && fabric == accessing
}

// failSafeHolder is the fabric the fail-safe commands of s are judged
// for: its accessing fabric ([contract.Subject.AccessingFabric]). Fabric 0
// is a PASE session before AddNOC, the one subject that arms, owns and
// matches a fail-safe without a fabric; ok is false for a subject that
// can hold none — one that is not a PASE or CASE session (a group, the
// node itself, a subject nobody stated), or a CASE session without a
// fabric — so neither the node itself nor a subject nobody stated counts
// as a PASE session (Fable W7 C6 A60-R), and a group holds no fail-safe
// (A-4 of the PR 2 review). On the wire every subject
// with fabric 0 is PASE (bridge sessionSubject refuses any other without
// a fabric, the dispatcher's CheckACL a CASE or group one): the answers
// a PASE or CASE peer gets are those of the fabric comparison before.
func failSafeHolder(s contract.Subject) (datatype.FabricIndex, bool) {
	fabric, _ := s.AccessingFabric()
	switch s.AuthMode {
	case datatype.AuthModePASE:
		return fabric, true
	case datatype.AuthModeCASE:
		return fabric, fabric != 0
	default:
		return 0, false
	}
}

// PaseSessionAutoArmSeconds is the default fail-safe window duration
// the bridge arms automatically when a new PASE session is established
// and no ArmFailSafe has been sent yet.
const PaseSessionAutoArmSeconds uint16 = 60

// armOnPaseSession arms the fail-safe for 60 s when the bridge receives
// the new PASE session sessionID: a fresh fail-safe when none is armed,
// and one armed over PASE before is re-armed to 60 s from now, as
// matter.js's GeneralCommissioningServer does on every new PASE session
// (packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:56-67,
// #armFailSafe → failsafeContext.extend when armed, :90-95, at effbe2151).
// A fail-safe another fabric armed is left as it is — matter.js's extend
// refuses another fabric (FailsafeTimer.ts:53-57) — and nil is returned.
// The check and the arm are one step (armFailSafe). Opening a
// commissioning window arms nothing (owner decision 47): this arm, or the
// commissioner's ArmFailSafe, is what arms the fail-safe of a
// commissioning.
//
// The arm is refused only when a rollback it settled — one it ran over a
// due window, or one in flight it waited for — closed sessionID, or when
// ctx ended while it waited. A rollback's sessions are named by the
// session closer ([contract.CommissioningSessions].CloseFailSafeSessions). The
// caller closes the session on an error, as connectedhomeip evicts the
// PASE session when this arm fails
// (src/app/server/CommissioningWindowManager.cpp:275-282 at 043d5633):
// without the close the session kept its implicit Administer
// with no fail-safe to end it (review II, R2-P3-pase-03).
func (g *GeneralCommissioning) armOnPaseSession(ctx context.Context, sessionID datatype.SessionID) error {
	// Refused is held by a fabric, whose fail-safe stays as it is.
	_, err := g.armFailSafe(ctx, failSafeArm{via: failSafeByPASE, seconds: uint32(PaseSessionAutoArmSeconds), pase: true, paseSession: sessionID})
	return err
}

// logger is the server's logger ([GeneralCommissioningConfig.Logger]); a
// value built without its constructor logs through slog.Default()
// (ADR 0026 P9).
func (g *GeneralCommissioning) logger() *slog.Logger {
	if g.log != nil {
		return g.log
	}
	return slog.Default()
}
