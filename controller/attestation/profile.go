// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/certificate/kinds/AttestationCertificates.ts (matter.js) — pin lifts are followed function by function.

// Structure: parallel to packages/protocol/src/certificate/kinds/Certificate.ts (matter.js) — pin lifts are followed function by function.

package attestation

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
)

// certKind is the attestation certificate a DER is parsed as.
type certKind uint8

const (
	kindPAA certKind = iota
	kindPAI
	kindDAC
	// kindCDSigner is a CD signer certificate (cdsigners.go), which
	// CdSigners.verifyCertificate parses with all of
	// Certificate.REQUIRED_EXTENSIONS (CdSigners.ts:104-105 at effbe2151).
	kindCDSigner
)

func (k certKind) String() string {
	switch k {
	case kindPAI:
		return "PAI"
	case kindDAC:
		return "DAC"
	case kindCDSigner:
		return "CD signer"
	default:
		return "PAA"
	}
}

// profileError is matter.js CertificateProfileError: the certificate parses
// but breaks the X.509 profile of its kind. The validator reports it as
// DacFormatInvalid or PaiFormatInvalid (DeviceAttestationValidator.ts:
// 160-194 at effbe2151).
type profileError struct{ msg string }

func (e *profileError) Error() string { return e.msg }

func profileErrorf(format string, args ...any) error {
	return &profileError{msg: fmt.Sprintf(format, args...)}
}

// The interpreted extensions, by name as MatterCertificate.ExtensionName
// spells them (Certificate.ts:465-484 at effbe2151).
const (
	extBasicConstraints = "basicConstraints"
	extKeyUsage         = "keyUsage"
	extExtendedKeyUsage = "extendedKeyUsage"
	extSubjectKeyID     = "subjectKeyIdentifier"
	extAuthorityKeyID   = "authorityKeyIdentifier"
)

// interpretedExtensions maps an extension OID's content octets to its name:
// 2.5.29.19, .15, .37, .14 and .35.
var interpretedExtensions = map[string]string{
	"\x55\x1d\x13": extBasicConstraints,
	"\x55\x1d\x0f": extKeyUsage,
	"\x55\x1d\x25": extExtendedKeyUsage,
	"\x55\x1d\x0e": extSubjectKeyID,
	"\x55\x1d\x23": extAuthorityKeyID,
}

// The DER identifier octets the encoding reader tests.
const (
	derBooleanTag     = 0x01
	derIntegerTag     = 0x02
	derOctetStringTag = 0x04
)

// extensionEncoding is one interpreted extension as the DER carries it.
type extensionEncoding struct {
	name     string
	critical bool
}

// certEncoding is MatterCertificate.Encoding (kinds/definitions/base.ts:
// 88-104 at effbe2151) with the basic constraints values
// (Certificate.ts:496-513 at effbe2151).
type certEncoding struct {
	// version is as encoded, so v3 is 2; 0 stands for none.
	version *big.Int
	// extensions are the interpreted extensions in encoding order,
	// duplicates included.
	extensions []extensionEncoding
	// keyUsage is keyUsageBits of the extension, nil without one.
	keyUsage *uint32
	// keyUsageBytes is the key usage's length without the count of unused
	// bits; at 0 matter.js's keyUsage value is undefined.
	keyUsageBytes int
	// isCA and pathLen are the last basic constraints extension's values;
	// without one, not a CA.
	isCA    bool
	pathLen *big.Int
	// skid and akid are the key identifiers as matter.js reads them
	// (Certificate.ts:573-585 at effbe2151), nil when it reads none; the
	// encoding reader keeps them because crypto/x509 reads no extension of
	// a v1 or v2 certificate.
	skid, akid []byte
}

// has reports whether the DER carries the extension.
func (e *certEncoding) has(name string) bool {
	return slices.ContainsFunc(e.extensions, func(x extensionEncoding) bool { return x.name == name })
}

// count is how often the DER carries the extension.
func (e *certEncoding) count(name string) int {
	n := 0
	for _, x := range e.extensions {
		if x.name == name {
			n++
		}
	}
	return n
}

// critical reports whether the first instance of the extension is marked
// critical — extensions.find(...)?.critical (AttestationCertificates.ts:
// 130-139 at effbe2151).
func (e *certEncoding) critical(name string) bool {
	for _, x := range e.extensions {
		if x.name == name {
			return x.critical
		}
	}
	return false
}

