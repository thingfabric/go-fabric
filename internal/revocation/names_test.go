// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package revocation

import (
	"encoding/asn1"
	"testing"
)

// TestSameName: RFC 5280 §7.1 as SameName reads it — case, whitespace and
// PrintableString versus UTF8String do not matter; values do.
func TestSameName(t *testing.T) {
	t.Parallel()
	enc := func(tag int, s string) []byte {
		v, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: tag, Bytes: []byte(s)})
		oid, _ := asn1.Marshal(asn1.ObjectIdentifier{2, 5, 4, 3})
		atv, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: append(oid, v...)})
		set, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: atv})
		name, _ := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: set})
		return name
	}
	if !SameName(enc(asn1.TagPrintableString, "Matter  PAA "), enc(asn1.TagUTF8String, "matter paa")) {
		t.Fatal("equivalent names differ")
	}
	if SameName(enc(asn1.TagUTF8String, "Matter PAA"), enc(asn1.TagUTF8String, "Matter PAI")) {
		t.Fatal("different names match")
	}
	if !SameName(enc(asn1.TagOctetString, "x"), enc(asn1.TagOctetString, "x")) || SameName(enc(asn1.TagOctetString, "x"), enc(asn1.TagOctetString, "y")) {
		t.Fatal("non-string attributes")
	}
	if SameName([]byte{0x30, 0x81}, []byte{0x30, 0x00}) {
		t.Fatal("malformed names match")
	}
	// A BIT STRING attribute value compares by its content as DerCodec's
	// DerNode holds it (_bytes), without the unused-bits octet (see content
	// in names.go): unused bits 0 and 1 over the same bits are the same name,
	// different bits are not.
	bits := func(padding byte, b ...byte) []byte {
		return enc(asn1.TagBitString, string(append([]byte{padding}, b...)))
	}
	if !SameName(bits(0, 0xab), bits(1, 0xab)) {
		t.Fatal("BIT STRING attribute: the unused-bits octet decides the name")
	}
	if SameName(bits(0, 0xab), bits(0, 0xac)) {
		t.Fatal("BIT STRING attribute: different bits match")
	}
}
