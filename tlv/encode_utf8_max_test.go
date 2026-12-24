// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package tlv

import (
	"bytes"
	"testing"
)

// PutUTF8Bounded with maxBytes ≤ 0 imposes no bound: a
// negative maximum from a host's BoundedString must not panic the encoder,
// as a plain b[:maxBytes] would. matter.js refuses a negative maxLength at
// schema construction (TlvString.ts:54 at effbe2151), never per encode.
func TestPutUTF8Bounded_NonPositiveMaxIsUnbounded(t *testing.T) {
	t.Parallel()
	for _, maxBytes := range []int{-1, 0} {
		for _, s := range []string{"", "go-fabric"} {
			enc := NewEncoder()
			enc.PutUTF8Bounded(AnonymousTag(), s, maxBytes)
			want := NewEncoder()
			want.PutUTF8(AnonymousTag(), s)
			got, err := enc.Bytes()
			if err != nil {
				t.Fatalf("Bytes: %v", err)
			}
			wantBytes, _ := want.Bytes()
			if !bytes.Equal(got, wantBytes) {
				t.Errorf("PutUTF8Bounded(%q, %d) = %x, want PutUTF8's %x", s, maxBytes, got, wantBytes)
			}
		}
	}
}

// A character string is never emitted ill-formed: each ill-formed byte
// sequence becomes U+FFFD, as matter.js's TextEncoder-based
// Bytes.fromString (Bytes.ts:125-131 at effbe2151) can produce nothing
// else; each maximal subpart becomes one U+FFFD, as the decoder reads
// them. The bounded writer trims the sanitised string, so an input that
// is ill-formed from its first byte trims to replacement characters, not
// to "".
func TestPutUTF8_IllFormedInputIsSanitised(t *testing.T) {
	t.Parallel()
	enc := NewEncoder()
	enc.PutUTF8(AnonymousTag(), "a\xffb")
	got, err := enc.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	if want := []byte{0x0C, 0x05, 0x61, 0xEF, 0xBF, 0xBD, 0x62}; !bytes.Equal(got, want) {
		t.Fatalf("PutUTF8(\"a\\xffb\") = % X, want % X", got, want)
	}
	// "\xff\xfe" is two maximal subparts: U+FFFD U+FFFD "abc", trimmed to
	// 4 bytes on a rune boundary.
	enc = NewEncoder()
	enc.PutUTF8Bounded(AnonymousTag(), "\xff\xfeabc", 4)
	if got, err = enc.Bytes(); err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	if want := []byte{0x0C, 0x03, 0xEF, 0xBF, 0xBD}; !bytes.Equal(got, want) {
		t.Errorf("PutUTF8Bounded = % X, want % X (one U+FFFD)", got, want)
	}
}
