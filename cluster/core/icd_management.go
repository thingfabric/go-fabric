// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/icd"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// ICDFastPollingInterval is the MRP backoff addend of a node operating as an
// ICD: an ICD in active mode polls for the acknowledgement only at its
// fast-poll cadence, so the sender pads its retransmission backoff by one
// such interval (Core §4.12.2.1). Mirrors matter.js
// IcdManagementServer.ts:53 (ICD_FAST_POLLING_INTERVAL).
const ICDFastPollingInterval = 200 * time.Millisecond

// The server's constants (IcdManagementServer.ts:89-113).
const (
	// minLITActiveModeThresholdMs is the shortest ActiveModeThreshold of
	// a LIT ICD (Core §9.15.1.6.2), MIN_LIT_ACTIVE_MODE_THRESHOLD.
	minLITActiveModeThresholdMs = 5000
	// stayActivePromiseFloor caps the guaranteed minimum of a
	// StayActiveRequest promise at min(30 s, requested) (Core
	// §9.16.7.5.1.1), STAY_ACTIVE_PROMISE_FLOOR.
	stayActivePromiseFloor = 30 * time.Second
)

// instructionRequiredTriggerHints are the UserActiveModeTriggerHint bits
// that need a non-empty instruction; the LightsBlink bits depend on it but
// may leave it empty (Core §9.16.6.7). Mirrors
// IcdManagementServer.ts:104-113 (INSTRUCTION_REQUIRED_TRIGGER_HINTS).
var instructionRequiredTriggerHints = []struct {
	bit  icddef.UserActiveModeTriggerBitmap
	name string
}{
	{icddef.UserActiveModeTriggerCustomInstruction, "customInstruction"},
	{icddef.UserActiveModeTriggerActuateSensorSeconds, "actuateSensorSeconds"},
	{icddef.UserActiveModeTriggerActuateSensorTimes, "actuateSensorTimes"},
	{icddef.UserActiveModeTriggerResetButtonSeconds, "resetButtonSeconds"},
	{icddef.UserActiveModeTriggerResetButtonTimes, "resetButtonTimes"},
	{icddef.UserActiveModeTriggerSetupButtonSeconds, "setupButtonSeconds"},
	{icddef.UserActiveModeTriggerSetupButtonTimes, "setupButtonTimes"},
	{icddef.UserActiveModeTriggerAppDefinedButton, "appDefinedButton"},
}

// ErrICDManagementConfig wraps every refused ICD Management configuration —
// matter.js's ImplementationError from initialize (IcdManagementServer.ts:184-229).
var ErrICDManagementConfig = errors.New("core: invalid ICD Management configuration")

// ErrICDOperatingMode reports a SetOperatingMode or
// WithdrawForcedOperatingMode the server's features do not allow
// (IcdManagementServer.ts:666-700).
var ErrICDOperatingMode = errors.New("core: ICD operating mode")

// ICDManagementStore is what the server persists to: the store.ICD area and
// the fabric list it prunes the registrations of departed fabrics against.
// store.Port satisfies it.
type ICDManagementStore interface {
	store.ICD
	ListFabrics(ctx context.Context) ([]store.FabricRecord, error)
}

// ICDManagementConfig configures [NewICDManagement]. A zero duration or
// count is the schema default (icd-management.element.ts:31-69):
// IdleModeDuration 1 s, ActiveModeDuration 300 ms, ActiveModeThreshold
// 300 ms, ClientsSupportedPerFabric 1, MaximumCheckInBackoff 1 s.
type ICDManagementConfig struct {
	// Features is the FeatureMap; zero is CheckInProtocolSupport alone,
	// matter.js's IcdManagementServer (IcdManagementServer.ts:838).
	Features icddef.Feature
	// IdleModeDuration is in seconds, 1 to 64800.
	IdleModeDuration uint32
	// ActiveModeDuration is in milliseconds.
	ActiveModeDuration uint32
	// ActiveModeThreshold is in milliseconds; a LIT ICD needs at least
	// 5000.
	ActiveModeThreshold uint16
	// ClientsSupportedPerFabric is the number of registrations a fabric
	// may hold.
	ClientsSupportedPerFabric uint16
	// MaximumCheckInBackoff is in seconds, at least IdleModeDuration.
	MaximumCheckInBackoff uint32
	// UserActiveModeTriggerHint and UserActiveModeTriggerInstruction are
	// served with the UserActiveModeTrigger feature, the instruction only
	// when it is not empty.
	UserActiveModeTriggerHint        icddef.UserActiveModeTriggerBitmap
	UserActiveModeTriggerInstruction string
	// OperatingMode is the initial OperatingMode, mandatory with
	// LongIdleTimeSupport, which has no default for it; the server then
	// derives it from the registrations (or a forced DSLS mode).
	OperatingMode *icddef.OperatingModeEnum
	// Store persists the registrations and the counter; nil persists
	// nothing.
	Store ICDManagementStore
	// Clock times the active window; nil is the system clock.
	Clock clock.Clock
	// Logger receives the server's lines; nil is slog.Default.
	Logger *slog.Logger
}

func (c ICDManagementConfig) withDefaults() ICDManagementConfig {
	if c.Features == 0 {
		c.Features = icddef.FeatureCheckInProtocolSupport
	}
	c.IdleModeDuration = cmp.Or(c.IdleModeDuration, 1)
	c.ActiveModeDuration = cmp.Or(c.ActiveModeDuration, 300)
	c.ActiveModeThreshold = cmp.Or(c.ActiveModeThreshold, 300)
	c.ClientsSupportedPerFabric = cmp.Or(c.ClientsSupportedPerFabric, 1)
	c.MaximumCheckInBackoff = cmp.Or(c.MaximumCheckInBackoff, 1)
	return c
}

func (c ICDManagementConfig) has(f icddef.Feature) bool { return c.Features&f != 0 }

