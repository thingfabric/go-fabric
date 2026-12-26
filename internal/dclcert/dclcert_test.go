// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dclcert

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/attestcert"
	dertree "thingfabric.dev/go-fabric/internal/der"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// TestPEMToDER: Pem.asDer's text rules — the base64 between the BEGIN and
// the END line, whitespace dropped; no BEGIN, no END and bad base64 each
// fail.
func TestPEMToDER(t *testing.T) {
	t.Parallel()
	der := secattestation.TestPAAFFF1Cert
	text := "leading noise\n" + string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	got, err := PEMToDER(text)
	if err != nil || !bytes.Equal(got, der) {
		t.Fatalf("PEMToDER: %d bytes, %v", len(got), err)
	}
	for name, in := range map[string]string{
		"no BEGIN":   "MIIB\n-----END CERTIFICATE-----\n",
		"no END":     "-----BEGIN CERTIFICATE-----\nMIIB\n",
		"bad base64": "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n",
	} {
		if _, err := PEMToDER(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestParse: the size limit, the DER parse and the required extensions —
// authorityKeyIdentifier only off a PAA — and the subject's vendor id.
func TestParse(t *testing.T) {
	t.Parallel()
	c, err := Parse(secattestation.TestPAAFFF1Cert, true)
	if err != nil {
		t.Fatal(err)
	}
	if c.VendorID == nil || *c.VendorID != 0xFFF1 || HexUpper(c.X509.SubjectKeyId) != HexUpper(secattestation.TestPAAFFF1SKID) {
		t.Fatalf("parsed %+v", c)
	}
	if len(c.X509.AuthorityKeyId) == 0 {
		if _, err := Parse(secattestation.TestPAAFFF1Cert, false); err == nil {
			t.Error("a certificate without authorityKeyIdentifier parsed as a non-PAA")
		}
	}
	if _, err := Parse(make([]byte, MaxDERSize+1), true); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Errorf("oversized DER: %v", err)
	}
	if _, err := Parse([]byte{0x30, 0x00}, true); err == nil {
		t.Error("garbage DER parsed")
	}
}

// TestParseValidityTimeForm: a certificate whose validity states a time
// without seconds does not parse; crypto/x509 takes it.
func TestParseValidityTimeForm(t *testing.T) {
	t.Parallel()
	pki, err := x509.ParseCertificate(secattestation.TestPAAFFF1Cert)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := attestcert.DecodeDER(secattestation.TestPAAFFF1Cert)
	if err != nil {
		t.Fatal(err)
	}
	tbs := cert.Elements[0]
	out := make([]byte, 0, len(tbs.Bytes))
	for i, el := range tbs.Elements {
		if i == 4 {
			el = dertree.Node{Tag: 0x30, Bytes: append(
				dertree.EncodeContent(dertree.TagUTCTime, []byte(pki.NotBefore.UTC().Format("0601021504Z"))),
				dertree.Encode(el.Elements[1])...)}
		}
		out = append(out, dertree.Encode(el)...)
	}
	short := dertree.EncodeContent(0x30, slices.Concat(dertree.EncodeContent(0x30, out), dertree.Encode(cert.Elements[1]), dertree.Encode(cert.Elements[2])))
	if _, err := x509.ParseCertificate(short); err != nil {
		t.Fatalf("crypto/x509: %v, want it to take the form", err)
	}
	if _, err := Parse(short, true); err == nil {
		t.Fatal("the certificate parsed")
	}
}

// TestCheckTrustStore: the stated key identifier matches in any case and
// with colons; another one is ErrSKIDMismatch; a parse failure is passed
// on.
func TestCheckTrustStore(t *testing.T) {
	t.Parallel()
	der := secattestation.TestPAAFFF1Cert
	skid := strings.ToLower(HexUpper(secattestation.TestPAAFFF1SKID))
	var colons []string
	for i := 0; i < len(skid); i += 2 {
		colons = append(colons, skid[i:i+2])
	}
	if x, err := CheckTrustStore(der, true, strings.Join(colons, ":")); err != nil || x == nil {
		t.Fatalf("matching SKID: %v", err)
	}
	if _, err := CheckTrustStore(der, true, strings.Repeat("AB", 20)); !errors.Is(err, ErrSKIDMismatch) {
		t.Fatalf("other SKID: %v, want ErrSKIDMismatch", err)
	}
	if _, err := CheckTrustStore([]byte{0x30, 0x00}, true, skid); err == nil || errors.Is(err, ErrSKIDMismatch) {
		t.Fatalf("garbage DER: %v", err)
	}
	if NormalizeKeyID("ab:cd") != "ABCD" {
		t.Fatal("NormalizeKeyID")
	}
}
