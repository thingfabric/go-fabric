// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package reportchunk

import (
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestMemberSizeOfARefusingWriter: a writer that refuses a member, or
// leaves its container open, is measured as the member's own bytes — the
// estimate never takes a failed encoding's length.
func TestMemberSizeOfARefusingWriter(t *testing.T) {
	t.Parallel()
	m := []byte{0x04, 0x01}
	refuse := func(*tlv.Encoder, tlv.Tag, im.AttributeValue) error { return im.ErrUnencodableValue }
	if n := memberSize(refuse, m); n != len(m) {
		t.Errorf("refusing writer: %d, want %d", n, len(m))
	}
	open := func(enc *tlv.Encoder, tag tlv.Tag, _ im.AttributeValue) error { enc.StartStruct(tag); return nil }
	if n := memberSize(open, m); n != len(m) {
		t.Errorf("writer leaving a container open: %d, want %d", n, len(m))
	}
	if n := memberSize(Writer(nil), m); n != len(m) {
		t.Errorf("Writer: %d, want %d", n, len(m))
	}
}
