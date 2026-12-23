// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"bytes"
	"testing"
)

// TestComputeCompressedFabricIDRefusesAMalformedRootKey: only a 65-byte
// uncompressed point (leading 0x04) is a root public key; a key of the
// right length with another leading byte, and one of another length, are
// refused.
func TestComputeCompressedFabricIDRefusesAMalformedRootKey(t *testing.T) {
	t.Parallel()
	good := append([]byte{0x04}, bytes.Repeat([]byte{0x11}, 64)...)
	if _, err := computeCompressedFabricID(good, 1); err != nil {
		t.Fatalf("a 65-byte uncompressed key: %v", err)
	}
	compressed := append([]byte{0x02}, bytes.Repeat([]byte{0x11}, 64)...)
	if _, err := computeCompressedFabricID(compressed, 1); err == nil {
		t.Error("a 65-byte key without the 0x04 prefix was accepted")
	}
	if _, err := computeCompressedFabricID(good[:64], 1); err == nil {
		t.Error("a 64-byte key was accepted")
	}
}

// TestAttestationElementsBytes: the timestamp 0 takes one octet, as matter.js
// writes it (packages/protocol/src/common/OperationalCredentialsTypes.ts:13,
// packages/types/src/tlv/TlvNumber.ts:289-294 at effbe2151).
func TestAttestationElementsBytes(t *testing.T) {
	t.Parallel()
	want := []byte{0x15, 0x30, 0x01, 0x01, 0xAA, 0x30, 0x02, 0x01, 0xBB, 0x24, 0x03, 0x00, 0x18}
	if got := encodeAttestationElements([]byte{0xAA}, []byte{0xBB}); !bytes.Equal(got, want) {
		t.Errorf("attestation elements % x, want % x", got, want)
	}
}
