// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valueenc_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
)

// malformedWritersP10 write one complete, balanced, anonymously tagged
// element whose inner tags break the container rules of tlv.Validate.
var malformedWritersP10 = map[string]func(*tlv.Encoder, tlv.Tag) error{
	"anonymous member of a Structure": func(enc *tlv.Encoder, tag tlv.Tag) error {
		enc.StartStruct(tag)
		enc.PutUint(tlv.AnonymousTag(), 1)
		_ = enc.EndContainer()
		return nil
	},
	"context-tagged member of an Array": func(enc *tlv.Encoder, tag tlv.Tag) error {
		// Array { ctx(1) uint8 5 }
		_ = enc.PutRawElement(tag, []byte{0x16, 0x24, 0x01, 0x05, 0x18})
		return nil
	},
}

// TestMalformedElementIsRefusedP10 (P10-wire-6402): an element that
// passes the one-element check but breaks the tag rules of its containers
// is refused by Encode and by Scratch.Encode ([valueenc.ErrMalformed],
// wrapping tlv's error), so it costs its own path instead of reaching the
// message. Red at d1ab4e970: both elements were returned with a nil error.
// The elements are declared to the tripwire (P10S-test-7202).
func TestMalformedElementIsRefusedP10(t *testing.T) {
	var s valueenc.Scratch
	for name, write := range malformedWritersP10 {
		valueenc.ExpectMalformed(rawElementP10(t, write))
		for entry, encode := range map[string]func(func(*tlv.Encoder, tlv.Tag) error) ([]byte, error){
			"Encode":         valueenc.Encode,
			"Scratch.Encode": s.Encode,
		} {
			el, err := encode(write)
			if !errors.Is(err, valueenc.ErrMalformed) || errors.Is(err, valueenc.ErrNotOneElement) {
				t.Fatalf("%s, %s: element % X err %v, want ErrMalformed", name, entry, el, err)
			}
			if el != nil {
				t.Fatalf("%s, %s: element % X returned beside the error", name, entry, el)
			}
		}
	}
	// Control: a well-formed Structure still encodes.
	el, err := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error {
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(1), 1)
		_ = enc.EndContainer()
		return nil
	})
	if err != nil || len(el) == 0 {
		t.Fatalf("well-formed Structure: element % X err %v", el, err)
	}
}

// TestUndeclaredMalformedElementIsCountedP10S (P10S-test-7202): a refused
// element no test declared with [valueenc.ExpectMalformed] counts on the
// tripwire as an undeclared panic does, by Encode and by Scratch.Encode,
// so a malformed element one of this module's encoders writes fails the
// package's TestMain. Red at 6f8dcf61e: ErrMalformed was not counted.
func TestUndeclaredMalformedElementIsCountedP10S(t *testing.T) {
	// Structure { anonymous uint8 2 } — bytes no other test declares.
	write := func(enc *tlv.Encoder, tag tlv.Tag) error {
		enc.StartStruct(tag)
		enc.PutUint(tlv.AnonymousTag(), 2)
		_ = enc.EndContainer()
		return nil
	}
	var s valueenc.Scratch
	for entry, encode := range map[string]func(func(*tlv.Encoder, tlv.Tag) error) ([]byte, error){
		"Encode":         valueenc.Encode,
		"Scratch.Encode": s.Encode,
	} {
		before, _ := valueenc.UnexpectedPanics()
		if _, err := encode(write); !errors.Is(err, valueenc.ErrMalformed) {
			t.Fatalf("%s: err %v, want ErrMalformed", entry, err)
		}
		n, last := valueenc.UnexpectedPanics()
		if n != before+1 {
			t.Fatalf("%s: undeclared malformed element counted %d, want %d", entry, n, before+1)
		}
		valueenc.ForgetUnexpectedPanics(1) // provoked on purpose
		if !strings.Contains(last, "malformed") {
			t.Fatalf("%s: last %q, want the malformed element's error", entry, last)
		}
	}
}

// rawElementP10 is what write writes under an anonymous tag on a plain
// encoder: the bytes the tripwire is told to expect.
func rawElementP10(t *testing.T, write func(*tlv.Encoder, tlv.Tag) error) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	write(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}
