// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

// TBS-DER reconstruction for Matter operational certificates.
//
// Per Matter Core Spec §6.5 the operational certificates ride on the
// wire as Matter-TLV but are *signed over their X.509 DER form*. The
// matter.js reference implementation (Noc.ts:190, Icac.ts:161, Rcac.ts:135
// under packages/protocol/src/certificate/kinds) calls
// `verifyEcdsa(issuerKey, this.asUnsignedDer(), this.signature)` —
// `asUnsignedDer()` converts the in-memory cert back to ASN.1 DER and
// hashes that. Hashing the raw TLV (our previous approach) only works
// for our own self-issued test certs; the certificates of Apple, Google, Amazon
// and SmartThings in matter.js's fixtures
// (packages/protocol/test/certificate/TestCertificates.ts:48-128 at effbe2151)
// are signed over the DER form, so their signatures do not validate against a
// TLV-derived hash.
//
// This file rebuilds the X.509 TBSCertificate (ASN.1 SEQUENCE) bytes
// from a decoded Matter [Certificate] and returns them ready for
// SHA-256 + ECDSA verification.

import (
	"crypto/elliptic"
	"encoding/asn1"
	"fmt"
	"time"
)

// matterEpochUTCSeconds is the Matter epoch (2000-01-01T00:00:00Z)
// expressed in Unix seconds. Matter cert NotBefore / NotAfter fields
// are unsigned-uint32 second offsets from this epoch (§6.5.7).
const matterEpochUTCSeconds int64 = 946684800

// matterEpochToTime converts a Matter epoch timestamp into a Go
// time.Time. matterToJsDate in matter.js does the same.
func matterEpochToTime(matterSecs uint64) time.Time {
	if matterSecs == 0 {
		// Per Matter §6.5.7 NotAfter = 0 means "no well-defined
		// expiration"; X.509 encodes that as 99991231235959Z (RFC
		// 5280 §4.1.2.5).
		return time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	// matterSecs comes straight off the wire — Decode stores the TLV
	// integer unchanged and bounds only the ordering of NotBefore /
	// NotAfter, not their magnitude — so this addition is reachable with
	// an attacker-chosen value and can overflow int64. The conversion is
	// suppressed rather than range-checked because every wrapped result
	// is fail-closed downstream: a value near 2^63 lands on a year
	// encoding/asn1 refuses to encode, so asn1.Marshal in [TBSToDER]
	// returns an error, and a value that wraps onto a representable date
	// only changes the DER bytes VerifySignature hashes, which makes the
	// issuer signature fail to verify. Validity is never decided here —
	// checkValidity (verify.go) compares the raw uint64 fields.
	//nolint:gosec // G115: see above; the overflow is reachable but cannot widen acceptance.
	return time.Unix(matterEpochUTCSeconds+int64(matterSecs), 0).UTC()
}

// Matter Subject DN OIDs (Matter Core §6.5.6.1 "Distinguished Name
// Encoding"): 1.3.6.1.4.1.37244.1.1 to .1.7 (matter.js
// packages/protocol/src/certificate/kinds/definitions/asn.ts:95-113).
var (
	oidMatterNodeID      = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 1}
	oidMatterICACID      = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 3}
	oidMatterRCACID      = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 4}
	oidMatterFabricID    = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 5}
	oidMatterCASEAuthTag = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 6}
	oidMatterVVSID       = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 7}
	// oidMatterFirmwareSigningID is matter-firmware-signing-id (matter.js
	// definitions/asn.ts:98-99 at effbe2151).
	oidMatterFirmwareSigningID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 1, 2}
	// oidDomainComponent is domainComponent (0.9.2342.19200300.100.1.25),
	// an IA5String — matter.js X520.DomainComponent.
	oidDomainComponent = asn1.ObjectIdentifier{0, 9, 2342, 19200300, 100, 1, 25}

	oidEcdsaWithSHA256 = asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}
	oidEcPublicKey     = asn1.ObjectIdentifier{1, 2, 840, 10045, 2, 1}
	oidPrime256v1      = asn1.ObjectIdentifier{1, 2, 840, 10045, 3, 1, 7}
)

