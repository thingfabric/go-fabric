// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package cover contains the Matter WindowCovering cluster server (0x0102)
// for the position-aware lift and tilt feature profiles.
//
// The server holds its own state. Without a host port it answers every
// command without forwarding it anywhere; with [Config.MoveStep] it
// simulates the lift's travel the way matter.js's CHIP test node does —
// the reference daemon (examples/reference-bridge) mounts it that way, to
// put the surface in front of chip-tool. A host that drives a device sets
// [Config.Mover]: each command's target reaches the host, and the device's
// position and movement come back through
// [WindowCoveringServer.SetCurrentPosition] and
// [WindowCoveringServer.SetOperationalStatus].
//
// The cluster's identity is the generated definition (cluster/spec/
// windowcovering, ADR 0013): ids, revision, the attribute and command
// lists, the write statuses and checks and the privileges. The FeatureMap
// names the axes the server serves — Lift, Tilt or both, each with or
// without its position-aware feature ([ServedFeatures], Lift with
// PositionAwareLift, is the default) — and is not taken on trust: a
// FeatureMap with AbsolutePosition, or a position-aware feature without
// its axis, is refused at construction. An axis without its
// position-aware feature has no position: UpOrOpen and DownOrClose set
// its movement in OperationalStatus, StopMotion stops it, as matter.js's
// WindowCoveringServer does (WindowCoveringServer.ts:123-132, :412-446,
// :487-504, :518-560 at 2fc8945be). GoToLiftPercentage and GoToTiltPercentage decode through
// the definition; the position arithmetic and the travel are the server's.
package cover

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ServedFeatures is the default feature set the server serves: Lift and
// PositionAwareLift (0x05). Its attributes are exactly those the
// selection makes mandatory — TargetPositionLiftPercent100ths and
// CurrentPositionLiftPercent100ths are "LF & PA_LF" — plus the optional
// CurrentPositionLiftPercentage ("[LF & PA_LF]") and SafetyStatus ("O").
// Lift without PositionAwareLift disallows the two position attributes;
// the server serves that selection too ([Config.Features]), without
// them.
const ServedFeatures = wcdef.FeatureLift | wcdef.FeaturePositionAwareLift

// ServedTiltFeatures is the tilt-only feature set: Tilt and
// PositionAwareTilt (0x12), with TargetPositionTiltPercent100ths and
// CurrentPositionTiltPercent100ths ("TL & PA_TL"), the optional
// CurrentPositionTiltPercentage and GoToTiltPercentage.
const ServedTiltFeatures = wcdef.FeatureTilt | wcdef.FeaturePositionAwareTilt

// ServedLiftTiltFeatures serves both axes (0x17): a lift+tilt blind
// (Type TiltBlindLift, 8).
const ServedLiftTiltFeatures = ServedFeatures | ServedTiltFeatures

// ErrFeatures reports a Config.Features the server does not serve:
// one without Lift or Tilt, with AbsolutePosition, or with a
// position-aware feature without its axis.
var ErrFeatures = errors.New("cover: Features names features this server does not serve")

// servableFeatures are the features the server serves.
const servableFeatures = uint32(wcdef.FeatureLift | wcdef.FeatureTilt | wcdef.FeaturePositionAwareLift | wcdef.FeaturePositionAwareTilt)

// ErrMoverWithMoveStep reports a [Config] that sets both a Mover and a
// MoveStep: the device moves, the server does not simulate it.
var ErrMoverWithMoveStep = errors.New("cover: Config.Mover and Config.MoveStep exclude each other")

// ErrEnumValue reports a Config.Type or Config.EndProductType the
// FeatureMap's conformance disallows: a shutter (Shutter, SwingingShutter:
// "LF & !TL | !LF & TL") that lifts and tilts, a roller shade ("LF & !TL")
// on a covering that tilts too.
var ErrEnumValue = errors.New("cover: Type or EndProductType not allowed under the FeatureMap")

// Mover is the optional host port: the device that moves. It is the Go
// form of a matter.js host overriding handleMovement / handleStopMovement
// (packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:338,
// :487 at matter.js 2fc8945be; "do not invoke super.handleMovement()",
// :328): the server validates the command, infers the target (UpOrOpen
// open, DownOrClose closed — on every served axis, :521-535, :545-559 —
// GoToLiftPercentage / GoToTiltPercentage the percentage on its axis,
// :576-592, :598-614), stores the target attributes and calls the Mover —
// one call per command, both axes in it where matter.js triggers two
// movements — instead of moving the covering itself.
//
// An error refuses the command and restores the previous target: an error
// that carries an IM status ([im.StatusCodeError]) answers with it, any other
// answers FAILURE — the rule thermo.Sink follows too. The Mover runs inside
// the command: the command's answer waits for it, so it returns once the
// device accepted the target, not once it arrived (matter.js runs
// handleMovement as a worker and answers first,
// WindowCoveringServer.ts:378-392). The device's position and movement come
// back through [WindowCoveringServer.SetCurrentPosition] and
// [WindowCoveringServer.SetOperationalStatus], which may be called from
// inside the Mover: with the context the Mover was given what they set is told
// with the command, with any other one while the Mover runs. Debouncing is the
// host's.
type Mover interface {
	// GoTo moves to the targets, in percent100ths (0 open, 10000 closed).
	// lift is the lift target and tilt the tilt target; nil leaves that
	// axis untouched. An axis the server does not serve is always nil;
	// UpOrOpen and DownOrClose carry every served axis, GoToLiftPercentage
	// only lift, GoToTiltPercentage only tilt. An axis without its
	// position-aware feature has no target: UpOrOpen gives it 0 and
	// DownOrClose 10000 as the direction to move, and the server stores
	// none.
	GoTo(ctx context.Context, lift, tilt *uint16) error
	// Stop stops every movement (StopMotion, matter.js handleStopMovement
	// WindowCoveringServer.ts:487-504). The server has set each served target
	// to its current position.
	Stop(ctx context.Context) error
}