// Validate refuses what matter.js's initialize refuses
// (IcdManagementServer.ts:184-229), after the defaults: an idle duration
// shorter than the active one (Core §9.16.6.1), a maximum back-off shorter
// than the idle duration (§9.16.6.10), LongIdleTimeSupport without
// CheckInProtocolSupport, a LIT threshold under 5 s (§9.15.1.6.2), a LIT
// configuration without its OperatingMode, and a trigger hint that needs
// an instruction without one (§9.16.6.7-8). Every error wraps
// [ErrICDManagementConfig] and names the field.
func (c ICDManagementConfig) Validate() error {
	c = c.withDefaults()
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: "+format, append([]any{ErrICDManagementConfig}, args...)...))
	}
	if c.IdleModeDuration > 64800 {
		fail("IdleModeDuration (%d s) exceeds 64800 s", c.IdleModeDuration)
	}
	if uint64(c.IdleModeDuration)*1000 < uint64(c.ActiveModeDuration) {
		fail("IdleModeDuration (%d s) must be >= ActiveModeDuration (%d ms)", c.IdleModeDuration, c.ActiveModeDuration)
	}
	if c.MaximumCheckInBackoff < c.IdleModeDuration {
		fail("MaximumCheckInBackoff (%d s) must be >= IdleModeDuration (%d s)", c.MaximumCheckInBackoff, c.IdleModeDuration)
	}
	lits := c.has(icddef.FeatureLongIdleTimeSupport)
	if lits && !c.has(icddef.FeatureCheckInProtocolSupport) {
		fail("LongIdleTimeSupport requires the CheckInProtocolSupport feature")
	}
	if c.has(icddef.FeatureDynamicSitLitSupport) && !lits {
		fail("DynamicSitLitSupport requires the LongIdleTimeSupport feature")
	}
	if lits && c.ActiveModeThreshold < minLITActiveModeThresholdMs {
		fail("a LIT ICD requires ActiveModeThreshold (%d ms) >= %d ms", c.ActiveModeThreshold, minLITActiveModeThresholdMs)
	}
	if lits && c.OperatingMode == nil {
		fail("OperatingMode is mandatory with LongIdleTimeSupport")
	}
	if c.has(icddef.FeatureUserActiveModeTrigger) && c.UserActiveModeTriggerInstruction == "" {
		for _, h := range instructionRequiredTriggerHints {
			if c.UserActiveModeTriggerHint&h.bit != 0 {
				fail("UserActiveModeTriggerHint.%s requires a non-empty UserActiveModeTriggerInstruction", h.name)
				break
			}
		}
	}
	if len(c.UserActiveModeTriggerInstruction) > 128 {
		fail("UserActiveModeTriggerInstruction is %d bytes, at most 128", len(c.UserActiveModeTriggerInstruction))
	}
	return errors.Join(errs...)
}

// ICDModeEvent is one of the three mode events of the server
// (IcdManagementServer.ts:813-820, Events).
type ICDModeEvent uint8

// The three events.
const (
	// ICDActiveModeEntered: the initial power-up or an idle→active wake,
	// where a CIP ICD sends its Check-Ins.
	ICDActiveModeEntered ICDModeEvent = iota
	// ICDIdleModeEntered: the device went idle.
	ICDIdleModeEntered
	// ICDMayEnterIdleMode: the active window elapsed while quiet; the
	// host may put the device to sleep. No transition happens.
	ICDMayEnterIdleMode
)

// String is the matter.js event name.
func (e ICDModeEvent) String() string {
	switch e {
	case ICDActiveModeEntered:
		return "activeModeEntered"
	case ICDIdleModeEntered:
		return "idleModeEntered"
	default:
		return "mayEnterIdleMode"
	}
}

// ICDAdvertisement is what the operational DNS-SD record of an ICD carries:
// the ICD key, the threshold as SAT, and SII only for a SIT ICD (Core
// §9.15.1.6.2). Mirrors matter.js DeviceAdvertiser.ts:25-36
// (IcdAdvertisement) as IcdManagementServer.ts:482-495 builds it.
type ICDAdvertisement struct {
	// Mode is the ICD TXT key: the effective operating mode.
	Mode icddef.OperatingModeEnum
	// ActiveThreshold is ActiveModeThreshold, the SAT key.
	ActiveThreshold time.Duration
	// OmitIdleInterval is true for a LIT ICD, which SHOULD NOT advertise
	// SII.
	OmitIdleInterval bool
}

// icdClient is one RegisteredClients entry with its ICDToken — matter.js's
// MonitoringRegistration and its IcdKeyEntry (IcdManagementServer.ts:572-589).
type icdClient struct {
	fabricIndex      datatype.FabricIndex
	checkInNodeID    datatype.NodeID
	monitoredSubject uint64
	clientType       icddef.ClientTypeEnum
	key              []byte
}

// ICDManagement is the ICD Management server (0x0046) of an intermittently
// connected node: the timing attributes, the registered Check-In clients
// with their keys, the Check-In counter, the idle/active mode machine and
// the Check-In sender, and with LongIdleTimeSupport the SIT/LIT operating
// mode. The mode is driven from outside — a module node never truly
// sleeps: [ICDManagement.EnterIdleMode], [ICDManagement.RequestActiveMode],
// [ICDManagement.TriggerUserActiveMode], StayActiveRequest and inbound
// activity ([ICDManagement.NoteActivity]) move it. The node mounts it on
// the root only for a node configured as an ICD.
//
// Mirrors matter.js packages/node/src/behaviors/icd-management/IcdManagementServer.ts
// (IcdManagementBaseServer, :179-773): initialize is [NewICDManagement] and
// [ICDManagementConfig.Validate], #online is [ICDManagement.Start], the
// goingOffline reaction [ICDManagement.Stop]; the behavior's persistent
// state (registeredClients, icdCounter, icdKeys) is the store.ICD area,
// FabricIcd's device role (fabric.icd) one icd.Registrations per fabric.
type ICDManagement struct {
	cfg     ICDManagementConfig
	inst    *specserver.Elements
	clock   clock.Clock
	logger  *slog.Logger
	mode    *icd.ModeState
	backOff *icd.DoublingBackOff

	// mu guards the fields below it. It is never held across the store,
	// the sender, a port or a callback.
	mu      sync.Mutex
	counter *icd.Counter
	// counterSaved is the last counter value the store took
	// (saveCounter); a restart seeds the counter icd.BootBump past it, so
	// a Check-In counter at most that far past it is never handed out
	// again (coveredCheckIn).
	counterSaved  uint32
	clients       []icdClient                                 // registeredClients with icdKeys, in registration order
	fabrics       map[datatype.FabricIndex]*icd.Registrations // fabric.icd, the operational view
	forced        *icddef.OperatingModeEnum
	operatingMode icddef.OperatingModeEnum
	started       bool
	send          func(context.Context, icd.CheckInRequest) (bool, error)
	subjects      icd.SubscriptionSubjects
	onModeChanged func(context.Context)
	modeObservers observe.Listeners[modeEvent]
	life          context.Context
	cancel        context.CancelFunc

	// registrationHook is the test seam of internal/coreseam
	// ObserveICDRegistrations: called at the start of RegisterClient
	// (true) and UnregisterClient (false); its error fails the command.
	// Nil in every node the module builds.
	registrationHook func(register bool) error

	// cmdMu serialises the commands, the fabric removal and Start's load
	// of the registrations, each a read-check-persist (or load-swap)
	// sequence over the registrations.
	cmdMu sync.Mutex

	// sending guards one Check-In pass at a time
	// (IcdManagementServer.ts:408-413, sendingCheckIns); passes waits
	// for the pass in flight on Stop.
	sending atomic.Bool
	passes  sync.WaitGroup

	changes cluster.AttributeChanges
	// dataVersion is the cluster's DataVersion: a root server keeps its
	// own and advances it before it reports a change.
	dataVersion contract.DataVersionTracker
}

