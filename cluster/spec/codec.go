// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
)

// The TLV codecs generated structs, command and event payloads are built
// from. A generated EncodeTLV is a straight sequence of Put* calls, a
// generated DecodeTLV one [DecodeFields] call over [Bind] specs, so all
// branching — and every rejection — lives here, written and tested once.
//
// They encode as matter.js's TlvOfModel does (packages/types/src/tlv/
// TlvOfModel.ts): struct fields in id order under context tags, integers
// at their smallest width, an optional field left out when absent, null as
// TLV null. Decoding rejects what TlvOfModel's schema rejects: a missing
// mandatory field or a field of the wrong TLV type is INVALID_COMMAND (the
// status the bridge answers a request its schema refuses), a number
// outside its type or its numeric constraint and a string, octet string or
// list outside its length constraint CONSTRAINT_ERROR (ValidationError's
// default code). A value from a peer is not held to those constraints
// ([Received]).

// Node is one decoded TLV element and, for a container, its children.
type Node struct {
	El       tlv.Element
	Children []Node
	// receipt is the message a peer sent the node in ([Received]); 0 for any
	// other node.
	receipt Receipt
}

// ErrUnbalanced is returned when a container is not closed before the
// stream ends.
var ErrUnbalanced = errors.New("spec: TLV container not closed")

// ErrArrayElementTag is returned for an array that holds an element with a
// tag: the elements of a TLV array are anonymous. Both references refuse
// such an array when they read it — matter.js packages/types/src/tlv/
// TlvArray.ts:84-85 at 2fc8945be ("Array element tags should be
// anonymous."), connectedhomeip src/lib/core/TLVReader.cpp:865-867 at
// 043d5633 (CHIP_ERROR_INVALID_TLV_TAG).
var ErrArrayElementTag = errors.New("spec: TLV array element with a tag")

// ReadContainer reads the members of the container open opened — open
// already consumed from dec — through its EndContainer. An array with a
// tagged element is refused with [ErrArrayElementTag] once the container
// has been read through, so the stream stands behind it either way. What a
// peer sent is read with [Receipt.ReadContainer].
func ReadContainer(dec *tlv.Decoder, open tlv.Element) (Node, error) {
	return Receipt(0).ReadContainer(dec, open)
}

// ReadContainer is [ReadContainer] for a value of the message r names: the
// node and every node below it are received ([Received]) as they are read,
// without a second copy of the tree.
func (r Receipt) ReadContainer(dec *tlv.Decoder, open tlv.Element) (Node, error) {
	n := Node{El: open, receipt: r}
	var refused error
	for {
		el, err := dec.Next()
		if err != nil {
			return n, fmt.Errorf("%w: %w", ErrUnbalanced, err)
		}
		if el.IsEndContainer {
			return n, refused
		}
		if open.Type == tlv.TypeArray && el.Tag.Kind != tlv.TagKindAnonymous && refused == nil {
			refused = ErrArrayElementTag
		}
		child := Node{El: el, receipt: r}
		if el.IsContainer {
			if child, err = r.ReadContainer(dec, el); err != nil {
				if !errors.Is(err, ErrArrayElementTag) {
					return n, err
				}
				refused = err
			}
		}
		n.Children = append(n.Children, child)
	}
}

// ReadElement reads one complete element from dec. What a peer sent is read
// with [Receipt.ReadElement].
func ReadElement(dec *tlv.Decoder) (Node, error) {
	return Receipt(0).ReadElement(dec)
}

// ReadElement is [ReadElement] for a value of the message r names, marked as
// [Receipt.ReadContainer] marks it.
func (r Receipt) ReadElement(dec *tlv.Decoder) (Node, error) {
	el, err := dec.Next()
	if err != nil {
		return Node{}, err
	}
	if el.IsEndContainer {
		return Node{}, ErrUnbalanced
	}
	if !el.IsContainer {
		return Node{El: el, receipt: r}, nil
	}
	return r.ReadContainer(dec, el)
}

