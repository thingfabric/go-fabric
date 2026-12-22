// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package mattercert

import (
	"fmt"
	"regexp"
	"testing"

	"thingfabric.dev/go-fabric/internal/paritytest"
)

// The set of matter.js's TestCertificates.ts certificatesOwnSet stands for,
// and one certificate of it: its TLV and, for the root, its ASN1.
var (
	certificatesPinnedSet  = regexp.MustCompile(`(?s)"Matter 1\.2 Specification Certificates": \{(.*?)\n    \},`)
	certificatesPinnedCert = regexp.MustCompile(`(ROOT|ICAC|NOC): \{\s*TLV: Bytes\.fromHex\(\s*"([0-9a-f]+)",?\s*\),(?:\s*ASN1: Bytes\.fromHex\(\s*"([0-9a-f]+)")?`)
)

// TestCertificatesPinnedSetParityMatterJS reads that set from the matter.js
// checkout at the pin: every case that runs over the certificate sets holds
// for it too, and each of its certificates has the shape of its counterpart
// in certificatesOwnSet. Without the checkout it skips (paritytest.PinnedMatterJS).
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
}

// certificatesShape is what a certificate shares with one of the same
// shape: which fields, attributes and extensions it carries, in which order
// and of which length.
func certificatesShape(c *Certificate) string {
	e := c.Extensions
	return fmt.Sprintf("serial %d; algorithms %d %d %d; issuer %v; subject %v; key %d; signature %d; extensions %v, ca %t, path length %t, key usage %#x, extended %v, key identifiers %d %d, others %d",
		len(c.SerialNumber), c.SignatureAlgorithm, c.PublicKeyAlgorithm, c.EllipticCurveID, c.Issuer.Order, c.Subject.Order,
		len(c.PublicKey), len(c.Signature), e.Order, e.BasicConstraintsIsCA, e.BasicConstraintsHasPathLen, e.KeyUsage,
		e.ExtendedKeyUsage, len(e.SubjectKeyID), len(e.AuthorityKeyID), len(e.FutureExtensions))
}
