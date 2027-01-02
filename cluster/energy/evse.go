// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2024 Project CHIP Authors, Apache-2.0.

// Structure: parallel to examples/evse-app/evse-common/src/EnergyEvseDelegateImpl.cpp (connectedhomeip) — pin lifts are followed function by function.

// Structure: parallel to src/app/clusters/energy-evse-server/EnergyEvseCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package energy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// EnergyEvse (0x0099), a port of connectedhomeip, rule by rule:
//
//   - src/app/clusters/energy-evse-server/EnergyEvseCluster.cpp: the
//     attribute setters' constraints, the writes, the command field checks
//     and ValidateTargets; Constants.h next to it is the source of the
//     limits below.
//   - examples/evse-app/evse-common/src/EnergyEvseDelegateImpl.cpp: the EVSE
//     state machine — what the commands and the hardware inputs (the
//     delegate's Hw* calls) do to State, SupplyState and FaultState, the
//     current limits, the session, the ChargingEnabledUntil timer and the
//     six events. The certification cases (TC_EEVSE_2_x) are written
//     against it. Its fault and deadline handling is ff2472ff8d6's
//     (#74600).
//   - examples/evse-app/evse-common/src/EnergyEvseTargetsStore.cpp: how
//     SetTargets merges a schedule into the stored ones.
//
// The device side drives the state machine through the setters below (the
// Hw* inputs); the host port [EvseHost] reads the energy meter and is told
// of the changes chip's EVSECallbacks report.

// The limits of the cluster (src/app/clusters/energy-evse-server/Constants.h:24-32)
// and of the app (examples/evse-app/evse-common/include/EvseTargetsConfig.h:36-39).
const (
	evseMinimumChargeCurrentLimit int64  = 0      // kMinimumChargeCurrentLimit
	evseMinimumChargeCurrent      int64  = 6000   // kMinimumChargeCurrent, the MinimumChargeCurrent default
	evseMaxTargetsDays                   = 7      // kEvseTargetsMaxNumberOfDays
	evseMaxTargetsPerDay                 = 10     // kEvseTargetsMaxTargetsPerDay
	evseMaxMinutesPastMidnight    uint16 = 1439   // kMaxMinutesPastMidnight
	evseMaxTargetSoC              uint8  = 100    // kMaxTargetSoCPercent
	evseDayOfWeekMask                    = 0x7F   // kDayOfWeekBitmapMask, kAllTargetDaysMask
	evseMaxVehicleIDLen                  = 32     // kMaxVehicleIDBufSize
	evseMinimumMainsVoltage       int64  = 100000 // kMinimumMainsVoltage_mV
	evseDefaultMainsVoltage       int64  = 230000 // mNominalMainsVoltage (EnergyEvseDelegateImpl.h:328)
)

// EvseChange is one of the changes chip's EVSE delegate reports to the
// application (examples/evse-app/evse-common/include/EVSECallbacks.h,
// EVSECallbackType).
type EvseChange uint8

// The changes.
const (
	// EvseStateChanged: State or SupplyState changed
	// (EnergyEvseDelegateImpl.cpp:1598-1612).
	EvseStateChanged EvseChange = iota + 1
	// EvseChargeCurrentChanged: MaximumChargeCurrent changed
	// (EnergyEvseDelegateImpl.cpp:1568-1581).
	EvseChargeCurrentChanged
	// EvseDischargeCurrentChanged: MaximumDischargeCurrent changed
	// (EnergyEvseDelegateImpl.cpp:1583-1596).
	EvseDischargeCurrentChanged
	// EvseChargingPreferencesChanged: SetTargets or ClearTargets succeeded
	// (EnergyEvseDelegateImpl.cpp:1614-1626).
	EvseChargingPreferencesChanged
)

// EvseHost is the host port: the energy meter the EnergyTransferStarted
// /Stopped events read (EnergyEvseDelegateImpl.cpp:1628-1643, the
// EnergyMeterReadingRequested callback), and the change notifications.
//
// EvseEnergyMeter is called with the server's state lock held and must not
// call the server. EvseChanged is called after the operation that caused
// the change has finished and the lock is released — chip calls it
// synchronously from within; the host may call the server from it, as
// chip's app recomputes NextChargeStartTime there
// (EVSEManufacturerImpl.cpp:495-535, by ComputeChargingSchedule, :345-433).
type EvseHost interface {
	// EvseEnergyMeter returns the cumulative imported (discharging false)
	// or exported energy in mWh. The transfer events read it; the session
	// energy attributes do not (stopSessionLocked). ctx is the operation's
	// — the host call's, the command's with its cancellation, or the one
	// the enabled-until timer was armed under.
	EvseEnergyMeter(ctx context.Context, discharging bool) int64
	// EvseChanged tells the host of a change; ctx is the context of the
	// operation that caused it, without its cancellation.
	EvseChanged(ctx context.Context, change EvseChange)
}

// EvseConfig carries the construction parameters.
type EvseConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version  *schema.VersionProfile
	Features evse.Feature
	// The optional attributes (EnergyEvseCluster.cpp:406-433,
	// OptionalAttributes) and the optional StartDiagnostics command.
	UserMaximumChargeCurrent bool
	RandomizationDelayWindow bool
	ApproximateEvEfficiency  bool // only with PREF
	StartDiagnostics         bool
	// Host reads the meter and is told of changes; nil reads 0 and tells
	// nobody, as chip's delegate without a registered callback
	// (EnergyEvseDelegateImpl.cpp:1575-1578).
	Host EvseHost
	// Clock is the wall clock the epoch-s times are read from and the
	// enable timer runs on. Nil is [clock.System].
	Clock clock.Clock
}

// evseSession is EvseSession (EnergyEvseDelegateImpl.cpp:2012-2104).
type evseSession struct {
	startTime         uint32
	chargedAtStart    int64
	dischargedAtStart int64
}

// EvseServer implements [contract.ClusterServer] for EnergyEvse.
type EvseServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Elements
	// nodeTime is the node's Matter time the server's epoch-s times
	// are read from (mattertime.go).
	nodeTime
	// SelfHeld is the typed server's command handlers, event path and
	// write veto over srv (evse_typed.go).
	specserver.SelfHeld

	srv   *specserver.Server
	host  EvseHost
	now   func() time.Time
	clock clock.Clock // the enable timer's clock

	// mu serialises the state machine, as chip's single-threaded stack
	// does. pending holds the changes to report once it is released.
	//
	// reentry: nothing the server tells — an attribute change, an event,
	// the host's EvseChanged — is told under mu, so an observer may call
	// the server back from it (specserver.AroundStore's rule, server.go).
	// tx is the operation's [specserver.Tx], opened by lock: every store
	// the state machine makes under mu goes through it, so the stores keep
	// mu's order and are told once unlock released mu; the events the
	// operations raise go through it too ([emitIn]).
	mu      sync.Mutex
	tx      *specserver.Tx
	pending []EvseChange
	// meterPanic is the first panic of the host's meter in this operation (meterLocked).
	meterPanic *observe.Panic
	endpoint   datatype.EndpointNumber

	// The delegate's members (EnergyEvseDelegateImpl.h:321-335).
	maxHwCharge       int64
	maxHwDischarge    int64
	cableLimit        int64
	chargeFromCommand int64
	actualCharge      int64
	dischargeFromCmd  int64
	actualDischarge   int64
	nominalVoltage    int64
	userMaxCharge     int64
	hwState           evse.StateEnum
	// supplyBeforeFault is what SupplyState returns to when the fault
	// clears, nil without a fault. stateBeforeFault is the State the fault
	// interrupted, nil once the vehicle or a Disable ended what ran then: a
	// transfer the fault paused resumes only while it is set.
	stateBeforeFault  *evse.StateEnum
	supplyBeforeFault *evse.SupplyStateEnum
	// userMaxSet is false until a write or the host set the user's limit.
	userMaxSet         bool
	session            evseSession
	importedAtTransfer meterStart
	exportedAtTransfer meterStart
	enabledTimer       clock.Timer
	quiesced           bool // MatterClose stopped the timer; SetEndpoint arms it again
	targets            []evse.ChargingTargetScheduleStruct
	vehicleID          *string

	// What the commands allowed, beyond the server (evse_kept.go).
	//
	// kept is what each direction was given last; keptMoved: since the last
	// unlock. decided: a command did since the server was made, or kept was
	// taken over; not one that reached the server after its close.
	// dischargeWaits: a discharge from before the start waits for the node's
	// time. successor says who has this server's place, nil while it is served.
	kept           evseKept
	keptMoved      bool
	decided        bool
	dischargeWaits bool
	successor      contract.KeptStateSuccessor
	// targetsMoved and targetsDecided are the same of targets.
	targetsMoved   bool
	targetsDecided bool
	// started: MatterStart to MatterClose. tellAtStart is what the host is told at
	// MatterStart of a state an earlier run left.
	started     bool
	tellAtStart []EvseChange
	observers   keptObservers
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*EvseServer)(nil)
	_ contract.ClusterDataVersion      = (*EvseServer)(nil)
	_ contract.AttributeChangeNotifier = (*EvseServer)(nil)
	_ contract.EventReceiver           = (*EvseServer)(nil)
	_ contract.KeptStateKeeper         = (*EvseServer)(nil)
	_ specserver.Sink                  = (*EvseServer)(nil)
)

