// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package attestation

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/internal/der"
)

// nestedSequences is depth SEQUENCEs around a NULL, each in the minimal
// length form.
func nestedSequences(depth int) []byte {
	b := []byte{0x05, 0x00}
	for range depth {
		b = der.EncodeContent(derSequenceTag, b)
	}
	return b
}

// TestDERIsBounded holds review C #87 on the attestation path: the package
// decodes through internal/der's bounded decoder, so a Certification
// Declaration or a certificate nested one level deeper than
// der.DefaultMaxDepth is refused before the walk reads it — the
// encoding/asn1 reading before recursed without a bound — and so is a body
// that names more nodes than the budget. A nesting within the bound still
// decodes.
func TestDERIsBounded(t *testing.T) {
	t.Parallel()
	if _, err := decodeDER(nestedSequences(der.DefaultMaxDepth)); err != nil {
		t.Fatalf("%d levels: %v", der.DefaultMaxDepth, err)
	}
	deep := nestedSequences(der.DefaultMaxDepth + 1)
	if _, err := decodeDER(deep); !errors.Is(err, der.ErrTooDeep) {
		t.Fatalf("%d levels: %v, want der.ErrTooDeep", der.DefaultMaxDepth+1, err)
	}
	if _, err := parseDeclaration(deep); !errors.Is(err, der.ErrTooDeep) {
		t.Fatalf("parseDeclaration of %d levels: %v, want der.ErrTooDeep", der.DefaultMaxDepth+1, err)
	}
	if _, err := readEncoding(deep); !errors.Is(err, der.ErrTooDeep) {
		t.Fatalf("readEncoding of %d levels: %v, want der.ErrTooDeep", der.DefaultMaxDepth+1, err)
	}
	wide := der.EncodeContent(derSequenceTag, bytes.Repeat([]byte{0x05, 0x00}, attestationDERMaxNodes+1))
	if _, err := decodeDER(wide); !errors.Is(err, der.ErrTooManyNodes) {
		t.Fatalf("%d nodes: %v, want der.ErrTooManyNodes", attestationDERMaxNodes+1, err)
	}
}