// isV3 reports a version field of 2 (an X.509 v3 certificate).
func (e *certEncoding) isV3() bool { return e.version != nil && e.version.Cmp(big.NewInt(2)) == 0 }

// readEncoding reads a certificate's encoding — the version
// parseAsn1Certificate reads (Certificate.ts:667-706 at effbe2151) and parseExtensions
// (:431-596 at effbe2151): an extension it does not interpret is skipped
// whatever its encoding, an interpreted one needs its value OCTET STRING,
// a critical flag or cA is a one-byte BOOLEAN, a pathLen an INTEGER with
// content.
func readEncoding(der []byte) (certEncoding, error) {
	cert, err := decodeDER(der)
	if err != nil {
		return certEncoding{}, err
	}
	if len(cert.Elements) < 1 {
		return certEncoding{}, errors.New("attestation: invalid certificate structure")
	}
	tbs := cert.Elements[0].Elements
	if len(tbs) < 7 {
		return certEncoding{}, errors.New("attestation: invalid TBSCertificate structure")
	}
	enc := certEncoding{version: new(big.Int)}
	idx := 0
	if tbs[0].Tag == 0xa0 {
		if len(tbs[0].Elements) == 0 || tbs[0].Elements[0].Tag != derIntegerTag {
			return certEncoding{}, errors.New("attestation: invalid certificate version structure")
		}
		if enc.version, err = derUnsignedInteger(tbs[0].Elements[0], "Certificate version"); err != nil {
			return certEncoding{}, err
		}
		idx++
	}
	// Serial, signature algorithm, issuer, validity, subject, public key,
	// then the extensions [3] (Certificate.ts:708-792 at effbe2151).
	idx += 6
	if idx >= len(tbs) || tbs[idx].Tag != 0xa3 || len(tbs[idx].Elements) == 0 {
		return certEncoding{}, errors.New("attestation: missing required extensions in certificate")
	}
	for _, ext := range tbs[idx].Elements[0].Elements {
		if err := enc.readExtension(ext); err != nil {
			return certEncoding{}, err
		}
	}
	return enc, nil
}

// readExtension is one pass of parseExtensions' loop (Certificate.ts:
// 450-586 at effbe2151).
func (e *certEncoding) readExtension(ext derNode) error {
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
	e.extensions = append(e.extensions, extensionEncoding{name: name, critical: critical})
	node, err := decodeDER(value.Bytes)
	if err != nil {
		return err
	}
	switch name {
	case extBasicConstraints:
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
		e.isCA, e.pathLen = isCA, pathLen
	case extKeyUsage:
		// The BIT STRING's content without its padding byte.
		bits := node.Bytes
		if len(bits) > 0 {
			bits = bits[1:]
		}
		v := keyUsageBits(bits)
		e.keyUsage, e.keyUsageBytes = &v, len(bits)
	case extSubjectKeyID:
		e.skid = append([]byte{}, node.Bytes...)
	case extAuthorityKeyID:
		if len(node.Elements) > 0 {
			e.akid = append([]byte{}, node.Elements[0].Bytes...)
		}
	}
	return nil
}

// derBoolean is Certificate.ts:390-397 at effbe2151: exactly one content
// byte, any non-zero value true.
func derBoolean(n derNode, field string) (bool, error) {
	if len(n.Bytes) != 1 {
		return false, fmt.Errorf("attestation: %s is a BOOLEAN of %d bytes", field, len(n.Bytes))
	}
	return n.Bytes[0] != 0, nil
}

