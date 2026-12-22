// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/internal/der"
)

// The DER reading of a CRL as matter.js does it: its DerCodec
// (packages/general/src/codec/DerCodec.ts at effbe2151) and
// DclCertificateService.parseCrl (DclCertificateService.ts:1900-2113).
// crypto/x509's ParseRevocationList reads differently — it neither reports
// an unknown critical extension nor an Issuing Distribution Point URI —
// so the CRL is walked here node by node, as matter.js walks it.

// DER tags as DerCodec reports them (DerCodec.ts:18-45).
const (
	derBoolean         = 0x01
	derInteger         = 0x02
	derBitString       = 0x03
	derOctetString     = 0x04
	derObjectID        = 0x06
	derUTF8String      = 0x0c
	derPrintableString = 0x13
	derT16String       = 0x14
	derIA5String       = 0x16
	derUTCTime         = 0x17
	derGeneralizedTime = 0x18
	derSequence        = 0x30
	// derContext0 is [0] IMPLICIT/EXPLICIT constructed: a TBSCertList's
	// crlExtensions; an Issuing Distribution Point's distributionPoint, and
	// the fullName in that (DclCertificateService.ts:278-279).
	derContext0 = 0xa0
	// derDirectoryName is [4] EXPLICIT Name, GeneralName's directoryName
	// (DclCertificateService.ts:275-276).
	derDirectoryName = 0xa4
	// derURIGeneralName is [6] IMPLICIT IA5String, GeneralName's
	// uniformResourceIdentifier (DclCertificateService.ts:281-282).
	derURIGeneralName = 0x86
	// derKeyIdentifier is [0] IMPLICIT, AuthorityKeyIdentifier's
	// keyIdentifier.
	derKeyIdentifier = 0x80
	// derMaxLengthBytes is MAX_LENGTH_BYTES (DerCodec.ts:16).
	derMaxLengthBytes = 6
	// derMaxDepth bounds the nesting crlDecoder descends; a CRL nests
	// four or five levels. matter.js's #decodeRec (DerCodec.ts:429-442) is
	// unbounded: a nesting deep enough throws a RangeError there, which
	// #processRevocationPoint's catch turns into a rejected point — in Go
	// the stack overflow is fatal, so the depth is refused as malformed
	// before it, with the same outcome for the point.
	derMaxDepth = 32
	// derMaxNodes bounds the elements one derDecode builds. The densest
	// DER spends two bytes per element (a tag and a zero length); a real
	// CRL entry — a serial, a revocation date, a reason-code extension —
	// spends more than four bytes per element (34 bytes, 7 elements), so a
	// CRL of real entries within maxCRLSize stays under maxCRLSize/4, and
	// a body built only to multiply nodes is refused as malformed, like a
	// nesting past derMaxDepth (review II, R2-C2-bound-1901).
	derMaxNodes = maxCRLSize / 4
)

// The extensions parseCrl reads, by OID content as hex — KNOWN_CRL_EXTENSIONS
// and KNOWN_CRL_ENTRY_EXTENSIONS (DclCertificateService.ts:249-253).
var (
	knownCRLExtensions      = []string{"551d23", "551d1c", "551d14"}
	knownCRLEntryExtensions = []string{"551d15", "551d18", "551d1d"}
)

const (
	oidAuthorityKeyID         = "551d23"
	oidIssuingDistributionPt  = "551d1c"
	oidCertificateIssuerEntry = "551d1d"
)

// derNode is DerCodec's DerNode: the tag byte, the content, the elements
// of a constructed node. A BIT STRING's content keeps its unused-bits
// count as its first byte (bitString splits it off). The one decoder is
// internal/der's, under its Lenient rules (review C #87).
type derNode = der.Node

var errDERTruncated = der.ErrTruncated

// crlDecoder is the bounded decoder of a CRL: the lenient reading with
// derMaxLengthBytes, the depth and node bounds above.
var crlDecoder = der.Decoder{Rules: der.Lenient, MaxDepth: derMaxDepth, MaxLengthOctets: derMaxLengthBytes, MaxNodes: derMaxNodes}

// derDecode is DerCodec.decode (DerCodec.ts:276-283, #decodeRec :429-442,
// #decodeAsn1 :444-463): the first TLV of data, a constructed one decoded
// element by element, trailing bytes ignored.
func derDecode(data []byte) (derNode, error) {
	return crlDecoder.Decode(data)
}

// bitString is a BIT STRING's unused-bits count and its bits; an empty
// content is no unused bits and no bits.
func bitString(n derNode) (padding byte, bits []byte) {
	if len(n.Bytes) == 0 {
		return 0, nil
	}
	return n.Bytes[0], n.Bytes[1:]
}

