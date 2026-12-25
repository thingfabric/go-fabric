// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core_test

import (
	"context"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestCoreServersDoNotServeEventList pins EventList (0xFFFA) out of the three
// core servers OperationalCredentials, GroupKeyManagement and Groups.
//
// matter.js marks EventList deprecated (packages/model/src/standard/
// elements/event-list.element.ts, conformance "D"), and the dispatcher omits
// it from every synthesised AttributeList and every wildcard expansion
// (endpoint/dispatcher.go, synthesizeGlobalRead / attributesFor). A server
// that named it in its AttributeList would promise an attribute a wildcard
// read does not return; the chip-tool data-model sweep (internal/chiptool,
// testDataModelSweep) holds every AttributeList against such a read.
func TestCoreServersDoNotServeEventList(t *testing.T) {
	t.Parallel()
	servers := map[string]contract.ClusterServer{
		"OperationalCredentials": newOpcreds(t),
		"GroupKeyManagement":     newGKM(t),
		"Groups":                 newGroupsFixture(t, 0).ep3,
	}
	for name, srv := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrEventList); ok {
				t.Errorf("MatterRead(EventList) = %v, true; want unsupported", v)
			}
			list, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrAttributeList)
			if !ok {
				t.Fatal("AttributeList not served")
			}
			if ids, _ := list.([]datatype.AttributeID); slices.Contains(ids, spec.AttrEventList) {
				t.Errorf("AttributeList %v names EventList", ids)
			}
			if slices.Contains(srv.MatterDescribe().Attributes, spec.AttrEventList) {
				t.Errorf("the description's Attributes %v name EventList", srv.MatterDescribe().Attributes)
			}
		})
	}
}
