// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/paritytest"
)

// The set of matter.js's TestCertificates.ts that certificatesOwnSet stands for,
// and one certificate of it: its TLV and, for the root, its ASN1.
var (
	certificatesPinnedSet  = regexp.MustCompile(`(?s)"Matter 1\.2 Specification Certificates": \{(.*?)\n    \},`)
	certificatesPinnedCert = regexp.MustCompile(`(ROOT|ICAC|NOC): \{\s*TLV: Bytes\.fromHex\(\s*"([0-9a-f]+)",?\s*\),(?:\s*ASN1: Bytes\.fromHex\(\s*"([0-9a-f]+)")?`)
)

// TestCertificatesPinnedSetParityMatterJS reads that set from the matter.js
// checkout at the pin: every case that runs over the certificate sets holds
// for it too, each of its certificates has the shape of its counterpart in
// certificatesOwnSet, and its ICAC decodes to the values matter.js's
// "decodeicacificate" expects of it. Without the checkout it skips (paritytest.PinnedMatterJS).
func TestCertificatesPinnedSetParityMatterJS(t *testing.T) {
	t.Parallel()
	src, missing, err := paritytest.PinnedMatterJS(t.Context(), "packages/protocol/test/certificate/TestCertificates.ts")
	if err != nil {
		t.Fatal(err)
	}
	if missing != "" {
		t.Skipf("not run, no matter.js checkout to read: %s; make pinned-examples-check runs it", missing)
	}
	block := certificatesPinnedSet.FindSubmatch(src)
	if block == nil {
		t.Fatal("TestCertificates.ts holds no set of that name")
	}
	theirs := certificatesSet{name: "matter.js"}
	for _, m := range certificatesPinnedCert.FindAllSubmatch(block[1], -1) {
		switch string(m[1]) {
		case "ROOT":
			theirs.rootTLV, theirs.rootASN1 = string(m[2]), string(m[3])
		case "ICAC":
			theirs.icacTLV, theirs.icacASN1 = string(m[2]), string(m[3])
		case "NOC":
			theirs.nocTLV, theirs.nocASN1 = string(m[2]), string(m[3])
		}
	}
	if theirs.rootTLV == "" || theirs.rootASN1 == "" || theirs.icacTLV == "" || theirs.nocTLV == "" {
		t.Fatalf("the set is not complete: %+v", theirs)
	}
	ours := certificatesSetByName(t, certificatesOwnSet)
	for _, c := range []struct{ name, ours, theirs string }{
		{"root", ours.rootTLV, theirs.rootTLV},
		{"intermediate", ours.icacTLV, theirs.icacTLV},
		{"operational", ours.nocTLV, theirs.nocTLV},
	} {
		if a, b := certificatesShape(certificatesDecode(t, c.ours)), certificatesShape(certificatesDecode(t, c.theirs)); a != b {
			t.Errorf("%s certificate, shape\nours   %s\ntheirs %s", c.name, a, b)
		}
		if len(c.ours) != len(c.theirs) {
			t.Errorf("%s certificate: %d TLV bytes, matter.js's %d", c.name, len(c.ours)/2, len(c.theirs)/2)
		}
	}
	sets := []certificatesSet{theirs}
	certificatesASN1Cases(t, sets)
	certificatesVerifyCases(t, sets)
	certificatesRecodeCases(t, sets)
	certificatesRootFabricIDCases(t, sets)
	certificatesFromASN1Cases(t, sets)

	src, _, err = paritytest.PinnedMatterJS(t.Context(), "packages/protocol/test/certificate/CertificatesTest.ts")
	if err != nil {
		t.Fatal(err)
	}
	certificatesICACCase(t, theirs.icacTLV, certificatesPinnedICAC(t, src))
}

// certificatesPinnedICAC reads the values "decodeicacificate" expects from
// the source of CertificatesTest.ts.
func certificatesPinnedICAC(t *testing.T, src []byte) certificatesICAC {
	t.Helper()
	_, block, found := bytes.Cut(src, []byte(`describe("decodeicacificate"`))
	if found {
		block, _, found = bytes.Cut(block, []byte("\n    });"))
	}
	if !found {
		t.Fatal(`CertificatesTest.ts holds no describe "decodeicacificate"`)
	}
	field := func(name, value string) string {
		m := regexp.MustCompile(name+`:\s*`+value).FindAllSubmatch(block, -1)
		if len(m) != 1 {
			t.Fatalf("%s: %d values, want 1", name, len(m))
		}
		return string(m[0][1])
	}
	number := func(name, value string) uint64 {
		n, err := strconv.ParseUint(field(name, value), 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return n
	}
	octets := func(name string) (out []byte) {
		for item := range strings.SplitSeq(field(name, `new Uint8Array\(\[([^\]]*)\]\)`), ",") {
			if item = strings.TrimSpace(item); item == "" { // the trailing comma
				continue
			}
			n, err := strconv.ParseUint(item, 10, 8)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out = append(out, byte(n))
		}
		return out
	}
	const plain, bigInt = `(\d+)`, `BigInt\("(\d+)"\)`
	want := certificatesICAC{
		serial: octets("serialNumber"), pub: octets("ellipticCurvePublicKey"),
		ski: octets("subjectKeyIdentifier"), aki: octets("authorityKeyIdentifier"), sig: octets("signature"),
		notBefore: number("notBefore", plain), notAfter: number("notAfter", plain),
		rcacID: number("rcacId", bigInt), icacID: number("icacId", bigInt),
	}
	// RFC 5280 §4.2.1.3, bit 0 first.
	for bit, name := range []string{
		"digitalSignature", "nonRepudiation", "keyEncipherment", "dataEncipherment", "keyAgreement",
		"keyCertSign", "cRLSign", "encipherOnly", "decipherOnly",
	} {
		if field(name, `(true|false)`) == "true" {
			want.keyUsage |= 1 << bit
		}
	}
	// What certificatesICACCase holds every ICAC to.
	for _, name := range []string{"signatureAlgorithm", "publicKeyAlgorithm", "ellipticCurveIdentifier"} {
		if n := number(name, plain); n != 1 {
			t.Fatalf("%s: %d, want 1", name, n)
		}
	}
	if field("basicConstraints", `(\{[^}]*\})`) != "{ isCa: true }" {
		t.Fatal("basicConstraints: not { isCa: true }")
	}
	return want
}

// certificatesShape is what a certificate shares with one of the same
// shape: which fields, attributes and extensions it carries, in which order
// and of which length.
func certificatesShape(c *Certificate) string {
	e := c.Extensions
	constraints, _ := e.BasicConstraints()
	usage, _ := e.KeyUsage()
	purposes, _ := e.ExtendedKeyUsage()
	tags := make([]uint8, 0, len(e))
	for _, x := range e {
		tags = append(tags, x.tag())
	}
	return fmt.Sprintf("serial %d; algorithms %d %d %d; issuer %v; subject %v; key %d; signature %d; extensions %v, ca %t, path length %t, key usage %#x, extended %v, key identifiers %d %d",
		len(c.SerialNumber), c.SignatureAlgorithm, c.PublicKeyAlgorithm, c.EllipticCurveID, tagsOf(c.Issuer), tagsOf(c.Subject),
		len(c.PublicKey), len(c.Signature), tags, constraints.IsCA, constraints.HasPathLen, uint16(usage),
		purposes, len(e.SubjectKeyID()), len(e.AuthorityKeyID()))
}