// servedOptional returns the optional attributes the server serves under
// features: the deprecated percentage of each served axis and SafetyStatus.
func servedOptional(features uint32) []datatype.AttributeID {
	out := []datatype.AttributeID{wcdef.AttrSafetyStatus}
	// "[LF & PA_LF]" and "[TL & PA_TL]": the deprecated percentage of a
	// position-aware axis.
	if features&uint32(wcdef.FeatureLift|wcdef.FeaturePositionAwareLift) == uint32(wcdef.FeatureLift|wcdef.FeaturePositionAwareLift) {
		out = append(out, wcdef.AttrCurrentPositionLiftPercentage)
	}
	if features&uint32(wcdef.FeatureTilt|wcdef.FeaturePositionAwareTilt) == uint32(wcdef.FeatureTilt|wcdef.FeaturePositionAwareTilt) {
		out = append(out, wcdef.AttrCurrentPositionTiltPercentage)
	}
	return out
}

// servedOptionalCommands are the optional commands the server accepts:
// GoToLiftPercentage on a Lift axis without position awareness ("LF &
// PA_LF, [LF]") and GoToTiltPercentage likewise, which matter.js's
// WindowCoveringServer implements for every axis, so its ValidatedElements
// lists them as supported (WindowCoveringServer.ts:576-618 at 2fc8945be).
func servedOptionalCommands(features uint32) []datatype.CommandID {
	var out []datatype.CommandID
	if features&uint32(wcdef.FeatureLift) != 0 && features&uint32(wcdef.FeaturePositionAwareLift) == 0 {
		out = append(out, wcdef.CmdGoToLiftPercentage)
	}
	if features&uint32(wcdef.FeatureTilt) != 0 && features&uint32(wcdef.FeaturePositionAwareTilt) == 0 {
		out = append(out, wcdef.CmdGoToTiltPercentage)
	}
	return out
}

// openOrClose is a GoTo percentage on an axis without position
// awareness: 0 is UpOrOpen, any other value DownOrClose, each moving every
// served axis as those commands do. Mirrors matter.js
// packages/node/src/behaviors/window-covering/WindowCoveringServer.ts:586-590,
// :608-612 at 2fc8945be.
func openOrClose(pct uint16, both func(uint16) command) command {
	if pct == 0 {
		return both(0)
	}
	return both(10000)
}

// Config carries the initial state and type-specific attributes for a
// [WindowCoveringServer].
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Type is the Matter WindowCovering Type attribute value (enum8).
	Type uint8
	// EndProductType is the Matter WindowCovering EndProductType
	// attribute value (enum8).
	EndProductType uint8
	// Features is the Matter FeatureMap: Lift and/or Tilt, each with or
	// without its position-aware feature; zero selects [ServedFeatures].
	// AbsolutePosition, or a position-aware feature without its axis, is
	// refused by [New].
	Features wcdef.Feature
	// InitialPositionPercent100ths is the starting value for
	// CurrentPositionLiftPercent100ths and
	// TargetPositionLiftPercent100ths (0 = fully open, 10000 = fully
	// closed, per Matter §5.3.6.10). Ignored without the Lift feature.
	InitialPositionPercent100ths uint16
	// InitialTiltPositionPercent100ths is the starting value for
	// CurrentPositionTiltPercent100ths and
	// TargetPositionTiltPercent100ths. Ignored without the Tilt feature.
	InitialTiltPositionPercent100ths uint16
	// InitialPositionUnknown starts the lift axis without a known
	// position: CurrentPositionLiftPercent100ths, the deprecated
	// CurrentPositionLiftPercentage and TargetPositionLiftPercent100ths
	// read null — matter.js's defaults
	// (window-covering-cluster.element.ts:47-48, :59-60, :71-72 at
	// 2fc8945be) — until [WindowCoveringServer.SetCurrentPosition] reports
	// a position or, without a [Mover] and a MoveStep, a command moves the
	// covering. InitialPositionPercent100ths is then unused.
	InitialPositionUnknown bool
	// InitialTiltPositionUnknown is InitialPositionUnknown for the tilt axis
	// (window-covering-cluster.element.ts:50-53, :62-65, :74-77).
	InitialTiltPositionUnknown bool
	// MoveStep makes a movement travel: when non-zero a command moves the
	// axis in six steps of MoveStep, reporting OperationalStatus Opening
	// or Closing until the target is reached, as matter.js's CHIP test
	// node does (support/chip-testing/src/cluster/
	// TestWindowCoveringServer.ts, six 950 ms steps). Zero moves at once,
	// as matter.js's WindowCoveringServer does without a handleMovement of
	// its own. [New] refuses a MoveStep together with a Mover.
	MoveStep time.Duration
	// Mover is the optional host port; nil keeps the server
	// self-contained.
	Mover Mover
	// Clock paces a travelling movement's steps (MoveStep); nil is
	// [clock.System].
	Clock clock.Clock
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// moveSteps is the number of steps a travelling movement takes
// (TestWindowCoveringServer.ts #handleMovementTick: counter >= 6).
const moveSteps = 6

// WindowCoveringServer implements
// [thingfabric.dev/go-fabric/contract.ClusterServer]
// for the Matter WindowCovering cluster (0x0102), position-aware lift
// and/or tilt feature profile. Without a [Mover] the state is
// self-contained: commands update internal fields and return Success, so
// that commissioning tools and controller apps receive a well-formed
// cluster without a device behind it. With a Mover the commands reach the
// device.
type WindowCoveringServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	// log is the server's logger ([Config.Logger]; slog.Default() when nil).
	log *slog.Logger
	// op serialises the commands while a Mover runs, so a command
	// restoring its target never races another; mu guards the values and
	// is not held while the Mover runs.
	op sync.Mutex
	// mu guards lift, operationalStatus, tilt and wcMode.
	mu sync.RWMutex

	mover Mover

	inst           *specserver.Elements
	features       uint32
	wcType         uint8
	endProductType uint8
	wcMode         uint8 // Mode attribute (0x0017), RW VM, constraint max 15.

	// lift and tilt are the served axes; an unserved axis is nil.
	lift, tilt *axis

	operationalStatus uint8

	moveStep time.Duration
	// clock paces a travelling movement's steps.
	clock clock.Clock
	// changes tells every change of the state in the order mu stored them
	// (contract.AttributeChangeNotifier); changeable are the attributes that
	// may change, ascending ([WindowCoveringServer.valuesLocked]).
	changes    cluster.AttributeChanges
	changeable []datatype.AttributeID

	// host, events and veto are the typed server's command handlers,
	// event path and write veto (windowcovering_typed.go).
	host   specserver.HostHandlers
	events specserver.Events
	veto   specserver.WriteVeto
}