// NewEnergyEvse builds an EnergyEvse server. The attributes start as
// chip's cluster starts them (EnergyEvseCluster.h:207-235): NotPluggedIn,
// Disabled, NoError, MinimumChargeCurrent 6000 mA, RandomizationDelayWindow
// 600 s, every other number 0 and every nullable null.
func NewEnergyEvse(cfg EvseConfig) (*EvseServer, error) {
	if err := versiondef.Check(cfg.Version, "energy.EvseConfig"); err != nil {
		return nil, err
	}
	opts := specserver.Selection{Features: uint32(cfg.Features)}
	if cfg.UserMaximumChargeCurrent {
		opts.Attributes = append(opts.Attributes, evse.AttrUserMaximumChargeCurrent)
	}
	if cfg.RandomizationDelayWindow {
		opts.Attributes = append(opts.Attributes, evse.AttrRandomizationDelayWindow)
	}
	if cfg.ApproximateEvEfficiency {
		opts.Attributes = append(opts.Attributes, evse.AttrApproximateEvEfficiency)
	}
	if cfg.Features&evse.FeatureRfid != 0 { // Rfid is "[RFID]"; chip emits it
		opts.Events = append(opts.Events, evse.EventRfid)
	}
	if cfg.StartDiagnostics {
		opts.Commands = append(opts.Commands, evse.CmdStartDiagnostics)
	}
	s := &EvseServer{profile: cfg.Version, host: cfg.Host, clock: clock.Or(cfg.Clock), nominalVoltage: evseDefaultMainsVoltage}
	s.now = s.clock.Now
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		evse.CmdDisable:           s.disable,
		evse.CmdEnableCharging:    s.enableCharging,
		evse.CmdEnableDischarging: s.enableDischarging,
		evse.CmdStartDiagnostics:  s.startDiagnostics,
		evse.CmdSetTargets:        s.setTargets,
		evse.CmdGetTargets:        s.getTargets,
		evse.CmdClearTargets:      s.clearTargets,
	}
	srv, err := specserver.New(evse.Definition(cfg.Version), opts, specserver.Config{Handlers: handlers, Sink: s})
	if err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	s.srv, s.Elements, s.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	values := map[datatype.AttributeID]any{
		evse.AttrState:                evse.StateNotPluggedIn,
		evse.AttrSupplyState:          evse.SupplyStateDisabled,
		evse.AttrFaultState:           evse.FaultStateNoError,
		evse.AttrChargingEnabledUntil: nil,
		evse.AttrCircuitCapacity:      int64(0),
		evse.AttrMinimumChargeCurrent: evseMinimumChargeCurrent,
		evse.AttrMaximumChargeCurrent: int64(0),
		evse.AttrSessionId:            nil,
		evse.AttrSessionDuration:      nil,
		evse.AttrSessionEnergyCharged: nil,
	}
	for _, id := range []datatype.AttributeID{
		evse.AttrDischargingEnabledUntil, evse.AttrNextChargeStartTime, evse.AttrNextChargeTargetTime,
		evse.AttrNextChargeRequiredEnergy, evse.AttrNextChargeTargetSoC, evse.AttrApproximateEvEfficiency,
		evse.AttrStateOfCharge, evse.AttrBatteryCapacity, evse.AttrVehicleId, evse.AttrSessionEnergyDischarged,
	} {
		if s.Serves(id) {
			values[id] = nil
		}
	}
	if s.Serves(evse.AttrMaximumDischargeCurrent) {
		values[evse.AttrMaximumDischargeCurrent] = int64(0)
	}
	if s.Serves(evse.AttrUserMaximumChargeCurrent) {
		values[evse.AttrUserMaximumChargeCurrent] = int64(0)
	}
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values(values)); err != nil {
		return nil, fmt.Errorf("energy: %w", err)
	}
	return s, nil
}

// lock takes the state lock and opens the operation's Tx under ctx (see
// mu); unlock releases the lock and then tells what the operation did:
// the Tx's changes, its events, a changed kept state, and its changes to the
// host, under the operation's ctx.
func (s *EvseServer) lock(ctx context.Context) {
	tx := s.srv.Begin(ctx)
	s.mu.Lock()
	s.tx = tx
}

func (s *EvseServer) unlock(ctx context.Context) {
	tx, pending := s.tx, s.pending
	s.tx, s.pending = nil, nil
	panicked := s.meterPanic
	s.meterPanic = nil
	host := s.host
	estate, successor := s.estateLocked(), s.successor
	estate.allowed, estate.planned = s.keptMoved, s.targetsMoved
	s.keptMoved, s.targetsMoved = false, false
	s.mu.Unlock()
	tx.Commit()
	ctx = context.WithoutCancel(ctx)
	if estate.allowed || estate.planned {
		s.observers.tell(ctx)
		if successor != nil { // a command that reached the server after its close
			s.giveTo(ctx, successor, estate)
		}
	}
	if host == nil {
		return
	}
	defer panicked.Raise() // the operation is whole: see meterLocked
	for _, c := range pending {
		host.EvseChanged(ctx, c)
	}
}

func (s *EvseServer) notifyLocked(c EvseChange) { s.pending = append(s.pending, c) }

// nowEpoch is the node's Matter time in epoch-s (nodeTime), its own
// clock's outside a node.
func (s *EvseServer) nowEpoch() (uint32, bool) { return s.epochS(s.clock) }

// --- attribute access -----------------------------------------------------

func (s *EvseServer) u8(attrID datatype.AttributeID) uint8 {
	v, _ := s.srv.Value(attrID)
	n, _ := v.(uint8)
	return n
}

func (s *EvseServer) i64(attrID datatype.AttributeID) int64 {
	v, _ := s.srv.Value(attrID)
	n, _ := v.(int64)
	return n
}

// nullU32 reads a nullable uint32 attribute; nil is null.
func (s *EvseServer) nullU32(attrID datatype.AttributeID) *uint32 {
	v, _ := s.srv.Value(attrID)
	if n, ok := v.(uint32); ok {
		return &n
	}
	return nil
}

func (s *EvseServer) nullI64(attrID datatype.AttributeID) *int64 {
	v, _ := s.srv.Value(attrID)
	if n, ok := v.(int64); ok {
		return &n
	}
	return nil
}

func (s *EvseServer) nullU8(attrID datatype.AttributeID) *uint8 {
	v, _ := s.srv.Value(attrID)
	if n, ok := v.(uint8); ok {
		return &n
	}
	return nil
}

// setLocked stores a served attribute; an unserved one — a V2X attribute
// on an EVSE without it — is skipped, as chip keeps the member but never
// serves it.
func (s *EvseServer) setLocked(ctx context.Context, attrID datatype.AttributeID, v any) error {
	return s.setLockedFrom(ctx, contract.OriginHostSet, attrID, v)
}

// setLockedFrom is setLocked with the change's origin, as a part of the
// operation's Tx (see mu).
func (s *EvseServer) setLockedFrom(ctx context.Context, origin contract.Origin, attrID datatype.AttributeID, v any) error {
	if !s.Serves(attrID) {
		return nil
	}
	if err := setIn(ctx, s.srv, s.tx, origin, attrs(map[datatype.AttributeID]any{attrID: v})); err != nil {
		return fmt.Errorf("energy: EnergyEvse: %w", err)
	}
	return nil
}

// forceLocked stores v and reports it without a comparison, as chip's setters
// of the session attributes do (EnergyEvseCluster.cpp:262-290): the start and
// the end of a session report them all.
func (s *EvseServer) forceLocked(ctx context.Context, attrID datatype.AttributeID, v any) {
	if !s.Serves(attrID) {
		return
	}
	old, _ := s.srv.Value(attrID)
	_ = setIn(ctx, s.srv, s.tx, contract.OriginHostSet, attrs{attrID: v})
	if now, _ := s.srv.Value(attrID); now == old {
		s.markUnchanged(ctx, attrID)
	}
}