// ErrWrongType is the class of a [FieldError] for a value of another TLV
// type than its field's — a string where a number belongs, a signed
// integer for an unsigned field, an element that is not a structure where
// a structure belongs, a TLV list where an array belongs. A write path
// tells it apart from a value of the right type that fails its constraint
// with errors.Is: matter.js throws UnexpectedDataError for it, not a
// status error (TlvNumber.ts:124-131, TlvObject.ts:205-207 at 2fc8945be).
var ErrWrongType = errors.New("spec: value of another type than its field's")

// FieldError rejects a payload with an IM status. The payload's container
// has been read completely when one is returned, so it also reports
// [im.FieldsContainerConsumed].
type FieldError struct {
	Status contract.Status
	Msg    string
	// class is the error's class for errors.Is ([ErrWrongType]); nil for
	// any other refusal.
	class error
}

// Error implements error.
func (e *FieldError) Error() string { return e.Msg }

// Unwrap returns the error's class ([ErrWrongType]), nil for another
// refusal.
func (e *FieldError) Unwrap() error { return e.class }

// MatterStatusCode implements [im.StatusCodeError].
func (e *FieldError) MatterStatusCode() contract.Status { return e.Status }

// FieldsContainerConsumed implements [im.FieldsContainerConsumed].
func (*FieldError) FieldsContainerConsumed() bool { return true }

var _ im.FieldsContainerConsumed = (*FieldError)(nil)

func invalid(format string, args ...any) error {
	return &FieldError{Status: contract.StatusInvalidCommand, Msg: fmt.Sprintf(format, args...)}
}

// wrongType is [invalid] of class [ErrWrongType].
func wrongType(format string, args ...any) error {
	return &FieldError{Status: contract.StatusInvalidCommand, Msg: fmt.Sprintf(format, args...), class: ErrWrongType}
}

func outOfRange(format string, args ...any) error {
	return &FieldError{Status: contract.StatusConstraintError, Msg: fmt.Sprintf(format, args...)}
}

// Decoder decodes one value from a node.
type Decoder[T any] func(Node) (T, error)

// Unsigned is the set of unsigned integer types, named ones included.
type Unsigned interface {
	~uint8 | ~uint16 | ~uint32 | ~uint64
}

// Signed is the set of signed integer types, named ones included.
type Signed interface {
	~int8 | ~int16 | ~int32 | ~int64
}

// DecodeUint decodes an unsigned integer of bits, enum or bitmap included.
func DecodeUint[T Unsigned](bits int) Decoder[T] {
	return DecodeUintIn[T](bits, 0, UintMax(bits, false))
}

// DecodeUintIn decodes an unsigned integer of bits bounded by a numeric
// constraint; a received value ([Received]) is bounded by its width only.
func DecodeUintIn[T Unsigned](bits int, lo, hi uint64) Decoder[T] {
	return func(n Node) (T, error) {
		el, bounded := n.integer(false)
		lo, hi := lo, hi
		if !bounded {
			lo, hi = 0, math.MaxUint64
		}
		if el.Type < tlv.TypeUnsignedInt1 || el.Type > tlv.TypeUnsignedInt8 {
			return 0, wrongType("value is not an unsigned integer (type 0x%02X)", el.Type)
		}
		if el.Uint > UintMax(bits, false) || el.Uint < lo || el.Uint > hi {
			return 0, outOfRange("%d outside %d..%d", el.Uint, lo, min(hi, UintMax(bits, false)))
		}
		return T(el.Uint), nil
	}
}

// DecodeInt decodes a signed integer of bits.
func DecodeInt[T Signed](bits int) Decoder[T] {
	lo, hi := IntRange(bits, false)
	return DecodeIntIn[T](bits, lo, hi)
}

// DecodeIntIn decodes a signed integer of bits bounded by a numeric
// constraint; a received value ([Received]) is bounded by its width only.
func DecodeIntIn[T Signed](bits int, lo, hi int64) Decoder[T] {
	tlo, thi := IntRange(bits, false)
	lo, hi = max(lo, tlo), min(hi, thi)
	return func(n Node) (T, error) {
		el, bounded := n.integer(true)
		lo, hi := lo, hi
		if !bounded {
			lo, hi = tlo, thi
		}
		if el.Type > tlv.TypeSignedInt8 {
			return 0, wrongType("value is not a signed integer (type 0x%02X)", el.Type)
		}
		if el.Int < lo || el.Int > hi {
			return 0, outOfRange("%d outside %d..%d", el.Int, lo, hi)
		}
		return T(el.Int), nil
	}
}

