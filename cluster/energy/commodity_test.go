// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025-2026 Project CHIP Authors, Apache-2.0.

package energy_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

func ptrTo[T any](v T) *T { return &v }

func read(t *testing.T, srv interface {
	MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool)
}, attr datatype.AttributeID,
) any {
	t.Helper()
	v, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attr)
	if !ok {
		t.Fatalf("attribute 0x%04X not served", attr)
	}
	return v
}

// The PriceUpdate trigger's price (connectedhomeip
// SetTestEventTrigger_PriceUpdate, CommodityPriceEventTriggers.cpp:34-76):
// 15.916 p/kWh, level 3, "Medium", ExVAT and VAT components.
func triggerPrice(start uint32) cp.CommodityPriceStruct {
	amount := int64(15916)
	return cp.CommodityPriceStruct{
		PeriodStart: start, PeriodEnd: spec.ValueOf(start + 30*60),
		Price: &amount, PriceLevel: ptrTo(int16(3)), Description: ptrTo("Medium"),
		Components: &[]cp.CommodityPriceComponentStruct{
			{Price: amount * 95 / 100, Source: cp.TariffPriceTypeStandard, Description: ptrTo("ExVAT")},
			{Price: amount * 5 / 100, Source: cp.TariffPriceTypeStandard, Description: ptrTo("VAT")},
		},
	}
}

func TestCommodityPrice(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{
		Version:  versiontest.Profile(),
		Features: cp.FeatureForecasting, DetailedPrice: true, DetailedForecast: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := &energyEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(2)
	// Starting values (CommodityPriceCluster.h:174-181).
	if v := read(t, srv, cp.AttrTariffUnit); v != uint8(cp.TariffUnitKWh) {
		t.Errorf("TariffUnit %v", v)
	}
	if v := read(t, srv, cp.AttrCurrentPrice); v != nil {
		t.Errorf("CurrentPrice %v", v)
	}
	if err := srv.SetCurrency(context.Background(), &cp.Currency{Currency: 826, DecimalPoints: 5}); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, srv.SetCurrency(context.Background(), &cp.Currency{Currency: 1000}), contract.StatusConstraintError)
	if err := srv.SetCurrency(context.Background(), nil); err != nil || read(t, srv, cp.AttrCurrency) != nil {
		t.Errorf("SetCurrency(nil): %v", err)
	}
	wantStatus(t, srv.SetTariffUnit(context.Background(), 5), contract.StatusConstraintError)
	if err := srv.SetTariffUnit(context.Background(), cp.TariffUnitKVAh); err != nil {
		t.Fatal(err)
	}

	// CurrentPrice: the attribute and the event without description and
	// components, the full price for GetDetailedPriceRequest.
	price := triggerPrice(1000)
	if err := srv.SetCurrentPrice(context.Background(), &price); err != nil {
		t.Fatal(err)
	}
	stored := read(t, srv, cp.AttrCurrentPrice).(cp.CommodityPriceStruct)
	if stored.Description != nil || stored.Components != nil || *stored.Price != 15916 {
		t.Errorf("CurrentPrice attribute %+v", stored)
	}
	events := ev.take()
	if len(events) != 1 || events[0].id != cp.EventPriceChange {
		t.Fatalf("events %+v", events)
	}
	if e := events[0].data.(cp.PriceChangeEvent); e.CurrentPrice.Null || e.CurrentPrice.Value.Description != nil {
		t.Errorf("PriceChange %+v", e)
	}
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedPriceRequest, cp.GetDetailedPriceRequestRequest{Details: cp.CommodityPriceDetailDescription})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.(cp.GetDetailedPriceResponse).CurrentPrice.Value; *got.Description != "Medium" || got.Components != nil {
		t.Errorf("detailed price %+v", got)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedPriceRequest, &cp.GetDetailedPriceRequestRequest{Details: 4})
	wantStatus(t, err, contract.StatusInvalidCommand)
	if srv.CurrentPrice() == nil || *srv.CurrentPrice().Description != "Medium" {
		t.Error("CurrentPrice() lost the description")
	}

	// ValidatePrice (CommodityPriceCluster.cpp:91-112).
	for name, mutate := range map[string]func(*cp.CommodityPriceStruct){
		"end before start": func(p *cp.CommodityPriceStruct) { p.PeriodEnd = spec.ValueOf(uint32(10)) },
		"no price":         func(p *cp.CommodityPriceStruct) { p.Price, p.PriceLevel = nil, nil },
		"description":      func(p *cp.CommodityPriceStruct) { p.Description = ptrTo(strings.Repeat("x", 33)) },
		"components": func(p *cp.CommodityPriceStruct) {
			p.Components = ptrTo(make([]cp.CommodityPriceComponentStruct, 11))
		},
		"component description": func(p *cp.CommodityPriceStruct) {
			p.Components = &[]cp.CommodityPriceComponentStruct{{Description: ptrTo(strings.Repeat("x", 33))}}
		},
	} {
		bad := triggerPrice(1000)
		mutate(&bad)
		if err := srv.SetCurrentPrice(context.Background(), &bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := srv.SetCurrentPrice(context.Background(), nil); err != nil || read(t, srv, cp.AttrCurrentPrice) != nil {
		t.Errorf("SetCurrentPrice(nil): %v", err)
	}
	resp, _ = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedPriceRequest, cp.GetDetailedPriceRequestRequest{})
	if !resp.(cp.GetDetailedPriceResponse).CurrentPrice.Null {
		t.Error("detailed price of a null CurrentPrice")
	}

	// PriceForecast and GetDetailedForecastRequest.
	forecast := []cp.CommodityPriceStruct{triggerPrice(0), triggerPrice(1800)}
	if err := srv.SetForecast(context.Background(), forecast); err != nil {
		t.Fatal(err)
	}
	if got := read(t, srv, cp.AttrPriceForecast).(spec.List[cp.CommodityPriceStruct]); len(got) != 2 || got[1].Components != nil {
		t.Errorf("PriceForecast %+v", got)
	}
	resp, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedForecastRequest,
		cp.GetDetailedForecastRequestRequest{Details: cp.CommodityPriceDetailDescription | cp.CommodityPriceDetailComponents})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.(cp.GetDetailedForecastResponse).PriceForecast; len(got) != 2 || len(*got[0].Components) != 2 {
		t.Errorf("detailed forecast %+v", got)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedForecastRequest, &cp.GetDetailedForecastRequestRequest{Details: 0x80})
	wantStatus(t, err, contract.StatusInvalidCommand)
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedForecastRequest, "junk")
	wantStatus(t, err, contract.StatusInvalidCommand)
	wantStatus(t, srv.SetForecast(context.Background(), make([]cp.CommodityPriceStruct, 57)), contract.StatusConstraintError)
	if err := srv.SetForecast(context.Background(), []cp.CommodityPriceStruct{{}}); specserver.StatusOf(err) != contract.StatusConstraintError {
		t.Errorf("a forecast entry without price: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusConstraintError)
	}

	plain, err := energy.NewCommodityPrice(energy.CommodityPriceConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.SetForecast(context.Background(), nil); err == nil {
		t.Error("a forecast without FORE accepted")
	}
	_, err = plain.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.CmdGetDetailedPriceRequest, cp.GetDetailedPriceRequestRequest{})
	wantStatus(t, err, contract.StatusUnsupportedCommand)
	if plain.MatterDataVersion() == 0 {
		t.Log("data version starts at 0")
	}
	unsub := plain.OnAttributeChange(func(context.Context, contract.Change) {})
	unsub()
	wantStatus(t, func() error {
		_, err := plain.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), cp.AttrTariffUnit, uint64(1))
		return err
	}(), contract.StatusUnsupportedWrite)
}

