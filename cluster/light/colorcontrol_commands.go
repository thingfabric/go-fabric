// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"context"
	"math"

	"thingfabric.dev/go-fabric/cluster/spec"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/transition"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// MatterInvoke handles the commands of the feature selection as matter.js
// ColorControlServer does; a command the selection does not serve is
// UNSUPPORTED_COMMAND. Each mirrors the matter.js command of the same name
// and the *Logic method it delegates to: the request is validated, then
// the rate or step size the command forbids to be 0, then the ExecuteIfOff
// gate (#optionsAllowExecution), then the colour mode switch, then the
// transition.
func (s *ColorControlServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.inst.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("light: command 0x%02X is not supported", cmdID)
	}
	if resp, handled, err := s.host.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	s.cmd.Lock()
	defer s.cmd.Unlock()
	s.mu.Lock()
	prev, gen := s.st, s.setGen
	s.mu.Unlock()
	s.endsScene = false
	err := s.invoke(ctx, cmdID, fields)
	if err != nil {
		s.rollback(ctx, prev, gen)
		return nil, err
	}
	// The scene ends with the command's success, never before it: a
	// command that fails afterwards keeps the scene with the rest of the
	// state its rollback restores, as LevelControl's
	// transitionAndInvalidate does (R2-P6-err-1404).
	// matter.js invalidates where the command marks (ColorControlServer.ts:597), inside the command's
	// transaction, whose rollback (CommandInvokeResponse.ts:516) restores state, sceneValid included
	// (ScenesManagementServer.ts:978; inferred, not run).
	if s.endsScene {
		s.invalidateScenes()
	}
	return nil, nil
}

// rollback restores the state a failed command started from — its mode
// switch included, which changed state without the writers — as
// matter.js's transaction rolls back every state change of a command
// that throws. A colour the device reported meanwhile
// ([ColorControlServer.Set], setGen moved) stands.
//
// The rollback is told under ctx, the failed command's.
func (s *ColorControlServer) rollback(ctx context.Context, prev colorState, gen uint64) {
	s.commit.Lock()
	defer s.commit.Unlock()
	s.mu.Lock()
	cur := s.st
	if s.setGen != gen || cur == prev {
		s.mu.Unlock()
		return
	}
	s.st = prev
	s.mu.Unlock()
	s.report(ctx, nil, contract.OriginCommand, cur, prev)
}

func (s *ColorControlServer) invoke(ctx context.Context, cmdID datatype.CommandID, fields any) error { //nolint:gocyclo // a dispatch table: one case per command
	switch cmdID {
	case ccdef.CmdMoveToHue:
		return s.moveToHue(ctx, fields)
	case ccdef.CmdMoveHue:
		return s.moveHue(ctx, fields)
	case ccdef.CmdStepHue:
		return s.stepHue(ctx, fields)
	case ccdef.CmdMoveToSaturation:
		return s.moveToSaturation(ctx, fields)
	case ccdef.CmdMoveSaturation:
		return s.moveSaturation(ctx, fields)
	case ccdef.CmdStepSaturation:
		return s.stepSaturation(ctx, fields)
	case ccdef.CmdMoveToHueAndSaturation:
		return s.moveToHueAndSaturation(ctx, fields)
	case ccdef.CmdMoveToColor:
		return s.moveToColor(ctx, fields)
	case ccdef.CmdMoveColor:
		return s.moveColor(ctx, fields)
	case ccdef.CmdStepColor:
		return s.stepColor(ctx, fields)
	case ccdef.CmdMoveToColorTemperature:
		return s.moveToColorTemperature(ctx, fields)
	case ccdef.CmdEnhancedMoveToHue:
		return s.enhancedMoveToHue(ctx, fields)
	case ccdef.CmdEnhancedMoveHue:
		return s.enhancedMoveHue(ctx, fields)
	case ccdef.CmdEnhancedStepHue:
		return s.enhancedStepHue(ctx, fields)
	case ccdef.CmdEnhancedMoveToHueAndSaturation:
		return s.enhancedMoveToHueAndSaturation(ctx, fields)
	case ccdef.CmdColorLoopSet:
		return s.colorLoopSet(ctx, fields)
	case ccdef.CmdStopMoveStep:
		return s.stopMoveStep(ctx, fields)
	case ccdef.CmdMoveColorTemperature:
		return s.moveColorTemperature(ctx, fields)
	case ccdef.CmdStepColorTemperature:
		return s.stepColorTemperature(ctx, fields)
	}
	return im.UnsupportedCommandf("light: command 0x%02X is not supported", cmdID)
}

