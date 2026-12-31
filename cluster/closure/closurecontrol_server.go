// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

// Package closure contains the Matter ClosureControl cluster server
// (0x0104) for the Positioning + Ventilation feature profile. It is
// instantiated by the rich-model garage type and mounted onto its Matter
// endpoint projection.
//
// ClosureControl is what Matter offers for a closure whose travel has
// named stops rather than a continuous position. WindowCovering, which
// the garage projection used before, has only a lift axis: a garage
// drive's ventilation position had to be expressed as a percentage
// somewhere between open and closed, which no controller can label and
// no user can find.
//
// The cluster's identity is the generated definition (cluster/spec/
// closurecontrol, ADR 0013): ids, revision, the feature check, the
// attribute, command and event lists, the event priorities, the write
// statuses and the TargetPositionEnum values the selection allows. The
// FeatureMap is derived from what the server serves ([DerivedFeatures]),
// not taken on trust: a host selection naming a feature whose elements
// the server does not serve is refused at construction. MoveTo decodes
// through the definition; the MoveTo and Stop rules, the state and the
// events are the server's.
//
// The package also holds the ClosureDimension server (0x0105,
// [DimensionServer]) of a ClosurePanel: one movable part of a closure,
// with a continuous position, a latch, or both.
package closure

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// PositioningVentilationFeatures is the feature set a garage drive with
// a ventilation stop advertises: Positioning plus Ventilation.
//
// Ventilation carries conformance "[PS]" (matter.js
// closure-control.element.ts:29 at 2fc8945be), so it is never advertised
// alone.
const PositioningVentilationFeatures = closuredef.FeaturePositioning |
	closuredef.FeatureVentilation

// servedFeatures are the features whose elements this server serves on
// any mover.
//
// Positioning is fixed: OverallCurrentState / OverallTargetState carry a
// Position and MoveTo moves to one. Ventilation and Pedestrian add only a
// TargetPositionEnum / CurrentPositionEnum value each, ManuallyOperable
// only EngageStateChanged (served by [ControlServer.SetEngaged]),
// Protection only MainState Protected, and Instantaneous withdraws Stop,
// MovementCompleted and CountdownTime — so a host may select them for a
// drive that has them (closure-control.element.ts, conformance of every
// element). Access, which Matter 1.7 has first, only withdraws GroupedMoveTo.
// The capability features ([capabilityFeatures]) are served on
// a mover that implements their interface.
const servedFeatures = closuredef.FeaturePositioning |
	closuredef.FeatureVentilation |
	closuredef.FeaturePedestrian |
	closuredef.FeatureProtection |
	closuredef.FeatureManuallyOperable |
	closuredef.FeatureInstantaneous |
	closuredef.FeatureAccess

// capabilityFeatures are the features served on a mover that implements
// the optional interface each needs: MotionLatching (LatchControlModes,
// the Latch fields, MoveTo's Latch) a [closuredef.Latcher], Speed (the
// Speed fields, MoveTo's Speed) a [closuredef.SpeedMover], Calibration
// (Calibrate, MainState Calibrating) a [closuredef.Calibrator]. An Ahead
// of matter.js row (notes/parity/by_design.md
// BD-chip-ClosureControl-RulesInServer; [AheadFeatures]).
var capabilityFeatures = []struct {
	bit   closuredef.Feature
	name  string
	iface string
	has   func(closuredef.Mover) bool
}{
	{closuredef.FeatureMotionLatching, "MotionLatching", "closurecontrol.Latcher", func(m closuredef.Mover) bool { _, ok := m.(closuredef.Latcher); return ok }},
	{closuredef.FeatureSpeed, "Speed", "closurecontrol.SpeedMover", func(m closuredef.Mover) bool { _, ok := m.(closuredef.SpeedMover); return ok }},
	{closuredef.FeatureCalibration, "Calibration", "closurecontrol.Calibrator", func(m closuredef.Mover) bool { _, ok := m.(closuredef.Calibrator); return ok }},
}

// servable is the feature set the server serves at p on m: [servedFeatures]
// but Access where p does not have it, and each capability feature whose
// interface m implements.
func servable(p *schema.VersionProfile, m closuredef.Mover) closuredef.Feature {
	fm := servedFeatures
	if p == nil || closuredef.Definition(p).FeatureMask()&uint32(closuredef.FeatureAccess) == 0 {
		fm &^= closuredef.FeatureAccess
	}
	for _, c := range capabilityFeatures {
		if m != nil && c.has(m) {
			fm |= c.bit
		}
	}
	return fm
}

// ErrFeatures reports a ControlConfig.Features the server does not serve.
var ErrFeatures = errors.New("closure: Features names features this server does not serve")

// ControlConfig carries the handlers and initial state for a
// [ControlServer].
type ControlConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the advertised feature set (the FeatureMap). Zero
	// selects [PositioningVentilationFeatures]. Any other value must be the
	// one [DerivedFeatures] derives from it — Positioning plus a choice of
	// Ventilation, Pedestrian, Protection, ManuallyOperable, Instantaneous
	// and, from Matter 1.7 on, Access, and MotionLatching, Speed and Calibration where the
	// Mover implements their interface — or [NewControl] refuses it. The
	// conformance between them (Speed "[PS & !IS]") is the definition's.
	Features closuredef.Feature
	// Mover carries out MoveTo and Stop, and through its optional
	// interfaces the latch, the speed and Calibrate. Nil makes the
	// commands report Failure rather than accepting a command that
	// reaches nothing.
	Mover closuredef.Mover
}

