// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/device-energy-management-server/DeviceEnergyManagementCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

// Structure: parallel to examples/energy-management/device-energy-management/src/DeviceEnergyManagementDelegateImpl.cpp (connectedhomeip) — pin lifts are followed function by function.

// This file and evse.go add DeviceEnergyManagement (0x0098) and EnergyEvse
// (0x0099); both are built on a generated cluster definition (ADR 0013;
// cluster/spec/deviceenergymanagement, cluster/spec/energyevse) and the
// generated server ([specserver.Server]). matter.js's
// DeviceEnergyManagementServer and EnergyEvseServer
// (packages/node/src/behaviors/device-energy-management/,
// packages/node/src/behaviors/energy-evse/) are empty subclasses of the
// generated behaviors. The server is a port of connectedhomeip's
// DeviceEnergyManagementCluster.cpp and
// DeviceEnergyManagementDelegateImpl.cpp, rule by rule.

package energy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// DeviceEnergyManagement (0x0098). Two chip sources have its rules:
//
//   - DeviceEnergyManagementCluster.cpp, the cluster: the command field
//     checks, the opt-out check, the ESAState preconditions and what must
//     hold after the delegate ran.
//   - DeviceEnergyManagementDelegateImpl.cpp, among the examples: the
//     delegate every chip energy app (EVSE, water heater, heat pump)
//     shares — the ESAState transitions, the PowerAdjustStart/End, Paused
//     and Resumed events, the adjustment and pause timers, the forecast
//     bookkeeping and the opt-out cancellation. Its manufacturer hooks
//     (DEMManufacturerDelegate.h) are the host port, [dem.DemManager].
//
// PowerRangeAdjustment (PRA) is a feature of Matter 1.7, which PA excludes and
// which needs OptOutState: the definition refuses a selection of both. Its two
// commands have the cluster's checks; the adjustment behind them, its timer,
// events and end, is this server's, on the pattern of the power adjustment
// above it, and the host's part is [dem.DemPowerRangeManager].

// NopDemManager is DEMManufacturerDelegate's defaults: every hook
// succeeds and does nothing, and the session used no energy.
type NopDemManager struct{}

var _ dem.DemManager = NopDemManager{}

// ApproxEnergyDuringSession implements [dem.DemManager].
func (NopDemManager) ApproxEnergyDuringSession(context.Context) int64 { return 0 }

// PowerAdjust implements [dem.DemManager].
func (NopDemManager) PowerAdjust(context.Context, int64, uint32, dem.AdjustmentCauseEnum) error {
	return nil
}

// PowerAdjustCompleted implements [dem.DemManager].
func (NopDemManager) PowerAdjustCompleted(context.Context) error { return nil }

// CancelPowerAdjust implements [dem.DemManager].
func (NopDemManager) CancelPowerAdjust(context.Context, dem.CauseEnum) error { return nil }

// StartTimeAdjust implements [dem.DemManager].
func (NopDemManager) StartTimeAdjust(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	return nil
}

// Pause implements [dem.DemManager].
func (NopDemManager) Pause(context.Context, uint32, dem.AdjustmentCauseEnum) error { return nil }

// PauseCompleted implements [dem.DemManager].
func (NopDemManager) PauseCompleted(context.Context) error { return nil }

// CancelPause implements [dem.DemManager].
func (NopDemManager) CancelPause(context.Context, dem.CauseEnum) error { return nil }

// CancelRequest implements [dem.DemManager].
func (NopDemManager) CancelRequest(context.Context) error { return nil }

// ModifyForecast implements [dem.DemManager].
func (NopDemManager) ModifyForecast(context.Context, uint32, []dem.SlotAdjustmentStruct, dem.AdjustmentCauseEnum) error {
	return nil
}

// RequestConstraintBasedForecast implements [dem.DemManager].
func (NopDemManager) RequestConstraintBasedForecast(context.Context, []dem.ConstraintsStruct, dem.AdjustmentCauseEnum) error {
	return nil
}

// DeviceEnergyConfig carries the construction parameters.
type DeviceEnergyConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features dem.Feature
	// EsaType and EsaCanGenerate are fixed (quality "F").
	EsaType        dem.ESATypeEnum
	EsaCanGenerate bool
	// EsaState is the state the server starts in; chip's delegate starts
	// Offline (DeviceEnergyManagementDelegateImpl.cpp:39) and its EVSE app
	// sets Online at init
	// (examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp:73).
	EsaState dem.ESAStateEnum
	// AbsMinPower and AbsMaxPower are in mW.
	AbsMinPower int64
	AbsMaxPower int64
	// Manager carries out the requests; required. With PRA it is a
	// [dem.DemPowerRangeManager] too ([ErrNoPowerRangeManager]). One that is a
	// [dem.DemInterruptedEnergy] has the end of an adjustment told that the end of
	// the process interrupted.
	Manager dem.DemManager
	// Clock is the wall clock the epoch-s times are read from and the
	// PowerAdjust and Pause timers run on. Nil is [clock.System].
	Clock clock.Clock
}

// ErrNoDemManager is a DeviceEnergyConfig without a Manager.
var ErrNoDemManager = errors.New("energy: DeviceEnergyManagement needs an DemManager")

// ErrNoPowerRangeManager is a DeviceEnergyConfig with PRA whose Manager is no
// [dem.DemPowerRangeManager].
var ErrNoPowerRangeManager = errors.New("energy: PowerRangeAdjustment needs a DemManager that is a DemPowerRangeManager")

// DeviceEnergyManagementServer implements [contract.ClusterServer] for
// DeviceEnergyManagement. Reads, the data version, the change
// notifications and the event priorities are the generated server's; the
// lists, globals and privileges its embedded [specserver.Elements]'s. What stays
// here is chip's cluster checks and its shared delegate's state machine.
type DeviceEnergyManagementServer struct {
	*specserver.Elements
	// nodeTime is the node's Matter time the server's epoch-s times
	// are read from (mattertime.go).
	nodeTime
	specserver.SelfHeld

	srv     *specserver.Server
	manager dem.DemManager
	ranges  dem.DemPowerRangeManager // nil without PRA
	now     func() time.Time
	clock   clock.Clock // the timers' clock

	// op is the command queue: the commands, the two timers' expiries,
	// SetOptOutState and Close take it first, so they run one at a time as
	// on chip's single-threaded stack, and it is held across the manager
	// hooks; from inside one the host is refused what takes it ([ErrInCommand]).
	op opqueue.Queue
	// mu guards the delegate state below; it is released across every
	// manager hook (hook), so the hook may call the state setters.
	//
	// reentry: nothing the server tells — an attribute change, an event —
	// is told under op or mu, so an observer or an event hook may call the
	// server back (specserver.AroundStore's rule, server.go). Every store
	// goes through the operation's [specserver.Tx] (begin), committed once
	// op and mu are released, and so does every event ([emitIn]).
	mu                    sync.Mutex
	powerAdjustInProgress bool
	powerAdjustStartUtc   uint32
	powerAdjustTimer      heldTimer
	pauseInProgress       bool
	pauseTimer            heldTimer
	// rangeInProgress, rangeStartUtc and rangeTimer are the power range
	// adjustment's, as the first three are the power adjustment's.
	rangeInProgress bool
	rangeStartUtc   uint32
	rangeTimer      heldTimer
	// quiesced is set by MatterClose, which holds the timers, and cleared
	// by SetEndpoint, which resumes them; a timer a command arms meanwhile
	// waits for SetEndpoint too.
	quiesced bool

	// What outlives the server (devicemanagement_kept.go).
	//
	// kept are the sessions the appliance is in by this server's commands, left
	// those of an earlier process that still have to be ended; keptMoved: since
	// they were last told. optOutSet: the host stated the opt-out here. started:
	// between MatterStart and MatterClose. ending: the host is asked to end what
	// is left, which closes ended. successor: who has the place of a server that was closed, nil
	// while it is served.
	kept, left demSessions
	// panicked is the first panic of the manager in the running operation, which op
	// guards; release raises it again.
	panicked         error
	keptMoved        bool
	optOutSet        bool
	started, ending  bool
	ended            chan struct{}
	successor        contract.KeptStateSuccessor
	observers        keptObservers
	interruptedMeter dem.DemInterruptedEnergy // nil when the manager is none
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterDataVersion      = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeChangeNotifier = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeReportNotifier = (*DeviceEnergyManagementServer)(nil)
	_ contract.Lifecycle               = (*DeviceEnergyManagementServer)(nil)
	_ contract.EventReceiver           = (*DeviceEnergyManagementServer)(nil)
	_ contract.KeptStateKeeper         = (*DeviceEnergyManagementServer)(nil)
)

