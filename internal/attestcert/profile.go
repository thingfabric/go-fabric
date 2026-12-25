// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/certificate/kinds/AttestationCertificates.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/protocol/src/certificate/kinds/Certificate.ts (matter.js) — pin lifts are followed function by function.

package attestcert

// The DAC and PAI certificate profile (Matter Core §6.2.2.3, §6.2.2.4) as
// matter.js enforces it: what the DER of a certificate states beyond its
// values — the version, each interpreted extension with its criticality,
// all key usage bits — read as matter.js Certificate.parseExtensions keeps
// it in MatterCertificate.encoding (kinds/Certificate.ts:385-596 and
// :698-706, kinds/definitions/base.ts:78-104 at effbe2151), and the rules
// Dac.fromAsn1 and Pai.fromAsn1 check against it
// (kinds/AttestationCertificates.ts:65-233 at effbe2151). crypto/x509 reads
// the rest of the certificate; it drops the version's consequences (a v2
// certificate's extensions are not read) and does not keep bits beyond
// decipherOnly, so the profile reads the DER itself.

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"

	"thingfabric.dev/go-fabric/internal/der"
)

// Kind is the attestation certificate a DER is parsed as.
type Kind uint8

// The kinds.
const (
	KindPAA Kind = iota
	KindPAI
	KindDAC
	// KindCDSigner is a CD signer certificate, which
	// CdSigners.verifyCertificate parses with all of
	// Certificate.REQUIRED_EXTENSIONS (CdSigners.ts:104-105 at effbe2151).
	KindCDSigner
)

func (k Kind) String() string {
	switch k {
	case KindPAI:
		return "PAI"
	case KindDAC:
		return "DAC"
	case KindCDSigner:
		return "CD signer"
	default:
		return "PAA"
	}
}

// ProfileError is matter.js CertificateProfileError: the certificate parses
// but breaks the X.509 profile of its kind. The validator reports it as
// DacFormatInvalid or PaiFormatInvalid (DeviceAttestationValidator.ts:
// 160-194 at effbe2151).
type ProfileError struct{ msg string }

func (e *ProfileError) Error() string { return e.msg }

func profileErrorf(format string, args ...any) error {
	return &ProfileError{msg: fmt.Sprintf(format, args...)}
}

// The interpreted extensions, by name as MatterCertificate.ExtensionName
// spells them (Certificate.ts:465-484 at effbe2151).
const (
	ExtBasicConstraints = "basicConstraints"
	ExtKeyUsage         = "keyUsage"
	ExtExtendedKeyUsage = "extendedKeyUsage"
	ExtSubjectKeyID     = "subjectKeyIdentifier"
	ExtAuthorityKeyID   = "authorityKeyIdentifier"
)

// interpretedExtensions maps an extension OID's content octets to its name:
// 2.5.29.19, .15, .37, .14 and .35.
var interpretedExtensions = map[string]string{
	"\x55\x1d\x13": ExtBasicConstraints,
	"\x55\x1d\x0f": ExtKeyUsage,
	"\x55\x1d\x25": ExtExtendedKeyUsage,
	"\x55\x1d\x0e": ExtSubjectKeyID,
	"\x55\x1d\x23": ExtAuthorityKeyID,
}

// The DER identifier octets the encoding reader tests.
const (
	derBooleanTag     = 0x01
	derIntegerTag     = 0x02
	derOctetStringTag = 0x04
)

// ExtensionEncoding is one interpreted extension as the DER carries it.
type ExtensionEncoding struct {
	Name     string
	Critical bool
}

// Encoding is MatterCertificate.Encoding (kinds/definitions/base.ts:
// 88-104 at effbe2151) with the basic constraints values
// (Certificate.ts:496-513 at effbe2151).
type Encoding struct {
	// Version is as encoded, so v3 is 2; 0 stands for none.
	Version *big.Int
	// Extensions are the interpreted extensions in encoding order,
	// duplicates included.
	Extensions []ExtensionEncoding
	// KeyUsage is keyUsageBits of the extension, nil without one.
	KeyUsage *uint32
	// keyUsageBytes is the key usage's length without the count of unused
	// bits; at 0 matter.js's keyUsage value is undefined.
	keyUsageBytes int
	// IsCA and PathLen are the last basic constraints extension's values;
	// without one, not a CA.
	IsCA    bool
	PathLen *big.Int
	// skid and akid are the key identifiers as matter.js reads them
	// (Certificate.ts:573-585 at effbe2151), nil when it reads none; the
	// encoding reader keeps them because crypto/x509 reads no extension of
	// a v1 or v2 certificate.
	skid, akid []byte
}