var (
	_ contract.ClusterServer           = (*ICDManagement)(nil)
	_ contract.AttributeChangeNotifier = (*ICDManagement)(nil)
	_ contract.ClusterDataVersion      = (*ICDManagement)(nil)
	_ contract.FabricScopedState       = (*ICDManagement)(nil)
)

// NewICDManagement returns the server of a validated configuration
// ([ICDManagementConfig.Validate]). It is stopped: [ICDManagement.Start]
// loads the persisted state and enters active mode.
func NewICDManagement(cfg ICDManagementConfig) (*ICDManagement, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg = cfg.withDefaults()
	opts := specserver.Selection{Features: uint32(cfg.Features), Commands: []datatype.CommandID{icddef.CmdStayActiveRequest}}
	// UserActiveModeTriggerInstruction is served when the host gave one: its
	// conformance is "desc" without a default, and matter.js lists an
	// attribute whose state holds no value as no element of the endpoint
	// (packages/model/src/standard/elements/icd-management.element.ts:62-65,
	// packages/node/src/behavior/cluster/ValidatedElements.ts:247-279 at
	// effbe2151).
	if cfg.has(icddef.FeatureUserActiveModeTrigger) && cfg.UserActiveModeTriggerInstruction != "" {
		opts.Attributes = []datatype.AttributeID{icddef.AttrUserActiveModeTriggerInstruction}
	}
	inst, err := specserver.NewElements(icddef.Definition, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrICDManagementConfig, err)
	}
	s := &ICDManagement{
		cfg:     cfg,
		inst:    inst,
		clock:   clock.Or(cfg.Clock),
		logger:  cmp.Or(cfg.Logger, slog.Default()),
		fabrics: map[datatype.FabricIndex]*icd.Registrations{},
		backOff: icd.NewDoublingBackOff(time.Duration(cfg.IdleModeDuration)*time.Second, time.Duration(cfg.MaximumCheckInBackoff)*time.Second),
	}
	if cfg.OperatingMode != nil {
		s.operatingMode = *cfg.OperatingMode
	}
	s.mode = icd.NewModeState(icd.ModeOptions{
		ActiveModeDuration:  time.Duration(cfg.ActiveModeDuration) * time.Millisecond,
		ActiveModeThreshold: time.Duration(cfg.ActiveModeThreshold) * time.Millisecond,
		OnActiveEntered:     s.activeEntered,
		OnIdleEntered:       func() { s.emit(ICDIdleModeEntered) },
		OnMayEnterIdle:      func() { s.emit(ICDMayEnterIdleMode) },
		Clock:               s.clock,
	})
	return s, nil
}

// SetCheckInSender sets the send the Check-In pass uses — the node's
// icd.Sender over the bridge's unsecured send. nil sends nothing.
// Mirrors IcdManagementServer.ts:356-393 (createCheckInSender), which a
// test overrides the same way.
func (s *ICDManagement) SetCheckInSender(send func(context.Context, icd.CheckInRequest) (bool, error)) {
	s.mu.Lock()
	s.send = send
	s.mu.Unlock()
}

// SetSubscriptionSubjects sets the view of the active subscriptions per
// fabric that suppresses a covered Check-In (IcdCheckInSuppression.ts:39-53).
// nil suppresses nothing.
func (s *ICDManagement) SetSubscriptionSubjects(fn icd.SubscriptionSubjects) {
	s.mu.Lock()
	s.subjects = fn
	s.mu.Unlock()
}

// SetOnOperatingModeChanged sets the callback that re-advertises every
// fabric when the effective operating mode changes
// (IcdManagementServer.ts:518-523). It runs outside the server's lock,
// with the context of the change without its cancellation: the command's,
// the fabric removal's, Start's or the host's entered call.
func (s *ICDManagement) SetOnOperatingModeChanged(fn func(ctx context.Context)) {
	s.mu.Lock()
	s.onModeChanged = fn
	s.mu.Unlock()
}

// OnModeEvent registers fn for the three mode events; fn runs inline, on
// the goroutine of the transition (a command, a host call, the active
// window's timer), outside the server's lock. It returns the unsubscribe
// function. fn gets the server's run context — the values [ICDManagement.Start]
// was given, without its cancellation —, or [context.Background] before
// the first Start: the mode machine's transitions are its own.
func (s *ICDManagement) OnModeEvent(fn func(ctx context.Context, e ICDModeEvent)) (unsubscribe func()) {
	if fn == nil {
		return func() {}
	}
	return s.modeObservers.Add(func(e modeEvent) { fn(e.ctx, e.event) })
}

// modeEvent is an [ICDModeEvent] with the context its observers get.
type modeEvent struct {
	ctx   context.Context
	event ICDModeEvent
}

func (s *ICDManagement) emit(e ICDModeEvent) {
	s.mu.Lock()
	ctx := s.life
	s.mu.Unlock()
	// nil before the first Start: a transition then has no run context
	s.modeObservers.Emit(s.logger, observerPanic, "icd_mode", modeEvent{ctx: committed(ctx), event: e})
}

// Start is matter.js's #online (IcdManagementServer.ts:252-343): the
// counter is created once from the persisted value (a random initial value
// for a factory-fresh device, Core §4.6.1.1) and the boot-bumped value
// persisted (§4.6.3); the registrations are loaded, those of fabrics that
// no longer exist pruned and the prune persisted; the operating mode is
// reconciled; and the mode machine starts in active mode, which sends the
// first Check-Ins. Idempotent while started.
func (s *ICDManagement) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	// The load and the swap hold the command lock: a registration
	// command served in between would otherwise be overwritten by the
	// older list (review II, R4-conc-4056). A Start that waited for it
	// behind another finds the server started and loads nothing (review
	// II, P10-conc-6101).
	s.cmdMu.Lock()
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		s.cmdMu.Unlock()
		return nil
	}
	counter, err := s.loadCounter(ctx)
	if err != nil {
		s.cmdMu.Unlock()
		return err
	}
	clients, err := s.loadClients(ctx)
	if err != nil {
		s.cmdMu.Unlock()
		return err
	}

	s.mu.Lock()
	s.counter = counter
	s.clients = clients
	s.fabrics = map[datatype.FabricIndex]*icd.Registrations{}
	for _, c := range clients {
		s.fabricLocked(c.fabricIndex).Set(c.registration())
	}
	s.life, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	s.started = true
	changed := s.updateOperatingModeLocked()
	s.mu.Unlock()
	s.cmdMu.Unlock()
	s.operatingModeChanged(ctx, changed)

	s.mode.Start()
	return nil
}