func TestElectricalGridConditions(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile(), Features: egc.FeatureForecasting})
	if err != nil {
		t.Fatal(err)
	}
	ev := &energyEvents{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(4)
	if err := srv.SetLocalGenerationAvailable(context.Background(), ptrTo(true)); err != nil || read(t, srv, egc.AttrLocalGenerationAvailable) != true {
		t.Errorf("LocalGenerationAvailable: %v", err)
	}
	if err := srv.SetLocalGenerationAvailable(context.Background(), nil); err != nil || read(t, srv, egc.AttrLocalGenerationAvailable) != nil {
		t.Errorf("LocalGenerationAvailable null: %v", err)
	}
	if _, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), egc.AttrLocalGenerationAvailable, false); err != nil {
		t.Errorf("write LocalGenerationAvailable: %v", err)
	}
	// The CurrentConditionsUpdate trigger's conditions
	// (ElectricalGridConditionsEventTriggers.cpp:31-60).
	cond := egc.ElectricalGridConditionsStruct{
		PeriodStart: 100, PeriodEnd: spec.ValueOf(uint32(1900)),
		GridCarbonIntensity: 230, GridCarbonLevel: egc.ThreeLevelMedium, LocalCarbonLevel: egc.ThreeLevelLow,
	}
	if err := srv.SetCurrentConditions(context.Background(), &cond); err != nil {
		t.Fatal(err)
	}
	if got := ev.take(); len(got) != 1 || got[0].id != egc.EventCurrentConditionsChanged {
		t.Errorf("events %+v", got)
	}
	for name, bad := range map[string]egc.ElectricalGridConditionsStruct{
		"grid level":  {GridCarbonLevel: 3},
		"local level": {LocalCarbonLevel: 3},
		"period":      {PeriodStart: 10, PeriodEnd: spec.ValueOf(uint32(5))},
	} {
		wantStatus(t, srv.SetCurrentConditions(context.Background(), &bad), contract.StatusConstraintError)
		_ = name
	}
	if err := srv.SetCurrentConditions(context.Background(), nil); err != nil || read(t, srv, egc.AttrCurrentConditions) != nil {
		t.Errorf("null conditions: %v", err)
	}
	if e := ev.take(); len(e) != 1 || !e[0].data.(egc.CurrentConditionsChangedEvent).CurrentConditions.Null {
		t.Errorf("null conditions event %+v", e)
	}
	if err := srv.SetForecastConditions(context.Background(), []egc.ElectricalGridConditionsStruct{cond}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, srv, egc.AttrForecastConditions).(spec.List[egc.ElectricalGridConditionsStruct]); len(got) != 1 {
		t.Errorf("ForecastConditions %v", got)
	}
	plain, err := energy.NewElectricalGridConditions(energy.GridConditionsConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.SetForecastConditions(context.Background(), nil); err == nil {
		t.Error("ForecastConditions without FORE accepted")
	}
	_, err = plain.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), 0, nil)
	wantStatus(t, err, contract.StatusUnsupportedCommand)
	plain.OnAttributeChange(func(context.Context, contract.Change) {})()
	_ = plain.MatterDataVersion()
}

