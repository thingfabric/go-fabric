// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package client

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// TestRestoredImageIsWhatTheNodeReported: a value past the bounds of its field
// decodes from the image also after a restart that reads it from the store.
func TestRestoredImageIsWhatTheNodeReported(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	n, _, _ := testNode(t, st)
	e := tlv.NewEncoder()
	spec.List[networkcommissioning.NetworkInfoStruct]{{Connected: true}}.EncodeTLV(e, tlv.AnonymousTag())
	raw, err := e.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	networks, err := decodeReported(raw)
	if err != nil {
		t.Fatal(err)
	}
	b := &report{}
	b.endpoint(0, []uint64{dtRootNode}, []uint32{uint32(descriptor.ClusterID), uint32(networkcommissioning.ClusterID)})
	b.cluster(0, networkcommissioning.ClusterID, uint64(networkcommissioning.FeatureEthernetNetworkInterface), map[datatype.AttributeID]spec.Node{networkcommissioning.AttrNetworks: networks})
	n.apply(wildcard, &b.r, true)
	decoded := func(when string, n *Node) {
		t.Helper()
		v, err := n.Endpoint(0).Cluster(networkcommissioning.ClusterID).Decoded(networkcommissioning.AttrNetworks)
		if l, _ := v.(spec.List[networkcommissioning.NetworkInfoStruct]); err != nil || len(l) != 1 || !l[0].Connected {
			t.Errorf("%s: %+v, %v; want the network without an id", when, v, err)
		}
	}
	decoded("as reported", n)
	if err := n.persist.writes.drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	again, _, _ := loadedNode(t, st)
	decoded("after a restart", again)
	if _, err := decodeReported([]byte{0x15}); err == nil {
		t.Error("a cut value was read")
	}
}

// TestLeaveOfNoFabric: a Leave event reaches its observers with the index the
// device gave, while an index no fabric has names none to the registry.
func TestLeaveOfNoFabric(t *testing.T) {
	t.Parallel()
	for index, ok := range map[datatype.FabricIndex]bool{0: false, 1: true, 254: true, 255: false} {
		ev := basicinformation.LeaveEvent{FabricIndex: index}
		if _, got := leaveFabricIndex(ev); got != ok {
			t.Errorf("index %d: %t, want %t", index, got, ok)
		}
		if _, got := leaveFabricIndex(&ev); got != ok {
			t.Errorf("index %d by its pointer: %t, want %t", index, got, ok)
		}
	}
	if _, got := leaveFabricIndex((*basicinformation.LeaveEvent)(nil)); got {
		t.Error("no event names a fabric")
	}

	n, _, _ := testNode(t, &MemoryStore{})
	var heard any
	defer n.OnEvent(func(_ context.Context, e RecordedEvent) { heard = e.Decoded })()
	leave := spec.Received(spec.Node{
		El:       tlv.Element{Type: tlv.TypeStructure, IsContainer: true},
		Children: []spec.Node{{El: tlv.Element{Type: tlv.TypeUnsignedInt1, Tag: tlv.ContextTag(0), Uint: 255}}},
	}, spec.InReport)
	n.deliverEvent(t.Context(), &interaction.EventData{
		Path:     im.ConcreteEventPath{Cluster: basicinformation.ClusterID, Event: basicinformation.EventLeave, HasEndpoint: true, HasCluster: true, HasEvent: true},
		HasValue: true, Value: leave,
	}, true)
	if ev, ok := heard.(basicinformation.LeaveEvent); !ok || ev.FabricIndex != 255 {
		t.Errorf("observed %#v, want the event as sent", heard)
	}
}
