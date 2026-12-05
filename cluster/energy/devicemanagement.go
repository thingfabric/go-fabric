// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// This file and evse.go add DeviceEnergyManagement (0x0098) and
// EnergyEvse (0x0099); both are built on a generated cluster definition
// (ADR 0013; cluster/spec/deviceenergymanagement, cluster/spec/energyevse)
// and the generated server ([specserver.Server]). matter.js's
// DeviceEnergyManagementServer and EvseServer
// (packages/node/src/behaviors/device-energy-management/,
// packages/node/src/behaviors/energy-evse/) are empty subclasses of the
// generated behaviors; the rules here are connectedhomeip's, read at the
// harness pin 6170af8461b10b1766044122ac83332c6d00ab20, each cited where it
// is applied.

package energy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/specseam"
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
//     the host port, [DemManager].
//
// PowerRangeAdjustment (the PRA feature, PowerRangeAdjustRequest) exists at
// the pin but not in the snapshot this module is generated from; it is not
// served.

// ClusterIDDeviceEnergyManagement is the DeviceEnergyManagement cluster id.
const ClusterIDDeviceEnergyManagement = dem.ClusterID

// The DeviceEnergyManagement datatypes, the generated ones.
type (
	// DemFeature is a DeviceEnergyManagement FeatureMap bit.
	DemFeature = dem.Feature
	// EsaType is the ESATypeEnum.
	EsaType = dem.ESATypeEnum
	// EsaState is the ESAStateEnum.
	EsaState = dem.ESAStateEnum
	// OptOutState is the OptOutStateEnum.
	OptOutState = dem.OptOutStateEnum
	// AdjustmentCause is the AdjustmentCauseEnum a request carries.
	AdjustmentCause = dem.AdjustmentCauseEnum
	// DemCause is the CauseEnum the PowerAdjustEnd and Resumed events carry.
	DemCause = dem.CauseEnum
	// PowerAdjustCapability is the PowerAdjustCapabilityStruct.
	PowerAdjustCapability = dem.PowerAdjustCapabilityStruct
	// PowerAdjustRange is the PowerAdjustStruct, one entry of
	// PowerAdjustCapability.
	PowerAdjustRange = dem.PowerAdjustStruct
	// PowerAdjustReason is the PowerAdjustReasonEnum.
	PowerAdjustReason = dem.PowerAdjustReasonEnum
	// Forecast is the ForecastStruct.
	Forecast = dem.ForecastStruct
	// ForecastSlot is the SlotStruct.
	ForecastSlot = dem.SlotStruct
	// SlotAdjustment is the SlotAdjustmentStruct of ModifyForecastRequest.
	SlotAdjustment = dem.SlotAdjustmentStruct
	// ForecastConstraint is the ConstraintsStruct of
	// RequestConstraintBasedForecast.
	ForecastConstraint = dem.ConstraintsStruct
	// ForecastUpdateReason is the ForecastUpdateReasonEnum.
	ForecastUpdateReason = dem.ForecastUpdateReasonEnum
)

// DeviceEnergyManagement features.
const (
	DemFeaturePowerAdjustment           = dem.FeaturePowerAdjustment           // PA
	DemFeaturePowerForecastReporting    = dem.FeaturePowerForecastReporting    // PFR
	DemFeatureStateForecastReporting    = dem.FeatureStateForecastReporting    // SFR
	DemFeatureStartTimeAdjustment       = dem.FeatureStartTimeAdjustment       // STA
	DemFeaturePausable                  = dem.FeaturePausable                  // PAU
	DemFeatureForecastAdjustment        = dem.FeatureForecastAdjustment        // FA
	DemFeatureConstraintBasedAdjustment = dem.FeatureConstraintBasedAdjustment // CON
)

// ESA states.
const (
	EsaStateOffline           = dem.ESAStateOffline
	EsaStateOnline            = dem.ESAStateOnline
	EsaStateFault             = dem.ESAStateFault
	EsaStatePowerAdjustActive = dem.ESAStatePowerAdjustActive
	EsaStatePaused            = dem.ESAStatePaused
)

// Opt-out states. LocalOptOut and GridOptOut are single bits, OptOut both
// (DelegateImpl.cpp:1304-1307 tests them with a bitwise and).
const (
	OptOutNone  = dem.OptOutStateNoOptOut
	OptOutLocal = dem.OptOutStateLocalOptOut
	OptOutGrid  = dem.OptOutStateGridOptOut
	OptOutAll   = dem.OptOutStateOptOut
)

