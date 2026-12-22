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

	// FailSafe state.
	failSafeArmed       bool
	failSafeExpiresAt   time.Time
	failSafeFabricIndex datatype.FabricIndex
	// failSafeFabricAdded records that SetCurrentFabric re-stamped the
	// armed window with a fabric — AddNOC does, with the fabric it
	// installed ([FailSafeControl.SetCurrentFabric]) — so the window's
	// rollback removes failSafeFabricIndex. Reset by every fresh arm.
	failSafeFabricAdded bool
	// failSafeArmedFabric is the fabric of the session whose arm started
	// the fail-safe context, 0 for a PASE session or none; an expiry
	// reports it as FailSafeExpiry.ArmedFabric. Set by the fresh arm only.
	failSafeArmedFabric datatype.FabricIndex
	// failSafeOverPASE records that the armed fail-safe was armed, from
	// the disarmed state, over a PASE session — the commissioner's own,
	// not an administrator's over CASE. Kept by a re-arm, cleared when the
	// fail-safe ends. RevokeCommissioning expires only such a fail-safe
	// ([FailSafeControl.ExpireFailSafeArmedOverPASE]).
	failSafeOverPASE bool
	// failSafePASESession is the PASE session whose arm started the
	// fail-safe context, 0 when that arm named none; read only while
	// failSafeOverPASE is set. Set by the fresh arm only.
	failSafePASESession datatype.SessionID
	// closed: Close ran; no watcher expires the fail-safe from here on.
	closed bool
	// failSafeWatch is the expiry watcher of the armed window, nil when
	// none runs: one at a time, replaced on a re-arm and stopped on a
	// disarm ([GeneralCommissioning.startFailSafeWatchLocked]).
	failSafeWatch *failSafeWatch
	// expiryRollbacks counts the expiry hooks running outside g.mu over a
	// fail-safe they disarmed; expiryRollbacksDone is closed when the
	// count returns to zero, nil while it is zero. An arm waits for it
	// (general_commissioning_rollback.go).
	expiryRollbacks     int
	expiryRollbacksDone chan struct{}
	// rollbackPaseCloses and rollbackFabricRemovals count the finished
	// expiry hooks by what they ended: every PASE session (the hook ran
	// the session closer), or the fabric the window's AddNOC added — and
	// a fresh start's by the fabrics it removed or left pending. An
	// arm compares them across its settle to learn whether a rollback it
	// waited for ended its own session (review II, R2-P1-rw-05).
	rollbackPaseCloses     uint64
	rollbackFabricRemovals map[datatype.FabricIndex]uint64
	// rollbackClosedPase are the PASE session ids the session closer
	// (CommissioningSessions.CloseFailSafeSessions) closed in the finished expiry hooks, in
	// order; an arm for a named PASE session looks for its own id among
	// those closed across its settle (ArmOnPaseSession). Emptied when no
	// arm waits (pendingPaseArms).
	rollbackClosedPase []datatype.SessionID
	pendingPaseArms    int
	// failSafeCtx is the role the server was built with
	// ([GeneralCommissioningConfig].FailSafeContext): the start, the
	// commit and the rollback of a fail-safe context. Set once, never nil.
	failSafeCtx FailSafeContext

	// Cumulative FailSafe tracking: once the cumulative cap is hit the
	// bridge must refuse further ArmFailSafe calls with BusyWithOtherAdmin.
	// Mirrors chip src/app/FailSafeContext.cpp:106-133
	// HandleMaxCumulativeFailSafeTimer: a separate timer starts on the first
	// arm (non-zero ExpiryLengthSeconds) and cannot be reset by re-arms.
	failSafeCumulativeStarted  bool
	failSafeCumulativeDeadline time.Time

	// Static config.
	failSafeMaxSeconds       uint16
	cumulativeFailSafeMaxSec uint16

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
	// §10.6.5. Bumped after every successful ArmFailSafe, SetRegulatoryConfig,
	// and CommissioningComplete so DataVersionFilter evaluation correctly
	// detects that the cluster changed.
	// Satisfies [contract.ClusterDataVersion].
	// chip's general-commissioning-server uses ember dirty-marking for every
	// attribute write; matter.js behavior layer auto-tracks DataVersion for
	// state mutations. go-fabric mirrors this with an explicit
	// DataVersionTracker (same pattern as OperationalCredentials).
	// Mirrors chip src/app/clusters/general-commissioning-server/
	// general-commissioning-server.cpp MarkAttributeDirty and matter.js
	// packages/node/src/behaviors/general-commissioning/
	// GeneralCommissioningServer.ts state mutation.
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
		cumulativeFailSafeMaxSec:     cfg.MaxCumulativeFailsafeSeconds,
		failSafeCtx:                  cfg.FailSafeContext,
	}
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

// setArmFabricLocked records the fabric of the arming session as the one
// the fail-safe is armed for and, for an arm that starts the context
// (fresh), as the one that armed it, and tells the attempt tracker of the
// start ([contract.CommissioningSessions].TrackFailSafeAttempt) — under g.mu, so
// the start is recorded before any end of this context can run (matter.js
// packages/protocol/src/protocol/DeviceCommissioner.ts:156-176 at
// effbe2151, beginTimed, which GeneralCommissioningServer.ts:101-113 calls
// only where it creates a new fail-safe context). Caller holds g.mu.
func (g *GeneralCommissioning) setArmFabricLocked(ctx context.Context, fabric datatype.FabricIndex, fresh bool) {
	g.failSafeFabricIndex = fabric
	if fresh {
		g.failSafeArmedFabric = fabric
		if sessions := g.sessions; sessions != nil {
			sessions.TrackFailSafeAttempt(ctx, true)
		}
	}
}

