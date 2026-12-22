// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/idvalue"
	"thingfabric.dev/go-fabric/internal/specbase"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
)

// Siblings resolves the current value of a sibling attribute a constraint
// names ("minMeasuredValue to maxMeasuredValue", "max numberOfPositions -
// 1"); nil resolves none. A bound computed from a name that does not
// resolve admits every value, as matter.js's does (Constraint.ts:193-205
// at effbe2151); one computed from literals alone ("max 2^62 - 1") always
// holds.
type Siblings func(attrID datatype.AttributeID) (any, bool)

// ValidateWrite checks a write the way matter.js answers one
// (packages/protocol/src/action/server/AttributeWriteResponse.ts, then the
// attribute's ValueValidator), and returns the value normalised: nil for
// null, uint64 for an unsigned integer, enum or bitmap, int64 for a signed
// one, float64, bool, string or []byte. Struct and list values are
// returned as given, after their checks: a list's length against the
// constraint ("max 5") and each entry against the entry type and entry
// constraint; a struct's fields against their types and constraints.
//
// The statuses: a global attribute (GeneratedCommandList 0xFFF8 through
// ClusterRevision 0xFFFD) is UNSUPPORTED_WRITE, before the definition is
// consulted — the generated definitions do not list the globals, yet every
// cluster serves them read-only, as the dispatcher answers a write on the
// wire (endpoint/dispatcher.go, WriteAuthorized); an attribute the server
// does not serve is UNSUPPORTED_ATTRIBUTE; one that is not writable (access "R", or quality
// "F") UNSUPPORTED_WRITE; a value outside its type, its nullable range, its
// constraint, its enum's conformant values or its bitmap's defined bits
// CONSTRAINT_ERROR. A value of the wrong Go type is CONSTRAINT_ERROR as
// well — the convention every server in this module follows for a value
// the bridge decoded into a type the attribute does not hold.
func (i *Elements) ValidateWrite(attrID datatype.AttributeID, value any, peers Siblings) (any, error) {
	if attrID >= spec.AttrGeneratedCommandList && attrID <= spec.AttrClusterRevision {
		return nil, spec.Errorf(contract.StatusUnsupportedWrite, "%s: global attribute 0x%04X is read-only", i.def.Name, attrID)
	}
	a := i.def.Attribute(attrID)
	if a == nil || !i.Serves(attrID) {
		return nil, spec.Errorf(contract.StatusUnsupportedAttribute, "%s: attribute 0x%04X is not served", i.def.Name, attrID)
	}
	if !a.Writable() {
		return nil, spec.Errorf(contract.StatusUnsupportedWrite, "%s: attribute %s is read-only", i.def.Name, a.Name)
	}
	t, c := held(a.Type, a.Constraint, a.Relaxed)
	// A named scalar type is judged by its underlying kind, as CheckValue
	// and CheckWrite judge it (review II, R2-P6-api-1309).
	v, err := i.checkValue(a.Name, t, a.Quality.Nullable, c, specbase.Underlying(value), peers)
	if err != nil {
		return nil, err
	}
	if c.In != "" && v != nil && !i.inPeer(c.In, v, peers) {
		return nil, spec.Errorf(contract.StatusConstraintError, "%s: %s %v is not one of the values allowed by %q", i.def.Name, a.Name, v, a.Constraint.Text)
	}
	return v, nil
}

// inPeer evaluates an "in" constraint: v must be one of the entries of the
// peer attribute named by in. An unresolved peer is an empty set, which
// admits nothing — unlike an unresolved bound. Mirrors matter.js
// packages/node/src/behavior/state/validation/constraint.ts:157-168 (the
// "in" validator throws ConstraintError) and
// packages/model/src/aspects/Constraint.ts:164-170 (test: a non-array
// operand is a one-entry set, an undefined one an empty set, membership by
// identity) at effbe2151.
func (i *Elements) inPeer(in string, v any, peers Siblings) bool {
	if peers == nil {
		return false
	}
	a := i.def.AttributeByName(in)
	if a == nil {
		return false
	}
	set, ok := peers(a.ID)
	if !ok || set == nil {
		return false
	}
	want := specbase.Underlying(v)
	if !reflect.ValueOf(want).Comparable() {
		return false
	}
	rv := reflect.ValueOf(set)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return specbase.Underlying(set) == want
	}
	for n := range rv.Len() {
		if specbase.Underlying(entryValue(rv.Index(n).Interface())) == want {
			return true
		}
	}
	return false
}