// NewDeviceEnergyManagement builds a DeviceEnergyManagement server.
// PowerAdjustmentCapability and Forecast start null and OptOutState NoOptOut,
// as chip's delegate starts (DeviceEnergyManagementDelegateImpl.cpp:38-43;
// the two structs are default-constructed nullables).
func NewDeviceEnergyManagement(cfg DeviceEnergyConfig) (*DeviceEnergyManagementServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.DeviceEnergyConfig"); err != nil {
		return nil, err
	}
	if cfg.Manager == nil {
		return nil, ErrNoDemManager
	}
	s := &DeviceEnergyManagementServer{manager: cfg.Manager, clock: clock.Or(cfg.Clock)}
	s.powerAdjustTimer = heldTimer{clock: s.clock, expired: s.powerAdjustExpired}
	s.pauseTimer = heldTimer{clock: s.clock, expired: s.pauseExpired}
	s.rangeTimer = heldTimer{clock: s.clock, expired: s.rangeExpired}
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		dem.CmdPowerAdjustRequest:             s.powerAdjustRequest,
		dem.CmdCancelPowerAdjustRequest:       s.cancelPowerAdjustRequest,
		dem.CmdStartTimeAdjustRequest:         s.startTimeAdjustRequest,
		dem.CmdPauseRequest:                   s.pauseRequest,
		dem.CmdResumeRequest:                  s.resumeRequest,
		dem.CmdModifyForecastRequest:          s.modifyForecastRequest,
		dem.CmdRequestConstraintBasedForecast: s.requestConstraintBasedForecast,
		dem.CmdCancelRequest:                  s.cancelRequest,
	}
	if cfg.Features&dem.FeaturePowerRangeAdjustment != 0 {
		handlers[dem.CmdPowerRangeAdjustRequest] = s.powerRangeAdjustRequest
		handlers[dem.CmdCancelPowerRangeAdjustRequest] = s.cancelPowerRangeAdjustRequest
	}
	for id, handle := range handlers {
		handlers[id] = func(ctx context.Context, fields any) (any, error) {
			if hostcall.InCommand(ctx, s) {
				return nil, ErrInCommand
			}
			return handle(ctx, fields)
		}
	}
	srv, err := specserver.New(dem.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	if cfg.Features&dem.FeaturePowerRangeAdjustment != 0 {
		var ok bool
		if s.ranges, ok = cfg.Manager.(dem.DemPowerRangeManager); !ok {
			return nil, ErrNoPowerRangeManager
		}
	}
	s.interruptedMeter, _ = cfg.Manager.(dem.DemInterruptedEnergy)
	s.Elements, s.srv, s.SelfHeld = srv.Elements, srv, specserver.NewSelfHeld(srv)
	s.now = s.clock.Now
	values := map[datatype.AttributeID]any{
		dem.AttrEsaType:        cfg.EsaType,
		dem.AttrEsaCanGenerate: cfg.EsaCanGenerate,
		dem.AttrEsaState:       cfg.EsaState,
		dem.AttrAbsMinPower:    cfg.AbsMinPower,
		dem.AttrAbsMaxPower:    cfg.AbsMaxPower,
	}
	if s.Serves(dem.AttrPowerAdjustmentCapability) {
		values[dem.AttrPowerAdjustmentCapability] = nil
	}
	if s.Serves(dem.AttrPowerRangeAdjustment) {
		values[dem.AttrPowerRangeAdjustment] = nil
	}
	if s.Serves(dem.AttrForecast) {
		values[dem.AttrForecast] = nil
	}
	if s.Serves(dem.AttrOptOutState) {
		values[dem.AttrOptOutState] = dem.OptOutStateNoOptOut
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(values)); err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return s, nil
}

// nowEpoch is the node's Matter time in epoch-s (nodeTime), its own
// clock's outside a node.
func (s *DeviceEnergyManagementServer) nowEpoch() (uint32, bool) { return s.epochS(s.clock) }

// --- reads --------------------------------------------------------------

// EsaState returns the ESAState.
func (s *DeviceEnergyManagementServer) EsaState() dem.ESAStateEnum {
	v, _ := s.srv.Value(dem.AttrEsaState)
	n, _ := v.(uint8)
	return dem.ESAStateEnum(n)
}

// AbsMinPower returns AbsMinPower in mW.
func (s *DeviceEnergyManagementServer) AbsMinPower() int64 {
	v, _ := s.srv.Value(dem.AttrAbsMinPower)
	n, _ := v.(int64)
	return n
}

// AbsMaxPower returns AbsMaxPower in mW.
func (s *DeviceEnergyManagementServer) AbsMaxPower() int64 {
	v, _ := s.srv.Value(dem.AttrAbsMaxPower)
	n, _ := v.(int64)
	return n
}

// OptOutState returns the OptOutState; NoOptOut when it is not served.
func (s *DeviceEnergyManagementServer) OptOutState() dem.OptOutStateEnum {
	v, _ := s.srv.Value(dem.AttrOptOutState)
	n, _ := v.(uint8)
	return dem.OptOutStateEnum(n)
}

// PowerAdjustmentCapability returns the capability; nil while null. It is
// a deep copy, which the caller may change.
func (s *DeviceEnergyManagementServer) PowerAdjustmentCapability() *dem.PowerAdjustCapabilityStruct {
	v, _ := s.srv.Value(dem.AttrPowerAdjustmentCapability)
	if c, ok := v.(dem.PowerAdjustCapabilityStruct); ok {
		c = c.Clone()
		return &c
	}
	return nil
}

// PowerRangeAdjustment returns the running adjustment; nil while null.
func (s *DeviceEnergyManagementServer) PowerRangeAdjustment() *dem.PowerRangeAdjustStruct {
	v, _ := s.srv.Value(dem.AttrPowerRangeAdjustment)
	if a, ok := v.(dem.PowerRangeAdjustStruct); ok {
		return &a
	}
	return nil
}

// Forecast returns the forecast; nil while null. It is a deep copy, which
// the caller — the commands that edit it among them — may change.
func (s *DeviceEnergyManagementServer) Forecast() *dem.ForecastStruct {
	v, _ := s.srv.Value(dem.AttrForecast)
	if f, ok := v.(dem.ForecastStruct); ok {
		f = f.Clone()
		return &f
	}
	return nil
}

// --- device-side setters ------------------------------------------------

// SetEsaState records the ESA's state
// (DeviceEnergyManagementDelegateImpl.cpp:1190-1207).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetEsaState(ctx context.Context, state dem.ESAStateEnum) error {
	ctx = hostcall.Enter(ctx)
	return s.setEsaState(ctx, nil, state)
}

// setEsaState is [DeviceEnergyManagementServer.SetEsaState] as a part of
// the host set tx collects; nil outside one.
func (s *DeviceEnergyManagementServer) setEsaState(ctx context.Context, tx *specserver.Tx, state dem.ESAStateEnum) error {
	tx, end := s.begin(ctx, tx)
	defer end()
	s.mu.Lock()
	defer s.mu.Unlock()
	if state != dem.ESAStateOffline { // the appliance answers again
		s.endLeftSoonLocked(ctx)
	}
	return s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, state)
}

// SetAbsMinPower records AbsMinPower in mW
// (DeviceEnergyManagementDelegateImpl.cpp:1209-1221).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAbsMinPower(ctx context.Context, mW int64) error {
	ctx = hostcall.Enter(ctx)
	return s.set(ctx, nil, dem.AttrAbsMinPower, mW)
}