// markUnchanged reports attrID although its value did not change, as the
// replacements of the removed direct notification do: a quieter ("Q")
// attribute through its throttle ([specserver.Server.MarkQuietChanged]), any
// other at once ([specserver.Server.MarkChanged]); each advances the data
// version.
func (s *EvseServer) markUnchanged(ctx context.Context, attrID datatype.AttributeID) {
	if s.tx != nil {
		if err := s.tx.MarkQuietChanged(attrID); errors.Is(err, specserver.ErrNotReportable) {
			_ = s.tx.MarkChanged(attrID)
		}
		return
	}
	if err := s.srv.MarkQuietChanged(ctx, attrID); errors.Is(err, specserver.ErrNotReportable) {
		_ = s.srv.MarkChanged(ctx, attrID)
	}
}

func ptrValue[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// State returns State.
func (s *EvseServer) State() evse.StateEnum { return evse.StateEnum(s.u8(evse.AttrState)) }

// SupplyState returns SupplyState.
func (s *EvseServer) SupplyState() evse.SupplyStateEnum {
	return evse.SupplyStateEnum(s.u8(evse.AttrSupplyState))
}

// FaultState returns FaultState.
func (s *EvseServer) FaultState() evse.FaultStateEnum {
	return evse.FaultStateEnum(s.u8(evse.AttrFaultState))
}

// CircuitCapacity returns CircuitCapacity in mA.
func (s *EvseServer) CircuitCapacity() int64 { return s.i64(evse.AttrCircuitCapacity) }

// MaximumChargeCurrent returns MaximumChargeCurrent in mA.
func (s *EvseServer) MaximumChargeCurrent() int64 { return s.i64(evse.AttrMaximumChargeCurrent) }

// MaximumDischargeCurrent returns the computed discharge limit in mA.
func (s *EvseServer) MaximumDischargeCurrent() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.actualDischarge
}

// UserMaximumChargeCurrent returns the user's limit in mA.
func (s *EvseServer) UserMaximumChargeCurrent() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.userMaxCharge
}

// StateOfCharge returns StateOfCharge; nil while null.
func (s *EvseServer) StateOfCharge() *uint8 { return s.nullU8(evse.AttrStateOfCharge) }

// BatteryCapacity returns BatteryCapacity in mWh; nil while null.
func (s *EvseServer) BatteryCapacity() *int64 { return s.nullI64(evse.AttrBatteryCapacity) }

// SessionID returns SessionID; nil while null.
func (s *EvseServer) SessionID() *uint32 { return s.nullU32(evse.AttrSessionId) }

// NominalMainsVoltage returns the mains voltage in mV.
func (s *EvseServer) NominalMainsVoltage() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.nominalVoltage
}

// HardwareState returns the state the hardware last reported.
func (s *EvseServer) HardwareState() evse.StateEnum {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.hwState
}

// MaxHardwareChargeCurrent returns the hardware charge limit in mA.
func (s *EvseServer) MaxHardwareChargeCurrent() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.maxHwCharge
}

// MaxHardwareDischargeCurrent returns the hardware discharge limit in mA.
func (s *EvseServer) MaxHardwareDischargeCurrent() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.maxHwDischarge
}

// CableAssemblyLimit returns the cable's limit in mA.
func (s *EvseServer) CableAssemblyLimit() int64 {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return s.cableLimit
}

// IsPluggedIn is IsEvsePluggedIn (EnergyEvseDelegateImpl.cpp:1998-2003).
func (s *EvseServer) IsPluggedIn() bool {
	switch s.State() {
	case evse.StatePluggedInCharging, evse.StatePluggedInDemand, evse.StatePluggedInDischarging, evse.StatePluggedInNoDemand:
		return true
	default:
		return false
	}
}

// Targets returns the stored charging target schedules.
func (s *EvseServer) Targets() []evse.ChargingTargetScheduleStruct {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return nonNilSchedules(deepcopy.Each(s.targets))
}

// nonNilSchedules is an empty list for none.
func nonNilSchedules(in []evse.ChargingTargetScheduleStruct) []evse.ChargingTargetScheduleStruct {
	if in == nil {
		return []evse.ChargingTargetScheduleStruct{}
	}
	return in
}

// --- the attribute setters with their checks (EnergyEvseCluster.cpp:47-290)

func (s *EvseServer) setStateLocked(ctx context.Context, st evse.StateEnum) {
	if s.State() == st {
		return
	}
	_ = s.setLocked(ctx, evse.AttrState, st)
	s.notifyLocked(EvseStateChanged) // OnStateChanged
}

func (s *EvseServer) setSupplyStateLocked(ctx context.Context, st evse.SupplyStateEnum) {
	if s.SupplyState() == st {
		return
	}
	_ = s.setLocked(ctx, evse.AttrSupplyState, st)
	s.notifyLocked(EvseStateChanged) // OnSupplyStateChanged
}

func (s *EvseServer) setMinimumChargeCurrentLocked(ctx context.Context, mA int64) {
	_ = s.setLocked(ctx, evse.AttrMinimumChargeCurrent, mA)
}

// --- device-side inputs: the delegate's Hw* calls ---------------------------

// SetMaxHardwareChargeCurrent is HwSetMaxHardwareChargeCurrentLimit
// (EnergyEvseDelegateImpl.cpp:639-650): a negative limit is CONSTRAINT_ERROR.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetMaxHardwareChargeCurrent(ctx context.Context, mA int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < evseMinimumChargeCurrentLimit {
		return demConstraint("hardware charge limit %d mA", mA)
	}
	s.maxHwCharge = mA
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	return nil
}

// SetMaxHardwareDischargeCurrent is HwSetMaxHardwareDischargeCurrentLimit
// (EnergyEvseDelegateImpl.cpp:660-671).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetMaxHardwareDischargeCurrent(ctx context.Context, mA int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < evseMinimumChargeCurrentLimit {
		return demConstraint("hardware discharge limit %d mA", mA)
	}
	s.maxHwDischarge = mA
	s.computeDischargeLimitLocked(ctx)
	return nil
}

// SetNominalMainsVoltage is HwSetNominalMainsVoltage
// (EnergyEvseDelegateImpl.cpp:681-692): below 100 V is CONSTRAINT_ERROR.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetNominalMainsVoltage(ctx context.Context, mV int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mV < evseMinimumMainsVoltage {
		return demConstraint("mains voltage %d mV", mV)
	}
	s.nominalVoltage = mV
	return nil
}

// SetCircuitCapacity is HwSetCircuitCapacity (EnergyEvseDelegateImpl.cpp:703-732 at
// 043d5633). It limits both directions; until the user's limit was set,
// UserMaximumChargeCurrent starts at the first capacity reported.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetCircuitCapacity(ctx context.Context, mA int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < evseMinimumChargeCurrentLimit {
		return demConstraint("circuit capacity %d mA", mA)
	}
	_ = s.setLocked(ctx, evse.AttrCircuitCapacity, mA)
	if !s.userMaxSet && mA > 0 && s.Serves(evse.AttrUserMaximumChargeCurrent) {
		s.userMaxSet, s.userMaxCharge = true, mA
		_ = s.setLocked(ctx, evse.AttrUserMaximumChargeCurrent, mA)
	}
	s.computeDischargeLimitLocked(ctx)
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	return nil
}

// SetCableAssemblyLimit is HwSetCableAssemblyLimit
// (EnergyEvseDelegateImpl.cpp:766-779 at 043d5633): the cable limits both
// directions.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetCableAssemblyLimit(ctx context.Context, mA int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < evseMinimumChargeCurrentLimit {
		return demConstraint("cable limit %d mA", mA)
	}
	s.cableLimit = mA
	s.computeDischargeLimitLocked(ctx)
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	return nil
}

// SetUserMaximumChargeCurrent records the user's limit, as the cluster's
// setter and the delegate's change handler do (EnergyEvseCluster.cpp:136-144;
// EnergyEvseDelegateImpl.cpp:1828-1836): a negative limit is
// CONSTRAINT_ERROR, and the charge limit is recomputed.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetUserMaximumChargeCurrent(ctx context.Context, mA int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < 0 {
		return demConstraint("user maximum charge current %d mA", mA)
	}
	s.userMaxSet = true
	if s.userMaxCharge == mA {
		return nil
	}
	s.userMaxCharge = mA
	_ = s.setLocked(ctx, evse.AttrUserMaximumChargeCurrent, mA)
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	return nil
}

// SetStateOfCharge records the vehicle's state of charge; nil is null
// (EnergyEvseCluster.cpp:201-208).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetStateOfCharge(ctx context.Context, percent *uint8) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	return s.setLocked(ctx, evse.AttrStateOfCharge, ptrValue(percent))
}