// expiryLocked is what an expiry reports to the role's FailSafeExpired,
// read before the expiry resets the fail-safe. Caller holds g.mu.
func (g *GeneralCommissioning) expiryLocked() FailSafeExpiry {
	e := FailSafeExpiry{ArmedFabric: g.failSafeArmedFabric, OverPASE: g.failSafeOverPASE}
	if g.failSafeFabricAdded {
		e.AddedFabric = g.failSafeFabricIndex
	}
	return e
}

// expiryHook is what runs when the fail-safe expires; it returns the PASE
// session ids the session closer closed.
type expiryHook func(ctx context.Context, fabricIndex datatype.FabricIndex) (closed []datatype.SessionID)

// failSafeExpiryHooksLocked returns what runs when the fail-safe expires:
// the role's rollback ([FailSafeContext].FailSafeExpired with e), then the
// session owner's session closer, whose ids it returns. Caller holds g.mu
// and calls the result without it.
func (g *GeneralCommissioning) failSafeExpiryHooksLocked(e FailSafeExpiry) expiryHook {
	role, sessions := g.failSafeCtx, g.sessions
	return func(ctx context.Context, _ datatype.FabricIndex) (closed []datatype.SessionID) {
		// The sessions close even when the role panics — its participants
		// are host code — so no PASE session keeps its implicit Administer
		// past the fail-safe's end (Fable W6 R3). The panic goes on after.
		if sessions != nil {
			defer func() { closed = sessions.CloseFailSafeSessions(ctx) }()
		}
		role.FailSafeExpired(ctx, e)
		return nil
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
// general-commissioning-server.cpp MarkAttributeDirty(Attribute::Breadcrumb)
// and matter.js packages/node/src/behaviors/general-commissioning/
// GeneralCommissioningServer.ts state.breadcrumb / state.regulatoryConfig
// mutations that bump the cluster-level DataVersion automatically.
func (g *GeneralCommissioning) MatterDataVersion() datatype.DataVersion {
	return g.dataVersion.Current()
}

// BasicCommissioningInfoStruct mirrors Matter §11.10.5.3.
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
			MaxCumulativeFailsafeSeconds: g.cumulativeFailSafeMaxSec,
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
// reports every committed change (Datasource.ts:1473-1476). Found by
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

//nolint:funlen // the arm and the disarm share one hold of g.mu; the pairing signals run after its release
func (g *GeneralCommissioning) handleArmFailSafe(ctx context.Context, fields any) (any, error) {
	req, ok := specserver.RequestOf[gencommdef.ArmFailSafeRequest](fields)
	if !ok {
		return nil, fmt.Errorf("%w: ArmFailSafeRequest expected, got %T", errGencommInvalidArg, fields)
	}
	// sessFabric is the fabric the request holds a fail-safe from
	// ([failSafeHolder]): 0 only for a PASE session before AddNOC. A
	// subject that can hold none — the node itself, a subject nobody
	// stated — neither arms nor disarms: it is no PASE session (Fable W7
	// C6 A60-R; the dispatcher's CheckACL refuses it before the server).
	subject := contract.SubjectOf(ctx)
	sessFabric, holder := failSafeHolder(subject)
	if !holder {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: ArmFailSafe needs a PASE or CASE session")
	}
	g.mu.Lock()
	// The disarm branch unlocks explicitly before firing the revert hook
	// (so the OpCreds rollback never runs under our mutex); this guard
	// keeps the deferred unlock a no-op in that case while every other
	// return path still unlocks normally.
	unlocked := false
	defer func() {
		if !unlocked {
			g.mu.Unlock()
		}
	}()

	// An arm judges the state an expired fail-safe's rollback left, never
	// the state before it (core2 item 1b). A disarm does not wait: it is
	// what a rollback itself may run. An arm whose own session a rollback
	// it settled ended — one it ran or one it waited for — arms nothing
	// (settleArmLocked).
	//
	// sessFabric (above) gates the fail-safe ownership rules below.
	if req.ExpiryLengthSeconds != 0 {
		if err := g.settleArmLocked(ctx, sessFabric, 0); err != nil {
			return nil, err
		}
	}

	// The arm is judged before a new fail-safe context starts, as matter.js
	// judges it (GeneralCommissioningServer.ts:82-88 at effbe2151) before it
	// builds the new context (:101-107): an arm refused BusyWithOtherAdmin
	// runs no FailSafeStarting, so it rolls back no row an earlier rollback
	// left pending, and an arm from that row's own fabric while a window is
	// open is answered BusyWithOtherAdmin, not FAILURE
	// (notes/review/fact-w10.md M1). The start releases
	// g.mu, so the arm is judged again in the hold that records it.
	if resp, done, err := g.judgeAndStartLocked(ctx, subject, sessFabric, req.ExpiryLengthSeconds != 0); done {
		return resp, err
	}

	if req.ExpiryLengthSeconds == 0 {
		// Spec: ExpiryLengthSeconds=0 disarms the fail-safe and resets the
		// cumulative cap so the next commissioning attempt starts fresh.
		// Mirrors chip FailSafeContext::Disarm() which stops both the
		// single-arm timer and the cumulative timer.
		//
		// A disarm before CommissioningComplete must run the SAME revert
		// path the timeout fires: chip's GeneralCommissioningCluster.cpp:429-432
		// (ForceFailSafeTimerExpiry) routes into FailSafeContext.cpp:66-76,
		// which performs the full cleanup (RevertPendingOpCerts + drop the
		// pending fabric). Without the role's FailSafeExpired here a disarm
		// would leak a half-installed NOC: AddNOC's pending fabric is never
		// rolled back, so a re-pair attempt collides with the orphaned entry.
		wasArmed, expiredFabric, expiry := g.failSafeArmed, g.failSafeFabricIndex, g.expiryLocked()
		ended := func() {}
		if wasArmed {
			ended = g.failSafeEndSignalLocked(pairsignal.FailSafeDisarmed)
		}
		g.failSafeArmed = false
		g.failSafeOverPASE = false
		g.stopFailSafeWatchLocked()
		g.failSafeFabricIndex = 0
		g.failSafeCumulativeStarted = false
		// The request's Breadcrumb is not taken: an armed fail-safe expires,
		// and its expiry resets the Breadcrumb to 0; a fail-safe not armed
		// is left without side effect. Mirrors matter.js
		// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:96-99
		// (`if (expiryLengthSeconds === 0) return SuccessResponse` when not
		// armed) and :89-94 → packages/protocol/src/common/FailsafeTimer.ts:61-65
		// (an armed fail-safe expires) → FailsafeContext.ts:318
		// restoreBreadcrumb → ServerNodeFailsafeContext.ts:84-91 (breadcrumb
		// 0); chip GeneralCommissioningCluster.cpp:429-435 ("Don't set the
		// breadcrumb, since expiring the failsafe should reset it anyway").
		if wasArmed {
			g.breadcrumb = 0
		}
		// A tentative terms acceptance of the window goes with it
		// (general_commissioning_tc.go revertTermsLocked).
		termsReverted := wasArmed && g.revertTermsLocked()
		// Only a disarm of an armed fail-safe changes an attribute (the
		// Breadcrumb); a fail-safe that was not armed is left without side
		// effect, its DataVersion included: neither matter.js
		// (GeneralCommissioningServer.ts:96-99 at effbe2151) nor
		// connectedhomeip (GeneralCommissioningCluster.cpp:429-436,
		// FailSafeContext.cpp:145-150 at 043d5633) changes anything there
		// (review II, R2-P6-par-1020).
		if wasArmed {
			g.dataVersion.Bump()
		}
		// Release the cluster lock before firing the hook so
		// OperationalCredentials' rollback (FailSafeControl.RollBackCredentials, which acquires its own lock to perform
		// the AddNOC rollback) runs without our mutex held — matching the
		// timeout path in watchFailSafeExpiry.
		var hook func(ctx context.Context, fabricIndex datatype.FabricIndex)
		if wasArmed {
			hook = g.trackRollbackLocked(g.failSafeExpiryHooksLocked(expiry), expiredFabric)
		}
		g.mu.Unlock()
		unlocked = true
		ended()
		if termsReverted {
			g.changes.Notify(ctx, gencommTCAttrs...)
		}
		if hook != nil {
			hook(ctx, expiredFabric)
		}
		return gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorOk}, nil
	}
	// ExpiryLengthSeconds is not bounded by FailSafeExpiryLengthSeconds: matter.js
	// arms or extends with the value as sent
	// (GeneralCommissioningServer.ts:90-95, :101-107 at effbe2151) and chip
	// arms it as given (GeneralCommissioningCluster.cpp:439-441 at
	// 043d5633, FailSafeContext.cpp:112-120); both end the window at the cumulative
	// limit's own timer, as the clamp below does. The ValueOutsideRange
	// answer the server used to give is no reference's (review 2026-11
	// W3-clusec-05).
	// Cumulative-cap enforcement: once the total commissioning time across
	// all re-arms exceeds MaxCumulativeFailsafeSeconds the bridge must
	// refuse further arms. Mirrors chip src/app/FailSafeContext.cpp:106-133
	// at 043d5633 (ArmFailSafe starts HandleMaxCumulativeFailSafeTimer at
	// :115 on the first arm only), so re-arms cannot reset it.
	now := g.clock.Now()
	if !g.failSafeCumulativeStarted {
		g.failSafeCumulativeStarted = true
		g.failSafeCumulativeDeadline = now.Add(time.Duration(g.cumulativeFailSafeMaxSec) * time.Second)
	} else if now.After(g.failSafeCumulativeDeadline) {
		// Cumulative cap exceeded: return BusyWithOtherAdmin per Matter §11.10.6.2.
		// matter.js has no path for an exceeded cumulative limit; it
		// answers a MatterFlowError of the fail-safe with
		// BusyWithOtherAdmin (GeneralCommissioningServer.ts:122-129 at
		// effbe2151; e.g. "FailSafe already expired.",
		// packages/protocol/src/common/FailsafeTimer.ts:50).
		return gencommdef.ArmFailSafeResponse{
			ErrorCode: gencommdef.CommissioningErrorBusyWithOtherAdmin,
			DebugText: fmt.Sprintf("cumulative fail-safe cap of %d s exceeded", g.cumulativeFailSafeMaxSec),
		}, nil
	}
	// A re-arm extends the fail-safe in force; only an arm from the
	// disarmed state starts a new fail-safe context. matter.js
	// GeneralCommissioningServer #armFailSafe: failsafeContext.extend(...)
	// when isFailsafeArmed, a new ServerNodeFailsafeContext otherwise — so
	// a trusted root or NOC added under the fail-safe survives the re-arm
	// (TC-CGEN-2.2 step 34).
	extending := g.failSafeArmed
	g.failSafeFabricAdded = g.failSafeFabricAdded && extending
	g.failSafeOverPASE = extending && g.failSafeOverPASE || !extending && (sessFabric == 0 || contract.SubjectOf(ctx).IsPASE())
	if !extending {
		g.failSafePASESession = InvokeSessionIDFromContext(ctx)
	}
	g.failSafeArmed = true
	g.failSafeExpiresAt = now.Add(time.Duration(req.ExpiryLengthSeconds) * time.Second)
	// The cumulative limit is a timer of its own that expires the fail-safe,
	// so no re-arm carries the deadline past it. Mirrors matter.js
	// packages/protocol/src/common/FailsafeTimer.ts:33-35 (the max cumulative
	// timer, started with the context, calls expire()).
	if g.failSafeExpiresAt.After(g.failSafeCumulativeDeadline) {
		g.failSafeExpiresAt = g.failSafeCumulativeDeadline
	}
	g.breadcrumb = req.Breadcrumb
	// Capture the requesting fabric so CommissioningComplete can verify
	// that the *same* CASE fabric closes the window the PASE/CASE
	// session opened. PASE sessions surface as fabric==0, which is OK
	// here — only Complete is fabric-gated.
	g.setArmFabricLocked(ctx, sessFabric, !extending)
	// Bump DataVersion on successful arm so Apple's MTRDevice sees the cluster
	// changed and does not skip it with DataVersionFilter=0.
	// Mirrors chip src/app/clusters/general-commissioning-server/
	// general-commissioning-server.cpp MarkAttributeDirty.
	g.dataVersion.Bump()

	g.startFailSafeWatchLocked(ctx, g.failSafeFabricIndex, g.failSafeExpiresAt)
	armed := g.failSafeArmSignalLocked("command", extending, uint32(req.ExpiryLengthSeconds))
	// A new fail-safe context started after the arm was judged and before
	// it was recorded (startFailSafeLocked, the role's FailSafeStarting), as
	// matter.js GeneralCommissioningServer.ts:90-116 at effbe2151 extends the
	// one in force (:90-95) and otherwise creates a new
	// ServerNodeFailsafeContext (:101-107) and begins the timed
	// commissioning (:113).
	g.mu.Unlock()
	unlocked = true
	armed()
	return gencommdef.ArmFailSafeResponse{ErrorCode: gencommdef.CommissioningErrorOk}, nil
}

// judgeAndStartLocked judges the arm (judgeArmLocked) and, for an arm
// (arming) the judgement lets through, starts a new fail-safe context on a
// disarmed fail-safe (startFailSafeLocked) and judges again in the hold
// that records it, since the start released g.mu. done is true with the
// answer — a refusal or the start's error — when ArmFailSafe ends here.
// Caller holds g.mu.
func (g *GeneralCommissioning) judgeAndStartLocked(ctx context.Context, subject contract.Subject, sessFabric datatype.FabricIndex, arming bool) (resp any, done bool, err error) {
	if r, refused := g.judgeArmLocked(subject, sessFabric); refused {
		return r, true, nil
	}
	if !arming {
		return nil, false, nil
	}
	if err := g.startFailSafeLocked(ctx, sessFabric, true); err != nil {
		return nil, true, err
	}
	if r, refused := g.judgeArmLocked(subject, sessFabric); refused {
		return r, true, nil
	}
	return nil, false, nil
}

// judgeArmLocked is ArmFailSafe's judgement of subject, holding a
// fail-safe from sessFabric ([failSafeHolder]): the BusyWithOtherAdmin
// answer and true when the arm or disarm is refused, else false. Caller
// holds g.mu.
func (g *GeneralCommissioning) judgeArmLocked(subject contract.Subject, sessFabric datatype.FabricIndex) (gencommdef.ArmFailSafeResponse, bool) {
	// (a) A session that is not PASE may not arm the fail-safe while a
	// commissioning window is open and the fail-safe is not yet armed: the
	// short window is reserved for the PASE commissioner. Mirrors matter.js
	// GeneralCommissioningServer.ts:82-86 at effbe2151 (`!isFailsafeArmed &&
	// windowStatus !== WindowNotOpen && !session.isPase` → BusyWithOtherAdmin;
	// the PASE test is :85) and chip GeneralCommissioningCluster.cpp:424-425
	// at 043d5633. PASE is the subject's AuthMode, so a PASE session AddNOC
	// adopted (it carries fabric X) is still PASE here, as matter.js's
	// `session.isPase`. A subject that holds no fail-safe was refused above
	// (failSafeHolder). The window hook is only consulted when wired; test
	// paths without it fall through (no window means no reservation to
	// protect).
	if !g.failSafeArmed && !subject.IsPASE() && g.sessions != nil && g.sessions.CommissioningWindowOpen() {
		return gencommdef.ArmFailSafeResponse{
			ErrorCode: gencommdef.CommissioningErrorBusyWithOtherAdmin,
			DebugText: "the open commissioning window reserves the fail-safe for PASE",
		}, true
	}

	// (b)+(c) Ownership: once the fail-safe is armed by a fabric, only that
	// same fabric may re-arm OR disarm it — regardless of window state. A
	// different fabric attempting either leaves the fail-safe unchanged and
	// is rejected with BusyWithOtherAdmin. This stops fabric B from
	// disarming fabric A's fail-safe mid-commissioning (which would roll
	// back A's pending NOC) or hijacking A's arm. Mirrors matter.js
	// FailsafeTimer.reArm (FailsafeTimer.ts:53-57): a fabricIndex mismatch
	// throws, which GeneralCommissioningServer maps to BusyWithOtherAdmin.
	if g.failSafeArmed && g.failSafeFabricIndex != sessFabric {
		return gencommdef.ArmFailSafeResponse{
			ErrorCode: gencommdef.CommissioningErrorBusyWithOtherAdmin,
			DebugText: fmt.Sprintf("fail-safe owned by fabric %d; requesting fabric %d rejected", g.failSafeFabricIndex, sessFabric),
		}, true
	}
	return gencommdef.ArmFailSafeResponse{}, false
}

// failSafeWatch is one expiry watcher: its timer and the channel that
// ends it early.
type failSafeWatch struct {
	timer clock.Timer
	stop  chan struct{}
	// fabricIndex is what its expiry hook is called with.
	fabricIndex datatype.FabricIndex
}

// startFailSafeWatchLocked replaces the expiry watcher by one for a
// window that ends at expiresAt. It runs with or without an expiry hook:
// the expiry has effects of the cluster's own — the window ends, the
// Breadcrumb resets, a tentative terms acceptance reverts — which the
// command paths judge by the armed flag the watcher clears (review II,
// R2-P1-core-05). One
// watcher serves the window: before, every arm and re-arm started a
// goroutine that slept to its own deadline, so a commissioner that
// re-armed every few seconds left one parked per re-arm until that
// deadline (review II, W2-conc-15).
//
// The watcher runs under ctx without its cancellation and deadline
// (context.WithoutCancel): the arm's context carries the request's values
// to the expiry hook, but it does not bound the window — an arm whose
// caller's context ends before the deadline (a host's ArmFailSafeFor
// under a timeout, a request context that ends with its exchange) still
// expires and rolls back (#814). The watcher ends only by its timer,
// by stopFailSafeWatchLocked (re-arm, disarm, expiry) and by close.
//
// Mirrors matter.js packages/protocol/src/common/FailsafeTimer.ts:#startFailsafeTimer
// (:96-100): the timer belongs to the FailsafeTimer, not to the arming
// exchange, and ends by expire, complete, reArm or close (:38-94);
// packages/node/src/behaviors/general-commissioning/GeneralCommissioningServer.ts:#armFailSafe
// arms a new fail-safe with the session, not the exchange (:101-107), and
// the timer gets the fabric and the expiry callback only
// (packages/protocol/src/common/FailsafeContext.ts:69-74); a re-arm passes
// its exchange (:90-95), which reArm uses only to expire at once on
// expiry 0 (FailsafeTimer.ts:61-65) — the timer it restarts (:70) is not
// bound to it. Handing the arm's values to the expiry hook has no
// matter.js counterpart. It keeps the request's values rather than
// entering (concept v15 A15): the expiry's rollback is a security path
// whose reads of them #811 does not change.
// Caller holds g.mu.
func (g *GeneralCommissioning) startFailSafeWatchLocked(ctx context.Context, fabricIndex datatype.FabricIndex, expiresAt time.Time) {
	g.stopFailSafeWatchLocked()
	ctx = context.WithoutCancel(ctx)
	w := &failSafeWatch{
		timer:       g.clock.NewTimer(clock.Until(g.clock, expiresAt)),
		stop:        make(chan struct{}),
		fabricIndex: fabricIndex,
	}
	g.failSafeWatch = w
	go g.watchFailSafeExpiry(ctx, fabricIndex, w)
}

// close ends the fail-safe's expiry watcher and waits for every expiry
// rollback in flight — OperationalCredentials' rollback, the participants',
// the PASE close — until it returns or ctx ends, which is the error; from
// then on no deadline expires the fail-safe. The node calls it when it
// stops, before its store goes (review II, R2-P2-stop-06): a rollback that
// began before the stop no longer writes after it. The node expires an
// armed fail-safe first ([FailSafeControl.ExpireFailSafe]; review II,
// R2-P6-fsm-2411); Close itself rolls nothing back, and what a host that
// calls it alone leaves uncommitted is rolled back by the next start. From
// Close on no arm is taken — ArmFailSafe and the internal arms answer
// FAILURE — so the node closes the server before it expires the fail-safe
// at its stop. It may be called again after an error. The role reaches it
// through [FailSafeControl.Close]; it is no method a host reaches through
// the node's root (Fable W6 H3).
func (g *GeneralCommissioning) close(ctx context.Context) error {
	g.mu.Lock()
	g.closed = true
	g.stopFailSafeWatchLocked()
	if sessions := g.sessions; sessions != nil {
		// What expires from here on is the stop's, not an attempt's.
		sessions.TrackFailSafeAttempt(ctx, false)
	}
	for {
		done := g.expiryRollbacksDone
		g.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return fmt.Errorf("core: GeneralCommissioning: wait for the fail-safe's rollback: %w", ctx.Err())
		}
		g.mu.Lock()
	}
}

