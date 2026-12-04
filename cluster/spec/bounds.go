// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import (
	"math"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/tlv"
)

// UintMax is the largest value an unsigned integer of bits holds; one less
// when nullable, the all-ones value being null on the wire.
func UintMax(bits int, nullable bool) uint64 {
	if bits <= 0 || bits > 64 {
		bits = 64
	}
	limit := uint64(math.MaxUint64) >> (64 - bits)
	if nullable {
		limit--
	}
	return limit
}

// bitWidth is bits, 64 when out of 1..64 as [UintMax] reads it.
func bitWidth(bits int) int {
	if bits <= 0 || bits > 64 {
		return 64
	}
	return bits
}

// IntRange is the range a signed integer of bits holds; the minimum is one
// higher when nullable, the most negative value being null on the wire.
func IntRange(bits int, nullable bool) (lo, hi int64) {
	if bits <= 0 || bits > 64 {
		bits = 64
	}
	hi = int64(math.MaxInt64) >> (64 - bits)
	lo = -hi - 1
	if nullable {
		lo++
	}
	return lo, hi
}

// StringLength is the length a character string is bounded by: the
// number of bytes of its UTF-8 encoding as it goes on the wire, ill-formed
// UTF-8 counted as the U+FFFD the encoder writes in its place
// ([tlv.Encoder.PutUTF8]). Mirrors matter.js
// packages/general/src/util/Bytes.ts:133-153 at db91886c (utf8Length, the
// length of TextEncoder's output, a lone surrogate counted as its U+FFFD),
// which the string constraint (packages/node/src/behavior/state/validation/constraint.ts:203-206)
// and TlvString (packages/types/src/tlv/TlvString.ts:29-31) bound a string
// by since #4995; it counted UTF-16 code units before (owner decision 294).
func StringLength(s string) int {
	if utf8.ValidString(s) {
		return len(s)
	}
	enc := tlv.NewEncoder()
	enc.PutUTF8(tlv.AnonymousTag(), s)
	b, err := enc.Bytes()
	if err != nil {
		return len(s)
	}
	el, err := tlv.NewDecoder(b).Next()
	if err != nil {
		return len(s)
	}
	// The decoder cuts a character string at its first IS1 and keeps the
	// whole length in RawLength (tlv/decode.go).
	if el.RawLength != 0 {
		return int(el.RawLength)
	}
	return len(el.String)
}
