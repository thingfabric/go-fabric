// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"context"
	"math"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"

	"thingfabric.dev/go-fabric/contract"
)

// setColorMode is matter.js setColorMode (ColorControlServer.ts:1499-1512
// at effbe2151): a command of another colour mode first switches to it —
// a colour loop stops moving the enhanced hue (#endColorLoopMovement),
// every colour movement stops and the current colour is converted into
// the new mode's attributes (switchColorMode, :1560-1648) — and ColorMode
// and EnhancedColorMode both take the new mode. The switch changes state
// only, as matter.js's does: the device shows the same colour before and
// after, so the writers are not driven with the converted colour; the
// command's own movement writes the target (issue #79). A command whose
// movement then fails rolls the switch back ([ColorControlServer.MatterInvoke]).
func (s *ColorControlServer) setColorMode(ctx context.Context, mode ccdef.EnhancedColorModeEnum) error {
	if s.state().mode == mode {
		return nil
	}
	s.endColorLoopMovement()
	s.stopAllColorMovement()
	s.convert(ctx, contract.OriginFrom(ctx), func(st *colorState) {
		s.switchColorMode(st, st.mode, mode)
		st.mode = mode
		st.enhancedMode = mode
	})
	return nil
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

// setHueColorMode is matter.js #setHueColorMode (ColorControlServer.ts
// :1223-1230 at effbe2151), the mode switch of a command that moves the
// hue: a colour loop stops moving the enhanced hue, then the light takes
// the enhanced hue mode or the plain hue and saturation one.
func (s *ColorControlServer) setHueColorMode(ctx context.Context, enhanced bool) error {
	s.endColorLoopMovement()
	if enhanced {
		return s.setEnhancedColorMode(ctx, ColorModeEnhancedHueSaturation)
	}
	return s.setEnhancedColorMode(ctx, ColorModeHueSaturation)
}

// setEnhancedColorMode is matter.js setEnhancedColorMode
// (ColorControlServer.ts:1519-1547 at effbe2151): the enhanced hue mode
// switches ColorMode to hue and saturation, then EnhancedColorMode to the
// enhanced one. Both hue modes share ColorMode 0, so no colour mode
// switch converts between the two hues: the plain to the enhanced one
// derives the enhanced hue from the hue (#deriveEnhancedHue), the
// enhanced to the plain one sets the hue to the enhanced hue's upper 8
// bits, at most 254.
func (s *ColorControlServer) setEnhancedColorMode(ctx context.Context, mode ccdef.EnhancedColorModeEnum) error {
	prev := s.state().enhancedMode
	if prev == mode {
		return nil
	}
	switch {
	case prev == ColorModeHueSaturation && mode == ColorModeEnhancedHueSaturation:
		s.convert(ctx, contract.OriginFrom(ctx), s.deriveEnhancedHue)
	case prev == ColorModeEnhancedHueSaturation && mode == ColorModeHueSaturation:
		s.convert(ctx, contract.OriginFrom(ctx), func(st *colorState) { st.hue = min(uint8(st.enhancedHue>>8), maxHueValue) })
	}
	if err := s.setColorMode(ctx, colorModeOf(mode)); err != nil {
		return err
	}
	s.convert(ctx, contract.OriginFrom(ctx), func(st *colorState) { st.enhancedMode = mode })
	return nil
}

// switchColorMode is matter.js switchColorMode: the colour of the old mode
// converted into the attributes of the new one, "as close as possible", by
// the conversions of ColorConversionUtils.ts (colorconversion.go). A
// colour temperature outside 1000 K to 20009 K has no x/y and converts to
// nothing; so does a value the arithmetic cannot carry.
//
// The conversions to hue and saturation also derive the enhanced hue from
// the hue (#deriveEnhancedHue, ColorControlServer.ts:1602, :1630 at
// effbe2151), so enhanced hue commands start from the current colour.
func (s *ColorControlServer) switchColorMode(st *colorState, oldMode, newMode ccdef.EnhancedColorModeEnum) {
	if oldMode == newMode {
		return
	}
	hue := float64(st.hue) * 360 / 254
	saturation := float64(st.saturation) / 254
	x, y := float64(st.x)/65536, float64(st.y)/65536
	switch oldMode {
	case ColorModeHueSaturation:
		switch newMode {
		case ColorModeXY:
			st.x, st.y = xyAttribute(ccdef.HSVToXY(hue, saturation))
		case ColorModeColorTemperature:
			s.setMireds(st, ccdef.HSVToMireds(hue, saturation))
		default: // nothing to convert to
		}
	case ColorModeXY:
		switch newMode {
		case ColorModeHueSaturation:
			h, sat := ccdef.XYToHSV(x, y) // matter.js xyToHsv, ColorControlServer.ts:1599
			st.hue, st.saturation = hueAttribute(h), saturationAttribute(sat)
			s.deriveEnhancedHue(st)
		case ColorModeColorTemperature:
			s.setMireds(st, ccdef.XYToMireds(x, y))
		default: // nothing to convert to
		}
	case ColorModeColorTemperature:
		mireds := float64(st.mireds)
		switch newMode {
		case ColorModeHueSaturation:
			if h, sat, ok := ccdef.MiredsToHSV(mireds); ok {
				st.hue, st.saturation = hueAttribute(h), saturationAttribute(sat)
				s.deriveEnhancedHue(st)
			}
		case ColorModeXY:
			if cx, cy, ok := ccdef.MiredsToXY(mireds); ok {
				st.x, st.y = xyAttribute(cx, cy)
			}
		default: // nothing to convert to
		}
	default: // ColorMode never holds the enhanced hue mode
	}
}

// deriveEnhancedHue is matter.js #deriveEnhancedHue (ColorControlServer.ts
// :1942-1946 at effbe2151): with the EHUE feature the enhanced hue is the
// hue in its upper 8 bits, so hue 254 maps to 65024.
func (s *ColorControlServer) deriveEnhancedHue(st *colorState) {
	if s.has(ccdef.FeatureEnhancedHue) {
		st.enhancedHue = uint16(st.hue) << 8
	}
}

// setMireds is matter.js's mireds setter: the value cropped to the
// physical range.
func (s *ColorControlServer) setMireds(st *colorState, mireds float64) {
	if math.IsNaN(mireds) {
		return
	}
	st.mireds = uint16(s.cropMireds(mireds))
}

// xyAttribute is matter.js #setFromXyValue for x and y: the CIE value times
// 65536, rounded and cropped to 0..0xFEFF.
func xyAttribute(x, y float64) (ax, ay uint16) {
	conv := func(v float64) uint16 {
		if math.IsNaN(v) {
			return 0
		}
		return uint16(cropValue(jsRound(v*65536), minCIEXYValue, maxCIEXYValue))
	}
	return conv(x), conv(y)
}

// hueAttribute is matter.js's hue setter: degrees to 0..254.
func hueAttribute(deg float64) uint8 {
	if math.IsNaN(deg) {
		return 0
	}
	return uint8(cropValue(jsRound(deg*254/360), minHueValue, maxHueValue))
}

// saturationAttribute is matter.js's saturation setter: 0..1 to 0..254.
func saturationAttribute(v float64) uint8 {
	if math.IsNaN(v) {
		return 0
	}
	return uint8(cropValue(jsRound(v*254), minSaturationValue, maxSaturationValue))
}

// jsRound is JavaScript's Math.round: half rounds up.
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }

// cropValue is matter.js cropValueRange.
func cropValue(v, lo, hi float64) float64 { return min(max(v, lo), hi) }
