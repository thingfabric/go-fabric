// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package ca

// The certificates the CA issues: what stands in an RCAC, an ICAC and a NOC,
// their times, and their signature. How a certificate is written is
// secure/mattercert's.

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/asn1"
	"errors"
	"fmt"
	"io"
	"math/big"
	"time"

	"thingfabric.dev/go-fabric/secure/mattercert"
)

// The key purposes of a NOC, as matter.js's CA lists them
// (packages/protocol/src/certificate/CertificateAuthority.ts:313 at
// effbe2151).
const (
	keyPurposeServerAuth = 1
	keyPurposeClientAuth = 2
)

// matterEpochOffset is the Unix time of the Matter epoch, 2000-01-01
// 00:00:00 UTC (matter.js MATTER_EPOCH_OFFSET_S).
const matterEpochOffset int64 = 946684800

// yearSeconds is matter.js's year: 365 days (kinds/definitions/asn.ts:10).
const yearSeconds int64 = 365 * 24 * 60 * 60

// matterDate is the certificate time of t moved by years. Mirrors matter.js
// packages/protocol/src/certificate/kinds/definitions/asn.ts:18-22
// (jsToMatterDate) at effbe2151: Unix seconds, floored, minus the Matter
// epoch offset, plus the years; the X.520 non-well-defined date (a zero
// time here) encodes as 0. A result outside the 32-bit field is an error.
func matterDate(t time.Time, years int64) (uint32, error) {
	if t.IsZero() {
		return 0, nil
	}
	v := t.Unix() - matterEpochOffset + years*yearSeconds
	if v < 0 || v > int64(^uint32(0)) {
		return 0, fmt.Errorf("ca: certificate time %v%+d years is outside the Matter epoch range", t, years)
	}
	return uint32(v), nil
}

// authority is who signs a certificate: the root or the ICAC, by the attribute
// its name has and the id under it, its key and that key's identifier.
type authority struct {
	tag   mattercert.DNTag
	id    uint64
	key   crypto.Signer
	keyID []byte
}

// name is the authority as an issuer, and as the subject of its own
// certificate.
func (a authority) name() mattercert.DistinguishedName {
	return mattercert.DistinguishedName{{Tag: a.tag, ID: a.id}}
}

// issueCert issues the certificate number id to the subject with the public
// key pub, signed by a and valid from [NotBeforeYears] to [NotAfterYears]
// around now. A CA's key signs certificates and revocation lists; a node's
// signs, and authenticates it as client and as server.
func (c *CA) issueCert(a authority, id uint64, subject mattercert.DistinguishedName, pub []byte, isCA bool) ([]byte, error) {
	now := c.cfg.Clock.Now()
	notBefore, err := matterDate(now, NotBeforeYears)
	if err != nil {
		return nil, err
	}
	notAfter, err := matterDate(now, NotAfterYears)
	if err != nil {
		return nil, err
	}
	cert := &mattercert.Certificate{
		SerialNumber:       serialBytes(id),
		SignatureAlgorithm: mattercert.SigAlgoECDSAWithSHA256,
		Issuer:             a.name(),
		NotBefore:          uint64(notBefore),
		NotAfter:           uint64(notAfter),
		Subject:            subject,
		PublicKeyAlgorithm: mattercert.PubKeyAlgoEC,
		EllipticCurveID:    mattercert.CurvePrime256v1,
		PublicKey:          pub,
		Extensions: mattercert.CertificateExtensions{
			HasBasicConstraints: true, BasicConstraintsIsCA: isCA,
			HasKeyUsage: true, KeyUsage: mattercert.KeyUsageKeyCertSign | mattercert.KeyUsageCRLSign,
			HasSubjectKeyID: true, SubjectKeyID: KeyIdentifier(pub),
			HasAuthorityKeyID: true, AuthorityKeyID: a.keyID,
		},
	}
	if !isCA {
		cert.Extensions.KeyUsage = mattercert.KeyUsageDigitalSignature
		cert.Extensions.HasExtendedKeyUsage = true
		cert.Extensions.ExtendedKeyUsage = []uint8{keyPurposeClientAuth, keyPurposeServerAuth}
	}
	return signCert(cert, a.key, c.cfg.Rand)
}

// serialBytes is the certificate id as the TLV serial: the DER INTEGER
// content of the id (mattercert.SerialNumberContent), one 00 in front when
// the first byte has bit 7 set — 128 is 00 80, as connectedhomeip's CA
// writes it (ASN1Writer.cpp:73-93) and its converter copies it
// (CHIPCertToX509.cpp:503-506). matter.js writes the bare magnitude,
// Bytes.fromHex(toHex(id)) (CertificateAuthority.ts:228, :258, :299):
// 80 for 128, which a CHIP-SDK node rejects (issue 693).
// BD-Matter-CertSerialIsDERIntegerContent.
func serialBytes(id uint64) []byte {
	return mattercert.SerialNumberContent(new(big.Int).SetUint64(id))
}

// signCert signs cert with key and returns it as TLV. The signature is ECDSA
// over the SHA-256 of the certificate's X.509 form, as a node will rebuild it
// from the TLV ([mattercert.TBSToDER]); hence what is signed is the certificate
// read back from its bytes. It is verified under the key's Public(), for a
// host's signer the key [New] checked, before the certificate leaves the CA: a
// signer that signs with another key or over another digest fails the issue
// (review II, R2-P6-err-1855).
func signCert(cert *mattercert.Certificate, key crypto.Signer, rand io.Reader) ([]byte, error) {
	cert.Signature = make([]byte, 64)
	unsigned, err := mattercert.Encode(cert)
	if err != nil {
		return nil, fmt.Errorf("ca: encode: %w", err)
	}
	read, err := mattercert.Decode(unsigned)
	if err != nil {
		return nil, fmt.Errorf("ca: encoded certificate does not decode: %w", err)
	}
	der, err := mattercert.TBSToDER(read)
	if err != nil {
		return nil, fmt.Errorf("ca: TBS: %w", err)
	}
	digest := sha256.Sum256(der)
	asn, err := key.Sign(rand, digest[:], crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("ca: sign: %w", err)
	}
	if pub, ok := key.Public().(*ecdsa.PublicKey); !ok || !ecdsa.VerifyASN1(pub, digest[:], asn) {
		return nil, errSignatureDoesNotVerify
	}
	if cert.Signature, err = rawSignature(asn); err != nil {
		return nil, err
	}
	return mattercert.Encode(cert)
}

// errSignatureDoesNotVerify is a signature the signing key's Public()
// does not verify.
var errSignatureDoesNotVerify = errors.New("ca: sign: the signer's signature does not verify")

// rawSignature turns an ASN.1 ECDSA signature into the 64-byte r‖s form
// Matter certificates carry.
func rawSignature(asn []byte) ([]byte, error) {
	var sig struct{ R, S *big.Int }
	rest, err := asn1.Unmarshal(asn, &sig)
	if err != nil {
		return nil, fmt.Errorf("ca: signature: %w", err)
	}
	if len(rest) != 0 {
		return nil, errors.New("ca: signature: bytes after the ASN.1 sequence")
	}
	if sig.R.BitLen() > 256 || sig.S.BitLen() > 256 {
		return nil, errors.New("ca: signature: component exceeds 32 bytes")
	}
	out := make([]byte, 64)
	sig.R.FillBytes(out[:32])
	sig.S.FillBytes(out[32:])
	return out, nil
}