// assertRate is matter.js #assertRate.
func assertRate(mode ccdef.MoveModeEnum, rate float64) error {
	if (mode == ccdef.MoveModeUp || mode == ccdef.MoveModeDown) && rate == 0 {
		return spec.Errorf(contract.StatusInvalidCommand, "light: a move Up or Down with Rate 0")
	}
	return nil
}

// assertStepSize is matter.js #assertStepSize.
func assertStepSize(step float64, what string) error {
	if step == 0 {
		return spec.Errorf(contract.StatusInvalidCommand, "%s", "light: "+what+" step of size 0")
	}
	return nil
}

// moveSign is +1 for Up, -1 otherwise (matter.js `moveMode === Up ? 1 : -1`).
func moveSign[T ~uint8](mode, up T) float64 {
	if mode == up {
		return 1
	}
	return -1
}

// --- hue and saturation (HS, EHUE) -----------------------------------------

func (s *ColorControlServer) moveToHue(ctx context.Context, fields any) error {
	r, err := moveToHueFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setHueColorMode(ctx, false); err != nil {
		return err
	}
	return s.moveToHueLogic(ctx, float64(r.Hue), r.Direction, float64(r.TransitionTime), false)
}

// moveToHueLogic is matter.js moveToHueLogic (ColorControlServer.ts
// :478-497 at effbe2151): the rate from the distance the direction implies
// (hueDistance) over TransitionTime; the transition covers the distance
// the rate's sign gives (the engine's DirectionalDistance), as matter.js
// starts it without a distance function of its own.
func (s *ColorControlServer) moveToHueLogic(ctx context.Context, target float64, direction ccdef.DirectionEnum, transitionTime float64, enhanced bool) error {
	return s.startTransition(ctx, s.hueTransition(target, direction, transitionTime, enhanced))
}

// hueTransition is the transition moveToHueLogic starts.
func (s *ColorControlServer) hueTransition(target float64, direction ccdef.DirectionEnum, transitionTime float64, enhanced bool) transition.Transition {
	attr, maxHue := ccdef.AttrCurrentHue, float64(maxHueValue)
	if enhanced {
		attr, maxHue = ccdef.AttrEnhancedCurrentHue, maxEnhancedHueValue
	}
	// The rate from the engine's own read of the current hue (RateFrom), so
	// a step of a running transition cannot land between the read and the
	// start (R2-P6-conc-1407); the state's hue is the fallback the engine
	// keeps for an unknown value.
	rate := func(current float64) float64 {
		return hueDistance(current, target, direction, maxHue) / transitionTime * 10
	}
	current, _ := s.state().property(attr)
	return transition.Transition{Attribute: attr, Rate: rate(current), RateFrom: rate, Target: target}
}

// hueDistance is the signed distance from current to target in direction
// on a wheel of the hues 0..maxHue (254, or 65535 for the enhanced hue),
// both included, so its span is maxHue+1. The sign is the direction of
// travel, so distance / TransitionTime is the rate; an equal hue is no
// distance (matter.js #getHueDistanceByDirection, ColorControlServer.ts
// :1720-1744 at effbe2151). An unknown direction, an implementation error
// there, is no distance either.
func hueDistance(current, target float64, direction ccdef.DirectionEnum, maxHue float64) float64 {
	up := transition.AddWithOverflow(target-current, 0, 0, maxHue)
	if up == 0 {
		return 0
	}
	down := up - (maxHue + 1)
	switch direction {
	case ccdef.DirectionUp:
		return up
	case ccdef.DirectionDown:
		return down
	case ccdef.DirectionShortest:
		if up > -down {
			return down
		}
		return up
	case ccdef.DirectionLongest:
		if up > -down {
			return up
		}
		return down
	}
	return 0
}