// SetAbsMaxPower records AbsMaxPower in mW
// (DeviceEnergyManagementDelegateImpl.cpp:1223-1235).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAbsMaxPower(ctx context.Context, mW int64) error {
	ctx = hostcall.Enter(ctx)
	return s.set(ctx, nil, dem.AttrAbsMaxPower, mW)
}

// SetPowerAdjustmentCapability records the capability; nil is null
// (DeviceEnergyManagementDelegateImpl.cpp:1238-1248).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetPowerAdjustmentCapability(ctx context.Context, c *dem.PowerAdjustCapabilityStruct) error {
	ctx = hostcall.Enter(ctx)
	if c == nil {
		return s.set(ctx, nil, dem.AttrPowerAdjustmentCapability, nil)
	}
	return s.set(ctx, nil, dem.AttrPowerAdjustmentCapability, c.Clone()) // the store keeps no list of the caller's
}

// SetForecast records the forecast; nil is null
// (DeviceEnergyManagementDelegateImpl.cpp:1262-1272).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetForecast(ctx context.Context, f *dem.ForecastStruct) error {
	ctx = hostcall.Enter(ctx)
	tx, end := s.begin(ctx, nil)
	defer end()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setForecastLocked(ctx, tx, contract.OriginHostSet, f)
}

// SetOptOutState records the user's opt-out and cancels what it opts out of,
// as chip's delegate does (DeviceEnergyManagementDelegateImpl.cpp:1274-1377):
// a Local opt-out over a Grid one, or the other way round, is OptOut; a
// running power adjustment, pause or power range adjustment whose cause the new
// state opts out of ends with cause UserOptOut, in that order; the range
// adjustment ends also when the host refuses (notes/parity/by_design.md
// BD-Matter-Preview17-PowerRangeEnd). A forecast adjusted for an opted-out cause
// returns to InternalOptimization.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable. It waits for a
// running command; from inside a [dem.DemManager] hook of one it is refused
// ([ErrInCommand]).
func (s *DeviceEnergyManagementServer) SetOptOutState(ctx context.Context, state dem.OptOutStateEnum) error {
	if hostcall.InCommand(ctx, s) {
		return ErrInCommand
	}
	ctx = hostcall.Enter(ctx)
	return s.setOptOutState(ctx, nil, state)
}

// setOptOutState is [DeviceEnergyManagementServer.SetOptOutState] as a
// part of the host set tx collects; nil outside one.
func (s *DeviceEnergyManagementServer) setOptOutState(ctx context.Context, tx *specserver.Tx, state dem.OptOutStateEnum) error {
	tx, end := s.begin(ctx, tx)
	defer end()
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.OptOutState()
	next := state
	if (old == dem.OptOutStateGridOptOut && state == dem.OptOutStateLocalOptOut) || (old == dem.OptOutStateLocalOptOut && state == dem.OptOutStateGridOptOut) {
		next = dem.OptOutStateOptOut
	}
	if err := s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrOptOutState, next); err != nil {
		return err
	}
	s.optOutSet, s.keptMoved = true, true
	local, grid := next&dem.OptOutStateLocalOptOut != 0, next&dem.OptOutStateGridOptOut != 0
	var errs []error
	if s.powerAdjustInProgress {
		if c := s.PowerAdjustmentCapability(); c != nil &&
			((local && c.Cause == dem.PowerAdjustReasonLocalOptimizationAdjustment) ||
				(grid && c.Cause == dem.PowerAdjustReasonGridOptimizationAdjustment)) {
			errs = append(errs, s.cancelPowerAdjustLocked(ctx, tx, contract.OriginHostSet, dem.CauseUserOptOut))
		}
	}
	if s.pauseInProgress {
		if f := s.Forecast(); f != nil &&
			((local && f.ForecastUpdateReason == dem.ForecastUpdateReasonLocalOptimization) ||
				(grid && f.ForecastUpdateReason == dem.ForecastUpdateReasonGridOptimization)) {
			errs = append(errs, s.cancelPauseLocked(ctx, tx, contract.OriginHostSet, dem.CauseUserOptOut))
		}
	}
	if s.rangeInProgress {
		if a := s.PowerRangeAdjustment(); a != nil &&
			((local && a.Cause == dem.PowerAdjustReasonLocalOptimizationAdjustment) ||
				(grid && a.Cause == dem.PowerAdjustReasonGridOptimizationAdjustment)) {
			errs = append(errs, s.cancelRangeLocked(ctx, tx, contract.OriginHostSet, dem.CauseUserOptOut))
		}
	}
	if f := s.Forecast(); f != nil {
		if (f.ForecastUpdateReason == dem.ForecastUpdateReasonLocalOptimization && local) ||
			(f.ForecastUpdateReason == dem.ForecastUpdateReasonGridOptimization && grid) {
			f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
			errs = append(errs, s.setForecastLocked(ctx, tx, contract.OriginHostSet, f))
		}
	}
	return errors.Join(errs...)
}

// begin returns the [specserver.Tx] an operation stores through and end,
// which the operation defers before it takes op or mu, so that it runs
// once both are released (see mu). tx is a caller's host set
// ([DeviceEnergyManagementServer.SetAttributes]), which commits it: end does
// nothing. A nil tx opens one of the operation's own under ctx, which end
// commits.
func (s *DeviceEnergyManagementServer) begin(ctx context.Context, tx *specserver.Tx) (_ *specserver.Tx, end func()) {
	if tx != nil {
		return tx, func() {}
	}
	tx = s.srv.Begin(ctx)
	return tx, tx.Commit
}

func (s *DeviceEnergyManagementServer) set(ctx context.Context, tx *specserver.Tx, attrID datatype.AttributeID, v any) error {
	tx, end := s.begin(ctx, tx)
	defer end()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setLocked(ctx, tx, contract.OriginHostSet, attrID, v)
}

// setLocked stores v for attrID with the change's origin, as a part of
// tx, the operation's (begin), told when it commits; the caller holds
// s.mu. The
// origin is a parameter, as [EvseServer.setLockedFrom]'s: a command's
// changes are [contract.OriginCommand], the device's own — its setters
// and the timers' expiries — [contract.OriginHostSet], and a host set
// running beside a command keeps its own.
func (s *DeviceEnergyManagementServer) setLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, attrID datatype.AttributeID, v any) error {
	if err := setIn(ctx, s.srv, tx, origin, attrs(map[datatype.AttributeID]any{attrID: v})); err != nil {
		return fmt.Errorf("energy: DeviceEnergyManagement: %w", err)
	}
	return nil
}

func (s *DeviceEnergyManagementServer) setForecastLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, f *dem.ForecastStruct) error {
	if f == nil {
		return s.setLocked(ctx, tx, origin, dem.AttrForecast, nil)
	}
	return s.setLocked(ctx, tx, origin, dem.AttrForecast, f.Clone()) // the store keeps no list of the caller's
}

// setCapabilityCauseLocked is SetPowerAdjustmentCapabilityPowerAdjustReason
// (DeviceEnergyManagementDelegateImpl.cpp:1251-1260); chip dereferences the
// capability unchecked, a null one is left null here.
func (s *DeviceEnergyManagementServer) setCapabilityCauseLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, reason dem.PowerAdjustReasonEnum) error {
	c := s.PowerAdjustmentCapability()
	if c == nil {
		return nil
	}
	c.Cause = reason
	return s.setLocked(ctx, tx, origin, dem.AttrPowerAdjustmentCapability, *c)
}

// --- commands -----------------------------------------------------------