// content is a node's content as DerCodec's DerNode holds it (_bytes): a
// BIT STRING's without its unused-bits octet (DerCodec.ts:431-434).
func content(n derNode) []byte {
	if n.Tag == derBitString {
		_, bits := bitString(n)
		return bits
	}
	return n.Bytes
}

// derEncode is DerCodec.encode of a decoded node: its tag, the minimal
// length and its content (a BIT STRING's unused-bits count first, 0 for
// an empty one).
func derEncode(n derNode) []byte {
	if n.Tag == derBitString && len(n.Bytes) == 0 {
		return der.EncodeContent(n.Tag, []byte{0})
	}
	return der.Encode(n)
}

// isCritical is DclCertificateService.ts:257-260.
func isCritical(ext derNode) bool {
	return len(ext.Elements) > 1 && ext.Elements[1].Tag == derBoolean && len(ext.Elements[1].Bytes) > 0 && ext.Elements[1].Bytes[0] != 0
}

// issuingDistributionPointURIOf is issuingDistributionPointUriOf
// (DclCertificateService.ts:141-164): the one URI a critical Issuing
// Distribution Point extension names in full (Matter Core §6.2.4.1 step 7.b);
// "" for any other form.
func issuingDistributionPointURIOf(ext derNode) string {
	if len(ext.Elements) < 3 {
		return ""
	}
	critical, value := ext.Elements[1], ext.Elements[2]
	if critical.Tag != derBoolean || len(critical.Bytes) == 0 || critical.Bytes[0] == 0 || value.Tag != derOctetString {
		return ""
	}
	idp, err := derDecode(value.Bytes)
	if err != nil || len(idp.Elements) == 0 || idp.Elements[0].Tag != derContext0 {
		return ""
	}
	name, err := derDecode(idp.Elements[0].Bytes)
	if err != nil || name.Tag != derContext0 {
		return ""
	}
	uri, err := derDecode(name.Bytes)
	if err != nil || uri.Tag != derURIGeneralName || len(derEncode(uri)) != len(name.Bytes) {
		return ""
	}
	return string(uri.Bytes)
}

// certificateIssuerOf is certificateIssuerOf
// (DclCertificateService.ts:263-273): the single directoryName of a
// certificateIssuer entry extension as Name DER, nil unless it names exactly
// one.
func certificateIssuerOf(ext derNode) []byte {
	if len(ext.Elements) == 0 {
		return nil
	}
	value := ext.Elements[len(ext.Elements)-1]
	if value.Tag != derOctetString {
		return nil
	}
	names, err := derDecode(value.Bytes)
	if err != nil || len(names.Elements) != 1 || names.Elements[0].Tag != derDirectoryName {
		return nil
	}
	return names.Elements[0].Bytes
}

// directoryStringTags are DIRECTORY_STRING_TAGS
// (DclCertificateService.ts:191-196).
var directoryStringTags = []byte{derUTF8String, derPrintableString, derT16String, derIA5String}

// sameName is sameName (DclCertificateService.ts:202-226), the comparison of
// names of RFC 5280 §7.1. A string is compared as text: which string type
// encodes it, upper or lower case, and how much whitespace it has make no
// difference.
func sameName(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	left, err := canonicalName(a)
	if err != nil {
		return false
	}
	right, err := canonicalName(b)
	if err != nil {
		return false
	}
	return slices.Equal(left, right)
}

func canonicalName(name []byte) ([]string, error) {
	n, err := derDecode(name)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(n.Elements))
	for _, rdn := range n.Elements {
		attrs := make([]string, 0, len(rdn.Elements))
		for _, attr := range rdn.Elements {
			var typ, value *derNode
			if len(attr.Elements) > 0 {
				typ = &attr.Elements[0]
			}
			if len(attr.Elements) > 1 {
				value = &attr.Elements[1]
			}
			var text string
			if value != nil && slices.Contains(directoryStringTags, value.Tag) {
				text = strings.ToLower(strings.Join(strings.Fields(string(value.Bytes)), " "))
			} else {
				tag, raw := "undefined", []byte{}
				if value != nil {
					tag, raw = strconv.Itoa(int(value.Tag)), content(*value)
				}
				text = tag + ":" + strings.ToLower(hexUpper(raw))
			}
			var typeHex string
			if typ != nil {
				typeHex = strings.ToLower(hexUpper(content(*typ)))
			}
			attrs = append(attrs, typeHex+"="+text)
		}
		slices.Sort(attrs)
		out = append(out, strings.Join(attrs, "+"))
	}
	return out, nil
}

