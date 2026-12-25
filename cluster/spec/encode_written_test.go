// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// encodeFunc is an Encodable of the function that writes it.
type encodeFunc func(*tlv.Encoder, tlv.Tag)

func (f encodeFunc) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) { f(enc, tag) }

// writtenBytes is v as a write sends it.
func writtenBytes(t *testing.T, v spec.Encodable) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	if err := spec.EncodeWritten(enc, tlv.AnonymousTag(), v); err != nil {
		t.Fatal(err)
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestEncodeWrittenLeavesOutEveryFabricIndex: a written value has no field
// 254 in any structure, nested ones included; an array element of that
// value, a field 254 of a list and every other field stay.
func TestEncodeWrittenLeavesOutEveryFabricIndex(t *testing.T) {
	t.Parallel()
	entry := func(fabric bool) spec.Encodable {
		return encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartStruct(tag)
			enc.PutUint(tlv.ContextTag(1), 3)
			enc.StartStruct(tlv.ContextTag(2))
			enc.PutUint(tlv.ContextTag(0), 7)
			if fabric {
				enc.PutUint(tlv.ContextTag(254), 9)
			}
			_ = enc.EndContainer()
			enc.StartArray(tlv.ContextTag(3))
			enc.PutUint(tlv.AnonymousTag(), 254)
			enc.StartStruct(tlv.AnonymousTag())
			if fabric {
				enc.PutUint(tlv.ContextTag(254), 0)
			}
			_ = enc.EndContainer()
			_ = enc.EndContainer()
			enc.StartList(tlv.ContextTag(4))
			enc.PutUint(tlv.ContextTag(254), 1)
			_ = enc.EndContainer()
			if fabric {
				enc.PutUint(tlv.ContextTag(254), 200)
			}
			_ = enc.EndContainer()
		})
	}
	if got, want := writtenBytes(t, entry(true)), valueTLV(t, entry(false)); !bytes.Equal(got, want) {
		t.Errorf("written % X, want % X", got, want)
	}
}

// TestEncodeWrittenOfAGeneratedList: a generated fabric-scoped entry is
// written without its FabricIndex, whether the caller left it at 0 or set
// it, alone and in a list; the type's own encoding — a report's, an event's,
// a response's — keeps the field.
func TestEncodeWrittenOfAGeneratedList(t *testing.T) {
	t.Parallel()
	unset := acldef.AccessControlExtensionStruct{Data: []byte{0x17, 0x18}}
	set := unset
	set.FabricIndex = 3
	const entry = "\x15\x30\x01\x02\x17\x18"
	for name, c := range map[string]struct {
		v    spec.Encodable
		want string
	}{
		"left at 0": {unset, entry + "\x18"},
		"set":       {set, entry + "\x18"},
		"a list":    {spec.List[acldef.AccessControlExtensionStruct]{unset, set}, "\x16" + entry + "\x18" + entry + "\x18" + "\x18"},
	} {
		if got := writtenBytes(t, c.v); string(got) != c.want {
			t.Errorf("%s: written % X, want % X", name, got, c.want)
		}
	}
	if got, want := valueTLV(t, set), entry+"\x24\xFE\x03\x18"; string(got) != want {
		t.Errorf("reported % X, want % X", got, want)
	}
}

// TestEncodeWrittenRefusesAStringWithAnIS1ParityMatterJS: a character string
// that holds U+001F does not go into a write, wherever it is in the value: the
// receiver would end it there. A node that was read cut is refused too, since
// the rest of it is gone. An octet string goes out whole.
//
// Mirrors matter.js TlvString.validate, packages/types/test/tlv/TlvStringTest.ts:196-201
// at effbe2151, and TlvByteString.validate, :203-205.
func TestEncodeWrittenRefusesAStringWithAnIS1ParityMatterJS(t *testing.T) {
	t.Parallel()
	cut, err := spec.ReadElement(tlv.NewDecoder([]byte("\x0C\x05ab\x1Fcd")))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]spec.Encodable{
		"a string":     spec.ValueOf("ab\x1Fcd"),
		"at its start": spec.ValueOf("\x1F"),
		"in a struct in a list": encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartArray(tag)
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUTF8(tlv.ContextTag(0), "ab\x1Fcd")
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		}),
		"a node read cut":           cut,
		"a node read cut in a list": spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}, Children: []spec.Node{cut}},
	} {
		enc := tlv.NewEncoder()
		if err := spec.EncodeWritten(enc, tlv.AnonymousTag(), v); !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: EncodeWritten %v, want ErrUnencodableValue", name, err)
		}
		if b, err := enc.Bytes(); err != nil || len(b) != 0 {
			t.Errorf("%s: % X written, %v; want nothing", name, b, err)
		}
		if _, _, err := spec.ListElements(v); !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%s: ListElements %v, want ErrUnencodableValue", name, err)
		}
	}
	if got, want := writtenBytes(t, spec.ValueOf([]byte("ab\x1Fcd"))), "\x10\x05ab\x1Fcd"; string(got) != want {
		t.Errorf("octets written % X, want % X", got, want)
	}
}

// TestAWrittenListNamesTheEntryItCannotEncode: an entry of a [spec.List] that
// writes no element, or more than one, refuses the list and is named; it was
// left out, or taken for two entries.
func TestAWrittenListNamesTheEntryItCannotEncode(t *testing.T) {
	t.Parallel()
	good := encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) { enc.PutUint(tag, 1) })
	for name, bad := range map[string]encodeFunc{
		"nothing":      func(*tlv.Encoder, tlv.Tag) {},
		"two elements": func(enc *tlv.Encoder, tag tlv.Tag) { enc.PutUint(tag, 1); enc.PutUint(tag, 2) },
	} {
		list := spec.List[encodeFunc]{good, bad}
		for form, v := range map[string]spec.Encodable{"a list": list, "a nullable list": spec.ValueOf(list)} {
			if err := spec.EncodeWritten(tlv.NewEncoder(), tlv.AnonymousTag(), v); !errors.Is(err, im.ErrUnencodableValue) || !strings.Contains(err.Error(), "entry 1") {
				t.Errorf("%s, %s: EncodeWritten %v, want ErrUnencodableValue naming entry 1", name, form, err)
			}
			if _, _, err := spec.ListElements(v); !errors.Is(err, im.ErrUnencodableValue) || !strings.Contains(err.Error(), "entry 1") {
				t.Errorf("%s, %s: ListElements %v, want ErrUnencodableValue naming entry 1", name, form, err)
			}
		}
	}
}