// CheckValue holds a value of the attribute attrID to its type, its
// nullability and its constraint — the checks [Elements.ValidateWrite]
// makes after access — whether the attribute is served or not, and
// returns it normalised as ValidateWrite does. matter.js validates a
// behavior's state against the model on every commit, not only on a
// controller's write (packages/node/src/behavior/state/validation/
// ValueValidator.ts, constraint.ts); a server holds the values its host
// sets to the same checks, and — the device being the actor — a bitmap
// value to the conformance of the bits it sets ([Elements.ValidateWrite]
// does not). A refusal is a [spec.StatusError] with CONSTRAINT_ERROR,
// UNSUPPORTED_ATTRIBUTE for an attribute the cluster does not define.
func (i *Elements) CheckValue(attrID datatype.AttributeID, value any, peers Siblings) (any, error) {
	a := i.def.Attribute(attrID)
	if a == nil {
		return nil, spec.Errorf(contract.StatusUnsupportedAttribute, "%s: attribute 0x%04X is not defined", i.def.Name, attrID)
	}
	// The bits of a feature map are the feature selection itself, which a
	// bit's conformance is judged against (state/validation/ValueValidator.ts:228-232 at
	// effbe2151).
	scope := nameScope{peers: peers, bits: attrID != featureMapAttributeID}
	return i.checkValueIn(a.Name, a.Type, a.Quality.Nullable, a.Constraint, specbase.Underlying(value), peers, scope)
}

// featureMapAttributeID is the global FeatureMap attribute (0xFFFC).
const featureMapAttributeID = 0xFFFC

func (i *Elements) checkValue(name string, t spec.Type, nullable bool, c spec.Constraint, value any, peers Siblings) (any, error) {
	return i.checkValueIn(name, t, nullable, c, value, peers, nameScope{peers: peers})
}

// checkValueIn is checkValue with the scope a struct field's conformance
// resolves a name in that is not a sibling ([nameScope]).
func (i *Elements) checkValueIn(name string, t spec.Type, nullable bool, c spec.Constraint, value any, peers Siblings, scope nameScope) (any, error) {
	if value == nil {
		if nullable {
			return nil, nil
		}
		return nil, spec.Errorf(contract.StatusConstraintError, "%s: %s is not nullable", i.def.Name, name)
	}
	var (
		v   any
		why string
	)
	switch t.Kind {
	case spec.KindUint, spec.KindEnum, spec.KindBitmap:
		v, why = i.checkUnsigned(t, nullable, c, value, peers)
		if n, ok := asUint(value); ok && why != "" && t.Kind == spec.KindEnum && n <= spec.UintMax(t.Bits, nullable) && enumUndefined(t.Enum, n) {
			// Mirrors matter.js
			// packages/node/src/behavior/state/validation/ValueValidator.ts:162-185
			// at effbe2151 (createEnumValidator: UnknownEnumValueError, the
			// only check for a value the enum does not define).
			return nil, spec.Errorf(contract.StatusConstraintError, "%s: %s: Matter does not define the enum value %d for %s: %w", i.def.Name, name, n, t.Enum.Name, ErrUnknownEnumValue)
		}
		if n, ok := v.(uint64); ok && why == "" && scope.bits && t.Kind == spec.KindBitmap && t.Bitmap != nil {
			if err := i.checkBitConformance(name, t.Bitmap, n); err != nil {
				return nil, err
			}
		}
	case spec.KindInt:
		v, why = i.checkSigned(t, nullable, c, value, peers)
	case spec.KindFloat32, spec.KindFloat64:
		v, why = i.checkFloat(t, c, value, peers)
	case spec.KindBool:
		if _, ok := value.(bool); !ok {
			why = fmt.Sprintf("%v is not a bool", value)
		}
		v = value
	case spec.KindString, spec.KindBytes:
		v, why = i.checkLength(t, c, value, peers)
	case spec.KindList:
		if err := i.checkList(name, t, c, value, peers, scope); err != nil {
			return nil, err
		}
		return value, nil
	case spec.KindStruct:
		if err := i.checkStruct(name, t.Struct, value, scope); err != nil {
			return nil, err
		}
		return value, nil
	default:
		return value, nil
	}
	if why != "" {
		return nil, spec.Errorf(contract.StatusConstraintError, "%s: %s %s", i.def.Name, name, why)
	}
	return v, nil
}

