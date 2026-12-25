// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package aesccm

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
)

// helpers ---

func mustNew(t *testing.T, key []byte) *CCM {
	t.Helper()
	c, err := New(key)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func k128() []byte {
	return []byte{
		0x40, 0x41, 0x42, 0x43, 0x44, 0x45, 0x46, 0x47,
		0x48, 0x49, 0x4a, 0x4b, 0x4c, 0x4d, 0x4e, 0x4f,
	}
}

func n13() []byte {
	return []byte{
		0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c,
	}
}

// --- API guards ---

// TestNewRejectsBadKeySize asserts the constructor refuses every
// non-128-bit key length the AES primitive otherwise accepts.
func TestNewRejectsBadKeySize(t *testing.T) {
	cases := [][]byte{nil, make([]byte, 8), make([]byte, 24), make([]byte, 32)}
	for _, k := range cases {
		if _, err := New(k); !errors.Is(err, ErrKeySize) {
			t.Errorf("len=%d: err=%v, want ErrKeySize", len(k), err)
		}
	}
}

// TestSealRejectsBadNonceSize ensures the cipher refuses non-13-byte
// nonces — a Matter-spec invariant.
func TestSealRejectsBadNonceSize(t *testing.T) {
	c := mustNew(t, k128())
	for _, n := range []int{0, 12, 14, 16} {
		_, err := c.Seal(nil, make([]byte, n), nil, nil)
		if !errors.Is(err, ErrNonceSize) {
			t.Errorf("n=%d: err=%v, want ErrNonceSize", n, err)
		}
	}
}

// TestOpenRejectsTooShort confirms the tag-length minimum is enforced.
func TestOpenRejectsTooShort(t *testing.T) {
	c := mustNew(t, k128())
	_, err := c.Open(nil, n13(), make([]byte, TagSize-1), nil)
	if !errors.Is(err, ErrSealedTooShort) {
		t.Fatalf("err=%v, want ErrSealedTooShort", err)
	}
}

// --- Round-trip ---

// TestRoundTripEmptyAndSmall covers the AAD-empty and plaintext-empty
// edges plus a typical small frame.
func TestRoundTripEmptyAndSmall(t *testing.T) {
	c := mustNew(t, k128())
	cases := []struct {
		name  string
		aad   []byte
		plain []byte
	}{
		{"empty/empty", nil, nil},
		{"empty/small", nil, []byte("hello matter")},
		{"aad/empty", []byte("aad-only"), nil},
		{"aad/small", []byte("aad-bytes"), []byte("hello matter")},
		{"aad/binary", []byte{0x01, 0xFF, 0x42}, []byte{0xAA, 0xBB, 0xCC}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sealed, err := c.Seal(nil, n13(), tc.plain, tc.aad)
			if err != nil {
				t.Fatalf("Seal: %v", err)
			}
			if len(sealed) != len(tc.plain)+TagSize {
				t.Fatalf("sealed len=%d, want %d", len(sealed), len(tc.plain)+TagSize)
			}
			plain, err := c.Open(nil, n13(), sealed, tc.aad)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if !bytes.Equal(plain, tc.plain) {
				t.Fatalf("plain=% X, want % X", plain, tc.plain)
			}
		})
	}
}

// TestRoundTripBlockBoundaries covers the partial-final-block path
// plus exact-multiple lengths around the 16-byte block boundary.
func TestRoundTripBlockBoundaries(t *testing.T) {
	c := mustNew(t, k128())
	for _, n := range []int{1, 15, 16, 17, 31, 32, 33, 100, 256, 1024} {
		t.Run(fmt.Sprintf("len=%d", n), func(t *testing.T) {
			plain := make([]byte, n)
			for i := range plain {
				plain[i] = byte(i)
			}
			sealed, err := c.Seal(nil, n13(), plain, nil)
			if err != nil {
				t.Fatal(err)
			}
			out, err := c.Open(nil, n13(), sealed, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out, plain) {
				t.Errorf("len=%d: round-trip drift", n)
			}
		})
	}
}