func (s *ColorControlServer) moveHue(ctx context.Context, fields any) error {
	r, err := moveHueFields(fields)
	if err != nil {
		return err
	}
	return s.moveHueCommand(ctx, r.MoveMode, float64(r.Rate), uint8(r.OptionsMask), uint8(r.OptionsOverride), false)
}

// moveHueCommand is matter.js moveHue / enhancedMoveHue
// (ColorControlServer.ts:509-518, :1055-1064 at effbe2151): Stop ends the
// hue and saturation movements and leaves the colour mode as it is; Up
// and Down switch to the hue mode and move without end at Rate per
// second.
func (s *ColorControlServer) moveHueCommand(ctx context.Context, mode ccdef.MoveModeEnum, rate float64, mask, override uint8, enhanced bool) error {
	if err := assertRate(mode, rate); err != nil {
		return err
	}
	if !s.executes(mask, override) {
		return nil
	}
	if mode == ccdef.MoveModeStop {
		s.stopHueAndSaturation(ctx)
		return nil
	}
	if err := s.setHueColorMode(ctx, enhanced); err != nil {
		return err
	}
	return s.moveHueLogic(ctx, mode, rate, enhanced)
}

// moveHueLogic is matter.js moveHueLogic.
func (s *ColorControlServer) moveHueLogic(ctx context.Context, mode ccdef.MoveModeEnum, rate float64, enhanced bool) error {
	attr := ccdef.AttrCurrentHue
	if enhanced {
		attr = ccdef.AttrEnhancedCurrentHue
	}
	return s.startTransition(ctx, transition.Transition{Attribute: attr, Rate: rate * moveSign(mode, ccdef.MoveModeUp), NoTarget: true})
}

func (s *ColorControlServer) stepHue(ctx context.Context, fields any) error {
	r, err := stepHueFields(fields)
	if err != nil {
		return err
	}
	return s.stepHueCommand(ctx, r.StepMode, float64(r.StepSize), float64(r.TransitionTime), uint8(r.OptionsMask), uint8(r.OptionsOverride), false)
}

// stepHueCommand is matter.js stepHue / enhancedStepHue.
func (s *ColorControlServer) stepHueCommand(ctx context.Context, mode ccdef.StepModeEnum, step, transitionTime float64, mask, override uint8, enhanced bool) error {
	what := "Hue"
	if enhanced {
		what = "Enhanced Hue"
	}
	if err := assertStepSize(step, what); err != nil {
		return err
	}
	if !s.executes(mask, override) {
		return nil
	}
	if err := s.setHueColorMode(ctx, enhanced); err != nil {
		return err
	}
	return s.stepHueLogic(ctx, mode, step, transitionTime, enhanced)
}

// stepHueLogic is matter.js stepHueLogic: StepSize round the wheel from
// the current hue (addValueWithOverflow), over TransitionTime.
func (s *ColorControlServer) stepHueLogic(ctx context.Context, mode ccdef.StepModeEnum, step, transitionTime float64, enhanced bool) error {
	attr, maxHue := ccdef.AttrCurrentHue, float64(maxHueValue)
	if enhanced {
		attr, maxHue = ccdef.AttrEnhancedCurrentHue, maxEnhancedHueValue
	}
	sign := moveSign(mode, ccdef.StepModeUp)
	// The target from the engine's own read of the current hue
	// (TargetFrom, decision 164), the state's hue the fallback for an
	// unknown value.
	target := func(current float64) float64 {
		return transition.AddWithOverflow(current, step*sign, minHueValue, maxHue)
	}
	current, _ := s.state().property(attr)
	return s.startTransition(ctx, transition.Transition{
		Attribute:  attr,
		Rate:       step / transitionTime * 10 * sign,
		Target:     target(current),
		TargetFrom: target,
	})
}

