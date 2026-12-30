// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/im"
)

// The refusals of a struct or command field's conformance. Each is
// answered CONSTRAINT_ERROR: matter.js's ConformanceError,
// EnumValueConformanceError and UnknownEnumValueError all carry
// Status.ConstraintError (packages/protocol/src/action/errors.ts:99-123 at
// 2fc8945be; UnknownEnumValueError is
// packages/protocol/src/action/errors.ts:99-103 at 2fc8945be).
var (
	// ErrConformance: a field the conformance requires is absent, one it
	// does not allow is present, or a choice group holds too few or too
	// many fields (matter.js ConformanceError).
	ErrConformance = errors.New("specserver: field conformance violated")
	// ErrEnumValueConformance: an enum value whose own conformance the
	// features or the sibling fields do not allow (matter.js
	// EnumValueConformanceError).
	ErrEnumValueConformance = errors.New("specserver: enum value conformance violated")
	// ErrUnknownEnumValue: a value without a member in its enum (matter.js
	// UnknownEnumValueError).
	ErrUnknownEnumValue = errors.New("specserver: enum value not defined")
)

// conformanceVerdict is what a conformance expression says of an element
// beside one record.
type conformanceVerdict uint8

const (
	// verdictRefused: a condition that does not hold; the next term of an
	// otherwise list may still decide.
	verdictRefused conformanceVerdict = iota
	// verdictRequired: a condition that holds.
	verdictRequired
	verdictOptional
	// verdictDisallowed ends an otherwise list, unlike verdictRefused.
	verdictDisallowed
	// verdictValue: a name or a literal, which holds when it has a value.
	verdictValue
	// verdictOpen: a name only a record answers, and there is none.
	verdictOpen
)

// judgement is a verdict and the value of a verdictValue.
type judgement struct {
	verdict conformanceVerdict
	value   confValue
}

// condition is the judgement of a condition that holds or not.
func condition(holds bool) judgement {
	if holds {
		return judgement{verdict: verdictRequired}
	}
	return judgement{verdict: verdictRefused}
}

// settled reads a value as a condition: one that is there holds, the null
// included.
func (j judgement) settled() judgement {
	if j.verdict == verdictValue {
		return condition(j.value.defined)
	}
	return j
}

// holds reports whether a settled judgement is true as an operand.
func (j judgement) holds() bool {
	return j.verdict == verdictRequired || j.verdict == verdictOptional
}

// refuses reports whether the judgement leaves no room for the element.
func (j judgement) refuses() bool {
	v := j.settled().verdict
	return v == verdictRefused || v == verdictDisallowed
}

// confValue is a value a conformance expression reads: absent when
// !defined, the null when defined and v is nil.
type confValue struct {
	v       any
	defined bool
}

// choiceGroup counts the fields of one choice group a record holds.
type choiceGroup struct {
	count, target  int
	orMore, orLess bool
}

// confRecord is the struct value the names of a conformance resolve in: its
// definition, its Go value, the choice groups counted so far and the scope
// of the names it does not have.
type confRecord struct {
	fields  *spec.Struct
	value   reflect.Value
	choices map[string]*choiceGroup
	scope   nameScope
}

// conformanceJudge reads conformance expressions of one element. It walks
// the expression each time: a name is looked up where it stands, and nothing
// is prepared or kept between two values.
//
// The outcomes mirror matter.js packages/node/src/behavior/state/validation/
// conformance-compiler.ts:86-756 and conformance-util.ts at 2fc8945be, which
// compiles an expression once per schema: conditions on features and the
// revision are decided by the definition, every other name by the record.
type conformanceJudge struct {
	elements *Elements
	// record is nil for an element judged on its features alone, the bit of
	// a bitmap: a name that needs a record is then verdictOpen.
	record *confRecord
	// own is the element's own value, counted into its choice group.
	own confValue
	// members is the enum whose members a name may be, set while a
	// comparison with a sibling of that type is read.
	members *spec.Enum
	// malformed is set by a comparison with an operand that has no value
	// ("LT > 4"). matter.js refuses to compile one (conformance-util.ts:183-196);
	// a field reads it as a condition that does not hold, a bit stays
	// unjudged ([Elements.checkBitConformance]).
	malformed bool
}

