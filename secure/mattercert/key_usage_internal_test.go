// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mattercert

import (
	"bytes"
	"encoding/asn1"
	"errors"
	"strings"
	"testing"
)

// TestKeyUsageDER: the BIT STRING ends with the last bit set, as DER asks of a
// list of named bits; without one it has no octet of bits.
func TestKeyUsageDER(t *testing.T) {
	t.Parallel()
	for usage, want := range map[KeyUsage][]byte{
		0:                                     {0x03, 0x01, 0x00},
		KeyUsageDigitalSignature:              {0x03, 0x02, 0x07, 0x80},
		KeyUsageKeyCertSign | KeyUsageCRLSign: {0x03, 0x02, 0x01, 0x06},
		1 << 8:                                {0x03, 0x03, 0x07, 0x00, 0x80},
	} {
		got, err := usage.derValue()
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%#x: % x, %v; want % x", uint16(usage), got, err, want)
		}
		back, err := keyUsageFromDER(got)
		if usage == 0 { // no octet of bits: the extension says nothing
			if err != nil || back != nil {
				t.Errorf("% x reads as %v, %v; want no extension", got, back, err)
			}
			continue
		}
		if err != nil || back != usage {
			t.Errorf("%#x reads back as %v, %v", uint16(usage), back, err)
		}
	}
}

// TestDERKeyUsageWithoutBits: a key usage whose BIT STRING has no octet is a
// missing extension, one with an octet and no bit set is a key usage without a
// flag (packages/protocol/src/certificate/kinds/Certificate.ts:515-535 and
// Certificate.ts:589-593 at effbe2151).
func TestDERKeyUsageWithoutBits(t *testing.T) {
	t.Parallel()
	id := bytes.Repeat([]byte{1}, 20)
	read := func(keyUsage []byte) (Extensions, error) {
		list := derSeq(
			t,
			derExt(t, kindOf(extTagBasicConstraints).oid, derSeq(t, derMust(t, true))),
			derExt(t, kindOf(extTagKeyUsage).oid, keyUsage),
			derExt(t, kindOf(extTagSubjectKeyID).oid, derMust(t, id)),
			derExt(t, kindOf(extTagAuthorityKeyID).oid, derSeq(t, derRaw(t, asn1.ClassContextSpecific, 0, false, id))),
		)
		return derExtensions(asn1.RawValue{Bytes: list})
	}
	if ext, err := read([]byte{0x03, 0x01, 0x00}); !errors.Is(err, ErrMalformed) || !strings.Contains(err.Error(), "key-usage") {
		t.Errorf("an empty BIT STRING: %v, %v; want the key usage missing", ext, err)
	}
	ext, err := read([]byte{0x03, 0x02, 0x07, 0x00})
	if err != nil || !ext.has(extTagKeyUsage) {
		t.Errorf("a BIT STRING without a bit set: %v, %v; want a key usage without a flag", ext, err)
	}
}
