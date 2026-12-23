// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2020-2022 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package ca_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"testing"

	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// caAtID is a CA whose next certificate id is id: the stored
// configuration of a fresh CA with its counter set (Stored.NextCertificateID).
func caAtID(t *testing.T, id uint64) *ca.CA {
	t.Helper()
	st := &ca.MemoryStore{}
	newCA(t, ca.Config{Store: st})
	s, ok, err := st.Load(context.Background())
	if err != nil || !ok {
		t.Fatalf("Load: %v (%v)", err, ok)
	}
	s.NextCertificateID = id
	at := &ca.MemoryStore{}
	if err := at.Save(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return newCA(t, ca.Config{Store: at})
}

// tbsSerialINTEGER is the serialNumber INTEGER (tag, length, content) of
// a DER TBSCertificate, read with encoding/asn1 — not with our converter.
func tbsSerialINTEGER(t *testing.T, tbs []byte) []byte {
	t.Helper()
	var seq asn1.RawValue
	if _, err := asn1.Unmarshal(tbs, &seq); err != nil || seq.Tag != asn1.TagSequence {
		t.Fatalf("TBS is not a SEQUENCE: %v", err)
	}
	var version, integer asn1.RawValue
	rest, err := asn1.Unmarshal(seq.Bytes, &version)
	if err != nil || version.Class != asn1.ClassContextSpecific || version.Tag != 0 {
		t.Fatalf("TBS version: %v", err)
	}
	if _, err := asn1.Unmarshal(rest, &integer); err != nil || integer.Class != asn1.ClassUniversal || integer.Tag != asn1.TagInteger {
		t.Fatalf("TBS serial: %v", err)
	}
	return integer.FullBytes
}

// TestSerialIsDERIntegerContent issues a NOC at each id around the byte
// boundaries and checks the TLV serial (the DER INTEGER content, sign
// byte included), the TBS INTEGER (the TLV bytes verbatim, as
// connectedhomeip converts them) and, through crypto/x509 — a parser and
// a signature check that are not ours — the serial value and the
// signature under the root. Issue 693,
// BD-Matter-CertSerialIsDERIntegerContent.
func TestSerialIsDERIntegerContent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id      uint64
		tlv     string
		integer string
	}{
		{0, "00", "020100"},
		{1, "01", "020101"},
		{0x7F, "7f", "02017f"},
		{0x80, "0080", "02020080"},
		{0xFF, "00ff", "020200ff"},
		{0x100, "0100", "02020100"},
		{0x7FFF, "7fff", "02027fff"},
		{0x8000, "008000", "0203008000"},
		{0xFFFF, "00ffff", "020300ffff"},
		{0x10000, "010000", "0203010000"},
		{1 << 63, "008000000000000000", "0209008000000000000000"},
		{math.MaxUint64, "00ffffffffffffffff", "020900ffffffffffffffff"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("id=%#x", tc.id), func(t *testing.T) {
			t.Parallel()
			var c *ca.CA
			if tc.id == 0 {
				c = newCA(t, ca.Config{}) // the root is id 0 (ca.go RootCertID)
			} else {
				c = caAtID(t, tc.id)
			}
			raw := c.RootCert()
			if tc.id != 0 {
				var err error
				if raw, err = c.GenerateNOC(context.Background(), newKey(t), 1, 100, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Verifier().Verify(raw, nil); err != nil {
					t.Fatalf("verify: %v", err)
				}
			}
			cert := decode(t, raw)
			if got := hex.EncodeToString(cert.SerialNumber); got != tc.tlv {
				t.Fatalf("TLV serial %s, want %s", got, tc.tlv)
			}
			if !mattercert.SerialNumberIsCanonical(cert.SerialNumber) {
				t.Fatalf("TLV serial %x not canonical", cert.SerialNumber)
			}
			tbs, err := mattercert.TBSToDER(cert)
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(tbsSerialINTEGER(t, tbs)); got != tc.integer {
				t.Fatalf("TBS INTEGER %s, want %s", got, tc.integer)
			}
			oracle(t, c, raw, tc.id)
		})
	}
}

// oracle parses the certificate and the root as X.509 with crypto/x509
// and checks the serial value, that the TBS INTEGER's content is the TLV
// serial byte for byte (connectedhomeip's copy, CHIPCertToX509.cpp:503-506)
// and the signature (x509.Certificate.CheckSignatureFrom hashes the TBS it
// parsed, not one we rebuild).
func oracle(t *testing.T, c *ca.CA, raw []byte, id uint64) {
	t.Helper()
	cert := decode(t, raw)
	der, err := mattercert.EncodeDER(cert)
	if err != nil {
		t.Fatal(err)
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("x509 parse: %v", err)
	}
	if x.SerialNumber.Cmp(new(big.Int).SetUint64(id)) != 0 {
		t.Fatalf("x509 serial %v, want %d", x.SerialNumber, id)
	}
	var content asn1.RawValue
	if _, err := asn1.Unmarshal(tbsSerialINTEGER(t, x.RawTBSCertificate), &content); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content.Bytes, cert.SerialNumber) {
		t.Fatalf("TBS INTEGER content %x, TLV serial %x", content.Bytes, cert.SerialNumber)
	}
	rootDER, err := mattercert.EncodeDER(decode(t, c.RootCert()))
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatalf("x509 parse root: %v", err)
	}
	if err := x.CheckSignatureFrom(root); err != nil {
		t.Fatalf("x509 signature: %v", err)
	}
}
