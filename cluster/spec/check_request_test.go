// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestCheckRequest: a command goes out when its fields are one element whose
// character strings arrive whole; the refusal names the command.
func TestCheckRequest(t *testing.T) {
	t.Parallel()
	text := func(s string) spec.Encodable {
		return encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartStruct(tag)
			enc.PutUTF8(tlv.ContextTag(0), s)
			_ = enc.EndContainer()
		})
	}
	for name, c := range map[string]struct {
		fields spec.Encodable
		ok     bool
	}{
		"no fields":            {nil, true},
		"a string":             {text("ab"), true},
		"a string with an IS1": {text("ab\x1Fcd"), false},
		"no element":           {encodeFunc(func(*tlv.Encoder, tlv.Tag) {}), false},
		"two elements":         {encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) { enc.PutUint(tag, 1); enc.PutUint(tag, 2) }), false},
		"an open structure":    {encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) { enc.StartStruct(tag) }), false},
	} {
		err := spec.CheckRequest(spec.CustomRequest{Cluster: 0xFFF1FC05, Command: 7, Fields: c.fields})
		if c.ok != (err == nil) || !c.ok && (!errors.Is(err, im.ErrUnencodableValue) || !strings.Contains(err.Error(), "0xFFF1FC05/0x07")) {
			t.Errorf("%s: CheckRequest %v, want it to pass: %t", name, err, c.ok)
		}
	}
}

// TestDropWrittenFabricIndex: what a client wrote loses the unsigned field 254
// of every structure, nested ones included; one of another type stays, for the
// decoder to refuse, and so does the tag in a list.
func TestDropWrittenFabricIndex(t *testing.T) {
	t.Parallel()
	value := func(fabric bool) encodeFunc {
		return func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartArray(tag)
			enc.StartStruct(tlv.AnonymousTag())
			enc.StartStruct(tlv.ContextTag(1))
			enc.PutUTF8(tlv.ContextTag(254), "2")
			_ = enc.EndContainer()
			enc.StartStruct(tlv.ContextTag(2))
			if fabric {
				enc.PutUint(tlv.ContextTag(254), 70000)
			}
			_ = enc.EndContainer()
			enc.StartList(tlv.ContextTag(3))
			enc.PutUint(tlv.ContextTag(254), 1)
			_ = enc.EndContainer()
			if fabric {
				enc.PutUint(tlv.ContextTag(254), 2)
			}
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		}
	}
	n, err := spec.ReadElement(tlv.NewDecoder(valueTLV(t, value(true))))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := valueTLV(t, spec.DropWrittenFabricIndex(n)), valueTLV(t, value(false)); !bytes.Equal(got, want) {
		t.Errorf("left % X, want % X", got, want)
	}
}