// loadCounter seeds the counter (IcdManagementServer.ts:260-272).
func (s *ICDManagement) loadCounter(ctx context.Context) (*icd.Counter, error) {
	s.mu.Lock()
	existing := s.counter
	s.mu.Unlock()
	if existing != nil {
		return existing, nil // online re-fires across stop/start: once only (:259-260)
	}
	var persisted uint32
	if st := s.cfg.Store; st != nil {
		v, ok, err := st.LoadICDCounter(ctx)
		if err != nil {
			return nil, fmt.Errorf("core: icd management: load counter: %w", err)
		}
		if ok {
			persisted = v
		}
	}
	seed := persisted
	if seed == 0 {
		seed = icd.RandomInitialValue()
	}
	counter := icd.NewCounter(seed)
	if err := s.saveCounter(ctx, counter.Value()); err != nil {
		return nil, err
	}
	counter.OnChange(func(v uint32) {
		if err := s.saveCounter(context.WithoutCancel(ctx), v); err != nil {
			s.logger.WarnContext(ctx, "icd.management.persist_counter", slog.Any("err", err))
		}
		// ICDCounter moved; its quality C keeps it out of the reports. A read
		// filtered by the old DataVersion must not pass it over.
		s.dataVersion.Bump()
	})
	return counter, nil
}

func (s *ICDManagement) saveCounter(ctx context.Context, v uint32) error {
	if st := s.cfg.Store; st != nil {
		if err := st.SaveICDCounter(ctx, v); err != nil {
			return fmt.Errorf("core: icd management: save counter: %w", err)
		}
	}
	s.mu.Lock()
	s.counterSaved = v
	s.mu.Unlock()
	return nil
}

// coveredCheckIn reports whether the counter's next Check-In value is
// covered by the stored one: a restart seeds the counter at the stored
// value plus icd.BootBump (icd.NewCounter, IcdManagementServer.ts:260-272),
// so a value at most that far past it is never handed out again. One
// further past it — the store refused the counter's writes while it ran
// on — is stored first; a store that refuses that too sends no Check-In.
func (s *ICDManagement) coveredCheckIn(ctx context.Context, counter *icd.Counter) bool {
	next := counter.Value() + 1
	s.mu.Lock()
	saved := s.counterSaved
	s.mu.Unlock()
	if next-saved <= icd.BootBump { // uint32 arithmetic: the counter wraps (Core §4.6.3)
		return true
	}
	if err := s.saveCounter(ctx, next); err != nil {
		s.logger.WarnContext(ctx, "icd.management.persist_counter", slog.Any("err", err))
		return false
	}
	return true
}

// loadClients reads the persisted registrations and prunes the keys of
// fabrics that no longer exist, so a stale ICDToken is never replayed
// (IcdManagementServer.ts:311-326).
func (s *ICDManagement) loadClients(ctx context.Context) ([]icdClient, error) {
	st := s.cfg.Store
	if st == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return slices.Clone(s.clients), nil
	}
	regs, err := st.ListICDRegistrations(ctx)
	if err != nil {
		return nil, fmt.Errorf("core: icd management: load registrations: %w", err)
	}
	fabrics, err := st.ListFabrics(ctx)
	if err != nil {
		return nil, fmt.Errorf("core: icd management: list fabrics: %w", err)
	}
	live := map[datatype.FabricIndex]bool{}
	for i := range fabrics {
		live[fabrics[i].FabricIndex] = true
	}
	var out []icdClient
	pruned := map[datatype.FabricIndex]bool{}
	for _, r := range regs {
		if !live[r.FabricIndex] {
			pruned[r.FabricIndex] = true
			continue
		}
		out = append(out, icdClient{
			fabricIndex: r.FabricIndex, checkInNodeID: r.CheckInNodeID, monitoredSubject: r.MonitoredSubject,
			clientType: icddef.ClientTypeEnum(r.ClientType), key: slices.Clone(r.Key),
		})
	}
	for f := range pruned {
		if err := st.ReplaceICDRegistrations(ctx, f, nil); err != nil {
			return nil, fmt.Errorf("core: icd management: prune registrations of fabric %d: %w", f, err)
		}
	}
	return out, nil
}

// Stop is matter.js's goingOffline reaction (IcdManagementServer.ts:291, :345-347):
// the mode machine stops without a transition. It waits for the Check-In
// pass in flight; none starts after it (startCheckIns). Idempotent.
func (s *ICDManagement) Stop() {
	s.mode.Stop()
	s.mu.Lock()
	cancel := s.cancel
	s.started = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.passes.Wait()
}

// Mode is the idle/active mode.
func (s *ICDManagement) Mode() icd.Mode { return s.mode.Mode() }

// Counter is the Check-In counter; nil before the first Start.
func (s *ICDManagement) Counter() *icd.Counter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counter
}

// Registrations is fabric.icd of fabricIndex: the registered clients with
// their keys, in registration order (FabricIcd.ts:45-47).
func (s *ICDManagement) Registrations(fabricIndex datatype.FabricIndex) []icd.Registration {
	s.mu.Lock()
	r := s.fabrics[fabricIndex]
	s.mu.Unlock()
	if r == nil {
		return nil
	}
	return r.All()
}

// NoteActivity records inbound activity: it extends the active window, or
// wakes an idle device (IcdManagementServer.ts:300-306, the NodeActivity
// inactive observer).
func (s *ICDManagement) NoteActivity() { s.mode.NoteActivity() }

// RequestActiveMode wakes the device for a full active window — the
// idle→active transition at which a CIP ICD sends its Check-Ins. A no-op
// while stopped. Mirrors IcdManagementServer.ts:632-634.
func (s *ICDManagement) RequestActiveMode() {
	s.mode.RequestActive(time.Duration(s.cfg.ActiveModeDuration) * time.Millisecond)
}

// TriggerUserActiveMode is the device-physical User Active Mode Trigger:
// every client's back-off resets and the device wakes. UAT has no Matter
// command. Mirrors IcdManagementServer.ts:642-645.
func (s *ICDManagement) TriggerUserActiveMode() {
	s.backOff.ResetAll()
	s.RequestActiveMode()
}

// EnterIdleMode forces idle mode now. A no-op while stopped. Mirrors
// IcdManagementServer.ts:653-655.
func (s *ICDManagement) EnterIdleMode() { s.mode.EnterIdle() }