// checkUnsigned checks an unsigned integer, enum or bitmap: its width,
// its enum's conformant values or its bitmap's defined bits, its
// constraint. It returns the value as a uint64, or why it is refused. An
// enum without members accepts every value of its width: its values are
// defined outside it (matter.js
// packages/node/src/behavior/state/validation/ValueValidator.ts:171-172 at
// effbe2151, definesValues).
func (i *Elements) checkUnsigned(t spec.Type, nullable bool, c spec.Constraint, value any, peers Siblings) (v any, why string) {
	limit := spec.UintMax(t.Bits, nullable)
	n, ok := asUint(value)
	switch {
	case !ok || n > limit:
		return nil, fmt.Sprintf("%v outside 0..%d", value, limit)
	case t.Kind == spec.KindEnum && t.Enum != nil && definesValues(t.Enum) && !i.EnumSupported(t.Enum, n):
		return nil, fmt.Sprintf("%d is not a supported %s value", n, t.Enum.Name)
	case t.Kind == spec.KindBitmap && nullable && n>>(specbase.BitWidth(t.Bits)-1) != 0:
		// A nullable bitmap reserves its most-significant bit for null
		// (Core § 7.19.1.2). Mirrors matter.js
		// packages/types/src/tlv/TlvNullable.ts:53-56 at effbe2151, which
		// wraps a nullable BitmapWrapper in withReservedMsb, and
		// packages/types/src/tlv/TlvNumber.ts:327-330 at effbe2151, whose
		// withReservedMsb bounds the value by half the base type's maximum.
		return nil, fmt.Sprintf("0x%X sets the most-significant bit a nullable bitmap reserves", n)
	case t.Kind == spec.KindBitmap && t.Bitmap != nil && n&^t.Bitmap.Defined() != 0:
		return nil, fmt.Sprintf("0x%X sets reserved %s bits", n, t.Bitmap.Name)
	case !i.satisfiesInt(c, new(big.Int).SetUint64(n), peers):
		return nil, fmt.Sprintf("%d violates %q", n, c.Text)
	}
	return n, ""
}

// definesValues reports whether the enum e has a member: a value or a
// range.
func definesValues(e *spec.Enum) bool { return len(e.Values) > 0 || len(e.Ranges) > 0 }

// enumUndefined reports whether v is a value the enum e, which has
// members, does not define: no member's id and in no range member.
func enumUndefined(e *spec.Enum, v uint64) bool {
	if e == nil || !definesValues(e) {
		return false
	}
	for vi := range e.Values {
		if e.Values[vi].Value == v {
			return false
		}
	}
	for ri := range e.Ranges {
		if e.Ranges[ri].Contains(v) {
			return false
		}
	}
	return true
}

