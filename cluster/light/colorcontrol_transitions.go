// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/color-control/ColorControlServer.ts (matter.js) — pin lifts are followed function by function.

package light

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// quietAttributes are the attributes with the "Q" quality the server
// changes (color-control.element.ts): reported at most once a second
// while they change, the end of a transition flushing the last value.
var quietAttributes = []datatype.AttributeID{
	ccdef.AttrCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrCurrentX, ccdef.AttrCurrentY,
	ccdef.AttrColorTemperatureMireds, ccdef.AttrEnhancedCurrentHue,
}

// The value ranges of ColorControlServer.ts (MIN_/MAX_ constants).
const (
	minCIEXYValue       = 0
	maxCIEXYValue       = 0xFEFF // matter.js cites table 5.3 of the ZCL specification
	minHueValue         = 0
	maxHueValue         = 0xFE
	maxEnhancedHueValue = 0xFFFF
	minSaturationValue  = 0
	maxSaturationValue  = 0xFE
)

// The bounds matter.js puts on a colour temperature whose physical bound
// is unset (ColorControlServer.ts MIN_TEMPERATURE_VALUE /
// MAX_TEMPERATURE_VALUE).
const (
	minTemperatureMireds uint16 = 0
	maxTemperatureMireds uint16 = 0xFEFF
)

// The level range the colour temperature couples to (ColorControlServer.ts
// MIN_CURRENT_LEVEL / MAX_CURRENT_LEVEL).
const (
	minCurrentLevel = 0x01
	maxCurrentLevel = 0xFE
)

// optionExecuteIfOff is the ColorControl OptionsBitmap's only bit.
const optionExecuteIfOff uint8 = 0x01

// property reads a transitionable property.
func (st colorState) property(attr datatype.AttributeID) (float64, bool) {
	switch attr {
	case ccdef.AttrCurrentHue:
		return float64(st.hue), true
	case ccdef.AttrEnhancedCurrentHue:
		return float64(st.enhancedHue), true
	case ccdef.AttrCurrentSaturation:
		return float64(st.saturation), true
	case ccdef.AttrColorTemperatureMireds:
		return float64(st.mireds), true
	case ccdef.AttrCurrentX:
		return float64(st.x), true
	case ccdef.AttrCurrentY:
		return float64(st.y), true
	}
	return 0, false
}

// setProperty writes a transitionable property; v is rounded and within
// the property's bounds (the engine keeps it there).
func (st *colorState) setProperty(attr datatype.AttributeID, v float64) {
	switch attr {
	case ccdef.AttrCurrentHue:
		st.hue = uint8(cropValue(v, minHueValue, maxHueValue))
	case ccdef.AttrEnhancedCurrentHue:
		st.enhancedHue = uint16(cropValue(v, minHueValue, maxEnhancedHueValue))
	case ccdef.AttrCurrentSaturation:
		st.saturation = uint8(cropValue(v, minSaturationValue, maxSaturationValue))
	case ccdef.AttrColorTemperatureMireds:
		st.mireds = uint16(cropValue(v, 0, float64(maxTemperatureMireds)))
	case ccdef.AttrCurrentX:
		st.x = uint16(cropValue(v, minCIEXYValue, maxCIEXYValue))
	case ccdef.AttrCurrentY:
		st.y = uint16(cropValue(v, minCIEXYValue, maxCIEXYValue))
	}
}

// minimumMireds is matter.js minimumColorTemperatureMireds: the physical
// minimum, or 0 when none is set.
func (s *ColorControlServer) minimumMireds() uint16 {
	if s.cfg.MinMireds == 0 {
		return minTemperatureMireds
	}
	return s.cfg.MinMireds
}

// maximumMireds is matter.js maximumColorTemperatureMireds: the physical
// maximum, or 0xFEFF when none is set.
func (s *ColorControlServer) maximumMireds() uint16 {
	if s.cfg.MaxMireds == 0 {
		return maxTemperatureMireds
	}
	return s.cfg.MaxMireds
}

// cropMireds is matter.js #cropColorTemperature.
func (s *ColorControlServer) cropMireds(v float64) float64 {
	return cropValue(v, float64(s.minimumMireds()), float64(s.maximumMireds()))
}