// Has reports whether the DER carries the extension.
func (e *Encoding) Has(name string) bool {
	return slices.ContainsFunc(e.Extensions, func(x ExtensionEncoding) bool { return x.Name == name })
}

// Count is how often the DER carries the extension.
func (e *Encoding) Count(name string) int {
	n := 0
	for _, x := range e.Extensions {
		if x.Name == name {
			n++
		}
	}
	return n
}

// Critical reports whether the first instance of the extension is marked
// critical — extensions.find(...)?.critical (AttestationCertificates.ts:
// 130-139 at effbe2151).
func (e *Encoding) Critical(name string) bool {
	for _, x := range e.Extensions {
		if x.Name == name {
			return x.Critical
		}
	}
	return false
}

// isV3 reports a version field of 2 (an X.509 v3 certificate).
func (e *Encoding) isV3() bool { return e.Version != nil && e.Version.Cmp(big.NewInt(2)) == 0 }

// ReadEncoding reads a certificate's encoding — the version
// parseAsn1Certificate reads (Certificate.ts:667-706 at effbe2151) and parseExtensions
// (:431-596 at effbe2151): an extension it does not interpret is skipped
// whatever its encoding, an interpreted one needs its value OCTET STRING,
// a critical flag or cA is a one-byte BOOLEAN, a pathLen an INTEGER with
// content.
func ReadEncoding(raw []byte) (Encoding, error) {
	cert, err := DecodeDER(raw)
	if err != nil {
		return Encoding{}, err
	}
	if len(cert.Elements) < 1 {
		return Encoding{}, errors.New("attestation: invalid certificate structure")
	}
	tbs := cert.Elements[0].Elements
	if len(tbs) < 7 {
		return Encoding{}, errors.New("attestation: invalid TBSCertificate structure")
	}
	enc := Encoding{Version: new(big.Int)}
	idx := 0
	if tbs[0].Tag == 0xa0 {
		if len(tbs[0].Elements) == 0 || tbs[0].Elements[0].Tag != derIntegerTag {
			return Encoding{}, errors.New("attestation: invalid certificate version structure")
		}
		if enc.Version, err = derUnsignedInteger(tbs[0].Elements[0], "Certificate version"); err != nil {
			return Encoding{}, err
		}
		idx++
	}
	// Serial, signature algorithm, issuer, validity, subject, public key,
	// then the extensions [3] (Certificate.ts:708-792 at effbe2151).
	idx += 6
	if idx >= len(tbs) || tbs[idx].Tag != 0xa3 || len(tbs[idx].Elements) == 0 {
		return Encoding{}, errors.New("attestation: missing required extensions in certificate")
	}
	for _, ext := range tbs[idx].Elements[0].Elements {
		if err := enc.readExtension(ext); err != nil {
			return Encoding{}, err
		}
	}
	return enc, nil
}

