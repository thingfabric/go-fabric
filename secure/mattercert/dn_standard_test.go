// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"encoding/asn1"
	"testing"
)

// TestBuildDNStandardAttributes checks the string type and the OID a
// standard X.520 DN tag is written with, on four of them (1, 7, 16 and
// 132) beside one Matter attribute; the rule is a UTF8String for 1-15, an
// IA5String for domainComponent (16), a PrintableString for 129-143, in
// arrival order among the Matter attributes — matter.js
// packages/protocol/src/certificate/kinds/DistinguishedName.ts:489-583 and
// packages/general/src/crypto/X520.ts:28-79 at effbe2151.
func TestBuildDNStandardAttributes(t *testing.T) {
	dn := DistinguishedName{
		{Tag: 132, Text: "US"}, {Tag: 7, Text: "Google"}, {Tag: 16, Text: "example"}, {Tag: DNRCACID, ID: 0xCACACACA00000001}, {Tag: 1, Text: "Matter Root"},
	}
	name, err := dnToDER(dn)
	if err != nil {
		t.Fatal(err)
	}
	var rdns []asn1.RawValue
	if _, err := asn1.Unmarshal(name.FullBytes, &rdns); err != nil {
		t.Fatal(err)
	}
	want := []struct {
		oid asn1.ObjectIdentifier
		tag int
		val string
	}{
		{asn1.ObjectIdentifier{2, 5, 4, 6}, asn1.TagPrintableString, "US"},
		{asn1.ObjectIdentifier{2, 5, 4, 10}, asn1.TagUTF8String, "Google"},
		{oidDomainComponent, asn1.TagIA5String, "example"},
		{oidMatterRCACID, asn1.TagUTF8String, "CACACACA00000001"},
		{asn1.ObjectIdentifier{2, 5, 4, 3}, asn1.TagUTF8String, "Matter Root"},
	}
	if len(rdns) != len(want) {
		t.Fatalf("%d RDNs, want %d", len(rdns), len(want))
	}
	for i, w := range want {
		var attr struct {
			Type  asn1.ObjectIdentifier
			Value asn1.RawValue
		}
		if _, err := asn1.Unmarshal(rdns[i].Bytes, &attr); err != nil {
			t.Fatalf("RDN %d: %v", i, err)
		}
		if !attr.Type.Equal(w.oid) || attr.Value.Tag != w.tag || string(attr.Value.Bytes) != w.val {
			t.Fatalf("RDN %d: %v tag %d %q, want %v tag %d %q", i, attr.Type, attr.Value.Tag, attr.Value.Bytes, w.oid, w.tag, w.val)
		}
	}
	if _, _, ok := standardDNAttribute(17); ok {
		t.Fatal("tag 17 is a Matter attribute, not a standard one")
	}
	if _, _, ok := standardDNAttribute(144); ok {
		t.Fatal("tag 144 is no DN attribute")
	}
}
