// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"bytes"
	"errors"
	"testing"
)

// handBuiltDN carries one attribute of every kind, in no particular order.
func handBuiltDN() DistinguishedName {
	return DistinguishedName{
		{Tag: DNCASEAuthTag, ID: 0x00010001},
		{Tag: DNRCACID, ID: 1},
		{Tag: 129, Text: "printable"},
		{Tag: DNVVSID, ID: 2},
		{Tag: 1, Text: "common name"},
		{Tag: DNFirmwareSigningID, ID: 3},
		{Tag: 16, Text: "example"},
	}
}

// TestTBSOfAHandBuiltDNIsItsCertificates: the TBS of a certificate whose DN
// was built in code is the TBS of the certificate Encode writes for it, every
// attribute in its place. A signature over another verified on no decoder.
func TestTBSOfAHandBuiltDNIsItsCertificates(t *testing.T) {
	t.Parallel()
	c, err := Decode(buildTestCert(t, makeRootCertOpts()))
	if err != nil {
		t.Fatal(err)
	}
	c.Subject = handBuiltDN()
	signed, err := TBSToDER(c)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	read, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	received, err := TBSToDER(read)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(signed, received) {
		t.Errorf("TBS before Encode\n%x\nafter Decode\n%x", signed, received)
	}
}

// TestDNIDWiderThanItsAttribute: an id its attribute has no room for is
// refused in both forms of the certificate; the X.509 form wrote a ninth digit,
// which reads back as no CASE Authenticated Tag.
func TestDNIDWiderThanItsAttribute(t *testing.T) {
	t.Parallel()
	c, err := Decode(buildTestCert(t, makeRootCertOpts()))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uint64]error{0xFFFF_FFFF: nil, 1 << 32: ErrMalformed} {
		c.Subject = DistinguishedName{{Tag: DNCASEAuthTag, ID: id}}
		if _, err := Encode(c); !errors.Is(err, want) {
			t.Errorf("Encode with the tag %#x: %v, want %v", id, err, want)
		}
		if _, err := TBSToDER(c); !errors.Is(err, want) {
			t.Errorf("TBSToDER with the tag %#x: %v, want %v", id, err, want)
		}
	}
}
