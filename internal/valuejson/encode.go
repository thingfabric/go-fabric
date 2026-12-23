// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valuejson

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/schema"
)

// Encode encodes raw, a JSON value of f in the form [Decode] renders, into
// a node with an anonymous tag — the encode half of the codec: a struct
// takes its members by camelCase or model name (compared without regard to
// case) or by decimal field id, an unknown one is refused; bytes are
// standard base64; null is a nullable value's null, and null for an
// optional member that is not nullable counts as left out; a member left
// out is absent, so an optional nullable member reads null only when the
// JSON says null. With fill a mandatory member left out takes its fallback
// ([mandatoryFallback], a command's fields); without it, or without a
// fallback (an enum), the value is refused. A nil f is the untyped form
// (spec.EncodeJSON with no field).
func Encode(f *spec.Field, raw []byte, fill bool) (spec.Node, error) {
	if f == nil {
		return spec.EncodeJSON(nil, raw)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return spec.Node{}, err
	}
	b, err := Marshal(prepareJSON(f.Type, v, fill))
	if err != nil {
		return spec.Node{}, err
	}
	return spec.EncodeJSON(f, b)
}

// prepareJSON rewrites a decoded JSON value of the protocol's form into the
// form spec.EncodeJSON reads: base64 bytes get its "base64:" prefix, a
// null for an optional member that is not nullable is dropped, and with
// fill a mandatory member left out takes its fallback ([mandatoryFallback]).
func prepareJSON(t spec.Type, v any, fill bool) any {
	switch t.Kind {
	case spec.KindBytes:
		if s, ok := v.(string); ok {
			return "base64:" + s
		}
	case spec.KindStruct:
		m, ok := v.(map[string]any)
		if !ok || t.Struct == nil {
			return v
		}
		out := make(map[string]any, len(m))
		for k, val := range m {
			f := memberByKey(t.Struct, k)
			if f == nil {
				out[k] = val
				continue
			}
			if val == nil && !f.Quality.Nullable && f.Conformance.Op != schema.ConfMandatory {
				continue
			}
			out[k] = prepareJSON(f.Type, val, fill)
		}
		if fill {
			for i := range t.Struct.Fields {
				f := &t.Struct.Fields[i]
				if f.Conformance.Op != schema.ConfMandatory || hasMember(m, f) {
					continue
				}
				if fb, ok := mandatoryFallback(f); ok {
					out[strconv.FormatUint(uint64(f.ID), 10)] = fb
				}
			}
		}
		return out
	case spec.KindList:
		arr, ok := v.([]any)
		if !ok || t.Entry == nil {
			return v
		}
		out := make([]any, len(arr))
		for i, e := range arr {
			out[i] = prepareJSON(t.Entry.Type, e, fill)
		}
		return out
	default:
	}
	return v
}

// hasMember reports whether the JSON object m names member f by any key
// [memberByKey] accepts.
func hasMember(m map[string]any, f *spec.Field) bool {
	for k := range m {
		if strings.EqualFold(k, f.Name) || strconv.FormatUint(uint64(f.ID), 10) == k {
			return true
		}
	}
	return false
}

// mandatoryFallback is the value a mandatory member left out of a
// command's fields takes, in the form spec.EncodeJSON reads — matter.js
// MandatoryDefaultValue (SelectDefaultValue.ts:78-137 at effbe2151): the
// stated default when there is one, else null when nullable, 0 for a
// number or bitmap, false for a boolean, "" for a string, empty bytes, an
// empty list, a struct of its mandatory members' fallbacks. An enum has
// none (undefined there, ok false here): its fallback is
// manufacturer-specific.
func mandatoryFallback(f *spec.Field) (any, bool) {
	switch d := f.Default.(type) {
	case spec.NumberDefault:
		return float64(d), true
	case spec.BoolDefault:
		return bool(d), true
	case spec.StringDefault:
		return string(d), true
	case spec.NullDefault:
		return nil, true
	}
	if f.Quality.Nullable {
		return nil, true
	}
	switch f.Type.Kind {
	case spec.KindUint, spec.KindInt, spec.KindFloat32, spec.KindFloat64, spec.KindBitmap:
		return 0, true
	case spec.KindBool:
		return false, true
	case spec.KindString:
		return "", true
	case spec.KindBytes:
		return "hex:", true
	case spec.KindList:
		return []any{}, true
	case spec.KindStruct:
		if f.Type.Struct == nil {
			return nil, false
		}
		out := map[string]any{}
		for i := range f.Type.Struct.Fields {
			m := &f.Type.Struct.Fields[i]
			if m.Conformance.Op != schema.ConfMandatory {
				continue
			}
			v, ok := mandatoryFallback(m)
			if !ok {
				return nil, false
			}
			out[strconv.FormatUint(uint64(m.ID), 10)] = v
		}
		return out, true
	case spec.KindEnum, spec.KindAny:
	}
	return nil, false
}

// memberByKey is the struct member a JSON key names: its model name or its
// camelCase name without regard to case, or its decimal id.
func memberByKey(s *spec.Struct, key string) *spec.Field {
	for i := range s.Fields {
		f := &s.Fields[i]
		if strings.EqualFold(key, f.Name) || strconv.FormatUint(uint64(f.ID), 10) == key {
			return f
		}
	}
	return nil
}
