// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/vocabseam"
)

// TestVocabularyHelpers holds the small helpers of the vocabulary that the
// server runtime's tests reached before ADR 0033's move: the held type of
// a relaxed element, the stored width, the bit width, the global types,
// the property name and the vendor prefix.
func TestVocabularyHelpers(t *testing.T) {
	t.Parallel()
	enum := Type{Kind: KindEnum, Bits: 8, Enum: &Enum{Name: "E"}}
	c := Constraint{Text: "max 3"}
	if ht, hc := held(enum, c, ""); ht.Kind != KindEnum || hc.Text != "max 3" {
		t.Errorf("held without relaxation: %v %v", ht.Kind, hc.Text)
	}
	if ht, hc := held(enum, c, "chip"); ht.Kind != KindUint || ht.Enum != nil || ht.Bits != 8 || hc.Text != "" {
		t.Errorf("held relaxed: %+v %+v", ht, hc)
	}
	for _, w := range []struct {
		bits, want int
	}{{0, 64}, {65, 64}, {8, 8}} {
		if got := bitWidth(w.bits); got != w.want {
			t.Errorf("bitWidth(%d) = %d, want %d", w.bits, got, w.want)
		}
	}
	for _, s := range []struct {
		t    Type
		in   any
		want any
	}{
		{Type{Kind: KindUint, Bits: 16}, uint64(300), uint16(300)},
		{Type{Kind: KindUint, Bits: 32}, uint64(70000), uint32(70000)},
		{Type{Kind: KindUint, Bits: 8}, uint64(300), uint64(300)},
		{Type{Kind: KindInt, Bits: 8}, int64(-3), int8(-3)},
		{Type{Kind: KindInt, Bits: 16}, int64(-300), int16(-300)},
		{Type{Kind: KindInt, Bits: 32}, int64(-70000), int32(-70000)},
		{Type{Kind: KindInt, Bits: 8}, int64(300), int64(300)},
		{Type{Kind: KindFloat32}, 1.5, float32(1.5)},
		{Type{Kind: KindFloat64}, 1.5, 1.5},
	} {
		if got := stored(s.t, s.in); got != s.want {
			t.Errorf("stored(%v bits %d, %v) = %T %v, want %T %v", s.t.Kind, s.t.Bits, s.in, got, got, s.want, s.want)
		}
	}
	if typ, ok := GlobalAttributeType(AttrFeatureMap); !ok || typ.Kind != KindBitmap || typ.Bits != 32 {
		t.Errorf("FeatureMap: %+v %v", typ, ok)
	}
	if _, ok := GlobalAttributeType(0); ok {
		t.Error("attribute 0 is a global attribute")
	}
	if got := PropertyName("PIROccupiedToUnoccupiedDelay"); got != "pirOccupiedToUnoccupiedDelay" {
		t.Errorf("PropertyName: %q", got)
	}
	if VendorPrefix(0xFFF1_FC01) != 0xFFF1 || VendorPrefix(0x0006) != 0 {
		t.Error("VendorPrefix")
	}
	if !(&Attribute{Access: Access{RW: "RW"}}).Writable() || (&Attribute{Access: Access{RW: "RW"}, Quality: Quality{Fixed: true}}).Writable() || (&Attribute{Access: Access{RW: "R"}}).Writable() {
		t.Error("Writable")
	}
	if (&Cluster{}).ResponseOf(nil) != nil {
		t.Error("ResponseOf(nil) is not nil")
	}
}