// DecodeBool decodes a boolean.
func DecodeBool(n Node) (bool, error) {
	if n.El.Type != tlv.TypeBoolFalse && n.El.Type != tlv.TypeBoolTrue {
		return false, wrongType("value is not a boolean (type 0x%02X)", n.El.Type)
	}
	return n.El.Bool, nil
}

// DecodeFloat32 decodes a single-precision float; a double that fits is
// accepted.
func DecodeFloat32(n Node) (float32, error) {
	f, err := DecodeFloat64(n)
	if err != nil {
		return 0, err
	}
	if math.Abs(f) > math.MaxFloat32 && !math.IsInf(f, 0) {
		return 0, outOfRange("%v outside single precision", f)
	}
	return float32(f), nil
}

// DecodeFloat64 decodes a double-precision float. A NaN is decoded as it
// arrives — matter.js's TlvNumber has no NaN check either — and refused where a
// value is held to its type (specserver.Elements.CheckValue); a request field is
// held to it by the request gate, which refuses it only for a command stating a
// [RequestCheck.Refusal] (specserver.CheckRequest).
func DecodeFloat64(n Node) (float64, error) {
	if n.El.Type != tlv.TypeFloat4 && n.El.Type != tlv.TypeFloat8 {
		return 0, wrongType("value is not a float (type 0x%02X)", n.El.Type)
	}
	return n.El.Float, nil
}

// DecodeString decodes a UTF-8 string.
func DecodeString(n Node) (string, error) { return DecodeStringIn(0, math.MaxInt)(n) }

// DecodeStringIn decodes a UTF-8 string whose length in UTF-8 bytes
// ([StringLength]) lies in lo..hi, as matter.js's TlvString bounds it
// (packages/types/src/tlv/TlvString.ts:92-100 at 2fc8945be, #4995). A received
// string ([Received]) may have any length; only one cut at an IS1 is held to hi,
// by the check matter.js makes as it decodes.
func DecodeStringIn(lo, hi int) Decoder[string] {
	return func(n Node) (string, error) {
		if n.El.Type < tlv.TypeUTF8Str1 || n.El.Type > tlv.TypeUTF8Str8 {
			return "", wrongType("value is not a string (type 0x%02X)", n.El.Type)
		}
		if !utf8.ValidString(n.El.String) {
			return "", invalid("string is not valid UTF-8")
		}
		// A string the decoder cut at an IS1 is bounded by the length it
		// arrived with first, in bytes, as matter.js TlvString.ts:69-77 at
		// 2fc8945be checks `byteLengthOf(value) > maxLength` before it slices.
		if int64(n.El.RawLength) > int64(hi) {
			return "", outOfRange("string length %d bytes before its IS1 exceeds %d", n.El.RawLength, hi)
		}
		if l := StringLength(n.El.String); n.receipt == 0 && (l < lo || l > hi) {
			return "", outOfRange("string length %d bytes outside %d..%d", l, lo, hi)
		}
		return n.El.String, nil
	}
}

// DecodeBytes decodes an octet string.
func DecodeBytes(n Node) ([]byte, error) { return DecodeBytesIn(0, math.MaxInt)(n) }

// DecodeBytesIn decodes an octet string whose length lies in lo..hi; a received
// one ([Received]) may have any.
func DecodeBytesIn(lo, hi int) Decoder[[]byte] {
	return func(n Node) ([]byte, error) {
		if n.El.Type < tlv.TypeOctetStr1 || n.El.Type > tlv.TypeOctetStr8 {
			return nil, wrongType("value is not an octet string (type 0x%02X)", n.El.Type)
		}
		if l := len(n.El.Octets); n.receipt == 0 && (l < lo || l > hi) {
			return nil, outOfRange("octet string length %d outside %d..%d", l, lo, hi)
		}
		return append([]byte(nil), n.El.Octets...), nil
	}
}