// DemManager is the host port: chip's DEMManufacturerDelegate
// (examples/energy-management/device-energy-management/include/
// DEMManufacturerDelegate.h:32-93). Every hook but
// ApproxEnergyDuringSession has a do-nothing default there; embed
// [NopDemManager] for the same. A hook's error fails the command: with the
// status it names (a contract.StatusError or an im.StatusCodeError),
// FAILURE for any other, as the delegate fails it.
//
// The hooks are called with the server's command queue held and its state
// lock released (ADR 0026 P6): a hook may call the state setters
// (SetEsaState, SetForecast, SetAbsMinPower, SetAbsMaxPower,
// SetPowerAdjustmentCapability) and the reads, but not SetOptOutState or
// a command, which wait for the queue. A state the hook sets is then
// overwritten by what the command itself records after it: the command
// wins the overlap, as for the other servers with a host port (by_design
// BD-Matter-HostPort-OutsideTheSetterLock).
type DemManager = dem.DemManager

// NopDemManager is DEMManufacturerDelegate's defaults: every hook
// succeeds and does nothing, and the session used no energy.
type NopDemManager struct{}

var _ DemManager = NopDemManager{}

// ApproxEnergyDuringSession implements [DemManager].
func (NopDemManager) ApproxEnergyDuringSession() int64 { return 0 }

// PowerAdjust implements [DemManager].
func (NopDemManager) PowerAdjust(context.Context, int64, uint32, AdjustmentCause) error {
	return nil
}

// PowerAdjustCompleted implements [DemManager].
func (NopDemManager) PowerAdjustCompleted() error { return nil }

// CancelPowerAdjust implements [DemManager].
func (NopDemManager) CancelPowerAdjust(DemCause) error { return nil }

// StartTimeAdjust implements [DemManager].
func (NopDemManager) StartTimeAdjust(context.Context, uint32, AdjustmentCause) error {
	return nil
}

// Pause implements [DemManager].
func (NopDemManager) Pause(context.Context, uint32, AdjustmentCause) error { return nil }

// PauseCompleted implements [DemManager].
func (NopDemManager) PauseCompleted() error { return nil }

// CancelPause implements [DemManager].
func (NopDemManager) CancelPause(DemCause) error { return nil }

// CancelRequest implements [DemManager].
func (NopDemManager) CancelRequest(context.Context) error { return nil }

// ModifyForecast implements [DemManager].
func (NopDemManager) ModifyForecast(context.Context, uint32, []SlotAdjustment, AdjustmentCause) error {
	return nil
}

// RequestConstraintBasedForecast implements [DemManager].
func (NopDemManager) RequestConstraintBasedForecast(context.Context, []ForecastConstraint, AdjustmentCause) error {
	return nil
}

// DeviceEnergyConfig carries the construction parameters.
type DeviceEnergyConfig struct {
	Features DemFeature
	// EsaType and EsaCanGenerate are fixed (quality "F").
	EsaType        EsaType
	EsaCanGenerate bool
	// EsaState is the state the server starts in; chip's delegate starts
	// Offline (DelegateImpl.cpp:39) and its EVSE app sets Online at init
	// (examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp:73).
	EsaState EsaState
	// AbsMinPower and AbsMaxPower are in mW.
	AbsMinPower int64
	AbsMaxPower int64
	// Manager carries out the requests; required.
	Manager DemManager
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
	manager DemManager
	now     func() time.Time
	clock   clock.Clock // the timers' clock

	// op is the command queue: the commands, the two timers' expiries,
	// SetOptOutState and Close take it first, so they run one at a time as
	// on chip's single-threaded stack, and it is held across the manager
	// hooks. The host never takes it.
	op sync.Mutex
	// mu guards the delegate state below; it is released across every
	// manager hook (hook), so the hook may call the state setters.
	mu                    sync.Mutex
	endpoint              datatype.EndpointNumber
	powerAdjustInProgress bool
	powerAdjustStartUtc   uint32
	powerAdjustTimer      clock.Timer
	powerAdjustUntil      time.Time // the timer's deadline on clock
	powerAdjustGen        uint64    // the armed timer's; an older one's expiry does nothing
	pauseInProgress       bool
	pauseTimer            clock.Timer
	pauseUntil            time.Time
	pauseGen              uint64
	// quiescedTimers are the timers MatterQuiesce stopped, which the
	// SetEndpoint of a reassembly arms again for the time left.
	quiescedPowerAdjust, quiescedPause bool
	// quiesced is set by MatterQuiesce and cleared by SetEndpoint; a timer
	// a command arms meanwhile keeps its deadline but is not armed
	// (R2-P6-conc-1606 follow-on).
	quiesced bool
	// cause is the contract.Origin of the changes a command makes
	// (OriginCommand), zero outside one: the device's own changes, the
	// timers' expiries included, are the host's.
	cause atomic.Uint32
}

