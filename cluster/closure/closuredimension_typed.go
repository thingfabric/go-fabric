// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure

import (
	"context"
	"fmt"
	"maps"
	"slices"

	cd "thingfabric.dev/go-fabric/cluster/spec/closuredimension"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/changetx"
)

// The typed server's optional interfaces: Handle ([specserver.SelfHeld]), Emit
// ([specserver.Events]) and SetBeforeWrite ([specserver.WriteVeto]); SetAttributes is
// the setters'.
var (
	_ specserver.AttributeSetter   = (*DimensionServer)(nil)
	_ specserver.CommandRegistrar  = (*DimensionServer)(nil)
	_ specserver.EventEmitting     = (*DimensionServer)(nil)
	_ specserver.BeforeWriteSetter = (*DimensionServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the device's own
// report, all or nothing — every value is checked against the definition
// and the rules of its setter before any is applied: CurrentState
// ([DimensionServer.SetCurrentState], with its quiet reporting),
// TargetState ([DimensionServer.SetTargetState]), UnitRange
// ([DimensionServer.SetUnitRange]) and LimitRange
// ([DimensionServer.SetLimitRange]). The other attributes are the
// configuration's ([specserver.ErrNotHeld]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *DimensionServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx, origin := changetx.EnterHost(ctx, s)
	values := patch.AttributeValues()
	var apply []func(*changetx.Tx) error
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case cd.AttrCurrentState, cd.AttrTargetState:
			st, ok := optionalStruct[cd.DimensionStateStruct](v)
			if !ok {
				return fmt.Errorf("%w: closure: attribute 0x%04X %T", specserver.ErrInvalidValue, id, v)
			}
			if st != nil {
				if err := s.checkState(*st, id == cd.AttrTargetState); err != nil {
					return err
				}
			}
			if id == cd.AttrCurrentState {
				apply = append(apply, func(tx *changetx.Tx) error { return s.setCurrentState(ctx, origin, tx, st) })
			} else {
				apply = append(apply, func(tx *changetx.Tx) error { return s.setTargetState(ctx, origin, tx, st) })
			}
		case cd.AttrUnitRange:
			r, ok := optionalStruct[cd.UnitRangeStruct](v)
			if !ok {
				return fmt.Errorf("%w: closure: UnitRange %T", specserver.ErrInvalidValue, v)
			}
			if err := s.checkUnitRange(r); err != nil {
				return err
			}
			apply = append(apply, func(tx *changetx.Tx) error { return s.setUnitRange(ctx, origin, tx, r) })
		case cd.AttrLimitRange:
			r, ok := structValue[cd.RangePercent100thsStruct](v)
			if !ok {
				return fmt.Errorf("%w: closure: LimitRange %T", specserver.ErrInvalidValue, v)
			}
			if err := s.checkLimitRange(r); err != nil {
				return err
			}
			apply = append(apply, func(tx *changetx.Tx) error { return s.setLimitRange(ctx, origin, tx, r) })
		default:
			return fmt.Errorf("%w: closure: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the setters collect in tx, told — and the
	// DataVersion advanced — once when the set closes it (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.AttributeChanges)
	defer tx.Close()
	for _, fn := range apply {
		if err := fn(tx); err != nil {
			return err
		}
	}
	return nil
}

// optionalStruct is a checked nullable struct value: nil for null.
func optionalStruct[T any](v any) (*T, bool) {
	if v == nil {
		return nil, true
	}
	t, ok := structValue[T](v)
	if !ok {
		return nil, false
	}
	return &t, true
}