// --- Tamper / authentication ---

// TestOpenRejectsTamperedCiphertext flips one ciphertext byte and expects
// ErrAuthFailed. What Open returns beside the error is not looked at.
func TestOpenRejectsTamperedCiphertext(t *testing.T) {
	c := mustNew(t, k128())
	plain := []byte("important matter message")
	sealed, err := c.Seal(nil, n13(), plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Flip the first ciphertext byte.
	sealed[0] ^= 0x01
	if _, err := c.Open(nil, n13(), sealed, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("err=%v, want ErrAuthFailed", err)
	}
}

// TestOpenRejectsTamperedTag flips a byte inside the trailing tag.
func TestOpenRejectsTamperedTag(t *testing.T) {
	c := mustNew(t, k128())
	plain := []byte("important")
	sealed, err := c.Seal(nil, n13(), plain, nil)
	if err != nil {
		t.Fatal(err)
	}
	sealed[len(sealed)-1] ^= 0x80
	if _, err := c.Open(nil, n13(), sealed, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("err=%v, want ErrAuthFailed", err)
	}
}

// TestOpenRejectsAADChange — the AAD is authenticated, not encrypted;
// changing it post-seal must invalidate the message.
func TestOpenRejectsAADChange(t *testing.T) {
	c := mustNew(t, k128())
	sealed, err := c.Seal(nil, n13(), []byte("p"), []byte("aad-A"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Open(nil, n13(), sealed, []byte("aad-B")); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("err=%v, want ErrAuthFailed", err)
	}
}

// TestOpenRejectsNonceChange — nonces are authenticated implicitly
// through the CBC-MAC seed.
func TestOpenRejectsNonceChange(t *testing.T) {
	c := mustNew(t, k128())
	sealed, err := c.Seal(nil, n13(), []byte("p"), nil)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), n13()...)
	tampered[0] ^= 0x01
	if _, err := c.Open(nil, tampered, sealed, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("err=%v, want ErrAuthFailed", err)
	}
}