// decodeHex reads an even number of hex digits of either case.
func decodeHex(s string) ([]byte, bool) {
	if len(s)%2 != 0 {
		return nil, false
	}
	out := make([]byte, len(s)/2)
	for i := range out {
		v, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return nil, false
		}
		out[i] = byte(v)
	}
	return out, true
}

// crlParseResult is DclCertificateService.CrlParseResult
// (DclCertificateService.ts:2240-2276).
type crlParseResult struct {
	// serials are the revoked serial numbers, uppercase hex of the DER
	// INTEGER content.
	serials map[string]struct{}
	// issuerDN is the hex of the issuer Name DER, "" when absent.
	issuerDN string
	// authorityKeyID is uppercase hex, "" when absent.
	authorityKeyID string
	// tbs is the re-encoded tbsCertList the signature is over.
	tbs []byte
	// signatureAlgorithm is the AlgorithmIdentifier DER, nil when the
	// tbsCertList states another one.
	signatureAlgorithm []byte
	// signatureValue is nil unless a BIT STRING without unused bits.
	signatureValue []byte
	// issuingDistributionPointURI is "" unless a critical IDP names one URI.
	issuingDistributionPointURI string
	// unsupportedCriticalExtension is the OID hex of the first critical
	// extension the parser does not support, "" when none.
	unsupportedCriticalExtension string
	// nextUpdate is the CRL's nextUpdate, zero when absent; matter.js
	// parses it and does not use it.
	nextUpdate time.Time
}

// parseCRL is DclCertificateService.parseCrl
// (DclCertificateService.ts:1900-2113). authorityName, when set, drops the
// entries an indirect CRL names for another issuer (§6.2.4.1 step 10.a).
func parseCRL(crlDER, authorityName []byte) (crlParseResult, error) {
	r := crlParseResult{serials: map[string]struct{}{}}
	decoded, err := derDecode(crlDER)
	if err != nil {
		return r, err
	}
	list := decoded.Elements
	if len(list) < 2 {
		return r, nil
	}
	tbsList := list[0]
	tbs := tbsList.Elements
	if tbs == nil {
		return r, nil
	}
	r.tbs = derEncode(tbsList)
	if len(list) >= 3 && list[2].Tag == derBitString {
		if padding, bits := bitString(list[2]); padding == 0 {
			r.signatureValue = bits
		}
	}
	// RFC 5280 §5.1.1.2: the outer algorithm equals the inner
	// (DclCertificateService.ts:1932-1939).
	outer := derEncode(list[1])
	if i := slices.IndexFunc(tbs, func(n derNode) bool { return n.Tag == derSequence }); i >= 0 && bytes.Equal(outer, derEncode(tbs[i])) {
		r.signatureAlgorithm = outer
	}
	idx := 0
	at := func(tag ...byte) bool { return idx < len(tbs) && slices.Contains(tag, tbs[idx].Tag) }
	if at(derInteger) {
		idx++
	}
	if at(derSequence) {
		idx++
	}
	if at(derSequence) {
		r.issuerDN = hexUpper(derEncode(tbs[idx]))
		idx++
	}
	if at(derUTCTime, derGeneralizedTime) {
		idx++
	}
	if at(derUTCTime, derGeneralizedTime) {
		r.nextUpdate = parseCRLTime(tbs[idx])
	}
	if err := r.readExtensions(tbs); err != nil {
		return r, err
	}
	// revokedCertificates: the first SEQUENCE whose first element is a
	// SEQUENCE starting with an INTEGER (DclCertificateService.ts:2036-2051).
	var revoked *derNode
	for i := range tbs {
		el := &tbs[i]
		if el.Tag == derSequence && len(el.Elements) > 0 {
			first := el.Elements[0]
			if first.Tag == derSequence && len(first.Elements) > 0 && first.Elements[0].Tag == derInteger {
				revoked = el
				break
			}
		}
	}
	if revoked != nil {
		r.readEntries(revoked.Elements, authorityName)
	}
	return r, nil
}