func (j *conformanceJudge) read(c schema.Conformance) judgement {
	switch c.Op {
	case schema.ConfMandatory:
		return judgement{verdict: verdictRequired}
	case schema.ConfDisallowed, schema.ConfObsolete:
		return judgement{verdict: verdictDisallowed}
	case schema.ConfRevision:
		return condition(max(int(j.elements.def.Revision), 1) >= c.Rev)
	case schema.ConfValue:
		return judgement{verdict: verdictValue, value: literalOf(c.Value)}
	case schema.ConfName:
		return j.name(c.Name)
	case schema.ConfDot:
		return j.member(operand(c, 0), operand(c, 1))
	case schema.ConfOptionalIf:
		if v := j.read(operand(c, 0)).settled(); v.verdict != verdictRequired {
			return v
		}
		return judgement{verdict: verdictOptional}
	case schema.ConfNot:
		v := j.read(operand(c, 0)).settled()
		if v.verdict == verdictOpen {
			return v
		}
		return condition(!v.holds())
	case schema.ConfAnd, schema.ConfOr, schema.ConfXor:
		return j.logic(c)
	case schema.ConfEq, schema.ConfNe, schema.ConfGt, schema.ConfLt, schema.ConfGte, schema.ConfLte:
		return j.comparison(c)
	case schema.ConfChoice:
		return j.choice(c)
	case schema.ConfOtherwise:
		return j.otherwise(c.Args)
	default:
		// "O", "P", "D", described in prose, nothing stated: no demand.
		return judgement{verdict: verdictOptional}
	}
}

// operand is operand n of c, an empty expression when c has none.
func operand(c schema.Conformance, n int) schema.Conformance {
	if n >= len(c.Args) {
		return schema.Conformance{Op: schema.ConfEmpty}
	}
	return c.Args[n]
}

// name reads a feature, a command or event of the cluster — whether it is
// served is not the record's to say, so it holds — or else a value.
func (j *conformanceJudge) name(name string) judgement {
	def := j.elements.def
	for n := range def.Features {
		if f := &def.Features[n]; f.Name == name {
			return condition(j.elements.features&f.Mask() != 0)
		}
	}
	if slices.ContainsFunc(def.Commands, func(c spec.Command) bool { return c.Name == name }) || //nolint:gocritic // a definition's few commands
		slices.ContainsFunc(def.Events, func(e spec.Event) bool { return e.Name == name }) { //nolint:gocritic // a definition's few events
		return judgement{verdict: verdictRequired}
	}
	return j.valueOf(name)
}

// valueOf reads the value a name has: an enum member where one may stand,
// a field of the record, an attribute of the cluster, or what the scope
// resolves beyond them.
func (j *conformanceJudge) valueOf(name string) judgement {
	value := func(v any, defined bool) judgement {
		return judgement{verdict: verdictValue, value: confValue{v: v, defined: defined}}
	}
	if j.members != nil {
		// matter.js finds the member by its camelized name
		// (conformance-compiler.ts:690, packages/model/src/models/ValueModel.ts:233-238
		// at 2fc8945be): "TwoDCARTZone" is the member "TwoDcartZone".
		for n := range j.members.Values {
			if m := &j.members.Values[n]; sameName(m.Name, name) {
				return value(m.Value, true)
			}
		}
	}
	if j.record == nil {
		return judgement{verdict: verdictOpen}
	}
	if f := j.sibling(name); f != nil {
		return judgement{verdict: verdictValue, value: fieldValueOf(fieldOfStruct(j.record.value, f.Name))}
	}
	scope := &j.record.scope
	for n := range j.elements.def.Attributes {
		if a := &j.elements.def.Attributes[n]; sameName(a.Name, name) {
			if scope.peers == nil {
				return value(nil, false)
			}
			return value(scope.peers(a.ID))
		}
	}
	if scope.outer == nil {
		return value(nil, false)
	}
	return value(scope.outer(name))
}

// sibling is the field of the record's definition a name names, nil for
// none.
func (j *conformanceJudge) sibling(name string) *spec.Field {
	if j.record == nil {
		return nil
	}
	for n := range j.record.fields.Fields {
		if f := &j.record.fields.Fields[n]; sameName(f.Name, name) {
			return f
		}
	}
	return nil
}

// member reads the member rhs names of the value lhs has; no value when
// either side is something else. A name that is also a command's
// ("TestRequest.Enable") is its value here.
func (j *conformanceJudge) member(lhs, rhs schema.Conformance) judgement {
	none := judgement{verdict: verdictValue}
	if rhs.Op != schema.ConfName {
		return none
	}
	of := j.read(lhs)
	if of.verdict == verdictRequired && lhs.Op == schema.ConfName {
		of = j.valueOf(lhs.Name)
	}
	switch {
	case of.verdict == verdictOpen:
		return of
	case of.verdict != verdictValue || !of.value.defined || of.value.v == nil:
		return none
	}
	return judgement{verdict: verdictValue, value: fieldValueOf(fieldOfStruct(reflect.ValueOf(of.value.v), rhs.Name))}
}

