// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/color-control/ColorControlServer.ts (matter.js) — pin lifts are followed function by function.

package light

import (
	"context"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// MatterApplySceneValues recalls a scene's ColorControl values: matter.js
// ColorControlServer #applySceneValues (ColorControlServer.ts:1973-2012
// at effbe2151), which ScenesManagementServer calls through
// implementScenes. values holds the scene's non-null values by attribute
// id; transitionMs is the scene's transition in milliseconds.
//
// The scene's EnhancedColorMode (hue and saturation when absent) decides
// which values apply; a mode the server does not support changes nothing.
// A scene with an active colour loop starts the loop through ColorLoopSet
// from the current enhanced hue and restores no colour. Otherwise a
// running loop stops, every colour movement stops, the light switches to
// the scene's mode and moves to its values over the transition time: the
// saturation alone in the hue and saturation mode (the scene stores no
// CurrentHue), x and y, the colour temperature, or enhanced hue and
// saturation. A scene without the values of its mode changes nothing.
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
	// The scene's milliseconds exactly, without a cap: matter.js moves over
	// Millis(transitionTimeMs) (ColorControlServer.ts:1999 at effbe2151) at
	// distance / fractional seconds (#transitionTo :1822, changePerS
	// :87-89), as LevelControl's recall does (cluster/levelcontrol/scenes.go).
	tenths := float64(transitionMs) / 100

	// Hue and saturation when the scene lacks EnhancedColorMode, which
	// §3.2.7.1 has in every scene.
	mode := ColorModeHueSaturation
	if v, ok := values[ccdef.AttrEnhancedColorMode]; ok {
		if v > uint64(ColorModeEnhancedHueSaturation) {
			return nil
		}
		mode = ccdef.EnhancedColorModeEnum(v)
	}
	if !s.supportsColorMode(mode) {
		return nil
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

	move := s.sceneColorMove(mode, values, tenths)
	if move == nil {
		return nil
	}
	if s.state().loopActive == colorLoopActiveActive {
		if err := s.stopColorLoop(ctx); err != nil {
			return err
		}
	}
	s.stopAllColorMovement()
	if err := s.setEnhancedColorMode(ctx, mode); err != nil {
		return err
	}
	return move(ctx)
}

// sceneColorMove returns the function that moves to the values of a colour
// mode, nil when one of them is not in values. Mirrors matter.js
// #sceneColorMove (ColorControlServer.ts:2017-2066 at effbe2151).
func (s *ColorControlServer) sceneColorMove(mode ccdef.EnhancedColorModeEnum, values map[datatype.AttributeID]uint64, tenths float64) func(context.Context) error {
	sat, hasSat := values[ccdef.AttrCurrentSaturation]
	sat = min(sat, maxSaturationValue)
	ehue, hasEHue := values[ccdef.AttrEnhancedCurrentHue]
	switch mode {
	case ColorModeHueSaturation:
		if hasSat {
			return func(ctx context.Context) error { return s.moveToSaturationLogic(ctx, float64(sat), tenths) }
		}
	case ColorModeEnhancedHueSaturation:
		if hasEHue && hasSat {
			return func(ctx context.Context) error {
				return s.moveToHueAndSaturationLogic(ctx, float64(min(ehue, maxEnhancedHueValue)), float64(sat), tenths, true)
			}
		}
	case ColorModeXY:
		x, okX := values[ccdef.AttrCurrentX]
		y, okY := values[ccdef.AttrCurrentY]
		if okX && okY {
			return func(ctx context.Context) error {
				return s.moveToColorLogic(ctx, float64(min(x, maxCIEXYValue)), float64(min(y, maxCIEXYValue)), tenths)
			}
		}
	case ColorModeColorTemperature:
		if ct, ok := values[ccdef.AttrColorTemperatureMireds]; ok {
			return func(ctx context.Context) error {
				return s.moveToColorTemperatureLogic(ctx, float64(min(ct, uint64(maxTemperatureMireds))), tenths)
			}
		}
	}
	return nil
}
