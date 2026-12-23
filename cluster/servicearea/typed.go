// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package servicearea

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
)

// The typed server's optional interfaces: Handle ([specserver.SelfHeld]), Emit
// ([specserver.Events]) and SetBeforeWrite ([specserver.WriteVeto]); SetAttributes
// holds matter.js's assertions.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// change, all or nothing. The values are held to the assertions of
// matter.js's initialize (ServiceAreaServer.ts:37-52 at effbe2151), in the
// order SupportedMaps (which matter.js asserts after SupportedAreas),
// SupportedAreas (against the new maps), SelectedAreas, CurrentArea and
// Progress (against the new areas) — before any is applied, and reported as one change; EstimatedEndTime
// follows [Server.SetEstimatedEndTime] (its quiet reporting), and a null
// CurrentArea makes it null too.
//
// ctx is the host's, entered as [Server.SetSupportedAreas] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	values := patch.AttributeValues()
	var (
		areas    []sa.AreaStruct
		mapList  []sa.MapStruct
		selected []uint32
		current  *uint32
		end      *uint32
		progress []sa.ProgressStruct
		set      = map[datatype.AttributeID]bool{}
	)
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		ok := true
		switch id {
		case sa.AttrSupportedAreas:
			areas, ok = listValue[sa.AreaStruct](v)
		case sa.AttrSupportedMaps:
			mapList, ok = listValue[sa.MapStruct](v)
		case sa.AttrSelectedAreas:
			selected, ok = listValue[uint32](v)
		case sa.AttrCurrentArea:
			current = uint32Ptr(v)
		case sa.AttrEstimatedEndTime:
			end = uint32Ptr(v)
		case sa.AttrProgress:
			progress, ok = listValue[sa.ProgressStruct](v)
		}
		if !ok {
			return fmt.Errorf("%w: servicearea: attribute 0x%04X %T", specserver.ErrInvalidValue, id, v)
		}
		set[id] = true
	}
	// One set, one commit: the setters collect in tx, told — and the
	// DataVersion advanced — once when the set closes it (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.AttributeChanges)
	defer tx.Close()
	if err := s.setState(ctx, origin, tx, set, areas, mapList, selected, current, progress); err != nil {
		return err
	}
	switch {
	case set[sa.AttrEstimatedEndTime]:
		return s.setEstimatedEndTime(ctx, origin, tx, end)
	case set[sa.AttrCurrentArea] && current == nil && s.Serves(sa.AttrEstimatedEndTime):
		return s.setEstimatedEndTime(ctx, origin, tx, nil)
	}
	return nil
}

// setState checks and stores the list and CurrentArea values of a Set
// under the lock, restoring the state when one is refused, and reports the
// ones it stored, under ctx.
func (s *Server) setState(ctx context.Context, origin contract.Origin, tx *changetx.Tx, set map[datatype.AttributeID]bool, areas []sa.AreaStruct, mapList []sa.MapStruct, selected []uint32, current *uint32, progress []sa.ProgressStruct) error {
	s.mu.Lock()
	before := s.observedLocked()
	oldAreas, oldMaps, oldSelected, oldCurrent, oldProgress := s.areas, s.maps, s.selected, s.current, s.progress
	steps := []struct {
		id    datatype.AttributeID
		check func() error
		store func()
	}{
		{sa.AttrSupportedMaps, func() error { return s.checkMaps(mapList) }, func() { s.maps = slices.Clone(mapList) }},
		{sa.AttrSupportedAreas, func() error { return s.checkAreas(areas) }, func() { s.areas = slices.Clone(areas) }},
		{sa.AttrSelectedAreas, func() error { return s.checkSelected(selected) }, func() { s.selected = slices.Clone(selected) }},
		{sa.AttrCurrentArea, func() error { return s.checkCurrent(current) }, func() { s.current = clonePtr(current) }},
		{sa.AttrProgress, func() error { return s.checkProgress(progress) }, func() { s.progress = deepcopy.Each(progress) }},
	}
	for _, st := range steps {
		if !set[st.id] {
			continue
		}
		if err := st.check(); err != nil {
			s.areas, s.maps, s.selected, s.current, s.progress = oldAreas, oldMaps, oldSelected, oldCurrent, oldProgress
			s.mu.Unlock()
			return err
		}
		st.store()
	}
	changed := s.observedLocked().Since(before)
	s.mu.Unlock()
	s.changed(ctx, origin, tx, changed...)
	return nil
}

// listValue is a checked list value — a []T or a list type of it, such
// as a spec.List; nil is an empty list.
func listValue[T any](v any) ([]T, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case []T:
		return x, true
	}
	rv, t := reflect.ValueOf(v), reflect.TypeFor[[]T]()
	if rv.Kind() == reflect.Slice && rv.Type().ConvertibleTo(t) {
		out, _ := rv.Convert(t).Interface().([]T)
		return out, true
	}
	return nil, false
}

// uint32Ptr is a checked nullable uint32: nil for null.
func uint32Ptr(v any) *uint32 {
	if n, ok := v.(uint32); ok {
		return &n
	}
	return nil
}

// Handle implements [specserver.CommandRegistrar] ([specserver.SelfHeld.Handle]).
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.held.Handle(cmdID, fn)
}

// EmitEvent implements [specserver.EventEmitting]. ServiceArea defines no event, so
// every event is refused with [specserver.ErrNotEmitted]. ctx is the
// host's, entered as a host call (internal/hostcall.Enter).
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	return s.events.EmitEvent(ctx, s.Elements, eventID, data)
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter] ([specserver.WriteVeto]).
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
