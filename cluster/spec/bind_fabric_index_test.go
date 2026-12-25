// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestFabricIndexOfADecodedStruct: a fabric-scoped struct decodes without
// its FabricIndex, as a write carries it, to index 0, no fabric — also into a
// value that named one before; a field that is there is an unsigned integer
// from 1 to 254. An event's FabricIndex is mandatory.
func TestFabricIndexOfADecodedStruct(t *testing.T) {
	t.Parallel()
	node := func(put func(*tlv.Encoder)) spec.Node {
		return wireNodeOf(t, encodeFunc(func(enc *tlv.Encoder, tag tlv.Tag) {
			enc.StartStruct(tag)
			enc.PutOctets(tlv.ContextTag(1), []byte{0x17, 0x18})
			put(enc)
			_ = enc.EndContainer()
		}))
	}
	absent := node(func(*tlv.Encoder) {})
	v := acldef.AccessControlExtensionStruct{FabricIndex: 3}
	if err := spec.RequireFabricIndex(absent); err == nil {
		t.Error("an entry without the field says its fabric")
	}
	if err := v.DecodeTLV(absent); err != nil || v.FabricIndex != 0 || len(v.Data) != 2 {
		t.Errorf("without the field: %+v, %v; want FabricIndex 0", v, err)
	}
	for _, index := range []datatype.FabricIndex{1, 254} {
		got, err := spec.DecodeStruct[acldef.AccessControlExtensionStruct](node(func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(254), uint64(index))
		}))
		if err != nil || got.FabricIndex != index {
			t.Errorf("index %d: %+v, %v", index, got, err)
		}
	}
	for _, index := range []uint64{0, 255, 257} {
		_, err := spec.DecodeStruct[acldef.AccessControlExtensionStruct](node(func(enc *tlv.Encoder) {
			enc.PutUint(tlv.ContextTag(254), index)
		}))
		if st := new(spec.FieldError); !errors.As(err, &st) || st.Status != contract.StatusConstraintError {
			t.Errorf("index %d: %v, want CONSTRAINT_ERROR", index, err)
		}
	}
	for name, put := range map[string]func(*tlv.Encoder){
		"signed": func(enc *tlv.Encoder) { enc.PutInt(tlv.ContextTag(254), 1) },
		"string": func(enc *tlv.Encoder) { enc.PutUTF8(tlv.ContextTag(254), "1") },
		"null":   func(enc *tlv.Encoder) { enc.PutNull(tlv.ContextTag(254)) },
	} {
		if _, err := spec.DecodeStruct[acldef.AccessControlExtensionStruct](node(put)); !errors.Is(err, spec.ErrWrongType) {
			t.Errorf("a %s index: %v, want ErrWrongType", name, err)
		}
	}
	event := acldef.AccessControlExtensionChangedEvent{
		AdminNodeId: spec.ValueOf(datatype.NodeID(1)), AdminPasscodeId: spec.NullOf[uint16](),
		LatestValue: spec.NullOf[acldef.AccessControlExtensionStruct](), FabricIndex: 3,
	}
	n := wireNodeOf(t, event)
	if _, err := spec.DecodeStruct[acldef.AccessControlExtensionChangedEvent](n); err != nil {
		t.Fatal(err)
	}
	n.Children = n.Children[:len(n.Children)-1]
	if _, err := spec.DecodeStruct[acldef.AccessControlExtensionChangedEvent](n); err == nil {
		t.Error("an event without its FabricIndex decoded")
	}
}

// wireNodeOf is v's encoding, read back.
func wireNodeOf(t *testing.T, v spec.Encodable) spec.Node {
	t.Helper()
	n, err := spec.ReadElement(tlv.NewDecoder(valueTLV(t, v)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}