func TestCommodityMetering(t *testing.T) {
	t.Parallel()
	srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []datatype.AttributeID{commtr.AttrMeteredQuantity, commtr.AttrMeteredQuantityTimestamp, commtr.AttrTariffUnit, commtr.AttrMaximumMeteredQuantities} {
		if v := read(t, srv, id); v != nil {
			t.Errorf("0x%04X starts %v", id, v)
		}
	}
	quantities := []commtr.MeteredQuantityStruct{{TariffComponentIds: []uint32{1011, 1012}, Quantity: 2}}
	if err := srv.SetMeteredQuantity(context.Background(), quantities); !errors.Is(err, energy.ErrMeteringNoMaximum) {
		t.Errorf("without maximum: %v", err)
	}
	if err := srv.SetMaximumMeteredQuantities(context.Background(), ptrTo(uint16(0))); !errors.Is(err, energy.ErrMeteringMaximum) {
		t.Errorf("maximum 0: %v", err)
	}
	if err := srv.SetMaximumMeteredQuantities(context.Background(), ptrTo(uint16(1))); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetMeteredQuantity(context.Background(), append(quantities, quantities...)); !errors.Is(err, energy.ErrMeteringListLength) {
		t.Errorf("too long: %v", err)
	}
	long := make([]uint32, 130)
	if err := srv.SetMeteredQuantity(context.Background(), []commtr.MeteredQuantityStruct{{TariffComponentIds: long, Quantity: 1}}); err != nil {
		t.Fatal(err)
	}
	if got := srv.MeteredQuantity(); len(got) != 1 || len(got[0].TariffComponentIds) != 128 {
		t.Errorf("IDs not cut to 128: %d", len(got[0].TariffComponentIds))
	}
	if err := srv.SetMeteredQuantity(context.Background(), quantities); err != nil {
		t.Fatal(err)
	}
	version := srv.MatterDataVersion()
	if err := srv.SetMeteredQuantity(context.Background(), quantities); err != nil || srv.MatterDataVersion() != version {
		t.Errorf("an equal list changed the data version: %v", err)
	}
	if err := srv.SetMeteredQuantity(context.Background(), []commtr.MeteredQuantityStruct{}); err != nil || len(srv.MeteredQuantity()) != 0 || srv.MeteredQuantity() == nil {
		t.Errorf("empty list: %v %v", err, srv.MeteredQuantity())
	}
	if err := srv.SetMeteredQuantity(context.Background(), nil); err != nil || srv.MeteredQuantity() != nil {
		t.Errorf("null: %v", err)
	}
	if err := srv.SetMeteredQuantityTimestamp(context.Background(), ptrTo(uint32(5))); err != nil || *srv.MeteredQuantityTimestamp() != 5 {
		t.Errorf("timestamp: %v", err)
	}
	if err := srv.SetMeteredQuantityTimestamp(context.Background(), nil); err != nil || srv.MeteredQuantityTimestamp() != nil {
		t.Errorf("null timestamp: %v", err)
	}
	wantStatus(t, srv.SetTariffUnit(context.Background(), ptrTo(commtr.TariffUnitEnum(2))), contract.StatusConstraintError)
	if err := srv.SetTariffUnit(context.Background(), ptrTo(commtr.TariffUnitKVAh)); err != nil || *srv.TariffUnit() != commtr.TariffUnitKVAh {
		t.Errorf("TariffUnit: %v", err)
	}
	if err := srv.SetTariffUnit(context.Background(), nil); err != nil || srv.TariffUnit() != nil {
		t.Errorf("null TariffUnit: %v", err)
	}
	if *srv.MaximumMeteredQuantities() != 1 {
		t.Error("MaximumMeteredQuantities")
	}
	if err := srv.SetMaximumMeteredQuantities(context.Background(), nil); err != nil || srv.MaximumMeteredQuantities() != nil {
		t.Errorf("null maximum: %v", err)
	}
}

const allTariffFeatures = ct.FeaturePricing | ct.FeatureFriendlyCredit | ct.FeatureAuxiliaryLoad |
	ct.FeaturePeakPeriod | ct.FeaturePowerThreshold | ct.FeatureRandomization

