// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/certificate/CdSigners.ts (matter.js) — pin lifts are followed function by function.

package attestation

// Whose signature makes a Certification Declaration believable. There are
// three kinds of signer, and a key of another kind, a PAA's or a PAI's for
// instance, is none:
//
//   - the five keys the CSA signs CDs with, built in ([KnownCDSigner]);
//   - the signer of the test CDs (connectedhomeip's
//     Chip-Test-CD-Signing-Cert.pem), built in and marked ([KnownCDSigner],
//     [IsTestCDSigner]); the caller applies its test policy;
//   - a key the ledger or the host's store gives, if the CSA's CD root issued
//     and signed its certificate ([VerifyCDSignerCertificate]).
//
// Mirrors matter.js packages/protocol/src/certificate/CdSigners.ts at
// 2fc8945be and chip, gCdSigningKeys and the keys chained to gCdRootCert
// (src/credentials/attestation_verifier/DefaultDeviceAttestationVerifier.cpp:95-270
// at 043d5633).

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"thingfabric.dev/go-fabric/internal/attestcert"
	secattestation "thingfabric.dev/go-fabric/secure/attestation"
)

// csaCDRootSKID names the CSA's CD root, which issues the certificates of the
// keys that sign CDs (CdSigners.ts:11-12 at 2fc8945be).
var csaCDRootSKID = mustHex("97E469D0C50414C26FC701F77E947739098DF6A5")

// csaCDRootPublicKey is that root's key (CdSigners.ts:14-17 at 2fc8945be).
var csaCDRootPublicKey = mustHex("04384a3ac3aa5dbecb720fe6211d3cad48626ff711a0a4929fadd860f8e277ffc0de1f3eb6337a34847b5a3a056ea8710e9377eeedee251703fdd9350125cb8e48")

// csaCDSigningKeys are the CSA's five keys, numbered 001 to 005 there, under
// the key identifier a CD names its signer by (CdSigners.ts:19-43 at
// 2fc8945be).
var csaCDSigningKeys = map[string]string{
	"FE343F959947763B61EE4539131338494FE67D8E": "04cdeee93e44f8b72be3d1a9c07e21968b9afff3b403f05e1669d7b1e5caee6fc7714b42e7e23695e92cd7635473a280ae688f37bb9489e11629b9b94ff7b09929",
	"DD04DB585B214C1C581587E6568DF487B6DDC701": "04031937e8f94251045df27457bb46253ee3754e8c12ae28557d8027b9d4c356d91b408cff32275017b25f8c8ba20516d5c83af2b724128013dfcc8f95d200a90b",
	"471035E7C04EAAA8BE7C4D4C13E3E4C20995A84B": "049f575cd5fdb7521f10a4df31f073912b614728f2d37f5b6b96bc2cbf7c0b119690577d555d21a09660a8b082a339ea530f7a812d8693b56fd764185fabcd32f5",
	"F68603A3692E981072419EA1E1AB3854BD7795D3": "047cfc8d8810a89cf4fa191778f2afec78f8517a97a3e57fc213bad888e3611e74ffb684bdeba8a68b25234a5c358f373bab9b6d304e1306dd7620a528d1161c0b",
	"637F2634AD62EAFE6AF662EFB96F6FD2FCBFFC2F": "04438a52c662a2a6d72647f95eb753136ee4ae0fdb3aa9c16931426b3d0867f9103ae7d7a1b887e9f813a6f26f76bbcda93593787c12778ca8f2975dc45a2042f9",
}

// The CSA's CD root is valid from 2022-07-07T19:28:04Z to
// 2122-06-13T19:28:04Z, here in seconds since 2000 (CdSigners.ts:45-47 at
// 2fc8945be).
const (
	csaCDRootNotBefore int64 = 710537284
	csaCDRootNotAfter  int64 = 3864137284
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// p256Point is an uncompressed EC P-256 point as an ECDSA key.
func p256Point(b []byte) *ecdsa.PublicKey {
	k, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b)
	if err != nil {
		panic(err)
	}
	return k
}

// isCSACDRoot reports whether c is a certificate of the CSA CD root's key.
// connectedhomeip compares the certificate's DER bytes
// (src/credentials/attestation_verifier/DefaultDeviceAttestationVerifier.cpp:273-276
// at 043d5633, IsCsaCdRootCert); the key also covers a certificate issued
// anew for it (BD-chip-Attestation-CDRootIsNoPAA).
func isCSACDRoot(c *x509.Certificate) bool {
	key, ok := c.PublicKey.(*ecdsa.PublicKey)
	return ok && key.Equal(p256Point(csaCDRootPublicKey))
}