// checkOptOut is CheckOptOutAllowsRequest
// (DeviceEnergyManagementCluster.cpp:288-334): a cause outside the enum is
// CONSTRAINT_ERROR (chip's INVALID_VALUE, the same code 0x87), as is a cause
// the user opted out of.
func (s *DeviceEnergyManagementServer) checkOptOut(cause dem.AdjustmentCauseEnum) error {
	if cause > dem.AdjustmentCauseGridOptimization {
		return spec.Errorf(contract.StatusConstraintError, "energy: adjustment cause %d is invalid", cause)
	}
	switch s.OptOutState() {
	case dem.OptOutStateNoOptOut:
		return nil
	case dem.OptOutStateLocalOptOut:
		if cause == dem.AdjustmentCauseGridOptimization {
			return nil
		}
	case dem.OptOutStateGridOptOut:
		if cause == dem.AdjustmentCauseLocalOptimization {
			return nil
		}
	case dem.OptOutStateOptOut:
	default:
		return spec.Errorf(contract.StatusConstraintError, "energy: invalid OptOutState %d", s.OptOutState())
	}
	return spec.Errorf(contract.StatusConstraintError, "energy: the user opted out of cause %d", cause)
}

func demFailure(format string, args ...any) error {
	return spec.Errorf(contract.StatusFailure, "energy: "+format, args...)
}

// demRefusal is the answer to a manager hook's refusal of cmd: the status
// a host's contract.StatusError or an im.StatusCodeError names, FAILURE
// for any other error (docs/guides/ports.md).
func demRefusal(cmd string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return demFailure("%s: %v", cmd, err)
}

func demConstraint(format string, args ...any) error {
	return spec.Errorf(contract.StatusConstraintError, "energy: "+format, args...)
}

func demInvalidInState(format string, args ...any) error {
	return spec.Errorf(contract.StatusInvalidInState, "energy: "+format, args...)
}

// energyRequest unwraps a decoded command payload, given by value or by
// pointer; anything else is INVALID_COMMAND.
func energyRequest[T any](name string, fields any) (T, error) {
	switch r := fields.(type) {
	case *T:
		if r != nil {
			return *r, nil
		}
	case T:
		return r, nil
	}
	var zero T
	return zero, spec.Errorf(contract.StatusInvalidCommand, "energy: %s fields %T", name, fields)
}

// withinRange is IsWithinRange (DeviceEnergyManagementCluster.cpp:66-82).
func withinRange(power int64, duration uint32, c dem.PowerAdjustCapabilityStruct) bool {
	if c.PowerAdjustCapability.Null {
		return false
	}
	for _, r := range c.PowerAdjustCapability.Value {
		if power >= r.MinPower && duration >= r.MinDuration && power <= r.MaxPower && duration <= r.MaxDuration {
			return true
		}
	}
	return false
}

// powerAdjustReason is AdjustmentCauseToPowerAdjustReason
// (DeviceEnergyManagementCluster.cpp:51-62) for the two causes the cluster
// lets through (:292-296).
func powerAdjustReason(cause dem.AdjustmentCauseEnum) dem.PowerAdjustReasonEnum {
	if cause == dem.AdjustmentCauseLocalOptimization {
		return dem.PowerAdjustReasonLocalOptimizationAdjustment
	}
	return dem.PowerAdjustReasonGridOptimizationAdjustment
}

// forecastReason is the delegate's cause-to-reason switch
// (DeviceEnergyManagementDelegateImpl.cpp:359-371, :688-699).
func forecastReason(cause dem.AdjustmentCauseEnum) (dem.ForecastUpdateReasonEnum, bool) {
	switch cause {
	case dem.AdjustmentCauseLocalOptimization:
		return dem.ForecastUpdateReasonLocalOptimization, true
	case dem.AdjustmentCauseGridOptimization:
		return dem.ForecastUpdateReasonGridOptimization, true
	}
	return 0, false
}

// powerAdjustRequest is HandlePowerAdjustRequest
// (DeviceEnergyManagementCluster.cpp:336-391) over the delegate's
// PowerAdjustRequest (DeviceEnergyManagementDelegateImpl.cpp:100-181).
func (s *DeviceEnergyManagementServer) powerAdjustRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.PowerAdjustRequestRequest]("PowerAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	c := s.PowerAdjustmentCapability()
	if c == nil {
		return nil, demConstraint("PowerAdjustmentCapability is null")
	}
	if !withinRange(r.Power, r.Duration, *c) {
		return nil, demConstraint("power %d mW for %d s is outside PowerAdjustmentCapability", r.Power, r.Duration)
	}
	if st := s.EsaState(); st != dem.ESAStateOnline && st != dem.ESAStatePowerAdjustActive {
		return nil, demInvalidInState("ESAState %d", st)
	}
	if err := s.delegatePowerAdjustLocked(ctx, tx, r); err != nil {
		return nil, err
	}
	// The cluster verifies the delegate's post-condition
	// (DeviceEnergyManagementCluster.cpp:373-388).
	want := powerAdjustReason(r.Cause)
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != want {
		return nil, demConstraint("PowerAdjustmentCapability cause not updated")
	}
	return nil, nil
}

func (s *DeviceEnergyManagementServer) delegatePowerAdjustLocked(ctx context.Context, tx *specserver.Tx, r dem.PowerAdjustRequestRequest) error {
	generateEvent := false
	if s.powerAdjustInProgress {
		s.powerAdjustTimer.stop()
	} else {
		generateEvent = true
		start, ok := s.nowEpoch()
		if !ok { // no time, the request fails
			return demFailure("PowerAdjustRequest: unable to get the time")
		}
		s.powerAdjustStartUtc = start
		s.keepLocked(&s.kept.PowerAdjust, start)
	}
	if err := s.hook(ctx, func(ctx context.Context) error { return s.manager.PowerAdjust(ctx, r.Power, r.Duration, r.Cause) }); err != nil {
		if observe.Panicked(err) {
			s.undoBeginLocked(ctx, tx, !generateEvent, s.cancelPowerAdjustLocked, s.manager.CancelPowerAdjust)
		}
		if generateEvent {
			s.dropLocked(&s.kept.PowerAdjust)
		}
		return demRefusal("PowerAdjustRequest", err)
	}
	s.dropLocked(&s.left.PowerAdjust)
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStatePowerAdjustActive); err != nil {
		return err
	}
	// The delegate's default case
	// (DeviceEnergyManagementDelegateImpl.cpp:148-150) is unreachable here:
	// the cluster refused a cause outside the enum first
	// (DeviceEnergyManagementCluster.cpp:292-296).
	reason := powerAdjustReason(r.Cause)
	if err := s.setCapabilityCauseLocked(ctx, tx, contract.OriginCommand, reason); err != nil {
		return err
	}
	s.powerAdjustInProgress = true
	s.powerAdjustTimer.arm(ctx, time.Duration(r.Duration)*time.Second, s.quiesced)
	// chip undoes the request when logging the event fails
	// (PowerAdjustRequest, DeviceEnergyManagementDelegateImpl.cpp:166-178,
	// HandlePowerAdjustRequestFailure :188-200); PowerAdjustStart is in the
	// EventList whenever the command is (both "PA"), so it cannot.
	if generateEvent {
		_ = emitIn(tx, dem.EventPowerAdjustStart, dem.PowerAdjustStartEvent{})
	}
	return nil
}

// powerAdjustExpired is HandlePowerAdjustTimerExpiry
// (DeviceEnergyManagementDelegateImpl.cpp:222-241). It runs under ctx, the
// context the timer was armed under, entered (hostcall.Enter): the arming
// call's host values, none of its request's.
func (s *DeviceEnergyManagementServer) powerAdjustExpired(ctx context.Context, gen uint64) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.powerAdjustTimer.claim(gen) || !s.powerAdjustInProgress {
		return
	}
	s.powerAdjustInProgress = false
	_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, dem.ESAStateOnline)
	_ = s.setCapabilityCauseLocked(ctx, tx, contract.OriginHostSet, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(ctx, tx, dem.CauseNormalCompletion)
	_ = s.hook(ctx, func(ctx context.Context) error { return s.manager.PowerAdjustCompleted(ctx) })
	s.dropLocked(&s.kept.PowerAdjust)
}

// sessionEnergyLocked is the energy of the session that ends, for its event. A manager
// that panicked said none: the event, which has to name it, is left out and that is
// logged, as for an interrupted session
// ([DeviceEnergyManagementServer.interruptedLocked]).
func (s *DeviceEnergyManagementServer) sessionEnergyLocked(ctx context.Context, event string) (energy int64, known bool) {
	if s.hook(ctx, func(ctx context.Context) error { energy = s.manager.ApproxEnergyDuringSession(ctx); return nil }) != nil {
		logger().InfoContext(ctx, "matter.energy.session_end_untold", slog.String("event", event), slog.Any("missing", []string{"energy"}))
		return 0, false
	}
	return energy, true
}

