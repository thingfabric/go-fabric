// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2024 Project CHIP Authors, Copyright 2013-2017 Nest Labs, Inc, Apache-2.0.

package mattercert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/tlv"
)

// Top-level certificate field tags (Matter §6.5.2).
const (
	tagSerialNumber       uint8 = 1
	tagSignatureAlgorithm uint8 = 2
	tagIssuer             uint8 = 3
	tagNotBefore          uint8 = 4
	tagNotAfter           uint8 = 5
	tagSubject            uint8 = 6
	tagPublicKeyAlgorithm uint8 = 7
	tagEllipticCurveID    uint8 = 8
	tagEllipticCurvePub   uint8 = 9
	tagExtensions         uint8 = 10
	tagSignature          uint8 = 11
)

// SignatureAlgorithm values (Matter §6.5.5). Only ECDSA-with-SHA256
// is defined.
const (
	SigAlgoECDSAWithSHA256 uint64 = 1
)

// PublicKeyAlgorithm values (Matter §6.5.8). Only EC is defined.
const (
	PubKeyAlgoEC uint64 = 1
)

// EllipticCurveIdentifier values (Matter §6.5.9). Only P-256.
const (
	CurvePrime256v1 uint64 = 1
)

// Errors returned during decoding / structural validation.
var (
	// ErrTruncated is wrapped onto truncation surfaced by the TLV
	// codec.
	ErrTruncated = errors.New("mattercert: certificate truncated")
	// ErrMalformed is returned when the TLV structure violates the
	// Matter §6.5 cert schema (missing mandatory fields, wrong types).
	ErrMalformed = errors.New("mattercert: malformed certificate")
	// ErrNonOperationalNodeID is returned, alongside [ErrMalformed], when a
	// NOC names no operational node: the range is
	// 0x0000_0000_0000_0001 .. 0xFFFF_FFEF_FFFF_FFFF. AddNOC and UpdateNOC
	// answer it with NOCResponse InvalidNodeOpId instead of InvalidNOC.
	// Mirrors matter.js
	// packages/protocol/src/certificate/kinds/Noc.ts:20 (OperationalNodeIdError
	// extends CertificateError) thrown at :86-88, at effbe2151.
	ErrNonOperationalNodeID = errors.New("mattercert: the NOC names a node id no node can have")
	// ErrUnsupportedAlgorithm is returned for non-ECDSA signatures or
	// non-P-256 keys.
	ErrUnsupportedAlgorithm = errors.New("mattercert: unsupported algorithm")
)

// Certificate is the decoded form of a Matter operational certificate.
// All fields are populated from the TLV payload; the TBS bytes are
// retained for subsequent signature verification.
type Certificate struct {
	SerialNumber       []byte
	SignatureAlgorithm uint64
	Issuer             DistinguishedName
	NotBefore          uint64
	NotAfter           uint64
	Subject            DistinguishedName
	PublicKeyAlgorithm uint64
	EllipticCurveID    uint64
	PublicKey          []byte // 65-byte uncompressed P-256
	Extensions         Extensions
	Signature          []byte // 64-byte r||s
	Raw                []byte // full TLV bytes (for chain hashing)
	// TBSDER is the X.509 TBSCertificate as [DecodeDER] read it, nil for a
	// certificate from [Decode]; [TBSToDER] returns it unchanged, so the
	// signature of a DER certificate verifies over the bytes its issuer
	// signed (matter.js Certificate.ts:187-190 asUnsignedDer).
	TBSDER []byte
}

// IsRoot reports whether the cert's Subject identifies a Root CA.
// Root CAs carry a matter-rcac-id and never a matter-node-id; per
// Matter §6.5.6.1 the matter-fabric-id attribute is OPTIONAL on a root. Apple's
// root in matter.js's fixtures has one
// (packages/protocol/test/certificate/TestCertificates.ts:48-56 at effbe2151);
// the earlier `!HasFabricID` clause rejected such a root and aborted AddNOC
// with "cert is not a root CA".
func (c *Certificate) IsRoot() bool {
	return c.Subject.Has(DNRCACID) && !c.Subject.Has(DNNodeID)
}

