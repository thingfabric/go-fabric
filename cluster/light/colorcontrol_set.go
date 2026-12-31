// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"context"
	"log/slog"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// Set records a colour the device took on itself — a program on the
// device, a wall transmitter, or the device confirming a different value
// than the one written: the twin of onoff.Server.Set. c.Mode is the
// EnhancedColorMode the device reports; ColorMode follows from it. The
// mode's own fields of c become the current colour (hue and saturation,
// enhanced hue and saturation, x and y, or the colour temperature cropped
// to the physical range as every colour temperature the server stores
// is); on a mode change the other modes' fields are first converted as a
// command's mode switch converts them (showIn). Every attribute
// that changed is reported through the change notifier, the "Q" ones by
// their quieter rules, and a Read returns the new colour at once. The
// writers are not called. A colour equal to the current one is no change,
// and so is the device confirming the colour a writer is being given —
// compared in the device's own colour mode, the in-flight colour
// converted into it as showIn converts, within one attribute
// unit (the quantisation of the conversions, issue #79): a device that
// takes hue and saturation echoes an x/y write as hue and saturation. A
// colour of a mode the server has no feature for is logged and ignored.
//
// Set does not stop a running transition or colour loop and leaves
// RemainingTime alone: the movement's next step overwrites the device's
// value, as matter.js's next step overwrites an external state write
// (packages/node/src/behavior/Transitions.ts:657-749 step computes from
// the transition's own currentValue, :755-803 determineUpdates /
// applyUpdates write it). A late echo of a value written earlier is
// therefore stored and then overwritten by the next step. matter.js also
// finishes a transition when an external write equals its target
// (Transitions.ts:926-957 #instrumentProperty at 2fc8945be); that is not mirrored,
// because finishing needs the engine lock the writers run under, and Set
// may be called from inside a writer.
//
// Set takes only the server's state lock, never the command queue or the
// writers' serialisation: it may be called from inside a writer, on the
// writer's goroutine, and from any goroutine while a writer runs, without
// blocking. When a writer calls Set with a colour other than the one it
// is given, the device's colour stays stored and the command answers
// SUCCESS: the device accepted the command and reported what it did.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. Set is not abortable.
func (s *ColorControlServer) Set(ctx context.Context, c ccdef.Color) {
	ctx = hostcall.Enter(ctx)
	if !s.supportsColorMode(c.Mode) {
		s.logger().Warn("matter.colorcontrol.inbound_color_mode_ignored",
			slog.Int("color_mode", int(c.Mode)),
			slog.String("reason", "the server has no feature for this colour mode"))
		return
	}
	// While a writer runs, which may be the caller, the command or the step that
	// called it tells the change once it let go of its locks.
	writing := false
	defer func() {
		if !writing {
			s.tellQueued()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.st
	next := s.deviceColor(prev, c)
	if writing = s.inflight != nil; writing {
		if s.confirms(*s.inflight, c) {
			return
		}
		// The device contradicts the colour being written: its colour
		// stands, whether or not it is the one stored before the write.
		s.setGen++
	}
	// An unchanged value is no change (matter.js
	// packages/node/src/behavior/state/managed/Datasource.ts:1692-1697
	// at 2fc8945be, #noteIfChanged, skips a deep-equal value on commit).
	if next == prev {
		return
	}
	s.st = next
	s.setGen++
	s.report(ctx, s.changes.Locked(&s.mu), contract.OriginHostSet, s.served, &prev, &next)
}

// deviceColor is st with the device's colour c: the mode switch's
// conversion, then the mode's own fields of c, each cropped to its
// attribute's range. The caller holds mu.
func (s *ColorControlServer) deviceColor(st colorState, c ccdef.Color) colorState {
	mode := colorModeOf(c.Mode)
	s.showIn(&st, mode)
	st.mode, st.enhancedMode = mode, c.Mode
	switch c.Mode {
	case ColorModeHueSaturation:
		st.hue = min(c.Hue, maxHueValue)
		st.saturation = min(c.Saturation, maxSaturationValue)
	case ColorModeEnhancedHueSaturation:
		st.enhancedHue = c.EnhancedHue
		st.saturation = min(c.Saturation, maxSaturationValue)
	case ColorModeXY:
		st.x, st.y = min(c.X, maxCIEXYValue), min(c.Y, maxCIEXYValue)
	case ColorModeColorTemperature:
		s.setMireds(&st, float64(c.ColorTemperatureMireds))
	}
	return st
}

// confirms reports whether the device's colour c is the in-flight colour
// st seen in c's colour mode: st converted into that mode
// (showIn), the mode's own fields compared within one attribute
// unit, hue around the wrap. The caller holds mu.
func (s *ColorControlServer) confirms(st colorState, c ccdef.Color) bool {
	mode := colorModeOf(c.Mode)
	s.showIn(&st, mode)
	near := func(a, b uint16) bool { return a == b || a+1 == b || b+1 == a }
	switch c.Mode {
	case ColorModeHueSaturation:
		dh := absDiff(uint16(st.hue), uint16(min(c.Hue, maxHueValue)))
		return (dh <= 1 || dh >= maxHueValue-1) && near(uint16(st.saturation), uint16(min(c.Saturation, maxSaturationValue)))
	case ColorModeEnhancedHueSaturation:
		return near(st.enhancedHue, c.EnhancedHue) && near(uint16(st.saturation), uint16(min(c.Saturation, maxSaturationValue)))
	case ColorModeXY:
		return near(st.x, min(c.X, maxCIEXYValue)) && near(st.y, min(c.Y, maxCIEXYValue))
	case ColorModeColorTemperature:
		return near(st.mireds, uint16(s.cropMireds(float64(c.ColorTemperatureMireds))))
	}
	return false
}

func absDiff(a, b uint16) uint16 {
	if a > b {
		return a - b
	}
	return b - a
}
