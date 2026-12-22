// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// This file and evse.go add DeviceEnergyManagement (0x0098) and
// EnergyEvse (0x0099); both are built on a generated cluster definition
// (ADR 0013; cluster/spec/deviceenergymanagement, cluster/spec/energyevse)
// and the generated server ([specserver.Server]). matter.js's
// DeviceEnergyManagementServer and EvseServer
// (packages/node/src/behaviors/device-energy-management/,
// packages/node/src/behaviors/energy-evse/) are empty subclasses of the
// generated behaviors. The server is a port of connectedhomeip
// src/app/clusters/device-energy-management-server/DeviceEnergyManagementCluster.cpp
// and examples/energy-management/device-energy-management/src/DeviceEnergyManagementDelegateImpl.cpp
// at the harness pin 6170af8461b10b1766044122ac83332c6d00ab20, transcribed
// rule by rule, each rule cited where it is applied.

package energy

import (
	"context"
	"errors"
	"fmt"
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
	"thingfabric.dev/go-fabric/internal/specbase"
)

// DeviceEnergyManagement (0x0098). Two chip sources carry its rules, cited
// below by file name and line:
//
//   - Cluster.cpp — src/app/clusters/device-energy-management-server/
//     DeviceEnergyManagementCluster.cpp: the command field checks, the
//     opt-out check and the ESAState preconditions, and the post-conditions
//     it verifies after the delegate ran.
//   - DelegateImpl.cpp — examples/energy-management/device-energy-management/
//     src/DeviceEnergyManagementDelegateImpl.cpp: the delegate every chip
//     energy app (EVSE, water heater, heat pump) shares — the ESAState
//     transitions, the PowerAdjustStart/End, Paused and Resumed events, the
//     adjustment and pause timers, the forecast bookkeeping and the opt-out
//     cancellation. Its manufacturer hooks (DEMManufacturerDelegate.h) are
//     the host port, [dem.DemManager].
//
// PowerRangeAdjustment (the PRA feature, PowerRangeAdjustRequest) exists at
// the pin but not in the snapshot this module is generated from; it is not
// served.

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
	Features dem.Feature
	// EsaType and EsaCanGenerate are fixed (quality "F").
	EsaType        dem.ESATypeEnum
	EsaCanGenerate bool
	// EsaState is the state the server starts in; chip's delegate starts
	// Offline (DelegateImpl.cpp:39) and its EVSE app sets Online at init
	// (examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp:73).
	EsaState dem.ESAStateEnum
	// AbsMinPower and AbsMaxPower are in mW.
	AbsMinPower int64
	AbsMaxPower int64
	// Manager carries out the requests; required.
	Manager dem.DemManager
	// Clock is the wall clock the epoch-s times are read from and the
	// PowerAdjust and Pause timers run on. Nil is [clock.System].
	Clock clock.Clock
}

// ErrNoDemManager is a DeviceEnergyConfig without a Manager.
var ErrNoDemManager = errors.New("energy: DeviceEnergyManagement needs an DemManager")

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
	now     func() time.Time
	clock   clock.Clock // the timers' clock

	// op is the command queue: the commands, the two timers' expiries,
	// SetOptOutState and Close take it first, so they run one at a time as
	// on chip's single-threaded stack, and it is held across the manager
	// hooks. The host never takes it.
	op sync.Mutex
	// mu guards the delegate state below; it is released across every
	// manager hook (hook), so the hook may call the state setters.
	//
	// reentry: nothing the server tells — an attribute change, an event —
	// is told under op or mu, so an observer or an event hook may call the
	// server back (specserver.AroundStore's rule, server.go). Every store
	// goes through the operation's [specserver.Tx] (begin), committed once
	// op and mu are released, and every event is raised into events,
	// emitted after the commit in the order raised ([eventQueue]).
	mu                    sync.Mutex
	events                eventQueue
	endpoint              datatype.EndpointNumber
	powerAdjustInProgress bool
	powerAdjustStartUtc   uint32
	powerAdjustTimer      clock.Timer
	powerAdjustUntil      time.Time       // the timer's deadline on clock
	powerAdjustCtx        context.Context // the arming call's, entered (hostcall.Enter, concept v15 A15): the expiry runs under it
	powerAdjustGen        uint64          // the armed timer's; an older one's expiry does nothing
	pauseInProgress       bool
	pauseTimer            clock.Timer
	pauseUntil            time.Time
	pauseCtx              context.Context // as powerAdjustCtx
	pauseGen              uint64
	// quiescedTimers are the timers MatterClose stopped, which the
	// SetEndpoint of a reassembly arms again for the time left.
	quiescedPowerAdjust, quiescedPause bool
	// quiesced is set by MatterClose and cleared by SetEndpoint; a timer
	// a command arms meanwhile keeps its deadline but is not armed
	// (R2-P6-conc-1606 follow-on).
	quiesced bool
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterDataVersion      = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeChangeNotifier = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeReportNotifier = (*DeviceEnergyManagementServer)(nil)
	_ contract.Lifecycle               = (*DeviceEnergyManagementServer)(nil)
	_ contract.EventReceiver           = (*DeviceEnergyManagementServer)(nil)
)