// IsICA reports whether the cert's Subject identifies an Intermediate
// CA (ICAC). ICACs carry a matter-icac-id and never a matter-node-id;
// per Matter §6.5.6.1 the matter-fabric-id attribute is OPTIONAL on
// an ICAC (mirroring the same allowance on RCAC). chip-tool ships
// ICACs without a fabric-id; the earlier `HasFabricID` requirement
// rejected them with "cert is not an ICAC" mid-Sigma3.
func (c *Certificate) IsICA() bool {
	return c.Subject.Has(DNICACID) && !c.Subject.Has(DNNodeID)
}

// IsNOC reports whether the cert's Subject identifies a Node
// Operational Certificate (NOC).
func (c *Certificate) IsNOC() bool {
	return c.Subject.Has(DNNodeID) && c.Subject.Has(DNFabricID)
}

// PublicKeyECDSA returns the parsed public key. Returns
// [ErrUnsupportedAlgorithm] when the curve is not P-256 or
// [ErrMalformed] when the point is off-curve.
func (c *Certificate) PublicKeyECDSA() (*ecdsa.PublicKey, error) {
	if c.PublicKeyAlgorithm != PubKeyAlgoEC {
		return nil, fmt.Errorf("%w: pub-key-algo=%d", ErrUnsupportedAlgorithm, c.PublicKeyAlgorithm)
	}
	if c.EllipticCurveID != CurvePrime256v1 {
		return nil, fmt.Errorf("%w: ec-curve-id=%d", ErrUnsupportedAlgorithm, c.EllipticCurveID)
	}
	if len(c.PublicKey) != 65 || c.PublicKey[0] != 0x04 {
		return nil, fmt.Errorf("%w: malformed P-256 point", ErrMalformed)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), c.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("%w: point not on curve: %w", ErrMalformed, err)
	}
	return pub, nil
}

// Decode parses raw TLV bytes into a [Certificate]. The supplied
// buffer is retained on Certificate.Raw for downstream signature
// verification — callers must not mutate it after Decode returns.
func Decode(raw []byte) (*Certificate, error) {
	// Mirrors matter.js packages/protocol/src/certificate/kinds/OperationalBase.ts:19-28
	// (assertTlvSize, called first by Noc/Rcac/Icac/Vvsc.fromTlv): §6.1.3
	// caps a Matter-TLV operational certificate at 400 bytes.
	if len(raw) > MaxOperationalCertTLVBytes {
		return nil, fmt.Errorf("%w: the TLV certificate has %d bytes, more than %d are not taken",
			ErrMalformed, len(raw), MaxOperationalCertTLVBytes)
	}
	cert := &Certificate{Raw: append([]byte(nil), raw...)}

	d := tlv.NewDecoder(raw)
	top, err := d.Next()
	if err != nil {
		return nil, fmt.Errorf("%w: top: %w", ErrTruncated, err)
	}
	if top.Type != tlv.TypeStructure {
		return nil, fmt.Errorf("%w: top element must be Structure (got %d)", ErrMalformed, top.Type)
	}

	seen := map[uint32]bool{}
	for {
		el, err := d.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: cert body: %w", ErrTruncated, err)
		}
		if el.IsEndContainer {
			break
		}
		if el.Tag.Kind != tlv.TagKindContext {
			return nil, fmt.Errorf("%w: cert field with non-context tag %v", ErrMalformed, el.Tag)
		}
		if err := assignField(cert, el, d); err != nil {
			return nil, err
		}
		seen[el.Tag.Number] = true
	}
	// The members whose zero value is a value of its own: absent, each would
	// pass for one the issuer wrote. validateMandatory sees the others, and
	// serves DER, which has these by its form. matter.js refuses a missing
	// member (packages/types/src/tlv/TlvObject.ts:253-262 at effbe2151),
	// connectedhomeip too (src/credentials/CHIPCertToX509.cpp:63, CHIPCertToX509.cpp:68, CHIPCertToX509.cpp:522,
	// CHIPCertToX509.cpp:529 at 043d5633).
	for _, m := range []struct {
		tag  uint8
		name string
	}{{tagIssuer, "issuer"}, {tagNotBefore, "notBefore"}, {tagNotAfter, "notAfter"}, {tagSubject, "subject"}} {
		if !seen[uint32(m.tag)] {
			return nil, fmt.Errorf("%w: the %s is missing", ErrMalformed, m.name)
		}
	}

	if err := validateMandatory(cert); err != nil {
		return nil, err
	}
	return cert, nil
}

