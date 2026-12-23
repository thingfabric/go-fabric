// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAuxiliaryAccessUpdatedOnTheWire holds the bytes of an
// AuxiliaryAccessUpdated event in a report, its null AdminNodeId included.
func TestAuxiliaryAccessUpdatedOnTheWire(t *testing.T) {
	t.Parallel()
	small, large := datatype.NodeID(0x1B669), datatype.NodeID(0x1122334455667788)
	for name, tc := range map[string]struct {
		event any
		want  string
	}{
		"no node":      {acldef.AuxiliaryAccessUpdatedEvent{AdminNodeId: spec.NullOf[datatype.NodeID](), FabricIndex: 2}, "153400" + "24fe02" + "18"},
		"a node":       {acldef.AuxiliaryAccessUpdatedEvent{AdminNodeId: spec.ValueOf(small), FabricIndex: 1}, "152600" + "69b60100" + "24fe01" + "18"},
		"a large node": {acldef.AuxiliaryAccessUpdatedEvent{AdminNodeId: spec.ValueOf(large), FabricIndex: 254}, "152700" + "8877665544332211" + "24fefe" + "18"},
	} {
		if got := encodeValue(t, tc.event); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}