// axis is one axis of the covering: its positions, its attribute ids and
// its running travel. An axis that is not position-aware serves no
// position: current and target stay unused.
type axis struct {
	// aware is the axis's position-aware feature (PA_LF, PA_TL).
	aware           bool
	current, target uint16
	// currentNull and targetNull: the position, the target, is unknown and
	// reads null (the attributes are "X", default null,
	// window-covering-cluster.element.ts:59-64, :71-76 at 2fc8945be).
	currentNull, targetNull bool
	// move is the running movement; nil when the axis stands still.
	move *movement

	attrCurrent, attrPercentage, attrTarget datatype.AttributeID
	// shift is the axis's position in OperationalStatus: lift bits 2-3,
	// tilt bits 4-5 (window-covering-cluster.element.ts:130-131).
	shift uint8
}

// movement is one travelling axis movement.
type movement struct {
	timer     clock.Timer
	increment int
	target    uint16
	counter   int
}

// OperationalStatus MovementStatus values (window-covering-cluster
// element: Stopped 0, Opening 1, Closing 2) and the bitmap layout: global
// in bits 0-1, lift in bits 2-3, tilt in bits 4-5.
const (
	movementStopped uint8 = 0
	movementOpening uint8 = 1
	movementClosing uint8 = 2

	liftShift uint8 = 2
	tiltShift uint8 = 4
)

// globalStatus is the OperationalStatus bitmap for the given lift and
// tilt movement: global tracks lift while it moves, otherwise tilt
// (matter.js #handleOperationalStatusChanging,
// WindowCoveringServer.ts:203-214 at 2fc8945be).
func globalStatus(lift, tilt uint8) uint8 {
	global := tilt
	if lift != movementStopped {
		global = lift
	}
	return global | lift<<liftShift | tilt<<tiltShift
}

// axisStatus is the movement of the axis in the stored OperationalStatus.
func (s *WindowCoveringServer) axisStatusLocked(a *axis) uint8 {
	if a == nil {
		return movementStopped
	}
	return (s.operationalStatus >> a.shift) & 0b11
}

// setAxisStatusLocked stores st for the axis and recomputes global.
// Caller holds s.mu.
func (s *WindowCoveringServer) setAxisStatusLocked(a *axis, st uint8) {
	lift, tilt := s.axisStatusLocked(s.lift), s.axisStatusLocked(s.tilt)
	switch a.shift {
	case liftShift:
		lift = st
	case tiltShift:
		tilt = st
	}
	s.operationalStatus = globalStatus(lift, tilt)
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *WindowCoveringServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *WindowCoveringServer) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// New constructs a [WindowCoveringServer] from cfg. A cfg.Features
// without Lift or Tilt, with AbsolutePosition, or with PositionAwareLift
// (PositionAwareTilt) but not Lift (Tilt) is refused with [ErrFeatures]:
// advertising it would list attributes or commands the server does not
// serve, or break the features' conformance (PA_LF "LF", PA_TL "TL",
// window-covering-cluster.element.ts at 2fc8945be). A Mover together with
// a non-zero MoveStep is refused with [ErrMoverWithMoveStep], a Type or
// EndProductType the FeatureMap disallows with [ErrEnumValue], and an
// initial position of a position-aware axis above 10000 with
// [specserver.ErrInvalidValue], as a host's report is held to the attribute's
// "max 10000".
func New(cfg Config) (*WindowCoveringServer, error) {
	if err := versiondef.Check(cfg.Version, "cover.Config"); err != nil {
		return nil, err
	}
	features := uint32(cfg.Features)
	if features == 0 {
		features = uint32(ServedFeatures)
	}
	lift, tilt := uint32(wcdef.FeatureLift), uint32(wcdef.FeatureTilt)
	paLift, paTilt := uint32(wcdef.FeaturePositionAwareLift), uint32(wcdef.FeaturePositionAwareTilt)
	if features&^servableFeatures != 0 || features&(lift|tilt) == 0 ||
		(features&paLift != 0 && features&lift == 0) || (features&paTilt != 0 && features&tilt == 0) {
		return nil, fmt.Errorf("%w: 0x%X, the server serves Lift (0x1) and/or Tilt (0x2), each optionally position-aware (0x4, 0x10)", ErrFeatures, uint32(cfg.Features))
	}
	if cfg.Mover != nil && cfg.MoveStep != 0 {
		return nil, fmt.Errorf("%w: MoveStep %s", ErrMoverWithMoveStep, cfg.MoveStep)
	}
	// Each served selection satisfies "O.a+" and "[LF]" / "[TL]", and its
	// optional attributes are allowed under it, so specserver.New cannot refuse it.
	inst, _ := specserver.NewElements(wcdef.Definition(cfg.Version), specserver.Selection{Features: features, Attributes: servedOptional(features), Commands: servedOptionalCommands(features)})
	// The initial state conforms to the schema or the server is not built:
	// a TypeEnum or EndProductTypeEnum member whose conformance the features
	// disallow is refused (window-covering-cluster.element.ts:150-192).
	// Mirrors matter.js packages/node/src/behavior/internal/ServerBehaviorBacking.ts:49-76
	// at 2fc8945be (invokeInitializer validates the behavior's state, :64-67,
	// once the behavior's initializer ran, :70-75) and
	// packages/node/src/behavior/state/validation/conformance-compiler.ts:734-746
	// (disallowEnumValue :734 throws EnumValueConformanceError, :740).
	for _, v := range []struct {
		attr  datatype.AttributeID
		value uint8
	}{{wcdef.AttrType, cfg.Type}, {wcdef.AttrEndProductType, cfg.EndProductType}} {
		if _, err := inst.CheckValue(v.attr, uint64(v.value), nil); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrEnumValue, err)
		}
	}
	for _, p := range []struct {
		attr    datatype.AttributeID
		value   uint16
		unknown bool
	}{
		{wcdef.AttrCurrentPositionLiftPercent100ths, cfg.InitialPositionPercent100ths, cfg.InitialPositionUnknown},
		{wcdef.AttrCurrentPositionTiltPercent100ths, cfg.InitialTiltPositionPercent100ths, cfg.InitialTiltPositionUnknown},
	} {
		if !inst.Serves(p.attr) || p.unknown {
			continue
		}
		if _, err := inst.CheckValue(p.attr, uint64(p.value), nil); err != nil {
			return nil, fmt.Errorf("%w: cover: initial position: %w", specserver.ErrInvalidValue, err)
		}
	}
	s := &WindowCoveringServer{
		profile:        cfg.Version,
		log:            cmp.Or(cfg.Logger, slog.Default()),
		inst:           inst,
		features:       features,
		wcType:         cfg.Type,
		endProductType: cfg.EndProductType,
		moveStep:       cfg.MoveStep,
		clock:          clock.Or(cfg.Clock),
		mover:          cfg.Mover,
	}
	if features&uint32(wcdef.FeatureLift) != 0 {
		s.lift = &axis{
			aware:   features&paLift != 0,
			current: cfg.InitialPositionPercent100ths, target: cfg.InitialPositionPercent100ths,
			// initialize copies the position into the target, null
			// included (WindowCoveringServer.ts:138-143 at 2fc8945be).
			currentNull: cfg.InitialPositionUnknown, targetNull: cfg.InitialPositionUnknown,
			attrCurrent: wcdef.AttrCurrentPositionLiftPercent100ths, attrPercentage: wcdef.AttrCurrentPositionLiftPercentage,
			attrTarget: wcdef.AttrTargetPositionLiftPercent100ths, shift: liftShift,
		}
	}
	if features&uint32(wcdef.FeatureTilt) != 0 {
		s.tilt = &axis{
			aware:   features&paTilt != 0,
			current: cfg.InitialTiltPositionPercent100ths, target: cfg.InitialTiltPositionPercent100ths,
			currentNull: cfg.InitialTiltPositionUnknown, targetNull: cfg.InitialTiltPositionUnknown,
			attrCurrent: wcdef.AttrCurrentPositionTiltPercent100ths, attrPercentage: wcdef.AttrCurrentPositionTiltPercentage,
			attrTarget: wcdef.AttrTargetPositionTiltPercent100ths, shift: tiltShift,
		}
	}
	s.changeable = []datatype.AttributeID{wcdef.AttrConfigStatus, wcdef.AttrOperationalStatus, wcdef.AttrMode}
	for _, a := range []*axis{s.lift, s.tilt} {
		if a != nil && a.aware {
			s.changeable = append(s.changeable, a.attrPercentage, a.attrTarget, a.attrCurrent)
		}
	}
	slices.Sort(s.changeable)
	return s, nil
}