// NewDeviceEnergyManagement builds a DeviceEnergyManagement server.
// PowerAdjustmentCapability and Forecast start null and OptOutState
// NoOptOut, as chip's delegate starts (DelegateImpl.cpp:38-43; the two
// structs are default-constructed nullables).
func NewDeviceEnergyManagement(cfg DeviceEnergyConfig) (*DeviceEnergyManagementServer, error) {
	if cfg.Manager == nil {
		return nil, ErrNoDemManager
	}
	s := &DeviceEnergyManagementServer{manager: cfg.Manager, clock: clock.Or(cfg.Clock)}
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
	srv, err := specserver.New(dem.Definition, specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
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

// SetEsaState records the ESA's state (DelegateImpl.cpp:1190-1207).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetEsaState(ctx context.Context, state dem.ESAStateEnum) error {
	ctx = hostcall.Enter(ctx)
	return s.setEsaState(ctx, nil, state)
}

// setEsaState is [DeviceEnergyManagementServer.SetEsaState] as a part of
// the host set tx collects; nil outside one.
func (s *DeviceEnergyManagementServer) setEsaState(ctx context.Context, tx *specserver.Tx, state dem.ESAStateEnum) (err error) {
	tx, end := s.begin(ctx, tx)
	defer end(&err)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, state)
}

// SetAbsMinPower records AbsMinPower in mW (DelegateImpl.cpp:1209-1221).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAbsMinPower(ctx context.Context, mW int64) error {
	ctx = hostcall.Enter(ctx)
	return s.set(ctx, nil, dem.AttrAbsMinPower, mW)
}

// SetAbsMaxPower records AbsMaxPower in mW (DelegateImpl.cpp:1223-1235).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAbsMaxPower(ctx context.Context, mW int64) error {
	ctx = hostcall.Enter(ctx)
	return s.set(ctx, nil, dem.AttrAbsMaxPower, mW)
}

// SetPowerAdjustmentCapability records the capability; nil is null
// (DelegateImpl.cpp:1237-1248).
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

// SetForecast records the forecast; nil is null (DelegateImpl.cpp:
// 1262-1272).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetForecast(ctx context.Context, f *dem.ForecastStruct) (err error) {
	ctx = hostcall.Enter(ctx)
	tx, end := s.begin(ctx, nil)
	defer end(&err)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setForecastLocked(ctx, tx, contract.OriginHostSet, f)
}

// SetOptOutState records the user's opt-out and cancels what it opts out
// of, as chip's delegate does (DelegateImpl.cpp:1274-1377): a Local opt-out
// over a Grid one, or the other way round, is OptOut; a running power
// adjustment or pause whose cause the new state opts out of ends with
// cause UserOptOut; a forecast adjusted for an opted-out cause returns to
// InternalOptimization.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetOptOutState(ctx context.Context, state dem.OptOutStateEnum) error {
	ctx = hostcall.Enter(ctx)
	return s.setOptOutState(ctx, nil, state)
}