// SetBatteryCapacity records the vehicle's battery capacity in mWh; nil is
// null (EnergyEvseCluster.cpp:210-217).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetBatteryCapacity(ctx context.Context, mWh *int64) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	return s.setLocked(ctx, evse.AttrBatteryCapacity, ptrValue(mWh))
}

// ChargeSchedule is the next charge the EVSE plans: NextChargeStartTime,
// NextChargeTargetTime (epoch-s), NextChargeRequiredEnergy (mWh) and
// NextChargeTargetSoC; nil is null.
type ChargeSchedule struct {
	StartTime      *uint32
	TargetTime     *uint32
	RequiredEnergy *int64
	TargetSoC      *uint8
}

// SetChargeSchedule records the next charge (EnergyEvseCluster.cpp:156-190).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetChargeSchedule(ctx context.Context, c ChargeSchedule) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	for _, v := range []struct {
		id  datatype.AttributeID
		val any
	}{
		{evse.AttrNextChargeStartTime, ptrValue(c.StartTime)},
		{evse.AttrNextChargeTargetTime, ptrValue(c.TargetTime)},
		{evse.AttrNextChargeRequiredEnergy, ptrValue(c.RequiredEnergy)},
		{evse.AttrNextChargeTargetSoC, ptrValue(c.TargetSoC)},
	} {
		if err := s.setLocked(ctx, v.id, v.val); err != nil {
			return err
		}
	}
	return nil
}

// SetHardwareState is HwSetState (EnergyEvseDelegateImpl.cpp:794-874): the
// hardware's plug and demand state drives the state machine. Only
// NotPluggedIn, PluggedInNoDemand and PluggedInDemand are inputs; any other
// is FAILURE.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetHardwareState(ctx context.Context, next evse.StateEnum) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	old := s.hwState
	switch next {
	case evse.StateNotPluggedIn:
		switch old {
		case evse.StateNotPluggedIn:
		case evse.StatePluggedInNoDemand, evse.StatePluggedInDemand:
			s.hwState = next
			s.evNotDetectedLocked(ctx)
		default:
			s.hwState = next
		}
	case evse.StatePluggedInNoDemand:
		switch old {
		case evse.StateNotPluggedIn:
			s.hwState = next
			s.evPluggedInLocked(ctx)
		case evse.StatePluggedInNoDemand:
		case evse.StatePluggedInDemand:
			s.hwState = next
			s.evNoDemandLocked(ctx)
		default:
			s.hwState = next
		}
	case evse.StatePluggedInDemand:
		switch old {
		case evse.StateNotPluggedIn:
			s.hwState = next
			s.evPluggedInLocked(ctx)
			s.evDemandLocked(ctx)
		case evse.StatePluggedInNoDemand:
			s.hwState = next
			s.evDemandLocked(ctx)
		case evse.StatePluggedInDemand:
		default:
			s.hwState = next
		}
	default:
		return demFailure("hardware state %d is not an input", next)
	}
	return nil
}

// SetFault is HwSetFault (EnergyEvseDelegateImpl.cpp:881-920 at 043d5633): the same
// fault again is FAILURE, a value outside the enum CONSTRAINT_ERROR;
// otherwise Fault is emitted with the state before it, FaultState changes,
// and the state machine enters or leaves Fault.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetFault(ctx context.Context, fault evse.FaultStateEnum) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.FaultState() == fault {
		return demFailure("FaultState is already %d", fault)
	}
	if !slices.ContainsFunc(evse.FaultStateEnumDef(s.profile).Values, func(v spec.EnumValue) bool { return v.Value == uint64(fault) }) {
		return demConstraint("FaultState %d", fault)
	}
	s.emitFaultLocked(fault)
	_ = s.setLocked(ctx, evse.AttrFaultState, fault)
	if fault == evse.FaultStateNoError {
		return s.faultClearedLocked(ctx)
	}
	s.faultRaisedLocked(ctx)
	return nil
}

// ReportRFID is HwSetRFID (EnergyEvseDelegateImpl.cpp:927-934): the Rfid
// event.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) ReportRFID(ctx context.Context, uid []byte) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	return s.emitLocked(evse.EventRfid, evse.RfidEvent{Uid: uid})
}

// SetVehicleID is HwSetVehicleID (EnergyEvseDelegateImpl.cpp:944-978): an
// unchanged id is accepted and changes nothing, one longer than 32 bytes is
// FAILURE, an empty one is null.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) SetVehicleID(ctx context.Context, id string) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if (s.vehicleID != nil && *s.vehicleID == id) || (s.vehicleID == nil && id == "") {
		return nil
	}
	if len(id) > evseMaxVehicleIDLen {
		return demFailure("vehicle id of %d bytes", len(id))
	}
	if id == "" {
		s.vehicleID = nil
		return s.setLocked(ctx, evse.AttrVehicleId, nil)
	}
	s.vehicleID = &id
	return s.setLocked(ctx, evse.AttrVehicleId, id)
}

// DiagnosticsComplete is HwDiagnosticsComplete
// (EnergyEvseDelegateImpl.cpp:1009-1024): from DisabledDiagnostics back to
// Disabled; in any other SupplyState it is FAILURE.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers, the events and the host's EvseChanged see it, and the call
// is not abortable.
func (s *EvseServer) DiagnosticsComplete(ctx context.Context) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.SupplyState() != evse.SupplyStateDisabledDiagnostics {
		return demFailure("SupplyState %d, not DisabledDiagnostics", s.SupplyState())
	}
	s.setSupplyStateLocked(ctx, evse.SupplyStateDisabled)
	s.scheduleEnabledCheckLocked(ctx) // a discharge that waits for the time
	return nil
}

// --- the state machine (EnergyEvseDelegateImpl.cpp:1036-1503 at 043d5633) ---
//
// The line numbers of this part are 043d5633's.

// transferring reports a State in which current flows.
func transferring(st evse.StateEnum) bool {
	return st == evse.StatePluggedInCharging || st == evse.StatePluggedInDischarging
}

// transferLocked is the transfer the vehicle can end: State's, or during a
// fault the one the fault paused.
func (s *EvseServer) transferLocked() (evse.StateEnum, bool) {
	st := s.State()
	if st == evse.StateFault {
		if s.stateBeforeFault == nil {
			return st, false
		}
		st = *s.stateBeforeFault
	}
	return st, transferring(st)
}

// followHardwareLocked sets State from what the hardware reports. During a
// fault State stays Fault: the sessions and their events go on, and State
// catches up when the fault clears (SetStateFromHardwareState,
// EnergyEvseDelegateImpl.cpp:1213-1232).
func (s *EvseServer) followHardwareLocked(ctx context.Context, st evse.StateEnum) {
	if s.FaultState() == evse.FaultStateNoError {
		s.setStateLocked(ctx, st)
	}
}

// evPluggedInLocked is HandleEVPluggedInEvent
// (EnergyEvseDelegateImpl.cpp:1082-1102).
func (s *EvseServer) evPluggedInLocked(ctx context.Context) {
	if st := s.State(); st != evse.StateNotPluggedIn && st != evse.StateFault {
		return
	}
	s.startSessionLocked(ctx)
	_ = s.emitLocked(evse.EventEvConnected, evse.EvConnectedEvent{SessionId: s.sessionIDLocked()})
	s.stateBeforeFault = nil // the session before's
	s.followHardwareLocked(ctx, s.hwState)
}

// evNotDetectedLocked is HandleEVNotDetectedEvent
// (EnergyEvseDelegateImpl.cpp:1104-1124).
func (s *EvseServer) evNotDetectedLocked(ctx context.Context) {
	if st, ok := s.transferLocked(); ok {
		s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonOther, st)
	}
	s.stateBeforeFault = nil
	s.stopSessionLocked(ctx)
	ev := evse.EvNotDetectedEvent{SessionId: s.sessionIDLocked(), State: s.State()}
	if d := s.nullU32(evse.AttrSessionDuration); d != nil {
		ev.SessionDuration = *d
	}
	if e := s.nullI64(evse.AttrSessionEnergyCharged); e != nil {
		ev.SessionEnergyCharged = *e
	}
	// chip always sets SessionEnergyDischarged
	// (EnergyEvseDelegateImpl.cpp:1671), from the session value it keeps
	// whether V2X is served or not.
	discharged := -s.session.dischargedAtStart
	ev.SessionEnergyDischarged = &discharged
	_ = s.emitLocked(evse.EventEvNotDetected, ev)
	s.followHardwareLocked(ctx, evse.StateNotPluggedIn)
}