// Compile-time assertions.
var (
	_ contract.ClusterServer                 = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterDataVersion            = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterAttributeLister        = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterCommandLister          = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterEventLister            = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterCommandInvokePrivilege = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeChangeNotifier       = (*DeviceEnergyManagementServer)(nil)
	_ contract.AttributeReportNotifier       = (*DeviceEnergyManagementServer)(nil)
	_ contract.ClusterQuiescer               = (*DeviceEnergyManagementServer)(nil)
	_ contract.EventReceiver                 = (*DeviceEnergyManagementServer)(nil)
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
	for id, fn := range handlers {
		handlers[id] = s.command(fn)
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
		values[dem.AttrOptOutState] = OptOutNone
	}
	if err := srv.SetAttributes(values); err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return s, nil
}

// nowEpoch is the node's Matter time in epoch-s (nodeTime), its own
// clock's outside a node.
func (s *DeviceEnergyManagementServer) nowEpoch() (uint32, bool) { return s.epochS(s.clock) }

// --- reads --------------------------------------------------------------

// EsaState returns the ESAState.
func (s *DeviceEnergyManagementServer) EsaState() EsaState {
	v, _ := s.srv.Value(dem.AttrEsaState)
	n, _ := v.(uint8)
	return EsaState(n)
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
func (s *DeviceEnergyManagementServer) OptOutState() OptOutState {
	v, _ := s.srv.Value(dem.AttrOptOutState)
	n, _ := v.(uint8)
	return OptOutState(n)
}

// PowerAdjustmentCapability returns the capability; nil while null. It is
// a deep copy, which the caller may change.
func (s *DeviceEnergyManagementServer) PowerAdjustmentCapability() *PowerAdjustCapability {
	v, _ := s.srv.Value(dem.AttrPowerAdjustmentCapability)
	if c, ok := v.(PowerAdjustCapability); ok {
		c = c.Clone()
		return &c
	}
	return nil
}

// Forecast returns the forecast; nil while null. It is a deep copy, which
// the caller — the commands that edit it among them — may change.
func (s *DeviceEnergyManagementServer) Forecast() *Forecast {
	v, _ := s.srv.Value(dem.AttrForecast)
	if f, ok := v.(Forecast); ok {
		f = f.Clone()
		return &f
	}
	return nil
}

// --- device-side setters ------------------------------------------------

// SetEsaState records the ESA's state (DelegateImpl.cpp:1190-1207).
func (s *DeviceEnergyManagementServer) SetEsaState(state EsaState) error {
	return s.setEsaState(nil, state)
}

// setEsaState is [DeviceEnergyManagementServer.SetEsaState] as a part of
// the host set tx collects (internal/changetx); nil outside one.
func (s *DeviceEnergyManagementServer) setEsaState(tx *changetx.Tx, state EsaState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setLocked(tx, dem.AttrEsaState, state)
}

// SetAbsMinPower records AbsMinPower in mW (DelegateImpl.cpp:1209-1221).
func (s *DeviceEnergyManagementServer) SetAbsMinPower(mW int64) error {
	return s.set(nil, dem.AttrAbsMinPower, mW)
}

// SetAbsMaxPower records AbsMaxPower in mW (DelegateImpl.cpp:1223-1235).
func (s *DeviceEnergyManagementServer) SetAbsMaxPower(mW int64) error {
	return s.set(nil, dem.AttrAbsMaxPower, mW)
}

// SetPowerAdjustmentCapability records the capability; nil is null
// (DelegateImpl.cpp:1237-1248).
func (s *DeviceEnergyManagementServer) SetPowerAdjustmentCapability(c *PowerAdjustCapability) error {
	if c == nil {
		return s.set(nil, dem.AttrPowerAdjustmentCapability, nil)
	}
	return s.set(nil, dem.AttrPowerAdjustmentCapability, c.Clone()) // the store keeps no list of the caller's
}

// SetForecast records the forecast; nil is null (DelegateImpl.cpp:
// 1262-1272).
func (s *DeviceEnergyManagementServer) SetForecast(f *Forecast) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setForecastLocked(nil, f)
}

// SetOptOutState records the user's opt-out and cancels what it opts out
// of, as chip's delegate does (DelegateImpl.cpp:1274-1377): a Local opt-out
// over a Grid one, or the other way round, is OptOut; a running power
// adjustment or pause whose cause the new state opts out of ends with
// cause UserOptOut; a forecast adjusted for an opted-out cause returns to
// InternalOptimization.
func (s *DeviceEnergyManagementServer) SetOptOutState(state OptOutState) error {
	return s.setOptOutState(nil, state)
}