func (s *ColorControlServer) moveToSaturation(ctx context.Context, fields any) error {
	r, err := moveToSaturationFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.endScene()
	if err := s.setColorMode(ctx, ColorModeHueSaturation); err != nil {
		return err
	}
	return s.moveToSaturationLogic(ctx, float64(r.Saturation), float64(r.TransitionTime))
}

// moveToSaturationLogic is matter.js moveToSaturationLogic
// (ColorControlServer.ts:679-681 at effbe2151): #transitionTo.
func (s *ColorControlServer) moveToSaturationLogic(ctx context.Context, target, transitionTime float64) error {
	return s.startTransition(ctx, s.transitionTo(ccdef.AttrCurrentSaturation, target, transitionTime))
}

func (s *ColorControlServer) moveSaturation(ctx context.Context, fields any) error {
	r, err := moveSaturationFields(fields)
	if err != nil {
		return err
	}
	if err := assertRate(r.MoveMode, float64(r.Rate)); err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	// matter.js moveSaturation (ColorControlServer.ts:692-703 at
	// effbe2151): Stop before the colour mode switch.
	if r.MoveMode == ccdef.MoveModeStop {
		s.stopHueAndSaturation(ctx)
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeHueSaturation); err != nil {
		return err
	}
	// matter.js moveSaturationLogic (ColorControlServer.ts:714-722): to the
	// bound in the direction of travel, which a light without managed
	// transitions takes at once.
	up := r.MoveMode == ccdef.MoveModeUp
	target := float64(minSaturationValue)
	if up {
		target = maxSaturationValue
	}
	return s.startTransition(ctx, transition.Transition{
		Attribute: ccdef.AttrCurrentSaturation, Rate: float64(r.Rate) * moveSign(r.MoveMode, ccdef.MoveModeUp), Target: target,
	})
}

func (s *ColorControlServer) stepSaturation(ctx context.Context, fields any) error {
	r, err := stepSaturationFields(fields)
	if err != nil {
		return err
	}
	if err := assertStepSize(float64(r.StepSize), "Saturation"); err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeHueSaturation); err != nil {
		return err
	}
	// matter.js stepSaturationLogic (ColorControlServer.ts:759-771 at
	// effbe2151): #transitionTo the current saturation plus the step.
	step := float64(r.StepSize) * moveSign(r.StepMode, ccdef.StepModeUp)
	return s.startTransition(ctx, s.stepTo(ccdef.AttrCurrentSaturation, step, float64(r.TransitionTime), nil))
}

// stepTo is matter.js #transitionTo of the current value plus change
// (ColorControlServer.ts:1817-1826 at effbe2151), the current value the
// engine's own read (TargetFrom, decision 164): the target cropped first
// — to bound when given, then to the property's range — and the rate from
// the cropped distance, so the movement to a bound takes the whole
// transition time.
func (s *ColorControlServer) stepTo(attr datatype.AttributeID, change, transitionTime float64, bound func(float64) float64) transition.Transition {
	target := func(current float64) float64 {
		v := current + change
		if bound != nil {
			v = bound(v)
		}
		return s.cropToRange(attr, v)
	}
	current, _ := s.state().property(attr)
	return transition.Transition{
		Attribute: attr, Target: target(current), TargetFrom: target,
		RateFrom: func(current float64) float64 { return (target(current) - current) / transitionTime * 10 },
	}
}

func (s *ColorControlServer) moveToHueAndSaturation(ctx context.Context, fields any) error {
	r, err := moveToHueAndSaturationFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.endScene()
	if err := s.setHueColorMode(ctx, false); err != nil {
		return err
	}
	return s.moveToHueAndSaturationLogic(ctx, float64(r.Hue), float64(r.Saturation), float64(r.TransitionTime), false)
}

// moveToHueAndSaturationLogic is matter.js moveToHueAndSaturationLogic and
// moveToEnhancedHueAndSaturationLogic: the shortest way round to the hue,
// then the saturation, over the same TransitionTime.
func (s *ColorControlServer) moveToHueAndSaturationLogic(ctx context.Context, hue, saturation, transitionTime float64, enhanced bool) error {
	// Both as one command's transitions (matter.js moveToHueAndSaturationLogic
	// starts them in one transaction): one update, one write.
	return s.startTransitions(ctx,
		s.hueTransition(hue, ccdef.DirectionShortest, transitionTime, enhanced),
		s.transitionTo(ccdef.AttrCurrentSaturation, saturation, transitionTime),
	)
}