// evNoDemandLocked is HandleEVNoDemandEvent
// (EnergyEvseDelegateImpl.cpp:1126-1146).
func (s *EvseServer) evNoDemandLocked(ctx context.Context) {
	if st, ok := s.transferLocked(); ok {
		s.recalculateSessionDurationLocked(ctx)
		s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonEvStopped, st)
	}
	s.stateBeforeFault = nil // a demand after this is a new transfer
	s.followHardwareLocked(ctx, evse.StatePluggedInNoDemand)
}

// evDemandLocked is HandleEVDemandEvent
// (EnergyEvseDelegateImpl.cpp:1147-1211). During a fault SupplyState is
// DisabledError, so nothing starts.
func (s *EvseServer) evDemandLocked(ctx context.Context) {
	switch s.SupplyState() {
	case evse.SupplyStateChargingEnabled:
		s.startChargingLocked(ctx)
	case evse.SupplyStateDischargingEnabled:
		s.computeDischargeLimitLocked(ctx)
		s.setStateLocked(ctx, evse.StatePluggedInDischarging)
		s.energyTransferStartedLocked(ctx)
	case evse.SupplyStateEnabled:
		s.computeDischargeLimitLocked(ctx)
		s.startChargingLocked(ctx)
	case evse.SupplyStateDisabled, evse.SupplyStateDisabledError, evse.SupplyStateDisabledDiagnostics:
		s.followHardwareLocked(ctx, evse.StatePluggedInDemand)
	}
}

// startChargingLocked begins a charging transfer.
func (s *EvseServer) startChargingLocked(ctx context.Context) {
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
	s.setStateLocked(ctx, evse.StatePluggedInCharging)
	s.energyTransferStartedLocked(ctx)
}

// checkFaultOrDiagnosticLocked is CheckFaultOrDiagnostic
// (EnergyEvseDelegateImpl.cpp:1234-1248).
func (s *EvseServer) checkFaultOrDiagnosticLocked() error {
	if s.FaultState() != evse.FaultStateNoError {
		return demFailure("EVSE is faulted (%d)", s.FaultState())
	}
	if s.SupplyState() == evse.SupplyStateDisabledDiagnostics {
		return demFailure("EVSE is in diagnostics")
	}
	return nil
}

// chargingEnabledLocked is HandleChargingEnabledEvent
// (EnergyEvseDelegateImpl.cpp:1250-1309).
func (s *EvseServer) chargingEnabledLocked(ctx context.Context) {
	switch s.SupplyState() {
	case evse.SupplyStateDisabled:
		s.setSupplyStateLocked(ctx, evse.SupplyStateChargingEnabled)
	case evse.SupplyStateDischargingEnabled:
		s.setSupplyStateLocked(ctx, evse.SupplyStateEnabled)
	default: // ChargingEnabled and Enabled stay
	}
	if s.State() == evse.StatePluggedInDemand {
		s.startChargingLocked(ctx)
	}
	s.scheduleEnabledCheckLocked(ctx)
}

// dischargingEnabledLocked is HandleDischargingEnabledEvent
// (EnergyEvseDelegateImpl.cpp:1310-1364): it changes no State, the discharge
// is DEM's to ask for.
func (s *EvseServer) dischargingEnabledLocked(ctx context.Context) {
	switch s.SupplyState() {
	case evse.SupplyStateDisabled:
		s.setSupplyStateLocked(ctx, evse.SupplyStateDischargingEnabled)
	case evse.SupplyStateChargingEnabled:
		s.setSupplyStateLocked(ctx, evse.SupplyStateEnabled)
	default: // DischargingEnabled and Enabled stay
	}
	if st := s.State(); st == evse.StatePluggedInDemand || st == evse.StatePluggedInCharging {
		s.computeDischargeLimitLocked(ctx)
	}
	s.scheduleEnabledCheckLocked(ctx)
}

// faultRaisedLocked is HandleFaultRaised
// (EnergyEvseDelegateImpl.cpp:1405-1421): the first of several faults saves
// what the clear returns to.
func (s *EvseServer) faultRaisedLocked(ctx context.Context) {
	if s.supplyBeforeFault == nil {
		s.supplyBeforeFault, s.stateBeforeFault = new(s.SupplyState()), new(s.State())
	}
	s.setStateLocked(ctx, evse.StateFault)
	s.setSupplyStateLocked(ctx, evse.SupplyStateDisabledError)
}

// faultClearedLocked is HandleFaultCleared
// (EnergyEvseDelegateImpl.cpp:1422-1503). SupplyState comes back first and a
// deadline that passed during the fault is carried out while State is still
// Fault, so that nothing starts under it. State is then the hardware's: a
// vehicle that wants current gets it when SupplyState allows it — a discharge
// only if one ran before the fault, for demand alone is not DEM's request.
// The transfer the fault paused goes on without an event; one that does not
// go on is reported stopped, one that begins started.
func (s *EvseServer) faultClearedLocked(ctx context.Context) error {
	if s.supplyBeforeFault == nil {
		return demFailure("no state recorded before the fault")
	}
	supply, before := *s.supplyBeforeFault, s.stateBeforeFault
	s.stateBeforeFault, s.supplyBeforeFault = nil, nil
	s.setSupplyStateLocked(ctx, supply)
	s.scheduleEnabledCheckLocked(ctx)

	next := s.hwState
	if next == evse.StatePluggedInDemand {
		discharging := before != nil && *before == evse.StatePluggedInDischarging
		switch supply = s.SupplyState(); {
		case discharging && (supply == evse.SupplyStateEnabled || supply == evse.SupplyStateDischargingEnabled):
			next = evse.StatePluggedInDischarging
		case supply == evse.SupplyStateEnabled || supply == evse.SupplyStateChargingEnabled:
			next = evse.StatePluggedInCharging
		}
	}
	if before != nil && transferring(*before) && next != *before {
		s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonEvseStopped, *before)
	}
	s.setStateLocked(ctx, next)
	if next == evse.StatePluggedInCharging && (before == nil || *before != next) {
		s.energyTransferStartedLocked(ctx)
	}
	return nil
}

// computeChargeLimitLocked is ComputeMaxChargeCurrentLimit
// (EnergyEvseDelegateImpl.cpp:1516-1536): the least of the hardware, circuit,
// cable, command and user limits; MaximumChargeCurrent changes, and is
// reported from origin, only when it moved, as a part of the operation's Tx
// (see mu).
func (s *EvseServer) computeChargeLimitLocked(ctx context.Context, origin contract.Origin) {
	old := s.actualCharge
	s.actualCharge = min(s.maxHwCharge, s.CircuitCapacity(), s.cableLimit, s.chargeFromCommand, s.userMaxCharge)
	if old != s.actualCharge {
		_ = s.setLockedFrom(ctx, origin, evse.AttrMaximumChargeCurrent, s.actualCharge)
		s.notifyLocked(EvseChargeCurrentChanged)
	}
}

// computeDischargeLimitLocked is ComputeMaxDischargeCurrentLimit
// (EnergyEvseDelegateImpl.cpp:1547-1566): the user limit does not take part.
func (s *EvseServer) computeDischargeLimitLocked(ctx context.Context) {
	old := s.actualDischarge
	s.actualDischarge = min(s.maxHwDischarge, s.CircuitCapacity(), s.cableLimit, s.dischargeFromCmd)
	if old != s.actualDischarge {
		_ = s.setLocked(ctx, evse.AttrMaximumDischargeCurrent, s.actualDischarge)
		s.notifyLocked(EvseDischargeCurrentChanged)
	}
}

// meterStart is the meter's reading at the start of a transfer, unknown when the meter
// panicked.
type meterStart struct {
	reading int64
	unknown bool
}

// meterLocked is the host's energy meter, 0 without a host. It is read while a change of
// state is half done: a panic of it is kept until the operation is whole (unlock), and
// the reading is not known.
func (s *EvseServer) meterLocked(ctx context.Context, discharging bool) (reading int64, known bool) {
	if s.host == nil {
		return 0, true
	}
	if p := observe.Catch(func() { reading = s.host.EvseEnergyMeter(ctx, discharging) }); p != nil {
		if s.meterPanic == nil {
			s.meterPanic = p
		}
		return 0, false
	}
	return reading, true
}

// transferDirection names the direction of a transfer in the log.
func transferDirection(discharging bool) string {
	if discharging {
		return "discharging"
	}
	return "charging"
}

