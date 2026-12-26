// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package attestcert parses an attestation certificate by its role: a DAC, a
// PAI, a PAA or a CD signer, each with the extensions and the profile
// matter.js asks of it (Certificate.parseAsn1Certificate and
// Paa/Pai/Dac.fromAsn1, packages/protocol/src/certificate/kinds/Certificate.ts
// and AttestationCertificates.ts at effbe2151), on top of crypto/x509's
// parser. The profile is profile.go.
//
// Device attestation (controller/attestation) and the authentication of a CRL
// signer (controller/dcl) hold a certificate to the same rules, so the one
// parser lies below both. It is module-internal.
package attestcert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/attestids"
	"thingfabric.dev/go-fabric/internal/der"
	"thingfabric.dev/go-fabric/internal/forward"
)

// maxDERSize is matter.js MAX_DER_CERTIFICATE_SIZE
// (kinds/common.ts:13), the limit of a traditional certificate
// (Certificate.ts:650-655, :789-794 at 2fc8945be, MAX_DER_CERTIFICATE_SIZE).
const maxDERSize = 600

// maxPQCDERSize is matter.js MAX_PQC_DER_CERTIFICATE_SIZE
// (kinds/common.ts:19), the size limit of an ML-DSA attestation
// certificate.
const maxPQCDERSize = 10240

// ErrMLDSADisabled is not a verdict on the certificate: it has ML-DSA in it,
// and this build has PQC Phase 1 off. Mirrors matter.js
// MlDsaAttestationDisabledError (AttestationCertificates.ts:23-28).
var ErrMLDSADisabled = errors.New("attestation: no ML-DSA in attestation certificates while PQC Phase 1 is off")

// MatterEpochOffset is matter.js MATTER_EPOCH_OFFSET_S, the Unix time of
// 2000-01-01T00:00:00Z.
const MatterEpochOffset int64 = 946684800

// NonWellDefined is X520.NON_WELL_DEFINED_DATE, 99991231235959Z, which
// matter.js reads as 0 (Certificate.ts:609-613).
var NonWellDefined = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

// Cert is a parsed attestation certificate.
type Cert struct {
	X509      *x509.Certificate
	VendorID  *datatype.VendorID // nil when the DN carries none
	ProductID *uint16
	NotBefore int64 // Matter epoch seconds, 0 for the non-well-defined date
	NotAfter  int64
}

