// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package light

import (
	"context"
	"fmt"
	"maps"
	"slices"

	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces ([specserver.AttributeSetter],
// [specserver.CommandRegistrar], [specserver.EventEmitting], [specserver.BeforeWriteSetter]).
var (
	_ specserver.AttributeSetter   = (*ColorControlServer)(nil)
	_ specserver.Restorer          = (*ColorControlServer)(nil)
	_ specserver.CommandRegistrar  = (*ColorControlServer)(nil)
	_ specserver.EventEmitting     = (*ColorControlServer)(nil)
	_ specserver.BeforeWriteSetter = (*ColorControlServer)(nil)
	_ contract.EventReceiver       = (*ColorControlServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change
// of the colour state, Options or StartUpColorTemperatureMireds, all or
// nothing, each value checked against its attribute's type and
// constraint and reported as the server reports its own changes — the
// "Q" attributes by their quieter rules. The writers are not called and
// no write veto runs. A colour state set while a transition or colour
// loop runs does not stop it: its next step overwrites the value, as
// matter.js's next step overwrites a state write
// (packages/node/src/behavior/Transitions.ts:657-749, :755-803 at effbe2151; matter.js
// ends it only when the written value equals its target, :926-957
// #instrumentProperty, not mirrored, as on [ColorControlServer.Set]), and a
// command whose writers are running does not store its own colour over
// the host's (as [ColorControlServer.Set]). ColorMode and
// EnhancedColorMode move together: one set alone sets the other to the
// same mode (EnhancedColorMode's enhanced hue is ColorMode's hue and
// saturation), as matter.js's setColorMode sets both; a mode of a feature
// the server lacks is refused ([specserver.ErrInvalidValue]).
//
// RemainingTime is the running transition's and NumberOfPrimaries,
// ColorCapabilities, the physical colour temperature bounds,
// CoupleColorTempToLevelMinMireds and the colour points are the
// configuration's: a value other than the one they read is refused with
// [specserver.ErrNotHeld].
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the change listeners see the entered context. The set is not
// abortable.
func (s *ColorControlServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	checked, err := s.checkSet(ctx, values)
	if err != nil || len(checked) == 0 {
		return err
	}
	s.commit.Lock()
	defer s.commit.Unlock()
	s.mu.Lock()
	prev := s.st
	next := prev
	next.apply(checked)
	var plain []datatype.AttributeID
	if v, ok := checked[ccdef.AttrOptions].(uint8); ok && v != s.options {
		s.options = v
		plain = append(plain, ccdef.AttrOptions)
	}
	if v, ok := checked[ccdef.AttrStartUpColorTemperatureMireds]; ok {
		var m *uint16
		if n, isNum := v.(uint16); isNum {
			m = &n
		}
		if !equalMireds(s.startUpMireds, m) {
			s.startUpMireds = m
			plain = append(plain, ccdef.AttrStartUpColorTemperatureMireds)
		}
	}
	if next != prev {
		s.st = next
		// A command whose writers run now does not store its colour over
		// the host's ([ColorControlServer.update]).
		s.setGen++
	}
	s.mu.Unlock()
	// One set, one commit: the colour and the plain attributes collect in
	// tx, told once when the set closes it (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.changes)
	defer tx.Close()
	if next != prev {
		s.report(ctx, tx, contract.OriginHostSet, prev, next)
	}
	if len(plain) > 0 {
		tx.NotifyFrom(ctx, contract.OriginHostSet, plain...)
	}
	return nil
}

// checkSet checks every value of a [ColorControlServer.SetAttributes] and
// returns the held ones in their stored form.
func (s *ColorControlServer) checkSet(ctx context.Context, values map[datatype.AttributeID]any) (map[datatype.AttributeID]any, error) {
	checked := make(map[datatype.AttributeID]any, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], specserver.LocalRead(s))
		if err != nil {
			return nil, err
		}
		_, isPoint := s.points[id]
		switch {
		case id == ccdef.AttrRemainingTime:
			return nil, fmt.Errorf("%w: colorcontrol: RemainingTime is derived from the running transition", specserver.ErrNotHeld)
		case isPoint, id == ccdef.AttrNumberOfPrimaries, id == ccdef.AttrColorCapabilities, id == ccdef.AttrColorTempPhysicalMinMireds,
			id == ccdef.AttrColorTempPhysicalMaxMireds, id == ccdef.AttrCoupleColorTempToLevelMinMireds:
			if cur, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), id); v != cur {
				return nil, fmt.Errorf("%w: colorcontrol: attribute 0x%04X is the configuration's (%v)", specserver.ErrNotHeld, id, cur)
			}
			continue
		case id == ccdef.AttrColorMode, id == ccdef.AttrEnhancedColorMode:
			if m, _ := v.(uint8); !s.supportsColorMode(ccdef.EnhancedColorModeEnum(m)) {
				return nil, fmt.Errorf("%w: colorcontrol: colour mode %d has no feature here", specserver.ErrInvalidValue, m)
			}
		}
		checked[id] = v
	}
	return checked, nil
}

// apply sets the colour state attributes checked holds; ColorMode and
// EnhancedColorMode follow each other when only one is given.
func (st *colorState) apply(checked map[datatype.AttributeID]any) {
	for id, dst := range map[datatype.AttributeID]*uint8{
		ccdef.AttrCurrentHue: &st.hue, ccdef.AttrCurrentSaturation: &st.saturation,
		ccdef.AttrColorLoopActive: &st.loopActive, ccdef.AttrColorLoopDirection: &st.loopDirection,
	} {
		if v, ok := checked[id].(uint8); ok {
			*dst = v
		}
	}
	for id, dst := range map[datatype.AttributeID]*uint16{
		ccdef.AttrEnhancedCurrentHue: &st.enhancedHue, ccdef.AttrCurrentX: &st.x, ccdef.AttrCurrentY: &st.y,
		ccdef.AttrColorTemperatureMireds: &st.mireds, ccdef.AttrColorLoopTime: &st.loopTime,
		ccdef.AttrColorLoopStartEnhancedHue: &st.loopStart, ccdef.AttrColorLoopStoredEnhancedHue: &st.loopStored,
	} {
		if v, ok := checked[id].(uint16); ok {
			*dst = v
		}
	}
	mode, hasMode := checked[ccdef.AttrColorMode].(uint8)
	enhanced, hasEnhanced := checked[ccdef.AttrEnhancedColorMode].(uint8)
	switch {
	case hasMode && hasEnhanced:
		st.mode, st.enhancedMode = ccdef.EnhancedColorModeEnum(mode), ccdef.EnhancedColorModeEnum(enhanced)
	case hasMode:
		st.mode, st.enhancedMode = ccdef.EnhancedColorModeEnum(mode), ccdef.EnhancedColorModeEnum(mode)
	case hasEnhanced:
		st.mode, st.enhancedMode = colorModeOf(ccdef.EnhancedColorModeEnum(enhanced)), ccdef.EnhancedColorModeEnum(enhanced)
	}
}

func equalMireds(a, b *uint16) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Handle implements [specserver.CommandRegistrar]; fn runs outside the server's
// command queue. A scene recall reaches the server's own logic, never fn
// ([ColorControlServer.MatterApplySceneValues]).
func (s *ColorControlServer) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. ColorControl defines no event, so
// every event is refused with [specserver.ErrNotEmitted]. ctx is the
// host's, entered as a host call.
func (s *ColorControlServer) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *ColorControlServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.events.SetEmitter(emitter)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write of Options or StartUpColorTemperatureMireds after the
// definition's checks and before it is stored, with the value in its
// stored form.
func (s *ColorControlServer) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