// readExtension is one pass of parseExtensions' loop (Certificate.ts:
// 450-586 at effbe2151).
func (e *Encoding) readExtension(ext der.Node) error {
	if len(ext.Elements) < 2 {
		return nil
	}
	oid := ext.Elements[0].Bytes
	valueIndex, critical := 1, false
	if len(ext.Elements) > 2 && ext.Elements[1].Tag == derBooleanTag {
		valueIndex = 2
		var err error
		if critical, err = derBoolean(ext.Elements[1], fmt.Sprintf("Critical flag of extension %x", oid)); err != nil {
			return err
		}
	}
	name, ok := interpretedExtensions[string(oid)]
	if !ok {
		return nil
	}
	value := ext.Elements[valueIndex]
	if value.Tag != derOctetStringTag {
		return fmt.Errorf("attestation: extension %x has no value", oid)
	}
	e.Extensions = append(e.Extensions, ExtensionEncoding{Name: name, Critical: critical})
	node, err := DecodeDER(value.Bytes)
	if err != nil {
		return err
	}
	switch name {
	case ExtBasicConstraints:
		// BasicConstraints (RFC 5280 §4.2.1.9). A pathLen is kept even beside
		// a cA that is left out.
		isCA, i := false, 0
		var pathLen *big.Int
		if i < len(node.Elements) && node.Elements[i].Tag == derBooleanTag {
			if isCA, err = derBoolean(node.Elements[i], "Basic constraints cA"); err != nil {
				return err
			}
			i++
		}
		if i < len(node.Elements) && node.Elements[i].Tag == derIntegerTag {
			if pathLen, err = derUnsignedInteger(node.Elements[i], "Basic constraints pathLenConstraint"); err != nil {
				return err
			}
		}
		e.IsCA, e.PathLen = isCA, pathLen
	case ExtKeyUsage:
		// The BIT STRING's content without its padding byte.
		bits := node.Bytes
		if len(bits) > 0 {
			bits = bits[1:]
		}
		v := keyUsageBits(bits)
		e.KeyUsage, e.keyUsageBytes = &v, len(bits)
	case ExtSubjectKeyID:
		e.skid = append([]byte{}, node.Bytes...)
	case ExtAuthorityKeyID:
		if len(node.Elements) > 0 {
			e.akid = append([]byte{}, node.Elements[0].Bytes...)
		}
	}
	return nil
}

// derBoolean is Certificate.ts:390-397 at effbe2151: exactly one content
// byte, any non-zero value true.
func derBoolean(n der.Node, field string) (bool, error) {
	if len(n.Bytes) != 1 {
		return false, fmt.Errorf("attestation: %s is a BOOLEAN of %d bytes", field, len(n.Bytes))
	}
	return n.Bytes[0] != 0, nil
}

// derUnsignedInteger is Certificate.ts:399-406 at effbe2151: the content
// bytes as an unsigned big-endian number; none is an error.
func derUnsignedInteger(n der.Node, field string) (*big.Int, error) {
	if len(n.Bytes) == 0 {
		return nil, fmt.Errorf("attestation: %s is an INTEGER without content", field)
	}
	return new(big.Int).SetBytes(n.Bytes), nil
}

// keyUsageBits puts X.509's bit n at 1<<n, digitalSignature at 1<<0. The named
// bits end at 8; any past 15 are collected in 1<<16, enough to refuse them
// (Certificate.ts:408-423 at effbe2151).
func keyUsageBits(bitString []byte) uint32 {
	var bits uint32
	for bit := 0; bit < 16 && bit>>3 < len(bitString); bit++ {
		if bitString[bit>>3]&(0x80>>(bit&7)) != 0 {
			bits |= 1 << bit
		}
	}
	if len(bitString) > 2 && slices.ContainsFunc(bitString[2:], func(b byte) bool { return b != 0 }) {
		bits |= 1 << 16
	}
	return bits
}

// requiredExtensions lists the extensions each kind requires. They are
// Certificate.REQUIRED_PAA_EXTENSIONS and REQUIRED_EXTENSIONS
// (Certificate.ts:385-388 at effbe2151), except that a DAC and a PAI
// leave basic constraints out, whose absence is a profile violation
// (DAC_PAI_REQUIRED_EXTENSIONS, AttestationCertificates.ts:65-73 at
// effbe2151).
func requiredExtensions(kind Kind, acceptProfileViolation bool) []string {
	switch {
	case kind == KindPAA && acceptProfileViolation:
		return []string{ExtKeyUsage, ExtSubjectKeyID}
	case kind == KindPAA:
		return []string{ExtBasicConstraints, ExtKeyUsage, ExtSubjectKeyID}
	case kind == KindCDSigner:
		return []string{ExtBasicConstraints, ExtKeyUsage, ExtSubjectKeyID, ExtAuthorityKeyID}
	default:
		return []string{ExtKeyUsage, ExtSubjectKeyID, ExtAuthorityKeyID}
	}
}

