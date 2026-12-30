// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	accesscontroldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	booleanstatedef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	generaldiagnosticsdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	icdmanagementdef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	scenesmanagementdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	timeformatlocalizationdef "thingfabric.dev/go-fabric/cluster/spec/timeformatlocalization"
	unitlocalizationdef "thingfabric.dev/go-fabric/cluster/spec/unitlocalization"
)

// intentionallyEnabled are the clusters of matter.js's INTENTIONALLY_ENABLED
// table (packages/node/test/behavior/cluster/ClusterBehaviorFeaturesTest.ts:28-38
// at 2fc8945be); node's TestIntentionallyEnabledFeaturesParityMatterJS
// holds each row's features.
var intentionallyEnabled = map[uint32]bool{
	uint32(accesscontroldef.ClusterID): true, uint32(booleanstatedef.ClusterID): true, uint32(generaldiagnosticsdef.ClusterID): true,
	uint32(groupcastdef.ClusterID): true, uint32(groupsdef.ClusterID): true, uint32(icdmanagementdef.ClusterID): true,
	uint32(scenesmanagementdef.ClusterID): true, uint32(timeformatlocalizationdef.ClusterID): true, uint32(unitlocalizationdef.ClusterID): true,
}

// TestBareDevicesServeTheDefaultSelection (the second half of
// ClusterBehaviorFeaturesTest.ts:310-340 at 2fc8945be): every generated type built
// with its defaults serves, on each kit server its type lists, exactly the
// default selection — the type's mandated features, the cluster's "M" ones
// and the features a default server enables of its own — and each cluster with
// such a default server has a row in the table.
func TestBareDevicesServeTheDefaultSelection(t *testing.T) {
	t.Parallel()
	for id := range serverEnabledFeatures {
		if !intentionallyEnabled[uint32(id)] {
			t.Errorf("cluster 0x%04X enables features of its own and is not in INTENTIONALLY_ENABLED", id)
		}
	}
	for _, ty := range Types(versiontest.Profile()) {
		d, err := New(context.Background(), ty, testOptions(ty.Name))
		if err != nil {
			continue // refused bare: TestEveryTypeConstructsAndConforms lists why
		}
		for _, srv := range d.Servers() {
			id := srv.MatterDescribe().ID
			r, ok := ty.Server(id)
			if !ok || r.Definition == nil || d.hosted[id] {
				continue
			}
			v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
			fm, isUint32 := v.(uint32)
			if !ok || !isUint32 {
				t.Errorf("%s: cluster 0x%04X answers FeatureMap %v (%v)", ty.Name, id, v, ok)
				continue
			}
			if want := defaultSelection(&r); fm != want {
				t.Errorf("%s: %s FeatureMap 0x%X, the default selection is 0x%X", ty.Name, r.Name, fm, want)
			}
		}
	}
}