// DecodeStruct decodes a generated struct.
func DecodeStruct[T any, P interface {
	*T
	DecodeTLV(Node) error
}](n Node) (T, error) {
	var v T
	err := P(&v).DecodeTLV(n)
	return v, err
}

// DecodeList decodes a list.
func DecodeList[T any](entry Decoder[T]) Decoder[[]T] { return DecodeListIn(entry, 0, math.MaxInt) }

// DecodeListIn decodes a list whose entry count lies in lo..hi; a received one
// ([Received]) may have any.
func DecodeListIn[T any](entry Decoder[T], lo, hi int) Decoder[[]T] {
	return func(n Node) ([]T, error) {
		// A list is a TLV array: a TLV list (0x17) is another type, as
		// matter.js's TlvArray refuses every type but an array
		// (packages/types/src/tlv/TlvArray.ts:80-81 at 2fc8945be).
		if n.El.Type != tlv.TypeArray {
			return nil, wrongType("value is not a list (type 0x%02X)", n.El.Type)
		}
		if l := len(n.Children); n.receipt == 0 && (l < lo || l > hi) {
			return nil, outOfRange("list length %d outside %d..%d", l, lo, hi)
		}
		out := make([]T, 0, len(n.Children))
		for i, c := range n.Children {
			v, err := entry(c)
			if err != nil {
				return nil, fmt.Errorf("entry %d: %w", i, err)
			}
			out = append(out, v)
		}
		return out, nil
	}
}

// DecodeOptional decodes a field that may be absent: present, it is decoded
// into a new value.
func DecodeOptional[T any](d Decoder[T]) Decoder[*T] {
	return func(n Node) (*T, error) {
		v, err := d(n)
		if err != nil {
			return nil, err
		}
		return &v, nil
	}
}

// Nullable is a value that may be null: Null true is the null, Null false
// the Value. It is the one nullable form of the module — a field of a
// generated struct, a nullable attribute of a generated Patch, the null a
// controller writes. The zero value is not null — it is the zero T (a
// Nullable[uint16]{} encodes 0, not null), as the zero of a field that is
// not nullable; [NullOf] is the null and [ValueOf] a value.
type Nullable[T any] struct {
	Value T
	Null  bool
}

// EncodeTLV implements [Encodable], so a controller writes a null as
// spec.NullOf[uint16](): TLV null for the null, and a value as
// [encodeNullableValue] writes it — every value a generated struct's nullable
// field holds (a generated struct, a list of them or of scalars, an octet
// string, a scalar). A value no rule covers (a map, a struct without
// EncodeTLV) writes nothing, and a writer that takes one element
// ([EncodeWritten]) refuses it.
func (n Nullable[T]) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	if n.Null {
		enc.PutNull(tag)
		return
	}
	encodeNullableValue(enc, tag, reflect.ValueOf(any(n.Value)))
}

// encodeNullableValue writes v under tag and reports whether a rule covered it:
// its own EncodeTLV (a generated struct, a [Value], a [Nullable]); an
// octet string, named or not; a scalar — bool, an integer, an enum or
// bitmap of a generated package, a float, a string — at the smallest
// width that holds it, as [Value] writes it; a list as a TLV array of its
// elements, each by the same rules, a nil pointer or interface element as
// null; a pointer as what it points to, nil as null.
func encodeNullableValue(enc *tlv.Encoder, tag tlv.Tag, v reflect.Value) bool {
	if !v.IsValid() {
		return false
	}
	if v.CanInterface() {
		if e, ok := v.Interface().(Encodable); ok {
			if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
				enc.PutNull(tag)
				return true
			}
			e.EncodeTLV(enc, tag)
			return true
		}
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			enc.PutNull(tag)
			return true
		}
		return encodeNullableValue(enc, tag, v.Elem())
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			enc.PutOctets(tag, v.Bytes())
			return true
		}
		mark := enc.Mark()
		enc.StartArray(tag)
		for i := range v.Len() {
			if !encodeNullableValue(enc, tlv.AnonymousTag(), v.Index(i)) {
				_ = enc.Rewind(mark) // nothing of the list stays
				return false
			}
		}
		_ = enc.EndContainer()
		return true
	default:
		return valueenc.PutScalarKind(enc, tag, v.Interface())
	}
}

