// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package light

import (
	"context"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// MatterApplySceneValues recalls a scene's ColorControl values: matter.js
// ColorControlServer #applySceneValues, which ScenesManagementServer calls
// through implementScenes. values holds the scene's non-null values by
// attribute id; transitionMs is the scene's transition in milliseconds.
//
// The colour loop, when the scene has it active, restarts through
// ColorLoopSet from the current enhanced hue; otherwise the scene's
// EnhancedColorMode selects which values move: saturation (hue and
// saturation), x and y, the colour temperature, or enhanced hue and
// saturation. Three departures from matter.js, each a defect there that
// would leave a recalled colour unapplied
// (BD-Matter-ColorControl-SceneRecall): the scene's EnhancedColorMode is
// honoured for every mode the server supports, not only with the EHUE
// feature (matter.js recalls a light without EHUE in the hue and
// saturation mode alone, so a CT or XY light never recalls its colour);
// every mode's transition is converted to tenths of a second (matter.js
// converts for saturation only and hands milliseconds to the XY, CT and
// enhanced hue logic); and the light switches to the scene's colour mode
// as the commands do, where matter.js moves the values and leaves the mode.
// The hue of a hue and saturation scene comes from its EnhancedCurrentHue,
// the one hue attribute with the "S" quality, as this module recalled it
// before.
//
// A step the host's writer refuses ends the apply: the server rolls its
// state back to where the recall started, as [ColorControlServer.MatterInvoke]
// does for a failed command, and returns the error; the scenes server
// logs it and still answers Success, as matter.js does. matter.js has no
// such rollback (BD-Matter-ColorControl-SceneRecallRollback).
func (s *ColorControlServer) MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	s.cmd.Lock()
	defer s.cmd.Unlock()
	s.mu.Lock()
	prev, gen := s.st, s.setGen
	s.mu.Unlock()
	if err := s.applyScene(ctx, values, transitionMs); err != nil {
		s.rollback(ctx, prev, gen)
		return err
	}
	return nil
}

// applyScene is [ColorControlServer.MatterApplySceneValues] without its
// rollback; the caller holds s.cmd.
func (s *ColorControlServer) applyScene(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	tenths := float64(min(int64(transitionMs/100), maxTransitionTime))

	mode := ColorModeHueSaturation
	if v, ok := values[ccdef.AttrEnhancedColorMode]; ok && v <= uint64(ColorModeEnhancedHueSaturation) {
		mode = ccdef.EnhancedColorModeEnum(v)
	} else if !ok && s.has(ccdef.FeatureColorTemperature) && !s.has(ccdef.FeatureHueSaturation) && !s.has(ccdef.FeatureXy) {
		// A scene stored without its mode on a CT-only light: the colour
		// temperature is the only colour it has.
		mode = ColorModeColorTemperature
	}
	if active, ok := values[ccdef.AttrColorLoopActive]; ok && active == colorLoopActiveActive && s.has(ccdef.FeatureColorLoop) {
		direction := uint64(ccdef.ColorLoopDirectionDecrement)
		if v, ok := values[ccdef.AttrColorLoopDirection]; ok {
			direction = v
		}
		loopTime := uint64(defaultColorLoopTime)
		if v, ok := values[ccdef.AttrColorLoopTime]; ok {
			loopTime = v
		}
		return s.colorLoopSet(ctx, ccdef.ColorLoopSetRequest{
			UpdateFlags: ccdef.UpdateFlagsUpdateDirection | ccdef.UpdateFlagsUpdateTime | ccdef.UpdateFlagsUpdateAction,
			Action:      ccdef.ColorLoopActionActivateFromEnhancedCurrentHue,
			Direction:   ccdef.ColorLoopDirectionEnum(min(direction, 1)), //nolint:gosec // bounded by min
			Time:        uint16(min(loopTime, maxEnhancedHueValue)),      //nolint:gosec // bounded by min
			OptionsMask: ccdef.OptionsExecuteIfOff, OptionsOverride: ccdef.OptionsExecuteIfOff,
		})
	}
	if !s.supportsColorMode(mode) {
		return nil
	}

	sat, hasSat := values[ccdef.AttrCurrentSaturation]
	sat = min(sat, maxSaturationValue)
	ehue, hasEHue := values[ccdef.AttrEnhancedCurrentHue]
	switch mode {
	case ColorModeHueSaturation:
		if !hasSat {
			return nil
		}
		if err := s.setEnhancedColorMode(ctx, ColorModeHueSaturation); err != nil {
			return err
		}
		if hasEHue {
			if err := s.moveToHueLogic(ctx, float64(min(ehue>>8, maxHueValue)), ccdef.DirectionShortest, tenths, false); err != nil {
				return err
			}
		}
		return s.moveToSaturationLogic(ctx, float64(sat), tenths)
	case ColorModeXY:
		x, okX := values[ccdef.AttrCurrentX]
		y, okY := values[ccdef.AttrCurrentY]
		if !okX || !okY {
			return nil
		}
		if err := s.setEnhancedColorMode(ctx, ColorModeXY); err != nil {
			return err
		}
		return s.moveToColorLogic(ctx, float64(min(x, maxCIEXYValue)), float64(min(y, maxCIEXYValue)), tenths)
	case ColorModeColorTemperature:
		ct, ok := values[ccdef.AttrColorTemperatureMireds]
		if !ok {
			return nil
		}
		if err := s.setEnhancedColorMode(ctx, ColorModeColorTemperature); err != nil {
			return err
		}
		return s.moveToColorTemperatureLogic(ctx, float64(min(ct, uint64(maxTemperatureMireds))), tenths)
	case ColorModeEnhancedHueSaturation:
		if !hasEHue || !hasSat {
			return nil
		}
		if err := s.setEnhancedColorMode(ctx, ColorModeEnhancedHueSaturation); err != nil {
			return err
		}
		return s.moveToHueAndSaturationLogic(ctx, float64(ehue), float64(sat), tenths, true)
	}
	return nil
}
