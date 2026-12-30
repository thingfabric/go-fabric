// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

// A port of matter.js packages/node/test/behaviors/commodity-tariff/CommodityTariffServerTest.ts
// at 2fc8945be.
//
// matter.js's CommodityTariffServer is the generated behavior
// (CommodityTariffServer.ts:17) on a MockServerNode whose every attribute
// starts null (NullState, CommodityTariffServerTest.ts:11-29); the cases
// write state with setStateOf and read it back, which exercises the managed
// state's struct defaults (matter.js #4386: a struct write fills in only a
// default the cluster supports). The Go server's write is UpdateTariff,
// chip's tariff update (BD-chip-Commodity-ServerChoices): it carries a whole
// tariff — TariffInfo, DayEntries, TariffComponents and TariffPeriods are
// required (ErrTariffMissing) — so the day entry the case writes arrives in
// the smallest tariff chip accepts, and the read is MatterRead of DayEntries.
// The two cases where chip's update validation refuses what matter.js's state
// fills in are missing (the register names why).
package energy_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// smallestTariff is the least tariff the Pricing server accepts around
// entries: one component with a price, one period over every entry, one
// individual day.
func smallestTariff(entries ...ct.DayEntryStruct) energy.Tariff {
	ids := make([]uint32, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.DayEntryId)
	}
	price := int64(10)
	return energy.Tariff{
		TariffInfo: &ct.TariffInformationStruct{
			TariffLabel: spec.ValueOf("Tariff"), ProviderName: spec.ValueOf("Provider"),
			Currency: ptrTo(spec.NullOf[ct.Currency]()), BlockMode: spec.ValueOf(ct.BlockModeNoBlock),
		},
		DayEntries: entries,
		TariffComponents: []ct.TariffComponentStruct{{
			TariffComponentId: 1, Threshold: spec.NullOf[int64](),
			Price: ptrTo(spec.ValueOf(ct.TariffPriceStruct{PriceType: ct.TariffPriceTypeStandard, Price: &price})),
		}},
		TariffPeriods:  []ct.TariffPeriodStruct{{Label: spec.ValueOf("Period"), DayEntryIds: ids, TariffComponentIds: []uint32{1}}},
		IndividualDays: []ct.DayStruct{{Date: 1, DayType: ct.DayTypeStandard, DayEntryIds: ids}},
	}
}

// TestCommodityTariffServerParityMatterJS ports the describe
// "CommodityTariffServer" (CommodityTariffServerTest.ts:35-87).
func TestCommodityTariffServerParityMatterJS(t *testing.T) {
	t.Parallel()

	// CommodityTariffServerTest.ts:36-48.
	t.Run("stores a day entry that omits the randomization fields", func(t *testing.T) {
		t.Parallel()
		srv, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{Version: versiontest.Profile(), Features: ct.FeaturePricing})
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.UpdateTariff(context.Background(), smallestTariff(ct.DayEntryStruct{DayEntryId: 1, StartTime: 0})); err != nil {
			t.Fatalf("the update: %v", err)
		}
		entries, ok := read(t, srv, ct.AttrDayEntries).(spec.List[ct.DayEntryStruct])
		if !ok || len(entries) != 1 {
			t.Fatalf("DayEntries %#v", read(t, srv, ct.AttrDayEntries))
		}
		if entries[0].DayEntryId != 1 {
			t.Errorf("DayEntryID %d, want 1", entries[0].DayEntryId)
		}
		if entries[0].RandomizationType != nil {
			t.Errorf("RandomizationType %v, want absent", *entries[0].RandomizationType)
		}
	})
}