// checkBitConformance refuses a value that sets a bit, or any bit of a
// multi-bit member, whose conformance the instance's features disallow:
// each member's conformance compiled with no record around it, judged
// only where it refuses outright — a nonconformant or disallowed node, or
// a value that is undefined. A conformance naming something only a record
// decides (an attribute, an unknown name) or one the compiler cannot
// decide leaves the bit unjudged, and a clear bit is never judged: a bit's
// conformance says whether it may be set, never that it must be. The
// refusal is CONSTRAINT_ERROR ([ErrConformance]), matter.js's
// ConformanceError. Mirrors matter.js
// packages/node/src/behavior/state/validation/ValueValidator.ts:199-304
// (createBitmapValidator, the per-member conformance from
// astToFunction(field, supervisor, { refusalOnly: true })) and
// conformance-compiler.ts:73-184 (refusalOnly) at effbe2151.
func (i *Elements) checkBitConformance(name string, b *spec.Bitmap, n uint64) error {
	c := &confCompiler{inst: i}
	for mi := range b.Members {
		m := &b.Members[mi]
		if n&m.Mask() == 0 || m.Conformance.Op == "" {
			continue
		}
		c.unreadable = false
		node := c.compile(m.Conformance)
		if c.unreadable {
			// A conformance the compiler cannot read is one matter.js
			// cannot enforce; it leaves the bit unjudged rather than
			// refuse to supervise the cluster (state/validation/ValueValidator.ts:235-243).
			continue
		}
		refused := false
		switch node.code {
		case codeNonconformant, codeDisallowed:
			refused = true
		case codeValue:
			refused = !node.value.defined
		default:
		}
		if refused {
			return spec.Errorf(contract.StatusConstraintError, "%s: %s.%s: conformance %q: Matter does not allow you to set this value: %w",
				i.def.Name, name, m.Name, m.Conformance.Text, ErrConformance)
		}
	}
	return nil
}

// checkSigned checks a signed integer against its width and constraint.
func (i *Elements) checkSigned(t spec.Type, nullable bool, c spec.Constraint, value any, peers Siblings) (v any, why string) {
	lo, hi := spec.IntRange(t.Bits, nullable)
	n, ok := asInt(value)
	switch {
	case !ok || n < lo || n > hi:
		return nil, fmt.Sprintf("%v outside %d..%d", value, lo, hi)
	case !i.satisfiesInt(c, big.NewInt(n), peers):
		return nil, fmt.Sprintf("%d violates %q", n, c.Text)
	}
	return n, ""
}

// checkFloat checks a float against its precision and constraint.
func (i *Elements) checkFloat(t spec.Type, c spec.Constraint, value any, peers Siblings) (v any, why string) {
	f, ok := asFloat(value)
	switch {
	case !ok || math.IsNaN(f) || (t.Kind == spec.KindFloat32 && math.Abs(f) > math.MaxFloat32 && !math.IsInf(f, 0)):
		return nil, fmt.Sprintf("%v is not a %s", value, t.Name)
	case !i.satisfies(c, f, peers):
		return nil, fmt.Sprintf("%v violates %q", f, c.Text)
	}
	return f, ""
}

// checkLength checks a string or an octet string and its length
// constraint.
func (i *Elements) checkLength(t spec.Type, c spec.Constraint, value any, peers Siblings) (v any, why string) {
	var n int
	switch x := value.(type) {
	case string:
		n = spec.StringLength(x)
	case []byte:
		n = len(x)
	}
	if (t.Kind == spec.KindString) != isString(value) || (t.Kind == spec.KindBytes) != isBytes(value) {
		return nil, fmt.Sprintf("%v is not a %s", value, t.Name)
	}
	if !i.satisfies(c, float64(n), peers) {
		return nil, fmt.Sprintf("length %d bytes violates %q", n, c.Text)
	}
	// After the length in bytes, a string's codepoints against cpMax: the
	// second unit stays the codepoint. Mirrors matter.js
	// packages/node/src/behavior/state/validation/constraint.ts:217-235
	// at effbe2151 ([...value].length > cpMax is a ConstraintError;
	// W3-clugen-02).
	if s, ok := value.(string); ok && c.CpMax > 0 {
		if cp := utf8.RuneCountInString(s); cp > c.CpMax {
			return nil, fmt.Sprintf("%d codepoints violate %q", cp, c.Text)
		}
	}
	return value, ""
}

