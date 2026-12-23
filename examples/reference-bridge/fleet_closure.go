// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	cdim "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
)

// garageTravel is how long the simulated drive takes between two stops.
const garageTravel = 2 * time.Second

// demoGarage is a garage door drive with a ventilation stop: ClosureControl
// with Positioning and Ventilation, the profile a host's garage projection
// uses. The drive is simulated: a MoveTo starts it (MainState Moving), and
// after garageTravel it reports the target position and stops, which emits
// MovementCompleted and, at or away from FullyClosed, SecureStateChanged —
// the device kit's ClosureControl server derives both from the drive's
// report.
//
// With the "Ahead of matter.js" row closureRow enabled
// (--extensions BD-chip-ClosureControl-RulesInServer) the drive also has a
// bolt it latches and unlatches remotely, three speeds and a calibration
// run (MotionLatching, Speed, Calibration — three of the closure-app's
// ClosureControl features, connectedhomeip
// examples/closure-app/closure-common/src/ClosureControlEndpoint.cpp:135-147
// at 043d5633, latching and unlatching remotely as there): a latch or
// speed change settles after garageSettle, a calibration after
// garageCalibration, each reporting Stopped.
type demoGarage struct {
	name string

	mu deviceMutex
	// travel is the running action (a travel or a settle), calibration
	// the calibration run; a stale callback of either does nothing
	// (latestTimer).
	travel latestTimer
	ctl    *ccldef.Server
	// latchTo and speedTo are what the running action leaves the drive
	// with.
	latchTo     *bool
	speedTo     *ccldef.ThreeLevelAutoEnum
	calibration latestTimer
}

var (
	_ ccldef.Mover      = (*demoGarage)(nil)
	_ ccldef.Latcher    = (*demoGarage)(nil)
	_ ccldef.SpeedMover = (*demoGarage)(nil)
	_ ccldef.Calibrator = (*demoGarage)(nil)
)

// closureRow is the "Ahead of matter.js" register row of the
// ClosureControl features MotionLatching, Instantaneous, Speed and
// Calibration (cluster/closure.Ahead).
const closureRow = "BD-chip-ClosureControl-RulesInServer"

// The drive's timings beyond travel: a latch or speed change, and a
// calibration run, long enough for TC-CLCTRL-3.1 to read Calibrating and
// calibrate again before it ends.
const (
	garageSettle      = 500 * time.Millisecond
	garageCalibration = 3 * time.Second
)

func newDemoGarage(name string) *demoGarage { return &demoGarage{name: name} }

// device builds the garage: fully closed and stopped.
func (g *demoGarage) device(ctx context.Context, opts device.Options) (*device.Closure, error) {
	closed, stopped := ccldef.CurrentPositionFullyClosed, ccldef.MainStateStopped
	// The Descriptor's TagList, which matter.js's Closure device enables
	// (packages/node/src/devices/closure.ts:91 at effbe2151): Closure
	// namespace (0x44), GarageDoor (0x05). The device kit leaves it off
	// unless a host opts in (BD-Matter-ClosureWithoutTagList).
	opts.Tags = []device.SemanticTag{{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 0x44, Tag: 0x05}}
	decl := ccldef.Declare{
		Features: ccldef.FeaturePositioning | ccldef.FeatureVentilation,
		Mover:    g,
		Initial: ccldef.Patch{
			MainState:           &stopped,
			OverallCurrentState: new(spec.ValueOf(ccldef.OverallCurrentStateStruct{Position: &spec.Nullable[ccldef.CurrentPositionEnum]{Value: closed}})),
		},
	}
	if opts.Surface.Extensions.Has(closureRow) {
		// Unlatched at Auto: the cases unlatch first where they find a
		// latched closure, and an unlatched one needs no preparation.
		auto := ccldef.ThreeLevelAutoAuto
		decl.Features |= ccldef.FeatureMotionLatching | ccldef.FeatureSpeed | ccldef.FeatureCalibration
		decl.Initial.OverallCurrentState.Value.Latch = &spec.Nullable[bool]{Value: false}
		decl.Initial.OverallCurrentState.Value.Speed = &auto
	}
	d, err := device.NewClosure(ctx, opts, decl)
	if err != nil {
		return withheldOr(d, err)
	}
	g.mu.Lock()
	g.ctl = d.ClosureControl()
	g.mu.Unlock()
	return d, nil
}