// stayActive extends the active window by requested and returns the
// duration promised: the real remaining window, never less than
// min(30 s, requested). Mirrors IcdManagementServer.ts:617-624.
func (s *ICDManagement) stayActive(requested time.Duration) time.Duration {
	floor := min(stayActivePromiseFloor, requested)
	return max(s.mode.RequestActive(requested), floor)
}

// OperatingMode is the OperatingMode attribute; SIT without
// LongIdleTimeSupport.
func (s *ICDManagement) OperatingMode() icddef.OperatingModeEnum {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveModeLocked()
}

// SetOperatingMode switches the operating mode at run time. It needs
// LongIdleTimeSupport; without DynamicSitLitSupport the mode follows the
// registrations and mode must be that mode, with it the mode is forced
// until [ICDManagement.WithdrawForcedOperatingMode] or a restart (Core
// §9.15.1.6.4). Mirrors IcdManagementServer.ts:666-684. ctx is the host's,
// entered as every host call that changes module state is
// (internal/hostcall.Enter): not abortable, no module request value; the
// listeners and the operating-mode callback see it.
func (s *ICDManagement) SetOperatingMode(ctx context.Context, mode icddef.OperatingModeEnum) error {
	ctx = hostcall.Enter(ctx)
	if !s.cfg.has(icddef.FeatureLongIdleTimeSupport) {
		return fmt.Errorf("%w: setOperatingMode requires the LongIdleTimeSupport feature", ErrICDOperatingMode)
	}
	s.mu.Lock()
	if !s.cfg.has(icddef.FeatureDynamicSitLitSupport) {
		if mode != s.registrationModeLocked() {
			s.mu.Unlock()
			return fmt.Errorf("%w: without DynamicSitLitSupport the operating mode follows registration state and cannot be forced", ErrICDOperatingMode)
		}
	} else {
		s.forced = &mode
	}
	changed := s.updateOperatingModeLocked()
	s.mu.Unlock()
	s.operatingModeChanged(ctx, changed)
	return nil
}

// WithdrawForcedOperatingMode reverts a forced mode to the
// registration-driven one; it needs DynamicSitLitSupport. Mirrors
// IcdManagementServer.ts:694-700. ctx is the host's, entered as
// [ICDManagement.SetOperatingMode] enters it.
func (s *ICDManagement) WithdrawForcedOperatingMode(ctx context.Context) error {
	ctx = hostcall.Enter(ctx)
	if !s.cfg.has(icddef.FeatureDynamicSitLitSupport) {
		return fmt.Errorf("%w: withdrawForcedOperatingMode requires the DynamicSitLitSupport feature", ErrICDOperatingMode)
	}
	s.mu.Lock()
	s.forced = nil
	changed := s.updateOperatingModeLocked()
	s.mu.Unlock()
	s.operatingModeChanged(ctx, changed)
	return nil
}

// Advertisement is the operational record's ICD part
// (IcdManagementServer.ts:482-495, #refreshIcdAdvertisementCache).
func (s *ICDManagement) Advertisement() ICDAdvertisement {
	s.mu.Lock()
	mode := s.effectiveModeLocked()
	s.mu.Unlock()
	return ICDAdvertisement{
		Mode:             mode,
		ActiveThreshold:  time.Duration(s.cfg.ActiveModeThreshold) * time.Millisecond,
		OmitIdleInterval: mode == icddef.OperatingModeLit,
	}
}

// registrationModeLocked is LIT when a client is registered.
func (s *ICDManagement) registrationModeLocked() icddef.OperatingModeEnum {
	if len(s.clients) > 0 {
		return icddef.OperatingModeLit
	}
	return icddef.OperatingModeSit
}

// effectiveModeLocked mirrors IcdManagementServer.ts:462-472 (#effectiveMode).
func (s *ICDManagement) effectiveModeLocked() icddef.OperatingModeEnum {
	if !s.cfg.has(icddef.FeatureLongIdleTimeSupport) {
		return icddef.OperatingModeSit
	}
	if s.cfg.has(icddef.FeatureDynamicSitLitSupport) && s.forced != nil {
		return *s.forced
	}
	return s.registrationModeLocked()
}

// updateOperatingModeLocked writes the effective mode into OperatingMode
// and reports whether it changed (IcdManagementServer.ts:502-511).
func (s *ICDManagement) updateOperatingModeLocked() bool {
	if !s.cfg.has(icddef.FeatureLongIdleTimeSupport) {
		return false
	}
	effective := s.effectiveModeLocked()
	if s.operatingMode == effective {
		return false
	}
	s.operatingMode = effective
	return true
}

// operatingModeChanged reports a changed OperatingMode and re-advertises
// (IcdManagementServer.ts:276, :518-523). Called without the lock.
func (s *ICDManagement) operatingModeChanged(ctx context.Context, changed bool) {
	if !changed {
		return
	}
	s.notify(ctx, icddef.AttrOperatingMode)
	s.mu.Lock()
	fn := s.onModeChanged
	s.mu.Unlock()
	if fn != nil {
		fn(committed(ctx))
	}
}

func (s *ICDManagement) fabricLocked(fabricIndex datatype.FabricIndex) *icd.Registrations {
	r := s.fabrics[fabricIndex]
	if r == nil {
		r = &icd.Registrations{}
		s.fabrics[fabricIndex] = r
	}
	return r
}

func (c icdClient) registration() icd.Registration {
	return icd.Registration{CheckInNodeID: c.checkInNodeID, MonitoredSubject: c.monitoredSubject, Key: c.key, ClientType: icd.ClientType(c.clientType)}
}

// activeEntered emits ActiveModeEntered and starts a Check-In pass
// (IcdManagementServer.ts:287, :298).
func (s *ICDManagement) activeEntered() {
	s.emit(ICDActiveModeEntered)
	s.startCheckIns()
}

// startCheckIns runs one Check-In pass in the background unless one is in
// flight; the pass is counted work of the host (internal/inflight). A
// stopped server starts none: the mode machine calls OnActiveEntered after
// releasing its lock, so a wake decided before Stop can arrive after it.
// started is read and the pass counted under mu, which Stop clears it
// under before it waits, so no pass is added beside or after that wait
// (review II, R2-C2-conc-1005).
func (s *ICDManagement) startCheckIns() {
	if !s.cfg.has(icddef.FeatureCheckInProtocolSupport) || !s.sending.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	ctx := s.life
	if ctx == nil || !s.started {
		s.mu.Unlock()
		s.sending.Store(false)
		return
	}
	s.passes.Add(1)
	s.mu.Unlock()
	g := inflight.Of(s.clock)
	g.Enter(inflight.ICDCheckIns)
	go func() {
		defer s.passes.Done()
		defer g.Leave(inflight.ICDCheckIns)
		defer s.sending.Store(false)
		s.sendCheckIns(ctx)
	}()
}

