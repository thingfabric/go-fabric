// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"bytes"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// hostOwnValue is a host server's own struct without EncodeTLV.
type hostOwnValue struct{ A int }

// TestUnencodableValueIsAnError (E6): a value the attribute writer cannot
// encode — a host's own struct, a non-empty []any — is
// im.ErrUnencodableValue, and the writer has written nothing for it: no
// null and no empty list stands in for the value. An empty []any is
// still the empty list it states.
func TestUnencodableValueIsAnError(t *testing.T) {
	t.Parallel()
	for _, v := range []any{hostOwnValue{A: 1}, []any{uint8(1)}} {
		enc := tlv.NewEncoder()
		err := defaultAttributeValueWriter(enc, tlv.AnonymousTag(), im.AttributeValue{Value: v})
		if !errors.Is(err, im.ErrUnencodableValue) {
			t.Errorf("%T: %v, want ErrUnencodableValue", v, err)
		}
		if b, _ := enc.Bytes(); len(b) != 0 {
			t.Errorf("%T: wrote %X, want nothing", v, b)
		}
	}
	enc := tlv.NewEncoder()
	if err := defaultAttributeValueWriter(enc, tlv.AnonymousTag(), im.AttributeValue{Value: []any{}}); err != nil {
		t.Fatal(err)
	}
	want := tlv.NewEncoder()
	want.StartArray(tlv.AnonymousTag())
	_ = want.EndContainer()
	wb, _ := want.Bytes()
	if b, _ := enc.Bytes(); !bytes.Equal(b, wb) {
		t.Errorf("empty []any: %X, want the empty array %X", b, wb)
	}
}