// EncodeWritten writes v under tag as the Data of an AttributeDataIB a
// write sends: exactly one TLV element, without the FabricIndex (field 254)
// of any structure in it, nested ones included and whatever the caller put
// there. The field is no part of a write (Core §7.13.6): the device sets it
// from the accessing fabric. The value's own EncodeTLV keeps it, for a
// report, an event, a command and a write inside the node.
//
// Mirrors matter.js, whose struct encoder leaves the field out by its id for
// every written attribute (forWriteInteraction,
// packages/types/src/tlv/TlvObject.ts:123-127, which encodeAsChunkedArray,
// packages/protocol/src/action/request/Write.ts:181, and encodeTlv, :199, are
// given at 2fc8945be).
//
// A value whose EncodeTLV writes no element, or more than one, is
// [im.ErrUnencodableValue] and nothing is written, so a write never sends
// an AttributeDataIB without its value. So is a [List] with such an entry, which
// the error names, and a character string that holds U+001F (IS1), which the
// device would end there, or that was read cut at one. matter.js refuses that
// character, its INFORMATION_SEPARATOR_1, in the schema's validate
// (packages/types/src/tlv/TlvString.ts:88-91 at 2fc8945be), which its command
// builder and its legacy attribute client run; its Write() request builder
// encodes without validating (BD-Matter-ClientWriteRefusesIS1).
func EncodeWritten(enc *tlv.Encoder, tag tlv.Tag, v Encodable) error {
	n, err := onlyElement(v)
	if err != nil {
		return fmt.Errorf("%w: %T: %w", im.ErrUnencodableValue, v, err)
	}
	withoutFabricIndex(n, func(tlv.Element) bool { return true }).EncodeTLV(enc, tag)
	return nil
}

// CheckRequest is [im.ErrUnencodableValue] when the fields of req are not one
// element, or hold a character string with U+001F (IS1) or one that was read cut
// at one, which the peer would end there. A client and a group sender run it
// before they send the command. Mirrors matter.js's command builder, which
// validates the fields it is given unless skipValidation is set
// (packages/protocol/src/action/request/Invoke.ts:241-243,
// packages/types/src/tlv/TlvString.ts:88-91 at 2fc8945be,
// INFORMATION_SEPARATOR_1). matter.js holds the fields to their bounds, lengths
// and mandatory members there too; this check does not, so a request that breaks
// one of these goes out and the device refuses it
// (notes/parity/matter_behaviour_findings.md, F-2fc8945be-7).
func CheckRequest(req RequestPayload) error {
	var fields Encodable = req
	if c, ok := req.(CustomRequest); ok {
		if c.Fields == nil {
			return nil
		}
		fields = c.Fields
	}
	if _, err := onlyElement(fields); err != nil {
		cluster, command := req.RequestCommand()
		return fmt.Errorf("%w: fields of command 0x%04X/0x%02X: %w", im.ErrUnencodableValue, uint32(cluster), uint32(command), err)
	}
	return nil
}

// onlyElement is the one element v writes, for a write or a command: no string in it is cut
// ([wholeStrings]), and every entry of a [List] is one element too.
func onlyElement(v Encodable) (Node, error) {
	if n, ok := v.(Node); ok {
		// Its encoding no longer tells that a string was cut.
		if err := wholeStrings(n); err != nil {
			return Node{}, err
		}
	}
	if err := checkEntries(v); err != nil {
		return Node{}, err
	}
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		return Node{}, err
	}
	if len(b) == 0 {
		return Node{}, errors.New("spec: no element")
	}
	dec := tlv.NewDecoder(b)
	n, err := ReadElement(dec)
	if err != nil {
		return Node{}, err
	}
	if _, next := dec.Next(); next == nil {
		return Node{}, errors.New("spec: more than one element")
	}
	return n, wholeStrings(n)
}