// ControlServer implements
// [thingfabric.dev/go-fabric/contract.ClusterServer]
// for the Matter ClosureControl cluster (0x0104).
//
// The server holds the state a controller reads and forwards commands to
// the handlers in [ControlConfig]; the mapping between a Matter position and the
// device's own vocabulary lives in the rich-model projection, not here.
type ControlServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	// changes tells the bridge which attributes moved, so a
	// change the drive reports between commands (an arrival, an error)
	// reaches subscribers for exactly those attributes.
	changes cluster.AttributeChanges
	// held routes MatterInvoke through [specserver.InvokeHeld] — the request
	// admitted and the response checked with the server's attributes, a
	// host handler ([ControlServer.Handle]) ahead of the server's own
	// logic; events and veto are the server's.
	held   specserver.SelfHeld
	events specserver.Events
	veto   specserver.WriteVeto

	// op serialises the commands — MoveTo, Stop, Calibrate — from their
	// gate to their record, as WindowCovering's queue does, so two cannot
	// pass the MainState gate together and drive the mover at once. The
	// host's setters never take it. A command that waits gives up when its
	// request ends, so none moves the closure after that.
	op opqueue.Queue

	// mu guards currentPosition, currentLatch, currentSpeed, errorList,
	// mainState, secureState, targetPosition, targetLatch and targetSpeed.
	mu sync.RWMutex

	inst  *specserver.Elements
	mover closuredef.Mover

	// latchModes is LatchControlModes (LT, fixed), read from the
	// mover's [closuredef.Latcher] at construction.
	latchModes closuredef.LatchControlModesBitmap

	mainState closuredef.MainStateEnum
	errorList []closuredef.ClosureErrorEnum

	// currentPosition and targetPosition are nil until observed, which is
	// the null the spec asks for on a quality-X field. A drive that has
	// not reported yet must not read as FullyClosed.
	currentPosition *closuredef.CurrentPositionEnum
	targetPosition  *closuredef.TargetPositionEnum
	secureState     *bool

	// currentLatch and targetLatch are the Latch fields (LT): nil is
	// null. currentSpeed and targetSpeed are the Speed fields (SP), which
	// carry no null: Auto until the drive or a MoveTo says otherwise.
	// Each is replaced by a fresh pointer, never written through.
	currentLatch, targetLatch *bool
	currentSpeed, targetSpeed *closuredef.ThreeLevelAutoEnum

	// stateReports and currentReports count the drive's reports —
	// SetMainState and the OverallCurrentState setters. MoveTo, Calibrate
	// and Stop compare them across the mover call: a report made while
	// the mover had the command, from inside it or from another goroutine,
	// is newer than the outcome the command writes after it returned, and
	// is kept.
	stateReports, currentReports uint64

	// emitter and endpoint address the events (closurecontrol_events.go);
	// the bridge wires both at reassembly.
	emitter  contract.EventEmitter
	endpoint datatype.EndpointNumber
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (s *ControlServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *ControlServer) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// DerivedFeatures is the feature set the server advertises for cfg: what
// it serves. Zero selects [PositioningVentilationFeatures]; otherwise
// Positioning is always served and the rest is taken from cfg.Features
// as far as the server serves it on cfg.Mover (see servedFeatures and
// capabilityFeatures). It differs from a non-zero cfg.Features exactly
// when that one names a feature the server does not serve — or whose
// interface the Mover lacks — or leaves out Positioning.
func DerivedFeatures(cfg ControlConfig) closuredef.Feature {
	if cfg.Features == 0 {
		return PositioningVentilationFeatures
	}
	return closuredef.FeaturePositioning | cfg.Features&servable(cfg.Version, cfg.Mover)
}

// NewControl constructs a [ControlServer] from cfg. A cfg.Features other than
// zero and the one [DerivedFeatures] derives is refused with
// [ErrFeatures], naming each capability feature whose interface the
// Mover lacks: advertising it would list attributes, commands or events
// the server does not serve. A derived selection the definition's
// conformance refuses (Speed with Instantaneous) is refused with the
// definition's error.
func NewControl(cfg ControlConfig) (*ControlServer, error) {
	if err := versiondef.Check(cfg.Version, "closure.ControlConfig"); err != nil {
		return nil, err
	}
	fm := DerivedFeatures(cfg)
	if cfg.Features != 0 && cfg.Features != fm {
		var msg strings.Builder
		fmt.Fprintf(&msg, "0x%X, the server serves 0x%X", uint32(cfg.Features), uint32(fm))
		for _, c := range capabilityFeatures {
			if cfg.Features&c.bit != 0 && fm&c.bit == 0 {
				fmt.Fprintf(&msg, "; %s needs a Mover that implements %s", c.name, c.iface)
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrFeatures, msg.String())
	}
	// Positioning holds "O.a+" and "[PS]"; Speed "[PS & !IS]" is the one
	// conformance a served selection can break, and specserver.New refuses it.
	s := &ControlServer{
		profile: cfg.Version,
		mover:   cfg.Mover,
		// SetupRequired, not Stopped: the drive has reported nothing yet,
		// and Stopped is a claim about a device we have not heard from.
		// Mirrors matter.js closure-control.element.ts:114 at 2fc8945be
		// MainStateEnum.
		mainState: closuredef.MainStateSetupRequired,
		errorList: []closuredef.ClosureErrorEnum{},
	}
	srv, err := newHeld(closuredef.Definition(cfg.Version), specserver.Selection{Features: uint32(fm)}, specserver.LocalRead(s), s.invoke)
	if err != nil {
		return nil, fmt.Errorf("closure: %w", err)
	}
	s.inst, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	if l, ok := cfg.Mover.(closuredef.Latcher); ok && s.has(closuredef.FeatureMotionLatching) {
		s.latchModes = l.LatchControlModes()
	}
	if s.has(closuredef.FeatureSpeed) {
		cur, tgt := closuredef.ThreeLevelAutoAuto, closuredef.ThreeLevelAutoAuto
		s.currentSpeed, s.targetSpeed = &cur, &tgt
	}
	return s, nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]): the