// logic reads "&", "|" and "^". One side may decide while the other is
// open.
func (j *conformanceJudge) logic(c schema.Conformance) judgement {
	l, r := j.read(operand(c, 0)).settled(), j.read(operand(c, 1)).settled()
	open := l.verdict == verdictOpen || r.verdict == verdictOpen
	fails := func(v judgement) bool { return v.verdict != verdictOpen && !v.holds() }
	switch {
	case c.Op == schema.ConfAnd && (fails(l) || fails(r)):
		return condition(false)
	case c.Op == schema.ConfOr && (l.holds() || r.holds()):
		return condition(true)
	case open:
		return judgement{verdict: verdictOpen}
	case c.Op == schema.ConfXor:
		return condition(l.holds() != r.holds())
	}
	return condition(c.Op == schema.ConfAnd)
}

// comparison reads "==", "!=" and the orders: it holds when both sides have
// a value other than null and the operator does. Beside a sibling enum a
// name may be one of its members ("Status == InvalidInMode").
func (j *conformanceJudge) comparison(c schema.Conformance) judgement {
	lhs, rhs := operand(c, 0), operand(c, 1)
	defer func(m *spec.Enum) { j.members = m }(j.members)
	if lhs.Op == schema.ConfName {
		if f := j.sibling(lhs.Name); f != nil && f.Type.Kind == spec.KindEnum && f.Type.Enum != nil {
			j.members = f.Type.Enum
		}
	}
	l, r := j.read(lhs), j.read(rhs)
	switch {
	case l.verdict == verdictOpen || r.verdict == verdictOpen:
		return judgement{verdict: verdictOpen}
	case l.verdict != verdictValue || r.verdict != verdictValue:
		j.malformed = true
		return condition(false)
	}
	return condition(l.value.v != nil && r.value.v != nil && compareValues(c.Op, l.value.v, r.value.v))
}

// choice reads the member of a choice group ("O.a+") and counts the
// element into the group unless its condition leaves it no room: a field
// that cannot be there does not count, nor call the group into being.
func (j *conformanceJudge) choice(c schema.Conformance) judgement {
	v := j.read(operand(c, 0))
	if c.Choice == nil || j.record == nil || v.refuses() {
		return v
	}
	g := j.record.choices[c.Choice.Name]
	if g == nil {
		g = &choiceGroup{target: c.Choice.Num, orMore: c.Choice.OrMore, orLess: c.Choice.OrLess}
		j.record.choices[c.Choice.Name] = g
	}
	if j.own.defined {
		g.count++
	}
	return v
}

// otherwise reads a list: its first term that is not refused decides; a "D"
// at the end is no term. Without a record a list decides only where one
// term is left, as matter.js leaves every other one to the record
// (conformance-compiler.ts:363-420).
func (j *conformanceJudge) otherwise(terms []schema.Conformance) judgement {
	if n := len(terms); n > 0 && terms[n-1].Op == schema.ConfDeprecated {
		terms = terms[:n-1]
	}
	var left []judgement
	for n := range terms {
		v := j.read(terms[n])
		if v.verdict == verdictRefused {
			continue
		}
		left = append(left, v)
		if j.record != nil || v.holds() {
			break
		}
	}
	switch {
	case len(left) == 1:
		return left[0]
	case j.record == nil:
		return judgement{verdict: verdictOpen}
	}
	return condition(false)
}

