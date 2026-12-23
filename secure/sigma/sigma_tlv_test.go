// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"bytes"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestDecodeStruct: what a structure must be and hold to be read into its
// members, and what is passed over.
func TestDecodeStruct(t *testing.T) {
	t.Parallel()
	anonymous := func(put func(e *tlv.Encoder)) []byte { return encodeStruct(put) }
	id := func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(2), 42) }
	for name, tc := range map[string]struct {
		b    []byte
		want datatype.SessionID // 0 for a refusal
	}{
		"the member":                 {anonymous(id), 42},
		"nothing":                    {nil, 0},
		"a number at the top":        {[]byte{0x04, 0x63}, 0},
		"the member missing":         {anonymous(func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(1), 42) }), 0},
		"a member without a tag":     {anonymous(func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), 77); id(e) }), 0},
		"cut off after the member":   {bytes.TrimSuffix(anonymous(id), []byte{0x18}), 0},
		"cut off inside a container": {[]byte{0x15, 0x35, 0x01, 0x24, 0x02, 0x2A}, 0},
		"the member twice, the last one": {anonymous(func(e *tlv.Encoder) {
			e.PutUint(tlv.ContextTag(2), 7)
			id(e)
		}), 42},
		"after nested containers with the member's tag": {anonymous(func(e *tlv.Encoder) {
			e.StartStruct(tlv.ContextTag(1))
			e.StartStruct(tlv.ContextTag(1))
			e.PutUint(tlv.ContextTag(2), 7)
			_ = e.EndContainer()
			_ = e.EndContainer()
			id(e)
		}), 42},
	} {
		var got datatype.SessionID
		err := decodeStruct(tc.b, sessionID(2, "id", &got), opt(octets(9, "other", new([]byte))))
		if (err != nil) != (tc.want == 0) || (err == nil && got != tc.want) {
			t.Errorf("%s: %d, %v; want %d", name, got, err, tc.want)
		}
	}
}

// TestEncodeStructRefusesAnOpenContainer: a structure whose writer leaves a
// container open is a defect of this package, and never a message.
func TestEncodeStructRefusesAnOpenContainer(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("a structure with an open container was encoded")
		}
	}()
	encodeStruct(func(e *tlv.Encoder) { e.StartStruct(tlv.ContextTag(1)) })
}
