// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/valuejson"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"
)

// The JSON value route: a value of the image, a report, an event or a
// command response ([Value]) rendered as JSON, and a JSON value encoded
// for a write or an invoke ([Encodable]), typed by the cluster
// definitions the module generates from the matter.js model
// (cluster/spec, linked in by this package for every cluster of the
// snapshot). A host speaks JSON to its own clients without reading a TLV
// element.
//
// The forms are those of matterjs-server's WebSocket API
// (docs/websockets_api.md of github.com/matter-js/matterjs-server at
// a7922e85, the examples under testdata/compat): a struct is an object
// keyed by the field id in decimal ([TagBased], the attribute form) or by
// the camelCase field name ([NameBased], the form of a command's fields
// and an event's data); bytes are standard base64; integers, enums and
// bitmaps are JSON numbers, 64-bit ones in full as plain decimals; a list
// is an array; null is a nullable value's null. matter.js itself hands
// values to JavaScript as objects; its toJson
// (packages/general/src/storage/StringifyTools.ts:35-60) is a storage form.
type (
	// Value is a decoded TLV value as the role hands it out: an
	// attribute's value in the image and in a report
	// ([AttributeData].Value, [Cluster.Value]), an event's data
	// ([EventData]), a command response's fields ([Result].Fields). Render
	// it with [DecodeJSON], or decode it with a generated <cluster>def
	// package's StateFrom.
	Value = spec.Node
	// Encodable is a value a write sends, or the fields of a
	// [CustomRequest]: a generated struct, a scalar spec.Value, a null
	// spec.NullOf, or what [EncodeJSON] returns.
	Encodable = spec.Encodable
	// RequestPayload is what an invoke sends ([Node.Invoke]): a request
	// that names its cluster and command — a generated <Command>Request,
	// or a [CustomRequest].
	RequestPayload = spec.RequestPayload
	// CustomRequest is a request the generated packages do not carry: the
	// cluster, the command and the fields, for example what [EncodeJSON]
	// returns for a [CommandField].
	CustomRequest = spec.CustomRequest
)

// Form is how [DecodeJSON] keys a struct.
type Form uint8

// The forms of a struct.
const (
	// TagBased keys a struct by its field ids in decimal ({"0": true}),
	// matterjs-server's form of an attribute value. A member the model
	// does not name is left out.
	TagBased Form = iota
	// NameBased keys a struct by its camelCase field names
	// ({"newPosition": 1}), matterjs-server's form of a command's fields
	// and an event's data. A member the model does not name is left out.
	NameBased
)

// ErrJSONValue is a JSON value that does not fit its type; the message
// says where and why.
var ErrJSONValue = errors.New("client: JSON value does not fit its type")

// Field is the type a JSON value is a value of: an attribute's, a
// command's fields, a command response's or an event's data, looked up in
// the generated cluster definitions. The zero Field, and a Field of an
// element no definition names, is untyped: a struct is keyed by its
// context tags, bytes are base64, a number keeps the TLV's signedness.
type Field struct {
	f *spec.Field
	// request marks a request command's fields, whose missing mandatory
	// members EncodeJSON fills with their fallback.
	request bool
}

// AttributeField is the type of an attribute's value: a global attribute's
// (FeatureMap, ClusterRevision, the id lists) for any cluster, else that of
// version's definition of the cluster. A node's version is [Node.Version].
func AttributeField(version *schema.VersionProfile, cluster datatype.ClusterID, attribute datatype.AttributeID) Field {
	f, _ := specjson.AttributeField(spec.DefinitionsOf(version), cluster, attribute)
	return Field{f: f}
}

// CommandField is the type of a request command's fields: a struct of
// them.
func CommandField(version *schema.VersionProfile, cluster datatype.ClusterID, command datatype.CommandID) Field {
	req, _, _ := specjson.CommandFields(spec.DefinitionsOf(version), cluster, command)
	return Field{f: req, request: req != nil}
}