// server is the garage's ClosureControl; nil before the device is built.
func (g *demoGarage) server() *ccldef.Server {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ctl
}

// report is the drive reporting its position (nil: between the stops) and,
// when given, its main state.
func (g *demoGarage) report(ctx context.Context, pos *ccldef.CurrentPositionEnum, state *ccldef.MainStateEnum) {
	current := &ccldef.OverallCurrentStateStruct{Position: &spec.Nullable[ccldef.CurrentPositionEnum]{Null: true}}
	if pos != nil {
		current.Position = &spec.Nullable[ccldef.CurrentPositionEnum]{Value: *pos}
	}
	if err := g.server().Set(ctx, ccldef.Patch{OverallCurrentState: new(spec.ValueOf(*current)), MainState: state}); err != nil {
		slog.Warn("garage.report", slog.String("device", g.name), slog.Any("err", err))
	}
}

// arrivalOf is where a target leaves the drive.
var arrivalOf = map[ccldef.TargetPositionEnum]ccldef.CurrentPositionEnum{
	ccldef.TargetPositionMoveToFullyClosed:         ccldef.CurrentPositionFullyClosed,
	ccldef.TargetPositionMoveToFullyOpen:           ccldef.CurrentPositionFullyOpened,
	ccldef.TargetPositionMoveToVentilationPosition: ccldef.CurrentPositionOpenedForVentilation,
	ccldef.TargetPositionMoveToPedestrianPosition:  ccldef.CurrentPositionOpenedForPedestrian,
	ccldef.TargetPositionMoveToSignaturePosition:   ccldef.CurrentPositionOpenedAtSignature,
}

// MoveTo implements [ccldef.Mover]: the drive starts travelling and
// arrives after garageTravel. The server sets the target once this
// returns. The drive reports MainState Moving itself, in the critical
// section that arms the travel: the arrival of a travel this one replaces
// may have reported Stopped while the server had this command, and the
// server keeps a report the drive made then over its own Moving
// (cluster/closure ControlServer.recordMove) — the later report must be
// this one.
func (g *demoGarage) MoveTo(ctx context.Context, target ccldef.TargetPositionEnum) error {
	arrival := arrivalOf[target]
	g.mu.Lock()
	armed := context.WithoutCancel(ctx) // runs after the call returned: its values, not its cancellation
	g.travel.armLocked(garageTravel, func(gen uint64) {
		if g.finish(armed, gen, &arrival) {
			slog.Info("garage.arrived", slog.String("device", g.name), slog.Int("position", int(arrival)))
		}
	})
	g.reportStateLocked(ctx, ccldef.MainStateMoving)
	g.mu.Unlock()
	slog.Info("garage.move", slog.String("device", g.name), slog.Int("target", int(target)))
	return nil
}

// LatchControlModes implements [ccldef.Latcher]: the bolt latches and
// unlatches remotely.
func (*demoGarage) LatchControlModes() ccldef.LatchControlModesBitmap {
	return ccldef.LatchControlModesRemoteLatching | ccldef.LatchControlModesRemoteUnlatching
}

// Latch implements [ccldef.Latcher]: the bolt moves when the drive's
// running action ends — a latch-only request after garageSettle, a latch
// that accompanies a MoveTo on arrival.
func (g *demoGarage) Latch(ctx context.Context, latch bool) error {
	g.mu.Lock()
	g.latchTo = &latch
	g.settleLocked(ctx)
	g.mu.Unlock()
	slog.Info("garage.latch", slog.String("device", g.name), slog.Bool("latch", latch))
	return nil
}