// sendCheckIns sends a Check-In to every Permanent registration a
// subscription of its monitored subject does not cover, gated by the
// per-client back-off; the counter goes out post-increment, so the first
// Check-In carries an offset of at least 1 (Core §9.15.1, §9.16.5.3.2,
// §4.6.3). A failed send is logged, never returned.
//
// Mirrors matter.js IcdManagementServer.ts:404-445 (#sendCheckIns).
func (s *ICDManagement) sendCheckIns(ctx context.Context) {
	s.mu.Lock()
	send, subjects, counter := s.send, s.subjects, s.counter
	fabrics := slices.Sorted(maps.Keys(s.fabrics))
	views := make([]*icd.Registrations, len(fabrics))
	for i, f := range fabrics {
		views[i] = s.fabrics[f]
	}
	s.mu.Unlock()
	if send == nil || counter == nil {
		return
	}
	for i, fabricIndex := range fabrics {
		var subs []icd.SubscriptionSubject
		if subjects != nil {
			subs = subjects(fabricIndex)
		}
		for _, reg := range views[i].All() {
			if reg.ClientType != icd.ClientPermanent {
				continue
			}
			key := icd.ClientKey{FabricIndex: fabricIndex, CheckInNodeID: reg.CheckInNodeID}
			if icd.MonitoredSubjectCovered(reg.MonitoredSubject, subs) {
				s.backOff.RecordAnswered(key)
				continue
			}
			if !s.backOff.ShouldSend(key) {
				continue
			}
			if ctx.Err() != nil {
				return // stopped: not even the counter is written (R2-C2-conc-1005)
			}
			if !s.coveredCheckIn(ctx, counter) {
				return
			}
			s.backOff.RecordSent(key)
			if ctx.Err() != nil {
				return
			}
			ok, err := send(ctx, icd.CheckInRequest{
				FabricIndex: fabricIndex, PeerNodeID: reg.CheckInNodeID, Key: reg.Key,
				Counter: counter.Increment(), ActiveModeThreshold: s.cfg.ActiveModeThreshold,
			})
			switch {
			case err != nil:
				s.logger.WarnContext(ctx, "icd.management.checkin_failed", slog.Uint64("fabric_index", uint64(fabricIndex)),
					slog.Uint64("node_id", uint64(reg.CheckInNodeID)), slog.Any("err", err))
			case !ok:
				s.logger.DebugContext(ctx, "icd.management.checkin_not_sent", slog.Uint64("fabric_index", uint64(fabricIndex)),
					slog.Uint64("node_id", uint64(reg.CheckInNodeID)))
			}
		}
	}
}

// MatterDropFabric implements [contract.FabricScopedState], the one way
// a removed fabric leaves the server: it drops the fabric's registrations,
// keys and back-off state (IcdManagementServer.ts:525-542,
// #onFabricDeleted); the store's fabric cascade has removed the rows
// already. The error is a refused clear of the stored registrations: the
// caller logs it ([contract.FabricScopedState]), and as memory no longer
// holds the fabric, nothing retries it in this run — the store's fabric
// cascade is what removes the rows.
func (s *ICDManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	before := len(s.clients)
	var gone []datatype.NodeID
	s.clients = slices.DeleteFunc(s.clients, func(c icdClient) bool {
		if c.fabricIndex == fabricIndex {
			gone = append(gone, c.checkInNodeID)
			return true
		}
		return false
	})
	delete(s.fabrics, fabricIndex)
	changed := s.updateOperatingModeLocked()
	removed := len(s.clients) != before
	s.mu.Unlock()
	for _, n := range gone {
		s.backOff.Forget(icd.ClientKey{FabricIndex: fabricIndex, CheckInNodeID: n})
	}
	var err error
	if st := s.cfg.Store; st != nil {
		if e := st.ReplaceICDRegistrations(ctx, fabricIndex, nil); e != nil {
			// The fabric's rows normally went with its removal (the
			// store's cascade); a clear that fails here is answered and
			// the caller says it (review II, R2-P6-sup-1025).
			err = fmt.Errorf("core: ICDManagement: clear the registrations of fabric %d: %w", fabricIndex, e)
		}
	}
	if removed {
		s.notify(ctx, icddef.AttrRegisteredClients)
	}
	s.operatingModeChanged(ctx, changed)
	return err
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// with a registration or an operational registration view.
func (s *ICDManagement) MatterHeldFabrics() []datatype.FabricIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := fabricsOf(s.clients, func(c icdClient) datatype.FabricIndex { return c.fabricIndex })
	for f := range s.fabrics {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// readPlain is MatterRead's read with no request behind it, which sees
// every fabric's registrations whole.
func (s *ICDManagement) readPlain(attrID datatype.AttributeID) (any, bool) {
	return s.read(attrID, func(icdClient) bool { return true })
}

// readScoped is MatterRead's read by its reader: a
// fabric-filtered read lists the accessing fabric's registrations; an
// unfiltered one lists every fabric's, whole — the dispatcher withholds
// another fabric's fabric-sensitive fields from the request, as it scopes
// every fabric-scoped attribute of the model. An entry holds no Key
// ([icdClient.wire]).
func (s *ICDManagement) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, request := subject.FabricView()
	if attrID != icddef.AttrRegisteredClients || !request {
		return s.readPlain(attrID) //nolint:contextcheck // MatterRead is the cluster-interface read without a request; it takes no ctx by contract
	}
	if filtered {
		return s.read(attrID, func(c icdClient) bool { return c.fabricIndex == fabric })
	}
	return s.readPlain(attrID) //nolint:contextcheck // MatterRead is the cluster-interface read without a request; it takes no ctx by contract
}

// MatterRead implements [contract.ClusterServer]: the read of
// [ICDManagement.readScoped] for a reader its value depends on, and
// [ICDManagement.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (s *ICDManagement) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, s.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return s.readPlain(attrID)
}

func (c icdClient) wire() icddef.MonitoringRegistrationStruct {
	return icddef.MonitoringRegistrationStruct{
		CheckInNodeId: c.checkInNodeID, MonitoredSubject: c.monitoredSubject,
		ClientType: c.clientType, FabricIndex: c.fabricIndex,
	}
}

