// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package energy_test

import (
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
)

// TestParityMatterJS_CommodityServers builds every feature selection of
// the four energy-market clusters and holds each server against the
// matter.js conformance (spectest.CheckServer): FeatureMap,
// ClusterRevision, the attribute, command and event lists, the privileges
// and the read-only writes. matter.js's servers are the generated
// behaviors (CommodityPriceServer.ts:14, ElectricalGridConditionsServer.ts:14,
// CommodityMeteringServer.ts:14, CommodityTariffServer.ts:17).
func TestParityMatterJS_CommodityServers(t *testing.T) {
	t.Parallel()
	for features := range cp.Feature(1 << 1) {
		for _, optional := range []bool{false, true} {
			srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile(), Features: features, DetailedPrice: optional, DetailedForecast: optional})
			if err != nil {
				t.Fatalf("CommodityPrice 0x%X: %v", features, err)
			}
			spectest.CheckServer(t, srv, cp.Definition(versiontest.Profile()), uint32(features))
			accepted := srv.MatterDescribe().AcceptedCommands
			if got, want := len(accepted), map[bool]int{false: 0, true: 1 + int(features)}[optional]; got != want {
				t.Errorf("CommodityPrice 0x%X optional=%v accepts %v", features, optional, accepted)
			}
		}
	}
	for features := range egc.Feature(1 << 1) {
		srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile(), Features: features})
		if err != nil {
			t.Fatalf("ElectricalGridConditions 0x%X: %v", features, err)
		}
		spectest.CheckServer(t, srv, egc.Definition(versiontest.Profile()), uint32(features))
	}
	meter, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, meter, commtr.Definition(versiontest.Profile()), 0)
	built := 0
	for features := range ct.Feature(1 << 6) {
		srv, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{Version: versiontest.Profile(), Features: features})
		if ferr := spec.CheckFeatures(ct.Definition(versiontest.Profile()), uint32(features)); ferr != nil {
			if err == nil {
				t.Errorf("CommodityTariff 0x%02X built, the definition refuses it: %v", features, ferr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("CommodityTariff 0x%02X: %v", features, err)
		}
		spectest.CheckServer(t, srv, ct.Definition(versiontest.Profile()), uint32(features))
		built++
	}
	if built == 0 {
		t.Fatal("no CommodityTariff selection built")
	}
	// The device types that carry them (schema/devicetypes.go: 0x0513
	// ElectricalEnergyTariff, 0x0514 ElectricalMeter).
	for _, c := range []struct {
		deviceType datatype.DeviceTypeID
		cluster    datatype.ClusterID
	}{
		{0x0513, cp.ClusterID},
		{0x0513, egc.ClusterID},
		{0x0513, ct.ClusterID},
		{0x0514, commtr.ClusterID},
		{0x0514, cp.ClusterID},
	} {
		if allowed, known := schema.DeviceTypeAllowsServerCluster(c.deviceType, c.cluster); !allowed || !known {
			t.Errorf("device type 0x%04X does not offer cluster 0x%04X", c.deviceType, c.cluster)
		}
	}
}
