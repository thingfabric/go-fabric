// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclCertificateService.ts (matter.js) — pin lifts are followed function by function.

package revocation

import (
	"bytes"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/internal/der"
)

// DER tags as DerCodec reports them (DerCodec.ts:18-45).
const (
	tagBitString       = 0x03
	tagUTF8String      = 0x0c
	tagPrintableString = 0x13
	tagT16String       = 0x14
	tagIA5String       = 0x16
)

// nameDecoder reads a Name under the bounds controller/dcl's CRL decoder has:
// the lenient rules, MAX_LENGTH_BYTES (DerCodec.ts:16), a nesting and a number
// of nodes no Name comes near.
var nameDecoder = der.Decoder{Rules: der.Lenient, MaxDepth: der.DefaultMaxDepth, MaxLengthOctets: 6, MaxNodes: 1 << 18}

// directoryStringTags are DIRECTORY_STRING_TAGS
// (DclCertificateService.ts:244-249).
var directoryStringTags = []byte{tagUTF8String, tagPrintableString, tagT16String, tagIA5String}

// SameName compares names as RFC 5280 §7.1 asks, since a CRL and its CA need
// not encode one name alike (sameName, DclCertificateService.ts:255-279).
func SameName(a, b []byte) bool {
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
	n, err := nameDecoder.Decode(name)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(n.Elements))
	for _, rdn := range n.Elements {
		attrs := make([]string, 0, len(rdn.Elements))
		for _, attr := range rdn.Elements {
			var typ, value *der.Node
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
				text = tag + ":" + hex.EncodeToString(raw)
			}
			var typeHex string
			if typ != nil {
				typeHex = hex.EncodeToString(content(*typ))
			}
			attrs = append(attrs, typeHex+"="+text)
		}
		slices.Sort(attrs)
		out = append(out, strings.Join(attrs, "+"))
	}
	return out, nil
}

// content is a node's content without a BIT STRING's unused-bits octet
// (DerCodec.ts:467-470).
func content(n der.Node) []byte {
	if n.Tag == tagBitString && len(n.Bytes) > 0 {
		return n.Bytes[1:]
	}
	return n.Bytes
}
