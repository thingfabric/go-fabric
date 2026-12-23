// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package setup

import (
	"encoding/binary"
	"fmt"
	"io"
)

// maxPasscodeDraws bounds the candidates of one [RandomPasscode]: about
// three in four are valid, so running out means a broken random source.
// matter.js packages/protocol/src/session/pase/PaseClient.ts:33 at effbe2151
// (MAX_PASSCODE_GENERATION_ATTEMPTS).
const maxPasscodeDraws = 100

// RandomPasscode returns a passcode drawn uniformly from the valid ones
// ([IsValidPasscode]) with the random bytes of r (crypto/rand.Reader):
// 1..99999998 without the all-same-digit values, 12345678 and 87654321. A
// candidate is 27 random bits, and one that is not valid is drawn again,
// never reduced into the range: a remainder would make the low values more
// likely. Every passcode this module draws comes from here. Mirrors
// matter.js packages/protocol/src/session/pase/PaseClient.ts:55-67 at
// effbe2151 (generateRandomPasscode).
func RandomPasscode(r io.Reader) (uint32, error) {
	var b [4]byte
	for range maxPasscodeDraws {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, fmt.Errorf("setup: random passcode: %w", err)
		}
		if v := binary.BigEndian.Uint32(b[:]) & (1<<27 - 1); IsValidPasscode(v) {
			return v, nil
		}
	}
	return 0, fmt.Errorf("setup: random passcode: no valid one in %d draws", maxPasscodeDraws)
}
