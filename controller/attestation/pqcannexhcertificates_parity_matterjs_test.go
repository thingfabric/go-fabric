// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation_test

import (
	"bytes"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/internal/forward"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// annexHFile is matter.js's module of the nine example certificates.
const annexHFile = "packages/protocol/test/certificate/PqcAnnexHCertificates.ts"

// annexHEntry is one certificate of annexHFile: its name and its PEM block.
var annexHEntry = regexp.MustCompile("(?s)(\\w+): `(-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----)`")

// TestPqcAnnexHCertificatesParityMatterJS holds the certificates the PQC
// tests mint (attestation.PQCExamples) to the nine matter.js's tests read:
// the same names, the same shape, and the same verdicts in every case that
// takes a certificate. Without the checkout it skips; under
// GOFABRIC_MATTERJS_REQUIRED (make pinned-examples-check, in make ci-net) it
// fails.
func TestPqcAnnexHCertificatesParityMatterJS(t *testing.T) {
	src, missing, err := paritytest.PinnedMatterJS(t.Context(), annexHFile)
	if err != nil {
		t.Fatal(err)
	}
	if missing != "" {
		t.Skipf("not run, no matter.js checkout to read: %s; make pinned-examples-check runs it", missing)
	}
	ders := map[string][]byte{}
	for _, m := range annexHEntry.FindAllSubmatch(src, -1) {
		block, _ := pem.Decode(m[2])
		if block == nil {
			t.Fatalf("%s: no PEM", m[1])
		}
		ders[string(m[1])] = block.Bytes
	}
	names := make([]string, 0, len(attestation.PQCExamples))
	for _, a := range attestation.PQCExamples {
		names = append(names, a.Name)
	}
	slices.Sort(names)
	if theirs := slices.Sorted(maps.Keys(ders)); !slices.Equal(theirs, names) {
		t.Fatalf("matter.js has %v, attestation.PQCExamples %v", theirs, names)
	}
	certs := func(t *testing.T, name string) *x509.Certificate {
		t.Helper()
		c, err := x509.ParseCertificate(ders[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return c
	}
	for _, a := range attestation.PQCExamples {
		t.Run("shape of "+a.Name, func(t *testing.T) {
			ours := pqcShape(attestation.PQCExample(t, a.Name), attestation.PQCExample(t, a.Issuer))
			if theirs := pqcShape(certs(t, a.Name), certs(t, a.Issuer)); ours != theirs {
				t.Fatalf("minted:\n%s\nmatter.js:\n%s", ours, theirs)
			}
		})
	}
	pqcFeatureOffCases(t, certs)
	t.Run("rejects ML-DSA certificates where only traditional certificates are allowed", func(t *testing.T) {
		attestation.PQCFeatureOffParse(t, certs(t, "paiMlDsa44ByPaaMlDsa44").Raw)
	})
	defer forward.Enable(forward.PQCPhase1)()
	pqcMlDsaCertCases(t, certs)
	pqcParsingCases(t, certs)
	pqcIssuerKeyCases(t, certs)
}

// pqcShape is what an example certificate shares with its counterpart, the
// order of the extensions included: all but the serial number, the validity, the key, the key identifiers' values
// and the signature.
func pqcShape(c, issuer *x509.Certificate) string {
	extensions := make([]string, 0, len(c.Extensions))
	for _, e := range c.Extensions {
		value := hex.EncodeToString(e.Value)
		if e.Id.String() == "2.5.29.14" || e.Id.String() == "2.5.29.35" { // the key identifiers
			value = fmt.Sprintf("%d bytes", len(e.Value))
		}
		extensions = append(extensions, fmt.Sprintf("%s critical=%t %s", e.Id, e.Critical, value))
	}
	return fmt.Sprintf("version %d\nissuer %x\nsubject %x\nkey %v, %d bytes\nsignature %v, %d bytes\nissuer's subject %t, issuer's key identifier %t\n%s",
		c.Version, c.RawIssuer, c.RawSubject, c.PublicKeyAlgorithm, len(c.RawSubjectPublicKeyInfo), c.SignatureAlgorithm, len(c.Signature),
		bytes.Equal(c.RawIssuer, issuer.RawSubject), bytes.Equal(c.AuthorityKeyId, issuer.SubjectKeyId), strings.Join(extensions, "\n"))
}
