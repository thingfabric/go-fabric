// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package modeselect

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/onoff"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/datatype"
)

// scenesRef boxes the scenes port for the atomic pointer.
type scenesRef struct{ sc onoff.Scenes }

// SetScenes sets the endpoint's ScenesManagement port; nil removes it. The
// endpoint layer calls it with the endpoint's ScenesManagement where it
// mounts one, as it does for the OnOff, LevelControl and ColorControl
// servers. The server uses it at a version that gives CurrentMode the scene
// quality, Matter 1.7 on, and passes it over at any other.
func (s *Server) SetScenes(sc onoff.Scenes) {
	if sc == nil {
		s.scenes.Store(nil)
		return
	}
	s.scenes.Store(&scenesRef{sc})
}

// scenesPort is the endpoint's ScenesManagement, nil without one and where
// CurrentMode is no scene's value.
func (s *Server) scenesPort() onoff.Scenes {
	r := s.scenes.Load()
	if r == nil || !s.inst.Definition().Attribute(msdef.AttrCurrentMode).Quality.Scene {
		return nil
	}
	return r.sc
}

// MatterInvalidatesScenes implements cluster/core's SceneInvalidator: with a
// scenes port the server ends the current scene itself, when a ChangeToMode
// the host accepted takes the device to another mode.
func (s *Server) MatterInvalidatesScenes() bool { return s.scenesPort() != nil }

// MatterApplySceneValues recalls a scene's CurrentMode through the
// ModeSource's ChangeToMode, as cluster/core's SceneValuesApplier. A mode the
// device does not support becomes the supported one closest to it, the lower
// of two as close, and without any supported mode nothing happens: the recall
// of connectedhomeip's ModeSelect server
// (src/app/clusters/mode-select-server/ModeSelectCluster.cpp:45-60
// ClosestSupportedMode, :339-374 ApplyScene at 043d5633). The host is asked only
// for a change; connectedhomeip tells its application only of one (:181-195
// UpdateCurrentMode). A mode has no transition, so transitionMs is not used. The error is the host's refusal,
// which the scenes server logs (BD-Matter-Preview17-ModeSelectScenes).
func (s *Server) MatterApplySceneValues(ctx context.Context, values map[datatype.AttributeID]uint64, _ uint32) error {
	want, ok := values[msdef.AttrCurrentMode]
	if !ok {
		return nil
	}
	if s.src == nil {
		return errNoSource("a scene's recall")
	}
	mode, ok := closestMode(s.src.SupportedModes(ctx), want)
	if !ok || mode == s.src.CurrentMode(ctx) {
		return nil
	}
	if err := s.src.ChangeToMode(ctx, mode); err != nil {
		return fmt.Errorf("modeselect: a scene's recall: ChangeToMode: %w", err)
	}
	return nil
}

// closestMode is the mode of modes closest to want, the lower of two as
// close; ok is false without any.
func closestMode(modes []msdef.ModeOptionStruct, want uint64) (mode uint8, ok bool) {
	distance := func(m uint8) uint64 { return max(uint64(m), want) - min(uint64(m), want) }
	for _, o := range modes {
		d, best := distance(o.Mode), distance(mode)
		if !ok || d < best || d == best && o.Mode < mode {
			mode, ok = o.Mode, true
		}
	}
	return mode, ok
}
