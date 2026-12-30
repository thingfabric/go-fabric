// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package im

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestFabricScopedEventParityMatterJS: a record of a fabric whose event is not
// fabric-sensitive — one of a host's own cluster, the model has none — goes to
// every fabric, but on a fabric-filtered read to its own alone. One that states
// fabric 0 is another's to every reader that has a fabric; only one that states
// none goes to every reader. Mirrors matter.js
// packages/protocol/src/action/server/EventReadResponse.ts:353-364 at 2fc8945be
// (isFabricScoped).
func TestFabricScopedEventParityMatterJS(t *testing.T) {
	t.Parallel()
	const own, other = datatype.FabricIndex(2), datatype.FabricIndex(3)
	record := func(number uint64, fabric datatype.FabricIndex, states bool) EventReport {
		return EventReport{
			Path:   ConcreteEventPath{Endpoint: 1, Cluster: 0xFFF1FC77, Event: 1, HasEndpoint: true, HasCluster: true, HasEvent: true},
			Number: datatype.EventNumber(number), Fabric: fabric, HasFabric: states,
		}
	}
	in := []EventReport{record(1, own, true), record(2, other, true), record(3, datatype.NoFabric, false), record(4, datatype.NoFabric, true)}
	for name, tc := range map[string]struct {
		subject contract.Subject
		want    []datatype.EventNumber
	}{
		"filtered":                         {contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: own, FabricFiltered: true}, []datatype.EventNumber{1, 3}},
		"not filtered":                     {contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: own}, []datatype.EventNumber{1, 2, 3, 4}},
		"filtered, PASE without a fabric":  {contract.Subject{AuthMode: datatype.AuthModePASE, FabricFiltered: true}, []datatype.EventNumber{3, 4}},
		"filtered, PASE on another fabric": {contract.Subject{AuthMode: datatype.AuthModePASE, Fabric: other, FabricFiltered: true}, []datatype.EventNumber{2, 3}},
	} {
		got := AuthorizeEventReports(context.Background(), EventReadAuthorizer{Version: versiontest.Profile(), Checker: everyFabricACL{}, Subject: tc.subject}, in)
		ok := len(got) == len(tc.want)
		for i := range min(len(got), len(tc.want)) {
			ok = ok && got[i].Number == tc.want[i]
		}
		if !ok {
			t.Errorf("%s: %+v, want the records %v", name, got, tc.want)
		}
	}
}

// everyFabricACL grants every fabric everything.
type everyFabricACL struct{}

func (everyFabricACL) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}
