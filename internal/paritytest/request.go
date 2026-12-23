// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest

import (
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// WireRequest is the request a controller sends with fields — a context
// tag to its value — decoded through the generated definition of def, as
// the bridge decodes every request it holds a definition for: the
// generated request struct, or the status the definition answers the
// payload with. A value is encoded by its Go type: an unsigned integer as
// unsigned, a signed one as signed, a string as UTF-8, []byte as an octet
// string, a bool as a bool and nil as null; any other type is an error.
func WireRequest(def *spec.Cluster, cmd datatype.CommandID, fields map[uint8]any) (any, error) {
	c := def.Command(cmd, spec.Request)
	if c == nil {
		return nil, fmt.Errorf("paritytest: %s has no request 0x%02X", def.Name, cmd)
	}
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	tags := make([]uint8, 0, len(fields))
	for tag := range fields {
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	for _, tag := range tags {
		if err := putValue(e, tlv.ContextTag(tag), fields[tag]); err != nil {
			return nil, err
		}
	}
	if err := e.EndContainer(); err != nil {
		return nil, err
	}
	payload, err := e.Bytes()
	if err != nil {
		return nil, err
	}
	dec := tlv.NewDecoder(payload)
	el, err := dec.Next()
	if err != nil {
		return nil, err
	}
	n, err := spec.ReadContainer(dec, el)
	if err != nil {
		return nil, err
	}
	return c.DecodeRequest(n)
}

// putValue encodes v at tag by its Go type.
func putValue(e *tlv.Encoder, tag tlv.Tag, v any) error {
	switch x := v.(type) {
	case nil:
		e.PutNull(tag)
	case bool:
		e.PutBool(tag, x)
	case uint:
		e.PutUint(tag, uint64(x))
	case uint8:
		e.PutUint(tag, uint64(x))
	case uint16:
		e.PutUint(tag, uint64(x))
	case uint32:
		e.PutUint(tag, uint64(x))
	case uint64:
		e.PutUint(tag, x)
	case int:
		e.PutInt(tag, int64(x))
	case int8:
		e.PutInt(tag, int64(x))
	case int16:
		e.PutInt(tag, int64(x))
	case int32:
		e.PutInt(tag, int64(x))
	case int64:
		e.PutInt(tag, x)
	case string:
		e.PutUTF8(tag, x)
	case []byte:
		e.PutOctets(tag, x)
	default:
		return fmt.Errorf("paritytest: no TLV form for %T", v)
	}
	return nil
}
