// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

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
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/surface"
)

// TestIntentionallyEnabledFeaturesParityMatterJS ports the
// INTENTIONALLY_ENABLED table of matter.js
// packages/node/test/behavior/cluster/ClusterBehaviorFeaturesTest.ts:28-38
// at 2fc8945be: the nine default servers that enable features of their own
// enable exactly those (none of the features is mandatory by conformance).
// matter.js's walk holds every published behaviour to the table
// (ClusterBehaviorFeaturesTest.ts:310-340); here the nine rows are read, so a
// server outside the table that enables a feature goes unnoticed.
// Each row is read off the FeatureMap of the server the node and the
// device kit build by default — root, a light's Groups and
// ScenesManagement, a contact sensor's BooleanState, an ICD's
// ICDManagement.
func TestIntentionallyEnabledFeaturesParityMatterJS(t *testing.T) {
	t.Parallel()
	light, err := device.NewDimmableLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("features:light"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	contact, err := device.NewContactSensor(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("features:contact"), Name: "contact"})
	if err != nil {
		t.Fatal(err)
	}
	d := quietSite(t).AddDevice(fabrictest.Topology{
		Bridged: []node.Endpoint{light, contact},
		Configure: func(c *node.Config) {
			c.ICD = &node.ICDConfig{
				IdleModeDuration: 4 * time.Second, MaximumCheckInBackoff: 4 * time.Second,
				ActiveModeDuration: 2000 * time.Millisecond, ActiveModeThreshold: 1000 * time.Millisecond,
				ClientsSupportedPerFabric: 2,
			}
		},
	})
	featureMaps := map[uint32][]uint32{}
	for _, ep := range d.Node().Bridge().Topology().Endpoints {
		if ep == nil {
			continue
		}
		for _, srv := range endpoint.ClusterServers(ep) {
			v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
			fm, isUint32 := v.(uint32)
			if !ok || !isUint32 {
				t.Errorf("endpoint %d cluster 0x%04X answers FeatureMap %v (%v)", ep.ID, srv.MatterDescribe().ID, v, ok)
				continue
			}
			featureMaps[uint32(srv.MatterDescribe().ID)] = append(featureMaps[uint32(srv.MatterDescribe().ID)], fm)
		}
	}
	for _, row := range []struct {
		behavior string
		id       uint32
		enabled  uint32
	}{
		{"AccessControlServer", uint32(accesscontroldef.ClusterID), uint32(accesscontroldef.FeatureExtension)},
		{"BooleanStateServer", uint32(booleanstatedef.ClusterID), uint32(booleanstatedef.FeatureChangeEvent)},
		{"GeneralDiagnosticsServer", uint32(generaldiagnosticsdef.ClusterID), uint32(generaldiagnosticsdef.FeatureDataModelTest)},
		{"GroupcastServer", uint32(groupcastdef.ClusterID), uint32(groupcastdef.FeatureListener | groupcastdef.FeatureSender | groupcastdef.FeaturePerGroup)},
		{"GroupsServer", uint32(groupsdef.ClusterID), uint32(groupsdef.FeatureGroupNames)},
		{"IcdManagementServer", uint32(icdmanagementdef.ClusterID), uint32(icdmanagementdef.FeatureCheckInProtocolSupport)},
		{"ScenesManagementServer", uint32(scenesmanagementdef.ClusterID), uint32(scenesmanagementdef.FeatureSceneNames)},
		{"TimeFormatLocalizationServer", uint32(timeformatlocalizationdef.ClusterID), uint32(timeformatlocalizationdef.FeatureCalendarFormat)},
		{"UnitLocalizationServer", uint32(unitlocalizationdef.ClusterID), uint32(unitlocalizationdef.FeatureTemperatureUnit)},
	} {
		got := featureMaps[row.id]
		if len(got) == 0 {
			t.Errorf("%s: no default server of cluster 0x%04X served", row.behavior, row.id)
			continue
		}
		for _, fm := range got {
			if datatype.ClusterID(row.id) == accesscontroldef.ClusterID {
				// The node registers an auxiliary entry provider (the
				// groupcast state, node.go AttachAuxiliaryACL), which turns
				// Auxiliary on (cluster/core access_control_auxiliary.go
				// featureMap): a runtime registration, not the default
				// selection the table states.
				fm &^= uint32(accesscontroldef.FeatureAuxiliary)
			}
			if fm != row.enabled {
				t.Errorf("%s: FeatureMap %s, matter.js enables %s", row.behavior, featureHex(fm), featureHex(row.enabled))
			}
		}
	}
}

func featureHex(v uint32) string { return fmt.Sprintf("0x%X", v) }
