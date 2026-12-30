// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/level-control/LevelControlServer.ts (matter.js) — pin lifts are followed function by function.

package levelcontrol

import (
	"context"
	"time"

	"thingfabric.dev/go-fabric/cluster/onoff"
	"thingfabric.dev/go-fabric/cluster/spec"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/onoffseam"
)

// scenesRef boxes the scenes port for the atomic pointer.
type scenesRef struct{ sc onoff.Scenes }

// SetScenes sets the endpoint's ScenesManagement port; nil removes it. The
// endpoint layer calls it with the endpoint's ScenesManagement where it
// mounts one, as it does for the OnOff and ColorControl servers. matter.js
// LevelControlServer reaches ScenesManagementServer through its agent
// (packages/node/src/behaviors/level-control/LevelControlServer.ts:148,
// :883-886 at 2fc8945be).
func (s *Server) SetScenes(sc onoff.Scenes) {
	if sc == nil {
		s.scenes.Store(nil)
		return
	}
	s.scenes.Store(&scenesRef{sc})
}

// MatterInvalidatesScenes implements cluster/core's SceneInvalidator:
// with a scenes port the server invalidates the current scene itself.
// Under the engine it does so from the eight commands after the
// ExecuteIfOff gate, as matter.js does (LevelControlServer.ts:299-306,
// :323, :420-425, :441, :494-499, :520, :562-567, :578 at 2fc8945be): a
// plain command the gate turns into a no-op leaves the scene valid, a
// "with On/Off" one always ends it. On the hand-off path the gate of a
// [NativeSource] is the module's and is honoured the same way; a host's
// port applies its gate where the server cannot see it, so every
// command the port accepts ends the scene, as does every command a
// handler the host registered through [Server.Handle] accepts.
func (s *Server) MatterInvalidatesScenes() bool { return s.scenes.Load() != nil }

// invalidateScenes is matter.js #invalidateScenes
// (LevelControlServer.ts:883-886 at 2fc8945be):
// ScenesManagementServer.makeAllFabricSceneInfoEntriesInvalid, when the
// endpoint has a ScenesManagement.
func (s *Server) invalidateScenes() {
	if r := s.scenes.Load(); r != nil {
		r.sc.MakeAllFabricSceneInfoEntriesInvalid()
	}
}

// gatedSource is a source that applies the ExecuteIfOff gate of the plain
// commands itself and can say whether it lets a command through: the
// module's [NativeSource].
type gatedSource interface {
	gateAllows(mask, override uint8) bool
}

// gateAllows is the gate [NativeSource] applies to a plain command
// (matter.js LevelControlServer.ts:861-863 #optionsAllowExecution at
// 2fc8945be).
func (n *NativeSource) gateAllows(mask, override uint8) bool {
	return n.allowsExecution(n.effective(mask, override))
}

// handOffExecutes reports whether a command forwarded on the hand-off path
// executes, for the scene invalidation: a "with On/Off" command always
// does; a plain one does unless a source that applies the gate itself
// refuses it. A host's port applies its own gate, which the server cannot
// see: its plain commands count as executed.
func (s *Server) handOffExecutes(withOnOff bool, mask, override uint8) bool {
	if withOnOff {
		return true
	}
	if g, ok := s.src.(gatedSource); ok {
		return g.gateAllows(mask, override)
	}
	return true
}

// MatterApplySceneValues implements cluster/core's SceneValuesApplier: the
// recall of a scene's CurrentLevel. Mirrors matter.js
// packages/node/src/behaviors/level-control/LevelControlServer.ts:873-881
// at 2fc8945be (#applySceneValues, registered through
// ScenesManagementServer.implementScenes, :148): a level that is absent or
// outside MinLevel..MaxLevel is ignored; otherwise moveToLevelLogic(level,
// transitionTime, false, { executeIfOff: true }) — also at the current
// level, so a transition running away from the scene level stops there
// (#5149) — the plain MoveToLevel's logic past its gate, over the scene's
// transition in fractional tenths, with ExecuteIfOff as the only option in
// effect, so the colour temperature does not follow the level
// (#couplesColorTemperature, :837-839). moveToLevelLogic invalidates the
// current scene (:404); the recall makes the recalled scene current
// afterwards. On the hand-off path the level reaches the port as such a
// MoveToLevel, its TransitionTime in whole tenths. A failed transition or
// hand-off is the error.
func (s *Server) MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, transitionMs uint32) error {
	v, ok := values[lvldef.AttrCurrentLevel]
	if !ok || s.src == nil || v < uint64(s.minLevel()) || v > uint64(lvldef.LevelMax) {
		return nil
	}
	level := uint8(v) //nolint:gosec // within MinLevel..MaxLevel, checked above
	if s.engine != nil {
		if err := s.lockCommands(ctx); err != nil {
			return err
		}
		defer s.cmd.Unlock()
		var rateFrom func(current float64) float64
		if transitionMs != 0 {
			tenths := float64(transitionMs) / 100
			rateFrom = func(current float64) float64 { return (float64(level) - current) / tenths * 10 }
		}
		// Each change of CurrentLevel is reported ([Server.observeLevel]).
		if err := s.transition(ctx, float64(level), 0, rateFrom, false, OptionExecuteIfOff); err != nil {
			return err
		}
		s.invalidateScenes()
		return nil
	}
	tenths := uint16(min(transitionMs/100, maxTransitionTenths)) //nolint:gosec // bounded by maxTransitionTenths (native.go)
	req := lvldef.MoveToLevelRequest{
		Level: level, TransitionTime: spec.Nullable[uint16]{Value: tenths},
		OptionsMask: lvldef.OptionsExecuteIfOff, OptionsOverride: lvldef.OptionsExecuteIfOff,
	}
	s.forwarding.Add(1)
	err := s.src.MoveToLevel(ctx, req)
	s.forwarding.Add(-1)
	if err != nil {
		return err
	}
	s.observeLevel(ctx, nil, contract.OriginCommand)
	s.invalidateScenes()
	return nil
}

func init() { onoffseam.RecallOn = recallOn }

// recallOn implements [onoffseam.RecallOn] for a [NativeSource] whose device
// gets On/Off and level as one ramp: the recall's CurrentLevel over no time,
// with the switch-on the scene's OnOff asks for. A [lvldef.NativeSwitcher]
// keeps its two calls: its OnOff is the device's report, not this server's.
func recallOn(ctx context.Context, srv contract.ClusterServer, level uint8) (joined bool, err error) {
	s, ok := srv.(*Server)
	if !ok {
		return false, nil
	}
	n, ok := s.src.(nativeDriven)
	if !ok || level <= n.minLevel || level > lvldef.LevelMax {
		return false, nil
	}
	_, switches := n.dev.(lvldef.NativeSwitcher)
	if _, joins := n.onOff.(onoffseam.Joiner); !joins || switches || n.onOff.OnOff() {
		return false, nil
	}
	s.forwarding.Add(1)
	err = n.ramp(ctx, level, func(uint8) time.Duration { return 0 }, true)
	s.forwarding.Add(-1)
	if err != nil {
		return true, err
	}
	s.observeLevel(ctx, nil, contract.OriginCommand)
	s.invalidateScenes()
	return true, nil
}
