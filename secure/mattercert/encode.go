// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"fmt"

	"thingfabric.dev/go-fabric/tlv"
)

// Encode writes c as a Matter TLV operational certificate — the bytes
// [Decode] reads, with the signature — in the schema's field order, the
// DN attributes and the extensions in the order c records
// ([DistinguishedName].Order, [CertificateExtensions].Order; the canonical
// order when a caller built c without one). A certificate that came
// through Decode encodes to the bytes it was decoded from. Mirrors
// matter.js packages/protocol/src/certificate/kinds/Noc.ts:58-60
// asSignedTlv (Rcac.ts, Icac.ts alike) over the schema of
// packages/protocol/src/certificate/kinds/definitions/operational.ts:124-154
// at effbe2151, whose extension list is a TlvTaggedListPreservingOrder
// (:37) and whose DN lists are a TlvDistinguishedName (:111).
func Encode(c *Certificate) ([]byte, error) {
	if c == nil {
		return nil, fmt.Errorf("%w: nil certificate", ErrMalformed)
	}
	e := tlv.NewEncoder()
	e.StartStruct(tlv.AnonymousTag())
	e.PutOctets(tlv.ContextTag(tagSerialNumber), c.SerialNumber)
	e.PutUint(tlv.ContextTag(tagSignatureAlgorithm), c.SignatureAlgorithm)
	if err := encodeDN(e, tagIssuer, &c.Issuer); err != nil {
		return nil, fmt.Errorf("issuer: %w", err)
	}
	e.PutUint(tlv.ContextTag(tagNotBefore), c.NotBefore)
	e.PutUint(tlv.ContextTag(tagNotAfter), c.NotAfter)
	if err := encodeDN(e, tagSubject, &c.Subject); err != nil {
		return nil, fmt.Errorf("subject: %w", err)
	}
	e.PutUint(tlv.ContextTag(tagPublicKeyAlgorithm), c.PublicKeyAlgorithm)
	e.PutUint(tlv.ContextTag(tagEllipticCurveID), c.EllipticCurveID)
	e.PutOctets(tlv.ContextTag(tagEllipticCurvePub), c.PublicKey)
	if err := encodeExtensions(e, &c.Extensions); err != nil {
		return nil, fmt.Errorf("extensions: %w", err)
	}
	e.PutOctets(tlv.ContextTag(tagSignature), c.Signature)
	if err := e.EndContainer(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return e.Bytes()
}

// encodeDN writes dn as the TLV list of tag, every attribute in dn's
// arrival order — the Matter ids as the 64-bit (CATs 32-bit) unsigned
// integers the DN TLV carries (operational.ts:69-110), the standard X.520
// attributes as UTF-8 strings under their tags (1-16, 129-143).
func encodeDN(e *tlv.Encoder, tag uint8, dn *DistinguishedName) error {
	order := dn.Order
	if len(order) == 0 {
		order = canonicalDNOrder(dn)
	}
	e.StartList(tlv.ContextTag(tag))
	catIdx, attrIdx := 0, 0
	for _, t := range order {
		switch t {
		case dnTagMatterNodeID:
			e.PutUint(tlv.ContextTag(t), uint64(dn.MatterNodeID))
		case dnTagMatterICACID:
			e.PutUint(tlv.ContextTag(t), dn.MatterICACID)
		case dnTagMatterRCACID:
			e.PutUint(tlv.ContextTag(t), dn.MatterRCACID)
		case dnTagMatterFabricID:
			e.PutUint(tlv.ContextTag(t), uint64(dn.MatterFabricID))
		case dnTagMatterVVSID:
			e.PutUint(tlv.ContextTag(t), dn.MatterVVSID)
		case dnTagMatterFirmwareSignID:
			e.PutUint(tlv.ContextTag(t), dn.MatterFirmwareSigningID)
		case dnTagMatterCASEAuth:
			if catIdx >= len(dn.CASEAuthTags) {
				return fmt.Errorf("%w: CAT order entry without value", ErrMalformed)
			}
			e.PutUint(tlv.ContextTag(t), uint64(dn.CASEAuthTags[catIdx]))
			catIdx++
		default:
			if !isStandardDNTag(t) {
				return fmt.Errorf("%w: unknown DN tag %d in order", ErrMalformed, t)
			}
			if attrIdx >= len(dn.Attributes) {
				return fmt.Errorf("%w: DN attribute order entry without value", ErrMalformed)
			}
			e.PutUTF8(tlv.ContextTag(t), dn.Attributes[attrIdx].Value)
			attrIdx++
		}
	}
	if len(dn.Order) != 0 {
		if tag, missing := missingFromOrder(dn); missing {
			return fmt.Errorf("%w: DN order leaves out attribute %d, which the DN carries", ErrMalformed, tag)
		}
	}
	return e.EndContainer()
}

// canonicalDNOrder lists the attributes of a DistinguishedName built
// without Order in the order this encoder writes them, which is not the
// order of their tags: the ids from the root's down to the fabric's, the VVS
// and the firmware signer's, then the CATs and the standard attributes. The
// bytes of a certificate built so, and its signature, rest on it.
func canonicalDNOrder(dn *DistinguishedName) []uint8 {
	var order []uint8
	if dn.HasRCACID {
		order = append(order, dnTagMatterRCACID)
	}
	if dn.HasICACID {
		order = append(order, dnTagMatterICACID)
	}
	if dn.HasNodeID {
		order = append(order, dnTagMatterNodeID)
	}
	if dn.HasFabricID {
		order = append(order, dnTagMatterFabricID)
	}
	if dn.HasVVSID {
		order = append(order, dnTagMatterVVSID)
	}
	if dn.HasFirmwareSigningID {
		order = append(order, dnTagMatterFirmwareSignID)
	}
	for range dn.CASEAuthTags {
		order = append(order, dnTagMatterCASEAuth)
	}
	for _, a := range dn.Attributes {
		order = append(order, a.Tag)
	}
	return order
}

// missingFromOrder returns an attribute dn carries and its Order does not
// name, or names fewer times than dn holds it.
func missingFromOrder(dn *DistinguishedName) (tag uint8, missing bool) {
	var named [256]int
	for _, t := range dn.Order {
		named[t]++
	}
	for _, t := range canonicalDNOrder(dn) {
		if named[t] == 0 {
			return t, true
		}
		named[t]--
	}
	return 0, false
}

// encodeExtensions writes the extensions list (top-level tag 10) in ext's
// arrival order: basic-constraints as the struct {is-ca, path-len?},
// key-usage as the 16-bit bitmap, extended-key-usage as the array of
// key-purpose ids, the key identifiers as octet strings and every future
// extension as its raw DER (operational.ts:112-121).
func encodeExtensions(e *tlv.Encoder, ext *CertificateExtensions) error {
	order := ext.Order
	if len(order) == 0 {
		order = canonicalExtensionOrder(ext)
	}
	e.StartList(tlv.ContextTag(tagExtensions))
	futureIdx := 0
	for _, t := range order {
		switch t {
		case extTagBasicConstraints:
			e.StartStruct(tlv.ContextTag(t))
			e.PutBool(tlv.ContextTag(extBCInnerTagIsCa), ext.BasicConstraintsIsCA)
			if ext.BasicConstraintsHasPathLen {
				e.PutUint(tlv.ContextTag(extBCInnerTagPathLen), uint64(ext.BasicConstraintsPathLen))
			}
			if err := e.EndContainer(); err != nil {
				return err
			}
		case extTagKeyUsage:
			e.PutUint(tlv.ContextTag(t), uint64(ext.KeyUsage))
		case extTagExtendedKeyUsage:
			e.StartArray(tlv.ContextTag(t))
			for _, v := range ext.ExtendedKeyUsage {
				e.PutUint(tlv.AnonymousTag(), uint64(v))
			}
			if err := e.EndContainer(); err != nil {
				return err
			}
		case extTagSubjectKeyID:
			e.PutOctets(tlv.ContextTag(t), ext.SubjectKeyID)
		case extTagAuthorityKeyID:
			e.PutOctets(tlv.ContextTag(t), ext.AuthorityKeyID)
		case extTagFutureExtension:
			if futureIdx >= len(ext.FutureExtensions) {
				return fmt.Errorf("%w: future-extension order entry without value", ErrMalformed)
			}
			e.PutOctets(tlv.ContextTag(t), ext.FutureExtensions[futureIdx])
			futureIdx++
		default:
			return fmt.Errorf("%w: unknown extension tag %d in order", ErrMalformed, t)
		}
	}
	return e.EndContainer()
}