// transferredLocked is what the meter moved since start, the reading at the transfer's
// start. Without one of the two readings the amount is not known, and the events' fields
// have no value for that: it counts no energy and is logged.
func (s *EvseServer) transferredLocked(ctx context.Context, discharging bool, start meterStart) int64 {
	now, known := s.meterLocked(ctx, discharging)
	if !known || start.unknown {
		logger().WarnContext(ctx, "matter.evse.transfer_unmeasured",
			slog.String("direction", transferDirection(discharging)), slog.Uint64("session_id", uint64(s.sessionIDLocked())))
		return 0
	}
	return now - start.reading
}

// meterStartLocked reads the meter at the start of a transfer.
func (s *EvseServer) meterStartLocked(ctx context.Context, discharging bool) meterStart {
	reading, known := s.meterLocked(ctx, discharging)
	return meterStart{reading: reading, unknown: !known}
}

func (s *EvseServer) sessionIDLocked() uint32 {
	if id := s.SessionID(); id != nil {
		return *id
	}
	return 0
}

// energyTransferStartedLocked is SendEnergyTransferStartedEvent
// (EnergyEvseDelegateImpl.cpp:1677-1710).
func (s *EvseServer) energyTransferStartedLocked(ctx context.Context) {
	ev := evse.EnergyTransferStartedEvent{SessionId: s.sessionIDLocked(), State: s.State(), MaximumCurrent: s.MaximumChargeCurrent()}
	s.importedAtTransfer = s.meterStartLocked(ctx, false)
	if s.HasFeature(evse.FeatureV2X) {
		s.exportedAtTransfer = s.meterStartLocked(ctx, true)
		discharge := s.actualDischarge
		ev.MaximumDischargeCurrent = &discharge
	} else {
		s.exportedAtTransfer = meterStart{}
	}
	_ = s.emitLocked(evse.EventEnergyTransferStarted, ev)
}

// energyTransferStoppedLocked is SendEnergyTransferStoppedEvent
// (EnergyEvseDelegateImpl.cpp:1716-1744 at 043d5633) for the transfer of
// State st, which during a fault is not State; EnergyDischarged is chip's
// start-minus-now.
func (s *EvseServer) energyTransferStoppedLocked(ctx context.Context, reason evse.EnergyTransferStoppedReasonEnum, st evse.StateEnum) {
	ev := evse.EnergyTransferStoppedEvent{
		SessionId: s.sessionIDLocked(), State: st, Reason: reason,
		EnergyTransferred: s.transferredLocked(ctx, false, s.importedAtTransfer),
	}
	if s.HasFeature(evse.FeatureV2X) {
		discharged := -s.transferredLocked(ctx, true, s.exportedAtTransfer)
		ev.EnergyDischarged = &discharged
	}
	_ = s.emitLocked(evse.EventEnergyTransferStopped, ev)
}

// emitFaultLocked is SendFaultEvent (EnergyEvseDelegateImpl.cpp:1746-1758):
// SessionID may be null, State is the one before the fault.
func (s *EvseServer) emitFaultLocked(fault evse.FaultStateEnum) {
	ev := evse.FaultEvent{SessionId: spec.NullOf[uint32](), State: s.State(), FaultStatePreviousState: s.FaultState(), FaultStateCurrentState: fault}
	if id := s.SessionID(); id != nil {
		ev.SessionId = spec.ValueOf(*id)
	}
	_ = s.emitLocked(evse.EventFault, ev)
}

// emitLocked raises eventID: an event outside EventList is refused now
// ([specserver.ErrNotEmitted]); any other goes through the operation's Tx and is
// emitted once the state lock is released (see mu).
func (s *EvseServer) emitLocked(eventID datatype.EventID, data any) error {
	return emitIn(s.tx, eventID, data)
}

// startSessionLocked is EvseSession::StartSession
// (EnergyEvseDelegateImpl.cpp:2012-2046), which the delegate calls with meter
// values 0 (:1091).
func (s *EvseServer) startSessionLocked(ctx context.Context) {
	start, ok := s.nowEpoch()
	if !ok { // no time, no session
		return
	}
	s.session = evseSession{startTime: start}
	next := uint32(0)
	if id := s.SessionID(); id != nil {
		next = *id + 1
	}
	_ = s.setLocked(ctx, evse.AttrSessionId, next)
	s.forceLocked(ctx, evse.AttrSessionDuration, uint32(0))
	s.forceLocked(ctx, evse.AttrSessionEnergyCharged, int64(0))
	s.forceLocked(ctx, evse.AttrSessionEnergyDischarged, int64(0))
}

// stopSessionLocked is EvseSession::StopSession
// (EnergyEvseDelegateImpl.cpp:2055-2060), called with meter values 0 (:1121).
// SessionEnergyCharged and SessionEnergyDischarged therefore read 0 for every
// session: nothing else writes them, as chip's UpdateEnergyCharged
// /Discharged are called only from StopSession (:2058-2059). The host's
// EvseEnergyMeter feeds the EnergyTransferStarted / Stopped events only
// (kept as chip's).
func (s *EvseServer) stopSessionLocked(ctx context.Context) {
	s.recalculateSessionDurationLocked(ctx)
	s.forceLocked(ctx, evse.AttrSessionEnergyCharged, -s.session.chargedAtStart)
	s.forceLocked(ctx, evse.AttrSessionEnergyDischarged, -s.session.dischargedAtStart)
}

// recalculateSessionDurationLocked is RecalculateSessionDuration
// (EnergyEvseDelegateImpl.cpp:2069-2082).
func (s *EvseServer) recalculateSessionDurationLocked(ctx context.Context) {
	now, ok := s.nowEpoch()
	if !ok { // no time, the duration stays
		return
	}
	s.forceLocked(ctx, evse.AttrSessionDuration, now-s.session.startTime)
}

// --- the enabled-until timer (EnergyEvseDelegateImpl.cpp:261-498 at 043d5633) -------

// scheduleEnabledCheckLocked is ScheduleCheckOnEnabledTimeout
// (EnergyEvseDelegateImpl.cpp:389-467 at 043d5633): a timer to the earliest
// enabled-until time of the supply state, none without one; a time already
// passed is carried out at once. The timer runs under ctx entered
// (hostcall.Enter): the arming change's host values, none of its request's.
func (s *EvseServer) scheduleEnabledCheckLocked(ctx context.Context) {
	armed := hostcall.Enter(ctx)
	s.stopEnabledTimerLocked()
	if s.successor != nil {
		return // the time is the successor's to keep
	}
	arm := func(d time.Duration) {
		s.stopEnabledTimerLocked()
		s.enabledTimer = s.clock.AfterFunc(d, observe.Contained(logger(), "matter.evse.panic", "enabled_timer", func() { s.enabledTimerExpired(armed) }))
	}
	if s.resumeDischargeLocked(ctx) {
		arm(evseNoTimeRecheck) // the supply need not be enabled
	}
	var until *uint32
	switch s.SupplyState() {
	case evse.SupplyStateChargingEnabled:
		until = s.nullU32(evse.AttrChargingEnabledUntil)
	case evse.SupplyStateDischargingEnabled:
		until = s.nullU32(evse.AttrDischargingEnabledUntil)
	case evse.SupplyStateEnabled:
		until = earliest(s.nullU32(evse.AttrChargingEnabledUntil), s.nullU32(evse.AttrDischargingEnabledUntil))
	default:
		return
	}
	if until == nil {
		return
	}
	// No time, or a host's clock that panics: check again in 30 s, so an
	// enabled supply still ends.
	arm(evseNoTimeRecheck)
	now, ok := s.nowEpoch()
	if !ok {
		return
	}
	if *until > now {
		arm(time.Duration(*until-now) * time.Second)
		return
	}
	s.stopEnabledTimerLocked()
	if s.SupplyState() != evse.SupplyStateEnabled {
		_ = s.disableLocked(ctx)
		return
	}
	s.enabledStateExpirationLocked(ctx, now)
	s.scheduleEnabledCheckLocked(ctx)
}

// evseNoTimeRecheck is kPeriodicCheckIntervalRealTimeClockNotSynced_sec,
// the wait before the enabled-until check runs again while the node has no
// time (EnergyEvseDelegateImpl.cpp:422-430 at 043d5633).
const evseNoTimeRecheck = 30 * time.Second

// earliest is GetEarliestTime (EnergyEvseDelegateImpl.cpp:261-269 at
// 043d5633).
func earliest(a, b *uint32) *uint32 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case *a < *b:
		return a
	}
	return b
}

func expired(t *uint32, now uint32) bool { return t != nil && *t <= now } // IsTimeExpired

