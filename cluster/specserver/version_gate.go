// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"fmt"
	"reflect"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versionseam"
)

// A payload's Go type has the fields of every Matter version (ADR 0039), and
// its encoder writes each one that is set. What keeps a field, an enum value
// or a bit of another version off the wire is the definition the server was
// built from: a value that carries one is refused here, by name.

// lackedField is the field the struct value rv carries and fields — the
// definition's — do not state, "" when there is none. A field not every version
// has is a pointer (script/clustergen), so only a set one counts.
func lackedField(fields []spec.Field, rv reflect.Value) string {
	t := rv.Type()
next:
	for n := range t.NumField() {
		sf := t.Field(n)
		if sf.Type.Kind() != reflect.Pointer || !sf.IsExported() || rv.Field(n).IsNil() {
			continue
		}
		for fi := range fields {
			if n := goFieldName(fields[fi].Name); n == sf.Name || n+"Field" == sf.Name {
				continue next
			}
		}
		return sf.Name
	}
	return ""
}

// CheckEvent reports whether the instance emits eventID with data: an event
// outside its EventList is [ErrNotEmitted], and a payload in the definition's
// generated form that carries a struct field, an enum value or a bit the
// definition does not state, at any depth, is [ErrInvalidValue] naming it. The
// payload's constraints and conformance are not judged, nor is a payload in
// another form.
func (i *Elements) CheckEvent(eventID datatype.EventID, data any) error {
	ev := i.def.Event(eventID)
	if ev == nil || !i.Emits(eventID) {
		return fmt.Errorf("%w: %s event 0x%02X", ErrNotEmitted, i.def.Name, eventID)
	}
	return lackedEvent(i.def, ev, data, true)
}

// CheckEventFields reports a payload of def's event eventID, in the
// definition's generated form, that carries a struct field def does not state,
// at any depth: [ErrInvalidValue] naming it. It is what holds for an event
// whoever emits it, a hand-written server included; the enum values and bits
// are the emitter's ([Elements.CheckEvent]), as are the constraints and the
// conformance. An event def does not state, and a payload in another form, are
// not judged.
func CheckEventFields(def *spec.Cluster, eventID datatype.EventID, data any) error {
	if ev := def.Event(eventID); ev != nil {
		return lackedEvent(def, ev, data, false)
	}
	return nil
}

// lackedEvent is an [ErrInvalidValue] that names what the payload data carries
// that def's event ev does not state; the enum values and bits count with
// values.
func lackedEvent(def *spec.Cluster, ev *spec.Event, data any, values bool) error {
	if d, ok := data.(DefinitionFormer); ok {
		data = d.DefinitionForm()
	}
	rv := reflect.ValueOf(data)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct || rv.Type() != decodedType(ev, ev.Decode) {
		return nil
	}
	if lacked := lackedStruct(ev.Name, ev.Fields, rv, values); lacked != "" {
		return fmt.Errorf("%w: %w", ErrInvalidValue, spec.Errorf(contract.StatusConstraintError, "%s: %s", def.Name, lacked))
	}
	return nil
}

// lackedStruct names what the struct value rv carries that fields do not
// state, "" when there is nothing; the enum values and bits count with values.
func lackedStruct(where string, fields []spec.Field, rv reflect.Value, values bool) string {
	if name := lackedField(fields, rv); name != "" {
		return fmt.Sprintf("%s has no field %s", where, name)
	}
	for fi := range fields {
		f := &fields[fi]
		fv := definitionField(rv, f.Name)
		if !fv.IsValid() || f.Relaxed != "" || fv.Kind() == reflect.Pointer && fv.IsNil() {
			continue
		}
		if fv.Kind() == reflect.Pointer {
			fv = fv.Elem()
		}
		if lacked := lackedValue(where+"."+f.Name, f.Type, fv, values); lacked != "" {
			return lacked
		}
	}
	return ""
}

// lackedValue names what the value rv of the type t carries that t does not
// state, "" when there is nothing; enum values and bits count with values.
func lackedValue(where string, t spec.Type, rv reflect.Value, values bool) string {
	v := entryValue(rv.Interface())
	switch t.Kind {
	case spec.KindEnum:
		if n, ok := asUint(v); values && ok && enumUndefined(t.Enum, n) {
			return fmt.Sprintf("%s: %s has no value %d", where, t.Enum.Name, n)
		}
	case spec.KindBitmap:
		if n, ok := asUint(v); values && ok && t.Bitmap != nil && n&^t.Bitmap.Defined() != 0 {
			return fmt.Sprintf("%s: %s has no bits 0x%X", where, t.Bitmap.Name, n&^t.Bitmap.Defined())
		}
	case spec.KindStruct:
		if sv := reflect.ValueOf(v); t.Struct != nil && sv.Kind() == reflect.Struct {
			return lackedStruct(where, t.Struct.Fields, sv, values)
		}
	case spec.KindList:
		lv := reflect.ValueOf(v)
		if t.Entry == nil || t.Entry.Relaxed != "" || lv.Kind() != reflect.Slice {
			return ""
		}
		for n := range lv.Len() {
			if lacked := lackedValue(fmt.Sprintf("%s[%d]", where, n), t.Entry.Type, lv.Index(n), values); lacked != "" {
				return lacked
			}
		}
	default:
	}
	return ""
}

// notAccepted is the refusal of a handler for a command i does not accept.
func notAccepted(i *Elements, cmdID datatype.CommandID) error {
	return &versionseam.CommandError{Command: cmdID, Err: fmt.Errorf("%w: %s command 0x%02X", ErrNotAccepted, i.def.Name, cmdID)}
}
