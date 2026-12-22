// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package attestation_test

import (
	"bytes"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/internal/forward"
	"thingfabric.dev/go-fabric/parity"
)

// annexHFile is matter.js's module of the nine example certificates.
const annexHFile = "packages/protocol/test/certificate/PqcAnnexHCertificates.ts"

// annexHEntry is one certificate of annexHFile: its name and its PEM block.
var annexHEntry = regexp.MustCompile("(?s)(\\w+): `(-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----)`")

// annexHCerts reads the certificates of annexHFile from the matter.js
// checkout at $MATTERJS_DIR, at the pin of parity/schema.json; missing says
// what is not there when it cannot.
func annexHCerts(t *testing.T) (ders map[string][]byte, missing string) {
	t.Helper()
	dir := os.Getenv("MATTERJS_DIR")
	if dir == "" {
		return nil, "MATTERJS_DIR is not set"
	}
	var s struct {
		Matter struct {
			SourceCommit string `json:"sourceCommit"`
		} `json:"matter"`
	}
	if err := json.Unmarshal(parity.SchemaJSON(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Matter.SourceCommit == "" {
		t.Fatal("parity/schema.json carries no matter.sourceCommit")
	}
	if err := exec.CommandContext(t.Context(), "git", "-C", dir, "cat-file", "-e", s.Matter.SourceCommit+"^{commit}").Run(); err != nil { //nolint:gosec // a git read of the pinned commit
		return nil, fmt.Sprintf("%s does not hold the pin %s: %v", dir, s.Matter.SourceCommit, err)
	}
	src, err := exec.CommandContext(t.Context(), "git", "-C", dir, "show", s.Matter.SourceCommit+":"+annexHFile).Output() //nolint:gosec // as above
	if err != nil {
		t.Fatalf("read %s at the pin: %v", annexHFile, err)
	}
	ders = map[string][]byte{}
	for _, m := range annexHEntry.FindAllSubmatch(src, -1) {
		block, _ := pem.Decode(m[2])
		if block == nil {
			t.Fatalf("%s: no PEM", m[1])
		}
		ders[string(m[1])] = block.Bytes
	}
	return ders, ""
}

// TestPqcAnnexHCertificatesParityMatterJS holds the certificates the PQC
// tests mint (attestation.PQCExamples) to the nine matter.js's tests read:
// the same names, the same shape, and the same verdicts in every case that
// takes a certificate. Without the checkout it skips; under
// GOFABRIC_MATTERJS_REQUIRED (make pqc-examples-check, in make ci-net) it
// fails.
func TestPqcAnnexHCertificatesParityMatterJS(t *testing.T) {
	ders, missing := annexHCerts(t)
	if missing != "" {
		if os.Getenv("GOFABRIC_MATTERJS_REQUIRED") != "" {
			t.Fatalf("GOFABRIC_MATTERJS_REQUIRED is set, but there is no matter.js checkout to read: %s", missing)
		}
		t.Skipf("not run, no matter.js checkout to read: %s; make pqc-examples-check runs it", missing)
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
	defer forward.Enable(forward.PQCPhase1)()
	pqcMlDsaCertCases(t, certs)
	pqcParsingCases(t, certs)
}

// pqcShape is what an example certificate shares with its counterpart: all
// but the serial number, the validity, the key, the key identifiers' values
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
	slices.Sort(extensions)
	return fmt.Sprintf("version %d\nissuer %x\nsubject %x\nkey %v, %d bytes\nsignature %v, %d bytes\nissuer's subject %t, issuer's key identifier %t\n%s",
		c.Version, c.RawIssuer, c.RawSubject, c.PublicKeyAlgorithm, len(c.RawSubjectPublicKeyInfo), c.SignatureAlgorithm, len(c.Signature),
		bytes.Equal(c.RawIssuer, issuer.RawSubject), bytes.Equal(c.AuthorityKeyId, issuer.SubjectKeyId), strings.Join(extensions, "\n"))
}