// checkRequiredExtensions is the required extensions check that closes
// parseExtensions (Certificate.ts:431-596 at effbe2151): an extension is
// missing unless the DER carries it and its value reads — a key usage
// BIT STRING with content, a key identifier.
func checkRequiredExtensions(kind Kind, acceptProfileViolation bool, enc *Encoding) error {
	var missing []string
	for _, name := range requiredExtensions(kind, acceptProfileViolation) {
		ok := enc.Has(name)
		switch name {
		case ExtKeyUsage:
			ok = ok && enc.keyUsageBytes > 0
		case ExtSubjectKeyID:
			ok = ok && enc.skid != nil
		case ExtAuthorityKeyID:
			ok = ok && enc.akid != nil
		}
		if !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return errors.New("attestation: missing required extensions in certificate: " + strings.Join(missing, ", "))
	}
	return nil
}

// singleExtensions are those of which a DAC or PAI has one or none, never two,
// by the CHIP SDK's check (DAC_PAI_SINGLE_EXTENSIONS,
// AttestationCertificates.ts:92-98 at effbe2151).
var singleExtensions = []string{ExtBasicConstraints, ExtKeyUsage, ExtSubjectKeyID, ExtAuthorityKeyID}

// hasDuplicateSingleExtension reports whether the DER carries one of the
// single extensions twice.
func (e *Encoding) hasDuplicateSingleExtension() bool {
	return slices.ContainsFunc(singleExtensions, func(name string) bool { return e.Count(name) > 1 })
}

// assertCommonProfile is AttestationCertificates.ts:107-140 at effbe2151:
// version 2 (v3), no single extension twice, basic constraints present
// and critical, key usage critical.
func assertCommonProfile(kind Kind, enc *Encoding) error {
	if enc.Version.Cmp(big.NewInt(2)) != 0 {
		return profileErrorf("%s is no X.509 v3 certificate, its version field (v3 is 2) reads %s", kind, enc.Version)
	}
	for _, name := range singleExtensions {
		if enc.Count(name) > 1 {
			return profileErrorf("%s carries more than one %s extension", kind, name)
		}
	}
	if !enc.Has(ExtBasicConstraints) {
		return profileErrorf("%s without basic constraints", kind)
	}
	if !enc.Critical(ExtBasicConstraints) {
		return profileErrorf("%s with basic constraints that are not critical", kind)
	}
	if !enc.Critical(ExtKeyUsage) {
		return profileErrorf("%s with a key usage that is not critical", kind)
	}
	return nil
}

// assertPaiProfile is AttestationCertificates.ts:142-168 at effbe2151: cA
// TRUE, pathLen 0, key usage keyCertSign and cRLSign with digitalSignature
// optional and no other bit (0x0060 or 0x0061).
func assertPaiProfile(enc *Encoding) error {
	if err := assertCommonProfile(KindPAI, enc); err != nil {
		return err
	}
	if !enc.IsCA {
		return profileErrorf("the PAI is no CA certificate (cA)")
	}
	if enc.PathLen == nil || enc.PathLen.Sign() != 0 {
		return profileErrorf("the PAI's pathLen has to be 0 and is %s", pathLenText(enc.PathLen))
	}
	if ku := enc.KeyUsage; ku == nil || (*ku != 0x0060 && *ku != 0x0061) {
		return profileErrorf("the PAI's key usage is not keyCertSign and cRLSign, with or without digitalSignature")
	}
	return nil
}

// assertDacProfile is AttestationCertificates.ts:170-196 at effbe2151: cA
// FALSE, no pathLen (RFC 5280 §4.2.1.9 allows none without cA, and the
// CHIP SDK refuses one), key usage digitalSignature only.
func assertDacProfile(enc *Encoding) error {
	if err := assertCommonProfile(KindDAC, enc); err != nil {
		return err
	}
	if enc.IsCA {
		return profileErrorf("the DAC is a CA certificate (cA)")
	}
	if enc.PathLen != nil {
		return profileErrorf("the DAC states a pathLen, %s", enc.PathLen)
	}
	if ku := enc.KeyUsage; ku == nil || *ku != 0x0001 {
		return profileErrorf("the DAC's key usage is not digitalSignature alone")
	}
	return nil
}

// pathLenText is how matter.js's template literal prints an absent pathLen.
func pathLenText(p *big.Int) string {
	if p == nil {
		return "undefined"
	}
	return p.String()
}

// IsProfileError reports whether err is a profile violation.
func IsProfileError(err error) bool {
	var pe *ProfileError
	return errors.As(err, &pe)
}