// host's handler of cmdID replaces the server's own handling of it; nil
// hands it back.
func (s *ControlServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent emits eventID with data on the endpoint the server is mounted
// on ([specserver.Events.EmitEvent]): the call the typed Record<Event> makes.
// ctx is the host's, entered by the emit as [specserver.Events.EmitEvent]
// enters it.
func (s *ControlServer) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.WriteVeto]).
// Every ClosureControl attribute is read-only, so no write reaches it.
func (s *ControlServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}

// has reports whether the advertised FeatureMap carries feature.
func (s *ControlServer) has(feature closuredef.Feature) bool {
	return s.inst.FeatureMap()&uint32(feature) != 0
}

// MatterRead resolves the mandatory ClosureControl attributes and the two
// globals.
//
// CountdownTime (conformance "[PS & !IS]") is optional and not served;
// LatchControlModes (conformance "LT") is answered with MotionLatching.
func (s *ControlServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (value any, ok bool) {
	// FeatureMap and ClusterRevision: every cluster server answers the two
	// universal globals itself; nothing upstream fills them in. Without
	// FeatureMap a controller cannot see the Ventilation feature, which is
	// the whole reason this cluster is here.
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if attrID == closuredef.AttrLatchControlModes {
		if !s.has(closuredef.FeatureMotionLatching) {
			return nil, false
		}
		return uint8(s.latchModes), true
	}
	if !slices.Contains(controlState, attrID) {
		return nil, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.valueLocked(attrID), true
}

// controlState are the attributes the device's reports and the commands change.
var controlState = []datatype.AttributeID{
	closuredef.AttrMainState, closuredef.AttrCurrentErrorList, closuredef.AttrOverallCurrentState, closuredef.AttrOverallTargetState,
}

// valueLocked is what a read answers for attrID, one of [controlState]: a copy,
// so the caller cannot change the server's state through it. Caller holds s.mu.
func (s *ControlServer) valueLocked(attrID datatype.AttributeID) any {
	switch attrID {
	case closuredef.AttrMainState:
		return uint8(s.mainState)
	case closuredef.AttrCurrentErrorList:
		out := make([]closuredef.ClosureErrorEnum, len(s.errorList))
		copy(out, s.errorList)
		return out
	case closuredef.AttrOverallCurrentState:
		return s.currentStateLocked()
	}
	return s.targetStateLocked()
}

// report is one report of the device: change stores it, and what it moved is told
// as one change of the host, the events change returns behind it. tx is the host
// set it is a part of (internal/changetx), nil outside one.
func (s *ControlServer) report(ctx context.Context, tx *changetx.Tx, change func() []pendingEvent) {
	st := changetx.Or(tx, &s.changes).Lock(&s.mu)
	defer st.Unlock()
	before := changetx.Snapshot(controlState, s.valueLocked)
	events := change()
	st.NotifyValues(ctx, contract.OriginHostSet, changetx.Changed(before, s.valueLocked))
	if len(events) > 0 {
		st.Then(func() { s.emit(ctx, events) })
	}
}

// record stores what a command did, one change of it, told when
// [ControlServer.invoke] ends the pause.
func (s *ControlServer) record(ctx context.Context, change func()) {
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := changetx.Snapshot(controlState, s.valueLocked)
	change()
	st.NotifyValues(ctx, contract.OriginCommand, changetx.Changed(before, s.valueLocked))
}

// MatterWrite refuses every write, as the definition answers it: every
// ClosureControl attribute carries access "R V" (closure-control.element.ts),
// so a served one is UNSUPPORTED_WRITE (Core §8.7.3.2; matter.js
// AttributeWriteResponse — a plain error read as FAILURE, which TC-ACE-2.2's
// write-access checker refuses) and any other UNSUPPORTED_ATTRIBUTE. State
// changes travel through MoveTo and Stop.
func (s *ControlServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	if err := s.veto.Check(ctx, attrID, spec.Stored(closuredef.Definition(s.profile).Attribute(attrID).Type, v)); err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke handles the ClosureControl commands: MoveTo (conformance
// M), Stop (conformance "!IS") and Calibrate (conformance "CL").
//
// Stop with Instantaneous and Calibrate without Calibration report
// UnsupportedCommand rather than succeeding silently, as connectedhomeip's
// HandleStop and HandleCalibrate do (ClosureControlCluster.cpp:540, :649
// at 043d5633).
func (s *ControlServer) MatterInvoke(
	ctx context.Context, cmdID datatype.CommandID, fields any,
) (response any, err error) {
	return specserver.InvokeHeld(ctx, &s.held, cmdID, fields)
}

// invoke is the server's own MoveTo, GroupedMoveTo, Stop and Calibrate, which
// [specserver.InvokeHeld] runs when the host registered no handler with
// [ControlServer.Handle]; the commands run one at a time (op); the
// request's model check is the endpoint dispatcher's ([specserver.CheckRequest]).
//
// GroupedMoveTo, which a version that has it demands without Access, is MoveTo
// under another id, a host's handler of MoveTo included. Mirrors
// connectedhomeip
// src/app/clusters/closure-control-server/ClosureControlCluster.cpp:176-180
// (GroupedMoveTo) at 043d5633.
func (s *ControlServer) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) (response any, err error) {
	if cmdID == closuredef.CmdGroupedMoveTo {
		req, ok := specserver.RequestOf[closuredef.GroupedMoveToRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "closure: GroupedMoveTo expected closurecontrol.GroupedMoveToRequest, got %T", fields)
		}
		return specserver.InvokeHeld(ctx, &s.held, closuredef.CmdMoveTo, closuredef.MoveToRequest(req))
	}
	if err := s.op.LockContext(ctx); err != nil {
		return nil, fmt.Errorf("closure: the command waits for another one: %w", err)
	}
	resume := s.changes.PauseChanges()
	defer func() { s.op.Unlock(); resume() }() // a listener may send a command
	// [specserver.InvokeHeld] hands over an accepted command only: MoveTo,
	// Calibrate with CL, and Stop, whose "!IS" conformance withdraws it
	// with the Instantaneous feature (the instance answers that
	// UNSUPPORTED_COMMAND before this runs).
	switch cmdID {
	case closuredef.CmdMoveTo:
		err = s.invokeMoveTo(ctx, fields)
	case closuredef.CmdCalibrate:
		err = s.invokeCalibrate(ctx)
	default: // Stop
		err = s.invokeStop(ctx)
	}
	return nil, err
}

// invokeMoveTo applies a MoveTo request, as the specification text
// matter.js carries describes it (closure-control.resource.ts, MoveTo,
// cluster§5.4.8.2): a request with none of the three "O.a+" fields is
// INVALID_COMMAND; a field of a feature the server does not advertise is
// ignored rather than refused; with Positioning, an absent Position falls
// back to OverallTargetState.Position when the request carries no served
// Latch or Speed and the closure is not latched, and with that null too the
// closure stays where it is; a Position outside the advertised set is CONSTRAINT_ERROR.
// matter.js has no ClosureControl logic
// (notes/parity/by_design.md BD-chip-ClosureControl-RulesInServer):
// connectedhomeip's HandleMoveTo is the authority for the state rules — a
// closure whose MainState is not Moving, WaitingForMotion or Stopped
// answers INVALID_IN_STATE. chip's other gate, a null
// OverallCurrentState (ClosureControlCluster.cpp:565-567 at 043d5633),
// cannot fire here: this server reads OverallCurrentState as a struct
// whose fields are null until observed, never as null.
//
// With MotionLatching and Speed the request's Latch and Speed follow
// HandleMoveTo too (ClosureControlCluster.cpp:584-602, :612-625 at
// 043d5633): a Latch the LatchControlModes do not allow remotely is
// INVALID_IN_STATE, an unknown Speed CONSTRAINT_ERROR, and a Position
// change of a latched closure without Latch false INVALID_IN_STATE. The
// mover hears the request in the order a drive carries it out — unlatch,
// speed, motion, latch.
func (s *ControlServer) invokeMoveTo(ctx context.Context, fields any) error {
	req, err := moveToRequest(fields)
	if err != nil {
		return err
	}
	s.mu.RLock()
	fallback := s.targetPosition
	state := s.mainState
	latched := s.currentLatch != nil && *s.currentLatch
	stateReports, currentReports := s.stateReports, s.currentReports
	s.mu.RUnlock()
	// Latch and Speed of a feature the server does not advertise are ignored
	// (cluster§5.4.8.2; chip ClosureControlCluster.cpp:584, :597).
	latch, speed := req.Latch, req.Speed
	if !s.has(closuredef.FeatureMotionLatching) {
		latch = nil
	}
	if !s.has(closuredef.FeatureSpeed) {
		speed = nil
	}
	target := req.Position
	if target == nil && latch == nil && speed == nil && !latched {
		// The fallback to the outstanding target moves the closure, which a
		// latched closure may do only with Latch false in the request (chip
		// ClosureControlCluster.cpp:612-625); a request that carries none
		// falls back to nothing while latched.
		target = fallback
	}
	if target != nil {
		if err := s.checkPositionSupported(*target); err != nil {
			return err
		}
	}
	// Mirrors connectedhomeip
	// src/app/clusters/closure-control-server/ClosureControlCluster.cpp:584-595
	// at 043d5633: a Latch true needs RemoteLatching, a Latch false
	// RemoteUnlatching, or the request is INVALID_IN_STATE.
	if latch != nil {
		need := closuredef.LatchControlModesRemoteUnlatching
		if *latch {
			need = closuredef.LatchControlModesRemoteLatching
		}
		if s.latchModes&need == 0 {
			return spec.Errorf(contract.StatusInvalidInState, "closure: MoveTo Latch %t is not allowed remotely (LatchControlModes 0x%X)", *latch, s.latchModes)
		}
	}
	// chip ClosureControlCluster.cpp:597-602: a Speed outside
	// ThreeLevelAutoEnum is CONSTRAINT_ERROR.
	if speed != nil && !slices.ContainsFunc(closuredef.ThreeLevelAutoEnumDef(s.profile).Values, func(v spec.EnumValue) bool { return v.Value == uint64(*speed) }) {
		return spec.Errorf(contract.StatusConstraintError, "closure: MoveTo speed %d is not a ThreeLevelAutoEnum value", *speed)
	}
	// Mirrors connectedhomeip
	// src/app/clusters/closure-control-server/ClosureControlCluster.cpp:604-610
	// at 043d5633: in any MainState other than Moving, WaitingForMotion or
	// Stopped MoveTo is INVALID_IN_STATE, after the field checks and
	// before the delegate — so an Error, SetupRequired, Protected,
	// Disengaged or Calibrating state the host set is not overwritten
	// with Moving. One the host reports while the mover has the command
	// is kept by the report counters below.
	switch state {
	case closuredef.MainStateMoving, closuredef.MainStateWaitingForMotion, closuredef.MainStateStopped:
	default:
		return spec.Errorf(contract.StatusInvalidInState, "closure: MoveTo in MainState %d", state)
	}
	// Mirrors connectedhomeip ClosureControlCluster.cpp:612-625 at
	// 043d5633: a Position change of a latched closure needs Latch false
	// in the same request.
	if latched && req.Position != nil && s.has(closuredef.FeatureMotionLatching) && (latch == nil || *latch) {
		return spec.Errorf(contract.StatusInvalidInState, "closure: MoveTo Position while latched needs Latch false")
	}
	if target == nil && latch == nil && speed == nil {
		return nil
	}
	if s.mover == nil {
		return errors.New("closure: MoveTo has no mover")
	}
	if err := s.drive(ctx, target, latch, speed); err != nil {
		// Deliberately no state change: recording a target the device
		// refused would leave the controller reading a move that never
		// happened.
		return fmt.Errorf("closure: MoveTo: %w", err)
	}
	s.recordMove(ctx, target, latch, speed, stateReports, currentReports)
	return nil
}

// recordMove writes the outcome of a MoveTo the mover accepted. It is
// written after the mover returned, as chip writes it after the delegate
// (ClosureControlCluster.cpp:628-642 at 043d5633). chip's handler holds
// the stack lock, so no report interleaves with it; here the drive may
// report while the mover has the command, and that report is newer than
// this write: a MainState it reported stays (stateReports moved), and a
// target the position or latch it reported already fulfils is not left
// outstanding (currentReports moved; the arrival rule of setCurrent).
func (s *ControlServer) recordMove(ctx context.Context, target *closuredef.TargetPositionEnum, latch *bool, speed *closuredef.ThreeLevelAutoEnum, stateReports, currentReports uint64) {
	s.record(ctx, func() {
		if target != nil {
			t := *target
			s.targetPosition = &t
		}
		if latch != nil {
			s.targetLatch = copyOf(latch)
		}
		if speed != nil {
			s.targetSpeed = copyOf(speed)
		}
		if s.currentReports != currentReports {
			s.clearFulfilledTargetsLocked(true, true)
		}
		if s.stateReports == stateReports {
			s.mainState = closuredef.MainStateMoving
		}
	})
}

// drive hands a checked MoveTo to the mover in the order a drive carries
// it out: an unlatch before the motion, the speed, the motion, a latch
// after it (connectedhomeip's closure-app orders a panel's actions so,
// examples/closure-app/linux/ClosureManager.cpp HandlePanelUnlatchAction,
// HandlePanelSetTargetAction at 043d5633). The capability interfaces are
// present: the advertised features required them at construction.
func (s *ControlServer) drive(ctx context.Context, target *closuredef.TargetPositionEnum, latch *bool, speed *closuredef.ThreeLevelAutoEnum) error {
	latcher, _ := s.mover.(closuredef.Latcher)
	if latch != nil && !*latch {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error { return latcher.Latch(ctx, false) }); err != nil {
			return err
		}
	}
	if speeder, ok := s.mover.(closuredef.SpeedMover); ok && speed != nil {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error { return speeder.SetSpeed(ctx, *speed) }); err != nil {
			return err
		}
	}
	if target != nil {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error { return s.mover.MoveTo(ctx, *target) }); err != nil {
			return err
		}
	}
	if latch != nil && *latch {
		return s.changes.CallPort(ctx, func(ctx context.Context) error { return latcher.Latch(ctx, true) })
	}
	return nil
}

