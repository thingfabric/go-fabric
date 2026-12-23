// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"

	"thingfabric.dev/go-fabric/secure/setup"
)

// RandomDiscriminator returns a uniformly-random 12-bit discriminator
// suitable for a Matter setup payload (Matter §5.1.1.5): none is reserved.
func RandomDiscriminator() (uint16, error) {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, fmt.Errorf("rand discriminator: %w", err)
	}
	return binary.BigEndian.Uint16(b[:]) & 0x0FFF, nil
}

// RandomPasscode is [setup.RandomPasscode] on crypto/rand: every valid
// passcode with the same probability.
func RandomPasscode() (uint32, error) { return setup.RandomPasscode(rand.Reader) }

// RandomSalt returns 32 random bytes for the Spake2+ Verifier — the
// longest salt Matter §3.9 admits (16 to 32 bytes). Mirrors matter.js
// packages/protocol/src/protocol/DeviceCommissioner.ts:133 at effbe2151 (the basic
// window's `randomBytes(32)`) and
// packages/node/src/behavior/system/commissioning/CommissioningClient.ts:617
// at effbe2151 (the enhanced window's).
func RandomSalt() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("rand salt: %w", err)
	}
	return b, nil
}
