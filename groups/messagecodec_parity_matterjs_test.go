// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2021 Project CHIP Authors, Apache-2.0.

package groups

// A port of matter.js packages/protocol/test/codec/MessageCodecTest.ts at
// effbe2151 (:171-175): the privacy-enhanced packet truncated below the MIC length.
// matter.js's codec leaves such a payload to the session; the Go subject is
// the group decode (tryDecrypt), which unmasks the privacy region and refuses
// the packet. The rest of the file is ported in transport/message. The packet
// is connectedhomeip's, src/transport/tests/TestSessionManagerDispatch.cpp:317-318
// at 043d5633, cut to 26 bytes.

import (
	"encoding/hex"
	"testing"
)

func TestMessageCodecPrivacyTruncated(t *testing.T) {
	t.Parallel()
	t.Run("rejects a privacy-enhanced packet truncated below the MIC length", func(t *testing.T) {
		t.Parallel()
		// `wire`, MessageCodecTest.ts:173: an 18-byte header + 8 payload bytes.
		wire, err := hex.DecodeString("067ddb81d926afce24c8a0981bdd44f4e7302b2f915a66c95962")
		if err != nil {
			t.Fatal(err)
		}
		// A real privacy key and no AEAD: without the early MIC-length
		// check the decode would unmask and reach the nil cipher.
		c := candidate{epoch: epochKey{privacy: make([]byte, keySize)}}
		if msg, ok := tryDecrypt(wire, 0xdb7d, true, c); ok || msg != nil {
			t.Errorf("tryDecrypt accepted a packet without a full MIC")
		}
	})
}