// ResponseField is the type of a response command's fields ([Result].Fields
// of its Command).
func ResponseField(version *schema.VersionProfile, cluster datatype.ClusterID, command datatype.CommandID) Field {
	f, _ := specjson.ResponseField(spec.DefinitionsOf(version), cluster, command)
	return Field{f: f}
}

// EventField is the type of an event's data: a struct of its fields.
func EventField(version *schema.VersionProfile, cluster datatype.ClusterID, event datatype.EventID) Field {
	f, _ := specjson.EventField(spec.DefinitionsOf(version), cluster, event)
	return Field{f: f}
}

// Typed reports whether f names a type of the model.
func (f Field) Typed() bool { return f.f != nil }

// EncodeJSON encodes the JSON value raw as a value of f for a write
// ([WriteRequest].Value) or the fields of an invoke. A struct takes its
// members by camelCase or model name (compared without regard to case) or
// by decimal field id; an unknown one is refused, and null for an optional
// member that is not nullable counts as left out. A mandatory member must
// be there, except in a command's fields ([CommandField]), where a
// mandatory member left out takes the specification's fallback as
// matter.js's MandatoryDefaultValue computes it
// (packages/model/src/logic/SelectDefaultValue.ts:78-137 at 2fc8945be): null
// when nullable, 0 for a number or bitmap, false, "", empty bytes, an empty
// list, a struct of its members' fallbacks; an enum has none and stays
// required — so {"level": 128, "transitionTime": 10} is a
// MoveToLevelWithOnOff with OptionsMask and OptionsOverride 0. Bytes are
// standard base64. An empty raw, or null, for a command's fields is the
// empty payload. An untyped f takes go-fabric's
// untyped form (spec.EncodeJSON with no field: an object is a struct keyed
// by context tags).
func EncodeJSON(f Field, raw json.RawMessage) (Encodable, error) {
	trimmed := bytes.TrimSpace(raw)
	if f.f != nil && f.f.Type.Kind == spec.KindStruct && f.f.Type.Struct != nil && (len(trimmed) == 0 || string(trimmed) == "null") && !f.f.Quality.Nullable {
		trimmed = []byte("{}")
	}
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: no value", ErrJSONValue)
	}
	if f.f == nil {
		n, err := spec.EncodeJSON(nil, trimmed)
		if err != nil {
			return nil, errors.Join(ErrJSONValue, err)
		}
		return interaction.Raw(n), nil
	}
	n, err := valuejson.Encode(f.f, trimmed, f.request)
	if err != nil {
		return nil, errors.Join(ErrJSONValue, err)
	}
	return interaction.Raw(n), nil
}

// ValueOf is e as the [Value] tree the role hands out — e's TLV read back —
// so a generated struct a typed call returns (the response
// camera.Provider.ProvideOffer returns, a response a host built) renders
// through [DecodeJSON] like a value off the wire, without an encoder of
// the host's own. A nil e is [ErrNoValue].
func ValueOf(e Encodable) (Value, error) {
	if e == nil {
		return Value{}, ErrNoValue
	}
	enc := tlv.NewEncoder()
	e.EncodeTLV(enc, tlv.AnonymousTag())
	raw, err := enc.Bytes()
	if err != nil {
		return Value{}, fmt.Errorf("client: encode value: %w", err)
	}
	v, err := spec.ReadElement(tlv.NewDecoder(raw))
	if err != nil {
		return Value{}, fmt.Errorf("client: read value: %w", err)
	}
	return v, nil
}

// DecodeJSON renders v, a value of f, as JSON in form: a struct keyed by
// field id ([TagBased]) or camelCase name ([NameBased]), the members the
// model does not name left out; bytes standard base64; numbers as JSON
// numbers (a 64-bit integer in full); a list an array; null for TLV null.
// A value whose shape does not match f, and any value of an untyped f, is
// rendered untyped: a struct as an object keyed by its context tags, bytes
// base64, lists arrays.
func DecodeJSON(f Field, v Value, form Form) (json.RawMessage, error) {
	return valuejson.Decode(f.f, v, form == NameBased)
}