// applyStep is the engine's Apply: the values of one step, which writes to the host
// under the values of the call that started the transitions last
// ([ColorControlServer.stepContext]).
func (s *ColorControlServer) applyStep(changes []transition.Change) error {
	return s.applyChanges(s.stepContext(), changes)
}

// applyOf applies the targets a command reaches at once, one write for all of them,
// under ctx, the command's: a command that is given up ends the host's call.
func (s *ColorControlServer) applyOf(ctx context.Context) func(changes []transition.Change) error {
	return func(changes []transition.Change) error { return s.applyChanges(ctx, changes) }
}

// applyChanges is [ColorControlServer.applyStep] and [ColorControlServer.applyOf].
func (s *ColorControlServer) applyChanges(ctx context.Context, changes []transition.Change) error {
	moved := make([]datatype.AttributeID, len(changes))
	for i, c := range changes {
		moved[i] = c.Attribute
	}
	return s.updateOf(contract.WithOrigin(ctx, contract.OriginCommand), moved, func(st *colorState) {
		for _, c := range changes {
			st.setProperty(c.Attribute, c.Value)
		}
	})
}

// update changes the colour state: it pushes the new colour temperature to
// the [ccdef.ColorTemperatureWriter] and the new colour to the [ccdef.ColorWriter],
// then makes the state the attributes' values and reports what changed —
// the "Q" attributes by their quieter rules, the rest at once. A refused
// value leaves every attribute where it was.
//
// The writers run with commit held but not mu, so a writer may call
// [ColorControlServer.Set]. A Set that stored the device's colour while
// the writers ran wins: the update then stores nothing and reports
// nothing.
func (s *ColorControlServer) update(ctx context.Context, change func(st *colorState)) error {
	return s.updateOf(ctx, s.served, change)
}

// updateOf is [ColorControlServer.update] for a change of ids alone.
func (s *ColorControlServer) updateOf(ctx context.Context, ids []datatype.AttributeID, change func(st *colorState)) error {
	s.commit.Lock()
	defer s.commit.Unlock()
	s.mu.Lock()
	prev := s.st
	next := prev
	change(&next)
	ct, cw := s.writer, s.colorWriter
	gen := s.setGen
	if next != prev {
		inflight := next
		s.inflight = &inflight
	}
	s.mu.Unlock()
	if next == prev {
		return nil
	}
	err := func() error {
		defer func() { // a writer that panics confirms nothing either
			s.mu.Lock()
			s.inflight = nil
			s.mu.Unlock()
		}()
		return s.write(ctx, ct, cw, prev, next)
	}()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setGen != gen {
		return nil
	}
	s.st = next
	s.report(ctx, s.changes.Locked(&s.mu), contract.OriginFrom(ctx), ids, &prev, &next)
	return nil
}

// write pushes what changed between prev and next to the writers.
func (s *ColorControlServer) write(ctx context.Context, ct ccdef.ColorTemperatureWriter, cw ccdef.ColorWriter, prev, next colorState) error {
	if ct != nil && next.mireds != prev.mireds {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error { return ct.SetColorTemperatureMireds(ctx, next.mireds) }); err != nil {
			return fmt.Errorf("light: ColorTemperatureMireds write-through: %w", err)
		}
	}
	if cw != nil && next.color() != prev.color() {
		if err := s.changes.CallPort(ctx, func(ctx context.Context) error { return cw.SetColor(ctx, next.color()) }); err != nil {
			return fmt.Errorf("light: colour write-through: %w", err)
		}
	}
	return nil
}