// invokeCalibrate starts a calibration, as connectedhomeip's
// HandleCalibrate does (ClosureControlCluster.cpp:647-670 at 043d5633):
// without Calibration UnsupportedCommand; already Calibrating SUCCESS
// without another call; in any MainState other than Stopped and
// SetupRequired INVALID_IN_STATE; otherwise the mover's
// [closuredef.Calibrator] starts it and, on its success, MainState is
// Calibrating unless the drive reported a MainState while the calibrator
// had the command (that report stands) — the drive reports Stopped when
// it is done. matter.js has
// no Calibrate logic (ClosureControlServer.ts:17, the empty subclass).
//
// Without the Calibration feature the instance does not accept Calibrate
// ("CL"), and [specserver.InvokeHeld] answers UNSUPPORTED_COMMAND before this
// runs.
func (s *ControlServer) invokeCalibrate(ctx context.Context) error {
	s.mu.RLock()
	state, stateReports := s.mainState, s.stateReports
	s.mu.RUnlock()
	switch state {
	case closuredef.MainStateCalibrating:
		return nil
	case closuredef.MainStateStopped, closuredef.MainStateSetupRequired:
	default:
		return spec.Errorf(contract.StatusInvalidInState, "closure: Calibrate in MainState %d", state)
	}
	calibrator, ok := s.mover.(closuredef.Calibrator)
	if !ok {
		return errors.New("closure: Calibrate has no calibrator")
	}
	if err := s.changes.CallPort(ctx, calibrator.Calibrate); err != nil {
		return fmt.Errorf("closure: Calibrate: %w", err)
	}
	// chip sets Calibrating after the delegate (HandleCalibrate,
	// ClosureControlCluster.cpp:662-667) under its stack lock; a MainState
	// the drive reported while the calibrator had the command (Stopped from a
	// calibration already done, Error) is newer and stays.
	s.record(ctx, func() {
		if s.stateReports == stateReports {
			s.mainState = closuredef.MainStateCalibrating
		}
	})
	return nil
}