// TestSealDeterministicForFixedInput seals a fixed input and opens it
// again: Open must recover the plaintext. No expected ciphertext is
// compared.
func TestSealDeterministicForFixedInput(t *testing.T) {
	c := mustNew(t, k128())
	plain := []byte{
		0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27,
		0x28, 0x29, 0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f,
		0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37,
	}
	aad := []byte{
		0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
		0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
		0x10, 0x11, 0x12, 0x13,
	}
	sealed, err := c.Seal(nil, n13(), plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	// If Seal is right, Open must recover the input; nothing else is
	// compared here.
	out, err := c.Open(nil, n13(), sealed, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(out, plain) {
		t.Fatalf("round-trip drift")
	}
}

// TestRejectsOversizePlaintext catches the L=2 length-field overflow
// guard at the API boundary.
func TestRejectsOversizePlaintext(t *testing.T) {
	c := mustNew(t, k128())
	_, err := c.Seal(nil, n13(), make([]byte, 0x10000), nil)
	if !errors.Is(err, ErrPlaintextTooLong) {
		t.Fatalf("err=%v, want ErrPlaintextTooLong", err)
	}
}

// --- Published inputs, round trip only ---
//
// The tests below take key, nonce, associated data and plaintext in the
// form of published CCM examples (NIST SP 800-38C Appendix C, RFC 3610
// section 8). The published ones have shorter tags than the 16 bytes of
// this package (TagSize), so no ciphertext of theirs is compared: each
// test seals, opens and compares the plaintext.

// TestNIST_SP80038C_Example4_RoundTrip seals and opens an input in the
// form of the examples of NIST SP 800-38C Appendix C: counting bytes for
// the key, a 13-byte nonce, 20 bytes of associated data and 24 of
// plaintext. No ciphertext is compared; that Open takes what Seal made
// shows that the CBC-MAC and the CTR part agree.
func TestNIST_SP80038C_Example4_RoundTrip(t *testing.T) {
	// Key, nonce, associated data and plaintext.
	key := []byte{
		0x40, 0x41, 0x42, 0x43, 0x44, 0x45, 0x46, 0x47,
		0x48, 0x49, 0x4a, 0x4b, 0x4c, 0x4d, 0x4e, 0x4f,
	}
	// 13 bytes, which leaves L=2 for the length field.
	nonce := []byte{
		0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
		0x18, 0x19, 0x1a, 0x1b, 0x1c,
	}
	// a (additional authenticated data, 20 bytes):
	aad := []byte{
		0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
		0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
		0x10, 0x11, 0x12, 0x13,
	}
	// p (plaintext, 24 bytes):
	plain := []byte{
		0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27,
		0x28, 0x29, 0x2a, 0x2b, 0x2c, 0x2d, 0x2e, 0x2f,
		0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37,
	}

	c := mustNew(t, key)
	sealed, err := c.Seal(nil, nonce, plain, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if len(sealed) != len(plain)+TagSize {
		t.Fatalf("sealed len=%d, want %d", len(sealed), len(plain)+TagSize)
	}
	recovered, err := c.Open(nil, nonce, sealed, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(recovered, plain) {
		t.Fatalf("round-trip mismatch: got % X, want % X", recovered, plain)
	}
}

// TestNIST_RFC3610_Vector1_RoundTrip exercises Seal + Open against the
// RFC 3610 §8 Test Vector #1 inputs (key + nonce + header + plaintext).
// The RFC's tag has 8 bytes and ours 16, so its ciphertext is not
// compared: the test asserts the round trip with these inputs.
func TestNIST_RFC3610_Vector1_RoundTrip(t *testing.T) {
	// RFC 3610 §8 Test Vector #1.
	key := []byte{
		0xC0, 0xC1, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7,
		0xC8, 0xC9, 0xCA, 0xCB, 0xCC, 0xCD, 0xCE, 0xCF,
	}
	nonce := []byte{
		0x00, 0x00, 0x00, 0x03, 0x02, 0x01, 0x00, 0xA0,
		0xA1, 0xA2, 0xA3, 0xA4, 0xA5,
	}
	aad := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}
	plain := []byte{
		0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F,
		0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
		0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1D, 0x1E,
	}

	c := mustNew(t, key)
	sealed, err := c.Seal(nil, nonce, plain, aad)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if len(sealed) != len(plain)+TagSize {
		t.Fatalf("sealed len=%d, want %d", len(sealed), len(plain)+TagSize)
	}
	recovered, err := c.Open(nil, nonce, sealed, aad)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(recovered, plain) {
		t.Fatalf("round-trip mismatch: got % X, want % X", recovered, plain)
	}
}

// TestNIST_RFC3610_TamperedVectors verifies authentication-failure detection
// with the key and nonce of RFC 3610 §8 Test Vector #1 and a plaintext of
// its own, without associated data — the tag check must catch a
// single-byte flip.
func TestNIST_RFC3610_TamperedVectors(t *testing.T) {
	key := []byte{
		0xC0, 0xC1, 0xC2, 0xC3, 0xC4, 0xC5, 0xC6, 0xC7,
		0xC8, 0xC9, 0xCA, 0xCB, 0xCC, 0xCD, 0xCE, 0xCF,
	}
	nonce := []byte{
		0x00, 0x00, 0x00, 0x03, 0x02, 0x01, 0x00, 0xA0,
		0xA1, 0xA2, 0xA3, 0xA4, 0xA5,
	}
	plain := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	c := mustNew(t, key)
	sealed, err := c.Seal(nil, nonce, plain, nil)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	// Flip last byte of the tag.
	sealed[len(sealed)-1] ^= 0xFF
	if _, err := c.Open(nil, nonce, sealed, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("tampered tag: err=%v, want ErrAuthFailed", err)
	}
}
