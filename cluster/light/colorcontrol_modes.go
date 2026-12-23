// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/color-control/ColorControlServer.ts (matter.js) — pin lifts are followed function by function.

package light

import (
	"context"
	"math"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"

	"thingfabric.dev/go-fabric/contract"
)

// setColorMode prepares the light for a command of the colour mode mode.
// Where another one is active, the running movements end first, so that no
// late step of theirs lands on the converted values; then the attributes of
// mode take the present colour ([ColorControlServer.showIn]) and ColorMode
// and EnhancedColorMode become mode.
//
// The light looks the same before and after, so the host's writers do not
// hear of it; the command's own movement writes the target (issue #79). If
// that movement is refused, the switch goes back with it
// ([ColorControlServer.MatterInvoke]).
//
// Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:1499-1512
// at effbe2151 (setColorMode).
func (s *ColorControlServer) setColorMode(ctx context.Context, mode ccdef.EnhancedColorModeEnum) {
	if s.state().mode == mode {
		return
	}
	s.endColorLoopMovement()
	s.stopAllColorMovement()
	s.convert(ctx, contract.OriginFrom(ctx), func(st *colorState) {
		s.showIn(st, mode)
		st.mode, st.enhancedMode = mode, mode
	})
}

// convert changes the colour state without the writers: the attributes
// take the new values and what changed is reported, from origin, under
// ctx.
func (s *ColorControlServer) convert(ctx context.Context, origin contract.Origin, change func(st *colorState)) {
	s.commit.Lock()
	defer s.commit.Unlock()
	s.mu.Lock()
	prev := s.st
	next := prev
	change(&next)
	if next == prev {
		s.mu.Unlock()
		return
	}
	s.st = next
	s.mu.Unlock()
	s.report(ctx, nil, origin, prev, next)
}

// setHueColorMode is setEnhancedColorMode for the hue commands, plain or
// enhanced. They take the hue from a running colour loop even when the mode
// is already theirs.
//
// Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:1223-1229
// at effbe2151 (#setHueColorMode).
func (s *ColorControlServer) setHueColorMode(ctx context.Context, enhanced bool) {
	s.endColorLoopMovement()
	mode := ColorModeHueSaturation
	if enhanced {
		mode = ColorModeEnhancedHueSaturation
	}
	s.setEnhancedColorMode(ctx, mode)
}

// setEnhancedColorMode is setColorMode for a value of EnhancedColorMode.
// The two hue modes are one ColorMode, so between them setColorMode has
// nothing to do and the hue is carried over here, in its own report: the
// enhanced one is the plain one in the upper byte, the plain one is that
// byte, at most 254. To the enhanced hue mode the listeners see
// EnhancedColorMode change in a step of its own, after ColorMode.
//
// Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:1519-1547
// at effbe2151 (setEnhancedColorMode).
func (s *ColorControlServer) setEnhancedColorMode(ctx context.Context, mode ccdef.EnhancedColorModeEnum) {
	prev := s.state().enhancedMode
	if prev == mode {
		return
	}
	origin := contract.OriginFrom(ctx)
	switch {
	case prev == ColorModeHueSaturation && mode == ColorModeEnhancedHueSaturation:
		s.convert(ctx, origin, s.deriveEnhancedHue)
	case prev == ColorModeEnhancedHueSaturation && mode == ColorModeHueSaturation:
		s.convert(ctx, origin, func(st *colorState) { st.hue = min(uint8(st.enhancedHue>>8), maxHueValue) })
	}
	s.setColorMode(ctx, colorModeOf(mode))
	s.convert(ctx, origin, func(st *colorState) { st.enhancedMode = mode })
}

// showIn writes st's colour into the attributes of mode, a value of
// ColorMode, and leaves every other attribute, the modes included. Every
// mode is read and written as CIE x/y, which the conversions between hue
// and mireds pass through anyway (ccdef.HSVToMireds, ccdef.MiredsToHSV), so
// a mode needs one reader and one writer and no pair of modes its own case.
// In its own mode the colour is not touched, not even rounded.
//
// Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:1560-1650
// at effbe2151 (switchColorMode), which has a branch per pair of modes; the
// attribute values are the same.
func (s *ColorControlServer) showIn(st *colorState, mode ccdef.EnhancedColorModeEnum) {
	if st.mode == mode {
		return
	}
	x, y, ok := st.chromaticity()
	if !ok {
		return
	}
	switch mode {
	case ColorModeHueSaturation:
		deg, saturation := ccdef.XYToHSV(x, y)
		st.hue, st.saturation = hueAttribute(deg), saturationAttribute(saturation)
		s.deriveEnhancedHue(st)
	case ColorModeXY:
		st.x, st.y = xyAttribute(x), xyAttribute(y)
	case ColorModeColorTemperature:
		s.setMireds(st, ccdef.XYToMireds(x, y))
	default: // no value of ColorMode
	}
}

// chromaticity is the CIE x/y of the colour in the attributes of ColorMode.
// ok is false where there is none: a colour temperature outside 1000 K to
// 20009 K, or a mode ColorMode does not hold.
func (st *colorState) chromaticity() (x, y float64, ok bool) {
	switch st.mode {
	case ColorModeHueSaturation:
		x, y = ccdef.HSVToXY(float64(st.hue)*360/maxHueValue, float64(st.saturation)/maxSaturationValue)
		return x, y, true
	case ColorModeXY:
		return float64(st.x) / cieUnits, float64(st.y) / cieUnits, true
	case ColorModeColorTemperature:
		return ccdef.MiredsToXY(float64(st.mireds))
	default:
		return 0, 0, false
	}
}

// deriveEnhancedHue sets the enhanced hue to the plain one in its upper
// byte (254 is 65024), on a light that has the EHUE feature.
//
// Mirrors matter.js
// packages/node/src/behaviors/color-control/ColorControlServer.ts:1942-1946
// at effbe2151 (#deriveEnhancedHue).
func (s *ColorControlServer) deriveEnhancedHue(st *colorState) {
	if s.has(ccdef.FeatureEnhancedHue) {
		st.enhancedHue = uint16(st.hue) << 8
	}
}

// setMireds stores a colour temperature, cropped to the light's physical
// range; one that is no number changes nothing.
func (s *ColorControlServer) setMireds(st *colorState, mireds float64) {
	if !math.IsNaN(mireds) {
		st.mireds = uint16(s.cropMireds(mireds))
	}
}

// cieUnits is what CurrentX and CurrentY count 1.0 as.
const cieUnits = 65536

// hueAttribute is an angle in degrees as CurrentHue.
func hueAttribute(deg float64) uint8 { return uint8(attributeUnits(deg*maxHueValue/360, maxHueValue)) }

// saturationAttribute is a saturation of 0..1 as CurrentSaturation.
func saturationAttribute(v float64) uint8 {
	return uint8(attributeUnits(v*maxSaturationValue, maxSaturationValue))
}

// xyAttribute is a CIE x or y as CurrentX or CurrentY.
func xyAttribute(v float64) uint16 { return uint16(attributeUnits(v*cieUnits, maxCIEXYValue)) }

// attributeUnits is v in whole units of an attribute that reaches from 0 to
// highest; what is no number is 0.
func attributeUnits(v, highest float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return cropValue(jsRound(v), 0, highest)
}

// jsRound is JavaScript's Math.round: half rounds up.
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }

// cropValue is v, held within lo and hi.
func cropValue(v, lo, hi float64) float64 { return min(max(v, lo), hi) }
