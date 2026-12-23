// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package pairsignal

import "testing"

func TestSinkEmit(t *testing.T) {
	var nilSink Sink
	nilSink.Emit(Event{Kind: Command}) // a nil sink records nothing and does not panic
	var got []Event
	s := Sink(func(e Event) { got = append(got, e) })
	s.Emit(Event{Kind: FailSafeEnded, Cause: FailSafeTimer})
	if len(got) != 1 || got[0].Kind != FailSafeEnded || got[0].Cause != FailSafeTimer {
		t.Fatalf("got %+v", got)
	}
}

// TestTokenID: a token's fingerprint is 4 bytes of its SHA-256, the same
// for the same token, different for another, and never its bytes.
func TestTokenID(t *testing.T) {
	a := []byte{0xA1, 0xB2, 0xC3, 0xD4, 0xE5, 0xF6, 0x07, 0x18}
	id := TokenID(a)
	if TokenID(nil) != "" {
		t.Error("a missing token has a fingerprint")
	}
	if len(id) != 8 || id != TokenID(append([]byte(nil), a...)) || id == TokenID([]byte{0xA1}) || id == "a1b2c3d4" {
		t.Fatalf("TokenID %q", id)
	}
}