// readExtensions reads the crlExtensions, [0] EXPLICIT
// (DclCertificateService.ts:1991-2034): the first unsupported critical one,
// the Issuing Distribution Point URI and the authority key identifier.
func (r *crlParseResult) readExtensions(tbs []derNode) error {
	for _, el := range tbs {
		if el.Tag != derContext0 {
			continue
		}
		extSeq, err := derDecode(el.Bytes)
		if err != nil {
			return err
		}
		for _, ext := range extSeq.Elements {
			if len(ext.Elements) < 2 {
				continue
			}
			oid := strings.ToLower(hexUpper(content(ext.Elements[0])))
			if isCritical(ext) && !slices.Contains(knownCRLExtensions, oid) {
				r.unsupported(oid)
			}
			switch oid {
			case oidIssuingDistributionPt:
				r.issuingDistributionPointURI = issuingDistributionPointURIOf(ext)
			case oidAuthorityKeyID:
				if err := r.readAuthorityKeyID(ext); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// readAuthorityKeyID reads the keyIdentifier, [0], of the value after the
// critical flag (DclCertificateService.ts:2012-2030).
func (r *crlParseResult) readAuthorityKeyID(ext derNode) error {
	vi := 1
	if len(ext.Elements) > 2 {
		vi = 2
	}
	aki, err := derDecode(content(ext.Elements[vi]))
	if err != nil {
		return err
	}
	for _, f := range aki.Elements {
		if f.Tag == derKeyIdentifier {
			r.authorityKeyID = hexUpper(f.Bytes)
			break
		}
	}
	return nil
}

// unsupported records the first unsupported critical extension
// (unsupportedCriticalExtension ??= oid).
func (r *crlParseResult) unsupported(oid string) {
	if r.unsupportedCriticalExtension == "" {
		r.unsupportedCriticalExtension = oid
	}
}

// readEntries reads the revoked serials (DclCertificateService.ts:2067-2100).
// In an indirect CRL an entry with a certificateIssuer sets the issuer of the
// following ones too, up to the next such entry (RFC 5280 §5.3.3); an entry of
// another issuer than authorityName is not the authority's (§6.2.4.1 step
// 10.a).
func (r *crlParseResult) readEntries(entries []derNode, authorityName []byte) {
	var certificateIssuer []byte
	for _, entry := range entries {
		if entry.Tag != derSequence || len(entry.Elements) < 1 || entry.Elements[0].Tag != derInteger {
			continue
		}
		if len(entry.Elements) > 2 && entry.Elements[2].Tag == derSequence {
			if named := r.readEntryExtensions(entry.Elements[2].Elements); named != nil {
				certificateIssuer = named
			}
		}
		if certificateIssuer != nil && authorityName != nil && !sameName(certificateIssuer, authorityName) {
			continue
		}
		r.serials[hexUpper(entry.Elements[0].Bytes)] = struct{}{}
	}
}

// readEntryExtensions reads one entry's extensions: the certificateIssuer
// it names (critical, one directoryName, else unsupported), and the first
// unsupported critical one.
func (r *crlParseResult) readEntryExtensions(exts []derNode) (certificateIssuer []byte) {
	for _, ext := range exts {
		var oid string
		if len(ext.Elements) > 0 {
			oid = strings.ToLower(hexUpper(content(ext.Elements[0])))
		}
		switch {
		case oid == oidCertificateIssuerEntry:
			var named []byte
			if isCritical(ext) {
				named = certificateIssuerOf(ext)
			}
			if named == nil {
				r.unsupported(oid)
			} else {
				certificateIssuer = named
			}
		case isCritical(ext) && !slices.Contains(knownCRLEntryExtensions, oid):
			r.unsupported(oid)
		}
	}
	return certificateIssuer
}

// parseCRLTime reads a UTCTime (YYMMDDHHMMSSZ, a year of 50 and above in the
// 1900s) or GeneralizedTime (YYYYMMDDHHMMSSZ),
// DclCertificateService.ts:1964-1989; a value that does not read is the zero
// time.
func parseCRLTime(n derNode) time.Time {
	s := string(n.Bytes)
	var year int
	var rest string
	if n.Tag == derUTCTime {
		if len(s) < 2 {
			return time.Time{}
		}
		yy, err := strconv.Atoi(s[:2])
		if err != nil {
			return time.Time{}
		}
		year = 2000 + yy
		if yy >= 50 {
			year = 1900 + yy
		}
		rest = s[2:]
	} else {
		if len(s) < 4 {
			return time.Time{}
		}
		y, err := strconv.Atoi(s[:4])
		if err != nil {
			return time.Time{}
		}
		year, rest = y, s[4:]
	}
	if len(rest) < 10 {
		return time.Time{}
	}
	f := make([]int, 5)
	for i := range f {
		v, err := strconv.Atoi(rest[2*i : 2*i+2])
		if err != nil {
			return time.Time{}
		}
		f[i] = v
	}
	return time.Date(year, time.Month(f[0]), f[1], f[2], f[3], f[4], 0, time.UTC)
}