// assignField dispatches on the context tag and reads the field value
// from d. For container fields (Issuer/Subject/Extensions) the parser
// is invoked recursively.
func assignField(cert *Certificate, el tlv.Element, d *tlv.Decoder) error {
	tag := uint8(el.Tag.Number & 0xFF)
	switch tag {
	case tagSerialNumber:
		if el.Type < tlv.TypeOctetStr1 || el.Type > tlv.TypeOctetStr8 {
			return fmt.Errorf("%w: SerialNumber must be octet string", ErrMalformed)
		}
		cert.SerialNumber = append([]byte(nil), el.Octets...)
	case tagSignatureAlgorithm, tagPublicKeyAlgorithm, tagEllipticCurveID:
		return assignAlgorithm(cert, el, tag)
	case tagIssuer, tagSubject:
		return assignName(cert, el, tag, d)
	case tagNotBefore, tagNotAfter:
		// notBefore/notAfter are TlvUInt32 (operational.ts:138-139 at
		// effbe2151), and matter.js's Schema.decode validates the bounds.
		v, err := uintField(el, 32, "validity time")
		if err != nil {
			return err
		}
		if tag == tagNotBefore {
			cert.NotBefore = v
		} else {
			cert.NotAfter = v
		}
	case tagEllipticCurvePub:
		v, err := octetsField(el, "ec-pub-key")
		if err != nil {
			return err
		}
		cert.PublicKey = v
	case tagExtensions:
		// The extensions are a TLV list, as the encoder writes them
		// (encode.go); a structure, an array or a scalar is malformed,
		// not descended into as if it were one (R2-P6-wire-0103). Mirrors
		// matter.js: a TlvTaggedListPreservingOrder (operational.ts:37,
		// :150 at effbe2151) is of type List (TlvObject.ts:392-393) and
		// refuses another type (:205-207).
		if el.Type != tlv.TypeList {
			return fmt.Errorf("%w: extensions are not a TLV list (type 0x%02X)", ErrMalformed, el.Type)
		}
		ext, err := decodeExtensions(d)
		if err != nil {
			return fmt.Errorf("extensions: %w", err)
		}
		cert.Extensions = ext
	case tagSignature:
		v, err := octetsField(el, "signature")
		if err != nil {
			return err
		}
		cert.Signature = v
	default:
		// Unknown future field — skip if container, else accept.
		if el.IsContainer {
			if err := skipContainer(d); err != nil {
				return fmt.Errorf("unknown container tag %d: %w", tag, err)
			}
		}
	}
	return nil
}

// assignName reads the issuer or the subject. Each is a TLV list; a structure
// (TC-JFADMIN-1.2 step 16 writes one) or anything else is refused, as by
// matter.js (packages/protocol/src/certificate/kinds/DistinguishedName.ts:636-638
// at effbe2151) and connectedhomeip (src/credentials/CHIPCert.cpp:784 at
// 043d5633).
func assignName(cert *Certificate, el tlv.Element, tag uint8, d *tlv.Decoder) error {
	what, into := "issuer", &cert.Issuer
	if tag == tagSubject {
		what, into = "subject", &cert.Subject
	}
	if el.Type != tlv.TypeList {
		return fmt.Errorf("%w: %s is not a TLV list (type 0x%02X)", ErrMalformed, what, el.Type)
	}
	dn, err := decodeDN(d)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	*into = dn
	return nil
}

// assignAlgorithm reads one of the three 8-bit algorithm members — the
// signature algorithm, the public-key algorithm, the elliptic curve —
// into cert.
func assignAlgorithm(cert *Certificate, el tlv.Element, tag uint8) error {
	names := map[uint8]string{tagSignatureAlgorithm: "signature algorithm", tagPublicKeyAlgorithm: "public-key algorithm", tagEllipticCurveID: "elliptic curve"}
	v, err := uintField(el, 8, names[tag])
	if err != nil {
		return err
	}
	switch tag {
	case tagSignatureAlgorithm:
		cert.SignatureAlgorithm = v
	case tagPublicKeyAlgorithm:
		cert.PublicKeyAlgorithm = v
	case tagEllipticCurveID:
		cert.EllipticCurveID = v
	}
	return nil
}

// uintField is an unsigned-integer member's value: an element of another
// TLV type, or a value wider than the member's bits, is refused — not
// masked to the width or read as 0 (R2-P6-wire-0103). The encoding's own
// width is free; only the value is bounded. Mirrors matter.js's number
// schemas, which refuse another type (packages/types/src/tlv/TlvNumber.ts:124-131
// at effbe2151) and validate the bounds (:151-155) of the certificate's
// integer members (packages/protocol/src/certificate/kinds/definitions/operational.ts:129-151;
// the DN's Matter ids :58-64).
func uintField(el tlv.Element, bits uint, name string) (uint64, error) {
	switch el.Type {
	case tlv.TypeUnsignedInt1, tlv.TypeUnsignedInt2, tlv.TypeUnsignedInt4, tlv.TypeUnsignedInt8:
	default:
		return 0, fmt.Errorf("%w: %s: TLV type 0x%02X, want an unsigned integer", ErrMalformed, name, uint8(el.Type))
	}
	if bits < 64 && el.Uint>>bits != 0 {
		return 0, fmt.Errorf("%w: %s: value %d exceeds %d bits", ErrMalformed, name, el.Uint, bits)
	}
	return el.Uint, nil
}

// octetsField is an octet-string member's value; an element of another
// TLV type is refused rather than read as empty (R2-P6-wire-0103), as
// matter.js refuses it (packages/types/src/tlv/TlvString.ts:67 at
// effbe2151).
func octetsField(el tlv.Element, name string) ([]byte, error) {
	if el.Type < tlv.TypeOctetStr1 || el.Type > tlv.TypeOctetStr8 {
		return nil, fmt.Errorf("%w: %s: TLV type 0x%02X, want an octet string", ErrMalformed, name, uint8(el.Type))
	}
	return append([]byte(nil), el.Octets...), nil
}

// skipContainer consumes elements (recursively if nested) until the
// matching End-of-Container marker.
func skipContainer(d *tlv.Decoder) error {
	depth := 1
	for depth > 0 {
		el, err := d.Next()
		if err != nil {
			return fmt.Errorf("%w: skip: %w", ErrTruncated, err)
		}
		if el.IsContainer {
			depth++
		}
		if el.IsEndContainer {
			depth--
		}
	}
	return nil
}

// maxSerialSize is the longest serial number taken: one byte more than a
// certificate may have, for devices in the field that carry it (matter.js
// packages/protocol/src/certificate/kinds/OperationalBase.ts:63-74 at
// effbe2151).
const maxSerialSize = 21

// validateMandatory judges what every certificate has in common, read from
// TLV or from DER: the serial's length, the one algorithm of each kind there
// is, the shapes of key and signature, the four extensions no kind goes
// without, and a validity that does not end before it starts. A NotAfter of 0
// is no end.
func validateMandatory(c *Certificate) error {
	if n := len(c.SerialNumber); n == 0 || n > maxSerialSize {
		return fmt.Errorf("%w: serial number length=%d (want 1..%d)", ErrMalformed, n, maxSerialSize)
	}
	for _, a := range []struct {
		what      string
		got, want uint64
	}{
		{"signature algorithm", c.SignatureAlgorithm, SigAlgoECDSAWithSHA256},
		{"public-key algorithm", c.PublicKeyAlgorithm, PubKeyAlgoEC},
		{"elliptic curve", c.EllipticCurveID, CurvePrime256v1},
	} {
		if a.got != a.want {
			return fmt.Errorf("%w: %s %d", ErrUnsupportedAlgorithm, a.what, a.got)
		}
	}
	if n := len(c.PublicKey); n != 65 {
		return fmt.Errorf("%w: ec-pub-key length=%d (want 65)", ErrMalformed, n)
	}
	if c.PublicKey[0] != 0x04 {
		return fmt.Errorf("%w: ec-pub-key prefix=%#x (want 0x04)", ErrMalformed, c.PublicKey[0])
	}
	if n := len(c.Signature); n != 64 {
		return fmt.Errorf("%w: signature length=%d (want 64)", ErrMalformed, n)
	}
	if err := c.Extensions.missing(); err != nil {
		return err
	}
	if c.NotAfter != 0 && c.NotAfter <= c.NotBefore {
		return fmt.Errorf("%w: NotAfter (%d) <= NotBefore (%d)", ErrMalformed, c.NotAfter, c.NotBefore)
	}
	return nil
}

// keyIDSize is the length of the subject and authority key identifiers:
// 160 bits, as matter.js's certificate schema bounds them
// (packages/protocol/src/certificate/kinds/definitions/operational.ts:47-48
// at effbe2151).
const keyIDSize = 20