// undoBeginLocked has the host end the session it panicked at the begin of: it may have
// begun it. Where running says that the request changed a session, end ends that one,
// for which of the two the appliance is in nobody knows; else cancel is the host's alone.
// The cause is a fault.
func (s *DeviceEnergyManagementServer) undoBeginLocked(ctx context.Context, tx *specserver.Tx, running bool, end func(context.Context, *specserver.Tx, contract.Origin, dem.CauseEnum) error, cancel func(context.Context, dem.CauseEnum) error) {
	var err error
	if running {
		err = end(ctx, tx, contract.OriginCommand, dem.CauseFault)
	} else {
		err = s.hook(ctx, func(ctx context.Context) error { return cancel(ctx, dem.CauseFault) })
	}
	if err != nil {
		logger().WarnContext(ctx, "matter.energy.session_not_ended", slog.Any("err", err))
	}
}

// powerAdjustEndLocked is GeneratePowerAdjustEndEvent
// (DeviceEnergyManagementDelegateImpl.cpp:304-339).
func (s *DeviceEnergyManagementServer) powerAdjustEndLocked(ctx context.Context, tx *specserver.Tx, cause dem.CauseEnum) error {
	energy, known := s.sessionEnergyLocked(ctx, "PowerAdjustEnd")
	if !known {
		return nil
	}
	var duration uint32
	if now, ok := s.nowEpoch(); ok { // without a time the duration stays 0
		duration = now - s.powerAdjustStartUtc
	}
	return emitIn(tx, dem.EventPowerAdjustEnd, dem.PowerAdjustEndEvent{
		Cause:     cause,
		Duration:  duration,
		EnergyUse: energy,
	})
}

// cancelPowerAdjustLocked is CancelPowerAdjustRequestAndGenerateEvent
// (DeviceEnergyManagementDelegateImpl.cpp:278-298).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	s.powerAdjustTimer.stop()
	_ = s.setLocked(ctx, tx, origin, dem.AttrEsaState, dem.ESAStateOnline)
	s.powerAdjustInProgress = false
	_ = s.setCapabilityCauseLocked(ctx, tx, origin, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(ctx, tx, cause) // its error is overwritten by the hook's
	defer s.dropLocked(&s.kept.PowerAdjust)
	return s.hook(ctx, func(ctx context.Context) error { return s.manager.CancelPowerAdjust(ctx, cause) })
}

// cancelPowerAdjustRequest is HandleCancelPowerAdjustRequest
// (DeviceEnergyManagementCluster.cpp:394-426) over CancelPowerAdjustRequest
// (DeviceEnergyManagementDelegateImpl.cpp:255-266).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustRequest(ctx context.Context, _ any) (any, error) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != dem.ESAStatePowerAdjustActive {
		return nil, demInvalidInState("ESAState %d, not PowerAdjustActive", st)
	}
	if err := s.cancelPowerAdjustLocked(ctx, tx, contract.OriginCommand, dem.CauseCancelled); err != nil {
		return nil, demRefusal("CancelPowerAdjustRequest", err)
	}
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != dem.PowerAdjustReasonNoAdjustment {
		return nil, demConstraint("PowerAdjustmentCapability cause not reset")
	}
	return nil, nil
}

// powerRangeAdjustRequest is HandlePowerRangeAdjustRequest
// (DeviceEnergyManagementCluster.cpp:840-910): the opt-out, the ESAState, the
// duration and the bounds, each held to the absolute range and to the other;
// what the host does with a bound the device cannot keep is its own answer.
func (s *DeviceEnergyManagementServer) powerRangeAdjustRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.PowerRangeAdjustRequestRequest]("PowerRangeAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	if st := s.EsaState(); st != dem.ESAStateOnline && st != dem.ESAStatePowerAdjustActive {
		return nil, demInvalidInState("ESAState %d", st)
	}
	if err := s.checkRange(r); err != nil {
		return nil, err
	}
	return nil, s.startRangeLocked(ctx, tx, r)
}

// maxRangeDuration is the longest power range adjustment, a day in seconds.
const maxRangeDuration = 86400

// checkRange holds the duration and the bounds of r.
func (s *DeviceEnergyManagementServer) checkRange(r dem.PowerRangeAdjustRequestRequest) error {
	if r.Duration == 0 || r.Duration > maxRangeDuration {
		return demConstraint("a power range for %d s", r.Duration)
	}
	if r.MinPower == nil && r.MaxPower == nil {
		return demConstraint("a power range without a bound")
	}
	lo, hi := s.AbsMinPower(), s.AbsMaxPower()
	for _, bound := range []*int64{r.MinPower, r.MaxPower} {
		if bound != nil && (*bound < lo || *bound > hi) {
			return demConstraint("power %d mW is outside %d..%d", *bound, lo, hi)
		}
	}
	if r.MinPower != nil && r.MaxPower != nil && *r.MinPower > *r.MaxPower {
		return demConstraint("MinPower %d mW above MaxPower %d", *r.MinPower, *r.MaxPower)
	}
	return nil
}

// startRangeLocked starts the adjustment r asks for, or replaces the running
// one: a refusal of the host leaves that one as it is.
func (s *DeviceEnergyManagementServer) startRangeLocked(ctx context.Context, tx *specserver.Tx, r dem.PowerRangeAdjustRequestRequest) error {
	start, ok := s.nowEpoch()
	if !ok { // EndTime needs one
		return demFailure("PowerRangeAdjustRequest: unable to get the time")
	}
	running := s.kept.PowerRange
	s.keepLocked(&s.kept.PowerRange, start)
	if err := s.hook(ctx, func(ctx context.Context) error {
		return s.ranges.PowerRangeAdjust(ctx, r.MinPower, r.MaxPower, r.Duration, r.Cause)
	}); err != nil {
		if observe.Panicked(err) {
			s.undoBeginLocked(ctx, tx, s.rangeInProgress, s.cancelRangeLocked, s.ranges.CancelPowerRangeAdjust)
			if !s.rangeInProgress {
				running = nil
			}
		}
		s.kept.PowerRange, s.keptMoved = running, true
		return demRefusal("PowerRangeAdjustRequest", err)
	}
	s.dropLocked(&s.left.PowerRange)
	adjustment := dem.PowerRangeAdjustStruct{
		MinPower: spec.NullableOf(r.MinPower), MaxPower: spec.NullableOf(r.MaxPower),
		Cause: powerAdjustReason(r.Cause), EndTime: start + r.Duration,
	}
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrPowerRangeAdjustment, adjustment); err != nil {
		return err
	}
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStatePowerAdjustActive); err != nil {
		return err
	}
	s.rangeInProgress, s.rangeStartUtc = true, start
	s.rangeTimer.arm(ctx, time.Duration(r.Duration)*time.Second, s.quiesced)
	return emitIn(tx, dem.EventPowerRangeAdjustStart, dem.PowerRangeAdjustStartEvent{Adjustment: adjustment, Duration: r.Duration})
}

// rangeExpired ends the adjustment whose duration is over; ctx is as
// [DeviceEnergyManagementServer.powerAdjustExpired]'s.
func (s *DeviceEnergyManagementServer) rangeExpired(ctx context.Context, gen uint64) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.rangeTimer.claim(gen) || !s.rangeInProgress {
		return
	}
	_ = s.endRangeLocked(ctx, tx, contract.OriginHostSet, dem.CauseNormalCompletion)
	_ = s.hook(ctx, func(ctx context.Context) error { return s.ranges.PowerRangeAdjustCompleted(ctx) })
	s.dropLocked(&s.kept.PowerRange)
}