func (s *ColorControlServer) enhancedMoveToHue(ctx context.Context, fields any) error {
	r, err := enhancedMoveToHueFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setHueColorMode(ctx, true); err != nil {
		return err
	}
	return s.moveToHueLogic(ctx, float64(r.EnhancedHue), r.Direction, float64(r.TransitionTime), true)
}

func (s *ColorControlServer) enhancedMoveHue(ctx context.Context, fields any) error {
	r, err := enhancedMoveHueFields(fields)
	if err != nil {
		return err
	}
	return s.moveHueCommand(ctx, r.MoveMode, float64(r.Rate), uint8(r.OptionsMask), uint8(r.OptionsOverride), true)
}

func (s *ColorControlServer) enhancedStepHue(ctx context.Context, fields any) error {
	r, err := enhancedStepHueFields(fields)
	if err != nil {
		return err
	}
	return s.stepHueCommand(ctx, r.StepMode, float64(r.StepSize), float64(r.TransitionTime), uint8(r.OptionsMask), uint8(r.OptionsOverride), true)
}

func (s *ColorControlServer) enhancedMoveToHueAndSaturation(ctx context.Context, fields any) error {
	r, err := enhancedMoveToHueAndSaturationFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.endScene()
	if err := s.setHueColorMode(ctx, true); err != nil {
		return err
	}
	return s.moveToHueAndSaturationLogic(ctx, float64(r.EnhancedHue), float64(r.Saturation), float64(r.TransitionTime), true)
}

// --- xy (XY) ------------------------------------------------------------------

func (s *ColorControlServer) moveToColor(ctx context.Context, fields any) error {
	r, err := moveToColorFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.endScene()
	if err := s.setColorMode(ctx, ColorModeXY); err != nil {
		return err
	}
	return s.moveToColorLogic(ctx, float64(r.ColorX), float64(r.ColorY), float64(r.TransitionTime))
}

// moveToColorLogic is matter.js moveToColorLogic (ColorControlServer.ts
// :857-861 at effbe2151): x and y each #transitionTo its target, started
// as one command's transitions so that an immediate move applies both in
// one update — one write to the ColorWriter with both targets (#84). The
// rates come from the engine's own read of x and y (RateFrom,
// R2-P6-conc-1407).
func (s *ColorControlServer) moveToColorLogic(ctx context.Context, x, y, transitionTime float64) error {
	return s.startTransitions(ctx,
		s.transitionTo(ccdef.AttrCurrentX, x, transitionTime),
		s.transitionTo(ccdef.AttrCurrentY, y, transitionTime),
	)
}

// moveColor is matter.js moveColor and moveColorLogic
// (ColorControlServer.ts:871-918 at effbe2151): x and y at RateX / RateY
// per second towards the bound in their direction, which a light without
// managed transitions takes at once; an axis with rate 0 holds its value
// (#moveXy); both rates 0 stop every colour movement and end the
// transition as StopMoveStep does, without a mode switch.
func (s *ColorControlServer) moveColor(ctx context.Context, fields any) error {
	r, err := moveColorFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if r.RateX == 0 && r.RateY == 0 {
		s.stopMoveStepCommand(ctx)
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeXY); err != nil {
		return err
	}
	return s.moveXy(ctx, float64(r.RateX), float64(r.RateY), func(attr datatype.AttributeID, rate float64) transition.Transition {
		target := float64(minCIEXYValue)
		if rate > 0 {
			target = maxCIEXYValue
		}
		return transition.Transition{Attribute: attr, Rate: rate, Target: target}
	})
}