// nameScope resolves a name that is not a sibling: the cluster's
// attributes (matter.js resolves it through the managed value's parent,
// NameResolver.ts:88-105), then outer — matter.js's outerResolve, the
// request of a command whose response is judged (ProtocolService.ts:700-703).
//
// conformance switches the field conformance on, enums the enum-value
// part of it: [Elements.CheckConformance] judges both, a [Server] calls it
// for a controller's write, and a command response is judged without the
// enum values ([Elements.checkResponse]). The value checks of the host's
// own values ([Elements.CheckSet], [Elements.CheckValue]) and
// [Elements.ValidateWrite] leave it off.
//
// bits switches the conformance of a bitmap's bits on: a value the device
// sets ([Elements.CheckValue], [Elements.CheckSet], a [Server]'s initial
// values) is held to it, a controller's write ([Elements.ValidateWrite])
// is not. matter.js draws the same line by who acts: hasLocalActor
// (state/validation/ValueValidator.ts:289-304 at 2fc8945be).
//
// written marks a controller's written value ([CheckWrite]): the
// FabricIndex field of its structs is the accessing fabric's, assigned
// before validation, and is not judged.
//
// errs collects the errors of every field instead of stopping at the
// first ([nameScope.reject]); nil stops at the first. Only the request
// gate collects ([Elements.admitRequest]). Mirrors matter.js
// packages/node/src/behavior/state/validation/location.ts:64-80 at
// 2fc8945be (ValidationLocation.errors, ValidationLocation.reject).
type nameScope struct {
	written     bool
	peers       Siblings
	outer       func(name string) (any, bool)
	conformance bool
	enums       bool
	bits        bool
	errs        *[]error
}

// reject is err for a scope that collects no errors; for one that does,
// err is recorded and the check goes on (nil). A nil err is nil.
func (s nameScope) reject(err error) error {
	if err == nil || s.errs == nil {
		return err
	}
	*s.errs = append(*s.errs, err)
	return nil
}

// sameName reports whether two specification names name one element, as
// matter.js compares them camelized (conformance-compiler.ts:103 camelize).
func sameName(a, b string) bool { return strings.EqualFold(goFieldName(a), goFieldName(b)) }

// fieldValueOf reads a Go struct field as the value conformance sees: a
// nil pointer or interface is absent, a null Nullable or a pointer to a
// nil interface is the null.
func fieldValueOf(fv reflect.Value) confValue {
	if !fv.IsValid() {
		return confValue{}
	}
	switch fv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if fv.IsNil() {
			return confValue{}
		}
		fv = fv.Elem()
		if fv.Kind() == reflect.Interface {
			if fv.IsNil() {
				return confValue{defined: true}
			}
			fv = fv.Elem()
		}
	default:
	}
	v := fv.Interface()
	if x, isNull, ok := nullValue(v); ok {
		if isNull {
			return confValue{defined: true}
		}
		v = x
	}
	return confValue{v: v, defined: true}
}

// fieldOfStruct returns the Go field of v the definition field name maps to.
func fieldOfStruct(v reflect.Value, name string) reflect.Value {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return reflect.Value{}
	}
	t := v.Type()
	for n := range t.NumField() {
		if sf := t.Field(n); sf.IsExported() && sameName(sf.Name, name) {
			return v.Field(n)
		}
	}
	return reflect.Value{}
}

// compareValues applies op to two values: numbers by value whatever their
// Go width, other values by equality.
func compareValues(op schema.ConformanceOp, a, b any) bool {
	x, xok := numberOf(a)
	y, yok := numberOf(b)
	if xok && yok {
		switch op {
		case schema.ConfEq:
			return x == y
		case schema.ConfNe:
			return x != y
		case schema.ConfGt:
			return x > y
		case schema.ConfLt:
			return x < y
		case schema.ConfGte:
			return x >= y
		case schema.ConfLte:
			return x <= y
		default:
			return false
		}
	}
	switch op {
	case schema.ConfEq:
		return reflect.DeepEqual(a, b)
	case schema.ConfNe:
		return !reflect.DeepEqual(a, b)
	default:
		return false
	}
}

// numberOf is v as a float64 when it is a number of any Go type.
func numberOf(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		return rv.Float(), true
	default:
		return 0, false
	}
}