// setOptOutState is [DeviceEnergyManagementServer.SetOptOutState] as a
// part of the host set tx collects (internal/changetx); nil outside one.
func (s *DeviceEnergyManagementServer) setOptOutState(tx *changetx.Tx, state OptOutState) error {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.OptOutState()
	next := state
	if (old == OptOutGrid && state == OptOutLocal) || (old == OptOutLocal && state == OptOutGrid) { // :1283-1291
		next = OptOutAll
	}
	if err := s.setLocked(tx, dem.AttrOptOutState, next); err != nil {
		return err
	}
	local, grid := next&OptOutLocal != 0, next&OptOutGrid != 0
	var errs []error
	if s.powerAdjustInProgress { // :1302-1311
		if c := s.PowerAdjustmentCapability(); c != nil &&
			((local && c.Cause == dem.PowerAdjustReasonLocalOptimizationAdjustment) ||
				(grid && c.Cause == dem.PowerAdjustReasonGridOptimizationAdjustment)) {
			errs = append(errs, s.cancelPowerAdjustLocked(tx, dem.CauseUserOptOut))
		}
	}
	if s.pauseInProgress { // :1314-1324
		if f := s.Forecast(); f != nil &&
			((local && f.ForecastUpdateReason == dem.ForecastUpdateReasonLocalOptimization) ||
				(grid && f.ForecastUpdateReason == dem.ForecastUpdateReasonGridOptimization)) {
			errs = append(errs, s.cancelPauseLocked(tx, dem.CauseUserOptOut))
		}
	}
	if f := s.Forecast(); f != nil { // :1339-1374
		if (f.ForecastUpdateReason == dem.ForecastUpdateReasonLocalOptimization && local) ||
			(f.ForecastUpdateReason == dem.ForecastUpdateReasonGridOptimization && grid) {
			f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
			errs = append(errs, s.setForecastLocked(tx, f))
		}
	}
	return errors.Join(errs...)
}

func (s *DeviceEnergyManagementServer) set(tx *changetx.Tx, attrID datatype.AttributeID, v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setLocked(tx, attrID, v)
}

// setLocked stores v for attrID, as a part of the host set tx collects
// (internal/changetx; nil outside one); the caller holds s.mu.
func (s *DeviceEnergyManagementServer) setLocked(tx *changetx.Tx, attrID datatype.AttributeID, v any) error {
	origin := contract.OriginHostSet
	if c := s.cause.Load(); c != 0 {
		origin = contract.Origin(c) //nolint:gosec // only an Origin is stored
	}
	if err := specseam.SetAttributesIn(s.srv, tx, origin, map[datatype.AttributeID]any{attrID: v}); err != nil {
		return fmt.Errorf("energy: DeviceEnergyManagement: %w", err)
	}
	return nil
}

func (s *DeviceEnergyManagementServer) setForecastLocked(tx *changetx.Tx, f *Forecast) error {
	if f == nil {
		return s.setLocked(tx, dem.AttrForecast, nil)
	}
	return s.setLocked(tx, dem.AttrForecast, f.Clone()) // the store keeps no list of the caller's
}

// setCapabilityCauseLocked is SetPowerAdjustmentCapabilityPowerAdjustReason
// (DelegateImpl.cpp:1250-1260); chip dereferences the capability
// unchecked, a null one is left null here.
func (s *DeviceEnergyManagementServer) setCapabilityCauseLocked(tx *changetx.Tx, reason PowerAdjustReason) error {
	c := s.PowerAdjustmentCapability()
	if c == nil {
		return nil
	}
	c.Cause = reason
	return s.setLocked(tx, dem.AttrPowerAdjustmentCapability, *c)
}

func (s *DeviceEnergyManagementServer) emitLocked(eventID datatype.EventID, data any) error {
	// A server not in the topology (specserver.ErrNotMounted) has no event log
	// to record in: the state change stands, the event is dropped.
	if err := s.srv.EmitEvent(eventID, data); err != nil && !errors.Is(err, specserver.ErrNotMounted) {
		return fmt.Errorf("energy: %w", err)
	}
	return nil
}

// --- commands -----------------------------------------------------------

// checkOptOut is CheckOptOutAllowsRequest (Cluster.cpp:275-322): a cause
// outside the enum is CONSTRAINT_ERROR (chip's INVALID_VALUE, the same
// code 0x87), as is a cause the user opted out of.
func (s *DeviceEnergyManagementServer) checkOptOut(cause AdjustmentCause) error {
	if cause > dem.AdjustmentCauseGridOptimization { // :280-284
		return spec.Errorf(im.StatusConstraintError, "energy: adjustment cause %d is invalid", cause)
	}
	switch s.OptOutState() {
	case OptOutNone: // :288-290
		return nil
	case OptOutLocal: // :292-301
		if cause == dem.AdjustmentCauseGridOptimization {
			return nil
		}
	case OptOutGrid: // :303-312
		if cause == dem.AdjustmentCauseLocalOptimization {
			return nil
		}
	case OptOutAll: // :314-316
	default: // :318-320
		return spec.Errorf(im.StatusConstraintError, "energy: invalid OptOutState %d", s.OptOutState())
	}
	return spec.Errorf(im.StatusConstraintError, "energy: the user opted out of cause %d", cause)
}

