// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
)

// The typed server's optional interfaces ([specserver.AttributeSetter],
// [specserver.CommandRegistrar], [specserver.EventEmitting], [specserver.BeforeWriteSetter]):
// the typed server of each of the three clusters (operationalstatedef,
// rvcoperationalstatedef, ovencavityoperationalstatedef) reaches the
// server's own setters through them.
var (
	_ specserver.AttributeSetter   = (*Server)(nil)
	_ specserver.CommandRegistrar  = (*Server)(nil)
	_ specserver.EventEmitting     = (*Server)(nil)
	_ specserver.BeforeWriteSetter = (*Server)(nil)
)

// SetAttributes implements [specserver.AttributeSetter]: the host's own
// change, all or nothing: one [Server.move] under the rules of the setters,
// told as one change. OperationalError follows [Server.SetOperationalError]
// (a value other than NoError moves the state to Error and is announced by
// the OperationalError event), OperationalState [Server.SetOperationalState]
// (applied after OperationalError, so leaving Error clears it; an
// OperationalError other than NoError beside an OperationalState other than
// Error is refused with [specserver.ErrInvalidValue], since the state would
// clear the error the event just announced — R2-P6-fsm-1568), PhaseList and
// CurrentPhase [Server.SetPhaseList] and [Server.SetCurrentPhase],
// CountdownTime [Server.SetCountdownTime]. OperationalStateList is the
// configuration's ([specserver.ErrNotHeld]).
//
// ctx is the host's, entered as [Server.SetOperationalState] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	set, err := s.decodePatch(patch.AttributeValues())
	if err != nil {
		return err
	}
	return s.move(hostcall.Enter(ctx), func(next *opState) error {
		if set.phases != nil {
			cur := next.currentPhase
			if set.current != nil {
				cur = *set.current
			}
			if err := next.setPhases(s.v, *set.phases, cur); err != nil {
				return err
			}
		} else if set.current != nil {
			if err := next.setPhase(*set.current); err != nil {
				return err
			}
		}
		if set.opError != nil {
			if set.state != nil && set.opError.ID != ErrorNoError && *set.state != StateError {
				return fmt.Errorf("%w: opstate: OperationalError 0x%02X with OperationalState 0x%02X: an error holds the state at Error", specserver.ErrInvalidValue, uint8(set.opError.ID), uint8(*set.state))
			}
			if err := next.setError(s.v, *set.opError); err != nil {
				return err
			}
		}
		if set.state != nil {
			if err := next.setState(s.states, *set.state); err != nil {
				return err
			}
		}
		if set.countdown != nil {
			return next.setCountdown(s.countOn, *set.countdown)
		}
		return nil
	})
}

// statePatch is a host's Patch in the server's types: nil for an attribute
// it does not set, a pointer to nil for one it sets to null.
type statePatch struct {
	state     *State
	opError   *ErrorState
	phases    *[]string
	current   **uint8
	countdown **uint32
}

// decodePatch holds values to the definition and reads them into the
// server's types.
func (s *Server) decodePatch(values map[datatype.AttributeID]any) (statePatch, error) {
	var out statePatch
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], nil)
		if err != nil {
			return out, err
		}
		var ok bool
		switch id {
		case opdef.AttrOperationalState:
			out.state, ok = decode[State](v)
		case opdef.AttrOperationalError:
			var e *opdef.ErrorStateStruct
			if e, ok = decode[opdef.ErrorStateStruct](v); ok {
				out.opError = &ErrorState{ID: ErrorID(e.ErrorStateId), Label: stringOf(e.ErrorStateLabel), Details: stringOf(e.ErrorStateDetails)}
			}
		case opdef.AttrPhaseList:
			out.phases, ok = decode[[]string](v)
		case opdef.AttrCurrentPhase:
			out.current, ok = decode[*uint8](v)
		case opdef.AttrCountdownTime:
			out.countdown, ok = decode[*uint32](v)
		default:
			return out, fmt.Errorf("%w: opstate: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
		if !ok {
			return out, fmt.Errorf("%w: opstate: attribute 0x%04X is a %T", specserver.ErrInvalidValue, id, v)
		}
	}
	return out, nil
}

// decode is v as a T, whatever type carries it — a derivation's own
// generated struct for OperationalState's, a list of any for one of
// strings ([spec.Convert]); false when it does not fit.
func decode[T any](v any) (*T, bool) {
	c, ok := spec.Convert(v, reflect.TypeFor[T]())
	if !ok {
		return nil, false
	}
	out, ok := c.Interface().(T)
	return &out, ok
}

// stringOf is *p, "" for nil.
func stringOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Handle implements [specserver.CommandRegistrar] ([specserver.HostHandlers]).
func (s *Server) Handle(cmdID datatype.CommandID, fn specserver.CommandHandler) error {
	return s.hooks.Register(s.inst, cmdID, fn)
}

// emit is [Server.EmitEvent]'s emission: the host's own event of the
// cluster, on endpoint at the priority the definition gives it. An event
// outside the EventList is [specserver.ErrNotEmitted]; an OperationCompletion's
// CompletionErrorCode must be one of the cluster's error states. Without
// an emitter the event is dropped. OperationalError is emitted by
// [Server.SetOperationalError] on its own; emitted here it changes no
// attribute. The emitter gets ctx.
func (s *Server) emit(ctx context.Context, endpoint datatype.EndpointNumber, eventID datatype.EventID, data any) error {
	if !s.inst.Emits(eventID) {
		return fmt.Errorf("%w: %s event 0x%02X", specserver.ErrNotEmitted, s.v.def.Name, eventID)
	}
	if eventID == opdef.EventOperationCompletion {
		if ev, ok := decode[opdef.OperationCompletionEvent](data); ok && !s.v.validError(ErrorID(ev.CompletionErrorCode)) {
			return fmt.Errorf("%w: 0x%02X", ErrUnknownError, ev.CompletionErrorCode)
		}
	}
	s.mu.Lock()
	emitter := s.emitter
	s.mu.Unlock()
	if emitter != nil {
		emitter.MatterEmitEvent(ctx, endpoint, s.inst.MatterDescribe().ID, eventID, data, s.inst.EventPriority(eventID))
	}
	return nil
}

// SetBeforeWrite implements [specserver.BeforeWriteSetter]. Every attribute of
// the cluster is read-only, so no controller write reaches a veto; it is
// kept for the typed server's one shape.
func (s *Server) SetBeforeWrite(fn func(ctx context.Context, attrID datatype.AttributeID, value any) error) {
	s.veto.Set(fn)
}
