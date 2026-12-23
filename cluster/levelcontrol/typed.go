// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package levelcontrol

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces ([specserver.AttributeSetter],
// [specserver.CommandRegistrar], [specserver.EventEmitting], [specserver.BeforeWriteSetter]).
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.Restorer          = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
	_ contract.EventReceiver       = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing, checked against each attribute's type and constraint and
// reported — no write veto, no port write refusal. An attribute set to the
// value it holds is no change and is not reported, and a set that changed
// nothing reports nothing. CurrentLevel is set
// directly ([New]'s level; a server over a [lvldef.LevelSource] reads the level
// from the port, so it is not the server's to set: [specserver.ErrNotHeld]); a
// running transition is not stopped — its next step overwrites the value,
// as matter.js's next step overwrites a state write
// (packages/node/src/behavior/Transitions.ts:657-749, :755-803 at effbe2151); matter.js
// ends the transition only when the written value equals its target
// (:926-957 #instrumentProperty), which the engine does not mirror. OnLevel
// and Options go to the port (the held state of [New]) first — a write the
// port refuses undoes the port's writes before it, so the set stays all or
// nothing —, StartUpCurrentLevel, OnOffTransitionTime and DefaultMoveRate are
// the server's, and MinLevel and MaxLevel accept their fixed values only.
// RemainingTime is derived: [specserver.ErrNotHeld].
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) — its
// cancellation and deadline stripped, every module request value masked —
// and the port's setters and the change listeners see the entered context.
// The set is not abortable.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	ids := slices.Sorted(maps.Keys(values))
	checked := make([]attrSet, 0, len(ids))
	for _, id := range ids {
		v, err := s.inst.CheckSet(id, values[id], s.peer)
		if err != nil {
			return err
		}
		switch id {
		case lvldef.AttrCurrentLevel:
			if s.held == nil {
				return fmt.Errorf("%w: levelcontrol: CurrentLevel is the LevelSource's", specserver.ErrNotHeld)
			}
		case lvldef.AttrRemainingTime:
			return fmt.Errorf("%w: levelcontrol: RemainingTime is derived from the running transition", specserver.ErrNotHeld)
		case lvldef.AttrMinLevel, lvldef.AttrMaxLevel:
			if fixed, _ := s.MatterRead(contract.WithSubject(ctx, contract.InternalSubject()), id); v != fixed {
				return fmt.Errorf("%w: levelcontrol: attribute 0x%04X is fixed at %v", specserver.ErrNotHeld, id, fixed)
			}
			continue
		case lvldef.AttrOnLevel, lvldef.AttrOptions:
			if s.src == nil {
				return errNoSource("SetAttributes")
			}
		}
		checked = append(checked, attrSet{id, v})
	}
	// One set is one commit: an attribute counts as changed only when it
	// differs from before, as the controller's write does
	// ([Server.MatterWrite]). Mirrors matter.js
	// packages/node/src/behavior/state/managed/Datasource.ts:1692-1697 at
	// effbe2151 (#noteIfChanged notes nothing for an equal value).
	changed, err := s.setOnPort(ctx, checked)
	if err != nil {
		return err
	}
	level := false
	for _, c := range checked {
		switch c.id {
		case lvldef.AttrCurrentLevel:
			s.held.setLevel(setUint8(c.v))
			level = true
		case lvldef.AttrStartUpCurrentLevel, lvldef.AttrOnOffTransitionTime, lvldef.AttrDefaultMoveRate:
			if s.setHeldValue(c.id, c.v) {
				changed = append(changed, c.id)
			}
		}
	}
	// One set, one commit: the plain attributes and CurrentLevel collect in
	// tx and reach the listeners as one change when the set closes it, so
	// the bridge advances the DataVersion once (F-db91886c-10).
	// CurrentLevel's report still waits for its throttle.
	tx := changetx.Begin(ctx, &s.changes)
	defer tx.Close()
	if len(changed) > 0 {
		tx.NotifyFrom(ctx, contract.OriginHostSet, changed...)
	}
	if level {
		// the one place CurrentLevel is reported
		s.observeLevel(ctx, tx, contract.OriginHostSet)
	}
	return nil
}

// attrSet is one checked attribute of a [Server.SetAttributes] set.
type attrSet struct {
	id datatype.AttributeID
	v  any
}

// setOnPort writes the set's Options and OnLevel to the port and returns
// the attributes it changed. The port's writes go first in a set, each
// undone when a later one is refused, so the set is all or nothing over a
// port as well (R2-P6-api-1410). An undo the port refuses as well leaves
// its value changed: the error says so, and the change is reported.
func (s *Server) setOnPort(ctx context.Context, checked []attrSet) ([]datatype.AttributeID, error) {
	var changed []datatype.AttributeID
	var undo []func() error
	refuse := func(err error) error {
		var kept []datatype.AttributeID
		for i := len(undo) - 1; i >= 0; i-- {
			if uerr := undo[i](); uerr != nil {
				err = errors.Join(err, uerr)
				kept = append(kept, changed[i])
			}
		}
		if len(kept) > 0 {
			slices.Sort(kept)
			s.changes.NotifyFrom(ctx, contract.OriginHostSet, kept...)
		}
		return err
	}
	for _, c := range checked {
		switch c.id {
		case lvldef.AttrOptions:
			options, _ := c.v.(uint8) // a map8 per CheckSet
			before := s.src.Options(ctx)
			if err := s.src.SetOptions(ctx, options); err != nil {
				return nil, refuse(fmt.Errorf("levelcontrol: set Options: %w", err))
			}
			if s.src.Options(ctx) != before {
				changed = append(changed, c.id)
				undo = append(undo, func() error { return s.src.SetOptions(ctx, before) })
			}
		case lvldef.AttrOnLevel:
			before, knownBefore := s.src.OnLevel(ctx)
			if err := s.src.SetOnLevel(ctx, setUint8(c.v)); err != nil {
				return nil, refuse(fmt.Errorf("levelcontrol: set OnLevel: %w", err))
			}
			if after, known := s.src.OnLevel(ctx); known != knownBefore || (known && after != before) {
				changed = append(changed, c.id)
				var prev *uint8
				if knownBefore {
					prev = &before
				}
				undo = append(undo, func() error { return s.src.SetOnLevel(ctx, prev) })
			}
		}
	}
	return changed, nil
}

// setUint8 is a checked nullable uint8 in its stored form: nil for
// null.
func setUint8(v any) *uint8 {
	b, ok := v.(uint8)
	if !ok {
		return nil
	}
	return &b
}

// Handle implements [specserver.CommandRegistrar]. A scene recall reaches the
// server's own logic, never fn ([Server.MatterApplySceneValues]); a host
// that keeps the server's gate, transition and scene invalidation
// implements the [lvldef.LevelSource] port instead.
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.host.Register(s.inst, cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. LevelControl defines no event, so
// every event is refused with [specserver.ErrNotEmitted].
// ctx is the host's, entered as a host call.
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.inst, eventID, data)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) { s.events.SetEmitter(emitter) }

// SetBeforeWrite implements [specserver.BeforeWriteSetter]: fn vetoes a
// controller's write after the definition's checks and before it reaches
// the port, with the value in its stored form.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