// copyOf is a copy of *p, nil for nil: a value read out of the server, or
// handed into it, does not alias its state.
func copyOf[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// invokeStop halts motion (cluster§5.4.8.1): only a closure that is
// Moving, WaitingForMotion or Calibrating stops and becomes Stopped —
// unless the drive reported a MainState while the mover had the Stop,
// which stays; in any other state the command changes nothing. SUCCESS either way. A
// mover that is also a [closuredef.StopObserver] hears of the ignored
// Stop (StopIgnored), and its error answers FAILURE; the state stays as
// it is. matter.js has no Stop logic to mirror here: a case-insensitive
// grep for "stop" in packages/node/src/behaviors/closure-control/
// ClosureControlServer.ts at the pin (2fc8945be) finds nothing.
func (s *ControlServer) invokeStop(ctx context.Context) error {
	s.mu.RLock()
	state, stateReports := s.mainState, s.stateReports
	s.mu.RUnlock()
	switch state {
	case closuredef.MainStateMoving, closuredef.MainStateWaitingForMotion, closuredef.MainStateCalibrating:
	default:
		if o, ok := s.mover.(closuredef.StopObserver); ok {
			if err := s.changes.CallPort(ctx, o.StopIgnored); err != nil {
				return fmt.Errorf("closure: Stop: %w", err)
			}
		}
		return nil
	}
	if s.mover == nil {
		return errors.New("closure: Stop has no mover")
	}
	if err := s.changes.CallPort(ctx, s.mover.Stop); err != nil {
		return fmt.Errorf("closure: Stop: %w", err)
	}
	s.record(ctx, func() {
		// MainState only: OverallTargetState keeps the target, as
		// connectedhomeip's HandleStop touches MainState alone
		// (ClosureControlCluster.cpp:536-556 at 043d5633). A MainState the
		// drive reported while the mover had the Stop (Error, Disengaged) is
		// newer and stays, as for MoveTo and Calibrate (stateReports).
		if s.stateReports == stateReports {
			s.mainState = closuredef.MainStateStopped
		}
	})
	return nil
}

// checkPositionSupported rejects a target the advertised feature set does
// not carry, by the TargetPositionEnum conformance of the definition:
// MoveToPedestrianPosition is PD, MoveToVentilationPosition VT, the other
// three M (closure-control.element.ts, TargetPositionEnum). Accepting one
// whose feature is not advertised would move the drive somewhere the
// controller was never told about.
func (s *ControlServer) checkPositionSupported(p closuredef.TargetPositionEnum) error {
	if !slices.ContainsFunc(closuredef.TargetPositionEnumDef(s.profile).Values, func(v spec.EnumValue) bool { return v.Value == uint64(p) }) {
		return spec.Errorf(contract.StatusConstraintError, "closure: MoveTo position %d is not a TargetPositionEnum value", p)
	}
	if !s.inst.EnumSupported(closuredef.TargetPositionEnumDef(s.profile), uint64(p)) {
		return spec.Errorf(contract.StatusConstraintError, "closure: MoveTo position %d needs a feature this server does not advertise", p)
	}
	return nil
}

// moveToRequest reads the MoveTo request: the generated
// [closuredef.MoveToRequest], by value or by pointer
// ([specserver.RequestOf]) — what the bridge's definition decoder hands
// over (a field of the wrong TLV type already answered INVALID_COMMAND
// there, as matter.js's request schema answers it) and what an in-process
// caller builds. Any other payload, and a request carrying none of its
// three "O.a+" fields (closure-control.element.ts:79-81), is
// INVALID_COMMAND.
func moveToRequest(fields any) (closuredef.MoveToRequest, error) {
	req, ok := specserver.RequestOf[closuredef.MoveToRequest](fields)
	if !ok {
		return closuredef.MoveToRequest{}, spec.Errorf(contract.StatusInvalidCommand, "closure: MoveTo expected closurecontrol.MoveToRequest, got %T", fields)
	}
	if req.Position == nil && req.Latch == nil && req.Speed == nil {
		return closuredef.MoveToRequest{}, spec.Errorf(contract.StatusInvalidCommand, "closure: MoveTo carries none of Position, Latch and Speed")
	}
	return req, nil
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns the ClosureControl cluster ID (0x0104).
func (s *ControlServer) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = closuredef.ClusterID
	return d
}

// FeatureMap reports the advertised (derived) feature set.
func (s *ControlServer) FeatureMap() uint32 { return s.inst.FeatureMap() }

// SetCurrentPosition records a position the device reported.
//
// pos nil means the drive is somewhere between its named stops, mid travel
// most often: Position has a null for that, so the server guesses no nearest
// stop.
//
// A change of SecureState — true exactly at FullyClosed, and latched
// where the closure advertises MotionLatching — emits SecureStateChanged.
// A position the definition refuses for the selection — outside
// CurrentPositionEnum, or OpenedForPedestrian without Pedestrian and
// OpenedForVentilation without Ventilation — changes nothing and is
// [specserver.ErrInvalidValue]: the check of OverallCurrentState through
// [closuredef.Wrap]'s Set.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *ControlServer) SetCurrentPosition(ctx context.Context, pos *closuredef.CurrentPositionEnum) error {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	st := s.currentStateLocked()
	s.mu.Unlock()
	st.Position = nullablePtr(pos)
	if _, err := s.inst.CheckSet(closuredef.AttrOverallCurrentState, *st, nil); err != nil {
		return fmt.Errorf("closure: CurrentPosition: %w", err)
	}
	s.setCurrent(ctx, nil, currentReport{position: pos, setPosition: true})
	return nil
}

