// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package closure

import (
	"context"
	"fmt"
	"maps"
	"slices"

	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces: Handle ([specserver.SelfHeld]), Emit
// and EmitEvent ([specserver.Events]) and SetBeforeWrite ([specserver.WriteVeto]);
// SetAttributes is the setters'.
var (
	_ specserver.AttributeSetter   = (*ControlServer)(nil)
	_ specserver.CommandRegistrar  = (*ControlServer)(nil)
	_ specserver.EventEmitting     = (*ControlServer)(nil)
	_ specserver.BeforeWriteSetter = (*ControlServer)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the drive's own report,
// all or nothing — every value is checked against the definition first.
//   - OverallCurrentState's Position follows
//     [ControlServer.SetCurrentPosition] (null between the stops; the
//     server derives SecureState and emits SecureStateChanged), its Latch
//     [ControlServer.SetCurrentLatch] and its Speed
//     [ControlServer.SetCurrentSpeed]; a Latch or Speed field of a feature
//     the server does not advertise is refused, as connectedhomeip's
//     SetOverallCurrentState refuses it (ClosureControlCluster.cpp:347-365
//     at 043d5633).
//   - MainState Error with a non-empty CurrentErrorList is
//     [ControlServer.ReportError] (the OperationalError event); Disengaged,
//     and leaving it, is [ControlServer.SetEngaged] where the closure is
//     manually operable; any other MainState [ControlServer.SetMainState]
//     (Moving to Stopped emits MovementCompleted).
//   - CurrentErrorList alone is [ControlServer.SetErrorList].
//
// OverallTargetState is the commands' ([specserver.ErrNotHeld]).
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and events see it, and the call is not abortable.
func (s *ControlServer) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	var (
		pos              *closuredef.CurrentPositionEnum
		state            closuredef.MainStateEnum
		errs             []closuredef.ClosureErrorEnum
		setPos, setState bool
		setErrs          bool
		cur              currentReport
	)
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case closuredef.AttrMainState:
			n, _ := v.(uint8)
			state, setState = closuredef.MainStateEnum(n), true
		case closuredef.AttrCurrentErrorList:
			list, ok := v.([]closuredef.ClosureErrorEnum)
			if !ok && v != nil {
				return fmt.Errorf("%w: closure: CurrentErrorList %T", specserver.ErrInvalidValue, v)
			}
			errs = append(make([]closuredef.ClosureErrorEnum, 0, len(list)), list...)
			setErrs = true
		case closuredef.AttrOverallCurrentState:
			st, ok := structValue[closuredef.OverallCurrentStateStruct](v)
			if !ok {
				return fmt.Errorf("%w: closure: OverallCurrentState %T", specserver.ErrInvalidValue, v)
			}
			if p := st.Position; p != nil && !p.Null {
				cp := p.Value
				pos = &cp
			}
			setPos = true
			if l := st.Latch; l != nil {
				if !s.has(closuredef.FeatureMotionLatching) {
					return fmt.Errorf("%w: closure: OverallCurrentState Latch without MotionLatching", specserver.ErrInvalidValue)
				}
				cur.setLatch = true
				if !l.Null {
					cur.latch = &l.Value
				}
			}
			if sp := st.Speed; sp != nil {
				if !s.has(closuredef.FeatureSpeed) {
					return fmt.Errorf("%w: closure: OverallCurrentState Speed without Speed", specserver.ErrInvalidValue)
				}
				cur.speed = sp
			}
		default:
			return fmt.Errorf("%w: closure: attribute 0x%04X is the commands'", specserver.ErrNotHeld, id)
		}
	}
	// One set, one commit: the setters collect in tx, told once when the
	// set closes it (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.AttributeChanges)
	defer tx.Close()
	if setPos {
		cur.position, cur.setPosition = pos, true
		s.setCurrent(ctx, tx, cur)
	}
	switch {
	case setState && state == closuredef.MainStateError && len(errs) > 0:
		s.reportError(ctx, tx, errs)
		return nil
	case setState && state == closuredef.MainStateDisengaged && s.inst.Emits(closuredef.EventEngageStateChanged):
		s.setEngaged(ctx, tx, false)
	case setState && s.disengaged() && s.inst.Emits(closuredef.EventEngageStateChanged):
		s.setEngaged(ctx, tx, true)
		s.setMainState(ctx, tx, state)
	case setState:
		s.setMainState(ctx, tx, state)
	}
	if setErrs {
		s.setErrorList(ctx, tx, errs)
	}
	return nil
}

// disengaged reports whether MainState is Disengaged.
func (s *ControlServer) disengaged() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.mainState == closuredef.MainStateDisengaged
}

// structValue is a checked struct value, by value or pointer.
func structValue[T any](v any) (T, bool) {
	switch x := v.(type) {
	case *T:
		if x != nil {
			return *x, true
		}
	case T:
		return x, true
	}
	var zero T
	return zero, false
}