// report is the one place a change of the colour state is reported: the
// attributes of ids that differ between prev and next, from origin, and those of
// plain, which are not the colour's. The change
// listeners see all of them at once, as matter.js's change observers do
// — the Datasource queues each committed change's notification with its
// session (Datasource.ts:1702-1708 at 2fc8945be), and a QuietEvent's own
// observers are not throttled (Events.ts:269-296, the throttle is its
// `online` view); on the wire the "Q" attributes follow their quieter
// rules (ServerBehaviorBacking.ts:256-264) — a quieter report it defers
// carries the origin of the attribute's last change before it — and the rest go at
// once. ctx is the change's context: the listeners and the
// quieters' reports see it.
//
// It queues the change in hold, the caller's hold of mu that stored it, and
// tells nothing itself.
func (s *ColorControlServer) report(ctx context.Context, hold *cluster.Storing, origin contract.Origin, ids []datatype.AttributeID, prev, next *colorState, plain ...contract.AttributeValue) {
	changed := append(changetx.Changed(changetx.Snapshot(ids, prev.attribute), next.attribute), plain...)
	if len(changed) == 0 {
		return
	}
	// Read before the hold takes changed over.
	var atOnce []datatype.AttributeID
	var quiet []*quietAttribute
	for i := range changed {
		if q := s.quiet[changed[i].ID]; q != nil {
			quiet = append(quiet, q)
		} else {
			atOnce = append(atOnce, changed[i].ID)
		}
	}
	hold.ChangedValues(ctx, origin, changed)
	for _, q := range quiet {
		hold.Then(func() {
			q.origin.Store(uint32(origin))
			q.Changed(ctx, false, false)
		})
	}
	hold.ReportFrom(ctx, origin, atOnce...)
}

// queue queues call behind the changes stored so far. It runs nothing: what an
// operation of the engine tells reaches the listeners once the operation let go
// of the engine and the command of [ColorControlServer.cmd]
// ([ColorControlServer.command]), which a command of theirs takes.
func (s *ColorControlServer) queue(call func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes.Locked(&s.mu).Then(call)
}

// command takes the turn of a command, waiting until ctx ends at most. done gives it
// back and then tells what the command changed, and what the host reported meanwhile.
func (s *ColorControlServer) command(ctx context.Context) (done func(), err error) {
	if err := s.cmd.LockContext(ctx); err != nil {
		return nil, fmt.Errorf("light: waiting for the running command: %w", err)
	}
	resume := s.changes.PauseChanges()
	return func() {
		s.cmd.Unlock()
		resume()
	}, nil
}

// tellingClock is the engine's clock: once a step has let go of the engine, what
// it changed is told.
type tellingClock struct {
	clock.Clock
	pause func() (resume func())
}

// AfterFunc implements [clock.Clock].
func (c tellingClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return c.Clock.AfterFunc(d, func() {
		defer c.pause()()
		f()
	})
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: every
// change at once — the colour, its modes and its loop whoever changed
// them ([ColorControlServer.report]), Options and
// StartUpColorTemperatureMireds, and RemainingTime when matter.js's
// #updateRemainingTime would report it.
//
// cb gets the change's context, its cancellation stripped.
func (s *ColorControlServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *ColorControlServer) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// OnAttributeReport implements [contract.AttributeReportNotifier]: what
// goes on the wire — the "Q" attributes by their quieter rules, at most
// once a second while a transition runs and the end flushing the last
// value, every other change at once.
//
// cb gets the reported change's context, its cancellation stripped.
func (s *ColorControlServer) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeReport(cb)
}

// The description's SelfReported implements
// [contract.ClusterDescription]: every attribute the server
// changes is reported by the server — the "Q" ones, RemainingTime, the
// colour modes where the server has more than one, and the colour loop's.
func (s *ColorControlServer) describeSelfReported() []datatype.AttributeID {
	ids := append(slices.Clone(quietAttributes), ccdef.AttrRemainingTime)
	modes := 0
	for _, m := range []ccdef.EnhancedColorModeEnum{ColorModeHueSaturation, ColorModeXY, ColorModeColorTemperature, ColorModeEnhancedHueSaturation} {
		if s.supportsColorMode(m) {
			modes++
		}
	}
	if modes > 1 {
		ids = append(ids, ccdef.AttrColorMode, ccdef.AttrEnhancedColorMode)
	}
	ids = append(ids, ccdef.AttrColorLoopActive, ccdef.AttrColorLoopDirection, ccdef.AttrColorLoopTime,
		ccdef.AttrColorLoopStartEnhancedHue, ccdef.AttrColorLoopStoredEnhancedHue)
	out := []datatype.AttributeID{}
	for _, id := range ids {
		if s.inst.Serves(id) {
			out = append(out, id)
		}
	}
	return out
}