// SetCurrentLatch records the latch the device reported (MotionLatching):
// nil is unknown, the null of the quality-X field. Reaching the latch a
// MoveTo asked for clears OverallTargetState's Latch, as an arrival
// clears its Position; SecureState follows ([ControlServer.SetCurrentPosition]).
// Without MotionLatching it changes nothing and is
// [specserver.ErrNotServed].
//
// ctx is the host's, entered as [ControlServer.SetCurrentPosition] enters it.
func (s *ControlServer) SetCurrentLatch(ctx context.Context, latch *bool) error {
	ctx = hostcall.Enter(ctx)
	if !s.has(closuredef.FeatureMotionLatching) {
		return fmt.Errorf("%w: closure: Latch without MotionLatching", specserver.ErrNotServed)
	}
	s.setCurrent(ctx, nil, currentReport{latch: latch, setLatch: true})
	return nil
}

// SetCurrentSpeed records the speed the device reported (Speed). Without
// Speed ([specserver.ErrNotServed]), or with a value outside the enum
// ([specserver.ErrInvalidValue]), it changes nothing (chip refuses an
// unknown speed, ClosureControlCluster.cpp:362-364 at 043d5633).
//
// ctx is the host's, entered as [ControlServer.SetCurrentPosition] enters it.
func (s *ControlServer) SetCurrentSpeed(ctx context.Context, speed closuredef.ThreeLevelAutoEnum) error {
	ctx = hostcall.Enter(ctx)
	if !s.has(closuredef.FeatureSpeed) {
		return fmt.Errorf("%w: closure: Speed without the Speed feature", specserver.ErrNotServed)
	}
	if speed > closuredef.ThreeLevelAutoHigh {
		return fmt.Errorf("%w: closure: Speed %d", specserver.ErrInvalidValue, speed)
	}
	s.setCurrent(ctx, nil, currentReport{speed: &speed})
	return nil
}