// tariffComponent is a TariffComponentStruct as the energy-gateway app's
// samples write one (examples/energy-gateway-app/commodity-tariff/include/
// CommodityTariffSamples.h:279-329).
func tariffComponent(id uint32, price int64, level int16, threshold spec.Nullable[int64], label string) ct.TariffComponentStruct {
	return ct.TariffComponentStruct{
		TariffComponentId: id,
		Price:             ptrTo(spec.ValueOf(ct.TariffPriceStruct{PriceType: ct.TariffPriceTypeStandard, Price: &price, PriceLevel: &level})),
		FriendlyCredit:    ptrTo(false),
		AuxiliaryLoad:     &ct.AuxiliaryLoadSwitchSettingsStruct{Number: 1},
		PeakPeriod:        &ct.PeakPeriodStruct{Severity: ct.PeakPeriodSeverityLow, PeakPeriod: 1},
		// PowerThreshold and ApparentPowerThreshold are a choice of one,
		// "O.b" (the app's sample sets both).
		PowerThreshold: &ct.PowerThresholdStruct{PowerThreshold: ptrTo(int64(2400000)), PowerThresholdSource: spec.ValueOf(ct.PowerThresholdSourceContract)},
		Threshold:      threshold,
		Label:          ptrTo(spec.ValueOf(label)),
		Predicted:      ptrTo(false),
	}
}

// sample2 is the app's second preset (CommodityTariffSamples.h:211-352,
// :396-414): six 4-hour day entries and a seventh of one hour at minute
// 1440 on every day, three components with thresholds under BlockMode
// Combined, three periods.
func sample2() energy.Tariff {
	entry := func(id uint32, start, duration uint16) ct.DayEntryStruct {
		return ct.DayEntryStruct{DayEntryId: id, StartTime: start, Duration: &duration, RandomizationOffset: ptrTo(int16(0)), RandomizationType: ptrTo(ct.DayEntryRandomizationTypeNone)}
	}
	period := func(label string, entries []uint32, components ...uint32) ct.TariffPeriodStruct {
		return ct.TariffPeriodStruct{Label: spec.ValueOf(label), DayEntryIds: entries, TariffComponentIds: components}
	}
	c3 := tariffComponent(30, 50, 0, spec.ValueOf(int64(320)), "Tariff Component 3")
	c3.FriendlyCredit, c3.Predicted = ptrTo(true), ptrTo(true)
	return energy.Tariff{
		TariffUnit: ptrTo(ct.TariffUnitKWh), StartDate: ptrTo(uint32(0)),
		DefaultRandomizationOffset: ptrTo(int16(0)), DefaultRandomizationType: ptrTo(ct.DayEntryRandomizationTypeNone),
		TariffInfo: &ct.TariffInformationStruct{
			TariffLabel: spec.ValueOf("Full Tariff Two"), ProviderName: spec.ValueOf("Example Provider"),
			Currency: ptrTo(spec.ValueOf(ct.Currency{Currency: 200, DecimalPoints: 1})), BlockMode: spec.ValueOf(ct.BlockModeCombined),
		},
		DayEntries: []ct.DayEntryStruct{
			entry(10, 0, 240), entry(11, 240, 240), entry(12, 480, 240), entry(13, 720, 240),
			entry(14, 960, 240), entry(15, 1200, 240), entry(16, 1440, 60),
		},
		DayPatterns: []ct.DayPatternStruct{{DayPatternId: 0, DaysOfWeek: 0x7F, DayEntryIds: []uint32{10, 11, 12, 13, 14, 15, 16}}},
		TariffComponents: []ct.TariffComponentStruct{
			tariffComponent(10, 15, 1, spec.ValueOf(int64(120)), "Tariff Component 1"),
			tariffComponent(20, 20, 0, spec.ValueOf(int64(240)), "Tariff Component 2"),
			c3,
		},
		TariffPeriods: []ct.TariffPeriodStruct{
			period("Period 1", []uint32{10, 13, 16}, 10), period("Period 2", []uint32{11, 14}, 20), period("Period 3", []uint32{12, 15}, 30),
		},
		CalendarPeriods: []ct.CalendarPeriodStruct{{StartDate: spec.ValueOf(uint32(0)), DayPatternIds: []uint32{0}}},
	}
}

