// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

// The X.509 side of the trust store lives in internal/dclcert, which the
// offline snapshot shares (review finding #175): matter.js Paa.fromAsn1,
// Pai.fromAsn1, Certificate.parseAsn1Certificate and Pem.asDer. This file
// names the store's kinds and maps them onto it.

import (
	"math/big"

	"thingfabric.dev/go-fabric/internal/dclcert"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// Kind is the kind of a trust-store entry — DclCertificateService.
// CertificateKind (DclCertificateService.ts:2206).
type Kind string

// The kinds.
const (
	KindPAA      Kind = "PAA"
	KindCDSigner Kind = "CDSigner"
)

// trustCert is a parsed trust-store or CRL signer certificate.
type trustCert = dclcert.Cert

// parseCert is dclcert.Parse: Certificate.parseAsn1Certificate with
// requiredExtensions, authorityKeyIdentifier required unless paa.
func parseCert(der []byte, paa bool) (*trustCert, error) { return dclcert.Parse(der, paa) }

// parseTrustStoreCertificate is DclCertificateService.ts:57-61: a PAA as
// Paa.fromAsn1, a CD signer as Certificate.parseAsn1Certificate with the
// required extensions.
func parseTrustStoreCertificate(der []byte, kind Kind) (*trustCert, error) {
	return dclcert.Parse(der, kind == KindPAA)
}

// pemToDER is Pem.asDer for text (dclcert.PEMToDER).
func pemToDER(pem string) ([]byte, error) { return dclcert.PEMToDER(pem) }

// normalizeKeyID is #normalizeSubjectKeyId (dclcert.NormalizeKeyID).
func normalizeKeyID(s string) string { return dclcert.NormalizeKeyID(s) }

// serialContent is a certificate's serialNumber as matter.js keeps it: the
// DER INTEGER content (Certificate.ts:709 at effbe2151), mattercert.SerialNumberContent.
func serialContent(n *big.Int) []byte { return mattercert.SerialNumberContent(n) }

// hexUpper is Bytes.toHex(…).toUpperCase() (dclcert.HexUpper).
func hexUpper(b []byte) string { return dclcert.HexUpper(b) }