// moveXy is matter.js #moveXy and #holdAxis (ColorControlServer.ts:968-983 at
// effbe2151), in one command: x and y move where their change is not 0; an
// axis without a change stays at its value, and a transition a previous
// command still runs on it is cancelled.
func (s *ColorControlServer) moveXy(ctx context.Context, changeX, changeY float64, moveAxis func(attr datatype.AttributeID, change float64) transition.Transition) error {
	s.stepCtx.Store(&armedContext{ctx: hostcall.Enter(ctx)})
	c := s.engine.Command()
	defer c.Conclude()
	var ts []transition.Transition
	for _, axis := range []struct {
		attr   datatype.AttributeID
		change float64
	}{{ccdef.AttrCurrentX, changeX}, {ccdef.AttrCurrentY, changeY}} {
		switch {
		case axis.change != 0:
			ts = append(ts, moveAxis(axis.attr, axis.change))
		case s.engine.Active(axis.attr):
			c.Cancel(axis.attr)
		}
	}
	return c.Start(ts...)
}

// stepColor is matter.js stepColor and stepColorLogic: StepX / StepY from
// the current x / y over TransitionTime, cropped to the range, an axis
// with step 0 held; both 0 is refused before the ExecuteIfOff gate.
func (s *ColorControlServer) stepColor(ctx context.Context, fields any) error {
	r, err := stepColorFields(fields)
	if err != nil {
		return err
	}
	if r.StepX == 0 && r.StepY == 0 {
		return spec.Errorf(contract.StatusInvalidCommand, "light: StepColor with StepX and StepY 0")
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeXY); err != nil {
		return err
	}
	// matter.js stepColorLogic (ColorControlServer.ts:958-962 at
	// effbe2151): #transitionTo the current value plus the step, the idle
	// axis held.
	tt := float64(r.TransitionTime)
	return s.moveXy(ctx, float64(r.StepX), float64(r.StepY), func(attr datatype.AttributeID, step float64) transition.Transition {
		return s.stepTo(attr, step, tt, nil)
	})
}

// --- colour temperature (CT) --------------------------------------------------

// moveToColorTemperature is matter.js moveToColorTemperature: a rate from
// TransitionTime (a zero one is infinite, so the target applies at once),
// the target cropped to the physical range where it lies beyond it.
func (s *ColorControlServer) moveToColorTemperature(ctx context.Context, fields any) error {
	r, err := moveToColorTemperatureFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeColorTemperature); err != nil {
		return err
	}
	return s.moveToColorTemperatureLogic(ctx, float64(r.ColorTemperatureMireds), float64(r.TransitionTime))
}

// moveToColorTemperatureLogic is matter.js moveToColorTemperatureLogic
// (ColorControlServer.ts:1016-1018 at effbe2151): #transitionTo, the
// target cropped to the physical range before the rate.
func (s *ColorControlServer) moveToColorTemperatureLogic(ctx context.Context, target, transitionTime float64) error {
	return s.startTransition(ctx, s.transitionTo(ccdef.AttrColorTemperatureMireds, target, transitionTime))
}

// moveColorTemperature is matter.js moveColorTemperature and
// moveColorTemperatureLogic (ColorControlServer.ts:1353-1416 at
// effbe2151): Up or Down at Rate mireds per second towards the bound the
// command names (0 is the physical one), a zero Rate refused. Stop, before
// any colour mode switch, stops the colour temperature movement alone and
// ends the transition when the light is in the colour temperature mode;
// hue and saturation keep moving (owner decision 2026-12-20, following
// matter.js; BD-chip-ColorControl-MoveColorTemperatureStop retired).
func (s *ColorControlServer) moveColorTemperature(ctx context.Context, fields any) error {
	r, err := moveColorTemperatureFields(fields)
	if err != nil {
		return err
	}
	if err := assertRate(r.MoveMode, float64(r.Rate)); err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if r.MoveMode == ccdef.MoveModeStop {
		s.stopColorTemperatureMovement()
		s.endTransitionsOfMode(ctx, ColorModeColorTemperature, []datatype.AttributeID{ccdef.AttrColorTemperatureMireds})
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeColorTemperature); err != nil {
		return err
	}
	lower, upper := s.commandBounds(r.ColorTemperatureMinimumMireds, r.ColorTemperatureMaximumMireds)
	target := upper
	if r.MoveMode != ccdef.MoveModeUp {
		target = lower
	}
	return s.startTransition(ctx, transition.Transition{
		Attribute: ccdef.AttrColorTemperatureMireds, Rate: float64(r.Rate) * moveSign(r.MoveMode, ccdef.MoveModeUp), Target: target,
	})
}