// setOptOutState is [DeviceEnergyManagementServer.SetOptOutState] as a
// part of the host set tx collects; nil outside one.
func (s *DeviceEnergyManagementServer) setOptOutState(ctx context.Context, tx *specserver.Tx, state dem.OptOutStateEnum) (err error) {
	tx, end := s.begin(ctx, tx)
	defer end(&err)
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.OptOutState()
	next := state
	if (old == dem.OptOutStateGridOptOut && state == dem.OptOutStateLocalOptOut) || (old == dem.OptOutStateLocalOptOut && state == dem.OptOutStateGridOptOut) { // :1283-1291
		next = dem.OptOutStateOptOut
	}
	if err := s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrOptOutState, next); err != nil {
		return err
	}
	local, grid := next&dem.OptOutStateLocalOptOut != 0, next&dem.OptOutStateGridOptOut != 0
	var errs []error
	if s.powerAdjustInProgress { // :1302-1311
		if c := s.PowerAdjustmentCapability(); c != nil &&
			((local && c.Cause == dem.PowerAdjustReasonLocalOptimizationAdjustment) ||
				(grid && c.Cause == dem.PowerAdjustReasonGridOptimizationAdjustment)) {
			errs = append(errs, s.cancelPowerAdjustLocked(ctx, tx, contract.OriginHostSet, dem.CauseUserOptOut))
		}
	}
	if s.pauseInProgress { // :1314-1324
		if f := s.Forecast(); f != nil &&
			((local && f.ForecastUpdateReason == dem.ForecastUpdateReasonLocalOptimization) ||
				(grid && f.ForecastUpdateReason == dem.ForecastUpdateReasonGridOptimization)) {
			errs = append(errs, s.cancelPauseLocked(ctx, tx, contract.OriginHostSet, dem.CauseUserOptOut))
		}
	}
	if f := s.Forecast(); f != nil { // :1339-1374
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
// ([DeviceEnergyManagementServer.SetAttributes]), which commits it and
// emits after it: end does nothing. A nil tx opens one of the operation's
// own under ctx; end commits it, then emits the raised events and joins an
// emit error into *err.
func (s *DeviceEnergyManagementServer) begin(ctx context.Context, tx *specserver.Tx) (_ *specserver.Tx, end func(err *error)) {
	if tx != nil {
		return tx, func(*error) {}
	}
	tx = s.srv.Begin(ctx)
	return tx, func(err *error) {
		tx.Commit()
		*err = errors.Join(*err, s.events.emit(ctx, s.srv))
	}
}

func (s *DeviceEnergyManagementServer) set(ctx context.Context, tx *specserver.Tx, attrID datatype.AttributeID, v any) (err error) {
	tx, end := s.begin(ctx, tx)
	defer end(&err)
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
// (DelegateImpl.cpp:1250-1260); chip dereferences the capability
// unchecked, a null one is left null here.
func (s *DeviceEnergyManagementServer) setCapabilityCauseLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, reason dem.PowerAdjustReasonEnum) error {
	c := s.PowerAdjustmentCapability()
	if c == nil {
		return nil
	}
	c.Cause = reason
	return s.setLocked(ctx, tx, origin, dem.AttrPowerAdjustmentCapability, *c)
}

// emitLocked raises eventID: an event outside EventList is refused now
// ([specserver.ErrNotEmitted]); any other is emitted under ctx once the
// operation's Tx committed (see mu). The caller holds mu.
func (s *DeviceEnergyManagementServer) emitLocked(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.raise(ctx, s.srv, eventID, data)
}

// --- commands -----------------------------------------------------------

// checkOptOut is CheckOptOutAllowsRequest (Cluster.cpp:275-322): a cause
// outside the enum is CONSTRAINT_ERROR (chip's INVALID_VALUE, the same
// code 0x87), as is a cause the user opted out of.
func (s *DeviceEnergyManagementServer) checkOptOut(cause dem.AdjustmentCauseEnum) error {
	if cause > dem.AdjustmentCauseGridOptimization { // :280-284
		return spec.Errorf(contract.StatusConstraintError, "energy: adjustment cause %d is invalid", cause)
	}
	switch s.OptOutState() {
	case dem.OptOutStateNoOptOut: // :288-290
		return nil
	case dem.OptOutStateLocalOptOut: // :292-301
		if cause == dem.AdjustmentCauseGridOptimization {
			return nil
		}
	case dem.OptOutStateGridOptOut: // :303-312
		if cause == dem.AdjustmentCauseLocalOptimization {
			return nil
		}
	case dem.OptOutStateOptOut: // :314-316
	default: // :318-320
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

// withinRange is IsWithinRange (Cluster.cpp:66-82).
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

// powerAdjustReason is AdjustmentCauseToPowerAdjustReason (Cluster.cpp:
// 51-62) for the two causes the cluster lets through (:280-284).
func powerAdjustReason(cause dem.AdjustmentCauseEnum) dem.PowerAdjustReasonEnum {
	if cause == dem.AdjustmentCauseLocalOptimization {
		return dem.PowerAdjustReasonLocalOptimizationAdjustment
	}
	return dem.PowerAdjustReasonGridOptimizationAdjustment
}

// forecastReason is the delegate's cause-to-reason switch
// (DelegateImpl.cpp:359-371, :688-699).
func forecastReason(cause dem.AdjustmentCauseEnum) (dem.ForecastUpdateReasonEnum, bool) {
	switch cause {
	case dem.AdjustmentCauseLocalOptimization:
		return dem.ForecastUpdateReasonLocalOptimization, true
	case dem.AdjustmentCauseGridOptimization:
		return dem.ForecastUpdateReasonGridOptimization, true
	}
	return 0, false
}

// powerAdjustRequest is HandlePowerAdjustRequest (Cluster.cpp:324-379)
// over the delegate's PowerAdjustRequest (DelegateImpl.cpp:100-181).
func (s *DeviceEnergyManagementServer) powerAdjustRequest(ctx context.Context, fields any) (_ any, err error) {
	r, err := energyRequest[dem.PowerAdjustRequestRequest]("PowerAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :332
		return nil, err
	}
	c := s.PowerAdjustmentCapability()
	if c == nil { // :336-340
		return nil, demConstraint("PowerAdjustmentCapability is null")
	}
	if !withinRange(r.Power, r.Duration, *c) { // :342-347
		return nil, demConstraint("power %d mW for %d s is outside PowerAdjustmentCapability", r.Power, r.Duration)
	}
	if st := s.EsaState(); st != dem.ESAStateOnline && st != dem.ESAStatePowerAdjustActive { // :349-353
		return nil, demInvalidInState("ESAState %d", st)
	}
	if err := s.delegatePowerAdjustLocked(ctx, tx, r); err != nil {
		return nil, err
	}
	// The cluster verifies the delegate's post-condition (:362-376).
	want := powerAdjustReason(r.Cause)
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != want {
		return nil, demConstraint("PowerAdjustmentCapability cause not updated")
	}
	return nil, nil
}

func (s *DeviceEnergyManagementServer) delegatePowerAdjustLocked(ctx context.Context, tx *specserver.Tx, r dem.PowerAdjustRequestRequest) error {
	generateEvent := false
	if s.powerAdjustInProgress { // :106-109
		s.stopPowerAdjustTimerLocked()
	} else { // :110-122
		generateEvent = true
		start, ok := s.nowEpoch()
		if !ok { // DelegateImpl.cpp:115-120: no time, the request fails
			return demFailure("PowerAdjustRequest: unable to get the time")
		}
		s.powerAdjustStartUtc = start
	}
	if err := s.hook(func() error { return s.manager.PowerAdjust(ctx, r.Power, r.Duration, r.Cause) }); err != nil { // :125-132
		return demRefusal("PowerAdjustRequest", err)
	}
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStatePowerAdjustActive); err != nil { // :134
		return err
	}
	// The delegate's default case (:148-150) is unreachable here: the
	// cluster refused a cause outside the enum first (Cluster.cpp:280-284).
	reason := powerAdjustReason(r.Cause)
	if err := s.setCapabilityCauseLocked(ctx, tx, contract.OriginCommand, reason); err != nil { // :138-146
		return err
	}
	s.powerAdjustInProgress = true                                     // :155
	s.armPowerAdjustLocked(ctx, time.Duration(r.Duration)*time.Second) // :157
	// chip undoes the request when logging the event fails (:166-178,
	// HandlePowerAdjustRequestFailure :188-200); PowerAdjustStart is in
	// the EventList whenever the command is (both "PA"), so it cannot.
	if generateEvent {
		_ = s.emitLocked(ctx, dem.EventPowerAdjustStart, dem.PowerAdjustStartEvent{})
	}
	return nil
}

// armPowerAdjustLocked arms the power-adjustment timer for d, until
// powerAdjustUntil; the caller holds mu.
func (s *DeviceEnergyManagementServer) armPowerAdjustLocked(ctx context.Context, d time.Duration) {
	s.powerAdjustUntil, s.powerAdjustCtx = s.clock.Now().Add(d), hostcall.Enter(ctx)
	if s.quiesced { // SetEndpoint arms it for the time left
		s.quiescedPowerAdjust = true
		return
	}
	s.rearmPowerAdjustLocked(ctx, d)
}

// rearmPowerAdjustLocked arms the timer; the expiry runs under ctx without
// its cancellation.
func (s *DeviceEnergyManagementServer) rearmPowerAdjustLocked(ctx context.Context, d time.Duration) {
	s.powerAdjustGen++
	gen, armed := s.powerAdjustGen, hostcall.Enter(ctx)
	s.powerAdjustTimer = s.clock.AfterFunc(d, func() { s.powerAdjustExpired(armed, gen) })
}

// armPauseLocked arms the pause timer for d, until pauseUntil; the caller
// holds mu.
func (s *DeviceEnergyManagementServer) armPauseLocked(ctx context.Context, d time.Duration) {
	s.pauseUntil, s.pauseCtx = s.clock.Now().Add(d), hostcall.Enter(ctx)
	if s.quiesced { // SetEndpoint arms it for the time left
		s.quiescedPause = true
		return
	}
	s.rearmPauseLocked(ctx, d)
}

// rearmPauseLocked arms the timer; the expiry runs under ctx without its
// cancellation.
func (s *DeviceEnergyManagementServer) rearmPauseLocked(ctx context.Context, d time.Duration) {
	s.pauseGen++
	gen, armed := s.pauseGen, hostcall.Enter(ctx)
	s.pauseTimer = s.clock.AfterFunc(d, func() { s.pauseExpired(armed, gen) })
}

// stopPowerAdjustTimerLocked ends the power adjustment's timer for good
// (a cancel, a new request, Close): the arming request's context goes
// with it, so the server keeps nothing of a finished request (concept
// v15 A15). [DeviceEnergyManagementServer.MatterClose] only quiesces the
// timer and keeps the context for the re-arm.
func (s *DeviceEnergyManagementServer) stopPowerAdjustTimerLocked() {
	s.haltPowerAdjustTimerLocked()
	s.powerAdjustCtx = nil
}

// stopPauseTimerLocked is [DeviceEnergyManagementServer.stopPowerAdjustTimerLocked]
// for the pause timer.
func (s *DeviceEnergyManagementServer) stopPauseTimerLocked() {
	s.haltPauseTimerLocked()
	s.pauseCtx = nil
}

func (s *DeviceEnergyManagementServer) haltPowerAdjustTimerLocked() {
	if s.powerAdjustTimer != nil {
		s.powerAdjustTimer.Stop()
		s.powerAdjustTimer = nil
	}
}

func (s *DeviceEnergyManagementServer) haltPauseTimerLocked() {
	if s.pauseTimer != nil {
		s.pauseTimer.Stop()
		s.pauseTimer = nil
	}
}

// powerAdjustExpired is HandlePowerAdjustTimerExpiry (DelegateImpl.cpp:
// 222-241). It runs under ctx, the context the timer was armed under,
// entered (hostcall.Enter, concept v15 A15): the arming call's host
// values, none of its request's.
func (s *DeviceEnergyManagementServer) powerAdjustExpired(ctx context.Context, gen uint64) {
	tx, end := s.begin(ctx, nil)
	defer end(new(error)) // after op and mu: see mu; an emit error is logged
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.powerAdjustInProgress || s.powerAdjustTimer == nil || gen != s.powerAdjustGen {
		// Stopped or re-armed after it fired, before it got the lock
		// (MatterClose, Close, a cancel, a new request): it does nothing.
		return
	}
	s.powerAdjustTimer = nil
	s.powerAdjustCtx = nil // ctx is the expiry's from here on
	s.powerAdjustInProgress = false
	_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, dem.ESAStateOnline)
	_ = s.setCapabilityCauseLocked(ctx, tx, contract.OriginHostSet, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(ctx, dem.CauseNormalCompletion)
	_ = s.hook(func() error { return s.manager.PowerAdjustCompleted(ctx) })
}

// powerAdjustEndLocked is GeneratePowerAdjustEndEvent (DelegateImpl.cpp:
// 304-339).
func (s *DeviceEnergyManagementServer) powerAdjustEndLocked(ctx context.Context, cause dem.CauseEnum) error {
	var energy int64
	_ = s.hook(func() error { energy = s.manager.ApproxEnergyDuringSession(ctx); return nil })
	var duration uint32
	if now, ok := s.nowEpoch(); ok { // DelegateImpl.cpp:310-318: without a time the duration stays 0
		duration = now - s.powerAdjustStartUtc
	}
	return s.emitLocked(ctx, dem.EventPowerAdjustEnd, dem.PowerAdjustEndEvent{
		Cause:     cause,
		Duration:  duration,
		EnergyUse: energy,
	})
}

// cancelPowerAdjustLocked is CancelPowerAdjustRequestAndGenerateEvent
// (DelegateImpl.cpp:278-298).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	s.stopPowerAdjustTimerLocked()
	_ = s.setLocked(ctx, tx, origin, dem.AttrEsaState, dem.ESAStateOnline)
	s.powerAdjustInProgress = false
	_ = s.setCapabilityCauseLocked(ctx, tx, origin, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(ctx, cause) // :287; its error is overwritten by the hook's (:294)
	return s.hook(func() error { return s.manager.CancelPowerAdjust(ctx, cause) })
}

// cancelPowerAdjustRequest is HandleCancelPowerAdjustRequest (Cluster.cpp:
// 381-414) over CancelPowerAdjustRequest (DelegateImpl.cpp:255-266).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustRequest(ctx context.Context, _ any) (_ any, err error) {
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != dem.ESAStatePowerAdjustActive { // :390
		return nil, demInvalidInState("ESAState %d, not PowerAdjustActive", st)
	}
	if err := s.cancelPowerAdjustLocked(ctx, tx, contract.OriginCommand, dem.CauseCancelled); err != nil {
		return nil, demRefusal("CancelPowerAdjustRequest", err)
	}
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != dem.PowerAdjustReasonNoAdjustment { // :395-411
		return nil, demConstraint("PowerAdjustmentCapability cause not reset")
	}
	return nil, nil
}

// startTimeAdjustRequest is HandleStartTimeAdjustRequest (Cluster.cpp:
// 416-520) over StartTimeAdjustRequest (DelegateImpl.cpp:352-406).
func (s *DeviceEnergyManagementServer) startTimeAdjustRequest(ctx context.Context, fields any) (_ any, err error) {
	r, err := energyRequest[dem.StartTimeAdjustRequestRequest]("StartTimeAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :424
		return nil, err
	}
	f := s.Forecast()
	if f == nil { // :426-431
		return nil, demFailure("Forecast is null")
	}
	// Kept as the guard it is in chip: the command needs STA, under which
	// both fields are "STA" and the store refuses a forecast without them
	// (review II, R2-P6-par-1304), so no stored forecast reaches it.
	if f.EarliestStartTime == nil || f.LatestEndTime == nil { // :436-440
		return nil, demFailure("EarliestStartTime / LatestEndTime absent")
	}
	earliest := f.EarliestStartTime.Value
	if f.EarliestStartTime.Null { // :446-456: null means now
		now, ok := s.nowEpoch()
		if !ok { // :449-453
			return nil, demFailure("unable to get the current time")
		}
		earliest = now
	}
	// uint32 throughout, as chip's (:462, :470): a host forecast whose
	// EndTime is before its StartTime and a start near 2^32 wrap (review
	// II, R2-P6-wire-1617, kept as chip's).
	duration := f.EndTime - f.StartTime  // :462
	if r.RequestedStartTime < earliest { // :463-468
		return nil, demConstraint("RequestedStartTime %d before EarliestStartTime %d", r.RequestedStartTime, earliest)
	}
	if r.RequestedStartTime+duration > *f.LatestEndTime { // :470-475
		return nil, demConstraint("RequestedStartTime + duration %d after LatestEndTime %d", r.RequestedStartTime+duration, *f.LatestEndTime)
	}
	originalID := f.ForecastId // :478

	// The delegate (DelegateImpl.cpp:352-406); its default case
	// (:367-370) is unreachable after the cluster's cause check.
	reason, _ := forecastReason(r.Cause)
	f.ForecastUpdateReason = reason
	f.ForecastId++ // :373
	savedStart, savedEnd := f.StartTime, f.EndTime
	f.StartTime, f.EndTime = r.RequestedStartTime, r.RequestedStartTime+duration                                            // :383-384
	if herr := s.hook(func() error { return s.manager.StartTimeAdjust(ctx, r.RequestedStartTime, r.Cause) }); herr != nil { // :386-400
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
	// The cluster verifies the delegate's post-conditions (:485-517).
	switch u := s.Forecast(); {
	case u == nil:
		return nil, demFailure("Forecast is null after StartTimeAdjustRequest")
	case u.StartTime != r.RequestedStartTime, u.ForecastId <= originalID, u.EndTime != r.RequestedStartTime+duration:
		return nil, demConstraint("Forecast not updated by StartTimeAdjustRequest")
	}
	return nil, nil
}

// pauseRequest is HandlePauseRequest (Cluster.cpp:522-594) over
// PauseRequest (DelegateImpl.cpp:425-492).
func (s *DeviceEnergyManagementServer) pauseRequest(ctx context.Context, fields any) (_ any, err error) {
	r, err := energyRequest[dem.PauseRequestRequest]("PauseRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :530
		return nil, err
	}
	if st := s.EsaState(); st != dem.ESAStateOnline && st != dem.ESAStatePowerAdjustActive && st != dem.ESAStatePaused { // :532-535
		return nil, demConstraint("ESAState %d", st)
	}
	f := s.Forecast()
	if f == nil { // :537-542
		return nil, demFailure("Forecast is null")
	}
	if f.ActiveSlotNumber.Null { // :546-550
		return nil, demFailure("ActiveSlotNumber is null")
	}
	active := int(f.ActiveSlotNumber.Value)
	if active >= len(f.Slots) { // :552-558
		return nil, demFailure("ActiveSlotNumber %d of %d slots", active, len(f.Slots))
	}
	slot := f.Slots[active]
	switch {
	// Kept as the guard it is in chip: the command needs PAU, under which
	// the store refuses a slot without these fields (review II,
	// R2-P6-par-1304), so no stored forecast reaches it.
	case slot.SlotIsPausable == nil, slot.MinPauseDuration == nil, slot.MaxPauseDuration == nil: // :562-578
		return nil, demFailure("slot %d lacks SlotIsPausable, MinPauseDuration or MaxPauseDuration", active)
	case !*slot.SlotIsPausable: // :580-584
		return nil, demFailure("slot %d is not pausable", active)
	case r.Duration < *slot.MinPauseDuration || r.Duration > *slot.MaxPauseDuration: // :586-591
		return nil, demConstraint("pause duration %d outside %d..%d", r.Duration, *slot.MinPauseDuration, *slot.MaxPauseDuration)
	}

	// The delegate (DelegateImpl.cpp:425-492).
	generateEvent := false
	if s.pauseInProgress { // :430-433
		s.stopPauseTimerLocked()
	} else { // :434-441
		generateEvent = true
		s.pauseInProgress = true
	}
	s.armPauseLocked(ctx, time.Duration(r.Duration)*time.Second)                                        // :443
	if herr := s.hook(func() error { return s.manager.Pause(ctx, r.Duration, r.Cause) }); herr != nil { // :451-460
		s.pauseFailureLocked(ctx, tx)
		return nil, demRefusal("PauseRequest", herr)
	}
	if generateEvent { // :462-473; Paused is listed whenever PauseRequest is (both "PAU")
		_ = s.emitLocked(ctx, dem.EventPaused, dem.PausedEvent{})
	}
	if err := s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStatePaused); err != nil { // :475
		return nil, err
	}
	if reason, ok := forecastReason(r.Cause); ok { // :478-489
		f.ForecastUpdateReason = reason
		if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// pauseFailureLocked is HandlePauseRequestFailure (DelegateImpl.cpp:
// 499-509). chip cancels the power-adjustment timer there (:501), not the
// pause timer it started (:443); this transcribes it as written. A pause
// refused during a power adjustment therefore leaves powerAdjustInProgress
// set with no timer: the adjustment never ends by itself (no
// PowerAdjustEnd, the capability's cause stays), CancelPowerAdjustRequest
// answers INVALID_IN_STATE for the ESAState Online set here, and only a
// new PowerAdjustRequest recovers (review II, R2-P6-fsm-1623).
func (s *DeviceEnergyManagementServer) pauseFailureLocked(ctx context.Context, tx *specserver.Tx) {
	s.stopPowerAdjustTimerLocked()
	_ = s.setLocked(ctx, tx, contract.OriginCommand, dem.AttrEsaState, dem.ESAStateOnline)
	s.pauseInProgress = false
}

// pauseExpired is HandlePauseRequestTimerExpiry (DelegateImpl.cpp:531-546).
// It runs under ctx, the context the timer was armed under, without its
// cancellation.
func (s *DeviceEnergyManagementServer) pauseExpired(ctx context.Context, gen uint64) {
	tx, end := s.begin(ctx, nil)
	defer end(new(error)) // after op and mu: see mu; an emit error is logged
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pauseInProgress || s.pauseTimer == nil || gen != s.pauseGen {
		return // stopped or re-armed after it fired, before it got the lock
	}
	s.pauseTimer = nil
	s.pauseCtx = nil // ctx is the expiry's from here on
	s.pauseInProgress = false
	_ = s.setLocked(ctx, tx, contract.OriginHostSet, dem.AttrEsaState, dem.ESAStateOnline)
	_ = s.emitLocked(ctx, dem.EventResumed, dem.ResumedEvent{Cause: dem.CauseNormalCompletion})
	_ = s.hook(func() error { return s.manager.PauseCompleted(ctx) })
}

// cancelPauseLocked is CancelPauseRequestAndGenerateEvent
// (DelegateImpl.cpp:558-588): the hook's error takes precedence over the
// event's.
func (s *DeviceEnergyManagementServer) cancelPauseLocked(ctx context.Context, tx *specserver.Tx, origin contract.Origin, cause dem.CauseEnum) error {
	s.pauseInProgress = false
	_ = s.setLocked(ctx, tx, origin, dem.AttrEsaState, dem.ESAStateOnline)
	s.stopPauseTimerLocked()
	err := s.emitLocked(ctx, dem.EventResumed, dem.ResumedEvent{Cause: cause})
	if herr := s.hook(func() error { return s.manager.CancelPause(ctx, cause) }); herr != nil {
		return herr
	}
	return err
}

// resumeRequest is HandleResumeRequest (Cluster.cpp:596-616) over
// ResumeRequest (DelegateImpl.cpp:622-646).
func (s *DeviceEnergyManagementServer) resumeRequest(ctx context.Context, _ any) (_ any, err error) {
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != dem.ESAStatePaused { // :604
		return nil, demInvalidInState("ESAState %d, not Paused", st)
	}
	if !s.pauseInProgress { // :624-626, :645
		return nil, demFailure("no pause in progress")
	}
	if f := s.Forecast(); f != nil { // :629-636
		f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
		if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
			return nil, err
		}
	}
	if err := s.cancelPauseLocked(ctx, tx, contract.OriginCommand, dem.CauseCancelled); err != nil { // :638-642
		return nil, demRefusal("ResumeRequest", err)
	}
	// The cluster's post-conditions (:609-613).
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

// modifyForecastRequest is HandleModifyForecastRequest (Cluster.cpp:
// 618-684) over ModifyForecastRequest (DelegateImpl.cpp:662-707).
func (s *DeviceEnergyManagementServer) modifyForecastRequest(ctx context.Context, fields any) (_ any, err error) {
	r, err := energyRequest[dem.ModifyForecastRequestRequest]("ModifyForecastRequest", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :626
		return nil, err
	}
	f := s.Forecast()
	if f == nil { // :628-633
		return nil, demFailure("Forecast is null")
	}
	pfr := s.HasFeature(dem.FeaturePowerForecastReporting)
	for _, a := range r.SlotAdjustments {
		if int(a.SlotIndex) >= len(f.Slots) { // :642-646
			return nil, demFailure("bad slot index %d", a.SlotIndex)
		}
		if !f.ActiveSlotNumber.Null && uint16(a.SlotIndex) < f.ActiveSlotNumber.Value { // :649-653
			return nil, demConstraint("slot %d already ran", a.SlotIndex)
		}
		slot := f.Slots[a.SlotIndex]
		if pfr && (a.NominalPower == nil || slot.MinPowerAdjustment == nil || slot.MaxPowerAdjustment == nil ||
			*a.NominalPower < *slot.MinPowerAdjustment || *a.NominalPower > *slot.MaxPowerAdjustment) { // :658-667
			return nil, demConstraint("bad NominalPower for slot %d", a.SlotIndex)
		}
		if slot.MinDurationAdjustment == nil || slot.MaxDurationAdjustment == nil ||
			a.Duration < *slot.MinDurationAdjustment || a.Duration > *slot.MaxDurationAdjustment { // :669-675
			return nil, demConstraint("bad Duration for slot %d", a.SlotIndex)
		}
	}

	// The delegate (DelegateImpl.cpp:662-707).
	if f.ForecastId != r.ForecastId { // :672-675
		return nil, demFailure("ForecastID %d, current %d", r.ForecastId, f.ForecastId)
	}
	if herr := s.hook(func() error { return s.manager.ModifyForecast(ctx, r.ForecastId, r.SlotAdjustments, r.Cause) }); herr != nil { // :676-684
		return nil, demRefusal("ModifyForecastRequest", herr)
	}
	return nil, s.adjustForecastLocked(ctx, tx, f, r.Cause)
}

// adjustForecastLocked records a successful adjustment: the reason the
// cause gives (other causes leave it) and the next ForecastID
// (DelegateImpl.cpp:686-704, :740-760).
func (s *DeviceEnergyManagementServer) adjustForecastLocked(ctx context.Context, tx *specserver.Tx, f *dem.ForecastStruct, cause dem.AdjustmentCauseEnum) error {
	if reason, ok := forecastReason(cause); ok {
		f.ForecastUpdateReason = reason
	}
	f.ForecastId++
	return s.setForecastLocked(ctx, tx, contract.OriginCommand, f)
}

// requestConstraintBasedForecast is HandleRequestConstraintBasedForecast
// (Cluster.cpp:686-796) over RequestConstraintBasedForecast
// (DelegateImpl.cpp:721-763). As chip, only the first constraint's fields
// are checked (:706-764: `if (iterator.Next())`), then the order and
// overlap of all of them (:767-793).
func (s *DeviceEnergyManagementServer) requestConstraintBasedForecast(ctx context.Context, fields any) (_ any, err error) {
	r, err := energyRequest[dem.RequestConstraintBasedForecastRequest]("RequestConstraintBasedForecast", fields)
	if err != nil {
		return nil, err
	}
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :695
		return nil, err
	}
	now, ok := s.nowEpoch() // :697-703
	if !ok {
		return nil, demFailure("failed to get the UTC time")
	}
	if len(r.Constraints) > 0 {
		c := r.Constraints[0]
		if c.StartTime < now { // :713-716
			return nil, demConstraint("constraint StartTime %d before now %d", c.StartTime, now)
		}
		if s.HasFeature(dem.FeaturePowerForecastReporting) { // :718-742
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
		if s.HasFeature(dem.FeatureStateForecastReporting) { // :744-757
			if c.LoadControl == nil {
				return nil, spec.Errorf(contract.StatusInvalidCommand, "energy: constraint without LoadControl")
			}
			if *c.LoadControl < -100 || *c.LoadControl > 100 {
				return nil, demConstraint("constraint LoadControl %d", *c.LoadControl)
			}
		}
	}
	// The overlap check adds in uint32, as chip's (:778-779): a start near
	// 2^32 wraps (R2-P6-wire-1617, kept as chip's).
	for i := 1; i < len(r.Constraints); i++ { // :767-793
		prev, c := r.Constraints[i-1], r.Constraints[i]
		if c.StartTime < prev.StartTime || prev.StartTime+prev.Duration >= c.StartTime {
			return nil, demConstraint("overlapping constraint times")
		}
	}

	// The delegate (DelegateImpl.cpp:721-763).
	f := s.Forecast()
	if f == nil { // :726-729
		return nil, demFailure("Forecast is null")
	}
	if herr := s.hook(func() error { return s.manager.RequestConstraintBasedForecast(ctx, r.Constraints, r.Cause) }); herr != nil { // :730-738
		return nil, demRefusal("RequestConstraintBasedForecast", herr)
	}
	return nil, s.adjustForecastLocked(ctx, tx, f, r.Cause)
}

// cancelRequest is HandleCancelRequest (Cluster.cpp:798-826) over
// CancelRequest (DelegateImpl.cpp:776-798).
func (s *DeviceEnergyManagementServer) cancelRequest(ctx context.Context, _ any) (_ any, err error) {
	tx, end := s.begin(ctx, nil)
	defer end(&err) // after op and mu: see mu
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.Forecast()
	if f == nil { // :808-812
		return nil, demFailure("cancelling on a null forecast")
	}
	if f.ForecastUpdateReason == dem.ForecastUpdateReasonInternalOptimization { // :814-818
		return nil, demInvalidInState("ForecastUpdateReason is already InternalOptimization")
	}
	f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization // :780
	if err := s.setForecastLocked(ctx, tx, contract.OriginCommand, f); err != nil {
		return nil, err
	}
	if herr := s.hook(func() error { return s.manager.CancelRequest(ctx) }); herr != nil { // :788-795, Cluster.cpp:820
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
// its own (review II, R2-P6-conc-1605).
func (s *DeviceEnergyManagementServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	// The store is stamped first: a timer re-armed below that fires at
	// once emits on the new endpoint (review II, appinfra round 3).
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
	s.mu.Lock()
	s.endpoint = endpoint
	s.quiesced = false
	now := s.clock.Now()
	if s.quiescedPowerAdjust {
		s.quiescedPowerAdjust = false
		s.rearmPowerAdjustLocked(s.powerAdjustCtx, max(s.powerAdjustUntil.Sub(now), 0)) // the arming request's
	}
	if s.quiescedPause {
		s.quiescedPause = false
		s.rearmPauseLocked(s.pauseCtx, max(s.pauseUntil.Sub(now), 0)) // the arming request's
	}
	s.mu.Unlock()
}

// Close stops the adjustment and pause timers (chip's destructor,
// DelegateImpl.cpp:45-53).
func (s *DeviceEnergyManagementServer) Close() {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopPowerAdjustTimerLocked()
	s.stopPauseTimerLocked()
}

// hook calls a manager hook with mu released: the caller holds op and mu,
// and holds both again when hook returns.
func (s *DeviceEnergyManagementServer) hook(fn func() error) error {
	s.mu.Unlock()
	defer s.mu.Lock()
	return fn()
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

// OnAttributeReport implements [contract.AttributeReportNotifier]: the
// changes that go on the wire, a quieter attribute's by its throttle. cb gets the change's context without its
// cancellation.
func (s *DeviceEnergyManagementServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeReport(cb)
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. The power-adjustment and
// pause timers stop, so neither changes ESAState, emits PowerAdjustEnd or
// Resumed, nor calls the host's PowerAdjustCompleted or PauseCompleted
// afterwards; their deadlines are kept for the
// [DeviceEnergyManagementServer.SetEndpoint] of a reassembly that puts the
// server back. A quieter attribute's held report is dropped as well
// ([specserver.Server.MatterClose]). Before, only the uncalled Close stopped
// the timers (review II, R2-P6-conc-1605).
func (s *DeviceEnergyManagementServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	s.quiesced = true
	if s.powerAdjustTimer != nil {
		s.quiescedPowerAdjust = true
	}
	if s.pauseTimer != nil {
		s.quiescedPause = true
	}
	// Halted, not stopped: the arming contexts stay for SetEndpoint's
	// re-arm.
	s.haltPowerAdjustTimerLocked()
	s.haltPauseTimerLocked()
	s.mu.Unlock()
	return s.srv.MatterClose(ctx)
}

// MatterStart implements [contract.Lifecycle]: DeviceEnergyManagementServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*DeviceEnergyManagementServer) MatterStart(context.Context) error { return nil }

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

// MatterInvoke dispatches the eight requests: the host's handler where it
// registered one ([specserver.SelfHeld]), the server's own otherwise.
func (s *DeviceEnergyManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change. Every value is checked against the definition before any is
// applied; the setters then run in attribute-id order, and a value the
// store still refuses stops there with the earlier ones applied (review
// II, R2-P6-err-1612). The setters are EsaState
// ([DeviceEnergyManagementServer.SetEsaState]), AbsMinPower and
// AbsMaxPower, PowerAdjustmentCapability and Forecast (nil for null), and
// OptOutState ([DeviceEnergyManagementServer.SetOptOutState], which
// cancels what it opts out of). EsaType and EsaCanGenerate are the
// configuration's ([specserver.ErrNotHeld]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *DeviceEnergyManagementServer) SetAttributes(ctx context.Context, patch specserver.Patch) (err error) {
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
			n, _ := v.(uint8)
			apply = append(apply, func(tx *specserver.Tx) error { return s.setOptOutState(ctx, tx, dem.OptOutStateEnum(n)) })
		default:
			return fmt.Errorf("%w: energy: DeviceEnergyManagement attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10).
	// The events they raised are emitted after it, an emit error the
	// set's ([eventQueue]).
	tx := s.srv.Begin(ctx)
	defer func() {
		tx.Commit()
		err = errors.Join(err, s.events.emit(ctx, s.srv))
	}()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}

// The host methods the typed server's Host returns (brief CK-2).
var _ dem.Host = (*DeviceEnergyManagementServer)(nil)