// currentReport is one report of OverallCurrentState's fields; a field
// whose set flag (or pointer, for speed) is unset stays as it is.
type currentReport struct {
	position              *closuredef.CurrentPositionEnum
	setPosition, setLatch bool
	latch                 *bool
	speed                 *closuredef.ThreeLevelAutoEnum
}

// setCurrent applies r, derives SecureState and clears what an arrival
// fulfils in OverallTargetState; tx is the host set it is a part of
// (internal/changetx), nil outside one.
func (s *ControlServer) setCurrent(ctx context.Context, tx *changetx.Tx, r currentReport) {
	s.report(ctx, tx, func() (events []pendingEvent) {
		s.currentReports++
		prevSecure := s.secureState
		if r.setPosition {
			s.currentPosition = r.position
		}
		if r.setLatch {
			s.currentLatch = copyOf(r.latch)
		}
		if r.speed != nil {
			s.currentSpeed = copyOf(r.speed)
		}
		s.secureState = s.secureLocked()
		if s.secureState != nil && (prevSecure == nil || *prevSecure != *s.secureState) {
			events = []pendingEvent{{
				closuredef.EventSecureStateChanged,
				closuredef.SecureStateChangedEvent{SecureValue: *s.secureState},
				s.inst.EventPriority(closuredef.EventSecureStateChanged),
			}}
		}
		// A null Position means the drive's position is unknown (matter.js
		// closure-control.resource.ts:429-439). Whether it is MOVING is a different question
		// and a different attribute, answered by the model from the drive's
		// own motion signal and delivered through [ControlServer.SetMainState]
		// — reading it off the position made a stuck or unreferenced door
		// report as perpetually in motion.
		//
		// The drive arrived at the target, so nothing is outstanding; a
		// position on the way (PartiallyOpened while moving to FullyOpen) keeps
		// it. The latch alike.
		s.clearFulfilledTargetsLocked(r.setPosition, r.setLatch)
		return events
	})
}

// clearFulfilledTargetsLocked clears the position target the current
// position has reached (position) and the latch target the current latch
// equals (latch). Caller holds s.mu.
func (s *ControlServer) clearFulfilledTargetsLocked(position, latch bool) {
	if p := s.currentPosition; position && p != nil && s.targetPosition != nil && reachedTarget(*p, *s.targetPosition) {
		s.targetPosition = nil
	}
	if l := s.currentLatch; latch && l != nil && s.targetLatch != nil && *l == *s.targetLatch {
		s.targetLatch = nil
	}
}

// currentStateLocked is OverallCurrentState as MatterRead answers it: a
// fresh struct per read whose fields copy the state, so a reader cannot
// reach the server's state through it. The bridge compares two readings
// by value, not by the struct's address. Caller holds s.mu.
func (s *ControlServer) currentStateLocked() *closuredef.OverallCurrentStateStruct {
	// Position is always present (the server always serves Positioning),
	// null while unobserved; SecureState is mandatory and nullable; Latch
	// is present with MotionLatching, null while unknown; Speed is
	// present when set, which a server advertising Speed always does.
	return &closuredef.OverallCurrentStateStruct{
		Position:    nullablePtr(s.currentPosition),
		SecureState: nullableOf(s.secureState),
		Latch:       s.latchField(s.currentLatch),
		Speed:       copyOf(s.currentSpeed),
	}
}

// targetStateLocked is OverallTargetState as MatterRead answers it, built
// like [ControlServer.currentStateLocked]. Caller holds s.mu.
func (s *ControlServer) targetStateLocked() *closuredef.OverallTargetStateStruct {
	return &closuredef.OverallTargetStateStruct{
		Position: nullablePtr(s.targetPosition),
		Latch:    s.latchField(s.targetLatch),
		Speed:    copyOf(s.targetSpeed),
	}
}

// latchField is the Latch field of a state struct: absent without
// MotionLatching (conformance LT), null for an unknown latch.
func (s *ControlServer) latchField(latch *bool) *spec.Nullable[bool] {
	if !s.has(closuredef.FeatureMotionLatching) {
		return nil
	}
	return nullablePtr(latch)
}

// nullableOf is v as a nullable field: null for nil.
func nullableOf[T any](v *T) spec.Nullable[T] {
	if v == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*v)
}