func (s *ICDManagement) read(attrID datatype.AttributeID, keep func(icdClient) bool) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return s.inst.ReadGlobal(attrID)
	}
	if !s.inst.Serves(attrID) {
		return nil, false
	}
	c := s.cfg
	switch attrID {
	case icddef.AttrIdleModeDuration:
		return c.IdleModeDuration, true
	case icddef.AttrActiveModeDuration:
		return c.ActiveModeDuration, true
	case icddef.AttrActiveModeThreshold:
		return c.ActiveModeThreshold, true
	case icddef.AttrRegisteredClients:
		s.mu.Lock()
		defer s.mu.Unlock()
		out := spec.List[icddef.MonitoringRegistrationStruct]{}
		for _, cl := range s.clients {
			if keep(cl) {
				out = append(out, cl.wire())
			}
		}
		return out, true
	case icddef.AttrIcdCounter:
		if counter := s.Counter(); counter != nil {
			return counter.Value(), true
		}
		return uint32(0), true
	case icddef.AttrClientsSupportedPerFabric:
		return c.ClientsSupportedPerFabric, true
	case icddef.AttrUserActiveModeTriggerHint:
		return uint32(c.UserActiveModeTriggerHint), true
	case icddef.AttrUserActiveModeTriggerInstruction:
		return c.UserActiveModeTriggerInstruction, true
	case icddef.AttrOperatingMode:
		return uint8(s.OperatingMode()), true
	case icddef.AttrMaximumCheckInBackoff:
		return c.MaximumCheckInBackoff, true
	}
	return nil, false
}

// MatterWrite implements [contract.ClusterServer]: every attribute is
// read-only.
func (s *ICDManagement) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := s.inst.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: ICDManagement attribute 0x%04X is read-only", attrID), err)
}

// MatterInvoke implements [contract.ClusterServer]: RegisterClient,
// UnregisterClient and StayActiveRequest.
func (s *ICDManagement) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.inst.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("core: ICDManagement command 0x%02X not supported", cmdID)
	}
	switch cmdID {
	case icddef.CmdRegisterClient:
		req, ok := fields.(icddef.RegisterClientRequest)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: RegisterClientRequest expected, got %T", fields)
		}
		return s.registerClient(ctx, req)
	case icddef.CmdUnregisterClient:
		req, ok := fields.(icddef.UnregisterClientRequest)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: UnregisterClientRequest expected, got %T", fields)
		}
		return nil, s.unregisterClient(ctx, req)
	case icddef.CmdStayActiveRequest:
		req, ok := fields.(icddef.StayActiveRequestRequest)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: StayActiveRequestRequest expected, got %T", fields)
		}
		promised := s.stayActive(time.Duration(req.StayActiveDuration) * time.Millisecond)
		return icddef.StayActiveResponse{PromisedActiveDuration: uint32(promised.Milliseconds())}, nil //nolint:gosec // G115: at most the requested uint32 milliseconds or the 30 s floor
	}
	return nil, im.UnsupportedCommandf("core: ICDManagement command 0x%02X not supported", cmdID)
}

// accessingFabric is the fabric of the command's session; a command
// without one is refused, as matter.js's assertRemoteActor and
// session.associatedFabric refuse it (IcdManagementServer.ts:554-555).
func accessingFabric(ctx context.Context) (datatype.FabricIndex, error) {
	fabric, _ := contract.SubjectOf(ctx).AccessingFabric()
	if fabric == 0 {
		return 0, spec.Errorf(contract.StatusUnsupportedAccess, "core: ICDManagement command requires an accessing fabric")
	}
	return fabric, nil
}