// stepColorTemperature is matter.js stepColorTemperature and
// stepColorTemperatureLogic (ColorControlServer.ts:1429-1491 at
// effbe2151): StepSize from the current value, cropped to the bounds the
// command names, then #transitionTo — the rate from the cropped distance;
// a zero StepSize is refused.
func (s *ColorControlServer) stepColorTemperature(ctx context.Context, fields any) error {
	r, err := stepColorTemperatureFields(fields)
	if err != nil {
		return err
	}
	step := float64(r.StepSize)
	if err := assertStepSize(step, "ColorTemperature"); err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	if err := s.setColorMode(ctx, ColorModeColorTemperature); err != nil {
		return err
	}
	lower, upper := s.commandBounds(r.ColorTemperatureMinimumMireds, r.ColorTemperatureMaximumMireds)
	sign := moveSign(r.StepMode, ccdef.StepModeUp)
	bound := func(v float64) float64 { return cropValue(v, lower, upper) }
	return s.startTransition(ctx, s.stepTo(ccdef.AttrColorTemperatureMireds, step*sign, float64(r.TransitionTime), bound))
}

// commandBounds is the colour temperature range a Move / Step command
// names: a zero bound is the physical one, and both are cropped to the
// physical range (matter.js moveColorTemperature / stepColorTemperature).
func (s *ColorControlServer) commandBounds(minimum, maximum uint16) (lower, upper float64) {
	if minimum == 0 {
		minimum = s.minimumMireds()
	}
	if maximum == 0 {
		maximum = s.maximumMireds()
	}
	return s.cropMireds(float64(minimum)), s.cropMireds(float64(maximum))
}

// --- colour loop (CL) and StopMoveStep ---------------------------------------

// colorLoopSet is matter.js colorLoopSet (ColorControlServer.ts:1145-1198
// at effbe2151): the flags select which of direction, time and start hue
// are taken; a changed direction or time restarts a moving loop from the
// current hue; Activate switches to the enhanced hue mode, keeps the
// current enhanced hue to restore and loops from the start or the current
// hue; Deactivate of an active loop stops it (#stopColorLoop).
func (s *ColorControlServer) colorLoopSet(ctx context.Context, fields any) error {
	r, err := colorLoopSetFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.endScene()
	changed := false
	if err := s.update(ctx, func(st *colorState) {
		if r.UpdateFlags&ccdef.UpdateFlagsUpdateDirection != 0 && st.loopDirection != uint8(r.Direction) {
			st.loopDirection = uint8(r.Direction)
			changed = true
		}
		if r.UpdateFlags&ccdef.UpdateFlagsUpdateTime != 0 && st.loopTime != r.Time {
			st.loopTime = r.Time
			changed = true
		}
		if r.UpdateFlags&ccdef.UpdateFlagsUpdateStartHue != 0 {
			st.loopStart = r.StartHue
		}
	}); err != nil {
		return err
	}
	st := s.state()
	switch {
	case r.UpdateFlags&ccdef.UpdateFlagsUpdateAction != 0 && r.Action == ccdef.ColorLoopActionDeactivate:
		if st.loopActive == colorLoopActiveActive {
			return s.stopColorLoop(ctx)
		}
		return nil
	case r.UpdateFlags&ccdef.UpdateFlagsUpdateAction != 0:
		if err := s.setEnhancedColorMode(ctx, ColorModeEnhancedHueSaturation); err != nil {
			return err
		}
		if err := s.update(ctx, func(st *colorState) {
			st.loopStored = st.enhancedHue
			st.loopActive = colorLoopActiveActive
		}); err != nil {
			return err
		}
		st = s.state()
		if r.Action == ccdef.ColorLoopActionActivateFromColorLoopStartEnhancedHue {
			return s.startColorLoop(ctx, st.loopStart)
		}
		return s.startColorLoop(ctx, st.enhancedHue)
	case changed && s.colorLoopMovesHue():
		return s.startColorLoop(ctx, st.enhancedHue)
	}
	return nil
}