// stopFailSafeWatchLocked ends the expiry watcher, if one runs: the
// window it watched was re-armed or disarmed. Caller holds g.mu.
func (g *GeneralCommissioning) stopFailSafeWatchLocked() {
	w := g.failSafeWatch
	if w == nil {
		return
	}
	g.failSafeWatch = nil
	w.timer.Stop()
	close(w.stop)
}

// watchFailSafeExpiry blocks until w's timer fires (or w is stopped) and
// runs the expiry (the role's FailSafeExpired) iff the fail-safe is
// still armed and due at that moment. Runs in the one goroutine
// [GeneralCommissioning.startFailSafeWatchLocked] starts per window.
func (g *GeneralCommissioning) watchFailSafeExpiry(ctx context.Context, fabricIndex datatype.FabricIndex, w *failSafeWatch) {
	defer w.timer.Stop()
	select {
	case <-w.stop:
		return
	case <-w.timer.C():
	}
	g.mu.Lock()
	if g.failSafeWatch == w {
		g.failSafeWatch = nil
	}
	if g.closed || !g.failSafeArmed || g.failSafeExpiresAt.After(g.clock.Now()) {
		g.mu.Unlock()
		return
	}
	after := g.expireLocked(fabricIndex)
	g.mu.Unlock()
	after(ctx)
}

