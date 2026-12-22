// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"encoding/asn1"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// DistinguishedName is the subject or the issuer of a [Certificate]: its
// attributes in the order the certificate has them. The signature covers that
// order, so a name is read, written and signed as it is listed.
type DistinguishedName []RDN

// RDN is one attribute of a [DistinguishedName]. A Matter attribute has its
// value in ID; a standard X.520 attribute, of tag 1 to 16 or, as a
// PrintableString, 129 to 143, in Text.
type RDN struct {
	Tag  DNTag
	ID   uint64
	Text string
}

// DNTag is the tag of a [DistinguishedName]'s attribute in a TLV certificate
// (Core §6.5.6.1).
type DNTag uint8

// The Matter attributes. A name has each at most once, but for CASE
// Authenticated Tags.
const (
	DNNodeID            DNTag = 17 // matter-node-id: a NOC's subject
	DNFirmwareSigningID DNTag = 18 // matter-firmware-signing-id
	DNICACID            DNTag = 19 // matter-icac-id: an ICAC's subject
	DNRCACID            DNTag = 20 // matter-rcac-id: a root's subject
	DNFabricID          DNTag = 21 // matter-fabric-id: a NOC's subject, on a CA optional
	DNCASEAuthTag       DNTag = 22 // matter-noc-cat, 32 bits: a NOC's subject, repeatable
	DNVVSID             DNTag = 23 // matter-vvs-id: a VVSC's subject
)

// The standard attributes: tags 1 to 15 carry one as a UTF8String, 129 to 143
// the same ones as a PrintableString, 16 is domainComponent, an IA5String
// (matter.js packages/protocol/src/certificate/kinds/definitions/operational.ts:71-112
// at effbe2151).
const (
	dnStandardFirst  DNTag = 1
	dnStandardLast   DNTag = 16
	dnPrintableFirst DNTag = 129
	dnPrintableLast  DNTag = 143
)

// matterRDN is how a Matter attribute is written: bits wide in TLV, as so
// many upper-case hexadecimal digits under oid in X.509.
type matterRDN struct {
	tag  DNTag
	bits int
	oid  asn1.ObjectIdentifier
}

// matterRDNs are the Matter attributes, whose object identifiers are
// 1.3.6.1.4.1.37244.1.n (matter.js
// packages/protocol/src/certificate/kinds/definitions/asn.ts:93-114 at
// effbe2151).
var matterRDNs = []matterRDN{
	{DNNodeID, 64, oidMatterNodeID},
	{DNFirmwareSigningID, 64, oidMatterFirmwareSigningID},
	{DNICACID, 64, oidMatterICACID},
	{DNRCACID, 64, oidMatterRCACID},
	{DNFabricID, 64, oidMatterFabricID},
	{DNCASEAuthTag, 32, oidMatterCASEAuthTag},
	{DNVVSID, 64, oidMatterVVSID},
}

func (t DNTag) matter() (matterRDN, bool) {
	i := slices.IndexFunc(matterRDNs, func(m matterRDN) bool { return m.tag == t })
	if i < 0 {
		return matterRDN{}, false
	}
	return matterRDNs[i], true
}

// fits refuses an id the attribute has no room for.
func (m matterRDN) fits(id uint64) error {
	if id>>(m.bits-1)>>1 != 0 {
		return fmt.Errorf("%w: DN attribute %d: value %d exceeds %d bits", ErrMalformed, m.tag, id, m.bits)
	}
	return nil
}

// standard reports a tag of a standard X.520 attribute.
func (t DNTag) standard() bool {
	return t >= dnStandardFirst && t <= dnStandardLast || t >= dnPrintableFirst && t <= dnPrintableLast
}

// Has reports whether dn carries an attribute of tag.
func (dn DistinguishedName) Has(tag DNTag) bool {
	return slices.ContainsFunc(dn, func(a RDN) bool { return a.Tag == tag })
}

// id is the value of the Matter attribute tag, 0 without one.
func (dn DistinguishedName) id(tag DNTag) uint64 {
	for _, a := range dn {
		if a.Tag == tag {
			return a.ID
		}
	}
	return 0
}