// TBSToDER reconstructs the X.509 TBSCertificate bytes for c: the bytes
// a CHIP-SDK node hashes to check c's signature. The TLV serial is copied
// verbatim into the INTEGER, as connectedhomeip converts it
// (CHIPCertToX509.cpp:503-506); matter.js instead re-encodes it as an
// unsigned value (DerCodec.ts:385-398), which differs only for a serial
// that is not canonical ([SerialNumberIsCanonical]) and which the
// signature check also accepts, once ([VerifySignature]). For canonical
// serials — every certificate a conformant issuer writes — both are the
// same bytes. BD-Matter-CertSerialIsDERIntegerContent.
func TBSToDER(c *Certificate) ([]byte, error) {
	if len(c.TBSDER) > 0 {
		return append([]byte(nil), c.TBSDER...), nil
	}
	return tbsDERWithSerial(c, c.SerialNumber)
}

// tbsDERWithSerial is the TBS of c rebuilt with serial as the content of
// its serialNumber INTEGER.
func tbsDERWithSerial(c *Certificate, serial []byte) ([]byte, error) {
	tbs, err := buildTBS(c, serial)
	if err != nil {
		return nil, err
	}
	out, err := asn1.Marshal(tbs)
	if err != nil {
		return nil, fmt.Errorf("matter cert: TBS asn1.Marshal: %w", err)
	}
	return out, nil
}

// rdnAttribute is one (OID, string value) pair; the value carries its own
// ASN.1 string type (UTF8String, PrintableString or IA5String). It
// marshals as the AttributeTypeAndValue SEQUENCE described in RFC 5280
// §4.1.2.4.
type rdnAttribute struct {
	Type  asn1.ObjectIdentifier
	Value asn1.RawValue
}

// x520AttributeTypes are the 2.5.4.n attribute types of the DN TLV tags
// 1-15 in tag order: commonName, surName, serialNumber, countryName,
// localityName, stateOrProvinceName, organizationName,
// organizationalUnitName, title, name, givenName, initials,
// generationQualifier, dnQualifier, pseudonym. Mirrors matter.js
// packages/general/src/crypto/X520.ts:46-75 at effbe2151.
var x520AttributeTypes = [...]int{3, 4, 5, 6, 7, 8, 10, 11, 12, 41, 42, 43, 44, 46, 65}

// standardDNAttribute maps a standard X.520 DN TLV tag to its OID and its
// ASN.1 string tag: 1-15 are 2.5.4.n as UTF8String, 16 is domainComponent
// as IA5String, 129-143 are the attributes 1-15 as PrintableString; ok is
// false for any other tag. Mirrors matter.js
// packages/protocol/src/certificate/kinds/DistinguishedName.ts:489-583 at
// effbe2151 (distinguishedNameToAsn1 and rdnToAsn1 with the X520 encoders,
// packages/general/src/crypto/X520.ts:28-79).
func standardDNAttribute(tag DNTag) (oid asn1.ObjectIdentifier, asn1Tag int, ok bool) {
	switch {
	case tag == dnStandardLast:
		return oidDomainComponent, asn1.TagIA5String, true
	case tag >= dnStandardFirst && tag < dnStandardLast:
		return asn1.ObjectIdentifier{2, 5, 4, x520AttributeTypes[tag-dnStandardFirst]}, asn1.TagUTF8String, true
	case tag >= dnPrintableFirst && tag <= dnPrintableLast:
		return asn1.ObjectIdentifier{2, 5, 4, x520AttributeTypes[tag-dnPrintableFirst]}, asn1.TagPrintableString, true
	}
	return nil, 0, false
}