// wholeStrings is an error when the decoder cut a character string of n at its
// first IS1.
func wholeStrings(n Node) error {
	if n.El.RawLength != 0 {
		return errors.New("spec: a character string holds U+001F (IS1), which ends it")
	}
	for _, c := range n.Children {
		if err := wholeStrings(c); err != nil {
			return err
		}
	}
	return nil
}

// checkEntries is the error of the first entry of v that does not write one
// element, when v is a [List] or a [Nullable] of one.
func checkEntries(v any) error {
	if n, ok := v.(nullable); ok {
		held, null := n.nullValue()
		if null {
			return nil
		}
		return checkEntries(held)
	}
	if l, ok := v.(interface{ checkEntries() error }); ok {
		return l.checkEntries()
	}
	return nil
}

// DropWrittenFabricIndex is n, a value a client wrote to an attribute, without
// the FabricIndex (field 254) of any structure in it: the receiving side of
// [EncodeWritten]. The field is the server's to set (Core §7.19.1.9) and a client
// may give any, so the value goes on without one, which decodes to index 0, no
// fabric ([BindFabricIndex]), until the dispatcher sets the accessing fabric in
// the entries of a fabric-scoped attribute. A field of another type than an
// unsigned integer stays, and the decoder refuses it.
func DropWrittenFabricIndex(n Node) Node {
	return withoutFabricIndex(n, func(el tlv.Element) bool {
		return el.Type >= tlv.TypeUnsignedInt1 && el.Type <= tlv.TypeUnsignedInt8
	})
}

// withoutFabricIndex is n without the field 254 of any structure in it that
// drop takes.
func withoutFabricIndex(n Node, drop func(tlv.Element) bool) Node {
	if !n.El.IsContainer {
		return n
	}
	kids := make([]Node, 0, len(n.Children))
	for _, c := range n.Children {
		if n.El.Type == tlv.TypeStructure && c.El.Tag == tlv.ContextTag(specbase.FabricIndexFieldID) && drop(c.El) {
			continue
		}
		kids = append(kids, withoutFabricIndex(c, drop))
	}
	n.Children = kids
	return n
}

// nullable is a [Nullable] of any T, for the struct and list checks.
type nullable interface{ nullValue() (any, bool) }

// nullValue returns the value, and whether it is null.
func (n Nullable[T]) nullValue() (any, bool) { return n.Value, n.Null }

// NullOf returns a null T.
func NullOf[T any]() Nullable[T] { return Nullable[T]{Null: true} }

// ValueOf returns a non-null T.
func ValueOf[T any](v T) Nullable[T] { return Nullable[T]{Value: v} }

// NullableOf returns the Nullable of a value held behind a pointer, as a
// generated State holds a nullable attribute: the null for nil, the value
// p points to otherwise — so a State's field sets a Patch's,
// new(spec.NullableOf(state.Field)).
func NullableOf[T any](p *T) Nullable[T] {
	if p == nil {
		return NullOf[T]()
	}
	return ValueOf(*p)
}

// DecodeNullable decodes a nullable value: TLV null, or what d decodes.
func DecodeNullable[T any](d Decoder[T]) Decoder[Nullable[T]] {
	return func(n Node) (Nullable[T], error) {
		if n.El.Type == tlv.TypeNull {
			return NullOf[T](), nil
		}
		v, err := d(n)
		if err != nil {
			return Nullable[T]{}, err
		}
		return ValueOf(v), nil
	}
}

// FieldSpec is one field of a struct, command or event payload, bound to
// the destination it decodes into.
type FieldSpec struct {
	ID        uint32
	Name      string
	Mandatory bool
	decode    func(Node) error
}

// Bind binds a field to its destination and decoder.
func Bind[T any](id uint32, name string, mandatory bool, dst *T, d Decoder[T]) FieldSpec {
	return FieldSpec{ID: id, Name: name, Mandatory: mandatory, decode: func(n Node) error {
		v, err := d(n)
		if err != nil {
			return err
		}
		*dst = v
		return nil
	}}
}

