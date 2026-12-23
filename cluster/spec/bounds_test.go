// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec_test

import (
	"errors"
	"math"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

func TestRanges(t *testing.T) {
	t.Parallel()
	if spec.UintMax(8, false) != 255 || spec.UintMax(8, true) != 254 || spec.UintMax(0, false) != math.MaxUint64 {
		t.Error("UintMax")
	}
	if lo, hi := spec.IntRange(8, false); lo != -128 || hi != 127 {
		t.Error("IntRange")
	}
	if lo, _ := spec.IntRange(16, true); lo != -32767 {
		t.Error("nullable IntRange")
	}
	if lo, hi := spec.IntRange(99, false); lo != math.MinInt64 || hi != math.MaxInt64 {
		t.Error("IntRange 64")
	}
	// UTF-8 bytes as encoded (matter.js
	// packages/general/src/util/Bytes.ts:138 at effbe2151, utf8Length):
	// "😀" is four bytes (two UTF-16 code units), "é" two, and an
	// ill-formed byte the three of the U+FFFD the encoder writes.
	// An ill-formed string that also holds an IS1 counts whole, not up to
	// the IS1 the re-decode cuts at: "a", U+FFFD, IS1, "b" is six bytes.
	for s, want := range map[string]int{"a😀": 5, "é": 2, "": 0, "a\xff": 4, "\xe2\x82": 3, "a\xff\x1fb": 6} {
		if got := spec.StringLength(s); got != want {
			t.Errorf("StringLength(%q) = %d, want %d", s, got, want)
		}
	}
}

// TestErrorfWraps pins that a status error built with %w keeps its
// status and its message, and that errors.Is and errors.As reach the
// wrapped errors — one, several, or none.
func TestErrorfWraps(t *testing.T) {
	t.Parallel()
	sentinel, other := errors.New("sentinel"), errors.New("other")
	for _, tc := range []struct {
		err  error
		msg  string
		is   []error
		isnt error
	}{
		{spec.Errorf(contract.StatusConstraintError, "x: %w", sentinel), "x: sentinel", []error{sentinel}, other},
		{spec.Errorf(contract.StatusConstraintError, "%w and %w", sentinel, other), "sentinel and other", []error{sentinel, other}, nil},
		{spec.Errorf(contract.StatusConstraintError, "plain %d", 7), "plain 7", nil, sentinel},
	} {
		if tc.err.Error() != tc.msg {
			t.Errorf("message %q, want %q", tc.err, tc.msg)
		}
		var se im.StatusCodeError
		if !errors.As(tc.err, &se) || se.MatterStatusCode() != contract.StatusConstraintError {
			t.Errorf("%q: status lost", tc.err)
		}
		for _, w := range tc.is {
			if !errors.Is(tc.err, w) {
				t.Errorf("%q does not wrap %v", tc.err, w)
			}
		}
		if tc.isnt != nil && errors.Is(tc.err, tc.isnt) {
			t.Errorf("%q wraps %v", tc.err, tc.isnt)
		}
	}
}