// enabledStateExpirationLocked is HandleEnabledStateExpiration
// (EnergyEvseDelegateImpl.cpp:296-377 at 043d5633), while charging and
// discharging are enabled: both passed disables; one alone leaves the other
// enabled and ends its own transfer. A vehicle that still wants current when
// its discharge ends is charged, as any demand under ChargingEnabled.
func (s *EvseServer) enabledStateExpirationLocked(ctx context.Context, now uint32) {
	charging := expired(s.nullU32(evse.AttrChargingEnabledUntil), now)
	discharging := expired(s.nullU32(evse.AttrDischargingEnabledUntil), now)
	switch {
	case charging && discharging:
		_ = s.disableLocked(ctx)
	case charging:
		s.clearChargingLocked(ctx)
		s.setSupplyStateLocked(ctx, evse.SupplyStateDischargingEnabled)
		if s.State() == evse.StatePluggedInCharging {
			s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonEvseStopped, evse.StatePluggedInCharging)
			s.setStateLocked(ctx, s.hwState)
		}
	case discharging:
		s.clearDischargingLocked(ctx)
		s.setSupplyStateLocked(ctx, evse.SupplyStateChargingEnabled)
		if s.State() == evse.StatePluggedInDischarging {
			s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonEvseStopped, evse.StatePluggedInDischarging)
			if s.hwState == evse.StatePluggedInDemand {
				s.startChargingLocked(ctx)
			} else {
				s.setStateLocked(ctx, s.hwState)
			}
		}
	}
}

// clearChargingLocked takes back what EnableCharging set.
func (s *EvseServer) clearChargingLocked(ctx context.Context) {
	_ = s.setLocked(ctx, evse.AttrChargingEnabledUntil, uint32(0))
	s.setMinimumChargeCurrentLocked(ctx, 0)
	s.chargeFromCommand = 0
	s.keepLocked(&s.kept.Charging, evseGrant{Until: new(uint32)})
	s.computeChargeLimitLocked(ctx, contract.OriginHostSet)
}

// clearDischargingLocked takes back what EnableDischarging set.
func (s *EvseServer) clearDischargingLocked(ctx context.Context) {
	_ = s.setLocked(ctx, evse.AttrDischargingEnabledUntil, uint32(0))
	s.dischargeFromCmd, s.dischargeWaits = 0, false
	if s.Serves(evse.AttrDischargingEnabledUntil) {
		s.keepLocked(&s.kept.Discharging, evseGrant{Until: new(uint32)})
	}
	s.computeDischargeLimitLocked(ctx)
}

// enabledTimerExpired runs under ctx, the context the timer was armed
// under, without its cancellation.
func (s *EvseServer) enabledTimerExpired(ctx context.Context) {
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.enabledTimer == nil {
		// Stopped after it fired, before it got the lock (MatterClose,
		// Close): it neither checks nor arms again.
		return
	}
	s.enabledTimer = nil
	s.scheduleEnabledCheckLocked(ctx)
}

func (s *EvseServer) stopEnabledTimerLocked() {
	if s.enabledTimer != nil {
		s.enabledTimer.Stop()
		s.enabledTimer = nil
	}
}

// --- commands ---------------------------------------------------------------

// disable is HandleDisable (EnergyEvseCluster.cpp:467-471) over Disable
// (EnergyEvseDelegateImpl.cpp:45-117 at 043d5633).
func (s *EvseServer) disable(ctx context.Context, _ any) (any, error) {
	s.lock(ctx)
	defer s.unlock(ctx)
	if err := s.disableLocked(ctx); err != nil {
		return nil, err
	}
	s.decided = s.successor == nil
	return nil, nil
}

// disableLocked is Disable with HandleDisabledEvent
// (EnergyEvseDelegateImpl.cpp:1365-1396 at 043d5633). Diagnostics refuse it,
// also behind a fault, and nothing changes. A fault does not: the clear then
// returns to Disabled, and the transfer the fault paused is over.
func (s *EvseServer) disableLocked(ctx context.Context) error {
	faulted := s.FaultState() != evse.FaultStateNoError
	supply := s.SupplyState()
	if faulted && s.supplyBeforeFault != nil {
		supply = *s.supplyBeforeFault
	}
	if supply == evse.SupplyStateDisabledDiagnostics {
		return demFailure("EVSE is in diagnostics")
	}
	s.stopEnabledTimerLocked()
	s.clearChargingLocked(ctx)
	s.clearDischargingLocked(ctx)
	st, ok := s.transferLocked()
	if ok {
		s.energyTransferStoppedLocked(ctx, evse.EnergyTransferStoppedReasonEvseStopped, st)
	}
	if faulted {
		s.supplyBeforeFault, s.stateBeforeFault = new(evse.SupplyStateDisabled), nil
		return nil
	}
	s.setSupplyStateLocked(ctx, evse.SupplyStateDisabled)
	if ok {
		s.setStateLocked(ctx, s.hwState)
	}
	return nil
}