// SetSpeed implements [ccldef.SpeedMover]: the drive takes the speed when
// its running action ends, as Latch.
func (g *demoGarage) SetSpeed(ctx context.Context, speed ccldef.ThreeLevelAutoEnum) error {
	g.mu.Lock()
	g.speedTo = &speed
	g.settleLocked(ctx)
	g.mu.Unlock()
	slog.Info("garage.speed", slog.String("device", g.name), slog.Int("speed", int(speed)))
	return nil
}

// settleLocked arms the short action of a latch or speed change unless a
// travel runs, which carries it out on arrival. Caller holds g.mu.
func (g *demoGarage) settleLocked(ctx context.Context) {
	if g.travel.armedLocked() {
		return
	}
	armed := context.WithoutCancel(ctx) // runs after the call returned: its values, not its cancellation
	g.travel.armLocked(garageSettle, func(gen uint64) { g.finish(armed, gen, nil) })
}

// reportStateLocked reports the drive's MainState. Caller holds g.mu.
func (g *demoGarage) reportStateLocked(ctx context.Context, state ccldef.MainStateEnum) {
	if g.ctl == nil {
		return
	}
	if err := g.ctl.Set(ctx, ccldef.Patch{MainState: &state}); err != nil {
		slog.Warn("garage.report", slog.String("device", g.name), slog.Any("err", err))
	}
}

// finish ends the running action armed as gen: the drive reports where it
// is — at arrival, otherwise where it was — with the latch and speed the
// action left it with, and Stopped. A stale action (one a newer MoveTo or
// a Stop replaced) reports nothing; finish then returns false. It reports
// in the critical section that took gen, so a MoveTo after the take waits
// for the report and the server's Moving then stands: the server takes a
// report from another goroutine while a MoveTo is with the drive
// (cluster/closure's report-during-call test), so g.mu held over the Set
// orders the two without a lock cycle.
func (g *demoGarage) finish(ctx context.Context, gen uint64, arrival *ccldef.CurrentPositionEnum) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.travel.takeLocked(gen) {
		return false
	}
	latch, speed := g.latchTo, g.speedTo
	g.latchTo, g.speedTo = nil, nil
	srv := g.ctl
	current := srv.Get(ctx).OverallCurrentState
	if current == nil {
		current = &ccldef.OverallCurrentStateStruct{}
	}
	if arrival != nil {
		current.Position = &spec.Nullable[ccldef.CurrentPositionEnum]{Value: *arrival}
	}
	if latch != nil {
		current.Latch = &spec.Nullable[bool]{Value: *latch}
	}
	if speed != nil {
		current.Speed = speed
	}
	stopped := ccldef.MainStateStopped
	if err := srv.Set(ctx, ccldef.Patch{OverallCurrentState: new(spec.ValueOf(*current)), MainState: &stopped}); err != nil {
		slog.Warn("garage.report", slog.String("device", g.name), slog.Any("err", err))
	}
	return true
}

// Calibrate implements [ccldef.Calibrator]: a calibration run that ends,
// Stopped, after garageCalibration. The drive reports Calibrating itself,
// in the critical section that arms the run, for the reason MoveTo reports
// Moving.
func (g *demoGarage) Calibrate(ctx context.Context) error {
	g.mu.Lock()
	armed := context.WithoutCancel(ctx) // runs after the call returned: its values, not its cancellation
	g.calibration.armLocked(garageCalibration, func(gen uint64) {
		// Reported in the critical section that took gen, as finish.
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.calibration.takeLocked(gen) {
			return
		}
		stopped := ccldef.MainStateStopped
		if err := g.ctl.Set(armed, ccldef.Patch{MainState: &stopped}); err != nil {
			slog.Warn("garage.calibrated", slog.String("device", g.name), slog.Any("err", err))
		}
		slog.Info("garage.calibrated", slog.String("device", g.name))
	})
	g.reportStateLocked(ctx, ccldef.MainStateCalibrating)
	g.mu.Unlock()
	slog.Info("garage.calibrate", slog.String("device", g.name))
	return nil
}

