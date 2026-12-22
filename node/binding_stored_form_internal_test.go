// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"encoding/json"
	"reflect"
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
)

// TestStoredBindingForm (review finding #29): every present field of an
// entry survives the stored form — Node 0, Endpoint 0, Cluster 0 and
// 0xFFFFFFFF through their presence flags — and a list stored before the
// flags existed reads as it did: a zero field, and a Cluster of
// 0xFFFFFFFF, absent.
func TestStoredBindingForm(t *testing.T) {
	t.Parallel()
	for _, e := range []bindingdef.TargetStruct{
		{Node: new(datatype.NodeID(0)), Endpoint: new(datatype.EndpointNumber(0)), Cluster: new(datatype.ClusterID(0)), FabricIndex: 1},
		{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(1)), Cluster: new(datatype.ClusterID(0xFFFFFFFF)), FabricIndex: 2},
		{Group: new(datatype.GroupID(5)), FabricIndex: 3},
	} {
		b, err := json.Marshal(storeBinding(e))
		if err != nil {
			t.Fatal(err)
		}
		var back storedBinding
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if got := back.target(); !reflect.DeepEqual(got, e) {
			t.Errorf("round trip of %s: %+v, want %+v", b, got, e)
		}
	}
	var old []storedBinding
	if err := json.Unmarshal([]byte(`[{"node":3,"endpoint":1,"cluster":4294967295,"fabricIndex":1},{"group":5,"fabricIndex":2}]`), &old); err != nil {
		t.Fatal(err)
	}
	want := []bindingdef.TargetStruct{
		{Node: new(datatype.NodeID(3)), Endpoint: new(datatype.EndpointNumber(1)), FabricIndex: 1},
		{Group: new(datatype.GroupID(5)), FabricIndex: 2},
	}
	for i, e := range old {
		if got := e.target(); !reflect.DeepEqual(got, want[i]) {
			t.Errorf("stored before the flags, entry %d: %+v, want %+v", i, got, want[i])
		}
	}
}
