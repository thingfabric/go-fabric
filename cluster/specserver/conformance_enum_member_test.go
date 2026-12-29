// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	pushav "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	zm "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestConformanceNamesAnEnumMemberAsMatterJS holds a field conformance
// that compares an enum sibling with a member name to the member the name
// means, matched as matter.js matches it (the camelized name, so
// "TwoDCARTZone" is the member "TwoDcartZone" and "CMAF" the member
// "Cmaf"). A match by the exact name would leave the name unresolved and
// refuse a correct value.
func TestConformanceNamesAnEnumMemberAsMatterJS(t *testing.T) {
	t.Parallel()
	zones, err := specserver.NewElements(zm.Definition(versiontest.Profile()), specserver.Selection{Features: uint32(zm.FeatureTwoDimensionalCartesianZone)})
	if err != nil {
		t.Fatal(err)
	}
	cartesian := zm.TwoDCartesianZoneStruct{Name: "z", Use: zm.ZoneUseMotion, Vertices: []zm.TwoDCartesianVertexStruct{{X: 0, Y: 0}, {X: 10, Y: 0}, {X: 0, Y: 10}}}
	zone := zm.ZoneInformationStruct{ZoneId: 1, ZoneType: zm.ZoneTypeTwoDcartZone, TwoDCartesianZone: &cartesian}
	if err := zones.CheckConformance(zm.AttrZones, []zm.ZoneInformationStruct{zone}, nil); err != nil {
		t.Errorf("a TwoDCART zone with its TwoDCartesianZone (\"TWODCART & ZoneType == TwoDCARTZone\"): %v, want nil", err)
	}
	zone.TwoDCartesianZone = nil
	if err := zones.CheckConformance(zm.AttrZones, []zm.ZoneInformationStruct{zone}, nil); !errors.Is(err, specserver.ErrConformance) {
		t.Errorf("a TwoDCART zone without its TwoDCartesianZone: %v, want ErrConformance (the field is mandatory)", err)
	}

	rw := spec.Access{RW: spec.RWReadWrite, Read: datatype.PrivilegeView, Write: datatype.PrivilegeOperate}
	probe, err := specserver.NewElements(&spec.Cluster{
		ID: 0xFFF1FC0C, Name: "ContainerProbe", Revision: 1,
		Attributes: []spec.Attribute{{
			ID: 0, Name: "Options", Type: spec.Type{Name: "ContainerOptionsStruct", Kind: spec.KindStruct, Struct: pushav.ContainerOptionsStructDef(versiontest.Profile())},
			Conformance: schema.Conformance{Text: "M", Op: schema.ConfMandatory}, Access: rw,
		}},
	}, specserver.Selection{})
	if err != nil {
		t.Fatal(err)
	}
	cmaf := pushav.ContainerOptionsStruct{ContainerType: pushav.ContainerFormatCmaf, CmafContainerOptions: &pushav.CMAFContainerOptionsStruct{}}
	if err := probe.CheckConformance(0, cmaf, nil); errors.Is(err, specserver.ErrConformance) {
		t.Errorf("CMAF with its CmafContainerOptions (\"ContainerType == CMAF\"): %v, want no conformance refusal", err)
	}
	cmaf.CmafContainerOptions = nil
	if err := probe.CheckConformance(0, cmaf, nil); !errors.Is(err, specserver.ErrConformance) {
		t.Errorf("CMAF without its CmafContainerOptions: %v, want ErrConformance (the field is mandatory)", err)
	}
}