// NodeID is the matter-node-id; 0, which no node has, without one.
func (dn DistinguishedName) NodeID() datatype.NodeID { return datatype.NodeID(dn.id(DNNodeID)) }

// FabricID is the matter-fabric-id; 0, which no fabric has, without one.
func (dn DistinguishedName) FabricID() datatype.FabricID { return datatype.FabricID(dn.id(DNFabricID)) }

// RCACID is the matter-rcac-id. 0 is a root's id too: [DistinguishedName.Has]
// tells it from none.
func (dn DistinguishedName) RCACID() uint64 { return dn.id(DNRCACID) }

// ICACID is the matter-icac-id. 0 is an ICAC's id too:
// [DistinguishedName.Has] tells it from none.
func (dn DistinguishedName) ICACID() uint64 { return dn.id(DNICACID) }

// CASEAuthTags are the matter-noc-cat attributes in their order, nil without
// one.
func (dn DistinguishedName) CASEAuthTags() []uint32 {
	var cats []uint32
	for _, a := range dn {
		if a.Tag == DNCASEAuthTag {
			cats = append(cats, uint32(a.ID)) //nolint:gosec // every reader and the encoder hold it to 32 bits
		}
	}
	return cats
}

// add appends a, unless it repeats a Matter attribute that a name has once
// (matter.js packages/protocol/src/certificate/kinds/DistinguishedName.ts:277-283
// at effbe2151).
func (dn *DistinguishedName) add(a RDN) error {
	if _, matter := a.Tag.matter(); matter && a.Tag != DNCASEAuthTag && dn.Has(a.Tag) {
		return fmt.Errorf("%w: dn attribute %d repeated", ErrMalformed, a.Tag)
	}
	*dn = append(*dn, a)
	return nil
}

// decodeDN reads the attributes of a name's TLV list, whose start d has
// passed, up to its end. An attribute this module does not know is left out.
func decodeDN(d *tlv.Decoder) (DistinguishedName, error) {
	var dn DistinguishedName
	for {
		el, err := d.Next()
		if err != nil {
			return dn, fmt.Errorf("%w: dn child: %w", ErrTruncated, err)
		}
		if el.IsEndContainer {
			return dn, nil
		}
		if el.Tag.Kind != tlv.TagKindContext {
			return dn, fmt.Errorf("%w: dn entry with non-context tag", ErrMalformed)
		}
		a := RDN{Tag: DNTag(el.Tag.Number)} //nolint:gosec // a context tag is 8 bits
		if m, ok := a.Tag.matter(); ok {
			if a.ID, err = uintField(el, uint(m.bits), fmt.Sprintf("dn attribute %d", a.Tag)); err != nil { //nolint:gosec // 32 or 64
				return dn, err
			}
		} else if a.Tag.standard() {
			if el.Type < tlv.TypeUTF8Str1 || el.Type > tlv.TypeUTF8Str8 {
				return dn, fmt.Errorf("%w: dn attribute %d is not a UTF-8 string", ErrMalformed, a.Tag)
			}
			a.Text = el.String
		} else {
			if el.IsContainer {
				if err := skipContainer(d); err != nil {
					return dn, err
				}
			}
			continue
		}
		if err := dn.add(a); err != nil {
			return dn, err
		}
	}
}

// encodeDN writes dn as the TLV list of tag.
func encodeDN(e *tlv.Encoder, tag uint8, dn DistinguishedName) error {
	e.StartList(tlv.ContextTag(tag))
	for _, a := range dn {
		if m, ok := a.Tag.matter(); ok {
			if err := m.fits(a.ID); err != nil {
				return err
			}
			e.PutUint(tlv.ContextTag(uint8(a.Tag)), a.ID)
		} else if a.Tag.standard() {
			e.PutUTF8(tlv.ContextTag(uint8(a.Tag)), a.Text)
		} else {
			return fmt.Errorf("%w: unknown DN tag %d", ErrMalformed, a.Tag)
		}
	}
	return e.EndContainer()
}