// literalOf is the value of a ConfValue node: a number, a bool or the
// null; any other text is kept as a string.
func literalOf(text string) confValue {
	switch strings.ToLower(text) {
	case "null":
		return confValue{defined: true}
	case "true":
		return confValue{v: true, defined: true}
	case "false":
		return confValue{v: false, defined: true}
	}
	if n, err := strconv.ParseInt(text, 0, 64); err == nil {
		return confValue{v: n, defined: true}
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil {
		return confValue{v: f, defined: true}
	}
	return confValue{v: strings.Trim(text, `"`), defined: true}
}

// checkFieldPresence judges whether the field f of the record rec, with the
// value own, may and must be there, and, for an enum, whether its
// conformance allows the member own names. A relaxed field
// ([spec.Field.Relaxed]) has no member check: matter.js switches a field's
// whole validation off (conformance.ts:36-40 at 2fc8945be).
func (i *Elements) checkFieldPresence(where string, f *spec.Field, own confValue, rec *confRecord) error {
	j := conformanceJudge{elements: i, record: rec, own: own}
	v := j.read(f.Conformance)
	switch {
	case v.refuses() && own.defined:
		return spec.Errorf(contract.StatusConstraintError, "%s.%s: Conformance %q: a value is there and must be absent: %w", where, f.Name, f.Conformance.Text, ErrConformance)
	case v.settled().verdict == verdictRequired && !own.defined && !f.Quality.Nullable:
		return spec.Errorf(contract.StatusConstraintError, "%s.%s: Conformance %q: the value has to be there and is absent: %w", where, f.Name, f.Conformance.Text, ErrConformance)
	}
	if !rec.scope.enums || f.Relaxed != "" || f.Type.Kind != spec.KindEnum || f.Type.Enum == nil || !own.defined || own.v == nil {
		return nil
	}
	return i.checkEnumMember(where, f, own.v, rec)
}

// checkEnumMember refuses the enum value own when the conformance of the
// member it names — by its value, else by the range that holds it — leaves
// it no room beside the record. A value without a member passes: the
// check of the datatype refuses it ([ErrUnknownEnumValue],
// [Elements.checkValueIn]). Mirrors matter.js conformance-compiler.ts:762-862
// at 2fc8945be.
func (i *Elements) checkEnumMember(where string, f *spec.Field, own any, rec *confRecord) error {
	n, ok := numberOf(own)
	if !ok || n < 0 {
		return nil
	}
	value, e := uint64(n), f.Type.Enum
	var (
		name, what string
		c          schema.Conformance
	)
	if m := slices.IndexFunc(e.Values, func(v spec.EnumValue) bool { return v.Value == value }); m >= 0 { //nolint:gocritic // a few members
		name, what, c = e.Values[m].Name, fmt.Sprintf("ID %d", value), e.Values[m].Conformance
	} else if m := slices.IndexFunc(e.Ranges, func(r spec.EnumRange) bool { return r.Contains(value) }); m >= 0 { //nolint:gocritic // a few ranges
		r := &e.Ranges[m]
		name, what, c = r.Name, fmt.Sprintf("range %d to %d", r.Min, r.Max), r.Conformance
	}
	text := c.Text
	if c.Op == schema.ConfChoice {
		c = operand(c, 0)
	}
	j := conformanceJudge{elements: i, record: rec, own: confValue{v: true, defined: true}}
	if j.read(c).refuses() {
		return spec.Errorf(contract.StatusConstraintError, "%s.%s: Conformance %q: the enum member %s (%s) must not be used: %w", where, f.Name, text, name, what, ErrEnumValueConformance)
	}
	return nil
}

// checkFieldConformance judges every field of the struct value rv against
// its conformance with the struct as the record, then the choice groups'
// counts ([Elements.checkFields] without the fields' values).
func (i *Elements) checkFieldConformance(where string, s *spec.Struct, rv reflect.Value, scope nameScope) error {
	return i.checkFields(where, s, rv, scope, nil)
}

// checkFields judges the struct value rv of s: of each field first whether it
// may and must be there, with the struct as the record, and then, with value
// set, its value; after the fields the counts of the choice groups, by name.
// Before them a field rv carries and s does not state is refused
// ([lackedField]).
// Each error goes to scope.reject: the first ends the check, unless scope
// collects them.
//
// The order is matter.js's (packages/node/src/behavior/state/validation/ValueValidator.ts:375-453
// at 2fc8945be). It throws the error of a choice group, so its first failing
// group ends the struct's check even where errors are collected; a
// collecting scope here gets every group's. The status is the same, since
// the first error decides it.
func (i *Elements) checkFields(where string, s *spec.Struct, rv reflect.Value, scope nameScope, value func(f *spec.Field) error) error {
	if name := lackedField(s.Fields, rv); name != "" {
		if err := scope.reject(spec.Errorf(contract.StatusConstraintError, "%s has no field %s", where, name)); err != nil {
			return err
		}
	}
	rec := &confRecord{fields: s, value: rv, choices: map[string]*choiceGroup{}, scope: scope}
	for fi := range s.Fields {
		f := &s.Fields[fi]
		if err := scope.reject(i.checkFieldPresence(where, f, fieldValueOf(fieldOfStruct(rv, f.Name)), rec)); err != nil {
			return err
		}
		if value != nil {
			if err := scope.reject(value(f)); err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rec.choices)) {
		ch := rec.choices[name]
		var err error
		switch {
		case ch.count < ch.target && !ch.orLess:
			err = spec.Errorf(contract.StatusConstraintError, "%s: Conformance choice %q: %d chosen, at least %d needed: %w", where, name, ch.count, ch.target, ErrConformance)
		case ch.count > ch.target && !ch.orMore:
			err = spec.Errorf(contract.StatusConstraintError, "%s: Conformance choice %q: %d chosen, at most %d accepted: %w", where, name, ch.count, ch.target, ErrConformance)
		}
		if err := scope.reject(err); err != nil {
			return err
		}
	}
	return nil
}

// CheckConformance holds the value of attrID to its type and constraint, and
// every struct field it carries — in the attribute's own struct, a list's
// entries, a nested struct — to the field's conformance. The struct is the
// record a name resolves in: a sibling field, else an attribute of the
// cluster through peers. Refused with CONSTRAINT_ERROR are a field the
// conformance requires and the value leaves out, one it does not allow, an
// enum value it does not allow or the enum does not define, and a choice
// group with too few or too many fields ([ErrConformance],
// [ErrEnumValueConformance], [ErrUnknownEnumValue]). A [Server] calls it for
// a controller's write; a self-held server may call it where it takes a
// struct.
//
// Mirrors matter.js packages/node/src/behavior/state/validation/ValueValidator.ts:162-185
// (enum values) and packages/node/src/behavior/state/validation/ValueValidator.ts:375-453
// (struct members) at 2fc8945be.
func (i *Elements) CheckConformance(attrID datatype.AttributeID, value any, peers Siblings) error {
	a := i.def.Attribute(attrID)
	if a == nil || value == nil {
		return nil
	}
	t, c := held(a.Type, a.Constraint, a.Relaxed)
	_, err := i.checkValueIn(a.Name, t, a.Quality.Nullable, c, specbase.Underlying(value), peers, nameScope{peers: peers, conformance: true, enums: true})
	return err
}

// checkResponse judges whether the fields of the response a handler returned
// are the ones their conformance asks for, and answers a failure FAILURE. The
// name of the request command is its fields ("TestRequest.Enable"); a name
// the response does not have is an attribute's. No response — nil, or a nil
// pointer — is one without fields. Mirrors matter.js
// packages/node/src/node/integration/ProtocolService.ts:603-624 and
// packages/node/src/node/integration/ProtocolService.ts:700-726 at 2fc8945be.
//
// The fields' types, constraints and enum values, and the structs nested in
// the response, are not judged: the module's servers answer what matter.js's
// behaviors answer, and the response schema refuses some of it — DoorLock
// echoes an index out of range (packages/node/src/behaviors/door-lock/DoorLockServer.ts:704-707)
// and puts a cluster status code into the global status enum
// (packages/node/src/behaviors/door-lock/DoorLockServer.ts:441, at 2fc8945be). A
// payload in neither the definition's generated form nor a declared one
// ([payloadValue]) is not judged.
//
// A field at any depth that the definition does not state is refused: another
// Matter version has it, and the encoder would write it.
func (i *Elements) checkResponse(cmdID datatype.CommandID, request, response any, peers Siblings, write im.CommandFieldsWriter) error {
	req := i.def.Command(cmdID, spec.Request)
	if req == nil {
		return nil
	}
	resp := i.def.ResponseOf(req)
	if resp == nil || len(resp.Fields) == 0 {
		return nil
	}
	rv, ok := payloadValue(resp, response, true)
	if !ok {
		var err error
		if rv, ok, err = i.writtenResponse(req, resp, response, write); !ok || err != nil {
			return err
		}
	}
	scope := nameScope{peers: peers, conformance: true, outer: func(name string) (any, bool) {
		if request != nil && sameName(name, req.Name) {
			return request, true
		}
		return nil, false
	}}
	if err := i.checkFieldConformance(i.def.Name+": "+resp.Name, &spec.Struct{Name: resp.Name, Fields: resp.Fields}, rv, scope); err != nil {
		return spec.Errorf(contract.StatusFailure, "%s: response validation failed for %s: %w", i.def.Name, req.Name, err)
	}
	if rv.Kind() == reflect.Struct {
		if lacked := lackedStruct(resp.Name, resp.Fields, rv, false); lacked != "" {
			return spec.Errorf(contract.StatusFailure, "%s: response validation failed for %s: %s", i.def.Name, req.Name, lacked)
		}
	}
	return nil
}