// BindFabricIndex is the field spec of a fabric-scoped struct's FabricIndex
// (field 254). The field is no part of a write (Core §7.13.6), so a struct
// decodes without it, to index 0: no fabric, never one of the fabrics
// (Core §7.5.2). dst is set to 0 before the struct is decoded, so an index it
// held does not stay. A field that is there is an unsigned integer from
// 1 to 254, in a received struct ([Received]) any of 8 bits. Whoever takes the
// value sets the fabric it belongs to, or refuses it: the device stamps a written
// entry with the accessing fabric.
func BindFabricIndex(dst *datatype.FabricIndex) FieldSpec {
	*dst = 0
	return Bind(specbase.FabricIndexFieldID, "FabricIndex", false, dst, DecodeUintIn[datatype.FabricIndex](8, 1, 254))
}

// RequireFabricIndex refuses an entry of a fabric-scoped list that leaves out
// its FabricIndex (field 254) or gives one no fabric has, which is any but 1 to
// 254. It is for a list that was reported or stored: there every entry says its
// fabric, and one that does not belongs to none the reader could name, while
// [BindFabricIndex] decodes it to index 0 as an entry of a write, and a received
// entry ([Received]) to whatever index the peer gave. A field that occurs twice
// has to hold in both places.
func RequireFabricIndex(entry Node) error {
	found := false
	for _, c := range entry.Children {
		if c.El.Tag != tlv.ContextTag(specbase.FabricIndexFieldID) {
			continue
		}
		el, _ := c.integer(false)
		if _, err := DecodeUintIn[datatype.FabricIndex](8, 1, 254)(Node{El: el}); err != nil {
			return fmt.Errorf("fabric-scoped entry: field FabricIndex: %w", err)
		}
		found = true
	}
	if found {
		return nil
	}
	return invalid("fabric-scoped entry: field FabricIndex missing")
}

// DecodeFields decodes a structure node into fields: each context-tagged
// member whose tag is a field id, members it does not know skipped, and a
// mandatory field that is absent rejected. A field whose tag occurs twice
// is decoded twice and the last one wins, as matter.js's TlvObject decodes
// it (a repeat throws only with preserveDataOrdering,
// packages/types/src/tlv/TlvObject.ts:229-232 at 2fc8945be).
func DecodeFields(n Node, what string, fields ...FieldSpec) error {
	if n.El.Type != tlv.TypeStructure {
		return wrongType("%s: payload is not a structure (type 0x%02X)", what, n.El.Type)
	}
	seen := make([]bool, len(fields))
	for _, c := range n.Children {
		if c.El.Tag.Kind != tlv.TagKindContext {
			continue
		}
		for i := range fields {
			if fields[i].ID != c.El.Tag.Number {
				continue
			}
			if err := fields[i].decode(c); err != nil {
				return wrapField(what, fields[i].Name, err)
			}
			seen[i] = true
		}
	}
	for i, f := range fields {
		if f.Mandatory && !seen[i] {
			return invalid("%s: mandatory field %s missing", what, f.Name)
		}
	}
	return nil
}

func wrapField(what, field string, err error) error {
	var fe *FieldError
	if errors.As(err, &fe) {
		return &FieldError{Status: fe.Status, Msg: fmt.Sprintf("%s.%s: %s", what, field, fe.Msg), class: fe.class}
	}
	return fmt.Errorf("%s.%s: %w", what, field, err)
}

// Encodable is a value that writes itself as TLV: every generated struct,
// command payload and event payload. The bridge's value and response
// writers encode one through it.
type Encodable interface {
	EncodeTLV(enc *tlv.Encoder, tag tlv.Tag)
}

// ResponsePayload is a generated response command payload; it names the
// response command it answers with, so the invoke response carries the
// response's command id rather than the request's.
type ResponsePayload interface {
	Encodable
	ResponseCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID)
}

// RequestPayload is a request command payload that names its command: a
// generated <Command>Request, or a [CustomRequest]. A client invoke takes
// the payload alone and derives the command path's cluster and command
// from it, so a payload cannot travel under another command's path; the
// endpoint stays outside the payload.
type RequestPayload interface {
	Encodable
	RequestCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID)
}

