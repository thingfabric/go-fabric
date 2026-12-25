// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

// What the validator reads of a certificate beside the parse by role, which
// is internal/attestcert's.

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/attestcert"
)

// MatterIDs reads the vendor and product id of the subject DN by
// matter.js's rule for a parse without acceptMalformedVidPid (effbe2151;
// the rule is attestcert.MatterIDsOfRaw's).
func MatterIDs(c *x509.Certificate) (vid *datatype.VendorID, pid *uint16, err error) {
	return attestcert.MatterIDsOfRaw(c.RawSubject)
}

// IssuerMatterIDs reads the vendor and product id of the issuer DN the
// same way — matter.js parses the issuer with parseSubjectOrIssuer too
// (Certificate.ts:729 at effbe2151), so a DAC whose PAI carries its vendor
// id only in a `Mvid:` commonName still names its issuer's vendor
// (CertificatesTest.ts:345-350, the Nuki DAC).
func IssuerMatterIDs(c *x509.Certificate) (vid *datatype.VendorID, pid *uint16, err error) {
	return attestcert.MatterIDsOfRaw(c.RawIssuer)
}

// P256Key is the certificate's key when it is EC P-256 — matter.js's
// "ECDSA-P256" key algorithm (kinds/CertificateSignature.ts:55-57).
func P256Key(c *x509.Certificate) (*ecdsa.PublicKey, error) { return attestcert.P256Key(c) }

// VerifySignedBy reports whether the certificate's ecdsa-with-SHA256
// signature over its TBS DER verifies with key. Mirrors matter.js
// verifyCertificateSignature for an ECDSA P-256 signer
// (kinds/CertificateSignature.ts:101-120 at effbe2151).
func VerifySignedBy(c *x509.Certificate, key *ecdsa.PublicKey) error {
	if c.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		return fmt.Errorf("attestation: signed with %v, want ecdsa-with-SHA256", c.SignatureAlgorithm)
	}
	digest := sha256.Sum256(c.RawTBSCertificate)
	if !ecdsa.VerifyASN1(key, digest[:], c.Signature) {
		return errors.New("attestation: signature does not verify")
	}
	return nil
}