// MatterRead resolves the served WindowCovering attributes and the two
// globals. The dispatcher synthesises only the list-valued globals; a
// server that leaves FeatureMap and ClusterRevision to it answers
// UnsupportedAttribute on every wildcard read.
func (s *WindowCoveringServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.valueLocked(attrID)
}

// valueLocked is the value MatterRead answers for an attribute that is no
// global. Caller holds s.mu.
func (s *WindowCoveringServer) valueLocked(attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case wcdef.AttrType:
		return s.wcType, true
	case wcdef.AttrConfigStatus:
		return s.configStatusLocked(), true
	case wcdef.AttrOperationalStatus:
		return s.operationalStatus, true
	case wcdef.AttrEndProductType:
		return s.endProductType, true
	case wcdef.AttrMode:
		return s.wcMode, true
	case wcdef.AttrSafetyStatus:
		return uint16(0), true
	}
	for _, a := range []*axis{s.lift, s.tilt} {
		if a == nil || !a.aware {
			continue
		}
		switch attrID {
		case a.attrPercentage:
			// Deprecated uint8 field; the scaled-down value for Matter 1.0
			// controllers, null while the position is unknown (matter.js
			// #syncLiftCurrentPositions / #syncTiltCurrentPositions,
			// WindowCoveringServer.ts:237-240, :255-258 at 2fc8945be).
			if a.currentNull {
				return nil, true
			}
			return uint8((a.current / 100) & 0xFF), true // value bounded 0-100 by design
		case a.attrTarget:
			if a.targetNull {
				return nil, true
			}
			return a.target, true
		case a.attrCurrent:
			if a.currentNull {
				return nil, true
			}
			return a.current, true
		}
	}
	return nil, false
}

// ConfigStatusBitmap bit positions, from the datatype's per-field
// constraint in matter.js
// packages/model/src/standard/elements/window-covering-cluster.element.ts:109-116.
// The bits are read from the element file, not counted from the field
// order: OnlineReserved (bit 1, conformance D) and LiftMovementReversed
// (bit 2) sit between the two this server sets.
//
// matter.js WindowCoveringServer.ts:121-132 initialize() sets Operational
// and, for a position-aware lift or tilt, LiftPositionAware /
// TiltPositionAware; Operational and LiftMovementReversed follow the Mode
// attribute (#handleModeChanging, :185-190).
const (
	configStatusOperational          uint8 = 1 << 0 // constraint "0", window-covering-cluster.element.ts:110
	configStatusLiftMovementReversed uint8 = 1 << 2 // constraint "2"
	configStatusLiftPositionAware    uint8 = 1 << 3 // constraint "3"
	configStatusTiltPositionAware    uint8 = 1 << 4 // constraint "4"
)