// checkList checks a list value: a Go slice or array whose length meets
// the constraint, and whose entries meet the entry type and the entry
// constraint ("max 16[2]", "all[min 1]") — the list checks of matter.js's
// packages/node/src/behavior/state/validation/ValueValidator.ts and
// constraint.ts.
func (i *Elements) checkList(name string, t spec.Type, c spec.Constraint, value any, peers Siblings, scope nameScope) error {
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return spec.Errorf(contract.StatusConstraintError, "%s: %s %v is not a list", i.def.Name, name, value)
	}
	if !i.satisfies(c, float64(rv.Len()), peers) {
		// The list's own constraint, then its entries: each error to
		// scope.reject (matter.js
		// packages/node/src/behavior/state/validation/ValueValidator.ts:500-508,
		// the entries :481-493, at effbe2151).
		if err := scope.reject(spec.Errorf(contract.StatusConstraintError, "%s: %s length %d violates %q", i.def.Name, name, rv.Len(), c.Text)); err != nil {
			return err
		}
	}
	if t.Entry == nil {
		return nil
	}
	entry := t.Entry.Constraint
	if c.Entry != nil {
		entry = *c.Entry
	}
	// A relaxed entry ([spec.Field.Relaxed]) is held to its type's width: the
	// server judges its value, an enum's member among them.
	et, entry := held(t.Entry.Type, entry, t.Entry.Relaxed)
	for n := range rv.Len() {
		_, err := i.checkValueIn(fmt.Sprintf("%s[%d]", name, n), et, t.Entry.Quality.Nullable, entry, entryValue(rv.Index(n).Interface()), nil, scope)
		if err := scope.reject(err); err != nil {
			return err
		}
	}
	return nil
}

// checkStruct checks a struct value, a generated struct: each field the
// definition states against its type, nullability and constraint. The Go
// field of a definition field is named as script/clustergen names it
// (exportName in script/clustergen/names.go, assigned to fieldInfo.goName
// in script/clustergen/gen.go); an optional field is a pointer, nil when
// absent (gen.go writePayload); a nullable one a [spec.Nullable]
// (fieldInfo.goType). A field constraint naming a sibling is not resolved.
//
// With scope.conformance (the [Server]'s own paths, [nameScope]), each
// field is first judged against its conformance, with the struct as
// the record its names resolve in — a sibling field, else an attribute of
// the cluster, else scope's outer resolver — and the selected features and
// the cluster's revision ([Elements.checkFieldConformance]): a field the
// conformance requires and the value leaves out, one it does not allow and
// the value carries, an enum value it does not allow or the enum does not
// define, and a choice group with too few or too many fields are refused
// with CONSTRAINT_ERROR ([ErrConformance], [ErrEnumValueConformance],
// [ErrUnknownEnumValue]). Mirrors matter.js
// packages/node/src/behavior/state/validation/ValueValidator.ts:375-453
// (createStructValidator) over conformance.ts:20-58
// (createConformanceValidator) and conformance-compiler.ts:86-863
// (astToFunction) at effbe2151; each field's conformance, then its value
// ([Elements.checkFields]).
func (i *Elements) checkStruct(name string, s *spec.Struct, value any, scope nameScope) error {
	if d, ok := value.(DefinitionFormer); ok {
		value = d.DefinitionForm()
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return spec.Errorf(contract.StatusConstraintError, "%s: %s %v is not a struct", i.def.Name, name, value)
	}
	if s == nil {
		return nil
	}
	fieldValue := func(f *spec.Field) error {
		if scope.written && f.ID == specbase.FabricIndexFieldID {
			return nil
		}
		fv := definitionField(rv, f.Name)
		if !fv.IsValid() {
			return spec.Errorf(contract.StatusConstraintError, "%s: %s has no field %s", i.def.Name, name, f.Name)
		}
		if fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				return nil
			}
			fv = fv.Elem()
		}
		t, c := held(f.Type, f.Constraint, f.Relaxed)
		_, err := i.checkValueIn(name+"."+f.Name, t, f.Quality.Nullable, c, entryValue(fv.Interface()), nil, scope)
		return err
	}
	if scope.conformance {
		return i.checkFields(i.def.Name+": "+name, s, rv, scope, fieldValue)
	}
	for fi := range s.Fields {
		if err := scope.reject(fieldValue(&s.Fields[fi])); err != nil {
			return err
		}
	}
	return nil
}