// Stop implements [ccldef.Mover]: the drive halts between its stops, so
// the position is no longer one of them; a calibration run is abandoned.
func (g *demoGarage) Stop(ctx context.Context) error {
	g.mu.Lock()
	moving := g.travel.armedLocked()
	g.travel.stopLocked()
	g.latchTo, g.speedTo = nil, nil
	g.calibration.stopLocked()
	g.mu.Unlock()
	if moving {
		partial := ccldef.CurrentPositionPartiallyOpened
		g.report(ctx, &partial, nil)
	}
	return nil
}

// ClosureControl test event triggers, as the CHIP cases send them
// (TC_CLCTRL_4_1.py, 5_1, 6_1): the cluster id in the upper half, the
// state in the lower.
const (
	triggerClosureError         uint64 = 0x0104000000000000
	triggerClosureSetupRequired uint64 = 0x0104000000000003
	triggerClosureClear         uint64 = 0x0104000000000004
)

// testEventTrigger applies a ClosureControl test event trigger. Protected
// and Disengaged belong to the Protection and ManuallyOperable features,
// which this drive does not advertise; the cases send them only with the
// feature.
//
// The CHIP harness writes the target endpoint into bits 32..47 of the
// trigger (matter_testing.py _update_legacy_test_event_triggers); the
// daemon has one closure, so the endpoint is masked off.
func (g *demoGarage) testEventTrigger(ctx context.Context, trigger uint64) (handled bool) {
	if g.server() == nil {
		// Not built — withheld by --spec-level: no such device, so not
		// handled, as demoDem answers unbuilt.
		return false
	}
	var patch ccldef.Patch
	switch trigger &^ (0xFFFF << 32) {
	case triggerClosureError:
		// The error state with the error that caused it: the
		// OperationalError event goes out.
		state, errs := ccldef.MainStateError, []ccldef.ClosureErrorEnum{ccldef.ClosureErrorPhysicallyBlocked}
		patch = ccldef.Patch{MainState: &state, CurrentErrorList: &errs}
	case triggerClosureSetupRequired:
		state := ccldef.MainStateSetupRequired
		patch = ccldef.Patch{MainState: &state}
	case triggerClosureClear:
		state, errs := ccldef.MainStateStopped, []ccldef.ClosureErrorEnum{}
		patch = ccldef.Patch{MainState: &state, CurrentErrorList: &errs}
	default:
		// Protected (…01) and Disengaged (…02) too: their features are not
		// advertised.
		return false
	}
	if err := g.server().Set(ctx, patch); err != nil {
		slog.Warn("garage.trigger", slog.String("device", g.name), slog.Any("err", err))
	}
	return true
}

// --- device: a closure panel ---------------------------------------------------

// Panel motion, as connectedhomeip's closure-app simulates it at
// 043d5633 (examples/closure-app/linux/ClosureManager.cpp:37-39): one
// motion tick a second, 20 % per tick; a Step tick moves by
// StepValue (HandlePanelStepAction :836-848).
const (
	panelTick         = time.Second
	panelPositionStep = uint16(2000)
	// panelStepValue is the panel's StepValue, 10 %
	// (ClosureManager.cpp:41, ClosureManager.cpp:121).
	panelStepValue = uint16(1000)
	// percent100thsMax is 100.00 %.
	percent100thsMax = uint16(10000)
)

