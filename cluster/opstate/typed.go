// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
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

// SetAttributes implements [specserver.AttributeSetter]: the host's own change,
// all or nothing — every value is checked against the definition and the
// rules of its setter before any is applied. OperationalError follows
// [Server.SetOperationalError] (a value other than NoError moves the state
// to Error and emits the OperationalError event), OperationalState
// [Server.SetOperationalState] (applied after OperationalError, so leaving
// Error clears it; an OperationalError other than NoError beside an
// OperationalState other than Error is refused with [specserver.ErrInvalidValue],
// since the state would clear the error the event just announced —
// R2-P6-fsm-1568), PhaseList and CurrentPhase [Server.SetPhaseList] and
// [Server.SetCurrentPhase], CountdownTime [Server.SetCountdownTime].
// OperationalStateList is the configuration's ([specserver.ErrNotHeld]).
//
// ctx is the host's, entered as [Server.SetOperationalState] enters it.
func (s *Server) SetAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := patch.AttributeValues()
	var (
		st                                  State
		es                                  ErrorState
		phases                              []string
		cur                                 *uint8
		count                               *uint32
		setState, setErr, setPhases, setCur bool
		setCount                            bool
	)
	for _, id := range slices.Sorted(maps.Keys(values)) {
		v, err := s.inst.CheckSet(id, values[id], nil)
		if err != nil {
			return err
		}
		switch id {
		case opdef.AttrOperationalState:
			n, _ := uintOf(v)
			st, setState = State(n), true //nolint:gosec // the definition checked the enum's width
		case opdef.AttrOperationalError:
			e, ok := errorStateOf(v)
			if !ok {
				return fmt.Errorf("%w: opstate: OperationalError %T", specserver.ErrInvalidValue, v)
			}
			es, setErr = e, true
		case opdef.AttrPhaseList:
			p, ok := stringsOf(v)
			if !ok {
				return fmt.Errorf("%w: opstate: PhaseList %T", specserver.ErrInvalidValue, v)
			}
			phases, setPhases = p, true
		case opdef.AttrCurrentPhase:
			if n, ok := uintOf(v); ok {
				c := uint8(n) //nolint:gosec // the definition checked uint8
				cur = &c
			}
			setCur = true
		case opdef.AttrCountdownTime:
			if n, ok := uintOf(v); ok {
				c := uint32(n) //nolint:gosec // the definition checked elapsed-s
				count = &c
			}
			setCount = true
		default:
			return fmt.Errorf("%w: opstate: attribute 0x%04X is the configuration's", specserver.ErrNotHeld, id)
		}
	}
	if err := s.checkSet(st, setState, es, setErr, phases, setPhases, cur, setCur, count, setCount); err != nil {
		return err
	}
	if s.checkedForTests != nil {
		s.checkedForTests()
	}
	// One set, one commit: the setters collect in tx, told — and the
	// DataVersion advanced — once when the set closes it (F-db91886c-10).
	tx := changetx.Begin(ctx, &s.AttributeChanges)
	defer tx.Close()
	if setPhases {
		if !setCur {
			cur = s.phase()
		}
		if err := s.setPhaseList(ctx, tx, phases, cur); err != nil {
			return err
		}
	} else if setCur {
		if err := s.setCurrentPhase(ctx, tx, cur); err != nil {
			return err
		}
	}
	if setErr {
		if err := s.setOperationalError(ctx, tx, es); err != nil {
			return err
		}
	}
	if setState {
		if err := s.setOperationalState(ctx, tx, st); err != nil {
			return err
		}
	}
	if setCount {
		return s.setCountdownTime(ctx, tx, count)
	}
	return nil
}

