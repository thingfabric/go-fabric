// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import (
	"bytes"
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
		if err != nil || back != usage {
			t.Errorf("%#x reads back as %v, %v", uint16(usage), back, err)
		}
	}
}
