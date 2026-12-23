// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package channel

import (
	"testing"
)

// TestDerivePrivacyKeyWrongLength exercises the error path in DerivePrivacyKey.
func TestDerivePrivacyKeyWrongLength(t *testing.T) {
	t.Parallel()

	if _, err := DerivePrivacyKey(make([]byte, 8)); err == nil {
		t.Fatal("DerivePrivacyKey with wrong length must return error")
	}
}

// TestDerivePrivacyKeyDeterministic verifies that two calls with the same
// key produce identical output (HKDF is deterministic).
func TestDerivePrivacyKeyDeterministic(t *testing.T) {
	t.Parallel()

	key := make([]byte, 16)
	for i := range key {
		key[i] = byte(i + 1)
	}
	k1, err := DerivePrivacyKey(key)
	if err != nil {
		t.Fatalf("DerivePrivacyKey: %v", err)
	}
	k2, err := DerivePrivacyKey(key)
	if err != nil {
		t.Fatalf("DerivePrivacyKey: %v", err)
	}
	if len(k1) != PrivacyKeySize || len(k2) != PrivacyKeySize {
		t.Fatalf("key length: k1=%d k2=%d, want %d", len(k1), len(k2), PrivacyKeySize)
	}
	for i := range k1 {
		if k1[i] != k2[i] {
			t.Fatalf("non-deterministic at byte %d", i)
		}
	}
}
