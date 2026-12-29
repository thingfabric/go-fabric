// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A host's snapshot is written by the host's own tools, or by hand, and what
// the generator does not read would be missing from the definition without a
// word. So the snapshot is held to its form before it is read: every key is
// known, every id is stated and stated once, and nothing is null.

// check reports what is wrong with raw, whose place in the snapshot is at.
type check func(at string, raw json.RawMessage) error

// checkSnapshot holds a host's snapshot to its form.
func checkSnapshot(raw []byte) error {
	source := object(map[string]check{"name": word, "repository": anything, "commit": word, "licence": anything}, "name")
	return object(map[string]check{
		"sources": listOf("source", source, nil),
		"clusters": listOf("cluster", func(at string, raw json.RawMessage) error {
			if stated(raw).Origin == originDefinition {
				return nil
			}
			return clusterForm(at, raw)
		}, nil),
		"extensions": listOf("extension", extensionForm, nil),
	})("", raw)
}

// probe is what the checks look at beside the keys.
type probe struct {
	ID          *uint32      `json:"id"`
	Bit         *uint32      `json:"bit"`
	Name        string       `json:"name"`
	Origin      string       `json:"origin"`
	Metatype    string       `json:"metatype"`
	Constraint  *constraint  `json:"constraint"`
	Conformance *conformance `json:"conformance"`
	Effective   struct {
		Direction string `json:"direction"`
	} `json:"effective"`
}

// stated reads what it can of raw; what it cannot read, the check of the key
// reports.
func stated(raw json.RawMessage) probe {
	var p probe
	_ = json.Unmarshal(raw, &p)
	return p
}

// The forms of the parts, from the inside out. A key the generator does not
// read and parity/schema.json has, such as an element's stated layer beside
// "effective", is known and its value left alone.
var (
	conformanceForm = object(map[string]check{"text": text, "ast": anything}, "text")
	accessForm      = object(map[string]check{"fabric": text, "readPriv": text, "rw": text, "timed": flagged, "writePriv": text})
	qualityForm     = object(qualityKeys())
	placeForm       = object(map[string]check{"name": word, "path": text, "lines": text}, "name")
	featureForm     = object(map[string]check{
		"bit": number, "name": word, "conformance": anything,
		"effective": object(map[string]check{"title": text, "conformance": conformanceForm}),
	}, "bit", "name")
	attributeForm = object(elementKeys(valueForm), "id", "name", "effective")
	commandForm   = object(elementKeys(object(map[string]check{
		"direction": direction, "response": text, "fields": members, "access": accessForm, "conformance": conformanceForm, "quality": qualityForm,
	}, "direction")), "id", "name", "effective")
	eventForm = object(elementKeys(object(map[string]check{
		"priority": text, "fields": members, "access": accessForm, "conformance": conformanceForm,
	})), "id", "name", "effective")
	clusterForm = object(map[string]check{
		"id": number, "name": word, "origin": text, "class": text, "revision": number, "base": text, "source": placeForm,
		"attributes": listOf("attribute", attributeForm, byID), "commands": listOf("command", commandForm, byIDAndDirection),
		"events": listOf("event", eventForm, byID), "features": listOf("feature", featureForm, byBit), "datatypes": datatypes,
		"featureMap": anything, "attributeOrder": anything, "bindable": anything, "classification": anything,
	}, "id", "name")
	// extensionForm has the parts of an extension (spec.Extension): it adds
	// attributes and commands, no events and no features.
	extensionForm = object(map[string]check{
		"id": number, "name": word, "origin": text, "source": placeForm,
		"attributes": listOf("attribute", attributeForm, byID), "commands": listOf("command", commandForm, byIDAndDirection),
		"datatypes": datatypes,
	}, "id", "name")
	datatypes = listOf("datatype", datatypeForm, func(p probe) (string, bool) { return "the name " + p.Name, true })
)

// elementKeys are the keys of an attribute, a command or an event with the
// given resolved layer.
func elementKeys(effective check) map[string]check {
	keys := map[string]check{"id": number, "name": word, "effective": effective}
	for _, stated := range []string{"type", "access", "quality", "constraint", "conformance", "default", "direction", "response", "priority"} {
		keys[stated] = anything
	}
	return keys
}

// qualityKeys are the qualities the generator writes.
func qualityKeys() map[string]check {
	keys := map[string]check{}
	for _, f := range qualityFlags {
		keys[f.key] = flagged
	}
	return keys
}

// constraintForm and valueForm hold a part of their own kind, so they are
// functions.
func constraintForm(at string, raw json.RawMessage) error {
	return object(map[string]check{
		"text": text, "desc": flagged, "none": flagged, "value": anything, "min": anything, "max": anything, "in": anything, "cpMax": number,
		"entry": constraintForm, "parts": listOf("part", constraintForm, nil),
	})(at, raw)
}

// valueForm is an attribute's resolved layer, a field, a list's entry, an
// enum's value or a bitmap's member.
func valueForm(at string, raw json.RawMessage) error {
	return object(valueKeys(stated(raw).Metatype))(at, raw)
}

func valueKeys(metatype string) map[string]check {
	fields := members
	if metatype == "enum" || metatype == "bitmap" {
		fields = namedValues(metatype)
	}
	return map[string]check{
		"id": number, "name": word, "type": text, "metatype": text, "primitive": text, "scope": text, "entry": valueForm, "fields": fields,
		"conformance": conformanceForm, "access": accessForm, "quality": qualityForm, "constraint": constraintForm, "default": anything, "isSecret": flagged,
	}
}

