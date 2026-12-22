// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"bytes"
	"errors"
	"testing"
)

// handBuiltDN carries one attribute of every kind and no Order.
func handBuiltDN() DistinguishedName {
	return DistinguishedName{
		MatterRCACID: 1, HasRCACID: true,
		MatterVVSID: 2, HasVVSID: true,
		MatterFirmwareSigningID: 3, HasFirmwareSigningID: true,
		CASEAuthTags: []uint32{0x00010001},
		Attributes:   []DNAttribute{{Tag: dnTagStandardFirst, Value: "common name"}},
	}
}

// TestTBSOfAHandBuiltDNIsItsCertificates: the TBS of a certificate whose DN
// was built without Order is the TBS of the certificate Encode writes for
// it — the standard attributes and the order of the ids included. A
// signature over one that left an attribute out verified on no decoder.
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

// TestEncodeRefusesAnOrderThatLeavesAnAttributeOut: Encode writes what Order
// names, so an attribute the DN carries and Order does not name is an error,
// not a certificate without it.
func TestEncodeRefusesAnOrderThatLeavesAnAttributeOut(t *testing.T) {
	t.Parallel()
	c, err := Decode(buildTestCert(t, makeRootCertOpts()))
	if err != nil {
		t.Fatal(err)
	}
	full := handBuiltDN()
	full.Order = canonicalDNOrder(&full)
	c.Subject = full
	if _, err := Encode(c); err != nil {
		t.Fatalf("Encode with a complete order: %v", err)
	}
	for i, tag := range full.Order {
		c.Subject.Order = append(append([]uint8(nil), full.Order[:i]...), full.Order[i+1:]...)
		if _, err := Encode(c); !errors.Is(err, ErrMalformed) {
			t.Errorf("Encode without attribute %d in the order = %v, want ErrMalformed", tag, err)
		}
	}
}