// validityWindow is the X.509 Validity SEQUENCE per RFC 5280 §4.1.2.5.
// Each Time field auto-selects UTCTime (years 1950..2049) or
// GeneralizedTime (≥2050) based on Go's encoding/asn1 default rules
// — no context tag. matter.js emits the same shape via DerCodec.
type validityWindow struct {
	NotBefore time.Time
	NotAfter  time.Time
}

// algorithmIdentifier covers both the AlgorithmIdentifier of the
// signature (no parameters) and the AlgorithmIdentifier inside
// SubjectPublicKeyInfo (parameters carry the curve OID).
type algorithmIdentifier struct {
	Algorithm  asn1.ObjectIdentifier
	Parameters asn1.RawValue `asn1:"optional"`
}

// subjectPublicKeyInfo is the SEQUENCE inside the TBS that publishes
// the cert's public key.
type subjectPublicKeyInfo struct {
	Algorithm        algorithmIdentifier
	SubjectPublicKey asn1.BitString
}

// tbsCertificate is the X.509 TBSCertificate SEQUENCE we hash for
// signature verification.
type tbsCertificate struct {
	Version            int           `asn1:"explicit,tag:0,default:0"`
	SerialNumber       asn1.RawValue // INTEGER, the TLV serial's octets verbatim
	SignatureAlgorithm algorithmIdentifier
	Issuer             asn1.RawValue
	Validity           validityWindow
	Subject            asn1.RawValue
	PublicKey          subjectPublicKeyInfo
	Extensions         []asn1.RawValue `asn1:"explicit,tag:3,omitempty"`
}

// buildTBS turns the decoded Matter [Certificate] into the
// [tbsCertificate] structure ready for asn1.Marshal, serial as the
// content of the serialNumber INTEGER — copied, not re-encoded, as
// connectedhomeip's ASN1Writer::PutValue does (CHIPCertToX509.cpp:503-506).
func buildTBS(c *Certificate, serial []byte) (tbsCertificate, error) {
	var tbs tbsCertificate
	tbs.Version = 2 // X.509 v3

	if len(serial) == 0 {
		return tbs, fmt.Errorf("%w: empty serial number", ErrMalformed)
	}
	tbs.SerialNumber = asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagInteger, Bytes: serial}

	tbs.SignatureAlgorithm = algorithmIdentifier{
		Algorithm:  oidEcdsaWithSHA256,
		Parameters: asn1.RawValue{}, // ECDSA AlgorithmIdentifier carries no parameters
	}

	issuerRaw, err := dnToDER(c.Issuer)
	if err != nil {
		return tbs, fmt.Errorf("issuer: %w", err)
	}
	tbs.Issuer = issuerRaw
	subjectRaw, err := dnToDER(c.Subject)
	if err != nil {
		return tbs, fmt.Errorf("subject: %w", err)
	}
	tbs.Subject = subjectRaw

	tbs.Validity = validityWindow{
		NotBefore: matterEpochToTime(c.NotBefore),
		NotAfter:  matterEpochToTime(c.NotAfter),
	}

	x, _ := elliptic.Unmarshal(elliptic.P256(), c.PublicKey) //nolint:staticcheck // SA1019: required for raw point decode
	if x == nil {
		return tbs, fmt.Errorf("%w: pubkey off-curve", ErrMalformed)
	}
	pkParams, err := asn1.Marshal(oidPrime256v1)
	if err != nil {
		return tbs, fmt.Errorf("pubkey params: %w", err)
	}
	tbs.PublicKey = subjectPublicKeyInfo{
		Algorithm: algorithmIdentifier{
			Algorithm:  oidEcPublicKey,
			Parameters: asn1.RawValue{FullBytes: pkParams},
		},
		SubjectPublicKey: asn1.BitString{
			Bytes:     append([]byte(nil), c.PublicKey...),
			BitLength: len(c.PublicKey) * 8,
		},
	}

	exts, err := buildExtensions(c.Extensions)
	if err != nil {
		return tbs, fmt.Errorf("extensions: %w", err)
	}
	tbs.Extensions = exts
	return tbs, nil
}