// dnToDER is dn as an X.509 Name: a sequence of sets of one attribute each.
func dnToDER(dn DistinguishedName) (asn1.RawValue, error) {
	name := make([]rdnSET, 0, len(dn))
	for _, a := range dn {
		var attr rdnAttribute
		if m, ok := a.Tag.matter(); ok {
			if err := m.fits(a.ID); err != nil {
				return asn1.RawValue{}, err
			}
			attr = rdnAttribute{m.oid, asn1.RawValue{Tag: asn1.TagUTF8String, Bytes: fmt.Appendf(nil, "%0*X", m.bits/4, a.ID)}}
		} else if oid, asn1Tag, ok := standardDNAttribute(a.Tag); ok {
			attr = rdnAttribute{oid, asn1.RawValue{Tag: asn1Tag, Bytes: []byte(a.Text)}}
		} else {
			return asn1.RawValue{}, fmt.Errorf("%w: unknown DN tag %d", ErrMalformed, a.Tag)
		}
		name = append(name, rdnSET{attr})
	}
	der, err := asn1.Marshal(name)
	if err != nil {
		return asn1.RawValue{}, fmt.Errorf("matter cert: name: %w", err)
	}
	return asn1.RawValue{FullBytes: der}, nil
}

// rdnSET is a RelativeDistinguishedName: encoding/asn1 writes a slice whose
// type's name ends so as a SET.
type rdnSET []rdnAttribute

// derDN reads an X.509 Name. An attribute under an identifier this module does
// not know is left out, and so is what does not read as an attribute.
func derDN(name asn1.RawValue) (DistinguishedName, error) {
	var dn DistinguishedName
	sets, err := derChildren(name.Bytes)
	if err != nil {
		return dn, fmt.Errorf("%w: invalid subject/issuer structure", ErrMalformed)
	}
	for _, set := range sets {
		attrs, err := derChildren(set.Bytes)
		if err != nil {
			continue
		}
		for _, attr := range attrs {
			a, known, err := derRDN(attr)
			if err != nil {
				return dn, err
			}
			if !known {
				continue
			}
			if err := dn.add(a); err != nil {
				return dn, err
			}
		}
	}
	return dn, nil
}

// derRDN reads one AttributeTypeAndValue. A Matter attribute has exactly the
// upper-case hexadecimal digits of its width, a CASE Authenticated Tag also a
// version other than 0 (matter.js
// packages/protocol/src/certificate/kinds/Certificate.ts:242-249, :331-358 at
// effbe2151).
func derRDN(attr asn1.RawValue) (a RDN, known bool, err error) {
	kv, err := derChildren(attr.Bytes)
	if err != nil || len(kv) != 2 || kv[0].Tag != asn1.TagOID {
		return RDN{}, false, nil //nolint:nilerr // no attribute
	}
	var oid asn1.ObjectIdentifier
	if _, err := asn1.Unmarshal(kv[0].FullBytes, &oid); err != nil {
		return RDN{}, false, nil //nolint:nilerr // no attribute
	}
	value := string(kv[1].Bytes)
	i := slices.IndexFunc(matterRDNs, func(m matterRDN) bool { return m.oid.Equal(oid) })
	if i < 0 {
		tag, ok := standardDNTag(oid, kv[1].Tag)
		return RDN{Tag: tag, Text: value}, ok, nil
	}
	m := matterRDNs[i]
	digits := m.bits / 4
	if len(value) != digits || strings.Trim(value, "0123456789ABCDEF") != "" {
		return RDN{}, false, fmt.Errorf("%w: invalid matter id %q: expected exactly %d uppercase hexadecimal digits", ErrMalformed, value, digits)
	}
	id, err := strconv.ParseUint(value, 16, m.bits)
	if err != nil {
		return RDN{}, false, fmt.Errorf("%w: invalid matter id %q: %w", ErrMalformed, value, err)
	}
	if m.tag == DNCASEAuthTag && id&0xFFFF == 0 {
		return RDN{}, false, fmt.Errorf("%w: invalid CASE Authenticated Tag %q", ErrMalformed, value)
	}
	return RDN{Tag: m.tag, ID: id}, true, nil
}