// Parse is Paa/Pai/Dac.fromAsn1 (kinds/AttestationCertificates.ts:50-233
// at 2fc8945be): the DER parse with the size limit and the required
// extensions of the kind, the Matter vendor and product id of the subject,
// the validity in Matter epoch seconds; a DAC's key is EC P-256 (the Dac
// constructor, :235-247 at 2fc8945be), and a DAC or PAI is held to its
// profile (:107-196 at 2fc8945be), a violation being a [*ProfileError]. It
// parses with PQC Phase 1's size limit (parseAttestationCertificate,
// :50-63 at 2fc8945be); a traditional certificate stays bound to 600 bytes,
// and one that uses ML-DSA while the feature is off is
// [ErrMLDSADisabled]. The PAA profile is not checked.
//
// acceptProfileViolation is AttestationParseOptions.acceptProfileViolation
// (AttestationCertificates.ts:29-48 at 2fc8945be): no profile check, and basic constraints not
// required of a PAA either; key usage and the key identifiers stay
// required, as a certificate without them is unusable.
func Parse(raw []byte, kind Kind, acceptProfileViolation bool) (*Cert, error) {
	if len(raw) > maxPQCDERSize {
		return nil, fmt.Errorf("attestation: the certificate is too long: %d bytes, at most %d", len(raw), maxPQCDERSize)
	}
	c, err := x509.ParseCertificate(raw)
	if err != nil {
		// crypto/x509 refuses a certificate that carries an extension
		// twice (RFC 5280 §4.2) or a version field above 2, which
		// matter.js parses and refuses in the DAC and PAI profile
		// (assertCommonProfile, AttestationCertificates.ts:122-129 at
		// 2fc8945be) — after the required extensions of the parse
		// (Certificate.ts:589-593), which come first here too.
		if (kind == KindDAC || kind == KindPAI) && !acceptProfileViolation && CheckValidityForm(raw) == nil {
			if enc, encErr := ReadEncoding(raw); encErr == nil {
				if reqErr := checkRequiredExtensions(kind, false, &enc); reqErr != nil {
					return nil, reqErr
				}
				if !enc.isV3() || enc.hasDuplicateSingleExtension() {
					return nil, assertCommonProfile(kind, &enc)
				}
			}
		}
		return nil, err
	}
	// The issuer's and the subject's vendor and product id are read as
	// the DER parse reads them, issuer first and the validity between them,
	// before the required extensions and the traditional size limit
	// (Certificate.ts:707, :714-715, :718, :770, :790 at 2fc8945be) and before the ML-DSA check of
	// parseAttestationCertificate (AttestationCertificates.ts:56-61).
	if _, _, err := MatterIDsOfRaw(c.RawIssuer); err != nil {
		return nil, err
	}
	if err := CheckValidityForm(raw); err != nil {
		return nil, err
	}
	vid, pid, err := MatterIDsOfRaw(c.RawSubject)
	if err != nil {
		return nil, err
	}
	switch {
	case usesMLDSA(c) && !forward.Enabled(forward.PQCPhase1):
		return nil, fmt.Errorf("%w: this certificate uses %v", ErrMLDSADisabled, c.SignatureAlgorithm)
	case !usesMLDSA(c) && len(raw) > maxDERSize:
		return nil, fmt.Errorf("attestation: the certificate is too long: %d bytes, at most %d", len(raw), maxDERSize)
	}
	enc, err := ReadEncoding(raw)
	if err != nil {
		return nil, err
	}
	if err := checkRequiredExtensions(kind, acceptProfileViolation, &enc); err != nil {
		return nil, err
	}
	// A PAA or CD signer below v3 carries no extensions crypto/x509 reads
	// (RFC 5280 §4.1.2.9), so its key identifiers would stay empty and the
	// chain fail later with a misleading mismatch; refuse it here. A DAC or
	// PAI gets the profile's version rule below.
	if (kind == KindPAA || kind == KindCDSigner) && !enc.isV3() {
		return nil, fmt.Errorf("attestation: %s is no X.509 v3 certificate, its version field (v3 is 2) reads %s", kind, enc.Version)
	}
	a := &Cert{X509: c, VendorID: vid, ProductID: pid, NotBefore: matterTime(c.NotBefore), NotAfter: matterTime(c.NotAfter)}
	switch kind {
	case KindDAC:
		if _, err := P256Key(c); err != nil {
			return nil, fmt.Errorf("attestation: the DAC's key is no EC P-256 key: %w", err)
		}
		if !acceptProfileViolation {
			err = assertDacProfile(&enc)
		}
	case KindPAI:
		if !acceptProfileViolation {
			err = assertPaiProfile(&enc)
		}
	case KindPAA, KindCDSigner:
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// CheckValidityForm refuses a certificate whose notBefore or notAfter is in no
// form RFC 5280 §4.1.2.5 allows ([der.Time]). crypto/x509 takes a UTCTime
// without seconds and either type with a zone offset, so the times are read
// again beside it. The error is no [*ProfileError]: the certificate does not
// parse.
//
// Mirrors matter.js packages/protocol/src/certificate/kinds/Certificate.ts:
// 710-715 and :601-607 at 2fc8945be (parseAsn1Certificate, parseDate).
func CheckValidityForm(raw []byte) error {
	cert, err := DecodeDER(raw)
	if err != nil {
		return err
	}
	if len(cert.Elements) < 1 {
		return errors.New("attestation: invalid certificate structure")
	}
	tbs := cert.Elements[0].Elements
	// Serial, signature algorithm and issuer stand before the validity, and a
	// version before them where the certificate states one.
	idx := 3
	if len(tbs) > 0 && tbs[0].Tag == 0xa0 {
		idx++
	}
	if idx >= len(tbs) || len(tbs[idx].Elements) != 2 {
		return errors.New("attestation: invalid validity structure")
	}
	for i, field := range []string{"notBefore", "notAfter"} {
		if _, err := der.Time(&tbs[idx].Elements[i]); err != nil {
			return fmt.Errorf("attestation: invalid certificate %s: %w", field, err)
		}
	}
	return nil
}

// matterTime is Certificate.ts:609-616 at 2fc8945be (parseDate): 0 for the
// non-well-defined date, else Matter epoch seconds.
func matterTime(t time.Time) int64 {
	if t.Equal(NonWellDefined) {
		return 0
	}
	return t.Unix() - MatterEpochOffset
}

// MatterIDsOfRaw is the vendor and product id of one DN, given as its DER, by
// the rule of [attestids.FromRawName] without acceptMalformed. An id attribute
// that is malformed or there twice is a [*ProfileError], matter.js's
// CertificateProfileError; a malformed commonName fallback is an ordinary
// error. The values are read from their content bytes whatever their string
// tag.
func MatterIDsOfRaw(raw []byte) (vid *datatype.VendorID, pid *uint16, err error) {
	vid, pid, err = attestids.FromRawName(raw, false)
	if errors.Is(err, attestids.ErrMalformedAttribute) {
		return nil, nil, &ProfileError{msg: err.Error()}
	}
	return vid, pid, err
}

// P256Key is the certificate's key when it is EC P-256 — matter.js's
// "ECDSA-P256" key algorithm (kinds/CertificateSignature.ts:55-57).
func P256Key(c *x509.Certificate) (*ecdsa.PublicKey, error) {
	k, ok := c.PublicKey.(*ecdsa.PublicKey)
	if !ok || k.Curve != elliptic.P256() {
		return nil, errors.New("attestation: public key is not EC P-256")
	}
	return k, nil
}

// usesMLDSA reports whether c carries an ML-DSA key or signature — the
// check of parseAttestationCertificate (AttestationCertificates.ts:56-61).
func usesMLDSA(c *x509.Certificate) bool {
	return c.PublicKeyAlgorithm == x509.MLDSA || c.SignatureAlgorithm == x509.MLDSA44 ||
		c.SignatureAlgorithm == x509.MLDSA65 || c.SignatureAlgorithm == x509.MLDSA87
}

// DERMaxNodes bounds the nodes one decode builds: half the largest input
// read, an ML-DSA attestation certificate of maxPQCDERSize bytes — every
// element spends at least two bytes, so no input within that size reaches it.
const DERMaxNodes = maxPQCDERSize / 2

// decoder is the bounded DER decoder of the attestation documents
// (internal/der): DER as encoding/asn1 reads it (der.Strict), no deeper than
// der.DefaultMaxDepth levels — a certificate or a Certification Declaration
// nests far less — and at most DERMaxNodes nodes.
var decoder = der.Decoder{Rules: der.Strict, MaxDepth: der.DefaultMaxDepth, MaxNodes: DERMaxNodes}

// DecodeDER decodes one DER element of a certificate or a Certification
// Declaration and, for a constructed one, its children.
func DecodeDER(b []byte) (der.Node, error) {
	return decoder.Decode(b)
}
