// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valueenc_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/internal/valueenc"
	"thingfabric.dev/go-fabric/tlv"
)

// TestEncode holds the containment: a well-formed value comes back as the
// one anonymous element it wrote, byte for byte what a plain encoder
// produces; every other outcome is an error and nothing else.
func TestEncode(t *testing.T) {
	t.Parallel()
	valueenc.ExpectPanic("host bug")
	valueenc.ExpectPanic("tlv: context tag inside Array container (tag=0); use AnonymousTag()")
	good := func(enc *tlv.Encoder, tag tlv.Tag) error {
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), 7)
		enc.StartList(tlv.ContextTag(1))
		enc.PutUTF8(tlv.ContextTag(1), "x")
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		return nil
	}
	want := tlv.NewEncoder()
	good(want, tlv.AnonymousTag())
	wantBytes, _ := want.Bytes()

	got, err := valueenc.Encode(good)
	if err != nil || !bytes.Equal(got, wantBytes) {
		t.Fatalf("good value: %x, %v; want %x", got, err, wantBytes)
	}
	if got, err := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error { enc.PutNull(tag); return nil }); err != nil || !bytes.Equal(got, []byte{byte(tlv.TypeNull)}) {
		t.Fatalf("null: %x, %v", got, err)
	}
	// A surplus EndContainer writes nothing on an encoder of its own: the
	// value is intact and nothing outside it is closed.
	if got, err := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error { good(enc, tag); _ = enc.EndContainer(); return nil }); err != nil || !bytes.Equal(got, wantBytes) {
		t.Fatalf("surplus EndContainer: %x, %v", got, err)
	}

	for _, tc := range []struct {
		name  string
		write func(*tlv.Encoder, tlv.Tag) error
		is    error
	}{
		{"panic", func(*tlv.Encoder, tlv.Tag) error { panic("host bug") }, valueenc.ErrPanic},
		{"one open", func(enc *tlv.Encoder, tag tlv.Tag) error {
			enc.StartStruct(tag)
			enc.PutUint(tlv.ContextTag(0), 1)
			return nil
		}, tlv.ErrUnbalancedContainer},
		{"two open", func(enc *tlv.Encoder, tag tlv.Tag) error {
			enc.StartStruct(tag)
			enc.StartList(tlv.ContextTag(0))
			return nil
		}, tlv.ErrUnbalancedContainer},
		{"context tag in array panics", func(enc *tlv.Encoder, tag tlv.Tag) error {
			enc.StartArray(tag)
			enc.PutUint(tlv.ContextTag(0), 1)
			_ = enc.EndContainer()
			return nil
		}, valueenc.ErrPanic},
		{"zero elements", func(*tlv.Encoder, tlv.Tag) error { return nil }, valueenc.ErrNotOneElement},
		{"two elements", func(enc *tlv.Encoder, tag tlv.Tag) error {
			enc.PutUint(tag, 1)
			enc.PutUint(tag, 2)
			return nil
		}, valueenc.ErrNotOneElement},
		{"other tag", func(enc *tlv.Encoder, _ tlv.Tag) error { enc.PutUint(tlv.ContextTag(3), 1); return nil }, valueenc.ErrNotOneElement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := valueenc.Encode(tc.write)
			if !errors.Is(err, tc.is) || got != nil {
				t.Fatalf("%x, %v; want %v", got, err, tc.is)
			}
		})
	}
	_, err = valueenc.Encode(func(*tlv.Encoder, tlv.Tag) error { panic("host bug") })
	if msg := err.Error(); strings.Contains(msg, "host bug") || !strings.Contains(msg, "string: (redacted)") || strings.Contains(msg, "goroutine") {
		t.Fatalf("panic error %q, want the type, the value withheld and no stack", msg)
	}
	if st := valueenc.PanicStack(err); !strings.Contains(string(st), "goroutine") {
		t.Fatalf("panic error without its stack: %q", st)
	}
	// A runtime error keeps the runtime's own message.
	_, err = valueenc.Encode(func(*tlv.Encoder, tlv.Tag) error {
		s := []int{1}
		i := len(s)
		_ = s[i]
		return nil
	})
	valueenc.ForgetUnexpectedPanics(1) // provoked on purpose; a runtime error cannot be declared by value
	if msg := err.Error(); !errors.Is(err, valueenc.ErrPanic) || !strings.Contains(msg, "index out of range") {
		t.Fatalf("runtime panic error %q, want the runtime's message", msg)
	}
	if valueenc.PanicStack(errors.New("x")) != nil {
		t.Fatal("a stack for an error that is no panic")
	}
}

// TestTripwireCountsUndeclaredPanics: a contained panic no test declared
// is counted, a declared one is not ([valueenc.UnexpectedPanics]).
func TestTripwireCountsUndeclaredPanics(t *testing.T) {
	valueenc.ExpectPanic("host bug")
	before, _ := valueenc.UnexpectedPanics()
	_, _ = valueenc.Encode(func(*tlv.Encoder, tlv.Tag) error { panic("host bug") })
	if n, _ := valueenc.UnexpectedPanics(); n != before {
		t.Fatalf("a declared panic was counted: %d, want %d", n, before)
	}
	type undeclared struct{ n int }
	_, _ = valueenc.Encode(func(*tlv.Encoder, tlv.Tag) error { panic(undeclared{1}) })
	_, _ = valueenc.Encode(func(*tlv.Encoder, tlv.Tag) error { panic([]int{1}) }) // not comparable
	n, last := valueenc.UnexpectedPanics()
	if n != before+2 || !strings.Contains(last, "goroutine") {
		t.Fatalf("undeclared panics counted %d (want %d), last %q", n, before+2, last)
	}
	valueenc.ForgetUnexpectedPanics(n - before)
}
