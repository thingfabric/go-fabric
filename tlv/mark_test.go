// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tlv_test

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/tlv"
)

// TestRewindDropsAFailedWrite: what a writer wrote after the mark is
// gone — opened containers included, a container of the caller it closed
// reopened — and the stream goes on as if the writer had not run.
func TestRewindDropsAFailedWrite(t *testing.T) {
	t.Parallel()
	want := tlv.NewEncoder()
	want.StartStruct(tlv.AnonymousTag())
	want.StartArray(tlv.ContextTag(1))
	want.PutNull(tlv.AnonymousTag())
	_ = want.EndContainer()
	_ = want.EndContainer()
	wantBytes, err := want.Bytes()
	if err != nil {
		t.Fatal(err)
	}

	for name, fail := range map[string]func(*tlv.Encoder){
		"opens":  func(e *tlv.Encoder) { e.StartStruct(tlv.AnonymousTag()); e.PutUint(tlv.ContextTag(0), 1) },
		"closes": func(e *tlv.Encoder) { _ = e.EndContainer(); _ = e.EndContainer(); e.PutUint(tlv.ContextTag(9), 1) },
	} {
		enc := tlv.NewEncoder()
		enc.StartStruct(tlv.AnonymousTag())
		enc.StartArray(tlv.ContextTag(1))
		m := enc.Mark()
		fail(enc)
		if err := enc.Rewind(m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// The array is open again: the member lands in it.
		enc.PutNull(tlv.AnonymousTag())
		_ = enc.EndContainer()
		_ = enc.EndContainer()
		got, err := enc.Bytes()
		if err != nil || !bytes.Equal(got, wantBytes) {
			t.Errorf("%s: %X, %v; want %X", name, got, err, wantBytes)
		}
	}
}

// TestRewindDeepNesting: a mark taken more than eight containers deep
// restores every one of them.
func TestRewindDeepNesting(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	for range 10 {
		enc.StartArray(tlv.AnonymousTag())
	}
	m := enc.Mark()
	for range 10 {
		_ = enc.EndContainer()
	}
	if err := enc.Rewind(m); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if err := enc.EndContainer(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := enc.Bytes(); err != nil {
		t.Fatal(err)
	}
}

// TestRewindAfterReset: a mark the stream no longer reaches is refused,
// and the encoder is left as it is.
func TestRewindAfterReset(t *testing.T) {
	t.Parallel()
	enc := tlv.NewEncoder()
	enc.PutUint(tlv.AnonymousTag(), 1)
	m := enc.Mark()
	enc.Reset()
	if err := enc.Rewind(m); !errors.Is(err, tlv.ErrMarkAhead) {
		t.Fatalf("Rewind after Reset: %v, want ErrMarkAhead", err)
	}
	if got, err := enc.Bytes(); err != nil || len(got) != 0 {
		t.Errorf("encoder after a refused rewind: %X, %v", got, err)
	}
}

// TestMarkDoesNotAllocate: the mark a value writer is wrapped in costs no
// allocation at the depth of an Interaction Model message.
func TestMarkDoesNotAllocate(t *testing.T) {
	enc := tlv.NewEncoder()
	for range 4 {
		enc.StartStruct(tlv.AnonymousTag())
	}
	enc.PutUint(tlv.ContextTag(0), 1)
	if n := testing.AllocsPerRun(100, func() {
		m := enc.Mark()
		enc.PutUint(tlv.ContextTag(1), 2)
		_ = enc.Rewind(m)
	}); n != 0 {
		t.Errorf("Mark and Rewind allocate %v times", n)
	}
}
