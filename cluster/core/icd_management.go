// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/icd-management/IcdManagementServer.ts (matter.js) — pin lifts are followed function by function.

package core

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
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
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/inflight"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/serverlife"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// ICDFastPollingInterval is what an ICD adds to its MRP backoff. Awake, it
// looks for the acknowledgement only once per fast poll, so a retransmission
// waits one poll longer (Core §4.12.2.1). Mirrors matter.js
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
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	// MaximumStayActiveDuration bounds, in milliseconds, how long one
	// StayActiveRequest keeps the device active: a longer request is
	// granted this much, and the response promises no more on its account.
	// Zero, the default, grants what is requested, as matter.js does
	// (IcdManagementServer.ts:617-624, stayActive, a method it leaves to a device's own
	// policy). At least 30000, the promise the command guarantees (Core
	// §9.16.7.5.1.1); connectedhomeip grants at most those 30 s
	// (src/app/icd/server/ICDManager.cpp:148-164, StayActiveRequest,
	// ICDConfigurationData.h:234, kGuaranteedStayActiveDuration at 043d5633).
	MaximumStayActiveDuration uint32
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
// an instruction without one (§9.16.6.7-8). It also refuses a
// MaximumStayActiveDuration under 30 s. Every error wraps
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
	if d := time.Duration(c.MaximumStayActiveDuration) * time.Millisecond; d != 0 && d < stayActivePromiseFloor {
		fail("MaximumStayActiveDuration (%v) must be >= %v", d, stayActivePromiseFloor)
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
				fail("UserActiveModeTriggerHint.%s says nothing without a UserActiveModeTriggerInstruction", h.name)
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
	// ICDActiveModeEntered: power-up, or a wake from idle,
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
// §9.15.1.6.2). Mirrors matter.js DeviceAdvertiser.ts:32-43
// (IcdAdvertisement) as IcdManagementServer.ts:482-495 builds it.
type ICDAdvertisement struct {
	// Mode is the ICD TXT key: the effective operating mode.
	Mode icddef.OperatingModeEnum
	// ActiveThreshold is ActiveModeThreshold, the SAT key.
	ActiveThreshold time.Duration
	// OmitIdleInterval is true for a LIT ICD, whose record leaves the SII
	// key out (Core §9.15.1.6.2).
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
// FabricIcd's device role is the list's entries of one fabric
// ([ICDManagement.Registrations]).
type ICDManagement struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	cfg     ICDManagementConfig
	inst    *specserver.Elements
	clock   clock.Clock
	logger  *slog.Logger
	mode    *icd.ModeState
	backOff *icd.DoublingBackOff

	// counterSave makes the writes of the counter one after the other
	// (saveCounter). It is held across the store and taken before mu.
	counterSave sync.Mutex

	// mu guards the fields below it. It is never held across the store,
	// the sender, a port or a callback.
	mu      sync.Mutex
	counter *icd.Counter
	// counterSaved is the last counter value the store took
	// (saveCounter); a restart seeds the counter icd.BootBump past it, so
	// a Check-In counter at most that far past it is never handed out
	// again (coverCounter).
	counterSaved  uint32
	clients       []icdClient // the registrations of every fabric with their keys, in registration order
	forced        *icddef.OperatingModeEnum
	operatingMode icddef.OperatingModeEnum
	started       bool
	send          func(context.Context, icd.CheckInRequest) (bool, error)
	subjects      icd.SubscriptionSubjects
	onModeChanged func(context.Context)
	modeObservers observe.Listeners[modeEvent]
	life          context.Context
	cancel        context.CancelFunc

	// cmdMu serialises the commands, the fabric removal and Start's load
	// of the registrations, each a read-check-persist (or load-swap)
	// sequence over the registrations.
	cmdMu sync.Mutex

	// sending guards one Check-In pass at a time
	// (IcdManagementServer.ts:408-413, sendingCheckIns); passes waits
	// for the pass in flight on Stop.
	sending atomic.Bool
	passes  serverlife.Life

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
	if err := versiondef.Check(cfg.Version, "core.ICDManagementConfig"); err != nil {
		return nil, err
	}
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
	// 2fc8945be).
	if cfg.has(icddef.FeatureUserActiveModeTrigger) && cfg.UserActiveModeTriggerInstruction != "" {
		opts.Attributes = []datatype.AttributeID{icddef.AttrUserActiveModeTriggerInstruction}
	}
	inst, err := specserver.NewElements(icddef.Definition(cfg.Version), opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrICDManagementConfig, err)
	}
	s := &ICDManagement{
		profile: cfg.Version,
		cfg:     cfg,
		inst:    inst,
		clock:   clock.Or(cfg.Clock),
		logger:  cmp.Or(cfg.Logger, slog.Default()),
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
	// older list. A Start that waited for it behind another finds the
	// server started and loads nothing.
	s.cmdMu.Lock()
	free := sync.OnceFunc(s.cmdMu.Unlock)
	defer free()
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if started {
		return nil
	}
	counter, err := s.loadCounter(ctx)
	if err != nil {
		return err
	}
	clients, err := s.loadClients(ctx)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.counter = counter
	s.clients = clients
	s.life, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	s.started = true
	st := s.changes.Locked(&s.mu)
	s.tellLocked(ctx, st, nil)
	s.mu.Unlock()
	free()
	st.Unlock()

	s.mode.Start()
	return nil
}

// loadCounter seeds the counter (IcdManagementServer.ts:260-272).
func (s *ICDManagement) loadCounter(ctx context.Context) (*icd.Counter, error) {
	s.mu.Lock()
	existing := s.counter
	s.mu.Unlock()
	if existing != nil {
		return existing, nil // online re-fires across stop/start: once only (IcdManagementServer.ts:259-260)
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
	if err := s.saveCounter(ctx, counter); err != nil {
		return nil, err
	}
	counter.OnChange(func(uint32) {
		if err := s.saveCounter(context.WithoutCancel(ctx), counter); err != nil {
			s.logger.WarnContext(ctx, "icd.management.persist_counter", slog.Any("err", err))
			observe.LogPanic(s.logger, "icd.management.panic", "persist_counter", err)
		}
		// ICDCounter moved; its quality C keeps it out of the reports. A read
		// filtered by the old DataVersion must not pass it over.
		s.dataVersion.Bump()
	})
	return counter, nil
}

// saveCounter stores the counter's value and notes it as counterSaved. One
// call runs at a time and stores the value of its turn, so of two the store
// keeps the later one.
func (s *ICDManagement) saveCounter(ctx context.Context, counter *icd.Counter) error {
	s.counterSave.Lock()
	defer s.counterSave.Unlock()
	v := counter.Value()
	if st := s.cfg.Store; st != nil {
		if err := observe.Caught(func() error { return st.SaveICDCounter(ctx, v) }); err != nil {
			return fmt.Errorf("core: icd management: save counter: %w", err)
		}
	}
	s.mu.Lock()
	s.counterSaved = v
	s.mu.Unlock()
	return nil
}

// coverCounter stores the counter before a Check-In uses it and reports
// whether every value up to last may be used: the store has them, or a restart
// skips them, for it starts [icd.BootBump] past the stored value.
func (s *ICDManagement) coverCounter(ctx context.Context, counter *icd.Counter, last uint32) bool {
	err := s.saveCounter(ctx, counter)
	if err == nil {
		return true
	}
	s.logger.WarnContext(ctx, "icd.management.persist_counter", slog.Any("err", err))
	observe.LogPanic(s.logger, "icd.management.panic", "persist_counter", err)
	s.mu.Lock()
	defer s.mu.Unlock()
	return last-s.counterSaved <= icd.BootBump // uint32 arithmetic: the counter wraps (Core §4.6.3)
}

// loadClients reads the persisted registrations. Those of a removed fabric go,
// key included: nothing is ever sent with their ICDToken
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
// pass in flight until ctx ends, which is the error; none starts after it
// (takeCheckIns). Idempotent: a later Stop waits again.
func (s *ICDManagement) Stop(ctx context.Context) error {
	s.mode.Stop()
	s.mu.Lock()
	cancel := s.cancel
	s.started = false
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if err := s.passes.Wait(ctx); err != nil {
		return fmt.Errorf("core: icd management: stop: a check-in pass still runs: %w", err)
	}
	return nil
}

// Mode is the idle/active mode.
func (s *ICDManagement) Mode() icd.Mode { return s.mode.Mode() }

// Counter is the Check-In counter; nil before the first Start.
func (s *ICDManagement) Counter() *icd.Counter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counter
}

// Registrations are the registered clients of fabricIndex with their keys, in
// registration order; the caller may write to what it gets.
func (s *ICDManagement) Registrations(fabricIndex datatype.FabricIndex) []icd.Registration {
	var out []icd.Registration
	for _, c := range s.heldClients() {
		if c.fabricIndex == fabricIndex {
			out = append(out, c.registration())
		}
	}
	return out
}

// NoteActivity records inbound activity: it extends the active window, or
// wakes an idle device (IcdManagementServer.ts:300-306, the NodeActivity
// inactive observer).
func (s *ICDManagement) NoteActivity() { s.mode.NoteActivity() }

// RequestActiveMode wakes the device, which then stays active for
// ActiveModeDuration; at such a wake a CIP ICD sends its Check-Ins. Nothing
// happens while stopped. Mirrors IcdManagementServer.ts:632-634.
func (s *ICDManagement) RequestActiveMode() {
	s.mode.RequestActive(time.Duration(s.cfg.ActiveModeDuration) * time.Millisecond)
}

// TriggerUserActiveMode is what the user does on the device to wake it (UAT):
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
// min(30 s, requested). Mirrors IcdManagementServer.ts:617-624; the bound
// on requested is the host's ([ICDManagementConfig].MaximumStayActiveDuration).
func (s *ICDManagement) stayActive(requested time.Duration) time.Duration {
	if limit := s.cfg.MaximumStayActiveDuration; limit != 0 {
		requested = min(requested, time.Duration(limit)*time.Millisecond)
	}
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
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	if !s.cfg.has(icddef.FeatureDynamicSitLitSupport) {
		if mode != s.registrationModeLocked() {
			return fmt.Errorf("%w: the operating mode follows the registrations, only DynamicSitLitSupport lets a host set it", ErrICDOperatingMode)
		}
	} else {
		s.forced = &mode
	}
	s.tellLocked(ctx, st, nil)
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
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	s.forced = nil
	s.tellLocked(ctx, st, nil)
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
// and answers the change, nil when there is none
// (IcdManagementServer.ts:502-511).
func (s *ICDManagement) updateOperatingModeLocked() []contract.AttributeValue {
	if !s.cfg.has(icddef.FeatureLongIdleTimeSupport) {
		return nil
	}
	old, effective := s.operatingMode, s.effectiveModeLocked()
	if old == effective {
		return nil
	}
	s.operatingMode = effective
	return []contract.AttributeValue{{ID: icddef.AttrOperatingMode, New: uint8(effective), Old: uint8(old), HasOld: true}}
}

// tellLocked brings the operating mode along and queues it with clients, the
// change of RegisteredClients, as one change in the hold st of mu, with one
// advance of the DataVersion; a mode that moved is advertised behind it
// ([ICDManagement.operatingModeMoved]).
func (s *ICDManagement) tellLocked(ctx context.Context, st *cluster.Storing, clients []contract.AttributeValue) {
	mode := s.updateOperatingModeLocked()
	if changed := slices.Concat(clients, mode); len(changed) > 0 {
		s.dataVersion.Bump()
		st.NotifyValues(ctx, contract.OriginUnknown, changed)
	}
	if len(mode) > 0 {
		st.Then(func() { s.operatingModeMoved(ctx) })
	}
}

// operatingModeMoved tells the node to advertise the changed OperatingMode
// (IcdManagementServer.ts:276, :518-523). Called without the lock.
func (s *ICDManagement) operatingModeMoved(ctx context.Context) {
	s.mu.Lock()
	fn := s.onModeChanged
	s.mu.Unlock()
	if fn != nil {
		fn(committed(ctx))
	}
}

// registration is the entry as a caller of the package gets it, the key its
// own copy.
func (c icdClient) registration() icd.Registration {
	return icd.Registration{CheckInNodeID: c.checkInNodeID, MonitoredSubject: c.monitoredSubject, Key: slices.Clone(c.key), ClientType: icd.ClientType(c.clientType)}
}

// backOffKey names the client to the back-off.
func (c icdClient) backOffKey() icd.ClientKey {
	return icd.ClientKey{FabricIndex: c.fabricIndex, CheckInNodeID: c.checkInNodeID}
}

// activeEntered is a wake: the Check-Ins take their steps of the counter, the
// host's observers hear of the active mode, which may be where it powers its
// radio, and the Check-Ins go out.
func (s *ICDManagement) activeEntered() {
	send := s.takeCheckIns()
	s.emit(ICDActiveModeEntered)
	send()
}

// takeCheckIns takes the counter's steps for the Check-Ins of a wake
// ([ICDManagement.dueCheckIns], [ICDManagement.stepCounter]) and returns what sends them, in the
// background; while a pass is still sending, a wake has none. So the message
// that woke the device is served with the new ICDCounter: connectedhomeip wakes, and advances
// the counter, before it hands the message on
// (src/messaging/ExchangeContext.cpp:600, ExchangeContext.cpp:624 and
// src/app/icd/server/ICDManager.cpp:716-728, ICDManager.cpp:551-554, ICDManager.cpp:227-235 at 043d5633),
// matter.js as the message's activity begins
// (packages/node/src/node/server/InteractionServer.ts:259,
// packages/node/src/behaviors/icd-management/IcdManagementServer.ts:300-304,
// IcdManagementServer.ts:404-439 at 2fc8945be). The store and the network are the pass's: the wake
// runs on the receive path.
//
// The pass is counted work of the host (internal/inflight), from where it
// begins to send: a stopped server starts none, whether a wake decided before
// Stop arrives after it or the host stops the node as it hears of the wake.
// started is read and the pass counted under mu, under which Stop clears it
// before it waits.
func (s *ICDManagement) takeCheckIns() (sendAll func()) {
	none := func() {}
	if !s.cfg.has(icddef.FeatureCheckInProtocolSupport) || !s.sending.CompareAndSwap(false, true) {
		return none
	}
	s.mu.Lock()
	send, counter, started := s.send, s.counter, s.started
	s.mu.Unlock()
	var due []icd.CheckInRequest
	if started && send != nil && counter != nil {
		due = s.dueCheckIns()
	}
	if len(due) == 0 {
		s.sending.Store(false)
		return none
	}
	stepped := s.stepCounter(counter, due, false)
	return func() {
		s.mu.Lock()
		if !s.started {
			s.mu.Unlock()
			s.sending.Store(false)
			return
		}
		defer s.mu.Unlock()
		ctx := s.life
		g := inflight.Of(s.clock)
		g.Enter(inflight.ICDCheckIns)
		_ = s.passes.Go(func() { // never closed: Go refuses nothing
			defer g.Leave(inflight.ICDCheckIns)
			defer s.sending.Store(false)
			observe.Contain(nil, "matter.icd.panic", "check_in", func() { s.sendCheckIns(ctx, send, counter, due, stepped) })
		})
	}
}

// dueCheckIns is the Check-Ins of a wake: one for each Permanent registration
// whose monitored subject has no active subscription and whose back-off lets
// it, by fabric and within one in registration order.
func (s *ICDManagement) dueCheckIns() []icd.CheckInRequest {
	s.mu.Lock()
	subjects, clients := s.subjects, slices.Clone(s.clients)
	s.mu.Unlock()
	var due []icd.CheckInRequest
	for _, fabric := range fabricsOf(clients, icdClient.fabric) {
		var subs []icd.SubscriptionSubject
		if subjects != nil {
			subs = subjects(fabric)
		}
		for _, c := range clients {
			if c.fabricIndex != fabric || c.clientType != icddef.ClientTypePermanent {
				continue
			}
			switch key := c.backOffKey(); {
			case icd.MonitoredSubjectCovered(c.monitoredSubject, subs):
				s.backOff.RecordAnswered(key)
			case s.backOff.ShouldSend(key):
				s.backOff.RecordSent(key)
				due = append(due, icd.CheckInRequest{
					FabricIndex: fabric, PeerNodeID: c.checkInNodeID, Key: slices.Clone(c.key), ActiveModeThreshold: s.cfg.ActiveModeThreshold,
				})
			}
		}
	}
	return due
}

// stepCounter takes a step of the counter for each of due, all at once, and
// reports whether it did. It neither stores nor sends. Without stored — the
// store has just taken the counter — it takes none that would lead the counter
// past the value a restart begins with ([icd.BootBump] past the stored one), so
// a store that keeps refusing cannot make a value that was served, or handed to
// a registering client, one a restarted device falls behind.
func (s *ICDManagement) stepCounter(counter *icd.Counter, due []icd.CheckInRequest, stored bool) bool {
	n := uint32(len(due)) //nolint:gosec // a registration each
	s.mu.Lock()
	defer s.mu.Unlock()
	if !stored && counter.Value()+n-s.counterSaved > icd.BootBump { // uint32 arithmetic, as in coverCounter
		return false
	}
	first := counter.Reserve(n)
	for i := range due {
		due[i].Counter = first + uint32(i) //nolint:gosec // as above
	}
	s.dataVersion.Bump()
	return true
}

// sendCheckIns sends the Check-Ins of due once their counters are safe to use
// ([ICDManagement.coverCounter]); otherwise none goes out, and the steps they
// took are left unused. Those the wake took no steps for (stepped is false) take
// them here, once the store has the counter. A failed send is logged, never returned. A stopped
// server sends nothing more and writes no counter.
func (s *ICDManagement) sendCheckIns(ctx context.Context, send func(context.Context, icd.CheckInRequest) (bool, error), counter *icd.Counter, due []icd.CheckInRequest, stepped bool) {
	if ctx.Err() != nil {
		return
	}
	if !stepped {
		if err := s.saveCounter(ctx, counter); err != nil {
			s.logger.WarnContext(ctx, "icd.management.persist_counter", slog.Any("err", err))
			observe.LogPanic(s.logger, "icd.management.panic", "persist_counter", err)
			return
		}
		s.stepCounter(counter, due, true)
	}
	if !s.coverCounter(ctx, counter, due[len(due)-1].Counter) {
		return
	}
	for _, req := range due {
		if ctx.Err() != nil {
			return
		}
		ok, err := send(ctx, req)
		switch {
		case err != nil:
			s.logger.WarnContext(ctx, "icd.management.checkin_failed", slog.Uint64("fabric_index", uint64(req.FabricIndex)),
				slog.Uint64("node_id", uint64(req.PeerNodeID)), slog.Any("err", err))
		case !ok:
			s.logger.DebugContext(ctx, "icd.management.checkin_not_sent", slog.Uint64("fabric_index", uint64(req.FabricIndex)),
				slog.Uint64("node_id", uint64(req.PeerNodeID)))
		}
	}
}

// MatterDropFabric implements [contract.FabricScopedState]: the registrations
// of a removed fabric go, with their keys and back-off. The rows went with
// the fabric, by the store's cascade; the error is a clear of what may be
// left that the store refused, and nothing in this run tries it again.
func (s *ICDManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	s.cmdMu.Lock()
	s.mu.Lock()
	hold := s.changes.Locked(&s.mu)
	defer hold.Unlock() // once cmdMu is free
	defer s.cmdMu.Unlock()
	s.setClientsLocked(ctx, hold, fabricIndex, slices.DeleteFunc(slices.Clone(s.clients), func(c icdClient) bool { return c.fabricIndex == fabricIndex }))
	s.mu.Unlock()
	var err error
	if st := s.cfg.Store; st != nil {
		if e := st.ReplaceICDRegistrations(ctx, fabricIndex, nil); e != nil {
			err = fmt.Errorf("core: ICDManagement: clear the registrations of fabric %d: %w", fabricIndex, e)
		}
	}
	return err
}

// setClientsLocked makes next the registrations, of which only fabric's may
// differ from the held ones, and brings along what follows from them: the
// back-off of a client that is gone and the operating mode. What moved is
// queued in st, the hold of s.mu: an entry is a change of RegisteredClients; a
// key alone advances the DataVersion, for it is state of the server and no part
// of the attribute (matter.js
// packages/node/src/behaviors/icd-management/IcdManagementServer.ts:579-590,
// :770-772 at 2fc8945be). Caller holds s.cmdMu and s.mu and has stored next.
func (s *ICDManagement) setClientsLocked(ctx context.Context, st *cluster.Storing, fabric datatype.FabricIndex, next []icdClient) {
	held := s.clients
	before := changetx.Snapshot([]datatype.AttributeID{icddef.AttrRegisteredClients}, s.clientsLocked)
	s.clients = next
	for _, c := range held {
		if c.fabricIndex == fabric && !slices.ContainsFunc(next, c.sameClient) {
			s.backOff.Forget(c.backOffKey())
		}
	}
	entries := changetx.Changed(before, s.clientsLocked)
	if len(entries) == 0 && !slices.EqualFunc(held, next, func(a, b icdClient) bool { return bytes.Equal(a.key, b.key) }) {
		s.dataVersion.Bump()
	}
	s.tellLocked(ctx, st, entries)
}

// clientsLocked is RegisteredClients with every fabric's entries, as a read
// without a request answers it; it holds no key. s.mu is held.
func (s *ICDManagement) clientsLocked(datatype.AttributeID) any {
	return clientsOf(s.clients, func(icdClient) bool { return true })
}

// clientsOf is RegisteredClients with the clients keep takes.
func clientsOf(clients []icdClient, keep func(icdClient) bool) spec.List[icddef.MonitoringRegistrationStruct] {
	out := spec.List[icddef.MonitoringRegistrationStruct]{}
	for _, cl := range clients {
		if keep(cl) {
			out = append(out, cl.wire())
		}
	}
	return out
}

// sameClient reports a registration of the same client on the same fabric.
func (c icdClient) sameClient(o icdClient) bool {
	return c.fabricIndex == o.fabricIndex && c.checkInNodeID == o.checkInNodeID
}

// fabric is the fabric the client is registered on.
func (c icdClient) fabric() datatype.FabricIndex { return c.fabricIndex }

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// with a registration.
func (s *ICDManagement) MatterHeldFabrics() []datatype.FabricIndex {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fabricsOf(s.clients, icdClient.fabric)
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
	if cluster.ScopedReadFailed(ctx, s.profile, s.MatterDescribe().ID, attrID) {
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
		return clientsOf(s.clients, keep), true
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

// registerClient adds the client's registration to the accessing fabric's or
// replaces the one it has. A new one needs a free slot, RESOURCE_EXHAUSTED
// otherwise, a held one the right to change it ([assertMayModify]). The
// answer carries the ICDCounter. matter.js:
// packages/node/src/behaviors/icd-management/IcdManagementServer.ts:551-602 at
// 2fc8945be.
func (s *ICDManagement) registerClient(ctx context.Context, req icddef.RegisterClientRequest) (icddef.RegisterClientResponse, error) {
	var none icddef.RegisterClientResponse
	fabric, err := accessingFabric(ctx)
	if err != nil {
		return none, err
	}
	var told *cluster.Storing
	defer func() { endHold(told) }() // once cmdMu is free
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	next := s.heldClients()
	entry := icdClient{
		fabricIndex: fabric, checkInNodeID: req.CheckInNodeId, monitoredSubject: req.MonitoredSubject,
		clientType: req.ClientType, key: slices.Clone(req.Key),
	}
	at := slices.IndexFunc(next, entry.sameClient)
	if at < 0 {
		taken := 0
		for _, c := range next {
			if c.fabricIndex == fabric {
				taken++
			}
		}
		if taken >= int(s.cfg.ClientsSupportedPerFabric) {
			return none, spec.Errorf(contract.StatusResourceExhausted, "core: the fabric has no ICD client slot left")
		}
		at, next = len(next), append(next, entry)
	} else if err := assertMayModify(ctx, next[at].key, req.VerificationKey); err != nil {
		return none, err
	}
	// matter.js judges the entry as it enters the list, after the checks
	// above, and its request schema leaves the value open
	// (packages/node/src/behavior/state/managed/values/ListManager.ts:374-381
	// and packages/types/src/tlv/TlvOfModel.ts:221-223 at 2fc8945be).
	if !s.inst.EnumSupported(icddef.ClientTypeEnumDef(s.profile), uint64(req.ClientType)) {
		return none, spec.Errorf(contract.StatusConstraintError, "core: ICD ClientType %d is not defined in ClientTypeEnum", req.ClientType)
	}
	next[at] = entry
	if err := s.fabricStillThere(ctx, fabric); err != nil {
		return none, err
	}
	if told, err = s.adoptClients(ctx, fabric, next); err != nil {
		return none, err
	}
	var resp icddef.RegisterClientResponse
	if counter := s.Counter(); counter != nil {
		resp.IcdCounter = counter.Value()
	}
	return resp, nil
}

// heldClients is a copy of the registrations. For a caller that holds s.cmdMu
// they stay as they are until it stores others.
func (s *ICDManagement) heldClients() []icdClient {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.clients)
}

// adoptClients stores next, in which only fabric's registrations differ, and
// serves it once the store took it.
// The hold it returns, whose lock is free, tells the change: the caller ends
// it once s.cmdMu is free too ([endHold]).
func (s *ICDManagement) adoptClients(ctx context.Context, fabric datatype.FabricIndex, next []icdClient) (*cluster.Storing, error) {
	if err := s.persistFabric(ctx, fabric, next); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.changes.Locked(&s.mu)
	s.setClientsLocked(ctx, st, fabric, next)
	return st, nil
}

// fabricStillThere refuses a registration whose fabric the node's list does
// not have: one removed while the command was on its way would leave the
// registration to the next fabric at its index. Without a list, or with one
// that cannot be read, it refuses too.
func (s *ICDManagement) fabricStillThere(ctx context.Context, fabric datatype.FabricIndex) error {
	st := s.cfg.Store
	if st == nil {
		return spec.Errorf(contract.StatusUnsupportedAccess, "core: ICD: no fabric list to check fabric %d against (no Store)", fabric)
	}
	switch listed, err := fabricListed(ctx, st, fabric); {
	case err != nil:
		return spec.Errorf(contract.StatusFailure, "core: ICD: list fabrics: %w", err)
	case !listed:
		return spec.Errorf(contract.StatusUnsupportedAccess, "core: ICD registration for fabric %d, which no longer exists", fabric)
	}
	return nil
}

// unregisterClient removes the client's registration from the accessing
// fabric's: NOT_FOUND without one, and the caller needs the right to change it
// ([assertMayModify]).
func (s *ICDManagement) unregisterClient(ctx context.Context, req icddef.UnregisterClientRequest) error {
	fabric, err := accessingFabric(ctx)
	if err != nil {
		return err
	}
	var told *cluster.Storing
	defer func() { endHold(told) }() // once cmdMu is free
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	next := s.heldClients()
	at := slices.IndexFunc(next, icdClient{fabricIndex: fabric, checkInNodeID: req.CheckInNodeId}.sameClient)
	if at < 0 {
		return spec.Errorf(contract.StatusNotFound, "core: no such ICD client registration")
	}
	if err := assertMayModify(ctx, next[at].key, req.VerificationKey); err != nil {
		return err
	}
	told, err = s.adoptClients(ctx, fabric, slices.Delete(next, at, at+1))
	return err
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
// BD-Matter-ICDVerificationKeyConstantTime.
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

// SettleChanges implements [contract.ChangeSettler].
func (s *ICDManagement) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }
