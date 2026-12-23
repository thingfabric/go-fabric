// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"encoding/asn1"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"

	"thingfabric.dev/go-fabric/tlv"
)

// Extensions are the extensions of a [Certificate] in the order the
// certificate has them. The signature covers that order — commissioners' roots
// in the field list theirs in another than that of the tags —, so they are
// read, written and signed as they are listed.
//
// A certificate has each of the five Matter names at most once, and any number
// of future ones.
type Extensions []Extension

// Extension is one extension: a [BasicConstraints], [KeyUsage],
// [ExtendedKeyUsage], [SubjectKeyID], [AuthorityKeyID] or [FutureExtension].
type Extension interface {
	// tag is the extension's in the TLV list (Core §6.5.11).
	tag() uint8
	// putTLV writes the extension's value under tag.
	putTLV(e *tlv.Encoder, tag tlv.Tag) error
	// derValue is what X.509 wraps into the extension's octet string.
	derValue() ([]byte, error)
}

type (
	// BasicConstraints says whether the certificate is an authority's, and how
	// many further ones may follow below it, when it limits them.
	BasicConstraints struct {
		IsCA       bool
		HasPathLen bool
		PathLen    uint8
	}
	// KeyUsage is what the certificate's key may do (RFC 5280 §4.2.1.3), its
	// first bit the lowest.
	KeyUsage uint16
	// ExtendedKeyUsage are the purposes of the certificate's key.
	ExtendedKeyUsage []KeyPurpose
	// SubjectKeyID names the certificate's key.
	SubjectKeyID []byte
	// AuthorityKeyID names the issuer's key.
	AuthorityKeyID []byte
	// FutureExtension is an extension of another kind, as its X.509 bytes.
	FutureExtension []byte
)

// KeyPurpose is one purpose of an [ExtendedKeyUsage].
type KeyPurpose uint8

// The purposes a Matter certificate can name.
const (
	KeyPurposeServerAuth KeyPurpose = iota + 1
	KeyPurposeClientAuth
	KeyPurposeCodeSigning
	KeyPurposeEmailProtection
	KeyPurposeTimeStamping
	KeyPurposeOCSPSigning
)

// The bits of a [KeyUsage] this module reads or sets.
const (
	// KeyUsageDigitalSignature is a NOC's.
	KeyUsageDigitalSignature KeyUsage = 1 << 0
	// KeyUsageKeyCertSign is every CA's.
	KeyUsageKeyCertSign KeyUsage = 1 << 5
	// KeyUsageCRLSign is an ICAC's too. [ValidateRCAC] does not ask a root
	// for it, as connectedhomeip does not (src/credentials/CHIPCert.cpp:1143
	// at 043d5633).
	KeyUsageCRLSign KeyUsage = 1 << 6
)

// keyPurposeID is a purpose with its object identifier.
type keyPurposeID struct {
	purpose KeyPurpose
	oid     asn1.ObjectIdentifier
}

// keyPurposes are the purposes, whose object identifiers are
// 1.3.6.1.5.5.7.3.n (RFC 5280 §4.2.1.12).
var keyPurposes = []keyPurposeID{
	{KeyPurposeServerAuth, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}},
	{KeyPurposeClientAuth, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 2}},
	{KeyPurposeCodeSigning, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 3}},
	{KeyPurposeEmailProtection, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 4}},
	{KeyPurposeTimeStamping, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 8}},
	{KeyPurposeOCSPSigning, asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 9}},
}

// extensionKind is how one kind of extension is found and read.
type extensionKind struct {
	tag  uint8
	name string
	// oid and critical are the extension's in X.509; a future extension brings
	// its own.
	oid      asn1.ObjectIdentifier
	critical bool
	// readTLV reads the value whose element is el, and readDER the content of
	// the octet string. A nil extension without an error is one that says
	// nothing, and is not listed.
	readTLV func(d *tlv.Decoder, el tlv.Element) (Extension, error)
	readDER func(value []byte) (Extension, error)
}

// The tags of the extensions list (Core §6.5.11).
const (
	extTagBasicConstraints uint8 = iota + 1
	extTagKeyUsage
	extTagExtendedKeyUsage
	extTagSubjectKeyID
	extTagAuthorityKeyID
	extTagFutureExtension
)

// extensionKinds are the extensions of a Matter certificate. In TLV each has a
// type of its own, as in matter.js's schema
// (packages/protocol/src/certificate/kinds/definitions/operational.ts:37-50 at
// effbe2151).
var extensionKinds = []extensionKind{
	{extTagBasicConstraints, "basic-constraints", asn1.ObjectIdentifier{2, 5, 29, 19}, true, basicConstraintsFromTLV, basicConstraintsFromDER},
	{extTagKeyUsage, "key-usage", asn1.ObjectIdentifier{2, 5, 29, 15}, true, keyUsageFromTLV, keyUsageFromDER},
	{extTagExtendedKeyUsage, "extended-key-usage", asn1.ObjectIdentifier{2, 5, 29, 37}, true, extendedKeyUsageFromTLV, extendedKeyUsageFromDER},
	{extTagSubjectKeyID, "subject-key-id", asn1.ObjectIdentifier{2, 5, 29, 14}, false, subjectKeyIDFromTLV, subjectKeyIDFromDER},
	{extTagAuthorityKeyID, "authority-key-id", asn1.ObjectIdentifier{2, 5, 29, 35}, false, authorityKeyIDFromTLV, authorityKeyIDFromDER},
	{extTagFutureExtension, "future-extension", nil, false, futureExtensionFromTLV, nil},
}

// kindOf is the kind of the extensions with tag, nil for none.
func kindOf(tag uint8) *extensionKind {
	i := slices.IndexFunc(extensionKinds, func(k extensionKind) bool { return k.tag == tag })
	if i < 0 {
		return nil
	}
	return &extensionKinds[i]
}

func (BasicConstraints) tag() uint8 { return extTagBasicConstraints }
func (KeyUsage) tag() uint8         { return extTagKeyUsage }
func (ExtendedKeyUsage) tag() uint8 { return extTagExtendedKeyUsage }
func (SubjectKeyID) tag() uint8     { return extTagSubjectKeyID }
func (AuthorityKeyID) tag() uint8   { return extTagAuthorityKeyID }
func (FutureExtension) tag() uint8  { return extTagFutureExtension }

// extensionOf is e's extension of the type T, the zero value without one.
func extensionOf[T Extension](e Extensions) (v T, ok bool) {
	for _, x := range e {
		if v, ok = x.(T); ok {
			return v, true
		}
	}
	return v, false
}

// BasicConstraints is e's, the zero value without one.
func (e Extensions) BasicConstraints() (bc BasicConstraints, ok bool) {
	return extensionOf[BasicConstraints](e)
}

// KeyUsage is e's, 0 without one.
func (e Extensions) KeyUsage() (usage KeyUsage, ok bool) { return extensionOf[KeyUsage](e) }

// ExtendedKeyUsage is e's, nil without one.
func (e Extensions) ExtendedKeyUsage() (usage ExtendedKeyUsage, ok bool) {
	return extensionOf[ExtendedKeyUsage](e)
}

// SubjectKeyID is e's, nil without one.
func (e Extensions) SubjectKeyID() []byte {
	id, _ := extensionOf[SubjectKeyID](e)
	return id
}

// AuthorityKeyID is e's, nil without one.
func (e Extensions) AuthorityKeyID() []byte {
	id, _ := extensionOf[AuthorityKeyID](e)
	return id
}

// check refuses a list no certificate can have: an entry that is none, and one
// of the five kinds twice, as a certificate with either is refused when it is
// read.
func (e Extensions) check() error {
	for i, x := range e {
		if x == nil {
			return fmt.Errorf("%w: an extension that is none", ErrMalformed)
		}
		if err := e[:i].admits(x.tag()); err != nil {
			return err
		}
	}
	return nil
}

// admits refuses a further extension with tag when e has the one there can be.
func (e Extensions) admits(tag uint8) error {
	if tag != extTagFutureExtension && e.has(tag) {
		return repeated(tag)
	}
	return nil
}

func repeated(tag uint8) error { return fmt.Errorf("%w: extension %d repeated", ErrMalformed, tag) }

func (e Extensions) has(tag uint8) bool {
	return slices.ContainsFunc(e, func(x Extension) bool { return x.tag() == tag })
}

// missing refuses extensions without one of those every kind of certificate
// has (packages/protocol/src/certificate/kinds/Certificate.ts:384-388 at
// effbe2151, REQUIRED_EXTENSIONS).
func (e Extensions) missing() error {
	for _, t := range []uint8{extTagBasicConstraints, extTagKeyUsage, extTagSubjectKeyID, extTagAuthorityKeyID} {
		if !e.has(t) {
			return fmt.Errorf("%w: a mandatory extension is missing: %s", ErrMalformed, kindOf(t).name)
		}
	}
	return nil
}

// --- TLV ---

// decodeExtensions reads the members of the extensions list d has just entered,
// each at its own type and, but for a future one, at most once
// (R2-P6-wire-0103); a member with another tag is passed over. Mirrors
// matter.js's list, which keeps the order and refuses a member given twice
// (packages/types/src/tlv/TlvObject.ts:230-232 at effbe2151).
func decodeExtensions(d *tlv.Decoder) (Extensions, error) {
	var ext Extensions
	for {
		el, err := d.Next()
		if err != nil {
			return ext, fmt.Errorf("%w: extension child: %w", ErrTruncated, err)
		}
		if el.IsEndContainer {
			return ext, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			return ext, fmt.Errorf("%w: extension entry with non-context tag", ErrMalformed)
		}
		kind := kindOf(uint8(el.Tag.Number & 0xFF))
		if kind == nil {
			if el.IsContainer {
				if err := skipContainer(d); err != nil {
					return ext, fmt.Errorf("unknown extension container tag %d: %w", el.Tag.Number, err)
				}
			}
			continue
		}
		if err := ext.admits(kind.tag); err != nil {
			return ext, err
		}
		x, err := kind.readTLV(d, el)
		if err != nil {
			return ext, fmt.Errorf("%s: %w", kind.name, err)
		}
		ext = append(ext, x)
	}
}

// encodeExtensions writes ext as the extensions list, as it is listed.
func encodeExtensions(e *tlv.Encoder, ext Extensions) error {
	if err := ext.check(); err != nil {
		return err
	}
	e.StartList(tlv.ContextTag(tagExtensions))
	for _, x := range ext {
		if err := x.putTLV(e, tlv.ContextTag(x.tag())); err != nil {
			return err
		}
	}
	return e.EndContainer()
}

// The members of the basic constraints.
const (
	bcTagIsCA    uint8 = 1
	bcTagPathLen uint8 = 2
)

func basicConstraintsFromTLV(d *tlv.Decoder, el tlv.Element) (Extension, error) {
	if el.Type != tlv.TypeStructure {
		return nil, fmt.Errorf("%w: not a structure (type 0x%02X)", ErrMalformed, el.Type)
	}
	var bc BasicConstraints
	seenIsCA := false
	for {
		el, err := d.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: child: %w", ErrTruncated, err)
		}
		if el.IsEndContainer {
			if !seenIsCA { // written even when false (operational.ts:41 at effbe2151)
				return nil, fmt.Errorf("%w: isCA is missing", ErrMalformed)
			}
			return bc, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			return nil, fmt.Errorf("%w: entry with non-context tag", ErrMalformed)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case bcTagIsCA:
			if el.Type != tlv.TypeBoolTrue && el.Type != tlv.TypeBoolFalse {
				return nil, fmt.Errorf("%w: isCA: TLV type 0x%02X, want a boolean", ErrMalformed, uint8(el.Type))
			}
			bc.IsCA, seenIsCA = el.Type == tlv.TypeBoolTrue, true
		case bcTagPathLen:
			// 8 bits (operational.ts:42 at effbe2151): a wider value is
			// refused, not cut to its low byte.
			v, err := uintField(el, 8, "pathLen")
			if err != nil {
				return nil, err
			}
			bc.HasPathLen, bc.PathLen = true, uint8(v) //nolint:gosec // G115: uintField bounded v to 8 bits
		default:
			if el.IsContainer {
				if err := skipContainer(d); err != nil {
					return nil, fmt.Errorf("unknown tag %d: %w", el.Tag.Number, err)
				}
			}
		}
	}
}

func (bc BasicConstraints) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.StartStruct(tag)
	e.PutBool(tlv.ContextTag(bcTagIsCA), bc.IsCA)
	if bc.HasPathLen {
		e.PutUint(tlv.ContextTag(bcTagPathLen), uint64(bc.PathLen))
	}
	return e.EndContainer()
}

func keyUsageFromTLV(_ *tlv.Decoder, el tlv.Element) (Extension, error) {
	v, err := uintField(el, 16, "flags")
	if err != nil {
		return nil, err
	}
	return KeyUsage(v), nil //nolint:gosec // G115: uintField bounded v to 16 bits
}

func (u KeyUsage) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.PutUint(tag, uint64(u))
	return nil
}

func extendedKeyUsageFromTLV(d *tlv.Decoder, el tlv.Element) (Extension, error) {
	if el.Type != tlv.TypeArray {
		return nil, fmt.Errorf("%w: not an array (type 0x%02X)", ErrMalformed, el.Type)
	}
	var usage ExtendedKeyUsage
	for {
		el, err := d.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: array child: %w", ErrTruncated, err)
		}
		if el.IsEndContainer {
			return usage, nil
		}
		// matter.js refuses an entry with a tag too
		// (packages/types/src/tlv/TlvArray.ts:78 at effbe2151).
		if el.Tag.Kind != tlv.TagKindAnonymous {
			return nil, fmt.Errorf("%w: entry with a tag", ErrMalformed)
		}
		v, err := uintField(el, 8, "entry")
		if err != nil {
			return nil, err
		}
		usage = append(usage, KeyPurpose(v)) //nolint:gosec // G115: uintField bounded v to 8 bits
	}
}

func (u ExtendedKeyUsage) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.StartArray(tag)
	for _, p := range u {
		e.PutUint(tlv.AnonymousTag(), uint64(p))
	}
	return e.EndContainer()
}

// keyIDFromTLV is a key identifier, 160 bits
// (packages/protocol/src/certificate/kinds/definitions/operational.ts:47-48 at
// effbe2151).
func keyIDFromTLV(el tlv.Element) ([]byte, error) {
	v, err := octetsField(el, "key identifier")
	if err != nil {
		return nil, err
	}
	if len(v) != keyIDSize {
		return nil, fmt.Errorf("%w: %d bytes, want %d", ErrMalformed, len(v), keyIDSize)
	}
	return v, nil
}

func subjectKeyIDFromTLV(_ *tlv.Decoder, el tlv.Element) (Extension, error) {
	v, err := keyIDFromTLV(el)
	return SubjectKeyID(v), err
}

func (id SubjectKeyID) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.PutOctets(tag, id)
	return nil
}

func authorityKeyIDFromTLV(_ *tlv.Decoder, el tlv.Element) (Extension, error) {
	v, err := keyIDFromTLV(el)
	return AuthorityKeyID(v), err
}

func (id AuthorityKeyID) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.PutOctets(tag, id)
	return nil
}

func futureExtensionFromTLV(_ *tlv.Decoder, el tlv.Element) (Extension, error) {
	v, err := octetsField(el, "value")
	return FutureExtension(v), err
}

func (x FutureExtension) putTLV(e *tlv.Encoder, tag tlv.Tag) error {
	e.PutOctets(tag, x)
	return nil
}

// --- X.509 ---

// derExtensions reads the [3] Extensions: those of the Matter kinds by their
// object identifiers, in their order; one without its octet string is refused,
// and one of another kind is not read, whatever it holds
// (packages/protocol/src/certificate/kinds/Certificate.ts:431-596 at
// effbe2151, parseExtensions). A kind that comes twice is refused, one that said
// nothing included (BD-Matter-DERExtensionOnce).
func derExtensions(ctx asn1.RawValue) (Extensions, error) {
	seqs, err := derChildren(ctx.Bytes)
	if err != nil || len(seqs) != 1 {
		return nil, fmt.Errorf("%w: invalid extensions structure", ErrMalformed)
	}
	list, err := derChildren(seqs[0].Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid extensions structure", ErrMalformed)
	}
	var ext Extensions
	var seen []uint8 // the kinds, those that say nothing too
	for _, e := range list {
		parts, err := derChildren(e.Bytes)
		if err != nil || len(parts) < 2 || parts[0].Tag != asn1.TagOID {
			continue
		}
		var oid asn1.ObjectIdentifier
		if _, err := asn1.Unmarshal(parts[0].FullBytes, &oid); err != nil {
			continue
		}
		value := parts[1]
		if len(parts) > 2 && parts[1].Tag == asn1.TagBoolean {
			value = parts[2]
			// The critical flag has one content byte, whatever the extension
			// (Certificate.ts:391-397, :460-463 at effbe2151).
			if n := len(parts[1].Bytes); n != 1 {
				return nil, fmt.Errorf("%w: critical flag of an extension is a BOOLEAN of %d bytes", ErrMalformed, n)
			}
		}
		i := slices.IndexFunc(extensionKinds, func(k extensionKind) bool { return k.oid != nil && k.oid.Equal(oid) })
		if i < 0 {
			continue
		}
		kind := &extensionKinds[i]
		if value.Tag != asn1.TagOctetString || value.Class != asn1.ClassUniversal {
			return nil, fmt.Errorf("%w: extension %v has no value", ErrMalformed, oid)
		}
		if slices.Contains(seen, kind.tag) {
			return nil, repeated(kind.tag)
		}
		seen = append(seen, kind.tag)
		x, err := kind.readDER(value.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrMalformed, kind.name, err)
		}
		if x != nil {
			ext = append(ext, x)
		}
	}
	return ext, ext.missing()
}

// x509Extension is one X.509 v3 Extension.
type x509Extension struct {
	ID       asn1.ObjectIdentifier
	Critical bool `asn1:"optional"`
	Value    []byte
}

// buildExtensions is ext as the X.509 extensions, as it is listed: the order is
// part of the signed bytes, and a list in tag order fails the signatures of
// Amazon's and SmartThings' roots (matter.js's fixtures,
// packages/protocol/test/certificate/TestCertificates.ts:86-128 at effbe2151).
// matter.js walks its object in the order it was read as well
// (packages/protocol/src/certificate/kinds/Certificate.ts:199 at effbe2151).
func buildExtensions(ext Extensions) ([]asn1.RawValue, error) {
	if err := ext.check(); err != nil {
		return nil, err
	}
	out := make([]asn1.RawValue, 0, len(ext))
	for _, x := range ext {
		kind := kindOf(x.tag())
		der, err := x.derValue()
		if err == nil && kind.oid != nil {
			der, err = asn1.Marshal(x509Extension{ID: kind.oid, Critical: kind.critical, Value: der})
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", kind.name, err)
		}
		out = append(out, asn1.RawValue{FullBytes: der})
	}
	return out, nil
}

func basicConstraintsFromDER(value []byte) (Extension, error) {
	var der struct {
		IsCA    bool          `asn1:"optional"`
		PathLen asn1.RawValue `asn1:"optional"`
	}
	if _, err := asn1.Unmarshal(value, &der); err != nil {
		return nil, err
	}
	bc := BasicConstraints{IsCA: der.IsCA}
	// The pathLenConstraint counts only when it is an INTEGER, whose content
	// is taken unsigned (derUnsignedInteger, Certificate.ts:400-406, :505-509
	// at effbe2151): a negative one is its two's-complement bytes, never
	// absent. TLV has 8 bits for it (operational.ts:42); a wider one is
	// refused, not cut to its low byte.
	if p := der.PathLen; len(p.FullBytes) > 0 && p.Class == asn1.ClassUniversal && p.Tag == asn1.TagInteger {
		if len(p.Bytes) == 0 {
			return nil, errors.New("mattercert: pathLenConstraint is an INTEGER without content")
		}
		n := new(big.Int).SetBytes(p.Bytes)
		if !n.IsUint64() || n.Uint64() > math.MaxUint8 {
			return nil, fmt.Errorf("mattercert: pathLenConstraint %s exceeds 255", n)
		}
		bc.HasPathLen, bc.PathLen = true, uint8(n.Uint64()) //nolint:gosec // 0..255, checked above
	}
	return bc, nil
}

// derValue goes by what the certificate has (RFC 5280 §4.2.1.9), as it is
// signed: a cA that is false is left out, as matter.js's
// BasicConstraints deletes it
// (packages/general/src/crypto/X509.ts:156-160 at effbe2151), and a
// pathLen is written whenever there is one, 0 included — the ICACs of Amazon
// and SmartThings have it under their signature. connectedhomeip goes by the
// tag too (src/credentials/CHIPCertToX509.cpp:243-249 at 043d5633).
func (bc BasicConstraints) derValue() ([]byte, error) {
	if bc.HasPathLen {
		return asn1.Marshal(struct {
			IsCA    bool `asn1:"optional"`
			PathLen int
		}{bc.IsCA, int(bc.PathLen)})
	}
	return asn1.Marshal(struct {
		IsCA bool `asn1:"optional"`
	}{bc.IsCA})
}

// keyUsageFromDER reads the BIT STRING of a key usage. One without an octet of
// bits is no extension, so the certificate lacks the key usage it must have; one
// with an octet and no bit set is a key usage without a flag
// (packages/protocol/src/certificate/kinds/Certificate.ts:518-523 and
// Certificate.ts:589-593 at effbe2151).
func keyUsageFromDER(value []byte) (Extension, error) {
	var bits asn1.BitString
	if _, err := asn1.Unmarshal(value, &bits); err != nil {
		return nil, err
	}
	if len(bits.Bytes) == 0 {
		return nil, nil //nolint:nilnil // it states no usage: nothing to list, and nothing wrong in itself
	}
	var usage KeyUsage
	for i := range 9 { // the usages RFC 5280 §4.2.1.3 names
		if bits.At(i) == 1 {
			usage |= 1 << i
		}
	}
	return usage, nil
}

// derValue is the flags as a BIT STRING without trailing zero bits, the lowest
// flag first. No flag is no octet of bits, as connectedhomeip writes it
// (src/lib/asn1/ASN1Writer.cpp:189-192 at 043d5633); matter.js writes an octet
// of eight unused bits, which is no DER
// (packages/general/src/codec/DerCodec.ts:400-405 at effbe2151).
func (u KeyUsage) derValue() ([]byte, error) {
	var bits asn1.BitString
	for i := range 16 {
		if u&(1<<i) == 0 {
			continue
		}
		for len(bits.Bytes) <= i/8 {
			bits.Bytes = append(bits.Bytes, 0)
		}
		bits.Bytes[i/8] |= 0x80 >> (i % 8)
		bits.BitLength = i + 1
	}
	return asn1.Marshal(bits)
}

// extendedKeyUsageFromDER reads the purposes Matter knows. One that names none
// of them says nothing (Certificate.ts:538-571 at effbe2151).
func extendedKeyUsageFromDER(value []byte) (Extension, error) {
	var oids []asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(value, &oids); err != nil {
		return nil, err
	}
	var usage ExtendedKeyUsage
	for _, oid := range oids {
		for _, p := range keyPurposes {
			if p.oid.Equal(oid) {
				usage = append(usage, p.purpose)
			}
		}
	}
	if len(usage) == 0 {
		return nil, nil //nolint:nilnil // nothing to list, and nothing wrong
	}
	return usage, nil
}

func (u ExtendedKeyUsage) derValue() ([]byte, error) {
	oids := make([]asn1.ObjectIdentifier, 0, len(u))
	for _, purpose := range u {
		i := slices.IndexFunc(keyPurposes, func(p keyPurposeID) bool { return p.purpose == purpose })
		if i < 0 {
			return nil, fmt.Errorf("%w: value %d", ErrUnsupportedAlgorithm, purpose)
		}
		oids = append(oids, keyPurposes[i].oid)
	}
	return asn1.Marshal(oids)
}

func subjectKeyIDFromDER(value []byte) (Extension, error) {
	var id []byte
	if _, err := asn1.Unmarshal(value, &id); err != nil {
		return nil, err
	}
	return SubjectKeyID(id), nil
}

func (id SubjectKeyID) derValue() ([]byte, error) { return asn1.Marshal([]byte(id)) }

// authorityKeyIdentifier is the X.509 form, of which Matter has the first
// member alone.
type authorityKeyIdentifier struct {
	KeyID []byte `asn1:"optional,tag:0"`
}

func authorityKeyIDFromDER(value []byte) (Extension, error) {
	var aki authorityKeyIdentifier
	if _, err := asn1.Unmarshal(value, &aki); err != nil {
		return nil, err
	}
	if len(aki.KeyID) == 0 {
		return nil, nil //nolint:nilnil // it names no key: nothing to list, and nothing wrong
	}
	return AuthorityKeyID(aki.KeyID), nil
}

func (id AuthorityKeyID) derValue() ([]byte, error) {
	return asn1.Marshal(authorityKeyIdentifier{KeyID: id})
}

// derValue is the extension as it came, the whole of it: its object identifier
// is its own.
func (x FutureExtension) derValue() ([]byte, error) {
	var raw asn1.RawValue
	if _, err := asn1.Unmarshal(x, &raw); err != nil {
		return nil, err
	}
	return raw.FullBytes, nil
}
