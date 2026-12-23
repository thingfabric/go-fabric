// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2023 Project CHIP Authors, Apache-2.0.

package groups

import (
	"encoding/hex"
	"testing"
)

// TestGroupSessionIDDerivationParityMatterJS mirrors
// packages/nodejs/test/crypto/NodeJsCryptoTest.ts:174-183 at effbe2151
// ("validate group session id derivation"): HKDF-SHA256 "GroupKeyHash"
// over the operational group key a6f5…d960 with an empty salt, two bytes
// read big-endian, is 0xB9F7 (SessionID). connectedhomeip publishes the key
// in src/crypto/tests/TestChipCryptoPAL.cpp:3759 at 043d5633.
func TestGroupSessionIDDerivationParityMatterJS(t *testing.T) {
	t.Parallel()
	key, _ := hex.DecodeString("a6f5306baf6d050af23ba4bd6b9dd960")
	id, err := SessionID(key)
	if err != nil || id != 0xB9F7 {
		t.Fatalf("SessionID = 0x%04X, %v; want 0xB9F7", id, err)
	}
}