// demoPanel is a closure panel (ClosurePanel, 0x0231): one movable part
// with a position and a latch, the ClosureDimension of connectedhomeip's
// closure-app panels — PS, LT, UT, LM, SP, RO; Resolution 1 %, StepValue
// 10 %, 0 to 360 degrees about a centred vertical axis with a
// top-inside overflow, as its second panel at 043d5633
// (examples/closure-app/linux/ClosureManager.cpp:110-126, ClosureManager.cpp:235-241), latching and unlatching remotely; it starts fully
// closed (100.00 %), latched, speed Auto, with a target of null position and latch
// (ClosureManager.cpp SetClosurePanelInitialState, ClosureManager.cpp:209-256). A command unlatches first when
// it must, moves a tick at a time, latches last when asked, and then
// takes the target's fields as current (HandlePanelUnlatchAction,
// HandlePanelSetTargetAction, UpdateCurrentStateFromTargetState).
type demoPanel struct {
	name string

	mu  sync.Mutex
	srv *cdim.Server
	// motion is the next motion tick; a stale tick of a chain a newer
	// start replaced does nothing (latestTimer).
	motion latestTimer
	stepBy uint16
}

var _ cdim.DimensionHandler = (*demoPanel)(nil)

func newDemoPanel(name string) *demoPanel { return &demoPanel{name: name} }

// device builds the ClosurePanel.
func (p *demoPanel) device(ctx context.Context, opts device.Options) (*device.ClosurePanel, error) {
	auto := cdim.ThreeLevelAutoAuto
	resolution, step, unit := uint16(100), panelStepValue, cdim.ClosureUnitDegree
	axis, overflow := cdim.RotationAxisCenteredVertical, cdim.OverflowTopInside
	latching := cdim.LatchControlModesRemoteLatching | cdim.LatchControlModesRemoteUnlatching
	// The Descriptor's TagList, which matter.js's ClosurePanel device
	// enables (packages/node/src/devices/closure-panel.ts:59 at effbe2151):
	// ClosurePanel namespace (0x45), Rotate (0x03).
	opts.Tags = []device.SemanticTag{{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 0x45, Tag: 0x03}}
	d, err := device.NewClosurePanel(ctx, opts, cdim.Declare{
		Features: cdim.FeaturePositioning | cdim.FeatureMotionLatching | cdim.FeatureUnit |
			cdim.FeatureLimitation | cdim.FeatureSpeed | cdim.FeatureRotation,
		DimensionHandler: p,
		Initial: cdim.Patch{
			Resolution: &resolution, StepValue: &step, Unit: &unit,
			UnitRange:         new(spec.ValueOf(cdim.UnitRangeStruct{Min: 0, Max: 360})),
			LimitRange:        &cdim.RangePercent100thsStruct{Min: 0, Max: percent100thsMax},
			RotationAxis:      &axis,
			Overflow:          &overflow,
			LatchControlModes: &latching,
			CurrentState: new(spec.ValueOf(cdim.DimensionStateStruct{
				Position: &spec.Nullable[uint16]{Value: percent100thsMax},
				Latch:    &spec.Nullable[bool]{Value: true},
				Speed:    &auto,
			})),
			TargetState: new(spec.ValueOf(cdim.DimensionStateStruct{
				Position: &spec.Nullable[uint16]{Null: true},
				Latch:    &spec.Nullable[bool]{Null: true},
				Speed:    &auto,
			})),
		},
	})
	if err != nil {
		return withheldOr(d, err)
	}
	p.mu.Lock()
	p.srv = d.ClosureDimension()
	p.mu.Unlock()
	return d, nil
}

// SetTarget implements [cdim.DimensionHandler]: both commands start the
// motion one tick later, as the closure-app's OnSetTargetCommand and
// OnStepCommand start their timers. The server sets the target once they
// return.
func (p *demoPanel) SetTarget(ctx context.Context, position *uint16, latch *bool, _ *cdim.ThreeLevelAutoEnum) error {
	slog.Info("panel.set_target", slog.String("device", p.name), slog.Any("position", position), slog.Any("latch", latch))
	p.start(ctx, panelPositionStep)
	return nil
}

