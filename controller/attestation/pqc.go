// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"crypto/ecdsa"
	"crypto/mldsa"
	"crypto/x509"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/internal/forward"
)

// PQC Phase 1 lets a PAA and a PAI have an ML-DSA key, of parameter set 44 or
// 65, and any attestation certificate an ML-DSA signature; the key of a DAC
// stays EC P-256. It is matter.js's "pqc-phase-1" forward feature
// (packages/model/src/common/Specification.ts:95 at effbe2151), there over
// packages/general/src/crypto/MlDsa.ts and
// packages/protocol/src/certificate/kinds/ (AttestationCertificates.ts:14-63,
// CertificateSignature.ts at effbe2151). Here the standard library has the
// keys, the signatures and their RFC 9881 encodings (crypto/mldsa, crypto/x509
// of Go 1.27).
//
// The feature is off, as in matter.js: a certificate with ML-DSA in it is
// refused with [ErrMLDSAAttestationDisabled] unless internal/forward switches
// PQCPhase1 on, which only the module's tests do.
//
// Operational certificates (RCAC, ICAC, NOC) and CASE are not part of Phase 1
// and stay ECDSA P-256. In matter.js, too, only Paa/Pai/Dac.fromAsn1 admit
// ML-DSA (postQuantum, AttestationCertificates.ts:50-63).

// maxPQCDERCertificateSize is matter.js MAX_PQC_DER_CERTIFICATE_SIZE
// (kinds/common.ts:19), the size limit of an ML-DSA attestation
// certificate.
const maxPQCDERCertificateSize = 10240

// ErrMLDSAAttestationDisabled is not a verdict on the certificate: it has
// ML-DSA in it, and this build has PQC Phase 1 off. Mirrors matter.js
// MlDsaAttestationDisabledError (AttestationCertificates.ts:23-28).
var ErrMLDSAAttestationDisabled = errors.New("attestation: no ML-DSA in attestation certificates while PQC Phase 1 is off")

// KeyAlgorithm is a certificate key's algorithm — matter.js
// CertificateKeyAlgorithm (CertificateSignature.ts:32-38).
type KeyAlgorithm string

// The key algorithms of an attestation certificate.
const (
	KeyECDSAP256 KeyAlgorithm = "ECDSA-P256"
	KeyMLDSA44   KeyAlgorithm = "ML-DSA-44"
	KeyMLDSA65   KeyAlgorithm = "ML-DSA-65"
)

// keyStrength orders the key algorithms — STRENGTH
// (CertificateSignature.ts:50-54).
var keyStrength = map[KeyAlgorithm]int{KeyECDSAP256: 0, KeyMLDSA44: 1, KeyMLDSA65: 2}

// MayIssue compares the strengths of two keys, a PAI's with that of the PAA
// above it, equal being enough. Mirrors mayIssue
// (CertificateSignature.ts:46-54 at effbe2151).
func MayIssue(paa, pai KeyAlgorithm) bool { return keyStrength[pai] <= keyStrength[paa] }

// KeyAlgorithmOf is the algorithm of c's key: EC P-256, or ML-DSA-44 or
// -65 (matter.js publicKey, CertificatePublicKey CertificateSignature.ts:55-57); any other key is
// an error.
func KeyAlgorithmOf(c *x509.Certificate) (KeyAlgorithm, error) {
	if _, err := P256Key(c); err == nil {
		return KeyECDSAP256, nil
	}
	if k, ok := c.PublicKey.(*mldsa.PublicKey); ok {
		switch k.Parameters() {
		case mldsa.MLDSA44():
			return KeyMLDSA44, nil
		case mldsa.MLDSA65():
			return KeyMLDSA65, nil
		}
	}
	return "", fmt.Errorf("attestation: a %v key, want EC P-256 or ML-DSA (44, 65)", c.PublicKeyAlgorithm)
}

// usesMLDSA reports whether c carries an ML-DSA key or signature — the
// check of parseAttestationCertificate (AttestationCertificates.ts:56-61).
func usesMLDSA(c *x509.Certificate) bool {
	return c.PublicKeyAlgorithm == x509.MLDSA || c.SignatureAlgorithm == x509.MLDSA44 ||
		c.SignatureAlgorithm == x509.MLDSA65 || c.SignatureAlgorithm == x509.MLDSA87
}

// VerifyIssuedBy verifies c's signature with the key of its issuer —
// Certificate.verifySignature over verifyCertificateSignature
// (CertificateSignature.ts:101-120): an ecdsa-with-SHA256 signature needs
// an EC P-256 issuer key, an ML-DSA signature an issuer key of its
// parameter set (FIPS 204 with the empty context); any other signature
// algorithm, or a key of another algorithm than the signature's, is an
// error, as is a signature that does not verify. ML-DSA needs PQC Phase 1.
func VerifyIssuedBy(c, issuer *x509.Certificate) error {
	switch c.SignatureAlgorithm {
	case x509.ECDSAWithSHA256:
		key, ok := issuer.PublicKey.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("attestation: an ecdsa-with-SHA256 signature does not come from a %v key", issuer.PublicKeyAlgorithm)
		}
		if _, err := P256Key(issuer); err != nil {
			return err
		}
		return VerifySignedBy(c, key)
	case x509.MLDSA44, x509.MLDSA65:
		if !forward.Enabled(forward.PQCPhase1) {
			return ErrMLDSAAttestationDisabled
		}
		want := mldsa.MLDSA44()
		if c.SignatureAlgorithm == x509.MLDSA65 {
			want = mldsa.MLDSA65()
		}
		key, ok := issuer.PublicKey.(*mldsa.PublicKey)
		if !ok || key.Parameters() != want {
			return fmt.Errorf("attestation: a %v signature does not come from a %v key", c.SignatureAlgorithm, issuer.PublicKeyAlgorithm)
		}
		if err := mldsa.Verify(key, c.RawTBSCertificate, c.Signature, nil); err != nil {
			return fmt.Errorf("attestation: signature does not verify: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("attestation: signed with %v, want ecdsa-with-SHA256 or ML-DSA", c.SignatureAlgorithm)
	}
}