// configStatusLocked derives ConfigStatus from the served axes and Mode:
// Operational unless MaintenanceMode is set, LiftMovementReversed with a
// lift that has MotorDirectionReversed set. Mirrors matter.js
// WindowCoveringServer.ts:121-132 (initialize) and :185-190
// (#handleModeChanging: `operational = !maintenanceMode || (calibrationMode
// && !supportsCalibration)` — a calibration request is refused here, so
// only the first term remains). Caller holds s.mu.
func (s *WindowCoveringServer) configStatusLocked() uint8 {
	var st uint8
	if s.wcMode&uint8(wcdef.ModeMaintenanceMode) == 0 {
		st |= configStatusOperational
	}
	if s.lift != nil {
		if s.lift.aware {
			st |= configStatusLiftPositionAware
		}
		if s.wcMode&uint8(wcdef.ModeMotorDirectionReversed) != 0 {
			st |= configStatusLiftMovementReversed
		}
	}
	if s.tilt != nil && s.tilt.aware {
		st |= configStatusTiltPositionAware
	}
	return st
}

// Compile-time assertion.
var (
	_ contract.Lifecycle = (*WindowCoveringServer)(nil)
)

// MatterWrite accepts Mode (0x0017), the one writable attribute ("RW VM");
// all others are controlled via commands. The definition checks the write
// (matter.js AttributeWriteResponse + ValueValidator): a served read-only
// attribute is UNSUPPORTED_WRITE, an unserved one UNSUPPORTED_ATTRIBUTE,
// a Mode outside "max 15" — the four ModeBitmap bits — CONSTRAINT_ERROR.
//
// A Mode that passes is synced as matter.js #handleModeChanging does
// (WindowCoveringServer.ts:162-200 at 2fc8945be): MaintenanceMode takes
// priority over CalibrationMode, which is cleared beside it; a
// CalibrationMode left set is CONSTRAINT_ERROR, as matter.js answers
// without supportsCalibration (its default, :73, :620) — the server has no
// calibration procedure; and ConfigStatus follows ([configStatusLocked]),
// reported when it moved. In MaintenanceMode the movement commands answer
// BUSY ([WindowCoveringServer.MatterInvoke]).
//
// It names the attributes it changed — Mode
// when it moved and ConfigStatus when the Mode moved it; none for the Mode
// in effect. Mirrors matter.js: a commit names a property only when its
// value differs (packages/node/src/behavior/state/managed/Datasource.ts:1692-1697,
// the list handed on at :1527, at 2fc8945be).
func (s *WindowCoveringServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	v, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		if attrID == wcdef.AttrMode {
			return nil, spec.Errorf(contract.StatusConstraintError, "cover: Mode %v exceeds constraint max 15: %w", value, err)
		}
		return nil, err
	}
	n, _ := v.(uint64) // a map8 ≤ 15 per ValidateWrite
	mode := uint8(n)   //nolint:gosec // ≤ 15 per ValidateWrite
	maintenance, calibration := uint8(wcdef.ModeMaintenanceMode), uint8(wcdef.ModeCalibrationMode)
	if mode&maintenance != 0 {
		mode &^= calibration
	}
	if mode&calibration != 0 {
		return nil, spec.Errorf(contract.StatusConstraintError, "cover: Mode CalibrationMode: calibration not supported")
	}
	// A write of the Mode in effect changes nothing and reaches no veto;
	// the host's veto ([specserver.WriteVeto.Check]) hears a change only.
	s.mu.Lock()
	held := s.wcMode == mode
	s.mu.Unlock()
	if held {
		return nil, nil
	}
	// The veto hears the Mode the write stores — normalised, the value a
	// read answers after it.
	if err := s.veto.Check(ctx, attrID, spec.Stored(wcdef.Definition(s.profile).Attribute(attrID).Type, mode)); err != nil {
		return nil, err
	}
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := s.valuesLocked()
	s.wcMode = mode
	// The written Mode and the ConfigStatus it moves reach the listeners
	// from the write, as matter.js emits each $Changed on the commit
	// (queued with the write's session, Datasource.ts:1702-1708, emitted
	// by postCommit, :1510-1525, at 2fc8945be).
	values := s.changedLocked(before)
	changed := make([]datatype.AttributeID, len(values))
	for i, v := range values {
		changed[i] = v.ID
	}
	st.NotifyValues(ctx, contract.OriginControllerWrite, values)
	return changed, nil
}

// command is a validated movement command: the target of each served
// axis it moves (nil = axis untouched), or a stop. For an axis that is not
// position-aware the target is the direction alone: 0 opens, 10000
// closes.
type command struct {
	lift, tilt *uint16
	stop       bool
}

// parseCommand validates cmdID and fields and infers the targets:
// UpOrOpen 0 and DownOrClose 10000 on every served axis
// (WindowCoveringServer.ts:521-535, :545-559 at matter.js 2fc8945be),
// GoToLiftPercentage / GoToTiltPercentage the value on its axis
// (:576-584, :598-606), StopMotion a stop (:566-570). A GoTo command of
// an unserved axis is not in AcceptedCommandList and is refused here too.
func (s *WindowCoveringServer) parseCommand(cmdID datatype.CommandID, fields any) (command, error) {
	both := func(v uint16) command {
		var c command
		if s.lift != nil {
			c.lift = &v
		}
		if s.tilt != nil {
			t := v
			c.tilt = &t
		}
		return c
	}
	switch cmdID {
	case wcdef.CmdUpOrOpen:
		return both(0), nil
	case wcdef.CmdDownOrClose:
		return both(10000), nil
	case wcdef.CmdStopMotion:
		return command{stop: true}, nil
	case wcdef.CmdGoToLiftPercentage:
		if s.lift == nil {
			return command{}, spec.Errorf(contract.StatusUnsupportedCommand, "cover: GoToLiftPercentage without the Lift feature")
		}
		pct, err := liftPercent100ths(fields)
		if err != nil {
			return command{}, err
		}
		if !s.lift.aware {
			return openOrClose(pct, both), nil
		}
		return command{lift: &pct}, nil
	case wcdef.CmdGoToTiltPercentage:
		if s.tilt == nil {
			return command{}, spec.Errorf(contract.StatusUnsupportedCommand, "cover: GoToTiltPercentage without the Tilt feature")
		}
		pct, err := tiltPercent100ths(fields)
		if err != nil {
			return command{}, err
		}
		if !s.tilt.aware {
			return openOrClose(pct, both), nil
		}
		return command{tilt: &pct}, nil
	default:
		return command{}, im.UnsupportedCommandf("cover: unknown command 0x%02X", cmdID)
	}
}

