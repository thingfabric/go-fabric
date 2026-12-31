// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclCertificateService.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/internal/der"
	"thingfabric.dev/go-fabric/internal/revocation"
)

// The DER reading of a CRL as matter.js does it: its DerCodec
// (packages/general/src/codec/DerCodec.ts at 2fc8945be) and
// DclCertificateService.parseCrl (DclCertificateService.ts:2224-2418 at
// 2fc8945be).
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
	derSequence        = 0x30
	// derContext0 is [0] IMPLICIT/EXPLICIT constructed: a TBSCertList's
	// crlExtensions; an Issuing Distribution Point's distributionPoint, and
	// the fullName in that (DclCertificateService.ts:331-332).
	derContext0 = 0xa0
	// derDirectoryName is [4] EXPLICIT Name, GeneralName's directoryName
	// (DclCertificateService.ts:328-329).
	derDirectoryName = 0xa4
	// derURIGeneralName is [6] IMPLICIT IA5String, GeneralName's
	// uniformResourceIdentifier (DclCertificateService.ts:334-335).
	derURIGeneralName = 0x86
	// derKeyIdentifier is [0] IMPLICIT, AuthorityKeyIdentifier's
	// keyIdentifier.
	derKeyIdentifier = 0x80
	// derMaxLengthBytes is MAX_LENGTH_BYTES (DerCodec.ts:16).
	derMaxLengthBytes = 6
	// derMaxDepth bounds the nesting crlDecoder descends; a CRL nests
	// four or five levels. matter.js's #decodeRec (DerCodec.ts:465-478) is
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
	// nesting past derMaxDepth.
	derMaxNodes = maxCRLSize / 4
)

// The extensions parseCrl reads, by OID content as hex — KNOWN_CRL_EXTENSIONS
// and KNOWN_CRL_ENTRY_EXTENSIONS (DclCertificateService.ts:302-306).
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
// internal/der's, under its Lenient rules.
type derNode = der.Node

var errDERTruncated = der.ErrTruncated

// crlDecoder is the bounded decoder of a CRL: the lenient reading with
// derMaxLengthBytes, the depth and node bounds above.
var crlDecoder = der.Decoder{Rules: der.Lenient, MaxDepth: derMaxDepth, MaxLengthOctets: derMaxLengthBytes, MaxNodes: derMaxNodes}

// derDecode is DerCodec.decode (DerCodec.ts:276-283, #decodeRec :465-478,
// #decodeAsn1 :480-499): the first TLV of data, a constructed one decoded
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
// BIT STRING's without its unused-bits octet (DerCodec.ts:467-470).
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

// isCritical is DclCertificateService.ts:310-313.
func isCritical(ext derNode) bool {
	return len(ext.Elements) > 1 && ext.Elements[1].Tag == derBoolean && len(ext.Elements[1].Bytes) > 0 && ext.Elements[1].Bytes[0] != 0
}

// issuingDistributionPointURIOf is issuingDistributionPointUriOf
// (DclCertificateService.ts:142-165): the one URI a critical Issuing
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
// (DclCertificateService.ts:316-326): the single directoryName of a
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

// crlParseResult is DclCertificateService.CrlParseResult
// (DclCertificateService.ts:2549-2588 at 2fc8945be).
type crlParseResult struct {
	// serials are the revoked serial numbers, the DER INTEGER content; empty
	// until readEntries.
	serials revocation.Serials
	// entries are the revokedCertificates as decoded, which readEntries reads.
	entries []derNode
	// issuer is the DER of the issuer Name, nil when absent.
	issuer []byte
	// authorityKeyID is uppercase hex, "" when absent.
	authorityKeyID string
	// tbs is the re-encoded tbsCertList the signature is over.
	tbs []byte
	// signatureAlgorithm is what the signature is verified with; without it
	// the CRL is refused.
	signatureAlgorithm []byte
	// signatureValue is nil unless a BIT STRING without unused bits.
	signatureValue []byte
	// issuingDistributionPointURI is "" unless a critical IDP names one URI.
	issuingDistributionPointURI string
	// unsupportedCriticalExtension is the OID hex of the first critical
	// extension the parser does not support, "" when none.
	unsupportedCriticalExtension string
	// thisUpdate is when the CRL was issued, nil when it does not say:
	// authenticateCRL refuses it then.
	thisUpdate *time.Time
	// nextUpdate is when the next CRL is due, nil when the CRL does not say. It
	// refuses no CRL.
	nextUpdate *time.Time
}