// nullablePtr is v as a present nullable field: null for nil.
func nullablePtr[T any](v *T) *spec.Nullable[T] {
	n := nullableOf(v)
	return &n
}

// secureLocked derives SecureState (matter.js closure-control.element.ts:136-139
// at 2fc8945be) by the rules of closure-control.resource.ts:483-501 (Position
// FullyClosed with Positioning, :488-489; Latch true with MotionLatching,
// :491; true, false and null, :495-501):
// unknown while the position is, false away from FullyClosed, and at
// FullyClosed true — where the closure advertises MotionLatching, only
// latched, unknown with an unknown latch. connectedhomeip refuses a true
// SecureState otherwise (ClosureControlCluster.cpp:369-391 at 043d5633).
func (s *ControlServer) secureLocked() *bool {
	if s.currentPosition == nil {
		return nil
	}
	secure := *s.currentPosition == closuredef.CurrentPositionFullyClosed
	if secure && s.has(closuredef.FeatureMotionLatching) {
		if s.currentLatch == nil {
			return nil
		}
		secure = *s.currentLatch
	}
	return &secure
}

// reachedTarget reports whether a CurrentPositionEnum is the position a
// TargetPositionEnum moves to (closure-control.element.ts CurrentPositionEnum
// and TargetPositionEnum at 2fc8945be).
func reachedTarget(pos closuredef.CurrentPositionEnum, target closuredef.TargetPositionEnum) bool {
	switch target {
	case closuredef.TargetPositionMoveToFullyClosed:
		return pos == closuredef.CurrentPositionFullyClosed
	case closuredef.TargetPositionMoveToFullyOpen:
		return pos == closuredef.CurrentPositionFullyOpened
	case closuredef.TargetPositionMoveToPedestrianPosition:
		return pos == closuredef.CurrentPositionOpenedForPedestrian
	case closuredef.TargetPositionMoveToVentilationPosition:
		return pos == closuredef.CurrentPositionOpenedForVentilation
	case closuredef.TargetPositionMoveToSignaturePosition:
		return pos == closuredef.CurrentPositionOpenedAtSignature
	}
	return false
}

// reportMainStateLocked is every host report of MainState — SetMainState,
// ReportError and SetEngaged: it stores the state and counts the report,
// so a MoveTo or Calibrate the mover holds keeps it rather than
// overwriting it with Moving or Calibrating. The caller holds s.mu.
func (s *ControlServer) reportMainStateLocked(state closuredef.MainStateEnum) {
	s.mainState = state
	s.stateReports++
}

// SetMainState overrides the operational state. A motion that ends —
// Moving to Stopped — emits MovementCompleted (conformance !IS). A state
// the definition refuses for the selection — outside MainStateEnum, or
// Calibrating, Protected or Disengaged without Calibration, Protection or
// ManuallyOperable — changes nothing and is [specserver.ErrInvalidValue],
// as [closuredef.Wrap]'s Set refuses it.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *ControlServer) SetMainState(ctx context.Context, state closuredef.MainStateEnum) error {
	ctx = hostcall.Enter(ctx)
	if _, err := s.inst.CheckSet(closuredef.AttrMainState, uint8(state), nil); err != nil {
		return fmt.Errorf("closure: MainState %d: %w", state, err)
	}
	s.setMainState(ctx, nil, state)
	return nil
}

// setMainState is [ControlServer.SetMainState] as a part of the host set
// tx collects (internal/changetx); nil outside one.
func (s *ControlServer) setMainState(ctx context.Context, tx *changetx.Tx, state closuredef.MainStateEnum) {
	s.report(ctx, tx, func() []pendingEvent {
		prev := s.mainState
		s.reportMainStateLocked(state)
		if prev != closuredef.MainStateMoving || state != closuredef.MainStateStopped || !s.inst.Emits(closuredef.EventMovementCompleted) {
			return nil
		}
		return []pendingEvent{{closuredef.EventMovementCompleted, closuredef.MovementCompletedEvent{}, s.inst.EventPriority(closuredef.EventMovementCompleted)}}
	})
}

// SetErrorList replaces CurrentErrorList. A list past the spec's
// "max 10[all]" constraint, or with an error the definition refuses, is
// not cut down: it changes nothing and is the error
// ([specserver.ErrInvalidValue]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *ControlServer) SetErrorList(ctx context.Context, list []closuredef.ClosureErrorEnum) error {
	ctx = hostcall.Enter(ctx)
	if err := s.checkErrorList(list); err != nil {
		return err
	}
	s.setErrorList(ctx, nil, list)
	return nil
}

// checkErrorList is the check of a CurrentErrorList the host reports:
// within "max 10[all]" and accepted by the definition.
func (s *ControlServer) checkErrorList(list []closuredef.ClosureErrorEnum) error {
	if limit := s.inst.Definition().Attribute(closuredef.AttrCurrentErrorList).Constraint.Max; limit.IsInt() && int64(len(list)) > limit.Int {
		return fmt.Errorf("%w: closure: CurrentErrorList of %d errors, max %d", specserver.ErrInvalidValue, len(list), limit.Int)
	}
	if _, err := s.inst.CheckSet(closuredef.AttrCurrentErrorList, list, nil); err != nil {
		return fmt.Errorf("closure: CurrentErrorList: %w", err)
	}
	return nil
}

// setErrorList is [ControlServer.SetErrorList] as a part of the host set
// tx collects (internal/changetx); nil outside one. The caller checked
// list.
func (s *ControlServer) setErrorList(ctx context.Context, tx *changetx.Tx, list []closuredef.ClosureErrorEnum) {
	s.report(ctx, tx, func() []pendingEvent {
		s.errorList = slices.Clone(list)
		return nil
	})
}