// entryValue is a list entry or a struct field in the form the checks
// read: a [spec.Nullable] unwrapped (nil for null), a named scalar type turned
// into its underlying type.
func entryValue(v any) any {
	if x, isNull, ok := nullValue(v); ok {
		if isNull {
			return nil
		}
		v = x
	}
	return specbase.Underlying(v)
}

// goFieldName is the Go name script/clustergen gives a field named name,
// its exportName (script/clustergen/names.go): the first letter
// upper-cased, every character that is not a letter or a digit dropped and
// the next one upper-cased, a leading digit prefixed with "V".
func goFieldName(name string) string {
	var b strings.Builder
	upper := true
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if out == "" {
		return "X"
	}
	if unicode.IsDigit(rune(out[0])) {
		out = "V" + out
	}
	return out
}

func isString(v any) bool { _, ok := v.(string); return ok }

func isBytes(v any) bool { _, ok := v.([]byte); return ok }

// satisfies evaluates a constraint against a number — a value, or the
// length of a string, octet string or list. A constraint with parts holds
// when one part does; a bound the runtime cannot evaluate holds.
func (i *Elements) satisfies(c spec.Constraint, v float64, peers Siblings) bool {
	if len(c.Parts) > 0 {
		for _, p := range c.Parts {
			if i.satisfies(p, v, peers) {
				return true
			}
		}
		return false
	}
	if b, ok := i.bound(c.Value, peers); ok && v != b {
		return false
	}
	if b, ok := i.bound(c.Min, peers); ok && v < b {
		return false
	}
	if b, ok := i.bound(c.Max, peers); ok && v > b {
		return false
	}
	return true
}

// satisfiesInt is [Elements.satisfies] for an integer value: the value and
// every bound are compared exactly, not as float64, so a 64-bit value
// beyond 2^53 is not admitted by a bound it exceeds within float64's
// spacing ("0 to 2^62" admitted 2^62 + 512, review II, R2-P6-par-1306). A
// bound the runtime cannot evaluate holds, as in satisfies.
func (i *Elements) satisfiesInt(c spec.Constraint, v *big.Int, peers Siblings) bool {
	if len(c.Parts) > 0 {
		for _, p := range c.Parts {
			if i.satisfiesInt(p, v, peers) {
				return true
			}
		}
		return false
	}
	var r *big.Rat
	cmp := func(b *spec.Bound) (int, bool) {
		if b == nil {
			return 0, false
		}
		if b.IsInt() && v.IsInt64() {
			switch n := v.Int64(); {
			case n < b.Int:
				return -1, true
			case n > b.Int:
				return 1, true
			}
			return 0, true
		}
		x, ok := i.boundExact(b, peers)
		if !ok {
			return 0, false
		}
		if r == nil {
			r = new(big.Rat).SetInt(v)
		}
		return r.Cmp(x), true
	}
	if d, ok := cmp(c.Value); ok && d != 0 {
		return false
	}
	if d, ok := cmp(c.Min); ok && d < 0 {
		return false
	}
	if d, ok := cmp(c.Max); ok && d > 0 {
		return false
	}
	return true
}

// boundExact is [Elements.bound] computed exactly ([Elements.evalBoundExact]).
func (i *Elements) boundExact(b *spec.Bound, peers Siblings) (*big.Rat, bool) {
	switch {
	case b == nil:
		return nil, false
	case b.Expr != "":
		return i.evalBoundExact(parseBoundExpr(b.Expr), peers)
	case b.Ref == "":
		return new(big.Rat).SetInt64(b.Int), true
	}
	v, ok := i.resolveName(b.Ref, peers)
	if !ok {
		return nil, false
	}
	return ratOf(v)
}

// ratOf is a numeric value as an exact rational: an integer of any width
// exactly, a float as the binary value it holds; NaN, an infinity and a
// value that is no number have none.
func ratOf(v any) (*big.Rat, bool) {
	v = specbase.Underlying(v)
	if n, ok := asInt(v); ok {
		return new(big.Rat).SetInt64(n), true
	}
	if n, ok := asUint(v); ok {
		return new(big.Rat).SetInt(new(big.Int).SetUint64(n)), true
	}
	if f, ok := asFloat(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return new(big.Rat).SetFloat64(f), true
	}
	return nil, false
}