// MatterClose implements [contract.Lifecycle]: a transition stops
// where it is, without a report (matter.js ColorControlServer
// [Symbol.asyncDispose]), and a report a quieter holds back is dropped
// with its timer, so no timer of the server outlives it, as LevelControl's
// MatterClose drops its own. The quieters stay usable.
//
// It waits for a running step or command, which may wait for the host, until
// ctx ends at most. It then returns ctx's error, and the transition stops with
// that operation's end.
func (s *ColorControlServer) MatterClose(ctx context.Context) error {
	err := s.engine.Close(ctx)
	stop := func() {
		for _, q := range s.quiet {
			q.Stop()
		}
	}
	// At once, whatever listener keeps the queue, and behind the changes that are
	// not told yet, which would arm them again.
	stop()
	st := s.changes.Lock(&s.mu)
	st.Then(stop)
	st.Unlock()
	if err != nil {
		return fmt.Errorf("light: close behind a running operation: %w", err)
	}
	return nil
}

// MatterStart implements [contract.Lifecycle]: ColorControlServer arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*ColorControlServer) MatterStart(context.Context) error { return nil }

// executes is matter.js #optionsAllowExecution.
func (s *ColorControlServer) executes(mask, override uint8) bool {
	s.mu.Lock()
	options := ((s.options &^ mask) | (override & mask)) & optionExecuteIfOff
	s.mu.Unlock()
	return options&optionExecuteIfOff != 0 || s.onOff == nil || s.onOff.OnOff()
}

// state returns a copy of the colour state.
func (s *ColorControlServer) state() colorState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// startTransition is matter.js #startTransition: a hue transition stops
// the other hue's, then the engine starts it.
func (s *ColorControlServer) startTransition(ctx context.Context, t transition.Transition) error {
	return s.startTransitions(ctx, t)
}

// startTransitions starts the transitions of one command as one
// (matter.js starts them inside the command's transaction, so the
// immediate ones commit together — one update, one write to the
// ColorWriter, #84): #startTransition's hue rule for each, then
// [transition.Engine.Start]. What applies at once is written to the host under ctx,
// the steps under its values ([ColorControlServer.stepContext]).
func (s *ColorControlServer) startTransitions(ctx context.Context, ts ...transition.Transition) error {
	s.stepCtx.Store(&armedContext{ctx: hostcall.Enter(ctx)})
	for _, t := range ts {
		switch t.Attribute {
		case ccdef.AttrCurrentHue:
			s.engine.Stop(ccdef.AttrEnhancedCurrentHue)
		case ccdef.AttrEnhancedCurrentHue:
			s.engine.Stop(ccdef.AttrCurrentHue)
		}
	}
	return s.engine.StartWith(s.applyOf(ctx), ts...)
}

// The properties matter.js's stops name (HUE_SATURATION_PROPERTIES and
// COLOR_PROPERTIES, ColorControlServer.ts:73-79 at 2fc8945be).
var (
	hueSaturationProperties = []datatype.AttributeID{ccdef.AttrCurrentHue, ccdef.AttrEnhancedCurrentHue, ccdef.AttrCurrentSaturation}
	colorProperties         = []datatype.AttributeID{ccdef.AttrCurrentHue, ccdef.AttrEnhancedCurrentHue, ccdef.AttrCurrentSaturation, ccdef.AttrCurrentX, ccdef.AttrCurrentY, ccdef.AttrColorTemperatureMireds}
)

// stopHueAndSaturationMovement is matter.js stopHueAndSaturationMovement.
func (s *ColorControlServer) stopHueAndSaturationMovement() {
	s.engine.Stop(ccdef.AttrCurrentHue)
	s.engine.Stop(ccdef.AttrEnhancedCurrentHue)
	s.engine.Stop(ccdef.AttrCurrentSaturation)
}

// stopAllColorMovement is matter.js stopAllColorMovement.
func (s *ColorControlServer) stopAllColorMovement() {
	s.engine.Stop(ccdef.AttrCurrentX)
	s.engine.Stop(ccdef.AttrCurrentY)
	s.engine.Stop(ccdef.AttrColorTemperatureMireds)
	s.stopHueAndSaturationMovement()
}

// stopColorTemperatureMovement is matter.js stopColorTemperatureMovement
// (ColorControlServer.ts:561-563 at 2fc8945be).
func (s *ColorControlServer) stopColorTemperatureMovement() {
	s.engine.Stop(ccdef.AttrColorTemperatureMireds)
}