// registerClient mirrors IcdManagementServer.ts:551-602 (registerClient,
// Core §9.16.7.1): a new entry needs a free slot of the fabric
// (RESOURCE_EXHAUSTED), an existing one the caller's right to modify it
// (#assertMayModify); the entry and its key are stored and persisted, the
// fabric's operational view updated, the operating mode reconciled, and
// the response carries the counter.
func (s *ICDManagement) registerClient(ctx context.Context, req icddef.RegisterClientRequest) (icddef.RegisterClientResponse, error) {
	fabric, err := accessingFabric(ctx)
	if err != nil {
		return icddef.RegisterClientResponse{}, err
	}
	if err := s.callRegistrationHook(true); err != nil {
		return icddef.RegisterClientResponse{}, err
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	s.mu.Lock()
	idx, n := -1, 0
	for i, c := range s.clients {
		if c.fabricIndex != fabric {
			continue
		}
		n++
		if c.checkInNodeID == req.CheckInNodeId {
			idx = i
		}
	}
	var held icdClient
	if idx >= 0 {
		held = s.clients[idx]
	}
	s.mu.Unlock()

	if idx < 0 {
		if n >= int(s.cfg.ClientsSupportedPerFabric) {
			return icddef.RegisterClientResponse{}, spec.Errorf(contract.StatusResourceExhausted, "core: ICD client slots exhausted for fabric")
		}
	} else if err := assertMayModify(ctx, held.key, req.VerificationKey); err != nil {
		return icddef.RegisterClientResponse{}, err
	}
	// The entry enters RegisteredClients only with a ClientType its enum
	// defines: matter.js validates the entry as it enters the list state
	// (IcdManagementServer.ts:572-583 at effbe2151, ListManager.ts:367-374 and
	// :416-428, the enum validator packages/node/src/behavior/state/validation/
	// ValueValidator.ts:162-183 — UnknownEnumValueError,
	// Status.ConstraintError (packages/protocol/src/action/errors.ts:99-103));
	// its request schema holds the field to its type only
	// (packages/types/src/tlv/TlvOfModel.ts:221-223).
	if !s.inst.EnumSupported(icddef.ClientTypeEnumDef, uint64(req.ClientType)) {
		return icddef.RegisterClientResponse{}, spec.Errorf(contract.StatusConstraintError, "core: ICD ClientType %d is not defined in ClientTypeEnum", req.ClientType)
	}

	entry := icdClient{
		fabricIndex: fabric, checkInNodeID: req.CheckInNodeId, monitoredSubject: req.MonitoredSubject,
		clientType: req.ClientType, key: slices.Clone(req.Key),
	}
	// The fabric is checked against the node's fabric list (the store's,
	// the source AccessControl uses) before anything is stored: a fabric
	// removed while the command was on its way stores no registration
	// under its index; a list that cannot be read refuses (fail closed).
	// Without a store there is no list to check against, and the
	// registration is refused as well (fail closed; review II,
	// R2-P6-store-1010, decision 158).
	st := s.cfg.Store
	if st == nil {
		return icddef.RegisterClientResponse{}, spec.Errorf(contract.StatusUnsupportedAccess, "core: ICD: no fabric list to check fabric %d against (no Store)", fabric)
	}
	{
		listed, err := fabricListed(ctx, st, fabric)
		if err != nil {
			return icddef.RegisterClientResponse{}, spec.Errorf(contract.StatusFailure, "core: ICD: list fabrics: %w", err)
		}
		if !listed {
			return icddef.RegisterClientResponse{}, spec.Errorf(contract.StatusUnsupportedAccess, "core: ICD registration for fabric %d, which no longer exists", fabric)
		}
	}
	s.mu.Lock()
	next := slices.Clone(s.clients)
	if idx < 0 {
		next = append(next, entry)
	} else {
		next[idx] = entry
	}
	s.mu.Unlock()
	if err := s.persistFabric(ctx, fabric, next); err != nil {
		return icddef.RegisterClientResponse{}, err
	}
	s.mu.Lock()
	s.clients = next
	s.fabricLocked(fabric).Set(entry.registration())
	changed := s.updateOperatingModeLocked()
	counter := s.counter
	s.mu.Unlock()

	// The key is state of the server, not of RegisteredClients: alone it
	// advances the DataVersion and reports nothing (matter.js
	// packages/node/src/behaviors/icd-management/IcdManagementServer.ts:579-590,
	// :770-772 at effbe2151).
	switch {
	case idx < 0 || held.wire() != entry.wire():
		s.notify(ctx, icddef.AttrRegisteredClients)
	case !bytes.Equal(held.key, entry.key):
		s.dataVersion.Bump()
	}
	s.operatingModeChanged(ctx, changed)
	var value uint32
	if counter != nil {
		value = counter.Value()
	}
	return icddef.RegisterClientResponse{IcdCounter: value}, nil
}

// callRegistrationHook runs the coreseam hook of a registration command;
// its error is the command's FAILURE.
func (s *ICDManagement) callRegistrationHook(register bool) error {
	s.mu.Lock()
	hook := s.registrationHook
	s.mu.Unlock()
	if hook == nil {
		return nil
	}
	if err := hook(register); err != nil {
		return spec.Errorf(contract.StatusFailure, "core: %w", err)
	}
	return nil
}

// unregisterClient mirrors IcdManagementServer.ts:705-730 (unregisterClient,
// Core §9.16.7.3): NOT_FOUND for an unknown client, the right to modify,
// then the entry, its key and its back-off state go.
func (s *ICDManagement) unregisterClient(ctx context.Context, req icddef.UnregisterClientRequest) error {
	fabric, err := accessingFabric(ctx)
	if err != nil {
		return err
	}
	if err := s.callRegistrationHook(false); err != nil {
		return err
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	s.mu.Lock()
	idx := slices.IndexFunc(s.clients, func(c icdClient) bool {
		return c.fabricIndex == fabric && c.checkInNodeID == req.CheckInNodeId
	})
	var stored []byte
	if idx >= 0 {
		stored = s.clients[idx].key
	}
	s.mu.Unlock()
	if idx < 0 {
		return spec.Errorf(contract.StatusNotFound, "core: no such ICD client registration")
	}
	if err := assertMayModify(ctx, stored, req.VerificationKey); err != nil {
		return err
	}
	s.mu.Lock()
	next := slices.Delete(slices.Clone(s.clients), idx, idx+1)
	s.mu.Unlock()
	if err := s.persistFabric(ctx, fabric, next); err != nil {
		return err
	}
	s.mu.Lock()
	s.clients = next
	s.fabricLocked(fabric).Delete(req.CheckInNodeId)
	changed := s.updateOperatingModeLocked()
	s.mu.Unlock()
	s.backOff.Forget(icd.ClientKey{FabricIndex: fabric, CheckInNodeID: req.CheckInNodeId})

	s.notify(ctx, icddef.AttrRegisteredClients)
	s.operatingModeChanged(ctx, changed)
	return nil
}

// persistFabric stores fabric's entries of clients.
func (s *ICDManagement) persistFabric(ctx context.Context, fabric datatype.FabricIndex, clients []icdClient) error {
	st := s.cfg.Store
	if st == nil {
		return nil
	}
	var regs []store.ICDRegistration
	for _, c := range clients {
		if c.fabricIndex == fabric {
			regs = append(regs, store.ICDRegistration{
				FabricIndex: fabric, CheckInNodeID: c.checkInNodeID, MonitoredSubject: c.monitoredSubject,
				Key: c.key, ClientType: uint8(c.clientType),
			})
		}
	}
	if err := st.ReplaceICDRegistrations(ctx, fabric, regs); err != nil {
		return spec.Errorf(contract.StatusFailure, "core: persist ICD registrations: %w", err)
	}
	return nil
}

// assertMayModify mirrors IcdManagementServer.ts:739-764 (#isAdministrator,
// #assertMayModify): an Administrator modifies any entry; a Manage caller
// must present the stored ICDToken as its VerificationKey, FAILURE
// otherwise (Core §9.16.7.1 step 2, §9.16.7.3 step 2).
func assertMayModify(ctx context.Context, stored []byte, verificationKey *[]byte) error {
	path, _ := im.CommandPathFromContext(ctx)
	if im.AuthorityAt(ctx, path.Endpoint, icddef.ClusterID, datatype.PrivilegeAdminister).IsSuccess() {
		return nil
	}
	if verificationKey == nil || stored == nil || !verificationKeyMatches(*verificationKey, stored) {
		return spec.Errorf(contract.StatusFailure, "core: VerificationKey mismatch")
	}
	return nil
}

// verificationKeyMatches compares the presented VerificationKey with the
// stored ICDToken in constant time (length checked first): the key is the
// secret that lets a Manage caller rewrite another client's registration.
// Ahead of matter.js, which compares with Bytes.areEqual
// (IcdManagementServer.ts:761); see notes/parity/by_design.md
// BD-Matter-ICDVerificationKeyConstantTime (review 2026-11 W2-sec-04).
func verificationKeyMatches(presented, stored []byte) bool {
	if len(presented) != len(stored) {
		return false
	}
	return subtle.ConstantTimeCompare(presented, stored) == 1
}

// MatterDescribe implements [contract.ClusterServer].
func (s *ICDManagement) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = icddef.ClusterID
	d.FilteredRead = true
	return d
}

// notify advances the DataVersion and reports the attributes changed.
func (s *ICDManagement) notify(ctx context.Context, attrIDs ...datatype.AttributeID) {
	s.dataVersion.Bump()
	s.changes.Notify(ctx, attrIDs...)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *ICDManagement) MatterDataVersion() datatype.DataVersion { return s.dataVersion.Current() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]:
// RegisteredClients and OperatingMode changes. The counter's quality "C"
// keeps its changes out of reports.
//
// fn gets the context of the change, without its cancellation.
func (s *ICDManagement) OnAttributeChange(fn func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(fn)
}
