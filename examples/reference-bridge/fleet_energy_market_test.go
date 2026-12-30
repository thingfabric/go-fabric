// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
)

// TestEnergyMarketWireShapes fires the triggers TC-SETRF-2.2 (step 3) and
// TC-COMMTR-3.1 send through the daemon's whole TestEventTrigger dispatch
// and reads the mounted servers as the bridge does: every attribute is
// null, a scalar or a spec.Encodable, the forms the bridge writes
// (bridge/reply.go defaultAttributeValueWriter), and the lists the cases
// iterate carry the trigger's entries (TC_SETRF_2_2.py step 4,
// TC_SETRF_3_1.py step 27, TC_COMMTR_3_1.py's MeteredQuantity report).
func TestEnergyMarketWireShapes(t *testing.T) {
	f, br := startFleetBridge(t)
	tariff := mountedEndpoint(t, br, "demo:tariff:1")
	meter := mountedEndpoint(t, br, "demo:electricalmeter:1")
	for _, trigger := range []uint64{
		triggerTariffDataUpdated | uint64(tariff.ID)<<32, triggerPriceForecastUpdate, triggerGridForecastConditions,
		triggerMeteringAttributesUpdate | uint64(meter.ID)<<32,
	} {
		if err := f.testEventTrigger(context.Background(), trigger); err != nil {
			t.Fatalf("trigger 0x%016X: %v", trigger, err)
		}
	}
	for _, ep := range []*endpoint.Endpoint{tariff, meter} {
		for _, srv := range endpoint.ClusterServers(ep) {
			switch srv.MatterDescribe().ID {
			case cp.ClusterID, egc.ClusterID, ct.ClusterID, commtr.ClusterID:
			default:
				continue
			}
			for _, id := range srv.MatterDescribe().Attributes {
				if id >= 0xFFF8 {
					continue // the globals, written by the bridge itself
				}
				v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), id)
				switch v.(type) {
				case nil, bool, uint8, uint16, uint32, uint64, int8, int16, int32, int64, string, spec.Encodable:
				default:
					t.Errorf("endpoint %d cluster 0x%04X attribute 0x%04X reads as %T, no scalar and no spec.Encodable", ep.ID, srv.MatterDescribe().ID, id, v)
				}
			}
		}
	}
	for _, c := range []struct {
		ep      *endpoint.Endpoint
		cluster datatype.ClusterID
		attr    datatype.AttributeID
	}{
		{tariff, ct.ClusterID, ct.AttrTariffComponents},
		{tariff, ct.ClusterID, ct.AttrIndividualDays},
		{tariff, ct.ClusterID, ct.AttrDayEntries},
		{tariff, cp.ClusterID, cp.AttrPriceForecast},
		{tariff, egc.ClusterID, egc.AttrForecastConditions},
		{meter, commtr.ClusterID, commtr.AttrMeteredQuantity},
	} {
		v := readMounted(t, c.ep, c.cluster, c.attr)
		if l := reflect.ValueOf(v); v == nil || l.Kind() != reflect.Slice || l.Len() == 0 {
			t.Errorf("cluster 0x%04X attribute 0x%04X = %#v after the trigger", c.cluster, c.attr, v)
		}
	}
}