func (i *Elements) bound(b *spec.Bound, peers Siblings) (float64, bool) {
	switch {
	case b == nil:
		return 0, false
	case b.Expr != "":
		// An expression the generator keeps as its tree — arithmetic,
		// maxOf / minOf, a dotted reference or a unit value it could not
		// restate in the type's units — is computed (bound_expr.go).
		return i.evalBound(parseBoundExpr(b.Expr), peers)
	case b.Ref == "":
		return float64(b.Int), true
	}
	v, ok := i.resolveName(b.Ref, peers)
	if !ok {
		return 0, false
	}
	return asFloat(v)
}

// resolveName is the value of the sibling attribute a reference names, or
// of a field of it.
func (i *Elements) resolveName(ref string, peers Siblings) (any, bool) {
	if peers == nil {
		return nil, false
	}
	// A qualified reference ("holdTimeLimits.holdTimeMin") names a sibling
	// attribute by its first segment and a field of its value by each
	// further one. Mirrors matter.js
	// packages/node/src/behavior/state/managed/NameResolver.ts:107-131 at
	// effbe2151 (resolveQualifiedName); an unresolved field admits every
	// value, as an unresolved bound does. Such a bound was never resolved.
	segments := strings.Split(ref, ".")
	a := i.def.AttributeByName(segments[0])
	if a == nil {
		return nil, false
	}
	v, ok := peers(a.ID)
	if !ok || v == nil {
		return nil, false
	}
	for _, field := range segments[1:] {
		if v, ok = structField(v, field); !ok || v == nil {
			return nil, false
		}
	}
	return v, true
}

// dottedReference is the qualified name a "." expression tree of
// references spells ("holdTimeLimits.holdTimeMin"), or "" for any other
// expression.
func dottedReference(expr string) string {
	var node struct {
		Type string          `json:"type"`
		Name string          `json:"name"`
		LHS  json.RawMessage `json:"lhs"`
		RHS  json.RawMessage `json:"rhs"`
	}
	if err := json.Unmarshal([]byte(expr), &node); err != nil {
		return ""
	}
	switch node.Type {
	case "reference":
		return node.Name
	case ".":
		lhs, rhs := dottedReference(string(node.LHS)), dottedReference(string(node.RHS))
		if lhs == "" || rhs == "" {
			return ""
		}
		return lhs + "." + rhs
	}
	return ""
}

// structField is the field of struct value v whose name is name, matched
// without regard to case (the model's camel case against the Go field),
// dereferenced; ok is false when v is no struct or has no such field.
func structField(v any, name string) (any, bool) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, false
	}
	f := rv.FieldByNameFunc(func(n string) bool { return strings.EqualFold(n, name) })
	if !f.IsValid() || !f.CanInterface() {
		return nil, false
	}
	for f.Kind() == reflect.Pointer {
		if f.IsNil() {
			return nil, true
		}
		f = f.Elem()
	}
	return f.Interface(), true
}

func asUint(v any) (uint64, bool) {
	switch x := idvalue.Plain(v).(type) {
	case uint8:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	case uint:
		return uint64(x), true
	case int, int8, int16, int32, int64:
		n, _ := asInt(x)
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	}
	return 0, false
}

func asInt(v any) (int64, bool) {
	switch x := idvalue.Plain(v).(type) {
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case uint8, uint16, uint32, uint64, uint:
		n, _ := asUint(x)
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	}
	return 0, false
}

func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	if n, ok := asInt(v); ok {
		return float64(n), true
	}
	if n, ok := asUint(v); ok {
		return float64(n), true
	}
	return 0, false
}

// LocalRead is srv's read with no request behind it — a local actor's,
// which sees every fabric's entries whole: the read a sibling attribute,
// a constraint or a conformance resolves against.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func LocalRead(srv contract.ClusterServer) Siblings {
	return func(attrID datatype.AttributeID) (any, bool) {
		return srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	}
}
