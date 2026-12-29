// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"testing"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestBindingEntryAppendedOverTheWireIsApplied: a Binding entry a
// controller appends to the list (a chunked list write: REPLACE with the
// empty list, then one ADD per entry) reaches the dispatcher in the Binding
// server's own entry type, in which a zero Node, Group, Endpoint or Cluster
// stands for a field the entry lacks. The check of the written value
// against the definition reads the entry in its definition form
// ([bindingdef.TargetStruct.DefinitionForm]): a node entry is not refused
// for a Group "0", a group entry not for an Endpoint it does not carry.
// TC-BIND-2.1 steps 5 and 9 and TC-BIND-2.3 step 10 of the Go certification
// cases write exactly these.
func TestBindingEntryAppendedOverTheWireIsApplied(t *testing.T) {
	t.Parallel()
	srv := sourcedBinding()
	eps := []*Endpoint{{Version: versiontest.Profile(), ID: 0}, {Version: versiontest.Profile(), ID: 1, Aggregator: true, DeviceType: 0x000E}, {Version: versiontest.Profile(), ID: 2, Source: gateSource{srvs: []contract.ClusterServer{srv}}}}
	d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: eps, VendorID: 0xFFF1, ProductID: 0x8000})
	d.SetACLLister(fakeACLLister{entries: []contract.ACLEntry{caseEntry(1, datatype.PrivilegeAdminister, nil)}})
	list := concreteAttrPath(2, bindingdef.ClusterID, bindingdef.AttrBinding)
	item := list
	item.ListAppend = true

	// One interaction, as a controller chunks a list write: the REPLACE
	// with the empty list, then the ADDs.
	write := func(what string, entries ...bindingdef.TargetStruct) []contract.Status {
		t.Helper()
		writes := make([]im.AttributeWrite, 0, 1+len(entries))
		writes = append(writes, writeOf(list, []bindingdef.TargetStruct{}))
		for _, e := range entries {
			writes = append(writes, writeOf(item, []bindingdef.TargetStruct{e}))
		}
		resp := im.HandleWrite(caseCtx(false), d, contract.SubjectOf(caseCtx(false)), im.WriteRequest{Writes: writes}).Response
		if len(resp.Responses) != len(writes) {
			t.Fatalf("%s: %d responses to %d writes", what, len(resp.Responses), len(writes))
		}
		out := make([]contract.Status, 0, len(writes))
		for _, r := range resp.Responses {
			out = append(out, r.Status.Status)
		}
		return out
	}
	// What the definition refuses is still refused: a group entry that
	// names an endpoint (Group's conformance is "!Endpoint").
	if st := write("a group with an endpoint", bindingdef.TargetStruct{Group: new(datatype.GroupID(7)), Endpoint: new(datatype.EndpointNumber(2))}); st[0] != contract.StatusSuccess || st[1] == contract.StatusSuccess {
		t.Errorf("a group entry that names an endpoint: statuses %v, want the REPLACE applied and the ADD refused", st)
	}
	if n := len(srv.Entries()); n != 0 {
		t.Errorf("the refused entry is in the list: %d entries", n)
	}
	appended := []bindingdef.TargetStruct{
		{Node: new(datatype.NodeID(12498508630697887223)), Endpoint: new(datatype.EndpointNumber(2)), Cluster: new(datatype.ClusterID(6))}, // a node, an endpoint and a cluster
		{Node: new(datatype.NodeID(0x1122334455667788)), Endpoint: new(datatype.EndpointNumber(0))},                                        // a node and endpoint 0
		{Group: new(datatype.GroupID(7))}, // a group
	}
	for i, st := range write("three entries", appended...) {
		if st != contract.StatusSuccess {
			t.Errorf("write %d of the chunked list (0 is the REPLACE): status %v, want Success", i, st)
		}
	}
	if got := srv.Entries(); len(got) != len(appended) {
		t.Fatalf("the server holds %d entries after %d appends: %+v", len(got), len(appended), got)
	}
}