// MatterInvoke handles the WindowCovering commands: UpOrOpen, DownOrClose,
// StopMotion, GoToLiftPercentage (Lift) and GoToTiltPercentage (Tilt).
// Without a [Mover] they accept the request and update internal state,
// reporting what moved to the change listeners as [contract.OriginCommand];
// they return Success without forwarding anywhere. With one, see
// [WindowCoveringServer.invokeMover].
func (s *WindowCoveringServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	c, err := s.parseCommand(cmdID, fields)
	if err != nil {
		return nil, err
	}
	// Every movement command, StopMotion included, answers BUSY in
	// MaintenanceMode. Mirrors matter.js WindowCoveringServer.ts:289-292
	// (#assertMotionLockStatus, called at :519, :543, :567, :577, :599).
	s.mu.RLock()
	inMaintenance := s.wcMode&uint8(wcdef.ModeMaintenanceMode) != 0
	s.mu.RUnlock()
	if inMaintenance {
		return nil, spec.Errorf(contract.StatusBusy, "cover: device is in maintenance mode")
	}
	if s.mover != nil {
		return nil, s.invokeMover(ctx, cmdID, c)
	}
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := s.valuesLocked()
	s.simulateLocked(ctx, c)
	st.NotifyValues(ctx, contract.OriginCommand, s.changedLocked(before))
	return nil, nil
}

// valuesLocked are the attributes that may change and the values MatterRead
// answers for them, ascending: what [WindowCoveringServer.changedLocked]
// compares the state with after a store. Caller holds s.mu.
func (s *WindowCoveringServer) valuesLocked() []contract.AttributeValue {
	return changetx.Snapshot(s.changeable, s.presentLocked)
}

// changedLocked are the attributes whose value is another one than in before,
// from that value to the present one: the stored ones and the derived ones that
// followed them. Caller holds s.mu since it took before.
func (s *WindowCoveringServer) changedLocked(before []contract.AttributeValue) []contract.AttributeValue {
	return changetx.Changed(before, s.presentLocked)
}

// presentLocked is the value MatterRead answers for id. Caller holds s.mu.
func (s *WindowCoveringServer) presentLocked(id datatype.AttributeID) any {
	v, _ := s.valueLocked(id)
	return v
}

// simulateLocked is a command without a [Mover]: the server moves the
// covering itself, a travel's steps reported under ctx without its
// cancellation. Caller holds s.mu.
func (s *WindowCoveringServer) simulateLocked(ctx context.Context, c command) {
	if c.stop {
		// matter.js handleStopMovement (WindowCoveringServer.ts:487-504 at
		// 2fc8945be): each position-aware axis stops where it is, and the
		// target follows the position; with no position-aware axis every
		// movement is Stopped.
		anyAware := false
		for _, a := range []*axis{s.lift, s.tilt} {
			if a == nil || !a.aware {
				continue
			}
			anyAware = true
			s.stopLocked(a)
			a.target, a.targetNull = a.current, a.currentNull
			s.setAxisStatusLocked(a, movementStopped)
		}
		if !anyAware {
			s.operationalStatus = globalStatus(movementStopped, movementStopped)
		}
		return
	}
	if c.lift != nil {
		s.moveToLocked(ctx, s.lift, *c.lift)
	}
	if c.tilt != nil {
		s.moveToLocked(ctx, s.tilt, *c.tilt)
	}
}

// errMoverPanicked is the refusal of a Mover that panicked.
var errMoverPanicked = errors.New("cover: the Mover panicked")

// invokeMover is MatterInvoke with a [Mover]: the inferred targets are stored
// (StopMotion: each served axis's current position,
// WindowCoveringServer.ts:491-496) and the Mover called — GoTo with the
// targets, Stop for StopMotion. The server neither moves the covering nor
// changes OperationalStatus: both are the device's, reported through the
// inbound setters. A Mover error answers with its IM status, FAILURE without
// one, and restores the previous target of each axis the command moved —
// unless [WindowCoveringServer.SetTargetPosition] stored a newer one
// meanwhile, which then stands (the host's report wins the overlap, by_design
// BD-Matter-HostPort-OutsideTheSetterLock).
//
// Both stores are told in their place once this call let go of op, which a
// listener's own command takes, and what the Mover sets with the context it was
// given with them. What the device reports otherwise while the Mover runs does not
// wait for it ([cluster.AttributeChanges.CallPort]).
func (s *WindowCoveringServer) invokeMover(ctx context.Context, cmdID datatype.CommandID, c command) error {
	s.op.Lock()
	resume := s.changes.PauseChanges()
	defer func() { s.op.Unlock(); resume() }()
	st := s.changes.Lock(&s.mu)
	before := s.valuesLocked()
	if c.stop {
		if s.lift != nil && s.lift.aware {
			v := s.lift.current
			c.lift = &v
		}
		if s.tilt != nil && s.tilt.aware {
			v := s.tilt.current
			c.tilt = &v
		}
	}
	// Only a position-aware axis stores its target; a stop's target is the
	// position, null when it is unknown (WindowCoveringServer.ts:491-496).
	liftTarget := c.lift != nil && s.lift.aware
	tiltTarget := c.tilt != nil && s.tilt.aware
	var prevLift, prevTilt uint16
	var prevLiftNull, prevTiltNull, liftNull, tiltNull bool
	if liftTarget {
		liftNull = c.stop && s.lift.currentNull
		prevLift, prevLiftNull = s.lift.target, s.lift.targetNull
		s.lift.target, s.lift.targetNull = *c.lift, liftNull
	}
	if tiltTarget {
		tiltNull = c.stop && s.tilt.currentNull
		prevTilt, prevTiltNull = s.tilt.target, s.tilt.targetNull
		s.tilt.target, s.tilt.targetNull = *c.tilt, tiltNull
	}
	st.NotifyValues(ctx, contract.OriginCommand, s.changedLocked(before))
	st.Unlock()

	// A Mover that panics moved nothing it answers for: its panic goes on once the
	// targets are restored.
	err := errMoverPanicked
	panicked := observe.Catch(func() {
		err = s.changes.CallPort(ctx, func(ctx context.Context) error {
			if c.stop {
				return s.mover.Stop(ctx)
			}
			return s.mover.GoTo(ctx, c.lift, c.tilt)
		})
	})
	defer panicked.Raise()
	if err == nil {
		return nil
	}
	st = s.changes.Lock(&s.mu)
	before = s.valuesLocked()
	if liftTarget && s.lift.target == *c.lift && s.lift.targetNull == liftNull {
		s.lift.target, s.lift.targetNull = prevLift, prevLiftNull
	}
	if tiltTarget && s.tilt.target == *c.tilt && s.tilt.targetNull == tiltNull {
		s.tilt.target, s.tilt.targetNull = prevTilt, prevTiltNull
	}
	st.NotifyValues(ctx, contract.OriginCommand, s.changedLocked(before))
	st.Unlock()
	if specserver.CarriesStatus(err) { // a host's contract.StatusError or an im.StatusCodeError
		return err
	}
	return spec.Errorf(contract.StatusFailure, "cover: command 0x%02X refused: %w", cmdID, err)
}