// CDSigner is a trusted Certification Declaration signer — matter.js
// CdSigners.Signer (CdSigners.ts:64-74 at 2fc8945be).
type CDSigner struct {
	// PublicKey verifies the CD signature.
	PublicKey *ecdsa.PublicKey
	// IsTestSigner: everybody has the private key, so the signature proves
	// nothing about a product. [Validate] takes it on a CD of type test or
	// provisional only, and where the store does not accept test certificates
	// it is an error finding, for the policy to decide.
	IsTestSigner bool
}

// The test signer as this package's own trust anchor: copies taken at
// initialisation, so a later change to the exported secure/attestation test
// variables cannot move what this package trusts.
var (
	testCDSignerSKID  = mustHex("62fa823359acfaa9963e1cfa140addf504f37160")
	testCDSignerPoint = func() []byte {
		point, err := secattestation.TestCMSSignerPrivateKey.PublicKey.Bytes()
		if err != nil {
			panic(err)
		}
		if !bytes.Equal(secattestation.TestCMSSignerSKID, testCDSignerSKID) {
			panic("attestation: the test CD signer's subject key identifier moved")
		}
		return point
	}()
)

// KnownCDSigner looks skid up among the built-in signers, the five of the CSA
// and the test signer (CdSigners.known, CdSigners.ts:76-83 at 2fc8945be). Each
// call hands out its own key.
func KnownCDSigner(skid []byte) (CDSigner, bool) {
	if IsTestCDSigner(skid) {
		return CDSigner{PublicKey: p256Point(testCDSignerPoint), IsTestSigner: true}, true
	}
	if point, ok := csaCDSigningKeys[strings.ToUpper(hex.EncodeToString(skid))]; ok {
		return CDSigner{PublicKey: p256Point(mustHex(point))}, true
	}
	return CDSigner{}, false
}

// IsTestCDSigner is CdSigners.isTestSigner (CdSigners.ts:85-88 at
// 2fc8945be): skid names the Matter test CD signer.
func IsTestCDSigner(skid []byte) bool {
	return bytes.Equal(skid, testCDSignerSKID)
}

// VerifyCDSignerCertificate decides whether a certificate from the ledger or a
// store makes its key a CD signer, and returns that key, an EC P-256 one. The
// certificate has to have skid as its subject key identifier, and to be issued
// by the CSA's CD root: by the authority key identifier, by a signature the
// root's key verifies, and with a notBefore inside the root's validity. The
// root does not count as a signer. Whether the certificate is still valid is
// not asked, nor is chip's X.509 profile of the chain. Mirrors
// CdSigners.verifyCertificate (CdSigners.ts:90-136 at 2fc8945be).
func VerifyCDSignerCertificate(der, skid []byte) (*ecdsa.PublicKey, error) {
	c, err := attestcert.Parse(der, attestcert.KindCDSigner, false)
	if err != nil {
		return nil, err
	}
	x := c.X509
	switch {
	case !bytes.Equal(x.SubjectKeyId, skid):
		return nil, fmt.Errorf("attestation: the certificate is that of key %x, asked for was %x", x.SubjectKeyId, skid)
	case bytes.Equal(x.SubjectKeyId, csaCDRootSKID):
		return nil, errors.New("attestation: the CSA's CD root signs certificates, not declarations")
	case !bytes.Equal(x.AuthorityKeyId, csaCDRootSKID):
		return nil, fmt.Errorf("attestation: the issuer's key is %x, a CD signer's is the CSA's CD root %x", x.AuthorityKeyId, csaCDRootSKID)
	case c.NotBefore < csaCDRootNotBefore || c.NotBefore > csaCDRootNotAfter:
		return nil, errors.New("attestation: the CSA's CD root was not valid when the certificate began to be")
	}
	if err := VerifySignedBy(x, p256Point(csaCDRootPublicKey)); err != nil {
		return nil, fmt.Errorf("attestation: the CSA's CD root did not sign the certificate: %w", err)
	}
	return P256Key(x)
}

// lookupCDSigner is the validator's signer lookup (DeviceAttestationValidator.ts
// :507-510 at 2fc8945be): the built-in signers, then — with a trust store —
// what the store knows, which mirrors DclCertificateService.lookupCdSigner
// (dcl/DclCertificateService.ts:1014-1083 at 2fc8945be): a CSA-issued
// certificate, never the test signer, so a store's answer is no test
// signer.
func lookupCDSigner(ctx context.Context, store PAAStore, skid []byte) (CDSigner, bool) {
	if s, ok := KnownCDSigner(skid); ok {
		return s, true
	}
	if store == nil {
		return CDSigner{}, false
	}
	if k, ok := store.CDSigner(ctx, skid); ok && k != nil {
		return CDSigner{PublicKey: k}, true
	}
	return CDSigner{}, false
}