// startColorLoop is matter.js #startColorLoop
// (ColorControlServer.ts:1234-1238 at effbe2151): only after
// startColorLoopLogic has returned does the enhanced hue begin to move.
func (s *ColorControlServer) startColorLoop(ctx context.Context, startHue uint16) error {
	if err := s.startColorLoopLogic(ctx, startHue); err != nil {
		return err
	}
	s.loopEngaged.Store(true)
	return nil
}

// endColorLoopMovement is matter.js #endColorLoopMovement
// (ColorControlServer.ts:1244-1251 at effbe2151): it ends a loop's movement
// of the enhanced hue (stopColorLoopLogic); ColorLoopActive is left as it is.
func (s *ColorControlServer) endColorLoopMovement() {
	if !s.loopEngaged.Load() {
		return
	}
	s.engine.Stop(ccdef.AttrEnhancedCurrentHue) // stopColorLoopLogic
	s.loopEngaged.Store(false)
}

// stopColorLoop is matter.js #stopColorLoop (ColorControlServer.ts
// :1260-1273 at effbe2151): the loop's movement ends, ColorLoopActive
// becomes inactive and the kept enhanced hue returns where the enhanced
// hue mode is still set — a command that switched the mode left the loop
// active without a hue to restore.
func (s *ColorControlServer) stopColorLoop(ctx context.Context) error {
	s.endColorLoopMovement()
	return s.update(ctx, func(st *colorState) {
		if st.loopActive != colorLoopActiveActive {
			return
		}
		st.loopActive = colorLoopActiveInactive
		if st.enhancedMode == ColorModeEnhancedHueSaturation {
			st.enhancedHue = st.loopStored
		}
	})
}

// startColorLoopLogic is matter.js startColorLoopLogic
// (ColorControlServer.ts:1294-1305 at effbe2151): the enhanced hue
// starts at startHue and moves without end, one turn per ColorLoopTime
// seconds, in the loop's direction. A ColorLoopTime of 0 turns once a
// second, as connectedhomeip guards it ("loopTimeSec = (timeSec == 0) ?
// 1u : timeSec", ColorControlCluster.cpp:913 at 043d5633); the attribute
// keeps reading 0. matter.js divides by `colorLoopTime`
// (ColorControlServer.ts:1301 at effbe2151), an infinite rate the engine
// takes as immediate and, without a target, drops — ColorLoopActive set
// Active beforehand (:1186) over nothing (R2-P6-fsm-1412).
func (s *ColorControlServer) startColorLoopLogic(ctx context.Context, startHue uint16) error {
	if err := s.update(ctx, func(st *colorState) { st.enhancedHue = startHue }); err != nil {
		return err
	}
	st := s.state()
	mode := ccdef.MoveModeUp
	if st.loopDirection == uint8(ccdef.ColorLoopDirectionDecrement) {
		mode = ccdef.MoveModeDown
	}
	return s.moveHueLogic(ctx, mode, math.Floor(maxEnhancedHueValue/float64(max(st.loopTime, 1))), true)
}

// stopMoveStep is matter.js stopMoveStep (ColorControlServer.ts
// :1312-1322 at effbe2151): every movement stops where it is and ends —
// except a moving colour loop, which only ColorLoopSet stops, so its
// transition and the remaining time survive.
func (s *ColorControlServer) stopMoveStep(ctx context.Context, fields any) error {
	r, err := stopMoveStepFields(fields)
	if err != nil {
		return err
	}
	if !s.executes(uint8(r.OptionsMask), uint8(r.OptionsOverride)) {
		return nil
	}
	s.stopMoveStepCommand(ctx)
	return nil
}

// stopMoveStepCommand is matter.js #stopMoveStep: stopMoveStepLogic, then
// #endTransitions of every colour property.
func (s *ColorControlServer) stopMoveStepCommand(ctx context.Context) {
	s.stopMoveStepLogic()
	s.endTransitions(ctx, colorProperties)
}