// expireLocked ends the armed fail-safe as its deadline does, and returns
// what then runs without g.mu: the change notifications and the expiry
// hook, recorded as a rollback in flight until it returns. Caller holds
// g.mu.
func (g *GeneralCommissioning) expireLocked(fabricIndex datatype.FabricIndex) func(ctx context.Context) {
	cause := pairsignal.FailSafeTimer
	if g.failSafeCumulativeStarted && !g.failSafeExpiresAt.Before(g.failSafeCumulativeDeadline) {
		cause = pairsignal.FailSafeCumulative
	}
	ended := g.failSafeEndSignalLocked(cause)
	hadBreadcrumb := g.breadcrumb != 0
	expiry := g.expiryLocked()
	g.failSafeArmed = false
	g.failSafeOverPASE = false
	g.stopFailSafeWatchLocked()
	// chip's GeneralCommissioningCluster.cpp:146 (kFailSafeTimerExpired
	// branch) clears the Breadcrumb when the fail-safe expires —
	// it SHALL be 0 then (step 10 of the cleanup in Core §11.10.7.2).
	// Apple's HomeKitDaemon reads Breadcrumb post-failsafe and a stale non-zero value can confuse the commissioning-recovery
	// flow.
	g.breadcrumb = 0
	// Reset the cumulative cap so the next commissioning attempt
	// starts fresh. Mirrors chip FailSafeContext::HandleMaxCumulativeFailSafeTimer
	// which stops when the fail-safe expires.
	g.failSafeCumulativeStarted = false
	termsReverted := g.revertTermsLocked()
	// As the disarm, ExpireFailSafe and ArmFailSafeFor(0) paths do:
	// the expiry changed the cluster (review II, R2-P1-core-02).
	g.dataVersion.Bump()
	hook := g.trackRollbackLocked(g.failSafeExpiryHooksLocked(expiry), g.failSafeFabricIndex)
	return func(ctx context.Context) {
		ended()
		if termsReverted {
			g.changes.Notify(ctx, gencommTCAttrs...)
		}
		// The reset is reported like any other change of the attribute:
		// chip's kFailSafeTimerExpired branch calls SetBreadCrumb(0)
		// (GeneralCommissioningCluster.cpp:145-146 at 043d5633), which
		// notifies when the value moved (:377-381); no command of this
		// cluster runs here, so the bridge's invoke comparison cannot
		// see it.
		if hadBreadcrumb {
			g.changes.Notify(ctx, gencommAttrBreadcrumb)
		}
		if hook != nil {
			hook(ctx, fabricIndex)
		}
	}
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
		if _, err := g.settleExpiryLocked(ctx); err != nil {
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
	if !g.failSafeArmed || !g.failSafeExpiresAt.After(g.clock.Now()) {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{
			ErrorCode: gencommdef.CommissioningErrorNoFailSafe,
			DebugText: "fail-safe not armed",
		}, nil, nil
	}
	// Plain equality, as both references have it — chip
	// FailSafeContext.h:95-99 MatchesFabricIndex, matter.js
	// GeneralCommissioningServer.ts:240-246 at effbe2151, where an undefined
	// associated fabric never matches.
	//
	// This used to read `g.failSafeFabricIndex != 0 && ...`, tolerating a
	// window armed over PASE (which stamps fabric 0) so that a first pairing
	// could complete over CASE. The cost was that ANY already-authorised
	// fabric could complete a window it did not open — aborting a peer
	// admin's commissioning and committing half-installed state without the
	// expiry rollback ever running.
	//
	// The references avoid that tolerance because AddNOC re-stamps the
	// context onto the fabric it installed. This module does that now too
	// ([FailSafeControl.SetCurrentFabric]), so equality is correct here and
	// a first pairing still completes: by the time CommissioningComplete
	// arrives, the window belongs to the fabric AddNOC created.
	if sessFabric != g.failSafeFabricIndex {
		g.mu.Unlock()
		return gencommdef.CommissioningCompleteResponse{
			ErrorCode: gencommdef.CommissioningErrorInvalidAuthentication,
			DebugText: fmt.Sprintf("session fabric %d != failsafe fabric %d", sessFabric, g.failSafeFabricIndex),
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
	if g.tcTouched {
		g.tcCommitted, g.tcTemporal, g.tcTouched = g.tcTemporal, nil, false
	}
	ended := g.failSafeEndSignalLocked(pairsignal.FailSafeCommissioned)
	g.failSafeArmed = false
	g.failSafeOverPASE = false
	g.stopFailSafeWatchLocked()
	g.failSafeFabricIndex = 0
	g.breadcrumb = 0
	// Reset the cumulative cap on successful CommissioningComplete so the
	// next pair attempt starts with a fresh cumulative window.
	g.failSafeCumulativeStarted = false
	// Bump DataVersion on commissioning complete so subscribers see the
	// cluster-state flip. Mirrors chip MarkAttributeDirty(Breadcrumb) on the
	// success path and matter.js GeneralCommissioningServer.ts state mutation
	// on CommissioningComplete.
	g.dataVersion.Bump()
	sessions := g.sessions
	// The hooks run without the lock — they may take arbitrary locks
	// (commissioning window mutex, mDNS unpublish, …) — and after the
	// commit's hold is released.
	g.mu.Unlock()
	ended()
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
		// CommissioningComplete (Matter §11.20.6.1). Wire the same
		// behaviour via the daemon-supplied hook so the window does
		// not stay open until its full timeout (typ. 180s) and admit
		// a second, unintended fabric.
		g.commissioningComplete.emit(ctx, g.logger(), "commissioning_complete", sessFabric)
	}, nil
}

// armFailSafeFor is [FailSafeControl.ArmFailSafeFor]; forSession says the arm is made for a
// session that exists now (the PASE auto-arm), whose fabricIndex the
// rollback of a due window, or one in flight it waits for, may end — then
// nothing is armed. An arm for a
// session to come (OpenCommissioningWindow's) arms either way.
func (g *GeneralCommissioning) armFailSafeFor(ctx context.Context, seconds uint32, fabricIndex datatype.FabricIndex, forSession bool, paseSession datatype.SessionID) error {
	if seconds == 0 {
		// A zero-second arm is a DISARM request, a pure state reset: it
		// does NOT run the arm logic below (now+0 is immediately expired,
		// so watchFailSafeExpiry would run the expiry at once) and does NOT
		// run the role's FailSafeExpired — a caller inside that hook would
		// otherwise re-enter it without end. The wire
		// ArmFailSafe(ExpiryLengthSeconds=0) in handleArmFailSafe and
		// ExpireFailSafe are the disarms that roll the window back.
		g.mu.Lock()
		g.failSafeArmed = false
		g.failSafeOverPASE = false
		g.stopFailSafeWatchLocked()
		g.failSafeFabricIndex = 0
		g.failSafeCumulativeStarted = false
		// Matter §11.10.6.1: Breadcrumb SHALL be 0 once the fail-safe is no
		// longer armed. Bump DataVersion so Apple's MTRDevice invalidates its
		// cached snapshot, matching the wire-disarm and expiry paths.
		g.breadcrumb = 0
		termsReverted := g.revertTermsLocked()
		g.dataVersion.Bump()
		g.mu.Unlock()
		if termsReverted {
			g.changes.Notify(ctx, gencommTCAttrs...)
		}
		return nil
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return errGencommClosed
	}
	// The settle and the fresh start release the lock around the hooks they
	// run and hold it again on return, on a panic of a hook too; this guard
	// frees it then, as handleArmFailSafe's does, while every return below
	// unlocks before it returns (review II, R2-P2-rr-dev-03).
	unlocked := false
	defer func() {
		if !unlocked {
			g.mu.Unlock()
		}
	}()
	// An arm judges the state an expired fail-safe's rollback left: a due
	// window is expired first, a rollback in flight waited for (core2
	// item 1b). So a window armed now is not due, and fresh is "disarmed".
	var err error
	if forSession {
		if err = g.settleArmLocked(ctx, fabricIndex, paseSession); err == nil {
			err = g.startFailSafeLocked(ctx, fabricIndex, true)
		}
	} else if _, err = g.settleExpiryLocked(ctx); err == nil {
		err = g.startFailSafeLocked(ctx, fabricIndex, false)
	}
	if err != nil {
		return err
	}
	// An arm for a session leaves a fail-safe another fabric armed alone,
	// in the same lock hold as its check (matter.js extend refuses another
	// fabric, FailsafeTimer.ts:53-57 at effbe2151; review II,
	// R2-P2-comm-08).
	if forSession && g.failSafeArmed && g.failSafeFabricIndex != fabricIndex {
		return nil
	}
	// ArmFailSafeFor refuses it: an arm for another fabric would re-stamp
	// the window, so its expiry would report the other window's added
	// fabric under this one and this fabric's CommissioningComplete would
	// commit the other window's row (review II, R2-P6-fsm-1017).
	if !forSession && g.failSafeArmed && g.failSafeFabricIndex != fabricIndex {
		return fmt.Errorf("%w: armed for fabric %d, not %d", errGencommArmedForAnotherFabric, g.failSafeFabricIndex, fabricIndex)
	}
	fresh := !g.failSafeArmed
	g.failSafeFabricAdded = g.failSafeFabricAdded && !fresh
	if fresh {
		g.failSafeOverPASE = fabricIndex == 0
		g.failSafePASESession = paseSession
	}
	now := g.clock.Now()
	// An arm from the disarmed state — the PASE auto-arm included — starts
	// the new context's cumulative limit, as the wire arm does: connectedhomeip
	// FailSafeContext::ArmFailSafe starts the max-cumulative timer whenever
	// it arms from disarmed (src/app/FailSafeContext.cpp:112-115 at
	// 043d5633), the arm on PASE establishment among them
	// (src/app/server/CommissioningWindowManager.cpp:275); matter.js builds
	// a new ServerNodeFailsafeContext with maxCumulativeFailsafe
	// (GeneralCommissioningServer.ts:101-107 at effbe2151), whose timer
	// starts with it (packages/protocol/src/common/FailsafeTimer.ts:33-35).
	// Before, a chain of PASE sessions re-armed without a limit (review II,
	// R2-P3-pase-02).
	if fresh || !g.failSafeCumulativeStarted {
		g.failSafeCumulativeStarted = true
		g.failSafeCumulativeDeadline = now.Add(time.Duration(g.cumulativeFailSafeMaxSec) * time.Second)
	}
	g.failSafeArmed = true
	g.failSafeExpiresAt = now.Add(time.Duration(seconds) * time.Second)
	// No arm carries the deadline past the cumulative limit, as the wire
	// arm's does not.
	if g.failSafeExpiresAt.After(g.failSafeCumulativeDeadline) {
		g.failSafeExpiresAt = g.failSafeCumulativeDeadline
	}
	// The PASE auto-arm (forSession) keeps the Breadcrumb, fresh or not, as
	// matter.js arms a new PASE session's fail-safe with the current one
	// (GeneralCommissioningServer.ts:66 `breadcrumb: this.state.breadcrumb`,
	// written back at :118-120, at effbe2151): a value written while the
	// fail-safe was disarmed stays (review II, R2-P2-rr-dev-07). A re-arm
	// keeps it too, and so does ArmFailSafeFor's fresh arm, which carries no
	// Breadcrumb of its own (review II, N-findev-4).
	g.setArmFabricLocked(ctx, fabricIndex, fresh)
	g.dataVersion.Bump()
	g.startFailSafeWatchLocked(ctx, fabricIndex, g.failSafeExpiresAt)
	via := "internal"
	if forSession {
		via = "pase"
	}
	armed := g.failSafeArmSignalLocked(via, !fresh, seconds)
	g.mu.Unlock()
	unlocked = true
	armed()
	// An arm from the disarmed state starts a new fail-safe context — the
	// PASE auto-arm included, as matter.js arms a new
	// ServerNodeFailsafeContext when the PASE session is established — so
	// nothing an aborted earlier attempt left pending carries over
	// (TC-CGEN-2.4): the role's FailSafeStarting ran before the arm
	// (startFailSafeLocked).
	return nil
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
	g.mu.Lock()
	if !g.failSafeArmed {
		g.mu.Unlock()
		return
	}
	g.expireNowLocked(ctx, pairsignal.FailSafeShutdown)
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
	g.mu.Lock()
	if !g.failSafeArmed || !g.failSafeOverPASE {
		g.mu.Unlock()
		return
	}
	g.expireNowLocked(ctx, pairsignal.FailSafeRevoked)
}

// expireFailSafeOfPASESession is
// [GeneralCommissioning.expireFailSafeArmedOverPASE] for the fail-safe
// whose context the PASE session id started. The bridge calls it for a
// session it closes because its window went: a pairing of the next window
// can have armed its own by then.
func (g *GeneralCommissioning) expireFailSafeOfPASESession(ctx context.Context, id datatype.SessionID) {
	g.mu.Lock()
	if !g.failSafeArmed || !g.failSafeOverPASE || id == 0 || g.failSafePASESession != id {
		g.mu.Unlock()
		return
	}
	g.expireNowLocked(ctx, pairsignal.FailSafeRevoked)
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
	g.mu.Lock()
	if !g.failSafeArmed || !g.failSafeOverPASE {
		g.mu.Unlock()
		return
	}
	g.expireNowLocked(ctx, pairsignal.FailSafeSessionClosed)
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
	g.mu.Lock()
	if fabricIndex == 0 || !g.failSafeArmed || g.failSafeFabricIndex != fabricIndex {
		g.mu.Unlock()
		return
	}
	g.expireNowLocked(ctx, pairsignal.FailSafeFabricRemoved)
}

// expireNowLocked expires the armed fail-safe at once and runs its
// rollback; g.mu is held and released.
func (g *GeneralCommissioning) expireNowLocked(ctx context.Context, cause string) {
	ended := g.failSafeEndSignalLocked(cause)
	fabric := g.failSafeFabricIndex
	expiry := g.expiryLocked()
	g.failSafeArmed = false
	g.failSafeOverPASE = false
	g.stopFailSafeWatchLocked()
	g.failSafeFabricIndex = 0
	g.failSafeCumulativeStarted = false
	g.breadcrumb = 0
	termsReverted := g.revertTermsLocked()
	g.dataVersion.Bump()
	hook := g.trackRollbackLocked(g.failSafeExpiryHooksLocked(expiry), fabric)
	g.mu.Unlock()
	ended()
	if termsReverted {
		g.changes.Notify(ctx, gencommTCAttrs...)
	}
	if hook != nil {
		hook(ctx, fabric)
	}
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
	if !g.failSafeArmed {
		return
	}
	g.failSafeFabricIndex = idx
	g.failSafeFabricAdded = idx != 0
}

// FailSafeArmed reports whether a fail-safe window is currently
// active. Used by the OperationalCredentials cluster (Stufe 4) to
// gate AddNOC / AddTrustedRootCertificate.
func (g *GeneralCommissioning) FailSafeArmed() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.failSafeArmed && g.failSafeExpiresAt.After(g.clock.Now())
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
	if !g.failSafeArmed || !g.failSafeExpiresAt.After(g.clock.Now()) {
		return 0, false
	}
	return g.failSafeFabricIndex, true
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
// The check and the arm are one step (armFailSafeFor). Opening a
// commissioning window arms nothing (owner decision 47): this arm, or the
// commissioner's ArmFailSafe, is what arms the fail-safe of a
// commissioning.
//
// The arm is refused only when a rollback it settled — one it ran over a
// due window, or one in flight it waited for — closed sessionID, or when
// ctx ended while it waited. A rollback's sessions are named by the
// session closer ([contract.CommissioningSessions].CloseFailSafeSessions). The
// caller closes the session on an error, as connectedhomeip does when
// this arm fails ("Don't allow a PASE session to hang around without a
// fail-safe", src/app/server/CommissioningWindowManager.cpp:279-280 at
// 043d5633): without the close the session kept its implicit Administer
// with no fail-safe to end it (review II, R2-P3-pase-03).
func (g *GeneralCommissioning) armOnPaseSession(ctx context.Context, sessionID datatype.SessionID) error {
	return g.armFailSafeFor(ctx, uint32(PaseSessionAutoArmSeconds), 0, true, sessionID)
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

// failSafeEndSignalLocked is the pairing recorder's record of the end of
// the armed fail-safe for cause — the cause both references drop at their
// shared rollback path (connectedhomeip FailSafeContext.cpp:88-95, matter.js
// FailsafeContext.ts:269-273 at the pins of
// notes/reads/2026-12-14-fact-pairing-report-node.md §1.4), so it is taken
// at the entry — to run once g.mu is released. Caller holds g.mu, before
// the end resets the state.
func (g *GeneralCommissioning) failSafeEndSignalLocked(cause string) func() {
	p := g.pairSink.Load()
	if p == nil {
		return func() {}
	}
	e := pairsignal.Event{
		At: g.clock.Now(), Kind: pairsignal.FailSafeEnded, Cause: cause,
		FabricIndex: uint8(g.failSafeFabricIndex), FabricAdded: g.failSafeFabricAdded, Expires: g.failSafeExpiresAt,
	}
	if g.failSafeCumulativeStarted {
		e.Cumulative = g.failSafeCumulativeDeadline
	}
	return func() { (*p)(e) }
}

// failSafeArmSignalLocked is the pairing recorder's record of an arm (via
// "pase", "command" or "internal"; extended when it extended an armed
// one), to run once g.mu is released. Caller holds g.mu, after the arm.
func (g *GeneralCommissioning) failSafeArmSignalLocked(via string, extended bool, seconds uint32) func() {
	p := g.pairSink.Load()
	if p == nil {
		return func() {}
	}
	e := pairsignal.Event{
		At: g.clock.Now(), Kind: pairsignal.FailSafeArmed, Cause: via, Extended: extended, Seconds: seconds,
		FabricIndex: uint8(g.failSafeFabricIndex), Expires: g.failSafeExpiresAt, Cumulative: g.failSafeCumulativeDeadline,
	}
	return func() { (*p)(e) }
}
