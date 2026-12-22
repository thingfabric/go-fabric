// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package dclcert is the X.509 side of the DCL trust store, shared by the
// commissioner's online store (controller/dcl) and the offline snapshot
// (controller/dcl/snapshot, its loader, and its refresh in
// internal/dclfetch): what matter.js Paa.fromAsn1, Pai.fromAsn1 and
// Certificate.parseAsn1Certificate (packages/protocol/src/certificate/
// kinds/AttestationCertificates.ts:83-89, :207-214
// (parseAttestationCertificate :51-63), Certificate.ts at effbe2151) read
// of a trust-store, CRL signer or CD signer certificate, on crypto/x509,
// and Pem.asDer for the PEM the ledger returns. The subject's ids, the
// P-256 key and the signature check are controller/attestation's
// (MatterIDs, P256Key, VerifySignedBy).
//
// It is module-internal (review finding #175): the helpers serve the
// module's own store, snapshot and maintainer tool, not an embedder.
package dclcert

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
)

// MaxDERSize is MAX_DER_CERTIFICATE_SIZE (kinds/common.ts:13),
// the limit Certificate.parseAsn1Certificate applies to a certificate
// without ML-DSA (Certificate.ts:672-677, :811-816).
const MaxDERSize = 600

// Cert is a parsed trust-store or CRL signer certificate.
type Cert struct {
	X509      *x509.Certificate
	VendorID  *datatype.VendorID
	ProductID *uint16
}

// Parse is Certificate.parseAsn1Certificate with requiredExtensions:
// the size limit, the DER parse and basicConstraints, keyUsage,
// subjectKeyIdentifier and — unless paa — authorityKeyIdentifier
// (Certificate.ts:431-433, :589-593), then the subject's Matter vendor and
// product id (attestation.MatterIDs; Certificate.ts:341-353, :377-381 at
// effbe2151).
func Parse(der []byte, paa bool) (*Cert, error) {
	if len(der) > MaxDERSize {
		return nil, fmt.Errorf("dcl: DER certificate of %d bytes exceeds the %d byte limit", len(der), MaxDERSize)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	if !c.BasicConstraintsValid || c.KeyUsage == 0 || len(c.SubjectKeyId) == 0 || !paa && len(c.AuthorityKeyId) == 0 {
		return nil, errors.New("dcl: Missing required extensions in certificate") //nolint:staticcheck // matter.js's message
	}
	t := &Cert{X509: c}
	if t.VendorID, t.ProductID, err = attestation.MatterIDs(c); err != nil {
		return nil, err
	}
	return t, nil
}

// PEMToDER is Pem.asDer for text (packages/general/src/crypto/Pem.ts:
// 35-73): the base64 between the first "-----BEGIN " line and the next
// "-----END " line, whitespace removed — a certificate the ledger returns
// PEM encoded (dcl.Certificate.PEMCert).
func PEMToDER(pem string) ([]byte, error) {
	lines := strings.Split(pem, "\n")
	start := 0
	for start < len(lines) && !strings.HasPrefix(lines[start], "-----BEGIN ") {
		start++
	}
	if start >= len(lines) {
		return nil, errors.New("dcl: No BEGIN line in PEM file") //nolint:staticcheck // matter.js's message
	}
	end := start + 1
	for end < len(lines) && !strings.HasPrefix(lines[end], "-----END ") {
		end++
	}
	if end >= len(lines) {
		return nil, errors.New("dcl: No END line in PEM file") //nolint:staticcheck // matter.js's message
	}
	b64 := strings.Join(strings.Fields(strings.Join(lines[start+1:end], "")), "")
	der, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("Error in PEM base64 encoding: %w", err) //nolint:staticcheck // matter.js's message
	}
	return der, nil
}

// ErrSKIDMismatch is a certificate whose own subject key identifier is not
// the one its source states for it.
var ErrSKIDMismatch = errors.New("dcl: subject key identifier mismatch")

// CheckTrustStore is #parseAndCheckSkid (DclCertificateService.ts:
// 507-531) for a source outside the store, a snapshot: der parses as a
// PAA (paa) or a CD signer (Parse; DclCertificateService.ts:57-61) and
// carries statedSKID — hex, colons allowed, any case — as its own subject
// key identifier, else [ErrSKIDMismatch]. It returns the parsed
// certificate.
func CheckTrustStore(der []byte, paa bool, statedSKID string) (*x509.Certificate, error) {
	c, err := Parse(der, paa)
	if err != nil {
		return nil, err
	}
	if derived, stated := HexUpper(c.X509.SubjectKeyId), NormalizeKeyID(statedSKID); derived != stated {
		return nil, fmt.Errorf("%w: entry=%s der-derived=%s", ErrSKIDMismatch, stated, derived)
	}
	return c.X509, nil
}

// NormalizeKeyID is #normalizeSubjectKeyId (DclCertificateService.ts:
// 383-388): uppercase hex without colons.
func NormalizeKeyID(s string) string { return strings.ToUpper(strings.ReplaceAll(s, ":", "")) }

// HexUpper is Bytes.toHex(…).toUpperCase().
func HexUpper(b []byte) string { return strings.ToUpper(hex.EncodeToString(b)) }
