// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package attestation

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// KeyID is a certificate's subject key identifier: its bytes, as many as the
// certificate has. Two are the same key identifier when they are equal.
type KeyID string

// KeyIDOf is the key identifier of the bytes id, such as the SubjectKeyId of
// an x509.Certificate.
func KeyIDOf(id []byte) KeyID { return KeyID(id) }

// ParseKeyID reads a key identifier from hex digits of either case, with or
// without colons between the bytes.
func ParseKeyID(s string) (KeyID, error) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, ":", ""))
	if err != nil || len(b) == 0 {
		return "", fmt.Errorf("attestation: %q is no key identifier in hex", s)
	}
	return KeyID(b), nil
}

// String is the key identifier in uppercase hex.
func (id KeyID) String() string { return fmt.Sprintf("%X", string(id)) }
