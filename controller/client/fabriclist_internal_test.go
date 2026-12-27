// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/tlv"
)

// TestReportedEntriesSayTheirFabric: a reported entry of a fabric-scoped list
// that leaves out its FabricIndex is refused, so a read-modify-write does not
// hand on, or write back, an entry of an unknown fabric.
func TestReportedEntriesSayTheirFabric(t *testing.T) {
	t.Parallel()
	list := func(second func(*tlv.Encoder)) spec.Node {
		enc := tlv.NewEncoder()
		enc.StartArray(tlv.AnonymousTag())
		for _, put := range []func(*tlv.Encoder){func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(254), 1) }, second} {
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutUint(tlv.ContextTag(3), 1)
			put(enc)
			_ = enc.EndContainer()
		}
		_ = enc.EndContainer()
		raw, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(raw))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got, err := reportedEntries[bindingdef.TargetStruct](list(func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(254), 2) })); err != nil || len(got) != 2 || got[1].FabricIndex != 2 {
		t.Errorf("entries of fabrics 1 and 2: %+v, %v", got, err)
	}
	if got, err := reportedEntries[bindingdef.TargetStruct](list(func(*tlv.Encoder) {})); err == nil {
		t.Errorf("an entry without its FabricIndex: %+v, want an error", got)
	}
	// The decoder takes any index of a reported entry; the list does not.
	for _, index := range []uint64{0, 255} {
		n := spec.Received(list(func(enc *tlv.Encoder) { enc.PutUint(tlv.ContextTag(254), index) }), spec.InReport)
		if got, err := reportedEntries[bindingdef.TargetStruct](n); err == nil {
			t.Errorf("an entry of fabric index %d: %+v, want an error", index, got)
		}
	}
}