func demFailure(format string, args ...any) error {
	return spec.Errorf(im.StatusFailure, "energy: "+format, args...)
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
	return spec.Errorf(im.StatusConstraintError, "energy: "+format, args...)
}

func demInvalidInState(format string, args ...any) error {
	return spec.Errorf(im.StatusInvalidInState, "energy: "+format, args...)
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
	return zero, spec.Errorf(im.StatusInvalidCommand, "energy: %s fields %T", name, fields)
}

// withinRange is IsWithinRange (Cluster.cpp:66-82).
func withinRange(power int64, duration uint32, c PowerAdjustCapability) bool {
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
func powerAdjustReason(cause AdjustmentCause) PowerAdjustReason {
	if cause == dem.AdjustmentCauseLocalOptimization {
		return dem.PowerAdjustReasonLocalOptimizationAdjustment
	}
	return dem.PowerAdjustReasonGridOptimizationAdjustment
}

// forecastReason is the delegate's cause-to-reason switch
// (DelegateImpl.cpp:359-371, :688-699).
func forecastReason(cause AdjustmentCause) (ForecastUpdateReason, bool) {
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
func (s *DeviceEnergyManagementServer) powerAdjustRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.PowerAdjustRequestRequest]("PowerAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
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
	if st := s.EsaState(); st != EsaStateOnline && st != EsaStatePowerAdjustActive { // :349-353
		return nil, demInvalidInState("ESAState %d", st)
	}
	if err := s.delegatePowerAdjustLocked(ctx, r); err != nil {
		return nil, err
	}
	// The cluster verifies the delegate's post-condition (:362-376).
	want := powerAdjustReason(r.Cause)
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != want {
		return nil, demConstraint("PowerAdjustmentCapability cause not updated")
	}
	return nil, nil
}

func (s *DeviceEnergyManagementServer) delegatePowerAdjustLocked(ctx context.Context, r dem.PowerAdjustRequestRequest) error {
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
	if err := s.setLocked(nil, dem.AttrEsaState, EsaStatePowerAdjustActive); err != nil { // :134
		return err
	}
	// The delegate's default case (:148-150) is unreachable here: the
	// cluster refused a cause outside the enum first (Cluster.cpp:280-284).
	reason := powerAdjustReason(r.Cause)
	if err := s.setCapabilityCauseLocked(nil, reason); err != nil { // :138-146
		return err
	}
	s.powerAdjustInProgress = true                                  // :155
	s.armPowerAdjustLocked(time.Duration(r.Duration) * time.Second) // :157
	// chip undoes the request when logging the event fails (:166-178,
	// HandlePowerAdjustRequestFailure :188-200); PowerAdjustStart is in
	// the EventList whenever the command is (both "PA"), so it cannot.
	if generateEvent {
		_ = s.emitLocked(dem.EventPowerAdjustStart, dem.PowerAdjustStartEvent{})
	}
	return nil
}

// armPowerAdjustLocked arms the power-adjustment timer for d, until
// powerAdjustUntil; the caller holds mu.
func (s *DeviceEnergyManagementServer) armPowerAdjustLocked(d time.Duration) {
	s.powerAdjustUntil = s.clock.Now().Add(d)
	if s.quiesced { // SetEndpoint arms it for the time left
		s.quiescedPowerAdjust = true
		return
	}
	s.rearmPowerAdjustLocked(d)
}

func (s *DeviceEnergyManagementServer) rearmPowerAdjustLocked(d time.Duration) {
	s.powerAdjustGen++
	gen := s.powerAdjustGen
	s.powerAdjustTimer = s.clock.AfterFunc(d, func() { s.powerAdjustExpired(gen) })
}

// armPauseLocked arms the pause timer for d, until pauseUntil; the caller
// holds mu.
func (s *DeviceEnergyManagementServer) armPauseLocked(d time.Duration) {
	s.pauseUntil = s.clock.Now().Add(d)
	if s.quiesced { // SetEndpoint arms it for the time left
		s.quiescedPause = true
		return
	}
	s.rearmPauseLocked(d)
}

func (s *DeviceEnergyManagementServer) rearmPauseLocked(d time.Duration) {
	s.pauseGen++
	gen := s.pauseGen
	s.pauseTimer = s.clock.AfterFunc(d, func() { s.pauseExpired(gen) })
}

func (s *DeviceEnergyManagementServer) stopPowerAdjustTimerLocked() {
	if s.powerAdjustTimer != nil {
		s.powerAdjustTimer.Stop()
		s.powerAdjustTimer = nil
	}
}

func (s *DeviceEnergyManagementServer) stopPauseTimerLocked() {
	if s.pauseTimer != nil {
		s.pauseTimer.Stop()
		s.pauseTimer = nil
	}
}

// powerAdjustExpired is HandlePowerAdjustTimerExpiry (DelegateImpl.cpp:
// 222-241).
func (s *DeviceEnergyManagementServer) powerAdjustExpired(gen uint64) {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.powerAdjustInProgress || s.powerAdjustTimer == nil || gen != s.powerAdjustGen {
		// Stopped or re-armed after it fired, before it got the lock
		// (MatterQuiesce, Close, a cancel, a new request): it does nothing.
		return
	}
	s.powerAdjustTimer = nil
	s.powerAdjustInProgress = false
	_ = s.setLocked(nil, dem.AttrEsaState, EsaStateOnline)
	_ = s.setCapabilityCauseLocked(nil, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(dem.CauseNormalCompletion)
	_ = s.hook(s.manager.PowerAdjustCompleted)
}

// powerAdjustEndLocked is GeneratePowerAdjustEndEvent (DelegateImpl.cpp:
// 304-339).
func (s *DeviceEnergyManagementServer) powerAdjustEndLocked(cause DemCause) error {
	var energy int64
	_ = s.hook(func() error { energy = s.manager.ApproxEnergyDuringSession(); return nil })
	var duration uint32
	if now, ok := s.nowEpoch(); ok { // DelegateImpl.cpp:310-318: without a time the duration stays 0
		duration = now - s.powerAdjustStartUtc
	}
	return s.emitLocked(dem.EventPowerAdjustEnd, dem.PowerAdjustEndEvent{
		Cause:     cause,
		Duration:  duration,
		EnergyUse: energy,
	})
}

// cancelPowerAdjustLocked is CancelPowerAdjustRequestAndGenerateEvent
// (DelegateImpl.cpp:278-298).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustLocked(tx *changetx.Tx, cause DemCause) error {
	s.stopPowerAdjustTimerLocked()
	_ = s.setLocked(tx, dem.AttrEsaState, EsaStateOnline)
	s.powerAdjustInProgress = false
	_ = s.setCapabilityCauseLocked(tx, dem.PowerAdjustReasonNoAdjustment)
	_ = s.powerAdjustEndLocked(cause) // :287; its error is overwritten by the hook's (:294)
	return s.hook(func() error { return s.manager.CancelPowerAdjust(cause) })
}

// cancelPowerAdjustRequest is HandleCancelPowerAdjustRequest (Cluster.cpp:
// 381-414) over CancelPowerAdjustRequest (DelegateImpl.cpp:255-266).
func (s *DeviceEnergyManagementServer) cancelPowerAdjustRequest(_ context.Context, _ any) (any, error) {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != EsaStatePowerAdjustActive { // :390
		return nil, demInvalidInState("ESAState %d, not PowerAdjustActive", st)
	}
	if err := s.cancelPowerAdjustLocked(nil, dem.CauseCancelled); err != nil {
		return nil, demRefusal("CancelPowerAdjustRequest", err)
	}
	if c := s.PowerAdjustmentCapability(); c == nil || c.Cause != dem.PowerAdjustReasonNoAdjustment { // :395-411
		return nil, demConstraint("PowerAdjustmentCapability cause not reset")
	}
	return nil, nil
}

// startTimeAdjustRequest is HandleStartTimeAdjustRequest (Cluster.cpp:
// 416-520) over StartTimeAdjustRequest (DelegateImpl.cpp:352-406).
func (s *DeviceEnergyManagementServer) startTimeAdjustRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.StartTimeAdjustRequestRequest]("StartTimeAdjustRequest", fields)
	if err != nil {
		return nil, err
	}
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
		_ = s.setForecastLocked(nil, f)
		return nil, demRefusal("StartTimeAdjustRequest", herr)
	}
	if err := s.setForecastLocked(nil, f); err != nil {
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
func (s *DeviceEnergyManagementServer) pauseRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.PauseRequestRequest]("PauseRequest", fields)
	if err != nil {
		return nil, err
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOptOut(r.Cause); err != nil { // :530
		return nil, err
	}
	if st := s.EsaState(); st != EsaStateOnline && st != EsaStatePowerAdjustActive && st != EsaStatePaused { // :532-535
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
	s.armPauseLocked(time.Duration(r.Duration) * time.Second)                                           // :443
	if herr := s.hook(func() error { return s.manager.Pause(ctx, r.Duration, r.Cause) }); herr != nil { // :451-460
		s.pauseFailureLocked()
		return nil, demRefusal("PauseRequest", herr)
	}
	if generateEvent { // :462-473; Paused is listed whenever PauseRequest is (both "PAU")
		_ = s.emitLocked(dem.EventPaused, dem.PausedEvent{})
	}
	if err := s.setLocked(nil, dem.AttrEsaState, EsaStatePaused); err != nil { // :475
		return nil, err
	}
	if reason, ok := forecastReason(r.Cause); ok { // :478-489
		f.ForecastUpdateReason = reason
		if err := s.setForecastLocked(nil, f); err != nil {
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
func (s *DeviceEnergyManagementServer) pauseFailureLocked() {
	s.stopPowerAdjustTimerLocked()
	_ = s.setLocked(nil, dem.AttrEsaState, EsaStateOnline)
	s.pauseInProgress = false
}

// pauseExpired is HandlePauseRequestTimerExpiry (DelegateImpl.cpp:531-546).
func (s *DeviceEnergyManagementServer) pauseExpired(gen uint64) {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.pauseInProgress || s.pauseTimer == nil || gen != s.pauseGen {
		return // stopped or re-armed after it fired, before it got the lock
	}
	s.pauseTimer = nil
	s.pauseInProgress = false
	_ = s.setLocked(nil, dem.AttrEsaState, EsaStateOnline)
	_ = s.emitLocked(dem.EventResumed, dem.ResumedEvent{Cause: dem.CauseNormalCompletion})
	_ = s.hook(s.manager.PauseCompleted)
}

// cancelPauseLocked is CancelPauseRequestAndGenerateEvent
// (DelegateImpl.cpp:558-588): the hook's error takes precedence over the
// event's.
func (s *DeviceEnergyManagementServer) cancelPauseLocked(tx *changetx.Tx, cause DemCause) error {
	s.pauseInProgress = false
	_ = s.setLocked(tx, dem.AttrEsaState, EsaStateOnline)
	s.stopPauseTimerLocked()
	err := s.emitLocked(dem.EventResumed, dem.ResumedEvent{Cause: cause})
	if herr := s.hook(func() error { return s.manager.CancelPause(cause) }); herr != nil {
		return herr
	}
	return err
}

// resumeRequest is HandleResumeRequest (Cluster.cpp:596-616) over
// ResumeRequest (DelegateImpl.cpp:622-646).
func (s *DeviceEnergyManagementServer) resumeRequest(_ context.Context, _ any) (any, error) {
	s.op.Lock()
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.EsaState(); st != EsaStatePaused { // :604
		return nil, demInvalidInState("ESAState %d, not Paused", st)
	}
	if !s.pauseInProgress { // :624-626, :645
		return nil, demFailure("no pause in progress")
	}
	if f := s.Forecast(); f != nil { // :629-636
		f.ForecastUpdateReason = dem.ForecastUpdateReasonInternalOptimization
		if err := s.setForecastLocked(nil, f); err != nil {
			return nil, err
		}
	}
	if err := s.cancelPauseLocked(nil, dem.CauseCancelled); err != nil { // :638-642
		return nil, demRefusal("ResumeRequest", err)
	}
	// The cluster's post-conditions (:609-613).
	if s.EsaState() == EsaStatePaused {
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
func (s *DeviceEnergyManagementServer) modifyForecastRequest(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.ModifyForecastRequestRequest]("ModifyForecastRequest", fields)
	if err != nil {
		return nil, err
	}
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
	pfr := s.HasFeature("PFR")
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
	return nil, s.adjustForecastLocked(f, r.Cause)
}

// adjustForecastLocked records a successful adjustment: the reason the
// cause gives (other causes leave it) and the next ForecastID
// (DelegateImpl.cpp:686-704, :740-760).
func (s *DeviceEnergyManagementServer) adjustForecastLocked(f *Forecast, cause AdjustmentCause) error {
	if reason, ok := forecastReason(cause); ok {
		f.ForecastUpdateReason = reason
	}
	f.ForecastId++
	return s.setForecastLocked(nil, f)
}

// requestConstraintBasedForecast is HandleRequestConstraintBasedForecast
// (Cluster.cpp:686-796) over RequestConstraintBasedForecast
// (DelegateImpl.cpp:721-763). As chip, only the first constraint's fields
// are checked (:706-764: `if (iterator.Next())`), then the order and
// overlap of all of them (:767-793).
func (s *DeviceEnergyManagementServer) requestConstraintBasedForecast(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[dem.RequestConstraintBasedForecastRequest]("RequestConstraintBasedForecast", fields)
	if err != nil {
		return nil, err
	}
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
		if s.HasFeature("PFR") { // :718-742
			if c.NominalPower == nil {
				return nil, spec.Errorf(im.StatusInvalidCommand, "energy: constraint without NominalPower")
			}
			if *c.NominalPower < s.AbsMinPower() || *c.NominalPower > s.AbsMaxPower() {
				return nil, demConstraint("constraint NominalPower %d outside AbsMinPower..AbsMaxPower", *c.NominalPower)
			}
			if c.MaximumEnergy == nil {
				return nil, spec.Errorf(im.StatusInvalidCommand, "energy: constraint without MaximumEnergy")
			}
		}
		if s.HasFeature("SFR") { // :744-757
			if c.LoadControl == nil {
				return nil, spec.Errorf(im.StatusInvalidCommand, "energy: constraint without LoadControl")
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
	return nil, s.adjustForecastLocked(f, r.Cause)
}

// cancelRequest is HandleCancelRequest (Cluster.cpp:798-826) over
// CancelRequest (DelegateImpl.cpp:776-798).
func (s *DeviceEnergyManagementServer) cancelRequest(ctx context.Context, _ any) (any, error) {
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
	if err := s.setForecastLocked(nil, f); err != nil {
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
// [DeviceEnergyManagementServer.MatterQuiesce] stopped is armed again here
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
		s.rearmPowerAdjustLocked(max(s.powerAdjustUntil.Sub(now), 0))
	}
	if s.quiescedPause {
		s.quiescedPause = false
		s.rearmPauseLocked(max(s.pauseUntil.Sub(now), 0))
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

// OnAttributeChange implements [contract.AttributeChangeNotifier].
func (s *DeviceEnergyManagementServer) OnAttributeChange(cb func(change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier]: the
// changes that go on the wire, a quieter attribute's by its throttle.
func (s *DeviceEnergyManagementServer) OnAttributeReport(cb func(change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeReport(cb)
}

// MatterQuiesce implements [contract.ClusterQuiescer]: the bridge calls it
// when the server leaves the topology or stops. The power-adjustment and
// pause timers stop, so neither changes ESAState, emits PowerAdjustEnd or
// Resumed, nor calls the host's PowerAdjustCompleted or PauseCompleted
// afterwards; their deadlines are kept for the
// [DeviceEnergyManagementServer.SetEndpoint] of a reassembly that puts the
// server back. A quieter attribute's held report is dropped as well
// ([specserver.Server.MatterQuiesce]). Before, only the uncalled Close stopped
// the timers (review II, R2-P6-conc-1605).
func (s *DeviceEnergyManagementServer) MatterQuiesce() {
	s.mu.Lock()
	s.quiesced = true
	if s.powerAdjustTimer != nil {
		s.quiescedPowerAdjust = true
	}
	if s.pauseTimer != nil {
		s.quiescedPause = true
	}
	s.stopPowerAdjustTimerLocked()
	s.stopPauseTimerLocked()
	s.mu.Unlock()
	s.srv.MatterQuiesce()
}

// MatterRead resolves an attribute.
func (s *DeviceEnergyManagementServer) MatterRead(attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(attrID)
}

// MatterWrite answers every write: the cluster has no writable attribute.
func (s *DeviceEnergyManagementServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) error {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterWriteChanged implements [contract.ChangeReportingWriter]: the
// generated server's write and its verdict.
func (s *DeviceEnergyManagementServer) MatterWriteChanged(ctx context.Context, attrID datatype.AttributeID, value any) (bool, error) {
	return s.srv.MatterWriteChanged(ctx, attrID, value)
}

// MatterInvoke dispatches the eight requests: the host's handler where it
// registered one ([specserver.SelfHeld]), the server's own otherwise.
func (s *DeviceEnergyManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// command runs fn as a command: the changes it makes report
// [contract.OriginCommand].
func (s *DeviceEnergyManagementServer) command(fn specserver.CommandHandler) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		s.cause.Store(uint32(contract.OriginCommand))
		defer s.cause.Store(0)
		return fn(ctx, fields)
	}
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
func (s *DeviceEnergyManagementServer) SetAttributes(values map[datatype.AttributeID]any) error {
	var apply []func(*changetx.Tx) error
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case dem.AttrEsaState:
			n, _ := v.(uint8)
			apply = append(apply, func(tx *changetx.Tx) error { return s.setEsaState(tx, EsaState(n)) })
		case dem.AttrAbsMinPower, dem.AttrAbsMaxPower, dem.AttrPowerAdjustmentCapability, dem.AttrForecast:
			apply = append(apply, func(tx *changetx.Tx) error { return s.set(tx, id, v) })
		case dem.AttrOptOutState:
			n, _ := v.(uint8)
			apply = append(apply, func(tx *changetx.Tx) error { return s.setOptOutState(tx, OptOutState(n)) })
		default:
			return fmt.Errorf("%w: energy: DeviceEnergyManagement attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10).
	tx := specseam.Begin(s.srv)
	defer tx.Close()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}

// The host methods the typed server's Host returns (brief CK-2).
var _ dem.Host = (*DeviceEnergyManagementServer)(nil)
