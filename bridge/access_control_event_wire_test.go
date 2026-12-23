// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"encoding/hex"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// aclEventWireCases are AccessControl's change events with every nullable
// and optional field null, left out and filled. The bytes are what the
// bridge's own encoders wrote for them before the server emitted the
// generated payloads, but for the entry with an AuxiliaryType: they left the
// field out, and the server emits no such entry — a write of one is refused.
var aclEventWireCases = []struct {
	name  string
	event any
	want  string
}{
	{"entry, by a node", acldef.AccessControlEntryChangedEvent{
		AdminNodeId: spec.ValueOf(datatype.NodeID(0x1122334455667788)), AdminPasscodeId: spec.NullOf[uint16](), ChangeType: acldef.ChangeTypeAdded,
		LatestValue: spec.ValueOf(acldef.AccessControlEntryStruct{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{1, 0xFFFFFFFD00010002}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: 1}),
		FabricIndex: 1,
	}, "152701887766554433221134022403013504240105240202360304010702000100fdffffff18340424fe011824fe0118"},
	{"entry, by a passcode, null subjects", acldef.AccessControlEntryChangedEvent{
		AdminNodeId: spec.NullOf[datatype.NodeID](), AdminPasscodeId: spec.ValueOf(uint16(0)), ChangeType: acldef.ChangeTypeRemoved,
		LatestValue: spec.ValueOf(acldef.AccessControlEntryStruct{Privilege: 3, AuthMode: 3, Subjects: spec.NullOf[[]uint64](), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{
			{Cluster: spec.ValueOf(datatype.ClusterID(6)), Endpoint: spec.ValueOf(datatype.EndpointNumber(1)), DeviceType: spec.NullOf[datatype.DeviceTypeID]()},
			{Cluster: spec.NullOf[datatype.ClusterID](), Endpoint: spec.NullOf[datatype.EndpointNumber](), DeviceType: spec.ValueOf(datatype.DeviceTypeID(0x100))},
		}), FabricIndex: 254}),
		FabricIndex: 254,
	}, "15340124020024030235042401032402033403360415240006240101340218153400340125020001181824fefe1824fefe18"},
	{"entry, auxiliary type, empty lists", acldef.AccessControlEntryChangedEvent{
		AdminNodeId: spec.NullOf[datatype.NodeID](), AdminPasscodeId: spec.NullOf[uint16](), ChangeType: acldef.ChangeTypeChanged,
		LatestValue: spec.ValueOf(acldef.AccessControlEntryStruct{Privilege: 3, AuthMode: 3, Subjects: spec.ValueOf([]uint64{}), Targets: spec.ValueOf([]acldef.AccessControlTargetStruct{}), AuxiliaryType: new(acldef.AccessControlAuxiliaryTypeGroupcast), FabricIndex: 2}),
		FabricIndex: 2,
	}, "1534013402240300350424010324020336031836041824050124fe021824fe0218"},
	{"entry, all null", acldef.AccessControlEntryChangedEvent{
		AdminNodeId: spec.NullOf[datatype.NodeID](), AdminPasscodeId: spec.NullOf[uint16](), ChangeType: acldef.ChangeTypeChanged,
		LatestValue: spec.NullOf[acldef.AccessControlEntryStruct](), FabricIndex: 2,
	}, "1534013402240300340424fe0218"},
	{"extension, by a node", acldef.AccessControlExtensionChangedEvent{
		AdminNodeId: spec.ValueOf(datatype.NodeID(1)), AdminPasscodeId: spec.NullOf[uint16](), ChangeType: acldef.ChangeTypeAdded,
		LatestValue: spec.ValueOf(acldef.AccessControlExtensionStruct{Data: []byte{0x17, 0x18}, FabricIndex: 1}), FabricIndex: 1,
	}, "1524010134022403013504300102171824fe011824fe0118"},
	{"extension, by a passcode, all else null", acldef.AccessControlExtensionChangedEvent{
		AdminNodeId: spec.NullOf[datatype.NodeID](), AdminPasscodeId: spec.ValueOf(uint16(0x1234)), ChangeType: acldef.ChangeTypeRemoved,
		LatestValue: spec.NullOf[acldef.AccessControlExtensionStruct](), FabricIndex: 254,
	}, "15340125023412240302340424fefe18"},
}

// TestAccessControlEventsOnTheWire holds the bytes of AccessControl's change
// events. That each goes to its own fabric alone is
// TestFabricSensitiveEventsGoToTheirFabricAlone's.
func TestAccessControlEventsOnTheWire(t *testing.T) {
	t.Parallel()
	for _, c := range aclEventWireCases {
		b, err := callAttributeWriter(im.AttributeValue{Value: c.event}).Bytes()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := hex.EncodeToString(b); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}