// TestEnergyMarketDevices: the ElectricalEnergyTariff (0x0513) serves
// CommodityPrice (FORE), ElectricalGridConditions (FORE) and
// CommodityTariff (all six features, FeatureMap 63 as the app's
// featureMap, energy-gateway-app.matter:2247); the ElectricalMeter (0x0514)
// ElectricalPowerMeasurement, ElectricalEnergyMeasurement and
// CommodityMetering, with an ElectricalSensor part. The device-type
// validator finds one thing on the two: the ElectricalEnergyTariff's
// Descriptor lacks TAGLIST (electrical-energy-tariff.element.ts:21), which
// the endpoint does not enable
// (BD-Matter-ElectricalEnergyTariffWithoutTagList); anything else fails.
func TestEnergyMarketDevices(t *testing.T) {
	for id, want := range map[uint16]string{deviceTypeElectricalEnergyTariff: "ElectricalEnergyTariff", deviceTypeElectricalMeter: "ElectricalMeter"} {
		if name, _ := versiontest.Profile().DeviceTypeName(datatype.DeviceTypeID(id)); name != want {
			t.Errorf("device type 0x%04X is %q in the snapshot, want %q", id, name, want)
		}
	}
	_, br := startFleetBridge(t)
	tariff := mountedEndpoint(t, br, "demo:tariff:1")
	if tariff.DeviceType != datatype.DeviceTypeID(deviceTypeElectricalEnergyTariff) {
		t.Fatalf("tariff endpoint %+v", tariff)
	}
	for cl, want := range map[uint32]uint32{uint32(cp.ClusterID): 1, uint32(egc.ClusterID): 1, uint32(ct.ClusterID): 63} {
		if fm := readMounted(t, tariff, datatype.ClusterID(cl), spec.AttrFeatureMap); fm != want {
			t.Errorf("cluster 0x%04X FeatureMap = %v, want %d", cl, fm, want)
		}
	}
	if v := readMounted(t, tariff, cp.ClusterID, cp.AttrCurrency); v != (cp.Currency{Currency: 826, DecimalPoints: 5}) {
		t.Errorf("Currency %v", v)
	}
	if v := readMounted(t, tariff, egc.ClusterID, egc.AttrLocalGenerationAvailable); v != true {
		t.Errorf("LocalGenerationAvailable %v", v)
	}
	meter := mountedEndpoint(t, br, "demo:electricalmeter:1")
	if meter.DeviceType != datatype.DeviceTypeID(deviceTypeElectricalMeter) {
		t.Fatalf("meter endpoint %+v", meter)
	}
	readMounted(t, meter, commtr.ClusterID, commtr.AttrMeteredQuantity)
	for _, cl := range []uint32{0x0090, 0x0091} {
		readMounted(t, meter, datatype.ClusterID(cl), spec.AttrFeatureMap)
	}
	if len(meter.PartIDs) != 1 || br.Topology().FindByID(meter.PartIDs[0]).DeviceType != datatype.DeviceTypeID(deviceTypeElectricalSensor) {
		t.Errorf("meter parts %v", meter.PartIDs)
	}
	for _, v := range endpoint.ValidateDeviceTypes(br.Topology()) {
		if v.Endpoint != tariff.ID && v.Endpoint != meter.ID && (len(meter.PartIDs) == 0 || v.Endpoint != meter.PartIDs[0]) {
			continue
		}
		if v.Endpoint == tariff.ID && strings.Contains(v.String(), "Descriptor.TAGLIST") {
			t.Logf("device type finding (BD-Matter-ElectricalEnergyTariffWithoutTagList): %s", v)
			continue
		}
		t.Errorf("device type violation: %s", v)
	}
}

func fireMarket(t *testing.T, f *fleet, trigger uint64) {
	t.Helper()
	if !f.energyMarketTestEventTrigger(t.Context(), trigger) {
		t.Fatalf("trigger 0x%016X not handled", trigger)
	}
}

// marketFleet is a fleet of the two energy-market devices, built. The
// tariff server is handed a Matter time as a node hands it as the device
// joins its topology (node/matter_time.go attachMatterTime) — the host
// clock's here, standing in for the root's UTC — so the triggers run as
// they do in the daemon (issue 491).
func marketFleet(t *testing.T) *fleet {
	t.Helper()
	f := &fleet{energyTariff: newDemoEnergyTariff("test tariff"), electricalMeter: newDemoElectricalMeter("test meter")}
	dev, err := f.energyTariff.device(t.Context(), bridged(at16, "tariff", f.energyTariff.name))
	if err != nil {
		t.Fatal(err)
	}
	p, ok := dev.Server(ct.ClusterID).(interface{ AttachMatterTime(clock.MatterTime) })
	if !ok {
		t.Fatal("the tariff server takes no Matter time")
	}
	p.AttachMatterTime(clock.MatterTimeOf(nil))
	if _, err := f.electricalMeter.device(t.Context(), bridged(at16, "electricalmeter", f.electricalMeter.name)); err != nil {
		t.Fatal(err)
	}
	return f
}