// SetCurrentPosition records the positions the device reports: lift is
// CurrentPositionLiftPercent100ths (and, scaled,
// CurrentPositionLiftPercentage), tilt CurrentPositionTiltPercent100ths
// (and CurrentPositionTiltPercentage); nil leaves an axis unchanged, and
// a value for an axis the server does not serve is ignored. A value ends
// an unknown position ([Config].InitialPositionUnknown). A value above
// 10000 (the attribute's "max 10000") is clamped to it and logged. It is
// stored without the [Mover] and reported through the change notifier; it
// does not move the targets or OperationalStatus. Without a Mover it does
// not stop a simulated travel either.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WindowCoveringServer) SetCurrentPosition(ctx context.Context, lift, tilt *uint16) {
	s.setPositions(hostcall.Enter(ctx), lift, tilt, "matter.windowcovering.inbound_position_clamped", func(a *axis, v uint16) { a.current, a.currentNull = v, false })
}

// SetTargetPosition records a target the host infers from the device's
// own movement — a covering a wall button or a programme started, which
// matter.js has no command for: there every movement starts with a target
// write (WindowCoveringServer.ts:524, :548, :580, :602 at 2fc8945be) and a
// stop snaps the target to the position (:491-496). lift is
// TargetPositionLiftPercent100ths, tilt TargetPositionTiltPercent100ths;
// nil leaves an axis unchanged, an unserved axis is ignored, a value
// above 10000 is clamped and logged. It is stored without the [Mover] and
// reported through the change notifier; OperationalStatus stays the
// host's ([WindowCoveringServer.SetOperationalStatus]). A target that
// lands while a command's Mover runs is stored and told at once, one set with the
// context the Mover was given with the command; if that Mover then fails, the command does not restore its own target
// over it.
//
// ctx is the host's, entered as [WindowCoveringServer.SetCurrentPosition]
// enters it.
func (s *WindowCoveringServer) SetTargetPosition(ctx context.Context, lift, tilt *uint16) {
	s.setPositions(hostcall.Enter(ctx), lift, tilt, "matter.windowcovering.inbound_target_clamped", func(a *axis, v uint16) { a.target, a.targetNull = v, false })
}

// storePosition stores v — a uint16, or nil for null — in pos and null.
func storePosition(pos *uint16, null *bool, v any) {
	if n, ok := v.(uint16); ok {
		*pos, *null = n, false
	} else if v == nil {
		*null = true
	}
}

// setPositions applies store to each served axis a value is given for,
// clamping above 10000, and reports what changed under ctx.
func (s *WindowCoveringServer) setPositions(ctx context.Context, lift, tilt *uint16, clampMsg string, store func(a *axis, v uint16)) {
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := s.valuesLocked()
	for _, in := range []struct {
		a *axis
		v *uint16
	}{{s.lift, lift}, {s.tilt, tilt}} {
		if in.a == nil || !in.a.aware || in.v == nil {
			continue
		}
		v := *in.v
		if v > 10000 {
			s.logger().Warn(clampMsg, slog.Int("value", int(v)), slog.Int("stored", 10000))
			v = 10000
		}
		store(in.a, v)
	}
	st.NotifyValues(ctx, contract.OriginHostSet, s.changedLocked(before))
}

// SetOperationalStatus records the OperationalStatus bitmap the device
// reports (global in bits 0-1, lift in bits 2-3, tilt in bits 4-5 —
// window-covering-cluster.element.ts:128-131 at matter.js 2fc8945be),
// stored without the [Mover] and reported through the change notifier.
// Bits above the attribute's "max 63" (:55-56) are dropped and logged.
// ctx is the host's, entered as [WindowCoveringServer.SetCurrentPosition]
// enters it.
func (s *WindowCoveringServer) SetOperationalStatus(ctx context.Context, status uint8) {
	ctx = hostcall.Enter(ctx)
	if status > 63 {
		s.logger().Warn("matter.windowcovering.inbound_operational_status_masked",
			slog.Int("value", int(status)), slog.Int("stored", int(status&63)))
		status &= 63
	}
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	before := s.valuesLocked()
	s.operationalStatus = status
	st.NotifyValues(ctx, contract.OriginHostSet, s.changedLocked(before))
}