func newTariff(t *testing.T) (*energy.CommodityTariffServer, *clocktest.Fake) {
	t.Helper()
	// The preset's TariffTestTimestamp, 01-Jun-2025 00:00 UTC
	// (CommodityTariffSamples.h:413).
	clock := clocktest.New(time.Unix(1748736000, 0))
	srv, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{Version: versiontest.Profile(), Features: allTariffFeatures, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	return srv, clock
}

// TestCommodityTariffDerived runs the SETRF-2.3 sequence on the second
// preset (TC_SETRF_2_3.py at the pin): the current and next day and day
// entry after the update, the entry dates and the current day after a 4-hour
// time shift, the two days after a 24-hour one; then GetTariffComponent,
// GetDayEntry and the clear.
func TestCommodityTariffDerived(t *testing.T) { //nolint:funlen // one sequence
	t.Parallel()
	srv, clock := newTariff(t)
	_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetDayEntry, ct.GetDayEntryRequest{DayEntryId: 10})
	wantStatus(t, err, contract.StatusFailure)
	if err := srv.UpdateTariff(context.Background(), sample2()); err != nil {
		t.Fatal(err)
	}
	dayStart := uint32(1748736000 - 946684800)
	day := read(t, srv, ct.AttrCurrentDay).(ct.DayStruct)
	if day.Date != dayStart || day.DayType != ct.DayTypeStandard || len(day.DayEntryIds) != 7 {
		t.Errorf("CurrentDay %+v", day)
	}
	if next := read(t, srv, ct.AttrNextDay).(ct.DayStruct); next.Date != dayStart+86400 {
		t.Errorf("NextDay %+v", next)
	}
	if e := read(t, srv, ct.AttrCurrentDayEntry).(ct.DayEntryStruct); e.DayEntryId != 10 {
		t.Errorf("CurrentDayEntry %+v", e)
	}
	nextDate := read(t, srv, ct.AttrNextDayEntryDate)
	if read(t, srv, ct.AttrCurrentDayEntryDate) != dayStart || nextDate != dayStart+240*60 {
		t.Errorf("entry dates %v %v", read(t, srv, ct.AttrCurrentDayEntryDate), nextDate)
	}
	if c := read(t, srv, ct.AttrCurrentTariffComponents).(spec.List[ct.TariffComponentStruct]); len(c) != 1 || c[0].TariffComponentId != 10 {
		t.Errorf("CurrentTariffComponents %+v", c)
	}
	if c := read(t, srv, ct.AttrNextTariffComponents).(spec.List[ct.TariffComponentStruct]); len(c) != 1 || c[0].TariffComponentId != 20 {
		t.Errorf("NextTariffComponents %+v", c)
	}

	// Change Time: the day entry moves on, the day does not (from
	// TC_SETRF_2_3.py steps 12-16; the NextDay of step 16 is not read).
	clock.Advance(4 * time.Hour)
	if err := srv.SyncTime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if read(t, srv, ct.AttrCurrentDayEntryDate) != nextDate {
		t.Error("CurrentDayEntryDate is not the NextDayEntryDate before the shift")
	}
	if read(t, srv, ct.AttrNextDayEntryDate) == nextDate {
		t.Error("NextDayEntryDate did not move")
	}
	if !reflect.DeepEqual(read(t, srv, ct.AttrCurrentDay), day) {
		t.Error("CurrentDay moved on a 4-hour shift")
	}
	// Change Day (from steps 17-21; the entry dates of steps 18 and 20
	// are not read).
	nextDay := read(t, srv, ct.AttrNextDay)
	clock.Advance(24 * time.Hour)
	if err := srv.SyncTime(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read(t, srv, ct.AttrCurrentDay), nextDay) || reflect.DeepEqual(read(t, srv, ct.AttrNextDay), nextDay) {
		t.Error("the days did not move on a 24-hour shift")
	}

	// GetTariffComponent and GetDayEntry
	// (commodity-tariff-server.cpp:1099-1241).
	resp, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetTariffComponent, ct.GetTariffComponentRequest{TariffComponentId: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.(ct.GetTariffComponentResponse)
	if got.Label.Value != "Period 1" || !reflect.DeepEqual(got.DayEntryIds, []uint32{10, 13, 16}) || got.TariffComponent.TariffComponentId != 10 {
		t.Errorf("GetTariffComponent %+v", got)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetTariffComponent, &ct.GetTariffComponentRequest{TariffComponentId: 99})
	wantStatus(t, err, contract.StatusNotFound)
	resp, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetDayEntry, &ct.GetDayEntryRequest{DayEntryId: 16})
	if err != nil || resp.(ct.GetDayEntryResponse).DayEntry.StartTime != 1440 {
		t.Errorf("GetDayEntry %v %v", resp, err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetDayEntry, ct.GetDayEntryRequest{DayEntryId: 99})
	wantStatus(t, err, contract.StatusNotFound)
	for _, cmd := range []datatype.CommandID{ct.CmdGetDayEntry, ct.CmdGetTariffComponent} {
		_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), cmd, 7)
		wantStatus(t, err, contract.StatusInvalidCommand)
	}

	// An equal update changes nothing; the clear nulls everything.
	version := srv.MatterDataVersion()
	if err := srv.UpdateTariff(context.Background(), sample2()); err != nil || srv.MatterDataVersion() != version {
		t.Errorf("an equal update: %v, version %d → %d", err, version, srv.MatterDataVersion())
	}
	if err := srv.ClearTariff(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []datatype.AttributeID{ct.AttrTariffInfo, ct.AttrDayEntries, ct.AttrCurrentDay, ct.AttrCurrentTariffComponents, ct.AttrDefaultRandomizationType} {
		if v := read(t, srv, id); v != nil {
			t.Errorf("0x%04X after the clear: %v", id, v)
		}
	}
	if err := srv.ClearTariff(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = srv.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.CmdGetTariffComponent, ct.GetTariffComponentRequest{TariffComponentId: 10})
	wantStatus(t, err, contract.StatusFailure)
	if err := srv.SyncTime(context.Background()); err != nil {
		t.Errorf("SyncTime without a tariff: %v", err)
	}
	srv.OnAttributeChange(func(context.Context, contract.Change) {})()
	wantStatus(t, func() error {
		_, err := srv.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), ct.AttrTariffUnit, uint64(0))
		return err
	}(), contract.StatusUnsupportedWrite)
}