// TestTariffTriggers replays TC_SETRF_2_2.py and TC_SETRF_2_3.py's
// trigger sequence (connectedhomeip at 043d5633) on both presets:
// attributes value set, GetTariffComponent and GetDayEntry, the 4-hour
// and the 24-hour time shift, clear.
func TestTariffTriggers(t *testing.T) { //nolint:funlen // two runs of one sequence
	f := marketFleet(t)
	srv := f.energyTariff.tariff.Underlying()
	read := func(attr datatype.AttributeID) any {
		v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
		return v
	}
	for run := range 2 {
		fireMarket(t, f, triggerTariffDataUpdated)
		info, ok := read(ct.AttrTariffInfo).(ct.TariffInformationStruct)
		if !ok {
			t.Fatalf("run %d: no TariffInfo", run)
		}
		if want := []string{"Full Tariff One", "Full Tariff Two"}[run]; info.TariffLabel.Value != want {
			t.Errorf("run %d: tariff %q, want %q", run, info.TariffLabel.Value, want)
		}
		components := read(ct.AttrTariffComponents).(spec.List[ct.TariffComponentStruct])
		resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetTariffComponent, ct.GetTariffComponentRequest{TariffComponentId: components[0].TariffComponentId})
		if err != nil || resp.(ct.GetTariffComponentResponse).Label.Null {
			t.Errorf("run %d: GetTariffComponent %v %v", run, resp, err)
		}
		entries := read(ct.AttrDayEntries).(spec.List[ct.DayEntryStruct])
		if _, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetDayEntry, ct.GetDayEntryRequest{DayEntryId: entries[0].DayEntryId}); err != nil {
			t.Errorf("run %d: GetDayEntry %v", run, err)
		}
		// The current day is the preset's, the declared test clock's — not
		// the node's (issue 491).
		currentDay, nextDay := read(ct.AttrCurrentDay), read(ct.AttrNextDay)
		presetDay := uint32(time.Unix(tariffPresets[run].testTimestamp, 0).Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) / time.Second) // Matter epoch-s
		if day, ok := currentDay.(ct.DayStruct); !ok || day.Date != presetDay {
			t.Errorf("run %d: CurrentDay %v, want the preset's day %d", run, currentDay, presetDay)
		}
		if date, ok := read(ct.AttrCurrentDayEntryDate).(uint32); !ok || date/86400 != presetDay/86400 {
			t.Errorf("run %d: CurrentDayEntryDate %v, not on the preset's day %d", run, read(ct.AttrCurrentDayEntryDate), presetDay)
		}
		// TC_SETRF_2_3.py steps 12-16: the day entry moves on, the day stays.
		nextDate := read(ct.AttrNextDayEntryDate)
		if currentDay == nil || nextDate == nil {
			t.Fatalf("run %d: CurrentDay %v NextDayEntryDate %v", run, currentDay, nextDate)
		}
		fireMarket(t, f, triggerTariffTimeShift4h)
		if read(ct.AttrCurrentDayEntryDate) != nextDate || read(ct.AttrNextDayEntryDate) == nextDate {
			t.Errorf("run %d: the 4-hour shift: current %v next %v, was next %v", run, read(ct.AttrCurrentDayEntryDate), read(ct.AttrNextDayEntryDate), nextDate)
		}
		if !reflect.DeepEqual(read(ct.AttrCurrentDay), currentDay) || !reflect.DeepEqual(read(ct.AttrNextDay), nextDay) {
			t.Errorf("run %d: the days moved on a 4-hour shift", run)
		}
		// Steps 17-21: the day moves on.
		fireMarket(t, f, triggerTariffTimeShift24h)
		if !reflect.DeepEqual(read(ct.AttrCurrentDay), nextDay) || reflect.DeepEqual(read(ct.AttrNextDay), nextDay) {
			t.Errorf("run %d: the 24-hour shift: current %v next %v, was next %v", run, read(ct.AttrCurrentDay), read(ct.AttrNextDay), nextDay)
		}
		if read(ct.AttrCurrentDayEntryDate) == read(ct.AttrNextDayEntryDate) {
			t.Errorf("run %d: CurrentDayEntryDate equals NextDayEntryDate after the day shift", run)
		}
		fireMarket(t, f, triggerTariffDataClear)
		if read(ct.AttrTariffInfo) != nil || read(ct.AttrCurrentDay) != nil {
			t.Errorf("run %d: the clear left a tariff", run)
		}
		fireMarket(t, f, triggerTariffTimeShiftDisable)
	}
	// A time shift with the test clock off enables it at the real time.
	fireMarket(t, f, triggerTariffTimeShift4h)
	if !f.energyTariff.clock.enabled {
		t.Error("the 4-hour shift left the test clock off")
	}
	if err := srv.(*energy.CommodityTariffServer).SyncTime(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestMeteringTriggers replays the triggers of TC_COMMTR_3_1.py, the update
// (step 8) and the clear (step 13): after the first AttributesValueUpdate
// every attribute differs from its starting null; Clear nulls them all. A
// second update before the clear and one after it, which the case does not
// send, change them again.
func TestMeteringTriggers(t *testing.T) {
	f := marketFleet(t)
	s := f.electricalMeter.metering
	quantities := func(st commtr.State) []commtr.MeteredQuantityStruct {
		if st.MeteredQuantity == nil {
			return nil
		}
		return *st.MeteredQuantity
	}
	fireMarket(t, f, triggerMeteringAttributesUpdate)
	st := s.Get(t.Context())
	if st.MaximumMeteredQuantities == nil || *st.MaximumMeteredQuantities != 2 || len(quantities(st)) != 2 ||
		st.MeteredQuantityTimestamp == nil || st.TariffUnit == nil || *st.TariffUnit != commtr.TariffUnitKVAh {
		t.Fatalf("first update: %+v", st)
	}
	fireMarket(t, f, triggerMeteringAttributesUpdate)
	st = s.Get(t.Context())
	if *st.TariffUnit != commtr.TariffUnitKWh || len(quantities(st)) != 3 || !reflect.DeepEqual(quantities(st)[2].TariffComponentIds, []uint32{2031, 2032}) {
		t.Errorf("second update: %+v", st)
	}
	fireMarket(t, f, triggerMeteringAttributesClear)
	if st = s.Get(t.Context()); st.MaximumMeteredQuantities != nil || st.MeteredQuantity != nil || st.MeteredQuantityTimestamp != nil || st.TariffUnit != nil {
		t.Errorf("the clear left a value: %+v", st)
	}
	fireMarket(t, f, triggerMeteringAttributesUpdate)
	if st = s.Get(t.Context()); st.TariffUnit == nil || *st.TariffUnit != commtr.TariffUnitKVAh {
		t.Errorf("update after the clear: unit %v", st.TariffUnit)
	}
	if f.energyMarketTestEventTrigger(t.Context(), 0x0b07_0000_0000_0009) {
		t.Error("an unknown metering trigger was handled")
	}
}

// TestPriceAndGridTriggers fires the CommodityPrice and
// ElectricalGridConditions triggers.
func TestPriceAndGridTriggers(t *testing.T) {
	f := marketFleet(t)
	d := f.energyTariff
	fireMarket(t, f, triggerPriceUpdate)
	// The attribute carries no Description and no Components; a
	// GetDetailedPriceRequest asks for them (cluster/energy).
	if p := d.price.Get(t.Context()).CurrentPrice; p == nil || p.Price == nil || *p.Price != 15916 || p.Components != nil {
		t.Errorf("CurrentPrice %+v", p)
	}
	fireMarket(t, f, triggerPriceForecastUpdate|0x0000_0001_0000_0000) // endpoint bits are cleared
	if v, _ := d.price.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.AttrPriceForecast); len(v.(spec.List[cp.CommodityPriceStruct])) != 56 {
		t.Errorf("PriceForecast %d entries", len(v.(spec.List[cp.CommodityPriceStruct])))
	}
	fireMarket(t, f, triggerGridCurrentConditions)
	if v, _ := d.grid.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), egc.AttrCurrentConditions); v.(egc.ElectricalGridConditionsStruct).GridCarbonIntensity != 230 {
		t.Errorf("CurrentConditions %v", v)
	}
	fireMarket(t, f, triggerGridForecastConditions)
	if v, _ := d.grid.Underlying().MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), egc.AttrForecastConditions); len(v.(spec.List[egc.ElectricalGridConditionsStruct])) != 48 {
		t.Errorf("ForecastConditions %v", v)
	}
	for amount, want := range map[int64]string{5000: "Low", 15000: "Medium", 30000: "High"} {
		if got := priceDescription(amount); got != want {
			t.Errorf("priceDescription(%d) = %q", amount, got)
		}
	}
	for level, want := range map[int16]egc.ThreeLevelEnum{50: egc.ThreeLevelLow, 200: egc.ThreeLevelMedium, 500: egc.ThreeLevelHigh} {
		if got := carbonLevel(level); got != want {
			t.Errorf("carbonLevel(%d) = %d", level, got)
		}
	}
	if f.energyMarketTestEventTrigger(t.Context(), 0x0001_0000_0000_0000) {
		t.Error("a foreign trigger was handled")
	}
}