// stopMoveStepLogic is matter.js stopMoveStepLogic
// (ColorControlServer.ts:1332-1341 at 2fc8945be): every colour movement
// stops except the enhanced hue of a moving colour loop.
func (s *ColorControlServer) stopMoveStepLogic() {
	if !s.colorLoopMovesHue() {
		s.engine.Stop(ccdef.AttrEnhancedCurrentHue)
	}
	s.engine.Stop(ccdef.AttrCurrentHue)
	s.engine.Stop(ccdef.AttrCurrentSaturation)
	s.engine.Stop(ccdef.AttrCurrentX)
	s.engine.Stop(ccdef.AttrCurrentY)
	s.engine.Stop(ccdef.AttrColorTemperatureMireds)
}

// stopHueAndSaturation is matter.js #stopHueAndSaturation
// (ColorControlServer.ts:571-580 at 2fc8945be), the Stop of MoveHue,
// EnhancedMoveHue and MoveSaturation: the hue and saturation movements
// stop — all but a moving colour loop's, which only ColorLoopSet stops —
// and the transition ends when the light is in the hue and saturation
// mode.
func (s *ColorControlServer) stopHueAndSaturation(ctx context.Context) {
	if s.colorLoopMovesHue() {
		s.stopMoveStepLogic()
	} else {
		s.stopHueAndSaturationMovement()
	}
	s.endTransitionsOfMode(ctx, ColorModeHueSaturation, hueSaturationProperties)
}

// endTransitions is matter.js #endTransitions (ColorControlServer.ts
// :1851-1866 at 2fc8945be): the transitions of attrs end as the command's
// cancel — the enhanced hue of a moving colour loop excepted — which
// reports their values, then RemainingTime where it changed (0 once
// nothing steps). (The application-stated transitionEndTime it also
// clears is not ported, BD-Matter-LevelControl-NativeRamp.) The reports
// are told under ctx, the command's.
func (s *ColorControlServer) endTransitions(ctx context.Context, attrs []datatype.AttributeID) {
	s.stepCtx.Store(&armedContext{ctx: hostcall.Enter(ctx)})
	loopHueMoves := s.colorLoopMovesHue()
	ended := make([]datatype.AttributeID, 0, len(attrs))
	for _, attr := range attrs {
		if !loopHueMoves || attr != ccdef.AttrEnhancedCurrentHue {
			ended = append(ended, attr)
		}
	}
	s.engine.Cancel(ended...)
}

// endTransitionsOfMode is matter.js #endTransitionsOfMode
// (ColorControlServer.ts:1879-1884 at 2fc8945be): a Stop for another
// colour mode than the current one leaves the transition alone, as only a
// movement of the current mode can run.
func (s *ColorControlServer) endTransitionsOfMode(ctx context.Context, mode ccdef.EnhancedColorModeEnum, attrs []datatype.AttributeID) {
	if s.state().mode != mode {
		return
	}
	s.endTransitions(ctx, attrs)
}

// colorLoopMovesHue is matter.js colorLoopMovesHue
// (ColorControlServer.ts:1209-1216 at 2fc8945be): ColorLoopSet started the
// loop's movement and nothing ended it, ColorLoopActive is Active and the
// light is in the enhanced hue mode.
func (s *ColorControlServer) colorLoopMovesHue() bool {
	st := s.state()
	return s.loopEngaged.Load() && st.loopActive == colorLoopActiveActive && st.enhancedMode == ColorModeEnhancedHueSaturation
}

// transitionTo is matter.js #transitionTo (ColorControlServer.ts:1817-1826
// at 2fc8945be): a linear property moves to target cropped to its range
// first (rangeOf, :96-110), so the movement to a bound takes the whole
// transition time. The rate comes from the engine's own read of the
// current value (RateFrom), as matter.js computes it in the same
// synchronous handler that starts the transition.
func (s *ColorControlServer) transitionTo(attr datatype.AttributeID, target, transitionTime float64) transition.Transition {
	target = s.cropToRange(attr, target)
	return transition.Transition{
		Attribute: attr, Target: target,
		RateFrom: func(current float64) float64 { return (target - current) / transitionTime * 10 },
	}
}