// TestCommodityTariffDelayed holds an update whose StartDate lies ahead until
// SyncTime reaches it (commodity-tariff-server.cpp:64-68, :316-328), and
// refuses a new one meanwhile.
func TestCommodityTariffDelayed(t *testing.T) {
	t.Parallel()
	srv, clock := newTariff(t)
	tariff := sample2()
	start := uint32(1748736000-946684800) + 3600
	tariff.StartDate = &start
	tariff.CalendarPeriods[0].StartDate = spec.ValueOf(start)
	if err := srv.UpdateTariff(context.Background(), tariff); err != nil {
		t.Fatal(err)
	}
	if read(t, srv, ct.AttrTariffInfo) != nil {
		t.Fatal("a delayed tariff is served early")
	}
	if err := srv.UpdateTariff(context.Background(), sample2()); !errors.Is(err, energy.ErrTariffUpdatePending) {
		t.Errorf("an update while pending: %v", err)
	}
	if err := srv.SyncTime(context.Background()); err != nil || read(t, srv, ct.AttrTariffInfo) != nil {
		t.Errorf("activated before its StartDate: %v", err)
	}
	clock.Advance(time.Hour)
	if err := srv.SyncTime(context.Background()); err != nil {
		t.Logf("SyncTime: %v", err)
	}
	if read(t, srv, ct.AttrTariffInfo) == nil {
		t.Error("not activated at its StartDate")
	}
	// The first calendar period starts with the tariff, so the current day is
	// found only on the day it starts (FindDay,
	// commodity-tariff-server.cpp:704-709).
	if day, ok := read(t, srv, ct.AttrCurrentDay).(ct.DayStruct); !ok || day.DayType != ct.DayTypeStandard {
		t.Errorf("CurrentDay %v", read(t, srv, ct.AttrCurrentDay))
	}
	// A clear drops a pending update.
	srv2, _ := newTariff(t)
	if err := srv2.UpdateTariff(context.Background(), tariff); err != nil {
		t.Fatal(err)
	}
	if err := srv2.ClearTariff(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := srv2.UpdateTariff(context.Background(), sample2()); err != nil {
		t.Errorf("an update after the clear: %v", err)
	}
}

// TestCommodityTariffDelayedIsACopy: an update that waits is what the host
// handed over, whatever it does with its lists meanwhile.
func TestCommodityTariffDelayedIsACopy(t *testing.T) {
	t.Parallel()
	srv, clock := newTariff(t)
	tariff := sample2()
	start := uint32(1748736000-946684800) + 3600
	tariff.StartDate = &start
	tariff.CalendarPeriods[0].StartDate = spec.ValueOf(start)
	if err := srv.UpdateTariff(context.Background(), tariff); err != nil {
		t.Fatal(err)
	}
	want := tariff.DayEntries[0].DayEntryId
	tariff.DayEntries[0].DayEntryId, start = 0xFFFF, 0
	clock.Advance(time.Hour)
	if err := srv.SyncTime(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, _ := read(t, srv, ct.AttrDayEntries).(spec.List[ct.DayEntryStruct])
	if len(entries) == 0 || entries[0].DayEntryId != want {
		t.Errorf("DayEntries %+v, want the first id %d", entries, want)
	}
	if got := read(t, srv, ct.AttrStartDate); got != uint32(1748736000-946684800)+3600 {
		t.Errorf("StartDate %v, want the one of the update", got)
	}
}

// TestCommodityTariffRules: each row is one mutation of the second preset
// that a validation rule refuses, the tariff left as it was.
func TestCommodityTariffRules(t *testing.T) { //nolint:funlen // a table
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*energy.Tariff)
		want   error
	}{
		{"empty list", func(x *energy.Tariff) { x.DayEntries = []ct.DayEntryStruct{} }, energy.ErrTariffListLength},
		{"TariffUnit", func(x *energy.Tariff) { x.TariffUnit = ptrTo(ct.TariffUnitEnum(2)) }, energy.ErrTariffInvalid},
		{"StartDate in the past", func(x *energy.Tariff) { x.StartDate = ptrTo(uint32(5)) }, energy.ErrTariffInvalid},
		{"randomization type", func(x *energy.Tariff) { x.DefaultRandomizationType = ptrTo(ct.DayEntryRandomizationTypeEnum(5)) }, energy.ErrTariffInvalid},
		{"label", func(x *energy.Tariff) { x.TariffInfo.TariffLabel = spec.ValueOf(strings.Repeat("x", 129)) }, energy.ErrTariffInvalid},
		{"provider", func(x *energy.Tariff) { x.TariffInfo.ProviderName = spec.ValueOf(strings.Repeat("x", 129)) }, energy.ErrTariffInvalid},
		{"block mode", func(x *energy.Tariff) { x.TariffInfo.BlockMode = spec.ValueOf(ct.BlockModeEnum(3)) }, energy.ErrTariffInvalid},
		{"no currency", func(x *energy.Tariff) { x.TariffInfo.Currency = nil }, energy.ErrTariffInvalid},
		{"currency 999", func(x *energy.Tariff) { x.TariffInfo.Currency = ptrTo(spec.ValueOf(ct.Currency{Currency: 999})) }, energy.ErrTariffInvalid},
		{"duplicate day entry", func(x *energy.Tariff) { x.DayEntries[1].DayEntryId = 10 }, energy.ErrTariffDuplicateID},
		{"start time", func(x *energy.Tariff) { x.DayEntries[0].StartTime = 1500 }, energy.ErrTariffInvalid},
		{"randomization missing", func(x *energy.Tariff) { x.DayEntries[0].RandomizationType = nil }, energy.ErrTariffInvalid},
		{"randomization enum", func(x *energy.Tariff) { x.DayEntries[0].RandomizationType = ptrTo(ct.DayEntryRandomizationTypeEnum(9)) }, energy.ErrTariffInvalid},
		{"duplicate pattern", func(x *energy.Tariff) {
			x.DayPatterns = append(x.DayPatterns, ct.DayPatternStruct{DayPatternId: 0, DayEntryIds: []uint32{99}})
		}, energy.ErrTariffDuplicateID},
		{"pattern entries", func(x *energy.Tariff) { x.DayPatterns[0].DayEntryIds = nil }, energy.ErrTariffInvalid},
		{"entry in two patterns", func(x *energy.Tariff) {
			x.DayPatterns = append(x.DayPatterns, ct.DayPatternStruct{DayPatternId: 1, DayEntryIds: []uint32{10}})
		}, energy.ErrTariffDuplicateID},
		{"partial week", func(x *energy.Tariff) { x.DayPatterns[0].DaysOfWeek = 0x0F }, energy.ErrTariffInvalid},
		{"component id 0", func(x *energy.Tariff) { x.TariffComponents[0].TariffComponentId = 0 }, energy.ErrTariffInvalid},
		{"threshold without block", func(x *energy.Tariff) { x.TariffInfo.BlockMode = spec.ValueOf(ct.BlockModeNoBlock) }, energy.ErrTariffInvalid},
		{"component label", func(x *energy.Tariff) { x.TariffComponents[0].Label = ptrTo(spec.ValueOf(strings.Repeat("x", 129))) }, energy.ErrTariffInvalid},
		{"price type", func(x *energy.Tariff) {
			x.TariffComponents[0].Price = ptrTo(spec.ValueOf(ct.TariffPriceStruct{PriceType: 7}))
		}, energy.ErrTariffInvalid},
		{"required state", func(x *energy.Tariff) { x.TariffComponents[0].AuxiliaryLoad.RequiredState = 3 }, energy.ErrTariffInvalid},
		{"peak period", func(x *energy.Tariff) { x.TariffComponents[0].PeakPeriod.PeakPeriod = 0 }, energy.ErrTariffInvalid},
		{"power threshold", func(x *energy.Tariff) { x.TariffComponents[0].PowerThreshold.PowerThreshold = ptrTo(int64(0)) }, energy.ErrTariffInvalid},
		{"duplicate component", func(x *energy.Tariff) { x.TariffComponents[1].TariffComponentId = 10 }, energy.ErrTariffDuplicateID},
		{"period label", func(x *energy.Tariff) { x.TariffPeriods[0].Label = spec.ValueOf("") }, energy.ErrTariffInvalid},
		{"period entries", func(x *energy.Tariff) { x.TariffPeriods[0].DayEntryIds = nil }, energy.ErrTariffInvalid},
		{"period components", func(x *energy.Tariff) { x.TariffPeriods[0].TariffComponentIds = nil }, energy.ErrTariffInvalid},
		{"entry in two periods", func(x *energy.Tariff) { x.TariffPeriods[1].DayEntryIds = []uint32{10} }, energy.ErrTariffDuplicateID},
		{"component twice in a period", func(x *energy.Tariff) { x.TariffPeriods[0].TariffComponentIds = []uint32{10, 10} }, energy.ErrTariffDuplicateID},
		{"day date", func(x *energy.Tariff) {
			x.IndividualDays = []ct.DayStruct{{Date: 0, DayEntryIds: []uint32{10}}}
		}, energy.ErrTariffInvalid},
		{"day type", func(x *energy.Tariff) {
			x.IndividualDays = []ct.DayStruct{{Date: 5, DayType: 4, DayEntryIds: []uint32{10}}}
		}, energy.ErrTariffInvalid},
		{"day entries", func(x *energy.Tariff) { x.IndividualDays = []ct.DayStruct{{Date: 5}} }, energy.ErrTariffInvalid},
		{"day entry also in a pattern", func(x *energy.Tariff) {
			x.IndividualDays = []ct.DayStruct{{Date: 5, DayEntryIds: []uint32{10}}}
		}, energy.ErrTariffDuplicateID},
		{"calendar without StartDate", func(x *energy.Tariff) { x.StartDate = nil }, energy.ErrTariffInvalid},
		{"calendar patterns", func(x *energy.Tariff) { x.CalendarPeriods[0].DayPatternIds = nil }, energy.ErrTariffInvalid},
		{"calendar pattern twice", func(x *energy.Tariff) {
			x.CalendarPeriods = append(x.CalendarPeriods, ct.CalendarPeriodStruct{StartDate: spec.ValueOf(uint32(9)), DayPatternIds: []uint32{0}})
		}, energy.ErrTariffDuplicateID},
		{"first calendar start", func(x *energy.Tariff) { x.CalendarPeriods[0].StartDate = spec.ValueOf(uint32(7)) }, energy.ErrTariffInvalid},
		{"later calendar without start", func(x *energy.Tariff) {
			x.DayPatterns = append(x.DayPatterns, ct.DayPatternStruct{DayPatternId: 1, DaysOfWeek: 0x7F, DayEntryIds: []uint32{99}})
			x.CalendarPeriods = append(x.CalendarPeriods, ct.CalendarPeriodStruct{StartDate: spec.NullOf[uint32](), DayPatternIds: []uint32{1}})
		}, energy.ErrTariffInvalid},
		{"missing TariffPeriods", func(x *energy.Tariff) { x.TariffPeriods = nil }, energy.ErrTariffMissing},
		{"unknown period entry", func(x *energy.Tariff) { x.TariffPeriods[0].DayEntryIds = []uint32{77} }, energy.ErrTariffUnknownID},
		{"unknown period component", func(x *energy.Tariff) { x.TariffPeriods[0].TariffComponentIds = []uint32{77} }, energy.ErrTariffUnknownID},
		{"unknown pattern entry", func(x *energy.Tariff) { x.DayPatterns[0].DayEntryIds = []uint32{77} }, energy.ErrTariffUnknownID},
		{"unknown calendar pattern", func(x *energy.Tariff) { x.CalendarPeriods[0].DayPatternIds = []uint32{5} }, energy.ErrTariffUnknownID},
		{"no days", func(x *energy.Tariff) { x.CalendarPeriods = nil }, energy.ErrTariffNoDays},
		{"same slot twice in a period", func(x *energy.Tariff) { x.DayEntries[3].StartTime = 0 }, energy.ErrTariffDuplicateID},
		{"shared threshold", func(x *energy.Tariff) {
			x.TariffComponents[1].Threshold = spec.ValueOf(int64(120))
			x.TariffPeriods[0].TariffComponentIds = []uint32{10, 20}
		}, energy.ErrTariffDuplicateID},
	}
	for _, c := range cases {
		srv, _ := newTariff(t)
		tariff := sample2()
		c.mutate(&tariff)
		if err := srv.UpdateTariff(context.Background(), tariff); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if read(t, srv, ct.AttrTariffInfo) != nil {
			t.Errorf("%s: a refused update changed the tariff", c.name)
		}
	}
	// Without PRICE a Currency is refused; without the feature fields are.
	plain, err := energy.NewCommodityTariff(energy.CommodityTariffConfig{Version: versiontest.Profile(), Features: ct.FeatureFriendlyCredit})
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.UpdateTariff(context.Background(), sample2()); !errors.Is(err, energy.ErrTariffInvalid) {
		t.Errorf("Currency without PRICE: %v", err)
	}
	tariff := sample2()
	tariff.TariffInfo.Currency = nil
	if err := plain.UpdateTariff(context.Background(), tariff); !errors.Is(err, energy.ErrTariffInvalid) {
		t.Errorf("Price without PRICE: %v", err)
	}
	for _, f := range []ct.Feature{ct.FeaturePricing | ct.FeatureFriendlyCredit, ct.FeaturePricing | ct.FeatureAuxiliaryLoad} {
		srv, _ := energy.NewCommodityTariff(energy.CommodityTariffConfig{Version: versiontest.Profile(), Features: f})
		if err := srv.UpdateTariff(context.Background(), sample2()); !errors.Is(err, energy.ErrTariffInvalid) {
			t.Errorf("features 0x%X: %v", f, err)
		}
	}
}