// derUnsignedInteger is Certificate.ts:399-406 at effbe2151: the content
// bytes as an unsigned big-endian number; none is an error.
func derUnsignedInteger(n derNode, field string) (*big.Int, error) {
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
func requiredExtensions(kind certKind, acceptProfileViolation bool) []string {
	switch {
	case kind == kindPAA && acceptProfileViolation:
		return []string{extKeyUsage, extSubjectKeyID}
	case kind == kindPAA:
		return []string{extBasicConstraints, extKeyUsage, extSubjectKeyID}
	case kind == kindCDSigner:
		return []string{extBasicConstraints, extKeyUsage, extSubjectKeyID, extAuthorityKeyID}
	default:
		return []string{extKeyUsage, extSubjectKeyID, extAuthorityKeyID}
	}
}

// checkRequiredExtensions is the required extensions check that closes
// parseExtensions (Certificate.ts:431-596 at effbe2151): an extension is
// missing unless the DER carries it and its value reads — a key usage
// BIT STRING with content, a key identifier.
func checkRequiredExtensions(kind certKind, acceptProfileViolation bool, enc *certEncoding) error {
	var missing []string
	for _, name := range requiredExtensions(kind, acceptProfileViolation) {
		ok := enc.has(name)
		switch name {
		case extKeyUsage:
			ok = ok && enc.keyUsageBytes > 0
		case extSubjectKeyID:
			ok = ok && enc.skid != nil
		case extAuthorityKeyID:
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
var singleExtensions = []string{extBasicConstraints, extKeyUsage, extSubjectKeyID, extAuthorityKeyID}

// hasDuplicateSingleExtension reports whether the DER carries one of the
// single extensions twice.
func (e *certEncoding) hasDuplicateSingleExtension() bool {
	return slices.ContainsFunc(singleExtensions, func(name string) bool { return e.count(name) > 1 })
}

// assertCommonProfile is AttestationCertificates.ts:107-140 at effbe2151:
// version 2 (v3), no single extension twice, basic constraints present
// and critical, key usage critical.
func assertCommonProfile(kind certKind, enc *certEncoding) error {
	if enc.version.Cmp(big.NewInt(2)) != 0 {
		return profileErrorf("%s is no X.509 v3 certificate, its version field (v3 is 2) reads %s", kind, enc.version)
	}
	for _, name := range singleExtensions {
		if enc.count(name) > 1 {
			return profileErrorf("%s carries more than one %s extension", kind, name)
		}
	}
	if !enc.has(extBasicConstraints) {
		return profileErrorf("%s without basic constraints", kind)
	}
	if !enc.critical(extBasicConstraints) {
		return profileErrorf("%s with basic constraints that are not critical", kind)
	}
	if !enc.critical(extKeyUsage) {
		return profileErrorf("%s with a key usage that is not critical", kind)
	}
	return nil
}

// assertPaiProfile is AttestationCertificates.ts:142-168 at effbe2151: cA
// TRUE, pathLen 0, key usage keyCertSign and cRLSign with digitalSignature
// optional and no other bit (0x0060 or 0x0061).
func assertPaiProfile(enc *certEncoding) error {
	if err := assertCommonProfile(kindPAI, enc); err != nil {
		return err
	}
	if !enc.isCA {
		return profileErrorf("the PAI is no CA certificate (cA)")
	}
	if enc.pathLen == nil || enc.pathLen.Sign() != 0 {
		return profileErrorf("the PAI's pathLen has to be 0 and is %s", pathLenText(enc.pathLen))
	}
	if ku := enc.keyUsage; ku == nil || (*ku != 0x0060 && *ku != 0x0061) {
		return profileErrorf("the PAI's key usage is not keyCertSign and cRLSign, with or without digitalSignature")
	}
	return nil
}

// assertDacProfile is AttestationCertificates.ts:170-196 at effbe2151: cA
// FALSE, no pathLen (RFC 5280 §4.2.1.9 allows none without cA, and the
// CHIP SDK refuses one), key usage digitalSignature only.
func assertDacProfile(enc *certEncoding) error {
	if err := assertCommonProfile(kindDAC, enc); err != nil {
		return err
	}
	if enc.isCA {
		return profileErrorf("the DAC is a CA certificate (cA)")
	}
	if enc.pathLen != nil {
		return profileErrorf("the DAC states a pathLen, %s", enc.pathLen)
	}
	if ku := enc.keyUsage; ku == nil || *ku != 0x0001 {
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

// isProfileError reports whether err is a profile violation.
func isProfileError(err error) bool {
	var pe *profileError
	return errors.As(err, &pe)
}

// names are the interpreted extensions' names in encoding order.
func (e *certEncoding) names() []string {
	out := make([]string, len(e.extensions))
	for i, x := range e.extensions {
		out[i] = x.name
	}
	return out
}