// parseCRL is DclCertificateService.parseCrl
// (DclCertificateService.ts:2224-2418 at 2fc8945be). A thisUpdate or nextUpdate
// that is in no form of RFC 5280 is an error; one that is not there is nil.
// The entries are left to readEntries: matter.js reads them here
// (DclCertificateService.ts:2371-2404), before the signature is verified.
func parseCRL(crlDER []byte) (crlParseResult, error) {
	r := crlParseResult{serials: revocation.Serials{}}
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
	// (DclCertificateService.ts:2256-2263).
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
		r.issuer = derEncode(tbs[idx])
		idx++
	}
	for _, field := range []**time.Time{&r.thisUpdate, &r.nextUpdate} {
		if at(der.TagUTCTime, der.TagGeneralizedTime) {
			when, err := der.Time(&tbs[idx])
			if err != nil {
				return r, err
			}
			*field = &when
			idx++
		}
	}
	if err := r.readExtensions(tbs); err != nil {
		return r, err
	}
	// revokedCertificates: the first SEQUENCE whose first element is a
	// SEQUENCE starting with an INTEGER (DclCertificateService.ts:2339-2354).
	for i := range tbs {
		el := &tbs[i]
		if el.Tag == derSequence && len(el.Elements) > 0 {
			first := el.Elements[0]
			if first.Tag == derSequence && len(first.Elements) > 0 && first.Elements[0].Tag == derInteger {
				r.entries = el.Elements
				break
			}
		}
	}
	return r, nil
}

// readExtensions reads the crlExtensions, [0] EXPLICIT
// (DclCertificateService.ts:2294-2337): the first unsupported critical one,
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
// critical flag (DclCertificateService.ts:2315-2333).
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

// supported rejects a CRL with a critical extension the parser does not
// support: of the list after parseCRL, of its entries too after readEntries.
func (r *crlParseResult) supported() error {
	if r.unsupportedCriticalExtension == "" {
		return nil
	}
	return rejected("CRL carries unsupported critical extension %s", r.unsupportedCriticalExtension)
}

// readEntries reads the revoked serials (DclCertificateService.ts:2371-2404).
// In an indirect CRL an entry with a certificateIssuer sets the issuer of the
// following ones too, up to the next such entry (RFC 5280 §5.3.3); an entry of
// another issuer than authorityName, when that is set, is not the authority's
// (§6.2.4.1 step 10.a).
//
// The work is linear in the size of the CRL: sameName, which reads both names
// anew, compares an issuer once, where it is named, and its verdict holds for
// the entries that follow. matter.js compares at every entry
// (DclCertificateService.ts:2394-2400, sameName). It ends with ctx, whose error it
// returns.
func (r *crlParseResult) readEntries(ctx context.Context, authorityName []byte, sameName func(a, b []byte) bool) error {
	foreign := false
	for _, entry := range r.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Tag != derSequence || len(entry.Elements) < 1 || entry.Elements[0].Tag != derInteger {
			continue
		}
		if len(entry.Elements) > 2 && entry.Elements[2].Tag == derSequence {
			if named := r.readEntryExtensions(entry.Elements[2].Elements); named != nil && authorityName != nil {
				foreign = !sameName(named, authorityName)
			}
		}
		if !foreign {
			r.serials.Add(entry.Elements[0].Bytes)
		}
	}
	return nil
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