// enableCharging is HandleEnableCharging (EnergyEvseCluster.cpp:473-496 at
// 043d5633) over EnableCharging (EnergyEvseDelegateImpl.cpp:126-196 at 043d5633): a
// faulted EVSE and one in diagnostics answer FAILURE and take nothing of
// the command. EnableDischarging alike.
func (s *EvseServer) enableCharging(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[evse.EnableChargingRequest]("EnableCharging", fields)
	if err != nil {
		return nil, err
	}
	switch {
	case r.MinimumChargeCurrent < evseMinimumChargeCurrentLimit, r.MaximumChargeCurrent < evseMinimumChargeCurrentLimit:
		return nil, demConstraint("negative charge current")
	case r.MinimumChargeCurrent > r.MaximumChargeCurrent:
		return nil, demConstraint("MinimumChargeCurrent %d above MaximumChargeCurrent %d", r.MinimumChargeCurrent, r.MaximumChargeCurrent)
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	if err := s.checkFaultOrDiagnosticLocked(); err != nil {
		return nil, err
	}
	s.decided = s.successor == nil
	s.grantChargingLocked(ctx, evseGrant{Until: untilOf(r.ChargingEnabledUntil), Min: r.MinimumChargeCurrent, Max: r.MaximumChargeCurrent})
	s.chargingEnabledLocked(ctx)
	return nil, nil
}

// enableDischarging is HandleEnableDischarging over EnableDischarging
// (EnergyEvseDelegateImpl.cpp:204-254 at 043d5633).
func (s *EvseServer) enableDischarging(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[evse.EnableDischargingRequest]("EnableDischarging", fields)
	if err != nil {
		return nil, err
	}
	if r.MaximumDischargeCurrent < evseMinimumChargeCurrentLimit {
		return nil, demConstraint("negative discharge current")
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	if err := s.checkFaultOrDiagnosticLocked(); err != nil {
		return nil, err
	}
	s.decided, s.dischargeWaits = s.successor == nil, false
	s.grantDischargingLocked(ctx, evseGrant{Until: untilOf(r.DischargingEnabledUntil), Max: r.MaximumDischargeCurrent})
	s.dischargingEnabledLocked(ctx)
	return nil, nil
}

// startDiagnostics is HandleStartDiagnostics (EnergyEvseCluster.cpp:514-523)
// over StartDiagnostics (EnergyEvseDelegateImpl.cpp:506-523): only from
// Disabled.
func (s *EvseServer) startDiagnostics(ctx context.Context, _ any) (any, error) {
	s.lock(ctx)
	defer s.unlock(ctx)
	if s.SupplyState() != evse.SupplyStateDisabled {
		return nil, demFailure("SupplyState %d, not Disabled", s.SupplyState())
	}
	s.decided = s.successor == nil
	s.setSupplyStateLocked(ctx, evse.SupplyStateDisabledDiagnostics)
	return nil, nil
}

// validateTargets is ValidateTargets (EnergyEvseCluster.cpp:578-641).
func (s *EvseServer) validateTargets(schedules []evse.ChargingTargetScheduleStruct) error {
	var days uint8
	soc := s.HasFeature(evse.FeatureSoCReporting)
	for _, sch := range schedules {
		mask := uint8(sch.DayOfWeekForSequence) & evseDayOfWeekMask
		if mask == 0 {
			return demConstraint("DayOfWeekForSequence is empty")
		}
		if days&mask != 0 {
			return demConstraint("DayOfWeekForSequence 0x%02X repeats a day", mask)
		}
		days |= mask
		for _, t := range sch.ChargingTargets {
			if t.TargetTimeMinutesPastMidnight > evseMaxMinutesPastMidnight {
				return demConstraint("TargetTimeMinutesPastMidnight %d", t.TargetTimeMinutesPastMidnight)
			}
			if soc {
				if t.TargetSoC == nil {
					return spec.Errorf(contract.StatusInvalidCommand, "energy: SoCReporting without TargetSoC")
				}
				if *t.TargetSoC > evseMaxTargetSoC {
					return demConstraint("TargetSoC %d", *t.TargetSoC)
				}
			} else if t.TargetSoC != nil && *t.TargetSoC != evseMaxTargetSoC {
				return demConstraint("TargetSoC must be 100 without SoCReporting")
			}
			if t.TargetSoC == nil && t.AddedEnergy == nil {
				return demFailure("a target needs AddedEnergy or TargetSoC")
			}
			if t.AddedEnergy != nil && *t.AddedEnergy < 0 {
				return demConstraint("AddedEnergy %d", *t.AddedEnergy)
			}
		}
		if len(sch.ChargingTargets) > evseMaxTargetsPerDay {
			return spec.Errorf(contract.StatusResourceExhausted, "energy: %d targets in a day", len(sch.ChargingTargets))
		}
	}
	return nil
}

// setTargets is HandleSetTargets (EnergyEvseCluster.cpp:643-655) over
// SetTargets (EnergyEvseDelegateImpl.cpp:528-549) and the store's merge
// (EnergyEvseTargetsStore.cpp:245-389).
func (s *EvseServer) setTargets(ctx context.Context, fields any) (any, error) {
	r, err := energyRequest[evse.SetTargetsRequest]("SetTargets", fields)
	if err != nil {
		return nil, err
	}
	if err := s.validateTargets(r.ChargingTargetSchedules); err != nil {
		return nil, err
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	merged, err := mergeTargets(s.targets, r.ChargingTargetSchedules)
	if err != nil {
		return nil, err
	}
	s.planLocked(merged)
	return nil, nil
}

// mergeTargets is EvseTargetsDelegate::SetTargets
// (EnergyEvseTargetsStore.cpp:245-389). For each new schedule, every stored
// one whose days lie wholly inside the new days takes the new targets (and
// keeps its own days); any other loses the new days. A new schedule that
// replaced none is appended; an eighth is RESOURCE_EXHAUSTED (:345,
// CHIP_ERROR_NO_MEMORY → EnergyEvseDelegateImpl.cpp:537-540). As in chip, a
// new schedule that replaced a stored one is not appended for the days that
// one did not cover: with Monday stored, SetTargets Monday+Tuesday leaves
// Monday with the new targets and Tuesday stored nowhere (kept as chip's; a
// stored schedule cannot lose all its days — its days inside the new ones
// are the replaced case).
func mergeTargets(current, updates []evse.ChargingTargetScheduleStruct) ([]evse.ChargingTargetScheduleStruct, error) {
	list := nonNilSchedules(deepcopy.Each(current))
	for _, n := range updates {
		newMask := uint8(n.DayOfWeekForSequence) & evseDayOfWeekMask
		found := false
		next := make([]evse.ChargingTargetScheduleStruct, 0, len(list)+1)
		for _, c := range list {
			cur := uint8(c.DayOfWeekForSequence) & evseDayOfWeekMask
			a, b := cur&newMask, cur&^newMask
			if cur == a {
				next = append(next, evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: evse.TargetDayOfWeekBitmap(a), ChargingTargets: deepcopy.Each(n.ChargingTargets)})
				found = true
				continue
			}
			next = append(next, evse.ChargingTargetScheduleStruct{DayOfWeekForSequence: evse.TargetDayOfWeekBitmap(b), ChargingTargets: c.ChargingTargets})
		}
		if !found {
			if len(next) >= evseMaxTargetsDays {
				return nil, spec.Errorf(contract.StatusResourceExhausted, "energy: more than %d target schedules", evseMaxTargetsDays)
			}
			next = append(next, n.Clone())
		}
		list = next
	}
	return list, nil
}

// getTargets is HandleGetTargets (EnergyEvseCluster.cpp:657-667).
func (s *EvseServer) getTargets(_ context.Context, _ any) (any, error) {
	s.mu.Lock() // a read: nothing to tell
	defer s.mu.Unlock()
	return evse.GetTargetsResponse{ChargingTargetSchedules: nonNilSchedules(deepcopy.Each(s.targets))}, nil
}

// clearTargets is HandleClearTargets (EnergyEvseCluster.cpp:669-673) over
// ClearTargets (EnergyEvseDelegateImpl.cpp:579-604).
func (s *EvseServer) clearTargets(ctx context.Context, _ any) (any, error) {
	s.lock(ctx)
	defer s.unlock(ctx)
	s.planLocked(nil)
	return nil, nil
}

// MatterWriteAttribute implements [specserver.Sink]: the cluster's writes
// (WriteAttribute, EnergyEvseCluster.cpp:352-378). An unchanged value is a
// success that does nothing; UserMaximumChargeCurrent must not be negative
// (SetUserMaximumChargeCurrent, :136-144) and recomputes the charge limit
// (EnergyEvseDelegateImpl.cpp:1828-1836).
func (s *EvseServer) MatterWriteAttribute(ctx context.Context, attrID datatype.AttributeID, value any) error {
	if attrID != evse.AttrUserMaximumChargeCurrent {
		return nil
	}
	mA, ok := value.(int64)
	if !ok {
		return spec.Errorf(contract.StatusInvalidDataType, "energy: UserMaximumChargeCurrent %T", value)
	}
	s.lock(ctx)
	defer s.unlock(ctx)
	if mA < 0 {
		return demConstraint("UserMaximumChargeCurrent %d", mA)
	}
	s.userMaxSet = true
	if mA == s.userMaxCharge {
		return nil
	}
	s.userMaxCharge = mA
	// The charge limit the write moves is the write's consequence: one
	// change, from the controller's write.
	s.computeChargeLimitLocked(ctx, contract.OriginControllerWrite)
	return nil
}

// --- plumbing ---------------------------------------------------------------

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly, for every server of the new topology. A server
// [EvseServer.MatterClose] stopped comes back here — a reassembly that
// puts the same object back — and the enabled-until check runs again from
// the state: a deadline still ahead re-arms the timer, one that passed
// while the server was out disables at once. So it does for a restored state
// (evse_kept.go).
func (s *EvseServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	ctx := context.Background() // no request: the bridge's reassembly carries no context
	s.lock(ctx)
	defer s.unlock(ctx)
	s.endpoint, s.successor = endpoint, nil
	// The store is stamped before the check, which may disable at once.
	s.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
	if s.quiesced {
		s.quiesced = false
		s.scheduleEnabledCheckLocked(ctx)
	}
}

// Close stops the enabled-until timer.
func (s *EvseServer) Close() {
	s.mu.Lock() // stopping the timer changes nothing a host is told
	defer s.mu.Unlock()
	s.stopEnabledTimerLocked()
	s.quiesced, s.started = true, false
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. It stops the enabled-until
// timer — the deadline and the 30-s re-check of a node without a time —
// so the server neither disables the supply nor tells its host or emits
// an event afterwards. The server stays usable: the next EnableCharging or
// EnableDischarging arms the timer again, and so does the
// [EvseServer.SetEndpoint] of a reassembly that puts the server back. The
// store's quieter attributes drop a held report as well
// ([specserver.Server.MatterClose]).
func (s *EvseServer) MatterClose(ctx context.Context) error {
	s.Close()
	return s.srv.MatterClose(ctx)
}

// MatterStart implements [contract.Lifecycle]: the host is told of the state an
// earlier run left ([keptEvseSession.Restore]). EvseServer arms nothing ahead; the work
// MatterClose ends starts with the command or report that needs it.
func (s *EvseServer) MatterStart(ctx context.Context) error {
	ctx = hostcall.Enter(ctx)
	s.lock(ctx)
	defer s.unlock(ctx)
	s.started = true
	for _, c := range s.tellAtStart {
		s.notifyLocked(c)
	}
	s.tellAtStart = nil
	return nil
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *EvseServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.srv.SetMatterEventEmitter(emitter)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *EvseServer) MatterDataVersion() datatype.DataVersion { return s.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *EvseServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *EvseServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// OnAttributeReport implements [contract.AttributeReportNotifier]: the
// changes that go on the wire, a quieter attribute's (SessionDuration,
// SessionEnergyCharged, SessionEnergyDischarged) by its throttle. cb gets
// the change's context without its cancellation.
func (s *EvseServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeReport(cb)
}

// MatterRead resolves an attribute.
func (s *EvseServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite checks a write against the definition, then the cluster's
// rules ([EvseServer.MatterWriteAttribute]).
//
// It names the attributes the generated server's write changed.
func (s *EvseServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches the commands — to the host's handler when one
// is registered ([specserver.SelfHeld.Handle]).
func (s *EvseServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// The host methods the typed server's Host returns.
var _ evse.Host = (*EvseServer)(nil)
