// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package specjson is the JSON form of a value of the generated cluster
// definitions (cluster/spec/<cluster>): a request or response command's
// payload, a struct, an event's data or an attribute's value, driven by
// the [spec.Field] the definition gives it — spec.CommandField,
// spec.AttributeField, spec.EventField — so that the snapshot's
// qualities, not the Go types, decide nullable and optional members:
//
//   - a struct is an object keyed by its camelCase property names
//     (spec.PropertyName); decoding takes the model name and a decimal
//     field id as well, compared without regard to case, and refuses a
//     member the model does not name;
//   - null is a nullable value's null: a spec.Nullable that is null
//     renders null, never {"Value":0,"Null":true};
//   - an optional member that is absent is left out, and on decode a
//     member left out is absent while null is null — an optional nullable
//     member (*spec.Nullable[T]) keeps the three states apart: nil, null,
//     a value;
//   - bytes are standard base64; integers, enums and bitmaps JSON numbers,
//     a 64-bit integer in full; a list an array.
//
// It is the form the node and the controller already render a value in
// (node.AttributeValue.JSON, controller/client's EncodeJSON and
// DecodeJSON with NameBased), so a host that speaks JSON to its clients
// meets one form on every surface. It follows matter.js's value objects:
// a nullable null decodes as null (packages/types/src/tlv/TlvNullable.ts:83
// at db91886c), an optional member absent on the wire is not set and one
// left undefined is not written (TlvObject.ts:208-239, :129-133), and
// JSON.stringify drops a member that is not set.
//
// The field of a value is looked up by its ids: [AttributeField],
// [CommandFields] (a request's and its response's), [ResponseField] and
// [EventField], each with an [*UnknownError] ([ErrUnknown]) that names
// the id a lookup missed. A cluster is known when its generated package
// is linked into the program; this package links none. An attribute's
// value decodes by its ids into the generated Go type of the attribute
// with [UnmarshalAttribute]. [Field] and [Encodable] name the
// cluster/spec types this API takes, so a host needs no import of
// cluster/spec to call it.
package specjson

import (
	"encoding/json"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/internal/valuejson"
	"thingfabric.dev/go-fabric/tlv"
)

// ErrValue is a JSON value that does not fit its field, or a value that
// does not encode as one; the message says where and why.
var ErrValue = errors.New("specjson: value does not fit its field")

// Decodable is a generated value that decodes itself from a node: the
// pointer to every generated struct, request and response payload.
type Decodable interface {
	DecodeTLV(n spec.Node) error
}

// Marshal renders v, a value of f, as JSON. f is the definition's field
// of the value: spec.CommandField of a request's or a response's command,
// spec.AttributeField of an attribute, spec.EventField of an event, or a
// struct's spec.Field. A nil f or v is [ErrValue].
func Marshal(f *spec.Field, v spec.Encodable) (json.RawMessage, error) {
	if f == nil || v == nil {
		return nil, fmt.Errorf("%w: no field or no value", ErrValue)
	}
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		return nil, errors.Join(ErrValue, err)
	}
	n, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		return nil, errors.Join(ErrValue, err)
	}
	return MarshalNode(f, n)
}

// Unmarshal decodes data, a JSON value of f, into v: the JSON is encoded
// as f's TLV value and v decodes that, so v's generated decoder holds its
// constraints as it does for a value off the wire. A mandatory member
// left out is refused (no fallback is filled in). A nil f or v is
// [ErrValue].
func Unmarshal(f *spec.Field, data []byte, v Decodable) error {
	if v == nil {
		return fmt.Errorf("%w: no value to decode into", ErrValue)
	}
	n, err := UnmarshalNode(f, data)
	if err != nil {
		return err
	}
	if err := v.DecodeTLV(n); err != nil {
		return errors.Join(ErrValue, err)
	}
	return nil
}

// MarshalNode renders n, a TLV value of f, as JSON — the form of
// [Marshal] for a value that has no generated type of its own (an
// attribute of a scalar or a list type, read as a spec.Node). A value
// whose shape does not match f is rendered untyped: a struct as an object
// keyed by its context tags.
func MarshalNode(f *spec.Field, n spec.Node) (json.RawMessage, error) {
	if f == nil {
		return nil, fmt.Errorf("%w: no field", ErrValue)
	}
	b, err := valuejson.Decode(f, n, true)
	if err != nil {
		return nil, errors.Join(ErrValue, err)
	}
	return b, nil
}

// UnmarshalNode encodes data, a JSON value of f in [Marshal]'s form, as
// f's TLV value with an anonymous tag — the form of [Unmarshal] for a
// value without a generated type; decode the node with the generated
// decoder (spec.DecodeNullable, spec.DecodeList, …) or hand it on: a
// spec.Node is a spec.Encodable.
func UnmarshalNode(f *spec.Field, data []byte) (spec.Node, error) {
	if f == nil {
		return spec.Node{}, fmt.Errorf("%w: no field", ErrValue)
	}
	n, err := valuejson.Encode(f, data, false)
	if err != nil {
		return spec.Node{}, errors.Join(ErrValue, err)
	}
	return n, nil
}