func datatypeForm(at string, raw json.RawMessage) error {
	keys := valueKeys(stated(raw).Metatype)
	delete(keys, "id")
	return object(keys, "name", "metatype")(at, raw)
}

// members are the fields of a struct, a command or an event. Without an id a
// field would be left out; without a type only a disallowed one is.
func members(at string, raw json.RawMessage) error {
	return listOf("field", func(at string, raw json.RawMessage) error {
		if err := errors.Join(valueForm(at, raw), needs(at, raw, "id", "name")); err != nil {
			return err
		}
		if p := stated(raw); p.Metatype == "" && (p.Conformance == nil || p.Conformance.Text != "X") {
			return fmt.Errorf("%s: states no metatype", at)
		}
		return nil
	}, byID)(at, raw)
}

// namedValues are the values of an enum, each with an id or a range of ids
// (enumRanges), and the members of a bitmap, whose bits are in their
// constraint.
func namedValues(metatype string) check {
	return listOf("value", func(at string, raw json.RawMessage) error {
		if err := errors.Join(valueForm(at, raw), needs(at, raw, "name")); err != nil {
			return err
		}
		if p := stated(raw); metatype == "enum" && p.ID == nil && len(enumRanges([]*value{{Constraint: p.Constraint}})) == 0 {
			return fmt.Errorf("%s: states no id and no range of ids", at)
		}
		return nil
	}, byID)
}

// byID, byIDAndDirection and byBit are what no two entries of a list share; an
// id can stand for both commands of a pair.
func byID(p probe) (string, bool) {
	if p.ID == nil {
		return "", false
	}
	return fmt.Sprintf("the id 0x%04X", *p.ID), true
}

func byIDAndDirection(p probe) (string, bool) {
	id, ok := byID(p)
	return id + " as a " + p.Effective.Direction, ok
}

func byBit(p probe) (string, bool) {
	if p.Bit == nil {
		return "", false
	}
	return fmt.Sprintf("the bit %d", *p.Bit), true
}

// object is the check of an object that has no other keys than those of keys
// and states the needed ones.
func object(keys map[string]check, needed ...string) check {
	return func(at string, raw json.RawMessage) error {
		var stated map[string]json.RawMessage
		if err := json.Unmarshal(raw, &stated); err != nil || stated == nil {
			return fmt.Errorf("%s: want an object, not %s", at, excerpt(raw))
		}
		names := make([]string, 0, len(stated))
		for name := range stated {
			names = append(names, name)
		}
		slices.Sort(names)
		var errs []error
		for _, name := range names {
			if of, ok := keys[name]; !ok {
				errs = append(errs, fmt.Errorf("%s: no key %q belongs here", at, name))
			} else if err := of(under(at, name), stated[name]); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(append(errs, needs(at, raw, needed...))...)
	}
}

// needs reports the keys raw does not state.
func needs(at string, raw json.RawMessage, keys ...string) error {
	var stated map[string]json.RawMessage
	_ = json.Unmarshal(raw, &stated)
	var errs []error
	for _, key := range keys {
		if _, ok := stated[key]; !ok {
			errs = append(errs, fmt.Errorf("%s: states no %s", at, key))
		}
	}
	return errors.Join(errs...)
}

// listOf is the check of a list of what, each entry of the form of; unique is
// what no two entries share, nil for none.
func listOf(what string, of check, unique func(probe) (string, bool)) check {
	return func(at string, raw json.RawMessage) error {
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil || list == nil {
			return fmt.Errorf("%s: want a list, not %s", at, excerpt(raw))
		}
		// The list's own name says no more than its entries' does.
		owner := at[:max(0, strings.LastIndex(at, ": "))]
		held := map[string]string{}
		var errs []error
		for i, e := range list {
			p := stated(e)
			name := p.Name
			if name == "" {
				name = fmt.Sprintf("number %d", i+1)
			}
			if err := of(under(owner, what+" "+name), e); err != nil {
				errs = append(errs, err)
				continue
			}
			if unique == nil {
				continue
			}
			if key, ok := unique(p); ok {
				if held[key] != "" {
					errs = append(errs, fmt.Errorf("%s and %s have %s", under(owner, what+" "+held[key]), name, key))
				}
				held[key] = name
			}
		}
		return errors.Join(errs...)
	}
}

func under(at, name string) string {
	if at == "" {
		return name
	}
	return at + ": " + name
}

// excerpt is the start of raw, for a message.
func excerpt(raw json.RawMessage) string {
	if s := string(bytes.TrimSpace(raw)); len(s) <= 40 {
		return s
	}
	return string(bytes.TrimSpace(raw)[:40]) + "…"
}

// The checks of single values.

func anything(string, json.RawMessage) error { return nil }

func number(at string, raw json.RawMessage) error {
	return of[uint32](at, raw, "a number from 0 to 0xFFFFFFFF")
}

func flagged(at string, raw json.RawMessage) error { return of[bool](at, raw, "true or false") }

func text(at string, raw json.RawMessage) error { return of[string](at, raw, "a text") }

// word is a text that is not empty.
func word(at string, raw json.RawMessage) error {
	if string(raw) == `""` {
		return fmt.Errorf("%s: is empty", at)
	}
	return text(at, raw)
}

func direction(at string, raw json.RawMessage) error {
	if s := string(raw); s != `"request"` && s != `"response"` {
		return fmt.Errorf("%s: want request or response, not %s", at, excerpt(raw))
	}
	return nil
}

func of[T any](at string, raw json.RawMessage, want string) error {
	var v *T
	if err := json.Unmarshal(raw, &v); err != nil || v == nil {
		return fmt.Errorf("%s: want %s, not %s", at, want, excerpt(raw))
	}
	return nil
}