// endRangeLocked clears the running adjustment, returns to Online and tells
// the end.
func (s *DeviceEnergyManagementServer) endRangeLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	s.rangeTimer.stop()
	s.rangeInProgress = false
	err := errors.Join(
		s.setLocked(ctx, tx, origin, dem.AttrEsaState, dem.ESAStateOnline),
		s.setLocked(ctx, tx, origin, dem.AttrPowerRangeAdjustment, nil),
	)
	energy, known := s.sessionEnergyLocked(ctx, "PowerRangeAdjustEnd")
	if !known {
		return err
	}
	var duration uint32
	if now, ok := s.nowEpoch(); ok { // without a time the duration stays 0
		duration = now - s.rangeStartUtc
	}
	return errors.Join(err, emitIn(tx, dem.EventPowerRangeAdjustEnd, dem.PowerRangeAdjustEndEvent{Cause: cause, Duration: duration, EnergyUse: energy}))
}

// cancelRangeLocked asks the host to end the adjustment and ends it. A
// controller's cancel the host refuses changes nothing; the user's opt-out
// ends it all the same (notes/parity/by_design.md
// BD-Matter-Preview17-PowerRangeEnd).
func (s *DeviceEnergyManagementServer) cancelRangeLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	refused := s.hook(ctx, func(ctx context.Context) error { return s.ranges.CancelPowerRangeAdjust(ctx, cause) })
	if refused != nil && cause == dem.CauseCancelled {
		return demRefusal("CancelPowerRangeAdjustRequest", refused)
	}
	s.dropLocked(&s.kept.PowerRange)
	return errors.Join(refused, s.endRangeLocked(ctx, tx, origin, cause))
}

// cancelPowerRangeAdjustRequest is HandleCancelPowerRangeAdjustRequest
// (DeviceEnergyManagementCluster.cpp:912-935) over CancelPowerRangeAdjustRequest
// (DeviceEnergyManagementDelegateImpl.cpp:1082-1100): without a running
// adjustment, an ESAState the host set itself, it fails before the host is
// asked.
func (s *DeviceEnergyManagementServer) cancelPowerRangeAdjustRequest(ctx context.Context, _ any) (any, error) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != dem.ESAStatePowerAdjustActive {
		return nil, demInvalidInState("ESAState %d, not PowerAdjustActive", st)
	}
	if !s.rangeInProgress {
		return nil, demFailure("CancelPowerRangeAdjustRequest: no adjustment runs")
	}
	return nil, s.cancelRangeLocked(ctx, tx, contract.OriginCommand, dem.CauseCancelled)
}

// startTimeAdjustRequest is HandleStartTimeAdjustRequest
// (DeviceEnergyManagementCluster.cpp:428-532) over StartTimeAdjustRequest
// (DeviceEnergyManagementDelegateImpl.cpp:352-406).
func (s *DeviceEnergyManagementServer) startTimeAdjustRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.StartTimeAdjustRequestRequest]("StartTimeAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("Forecast is null")
	}
	// Kept as the guard it is in chip: the command needs STA, under which
	// both fields are "STA" and the store refuses a forecast without them,
	// so no stored forecast reaches it.
	if f.EarliestStartTime == nil || f.LatestEndTime == nil {
		return nil, demFailure("EarliestStartTime / LatestEndTime absent")
	}
	earliest := f.EarliestStartTime.Value
	if f.EarliestStartTime.Null { // null means now
		now, ok := s.nowEpoch()
		if !ok {
			return nil, demFailure("unable to get the current time")
		}
		earliest = now
	}
	// uint32 throughout, as chip's (DeviceEnergyManagementCluster.cpp:474,
	// :482): a host forecast whose EndTime is before its StartTime and a
	// start near 2^32 wrap (kept as chip's).
	duration := f.EndTime - f.StartTime
	if r.RequestedStartTime < earliest {
		return nil, demConstraint("RequestedStartTime %d before EarliestStartTime %d", r.RequestedStartTime, earliest)
	}
	if r.RequestedStartTime+duration > *f.LatestEndTime {
		return nil, demConstraint("RequestedStartTime + duration %d after LatestEndTime %d", r.RequestedStartTime+duration, *f.LatestEndTime)
	}
	originalID := f.ForecastId

	// The delegate (DeviceEnergyManagementDelegateImpl.cpp:352-406); its
	// default case is unreachable after the cluster's cause check.
	reason, _ := forecastReason(r.Cause)
	f.ForecastUpdateReason = reason
	f.ForecastId++
	savedStart, savedEnd := f.StartTime, f.EndTime
	f.StartTime, f.EndTime = r.RequestedStartTime, r.RequestedStartTime+duration
	if herr := s.hook(ctx, func(ctx context.Context) error { return s.manager.StartTimeAdjust(ctx, r.RequestedStartTime, r.Cause) }); herr != nil {
		// chip restores the times and resets the reason to
		// InternalOptimization; the incremented ForecastID stays.
		f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
		f.StartTime, f.EndTime = savedStart, savedEnd
		_ = s.setForecastLocked(ctx, tx, contract.OriginCommand, f)
		return nil, demRefusal("StartTimeAdjustRequest", herr)
	}
	if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
		return nil, err
	}
	// The cluster verifies the delegate's post-conditions
	// (DeviceEnergyManagementCluster.cpp:497-529).
	switch u := s.Forecast(); {
	case u == nil:
		return nil, demFailure("Forecast is null after StartTimeAdjustRequest")
	case u.StartTime != r.RequestedStartTime, u.ForecastId <= originalID, u.EndTime != r.RequestedStartTime+duration:
		return nil, demConstraint("Forecast not updated by StartTimeAdjustRequest")
	}
	return nil, nil
}

// pauseRequest is HandlePauseRequest
// (DeviceEnergyManagementCluster.cpp:534-606) over PauseRequest
// (DeviceEnergyManagementDelegateImpl.cpp:425-492).
func (s *DeviceEnergyManagementServer) pauseRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.PauseRequestRequest]("PauseRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	if st := s.EsaState(); st != dem.ESAStateOnline && st != dem.ESAStatePowerAdjustActive && st != dem.ESAStatePaused {
		return nil, demConstraint("ESAState %d", st)
	}
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("Forecast is null")
	}
	if f.ActiveSlotNumber.Null {
		return nil, demFailure("ActiveSlotNumber is null")
	}
	active := int(f.ActiveSlotNumber.Value)
	if active >= len(f.Slots) {
		return nil, demFailure("ActiveSlotNumber %d of %d slots", active, len(f.Slots))
	}
	slot := f.Slots[active]
	switch {
	// Kept as the guard it is in chip: the command needs PAU, under which
	// the store refuses a slot without these fields, so no stored forecast
	// reaches it.
	case slot.SlotIsPausable == nil, slot.MinPauseDuration == nil, slot.MaxPauseDuration == nil:
		return nil, demFailure("slot %d lacks SlotIsPausable, MinPauseDuration or MaxPauseDuration", active)
	case !*slot.SlotIsPausable:
		return nil, demFailure("slot %d is not pausable", active)
	case r.Duration < *slot.MinPauseDuration || r.Duration > *slot.MaxPauseDuration:
		return nil, demConstraint("pause duration %d outside %d..%d", r.Duration, *slot.MinPauseDuration, *slot.MaxPauseDuration)
	}

	// The delegate (DeviceEnergyManagementDelegateImpl.cpp:425-492).
	generateEvent := false
	if s.pauseInProgress {
		s.pauseTimer.stop()
	} else {
		generateEvent = true
		s.pauseInProgress = true
		s.keepLocked(&s.kept.Pause, 0)
	}
	s.pauseTimer.arm(ctx, time.Duration(r.Duration)*time.Second, s.quiesced)
	if herr := s.hook(ctx, func(ctx context.Context) error { return s.manager.Pause(ctx, r.Duration, r.Cause) }); herr != nil {
		if observe.Panicked(herr) {
			s.undoBeginLocked(ctx, tx, !generateEvent, s.cancelPauseLocked, s.manager.CancelPause)
		}
		s.pauseFailureLocked(ctx, tx)
		if generateEvent { // else the appliance is in the pause before this request
			s.dropLocked(&s.kept.Pause)
		}
		return nil, demRefusal("PauseRequest", herr)
	}
	s.dropLocked(&s.left.Pause)
	if generateEvent { // Paused is listed whenever PauseRequest is (both "PAU")
		_ = emitIn(tx, dem.EventPaused, dem.PausedEvent{})
	}
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStatePaused); err != nil {
		return nil, err
	}
	if reason, ok := forecastReason(r.Cause); ok {
		f.ForecastUpdateReason = reason
		if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// pauseFailureLocked is HandlePauseRequestFailure
// (DeviceEnergyManagementDelegateImpl.cpp:499-509). chip cancels the
// power-adjustment timer there, not the pause timer it started (:443); this
// transcribes it as written. A pause refused during a power adjustment
// therefore leaves powerAdjustInProgress set with no timer: the adjustment
// never ends by itself (no PowerAdjustEnd, the capability's cause stays),
// CancelPowerAdjustRequest answers INVALID_IN_STATE for the ESAState Online
// set here, and only a new PowerAdjustRequest recovers.
func (s *DeviceEnergyManagementServer) pauseFailureLocked(ctx context.Context, tx *specserver.Tx) {
	s.powerAdjustTimer.stop()
	_ = s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStateOnline)
	s.pauseInProgress = false
}