// TestElementIDChecks: the id checks refuse what matter.js's model
// refuses, wrapping ErrIllegalID, and admit the rest.
func TestElementIDChecks(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
	}{
		{"cluster standard", CheckClusterID(0x0006)},
		{"cluster vendor", CheckClusterID(0xFFF1_FC01)},
		{"attribute global", CheckAttributeID(0xFFFD)},
		{"attribute", CheckAttributeID(0x4000)},
		{"command", CheckCommandID(0x00FF)},
		{"event", CheckEventID(0x0001)},
	} {
		if c.err != nil {
			t.Errorf("%s refused: %v", c.name, c.err)
		}
	}
	for _, c := range []struct {
		name string
		err  error
	}{
		{"cluster prefix", CheckClusterID(0xFFF5_0001)},
		{"cluster suffix ffff", CheckClusterID(0x0000_FFFF)},
		{"cluster standard suffix", CheckClusterID(0x0000_8000)},
		{"cluster vendor suffix", CheckClusterID(0xFFF1_0001)},
		{"attribute", CheckAttributeID(0x5000)},
		{"command", CheckCommandID(0x0100)},
		{"event", CheckEventID(0x0100)},
	} {
		if !errors.Is(c.err, ErrIllegalID) {
			t.Errorf("%s: %v, want ErrIllegalID", c.name, c.err)
		}
	}
}

// TestDecodeRequestRefusal: a refused payload of a command that states a
// refusal answers that status, keeping the error's class; one without a
// stated refusal keeps the decoder's error.
func TestDecodeRequestRefusal(t *testing.T) {
	t.Parallel()
	refused := &FieldError{Status: im.StatusInvalidCommand, Msg: "bad", class: ErrWrongType}
	decode := func(Node) (any, error) { return nil, refused }
	cmd := &Command{Decode: decode, Check: RequestCheck{Refusal: im.StatusConstraintError}}
	_, err := cmd.DecodeRequest(Node{})
	if fe, ok := errors.AsType[*FieldError](err); !ok || fe.Status != im.StatusConstraintError || !errors.Is(err, ErrWrongType) {
		t.Errorf("stated refusal: %v", err)
	}
	if _, err := (&Command{Decode: decode}).DecodeRequest(Node{}); err != refused { //nolint:errorlint // the decoder's own error, unchanged
		t.Errorf("without a stated refusal: %v", err)
	}
	plain := errors.New("plain")
	if _, err := (&Command{Decode: func(Node) (any, error) { return nil, plain }, Check: RequestCheck{Refusal: im.StatusConstraintError}}).DecodeRequest(Node{}); err != plain { //nolint:errorlint // the decoder's own error, unchanged
		t.Errorf("a non-field error: %v", err)
	}
}

// TestVocabSeamInstalled: the init fills every helper of the seam the
// server runtime reads, the Nullable probe answering a Nullable and
// refusing anything else.
func TestVocabSeamInstalled(t *testing.T) {
	t.Parallel()
	if vocabseam.Held == nil || vocabseam.Stored == nil || vocabseam.Arg == nil || vocabseam.LhsOf == nil || vocabseam.RhsOf == nil ||
		vocabseam.CheckElementIDs == nil || vocabseam.FeaturesOnly == nil || vocabseam.Underlying == nil || vocabseam.NullValue == nil ||
		vocabseam.NullableType == nil || vocabseam.BitWidth == nil || vocabseam.FabricIndexFieldID != fabricIndexFieldID {
		t.Fatal("a helper of the seam is not installed")
	}
	if v, isNull, ok := vocabseam.NullValue(ValueOf(uint8(3))); !ok || isNull || v != uint8(3) {
		t.Errorf("NullValue(ValueOf(3)) = %v %v %v", v, isNull, ok)
	}
	if _, isNull, ok := vocabseam.NullValue(NullOf[uint8]()); !ok || !isNull {
		t.Errorf("NullValue(NullOf) = null %v, ok %v", isNull, ok)
	}
	if _, _, ok := vocabseam.NullValue(3); ok {
		t.Error("3 is a Nullable")
	}
	only := vocabseam.FeaturesOnly.(func(FeatureContext) FeatureContext)(Context(&Cluster{Revision: 4}, 0))
	if _, ok := only.(interface{ Revision() uint16 }); ok {
		t.Error("the features-only context still carries the revision")
	}
}
