// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"bytes"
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