// CustomRequest is a request payload the generated packages do not carry:
// a command of a cluster the snapshot does not model, or fields composed
// at run time (a command line that takes the command by name and its
// fields as JSON). It names its cluster and command beside the fields, so
// it is one value as a generated request is. Nil Fields is the empty
// structure.
type CustomRequest struct {
	Cluster datatype.ClusterID
	Command datatype.CommandID
	Fields  Encodable
}

// RequestCommand implements [RequestPayload].
func (r CustomRequest) RequestCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID) {
	return r.Cluster, r.Command
}

// EncodeTLV implements [Encodable]: the fields, or the empty structure.
func (r CustomRequest) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	if r.Fields == nil {
		enc.StartStruct(tag)
		_ = enc.EndContainer()
		return
	}
	r.Fields.EncodeTLV(enc, tag)
}

// List is a list of generated values that encodes as a TLV array — what a
// server returns for a list attribute of structs.
type List[T Encodable] []T

// EncodeTLV implements [Encodable].
func (l List[T]) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartArray(tag)
	for _, v := range l {
		v.EncodeTLV(enc, tlv.AnonymousTag())
	}
	_ = enc.EndContainer()
}

// checkEntries is the error of the first entry that does not write one element,
// which the list's encoding would leave out or take for two.
func (l List[T]) checkEntries() error {
	for i, v := range l {
		if _, err := onlyElement(v); err != nil {
			return fmt.Errorf("entry %d: %w", i, err)
		}
	}
	return nil
}

// Put encodes one value.
type Put[T any] func(*tlv.Encoder, tlv.Tag, T)

// PutUint encodes an unsigned integer, enum or bitmap at its smallest
// width.
func PutUint[T Unsigned](enc *tlv.Encoder, tag tlv.Tag, v T) { enc.PutUint(tag, uint64(v)) }

// PutInt encodes a signed integer at its smallest width.
func PutInt[T Signed](enc *tlv.Encoder, tag tlv.Tag, v T) { enc.PutInt(tag, int64(v)) }

// PutBool encodes a boolean.
func PutBool(enc *tlv.Encoder, tag tlv.Tag, v bool) { enc.PutBool(tag, v) }

// PutFloat32 encodes a single-precision float.
func PutFloat32(enc *tlv.Encoder, tag tlv.Tag, v float32) { enc.PutFloat32(tag, v) }

// PutFloat64 encodes a double-precision float.
func PutFloat64(enc *tlv.Encoder, tag tlv.Tag, v float64) { enc.PutFloat64(tag, v) }

// PutString encodes a UTF-8 string.
func PutString(enc *tlv.Encoder, tag tlv.Tag, v string) { enc.PutUTF8(tag, v) }

// PutBytes encodes an octet string.
func PutBytes(enc *tlv.Encoder, tag tlv.Tag, v []byte) { enc.PutOctets(tag, v) }

// PutStruct encodes a generated struct.
func PutStruct[T Encodable](enc *tlv.Encoder, tag tlv.Tag, v T) { v.EncodeTLV(enc, tag) }

// PutList returns the encoder of a list whose entries put encodes.
func PutList[T any](put Put[T]) Put[[]T] {
	return func(enc *tlv.Encoder, tag tlv.Tag, v []T) {
		enc.StartArray(tag)
		for _, e := range v {
			put(enc, tlv.AnonymousTag(), e)
		}
		_ = enc.EndContainer()
	}
}

// PutNullable returns the encoder of a nullable value.
func PutNullable[T any](put Put[T]) Put[Nullable[T]] {
	return func(enc *tlv.Encoder, tag tlv.Tag, v Nullable[T]) {
		if v.Null {
			enc.PutNull(tag)
			return
		}
		put(enc, tag, v.Value)
	}
}

// PutOptional encodes v when present and leaves the field out when nil.
func PutOptional[T any](enc *tlv.Encoder, tag tlv.Tag, v *T, put Put[T]) {
	if v != nil {
		put(enc, tag, *v)
	}
}