// Step implements [cdim.DimensionHandler].
func (p *demoPanel) Step(ctx context.Context, direction cdim.StepDirectionEnum, steps uint16, _ *cdim.ThreeLevelAutoEnum) error {
	slog.Info("panel.step", slog.String("device", p.name), slog.Int("direction", int(direction)), slog.Int("steps", int(steps)))
	p.start(ctx, panelStepValue)
	return nil
}

// start (re)arms the motion timer. The ticks run under the command's
// values, without its cancellation.
func (p *demoPanel) start(ctx context.Context, stepBy uint16) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stepBy = stepBy
	armed := context.WithoutCancel(ctx)
	p.motion.armLocked(panelTick, func(gen uint64) { p.tick(armed, gen) })
}

// setCurrent records the panel's current state.
func (p *demoPanel) setCurrent(ctx context.Context, srv *cdim.Server, cur *cdim.DimensionStateStruct) {
	if err := srv.Set(ctx, cdim.Patch{CurrentState: new(spec.NullableOf(cur))}); err != nil {
		slog.Warn("panel.state", slog.String("device", p.name), slog.Any("err", err))
	}
}

// tick is one motion step: unlatch when the target unlatches, move toward
// the target position, and at the target latch when asked and take the
// target's fields as current. A stale tick (gen not the pending arming)
// does nothing, so one chain of ticks runs at a time. ctx is the arming
// command's, without its cancellation.
func (p *demoPanel) tick(ctx context.Context, gen uint64) {
	p.mu.Lock()
	if !p.motion.takeLocked(gen) {
		p.mu.Unlock()
		return
	}
	stepBy, srv := p.stepBy, p.srv
	p.mu.Unlock()
	st := srv.Get(ctx)
	cur, tgt := st.CurrentState, st.TargetState
	if cur == nil || tgt == nil {
		return
	}
	if isTrue(cur.Latch) && isFalse(tgt.Latch) {
		cur.Latch = &spec.Nullable[bool]{Value: false}
		p.setCurrent(ctx, srv, cur)
	}
	if next, moving := nextPosition(cur.Position, tgt.Position, stepBy); moving {
		cur.Position = &spec.Nullable[uint16]{Value: next}
		p.setCurrent(ctx, srv, cur)
		if next != tgt.Position.Value {
			p.mu.Lock()
			// A start since this tick armed its own chain: that one goes on.
			if !p.motion.armedLocked() {
				p.motion.armLocked(panelTick, func(gen uint64) { p.tick(ctx, gen) })
			}
			p.mu.Unlock()
			return
		}
	}
	// UpdateCurrentStateFromTargetState: the target's non-null fields.
	if tgt.Position != nil && !tgt.Position.Null {
		cur.Position = tgt.Position
	}
	if tgt.Latch != nil && !tgt.Latch.Null {
		cur.Latch = tgt.Latch
	}
	if tgt.Speed != nil {
		cur.Speed = tgt.Speed
	}
	p.setCurrent(ctx, srv, cur)
	slog.Info("panel.arrived", slog.String("device", p.name))
}

func isTrue(b *spec.Nullable[bool]) bool  { return b != nil && !b.Null && b.Value }
func isFalse(b *spec.Nullable[bool]) bool { return b != nil && !b.Null && !b.Value }

// nextPosition is the closure-app's GetPanelNextPosition (linux/ClosureManager.cpp:1027-1062) with
// the step size a parameter: one step toward the target, never past it.
func nextPosition(cur, tgt *spec.Nullable[uint16], by uint16) (uint16, bool) {
	if cur == nil || cur.Null || tgt == nil || tgt.Null || cur.Value == tgt.Value {
		return 0, false
	}
	if cur.Value < tgt.Value {
		return min(cur.Value+by, tgt.Value), true
	}
	return max(cur.Value-min(cur.Value, by), tgt.Value), true
}