// TestCommodityMeteringEqualListPassesTheChecks: a list equal to the stored
// one is accepted whatever became of MaximumMeteredQuantities since, and the
// comparison is with the list as given: one that is longer than what is kept
// of it is checked again (CommodityMeteringCluster.cpp:173-200 at 043d5633).
func TestCommodityMeteringEqualListPassesTheChecks(t *testing.T) {
	t.Parallel()
	entry := func(ids int) []commtr.MeteredQuantityStruct {
		return []commtr.MeteredQuantityStruct{{TariffComponentIds: make([]uint32, ids), Quantity: 1}, {Quantity: 2}}
	}
	for name, c := range map[string]struct {
		ids     int
		maximum *uint16
		again   int
		want    error
	}{
		"the maximum null":                 {3, nil, 3, nil},
		"the maximum smaller":              {3, ptrTo(uint16(1)), 3, nil},
		"cut, the kept part":               {130, nil, 128, nil},
		"cut, the whole again":             {130, nil, 130, energy.ErrMeteringNoMaximum},
		"cut, the whole again, too long":   {130, ptrTo(uint16(1)), 130, energy.ErrMeteringListLength},
		"another list, the maximum null":   {3, nil, 4, energy.ErrMeteringNoMaximum},
		"another list, the maximum passed": {3, ptrTo(uint16(1)), 4, energy.ErrMeteringListLength},
	} {
		srv, err := energy.NewCommodityMetering(energy.CommodityMeteringConfig{Version: versiontest.Profile()})
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(srv.SetMaximumMeteredQuantities(t.Context(), ptrTo(uint16(2))), srv.SetMeteredQuantity(t.Context(), entry(c.ids)),
			srv.SetMaximumMeteredQuantities(t.Context(), c.maximum)); err != nil {
			t.Fatal(err)
		}
		version := srv.MatterDataVersion()
		if err := srv.SetMeteredQuantity(t.Context(), entry(c.again)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
		if srv.MatterDataVersion() != version {
			t.Errorf("%s: the data version moved", name)
		}
	}
}