// pauseExpired is HandlePauseRequestTimerExpiry
// (DeviceEnergyManagementDelegateImpl.cpp:531-546). It runs under ctx, the
// context the timer was armed under, without its cancellation.
func (s *DeviceEnergyManagementServer) pauseExpired(ctx context.Context, gen uint64) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pauseTimer.claim(gen) || !s.pauseInProgress {
		return // the second: a refused pause leaves its timer running (pauseFailureLocked)
	}
	s.pauseInProgress = false
	_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, dem.ESAStateOnline)
	_ = emitIn(tx, dem.EventResumed, dem.ResumedEvent{Cause: dem.CauseNormalCompletion})
	_ = s.hook(ctx, func(ctx context.Context) error { return s.manager.PauseCompleted(ctx) })
	s.dropLocked(&s.kept.Pause)
}

// cancelPauseLocked is CancelPauseRequestAndGenerateEvent
// (DeviceEnergyManagementDelegateImpl.cpp:558-588): the hook's error takes
// precedence over the event's.
func (s *DeviceEnergyManagementServer) cancelPauseLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	s.pauseInProgress = false
	_ = s.setLocked(ctx, tx, origin, dem.AttrEsaState, dem.ESAStateOnline)
	s.pauseTimer.stop()
	err := emitIn(tx, dem.EventResumed, dem.ResumedEvent{Cause: cause})
	defer s.dropLocked(&s.kept.Pause)
	if herr := s.hook(ctx, func(ctx context.Context) error { return s.manager.CancelPause(ctx, cause) }); herr != nil {
		return herr
	}
	return err
}

// resumeRequest is HandleResumeRequest
// (DeviceEnergyManagementCluster.cpp:608-628) over ResumeRequest
// (DeviceEnergyManagementDelegateImpl.cpp:622-646).
func (s *DeviceEnergyManagementServer) resumeRequest(ctx context.Context, _ any) (any, error) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != dem.ESAStatePaused {
		return nil, demInvalidInState("ESAState %d, not Paused", st)
	}
	if !s.pauseInProgress {
		return nil, demFailure("no pause in progress")
	}
	if f := s.Forecast(); f != nil {
		f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
		if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
			return nil, err
		}
	}
	if err := s.cancelPauseLocked(ctx, tx, contract.OriginCommand, dem.CauseCancelled); err != nil {
		return nil, demRefusal("ResumeRequest", err)
	}
	// The cluster's post-conditions
	// (DeviceEnergyManagementCluster.cpp:620-625).
	if s.EsaState() == dem.ESAStatePaused {
		return nil, demInvalidInState("still Paused")
	}
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("Forecast is null")
	}
	if f.ForecastUpdateReason != dem.ForecastUpdateReasonInternalOptimization {
		return nil, demInvalidInState("ForecastUpdateReason %d", f.ForecastUpdateReason)
	}
	return nil, nil
}

// modifyForecastRequest is HandleModifyForecastRequest
// (DeviceEnergyManagementCluster.cpp:630-696) over ModifyForecastRequest
// (DeviceEnergyManagementDelegateImpl.cpp:662-707).
func (s *DeviceEnergyManagementServer) modifyForecastRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.ModifyForecastRequestRequest]("ModifyForecastRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("Forecast is null")
	}
	pfr := s.HasFeature(dem.FeaturePowerForecastReporting)
	for _, a := range r.SlotAdjustments {
		if int(a.SlotIndex) >= len(f.Slots) {
			return nil, demFailure("bad slot index %d", a.SlotIndex)
		}
		if !f.ActiveSlotNumber.Null && uint16(a.SlotIndex) < f.ActiveSlotNumber.Value {
			return nil, demConstraint("slot %d already ran", a.SlotIndex)
		}
		slot := f.Slots[a.SlotIndex]
		if pfr && (a.NominalPower == nil || slot.MinPowerAdjustment == nil || slot.MaxPowerAdjustment == nil ||
			*a.NominalPower < *slot.MinPowerAdjustment || *a.NominalPower > *slot.MaxPowerAdjustment) {
			return nil, demConstraint("bad NominalPower for slot %d", a.SlotIndex)
		}
		if slot.MinDurationAdjustment == nil || slot.MaxDurationAdjustment == nil ||
			a.Duration < *slot.MinDurationAdjustment || a.Duration > *slot.MaxDurationAdjustment {
			return nil, demConstraint("bad Duration for slot %d", a.SlotIndex)
		}
	}

	// The delegate (DeviceEnergyManagementDelegateImpl.cpp:662-707).
	if f.ForecastId != r.ForecastId {
		return nil, demFailure("ForecastID %d, current %d", r.ForecastId, f.ForecastId)
	}
	if herr := s.hook(ctx, func(ctx context.Context) error {
		return s.manager.ModifyForecast(ctx, r.ForecastId, r.SlotAdjustments, r.Cause)
	}); herr != nil {
		return nil, demRefusal("ModifyForecastRequest", herr)
	}
	return nil, s.adjustForecastLocked(ctx, tx, f, r.Cause)
}

// adjustForecastLocked records a successful adjustment: the reason the cause
// gives (other causes leave it) and the next ForecastID
// (DeviceEnergyManagementDelegateImpl.cpp:686-704, :740-760).
func (s *DeviceEnergyManagementServer) adjustForecastLocked(ctx context.Context, tx *specserver.Tx, f *dem.ForecastStruct, cause dem.AdjustmentCauseEnum) error {
	if reason, ok := forecastReason(cause); ok {
		f.ForecastUpdateReason = reason
	}
	f.ForecastId++
	return s.setForecastLocked(ctx, tx, contract.OriginCommand, f)
}

