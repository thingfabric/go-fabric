// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/schema"
)

// TestInPeerReadsTheSiblingSet: an "in" constraint admits a value that
// belongs to the sibling attribute's value — a list, or a single value —
// and admits nothing when the sibling is unknown, unresolved or null, or
// the value is not comparable.
func TestInPeerReadsTheSiblingSet(t *testing.T) {
	t.Parallel()

	inst, err := NewElements(testCluster(), Selection{})
	if err != nil {
		t.Fatal(err)
	}
	peers := func(set any, ok bool) Siblings {
		return func(datatype.AttributeID) (any, bool) { return set, ok }
	}
	for _, c := range []struct {
		name  string
		in    string
		v     any
		peers Siblings
		want  bool
	}{
		{"no peers", "Sibling", uint8(1), nil, false},
		{"an unknown sibling", "Nothing", uint8(1), peers([]uint8{1}, true), false},
		{"an unresolved sibling", "Sibling", uint8(1), peers(nil, false), false},
		{"a null sibling", "Sibling", uint8(1), peers(nil, true), false},
		{"a value that is not comparable", "Sibling", []uint8{1}, peers([]uint8{1}, true), false},
		{"a single value that matches", "Sibling", uint8(1), peers(uint8(1), true), true},
		{"a single value that differs", "Sibling", uint8(2), peers(uint8(1), true), false},
		{"a member of a list", "Sibling", uint8(2), peers([]uint8{1, 2}, true), true},
		{"not a member of a list", "Sibling", uint8(3), peers([]uint8{1, 2}, true), false},
	} {
		if got := inst.inPeer(c.in, c.v, c.peers); got != c.want {
			t.Errorf("%s: inPeer = %v, want %v", c.name, got, c.want)
		}
	}
}

// testCluster is a cluster with one mandatory attribute, "Sibling".
func testCluster() *spec.Cluster {
	return &spec.Cluster{
		ID: 0xFFF1_FC01, Name: "CoverageTest", Revision: 1,
		Attributes: []spec.Attribute{{
			ID: 0, Name: "Sibling", Type: spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8},
			Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory},
			Access:      spec.Access{RW: spec.RWRead},
		}},
	}
}