// moveToLocked starts a movement of the axis to target. Caller holds
// s.mu. Without a MoveStep the axis arrives at once; with one it travels,
// as matter.js TestWindowCoveringServer.handleMovement does: the status
// says which way (#computeOperationalState, WindowCoveringServer.ts:273-283),
// and the position moves in six steps, each reported under ctx without
// its cancellation — the context of the command that started the travel.
func (s *WindowCoveringServer) moveToLocked(ctx context.Context, a *axis, target uint16) {
	if !a.aware {
		// An axis without a position moves in the command's direction until
		// StopMotion (matter.js #prepareMovement sets the axis's
		// OperationalStatus, WindowCoveringServer.ts:384-464 at 2fc8945be;
		// handleMovement moves no position, :336-356).
		dir := movementOpening
		if target != 0 {
			dir = movementClosing
		}
		s.setAxisStatusLocked(a, dir)
		return
	}
	s.stopLocked(a)
	a.target, a.targetNull = target, false
	cur := a.current
	if s.moveStep == 0 || (!a.currentNull && cur == target) {
		// matter.js's default handleMovement sets the position to the
		// target, a null one included (WindowCoveringServer.ts:347-363 at
		// 2fc8945be).
		a.current, a.currentNull = target, false
		s.setAxisStatusLocked(a, movementStopped)
		return
	}
	if a.currentNull {
		// The CHIP test node does not travel from an unknown position
		// (TestWindowCoveringServer.ts:55-62 at 2fc8945be); the axis is
		// Stopped, #computeOperationalState's answer for a null position
		// (WindowCoveringServer.ts:273-275).
		s.setAxisStatusLocked(a, movementStopped)
		return
	}
	dir := movementOpening
	if target > cur {
		dir = movementClosing
	}
	s.setAxisStatusLocked(a, dir)
	diff := float64(int(target) - int(cur))
	inc := int(math.Floor(diff / moveSteps))
	if target < cur {
		inc = int(math.Ceil(diff / moveSteps))
	}
	m := &movement{increment: inc, target: target}
	armed := hostcall.Enter(ctx) // the ticks: the command's host values, none of its request's
	m.timer = s.clock.AfterFunc(s.moveStep, observe.Contained(s.log, "matter.windowcovering.panic", "tick", func() { s.tick(armed, a, m) }))
	a.move = m
}

// MatterClose implements [contract.Lifecycle]: a travel in
// progress stops where it is — its step timer stopped, nothing reported,
// the position and OperationalStatus as the last step left them — and
// the next movement command starts again.
func (s *WindowCoveringServer) MatterClose(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range []*axis{s.lift, s.tilt} {
		if a != nil {
			s.stopLocked(a)
		}
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: WindowCoveringServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*WindowCoveringServer) MatterStart(context.Context) error { return nil }

// stopLocked ends a running movement of the axis. Caller holds s.mu.
func (s *WindowCoveringServer) stopLocked(a *axis) {
	if a.move != nil {
		a.move.timer.Stop()
		a.move = nil
	}
}

// tick is one step of a travelling movement
// (TestWindowCoveringServer.ts #handleMovementTick), reported under ctx.
func (s *WindowCoveringServer) tick(ctx context.Context, a *axis, m *movement) {
	st := s.changes.Lock(&s.mu)
	defer st.Unlock()
	if a.move != m {
		return // stopped or replaced between the fire and the lock
	}
	m.counter++
	if a.currentNull {
		// The host set the position unknown during the travel: a step
		// moves nothing, and the last ends the travel
		// (TestWindowCoveringServer.ts:103-110, :120-125 at 2fc8945be).
		if m.counter >= moveSteps {
			a.move = nil
		} else {
			m.timer.Reset(s.moveStep)
		}
		return
	}
	before := s.valuesLocked()
	if m.counter >= moveSteps {
		a.current = m.target
		s.setAxisStatusLocked(a, movementStopped)
		a.move = nil
	} else {
		// A host report during the travel moves the base the steps add to
		// (SetCurrentPosition does not stop it): a step never passes the
		// target and never leaves the attribute's 0..10000.
		next := int(a.current) + m.increment
		if (m.increment > 0 && next > int(m.target)) || (m.increment < 0 && next < int(m.target)) {
			next = int(m.target)
		}
		a.current = uint16(min(max(next, 0), 10000)) //nolint:gosec // clamped to 0..10000
		m.timer.Reset(s.moveStep)
	}
	st.NotifyValues(ctx, contract.OriginCommand, s.changedLocked(before))
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns the WindowCovering cluster ID (0x0102).
func (s *WindowCoveringServer) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.ID = wcdef.ClusterID
	return d
}

// liftPercent100ths and tiltPercent100ths read LiftPercent100thsValue /
// TiltPercent100thsValue (field 0, window-covering-cluster.element.ts:95,
// :104) from the command's generated request,
// [wcdef.GoToLiftPercentageRequest] or [wcdef.GoToTiltPercentageRequest],
// by value or by pointer ([specserver.RequestOf]) — what the bridge's
// definition decoder hands over (a missing field already answered
// INVALID_COMMAND there, a value above 10000 CONSTRAINT_ERROR, as
// matter.js's request schema answers them) and what an in-process caller
// builds. Any other payload is INVALID_COMMAND.
func liftPercent100ths(fields any) (uint16, error) {
	r, ok := specserver.RequestOf[wcdef.GoToLiftPercentageRequest](fields)
	if !ok {
		return 0, spec.Errorf(contract.StatusInvalidCommand, "cover: GoToLiftPercentage expected windowcovering.GoToLiftPercentageRequest, got %T", fields)
	}
	return checkPercent100ths(r.LiftPercent100thsValue, "GoToLiftPercentage")
}

// tiltPercent100ths is [liftPercent100ths] for GoToTiltPercentage.
func tiltPercent100ths(fields any) (uint16, error) {
	r, ok := specserver.RequestOf[wcdef.GoToTiltPercentageRequest](fields)
	if !ok {
		return 0, spec.Errorf(contract.StatusInvalidCommand, "cover: GoToTiltPercentage expected windowcovering.GoToTiltPercentageRequest, got %T", fields)
	}
	return checkPercent100ths(r.TiltPercent100thsValue, "GoToTiltPercentage")
}

// checkPercent100ths refuses a value above 10000 with CONSTRAINT_ERROR
// (the percent100ths type's "max 10000", matter.js
// packages/model/src/standard/elements/percent100ths.element.ts:12) for
// an in-process caller the definition decoder did not hold.
func checkPercent100ths(pct uint16, cmd string) (uint16, error) {
	if pct > 10000 {
		return 0, spec.Errorf(contract.StatusConstraintError, "cover: %s value %d exceeds constraint max 10000", cmd, pct)
	}
	return pct, nil
}

// logger is the WindowCoveringServer's logger; a value built without its constructor
// logs through slog.Default().
func (s *WindowCoveringServer) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}