// requestConstraintBasedForecast is HandleRequestConstraintBasedForecast
// (DeviceEnergyManagementCluster.cpp:699-808) over
// RequestConstraintBasedForecast
// (DeviceEnergyManagementDelegateImpl.cpp:721-763). As chip, only the first
// constraint's fields are checked (:717-776), then the order and overlap of
// all of them (:778-805).
func (s *DeviceEnergyManagementServer) requestConstraintBasedForecast(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.RequestConstraintBasedForecastRequest]("RequestConstraintBasedForecast", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil {
		return nil, err
	}
	now, ok := s.nowEpoch()
	if !ok {
		return nil, demFailure("failed to get the UTC time")
	}
	if len(r.Constraints) > 0 {
		c := r.Constraints[0]
		if c.StartTime < now {
			return nil, demConstraint("constraint StartTime %d before now %d", c.StartTime, now)
		}
		if s.HasFeature(dem.FeaturePowerForecastReporting) {
			if c.NominalPower == nil {
				return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: constraint without NominalPower")
			}
			if *c.NominalPower < s.AbsMinPower() || *c.NominalPower > s.AbsMaxPower() {
				return nil, demConstraint("constraint NominalPower %d outside AbsMinPower..AbsMaxPower", *c.NominalPower)
			}
			if c.MaximumEnergy == nil {
				return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: constraint without MaximumEnergy")
			}
		}
		if s.HasFeature(dem.FeatureStateForecastReporting) {
			if c.LoadControl == nil {
				return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: constraint without LoadControl")
			}
			if *c.LoadControl < -100 || *c.LoadControl > 100 {
				return nil, demConstraint("constraint LoadControl %d", *c.LoadControl)
			}
		}
	}
	// The overlap check adds in uint32, as chip's
	// (DeviceEnergyManagementCluster.cpp:790-791): a start near 2^32 wraps
	// (kept as chip's).
	for i := 1; i < len(r.Constraints); i++ {
		prev, c := r.Constraints[i-1], r.Constraints[i]
		if c.StartTime < prev.StartTime || prev.StartTime+prev.Duration >= c.StartTime {
			return nil, demConstraint("overlapping constraint times")
		}
	}

	// The delegate (DeviceEnergyManagementDelegateImpl.cpp:721-763).
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("Forecast is null")
	}
	if herr := s.hook(ctx, func(ctx context.Context) error {
		return s.manager.RequestConstraintBasedForecast(ctx, r.Constraints, r.Cause)
	}); herr != nil {
		return nil, demRefusal("RequestConstraintBasedForecast", herr)
	}
	return nil, s.adjustForecastLocked(ctx, tx, f, r.Cause)
}

// cancelRequest is HandleCancelRequest
// (DeviceEnergyManagementCluster.cpp:810-838) over CancelRequest
// (DeviceEnergyManagementDelegateImpl.cpp:776-798).
func (s *DeviceEnergyManagementServer) cancelRequest(ctx context.Context, _ any) (any, error) {
	tx, end := s.begin(ctx, nil)
	defer end() // after op and mu: see mu
	s.op.Lock()
	defer s.release(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.Forecast()
	if f == nil {
		return nil, demFailure("cancelling on a null forecast")
	}
	if f.ForecastUpdateReason == dem.ForecastUpdateReasonInternalOptimization {
		return nil, demInvalidInState("ForecastUpdateReason is already InternalOptimization")
	}
	f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
	if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
		return nil, err
	}
	if herr := s.hook(ctx, func(ctx context.Context) error { return s.manager.CancelRequest(ctx) }); herr != nil {
		return nil, demRefusal("CancelRequest", herr)
	}
	return nil, nil
}

// --- plumbing -----------------------------------------------------------

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly, for every server of the new topology. A timer
// [DeviceEnergyManagementServer.MatterClose] stopped is armed again here
// — a reassembly that puts the same server back — for the time left to its
// deadline, at once for one that passed meanwhile, as EvseServer re-arms
// its own.
func (s *DeviceEnergyManagementServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	// The store is stamped first: a timer re-armed below that fires at
	// once emits on the new endpoint.
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
	s.mu.Lock()
	s.quiesced, s.successor = false, nil
	s.resumeTimersLocked()
	s.mu.Unlock()
}

// Close stops the adjustment, power-range and pause timers (chip's destructor,
// DeviceEnergyManagementDelegateImpl.cpp:45-53). It waits for the manager hook that
// runs, the cancel of a session an earlier process left among them, until ctx ends at
// most; then the command with that hook stops the timers when it ends. No cancel begins
// after it.
func (s *DeviceEnergyManagementServer) Close(ctx context.Context) error {
	if err := s.op.Close(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.started = false
		s.powerAdjustTimer.stop()
		s.pauseTimer.stop()
		s.rangeTimer.stop()
	}); err != nil {
		return err
	}
	s.mu.Lock()
	ended := s.ended
	s.mu.Unlock()
	if ended == nil {
		return nil
	}
	select {
	case <-ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// hook calls a manager hook with mu released: the caller holds op and mu,
// and holds both again when hook returns. fn's ctx is marked as inside the
// call (internal/hostcall.ForCommand), by which [ErrInCommand] is told. A
// session the hook begins is stored before it: the process may end in it.
//
// A panic of the manager is an error here, so that the operation leaves what it would
// after a refusal; it goes on once the operation is over
// ([DeviceEnergyManagementServer.release]).
func (s *DeviceEnergyManagementServer) hook(ctx context.Context, fn func(ctx context.Context) error) error {
	moved := s.keptMoved
	s.keptMoved = false
	s.mu.Unlock()
	defer s.mu.Lock()
	if moved {
		s.observers.tell(context.WithoutCancel(ctx))
	}
	ctx, end := hostcall.ForCommand(ctx, s)
	defer end()
	err := observe.Caught(func() error { return fn(ctx) })
	if s.panicked == nil && observe.Panicked(err) {
		s.panicked = err
	}
	return err
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *DeviceEnergyManagementServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *DeviceEnergyManagementServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *DeviceEnergyManagementServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *DeviceEnergyManagementServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// OnAttributeReport implements [contract.AttributeReportNotifier]: the
// changes that go on the wire, a quieter attribute's by its throttle. cb gets the change's context without its
// cancellation.
func (s *DeviceEnergyManagementServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeReport(cb)
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. The power-adjustment,
// power-range and pause timers stop, so neither changes ESAState, emits PowerAdjustEnd or
// Resumed, nor calls the host's PowerAdjustCompleted or PauseCompleted
// afterwards; their deadlines are kept for the
// [DeviceEnergyManagementServer.SetEndpoint] of a reassembly that puts the
// server back. A quieter attribute's held report is dropped as well
// ([specserver.Server.MatterClose]). Before, only the uncalled Close stopped
// the timers.
func (s *DeviceEnergyManagementServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	s.quiesced, s.started = true, false
	s.powerAdjustTimer.hold()
	s.pauseTimer.hold()
	s.rangeTimer.hold()
	s.mu.Unlock()
	return s.srv.MatterClose(ctx)
}

// MatterRead resolves an attribute.
func (s *DeviceEnergyManagementServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite answers every write: the cluster has no writable attribute.
//
// It names the attributes the generated server's write changed.
func (s *DeviceEnergyManagementServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches the requests: the host's handler where it
// registered one ([specserver.SelfHeld]), the server's own otherwise.
func (s *DeviceEnergyManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change. Every value is checked against the definition before any is
// applied; the setters then run in attribute-id order, and a value the
// store still refuses stops there with the earlier ones applied. The
// setters are EsaState ([DeviceEnergyManagementServer.SetEsaState]),
// AbsMinPower and AbsMaxPower, PowerAdjustmentCapability and Forecast
// (nil for null), and OptOutState
// ([DeviceEnergyManagementServer.SetOptOutState], which cancels what it
// opts out of). EsaType and EsaCanGenerate are the configuration's,
// PowerRangeAdjustment the commands' ([specserver.ErrNotHeld]). From inside
// a manager's hook a set with OptOutState is refused as a whole
// ([ErrInCommand]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	inHook := hostcall.InCommand(ctx, s)
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	var apply []func(*specserver.Tx) error
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case dem.AttrEsaState:
			n, _ := v.(uint8)
			apply = append(apply, func(tx *specserver.Tx) error { return s.setEsaState(ctx, tx, dem.ESAStateEnum(n)) })
		case dem.AttrAbsMinPower, dem.AttrAbsMaxPower, dem.AttrPowerAdjustmentCapability, dem.AttrForecast:
			apply = append(apply, func(tx *specserver.Tx) error { return s.set(ctx, tx, id, v) })
		case dem.AttrOptOutState:
			if inHook {
				return ErrInCommand // before any value is applied
			}
			n, _ := v.(uint8)
			apply = append(apply, func(tx *specserver.Tx) error { return s.setOptOutState(ctx, tx, dem.OptOutStateEnum(n)) })
		default:
			return fmt.Errorf("%w: energy: DeviceEnergyManagement attribute 0x%04X is not the host's to set", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it, each event behind the change it goes with ([emitIn]).
	tx := s.srv.Begin(ctx)
	defer tx.Commit()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}

// The host methods the typed server's Host returns.
var _ dem.Host = (*DeviceEnergyManagementServer)(nil)
