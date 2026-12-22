// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import "math/big"

// SerialNumberContent returns n as a certificate serial number: the
// content octets of its DER INTEGER — minimal two's complement, so a
// non-negative value whose first byte has bit 7 set gets one leading
// 0x00 (128 is 00 80) and zero is a single 0x00. A nil n is zero.
//
// The TLV serial (tag 1) of a Matter certificate is exactly these octets:
// connectedhomeip copies them verbatim between the TLV and the X.509 form
// in both directions (CHIPCert.h:75, CHIPCertToX509.cpp:503-506,
// CHIPCertFromX509.cpp:457-458), and so does [TBSToDER]. A serial issued
// as the bare unsigned magnitude (80 for 128) is not canonical and does
// not verify on a CHIP-SDK node; see BD-Matter-CertSerialIsDERIntegerContent
// in notes/parity/by_design.md.
func SerialNumberContent(n *big.Int) []byte {
	if n == nil || n.Sign() == 0 {
		return []byte{0}
	}
	if n.Sign() > 0 {
		b := n.Bytes()
		if b[0]&0x80 != 0 {
			b = append([]byte{0}, b...)
		}
		return b
	}
	// Negative: the two's complement of |n|, as encoding/asn1 writes it —
	// the bytes of |n|-1 inverted, one 0xFF in front unless the first
	// byte already has bit 7 set.
	m := new(big.Int).Neg(n)
	m.Sub(m, big.NewInt(1))
	b := m.Bytes()
	for i := range b {
		b[i] ^= 0xFF
	}
	if len(b) == 0 || b[0]&0x80 == 0 {
		b = append([]byte{0xFF}, b...)
	}
	return b
}

// SerialNumberIsCanonical reports whether b is the canonical DER INTEGER
// content of a non-negative integer — what [SerialNumberContent] returns
// for one: non-empty, bit 7 of the first byte clear, and no leading 0x00
// that the next byte does not need. A serial that is not canonical is
// negative (FF), non-minimal (00 01), or a bare unsigned magnitude
// (80 for 128, the form matter.js's CA and go-fabric's before v0.34.0
// issue).
func SerialNumberIsCanonical(b []byte) bool {
	if len(b) == 0 || b[0]&0x80 != 0 {
		return false
	}
	return len(b) == 1 || b[0] != 0 || b[1]&0x80 != 0
}

// normalisedSerial is b read as an unsigned magnitude and re-encoded as
// the DER INTEGER content of that value: the serial matter.js's
// DerCodec #encodeInteger puts into the TBS it signs and verifies
// (DerCodec.ts:385-398 at effbe2151). For a canonical b it is b.
func normalisedSerial(b []byte) []byte {
	return SerialNumberContent(new(big.Int).SetBytes(b))
}