// cropToRange crops v to the range of a linear colour property (matter.js
// rangeOf, ColorControlServer.ts:96-110 at 2fc8945be).
func (s *ColorControlServer) cropToRange(attr datatype.AttributeID, v float64) float64 {
	switch attr {
	case ccdef.AttrCurrentSaturation:
		return cropValue(v, minSaturationValue, maxSaturationValue)
	case ccdef.AttrCurrentX, ccdef.AttrCurrentY:
		return cropValue(v, minCIEXYValue, maxCIEXYValue)
	case ccdef.AttrColorTemperatureMireds:
		return s.cropMireds(v)
	}
	return v
}

// ReportColorTemperatureNow reports the colour temperature's held value at
// once unless it has a transition of its own: the end of a LevelControl
// transition it moves with is that movement's end (matter.js
// LevelControlServer transition's onEnd → transitions.reportNow(
// "colorTemperatureMireds"), LevelControlServer.ts:637-642, Transitions.ts
// :232-236 at 2fc8945be). It implements
// levelcontrol.ColorTemperatureCoupling.
func (s *ColorControlServer) ReportColorTemperatureNow() {
	defer s.changes.PauseChanges()()
	s.engine.ReportNow(ccdef.AttrColorTemperatureMireds)
}

// FollowLevel begins an operation of the LevelControl server that may move the
// colour temperature: what changes here meanwhile, by
// [ColorControlServer.SyncColorTemperatureWithLevel] and
// [ColorControlServer.ReportColorTemperatureNow] above all, is told when done is
// called, once the operation holds no lock a command of LevelControl takes. Each
// done is called once. The two tell by themselves outside such an operation.
func (s *ColorControlServer) FollowLevel() (done func()) { return s.changes.PauseChanges() }

// CallLevelPort calls a host's port of the operation [ColorControlServer.FollowLevel]
// began: what changes here meanwhile, and not by the operation, does not wait for it.
func (s *ColorControlServer) CallLevelPort(ctx context.Context, call func(ctx context.Context) error) error {
	return s.changes.CallPort(ctx, call)
}

// SyncColorTemperatureWithLevel moves the colour temperature to the value
// level maps to while LevelControl's CoupleColorTempToLevel option is in
// effect and the light is in the colour temperature mode: matter.js
// ColorControlServer.syncColorTemperatureWithLevel and
// syncColorTemperatureWithLevelLogic. The minimum level maps to the
// physical maximum, the maximum level to CoupleColorTempToLevelMinMireds,
// a level in between linearly; the value applies at once. It implements
// levelcontrol.ColorTemperatureCoupling.
func (s *ColorControlServer) SyncColorTemperatureWithLevel(ctx context.Context, level uint8) error {
	done, err := s.command(ctx)
	if err != nil {
		return err
	}
	defer done()
	if st := s.state(); st.mode != ColorModeColorTemperature && st.enhancedMode != ColorModeColorTemperature {
		return nil
	}
	// Mirrors matter.js
	// packages/node/src/behaviors/color-control/ColorControlServer.ts:1690
	// at 2fc8945be (tempCoupleMin: coupleColorTempToLevelMinMireds, else the minimum).
	coupleMin := float64(s.minimumMireds())
	if m := s.cfg.CoupleColorTempToLevelMinMireds; m != 0 {
		coupleMin = float64(m)
	}
	physMax := float64(s.maximumMireds())
	var mireds float64
	switch {
	case level <= minCurrentLevel:
		mireds = physMax
	case level >= maxCurrentLevel:
		mireds = coupleMin
	default:
		mireds = physMax - math.Floor((physMax-coupleMin)*float64(level)/(maxCurrentLevel-minCurrentLevel+1))
	}
	return s.moveToColorTemperatureLogic(ctx, mireds, 0)
}

// armedContext is the context a transition's steps run under.
type armedContext struct{ ctx context.Context }

// stepContext is the context the engine's steps hand the host's writers:
// the values of the call that started the transitions last — the host's
// handler context among them (node.Config.HandlerContext, issue 810), so
// a step a controller's command started does not reach the host
// context-less — entered (hostcall.Enter; the changes it reports name OriginCommand themselves), since the steps
// outlive it. context.Background() before any transition started: no request has armed one. The engine applies the
// steps of every running transition together, so one context serves them all.
func (s *ColorControlServer) stepContext() context.Context {
	if a := s.stepCtx.Load(); a != nil {
		return a.ctx
	}
	return context.Background()
}
