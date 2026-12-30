// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tlv

import (
	"errors"
	"testing"
)

// TestFail: a failed stream has no bytes, whatever is written, rewound or
// failed again after it, until a Reset; a nil error fails nothing.
func TestFail(t *testing.T) {
	t.Parallel()
	first, second := errors.New("first"), errors.New("second")
	enc := NewEncoder()
	enc.Fail(nil)
	enc.PutUint(AnonymousTag(), 1)
	if _, err := enc.Bytes(); err != nil {
		t.Fatalf("after Fail(nil): %v", err)
	}
	enc.Fail(first)
	enc.Fail(second)
	enc.PutUint(AnonymousTag(), 2)
	if _, err := enc.Bytes(); !errors.Is(err, first) {
		t.Errorf("after two failures: %v, want the first", err)
	}
	enc.Reset()
	enc.PutUint(AnonymousTag(), 3)
	if b, err := enc.Bytes(); err != nil || len(b) == 0 {
		t.Errorf("after Reset: % x, %v", b, err)
	}
}