// checkSet is SetAttributes' check of every value before any is applied:
// the rules each setter applies.
func (s *Server) checkSet(st State, setState bool, es ErrorState, setErr bool, phases []string, setPhases bool,
	cur *uint8, setCur bool, count *uint32, setCount bool,
) error {
	if setState && !slices.ContainsFunc(s.states, func(e StateEntry) bool { return e.ID == st }) {
		return fmt.Errorf("%w: 0x%02X", ErrStateNotListed, uint8(st))
	}
	if setErr {
		if err := s.checkErrorState(es); err != nil {
			return err
		}
	}
	if setErr && setState && es.ID != ErrorNoError && st != StateError {
		return fmt.Errorf("%w: opstate: OperationalError 0x%02X with OperationalState 0x%02X: an error holds the state at Error", specserver.ErrInvalidValue, uint8(es.ID), uint8(st))
	}
	switch {
	case setPhases:
		if !setCur {
			cur = s.phase()
		}
		if err := checkPhases(phases, cur); err != nil {
			return err
		}
		if s.v.phases != nil {
			for _, p := range phases {
				if !slices.Contains(s.v.phases, p) {
					return fmt.Errorf("%w: %q", ErrPhaseNotAllowed, p)
				}
			}
		}
	case setCur:
		s.mu.Lock()
		n := len(s.phases)
		s.mu.Unlock()
		valid := (n == 0 && cur == nil) || (n > 0 && cur != nil && int(*cur) < n)
		if !valid {
			return fmt.Errorf("%w: %v for %d phases", ErrCurrentPhase, cur, n)
		}
	}
	if setCount && (!s.countOn || (count != nil && *count > CountdownTimeMax)) {
		return ErrCountdownTime
	}
	return nil
}

// phase is the current CurrentPhase.
func (s *Server) phase() *uint8 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.currentPhase == nil {
		return nil
	}
	c := *s.currentPhase
	return &c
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
		if code, ok := uintOf(fieldOf(data, "CompletionErrorCode")); ok && !s.v.validError(ErrorID(code)) { //nolint:gosec // the generated field is a uint8 enum
			return fmt.Errorf("%w: 0x%02X", ErrUnknownError, code)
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

// uintOf is a stored unsigned value (the width type of an enum or
// integer); false for null or another kind.
func uintOf(v any) (uint64, bool) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return 0, false
	}
	switch rv.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint(), true
	case reflect.Pointer:
		if rv.IsNil() {
			return 0, false
		}
		return uintOf(rv.Elem().Interface())
	default:
		return 0, false
	}
}

// fieldOf is the field name of the struct v (or of the struct v points
// to), the name compared without case (the generated types spell "Id",
// cluster/wire "ID"); nil when there is none.
func fieldOf(v any, name string) any {
	rv := reflect.Indirect(reflect.ValueOf(v))
	if rv.Kind() != reflect.Struct {
		return nil
	}
	f := rv.FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, name) })
	if !f.IsValid() {
		return nil
	}
	return f.Interface()
}

// stringOf is a string field's value: the string, or what a *string
// points to ("" for nil).
func stringOf(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case *string:
		if s != nil {
			return *s
		}
	}
	return ""
}

// errorStateOf reads an ErrorStateStruct of any of the three clusters'
// generated types (or the wire one) into an [ErrorState].
func errorStateOf(v any) (ErrorState, bool) {
	id, ok := uintOf(fieldOf(v, "ErrorStateID"))
	if !ok {
		return ErrorState{}, false
	}
	return ErrorState{
		ID:      ErrorID(id), //nolint:gosec // the generated field is a uint8 enum
		Label:   stringOf(fieldOf(v, "ErrorStateLabel")),
		Details: stringOf(fieldOf(v, "ErrorStateDetails")),
	}, true
}

// stringsOf is a stored list of strings; nil (null) is a nil list.
func stringsOf(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil, false
	}
	out := make([]string, 0, rv.Len())
	for i := range rv.Len() {
		e := rv.Index(i)
		if e.Kind() == reflect.Interface {
			e = e.Elem()
		}
		if e.Kind() != reflect.String {
			return nil, false
		}
		out = append(out, e.String())
	}
	return out, true
}
