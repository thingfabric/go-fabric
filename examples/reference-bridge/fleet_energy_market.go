// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to examples/energy-gateway-app/commodity-metering/src/CommodityMeteringEventTriggers.cpp (connectedhomeip) — pin lifts are followed function by function.

// Structure: parallel to examples/energy-gateway-app/commodity-tariff/src/CommodityTariffEventTriggers.cpp (connectedhomeip) — pin lifts are followed function by function.

package main

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/spec"
	commtr "thingfabric.dev/go-fabric/cluster/spec/commoditymetering"
	cp "thingfabric.dev/go-fabric/cluster/spec/commodityprice"
	ct "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	eemdef "thingfabric.dev/go-fabric/cluster/spec/electricalenergymeasurement"
	egc "thingfabric.dev/go-fabric/cluster/spec/electricalgridconditions"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	ptdef "thingfabric.dev/go-fabric/cluster/spec/powertopology"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
)

// Parts of this file are ported from connectedhomeip:
//   - examples/energy-gateway-app/commodity-tariff/include/CommodityTariffSamples.h: the sample tariffs;
//   - examples/energy-gateway-app/commodity-price/src/CommodityPriceEventTriggers.cpp: the price and forecast updates;
//   - examples/energy-gateway-app/electrical-grid-conditions/src/ElectricalGridConditionsEventTriggers.cpp: the triggers cited below;
//   - examples/energy-gateway-app/commodity-tariff/src/CommodityTariffEventTriggers.cpp: the triggers cited below;
//   - examples/energy-gateway-app/commodity-metering/src/CommodityMeteringEventTriggers.cpp: the triggers cited below.

// The energy-market devices: an ElectricalEnergyTariff with CommodityPrice,
// ElectricalGridConditions and CommodityTariff, and an ElectricalMeter with
// CommodityMetering. They are connectedhomeip's energy-gateway app
// (examples/energy-gateway-app/ at the harness pin 043d5633), whose
// endpoint 1 carries all four clusters under the ElectricalEnergyTariff
// device type (energy-gateway-common/energy-gateway-app.matter:2166-2278);
// here the metering is on the ElectricalMeter, the device type that names
// it. The demo data and the test event triggers are the app's, each cited
// where it is used; file names below are under examples/energy-gateway-app/.

const (
	deviceTypeElectricalEnergyTariff uint16 = 0x0513
	deviceTypeElectricalMeter        uint16 = 0x0514
)

// The four clusters' test event triggers (connectedhomeip
// src/app/clusters/<cluster>-server/*TestEventTriggerHandler.h). Each
// handler clears the endpoint bits first (clearEndpointInEventTrigger),
// the mask control.go's smokeTriggerMask applies.
const (
	triggerPriceUpdate              = energy.TriggerCommodityPricePriceUpdate                   // CommodityPriceTestEventTriggerHandler.h:48
	triggerPriceForecastUpdate      = energy.TriggerCommodityPriceForecastUpdate                // CommodityPriceTestEventTriggerHandler.h:53
	triggerGridCurrentConditions    = energy.TriggerGridConditionsCurrentConditionsUpdate       // ElectricalGridConditionsTestEventTriggerHandler.h:49
	triggerGridForecastConditions   = energy.TriggerGridConditionsForecastConditionsUpdate      // ElectricalGridConditionsTestEventTriggerHandler.h:55
	triggerTariffDataUpdated        = energy.TriggerCommodityTariffTariffDataUpdated            // CommodityTariffTestEventTriggerHandler.h:46
	triggerTariffDataClear          = energy.TriggerCommodityTariffTariffDataClear              // CommodityTariffTestEventTriggerHandler.h:48
	triggerTariffTimeShift24h       = energy.TriggerCommodityTariffTimeShift24h                 // CommodityTariffTestEventTriggerHandler.h:50
	triggerTariffTimeShift4h        = energy.TriggerCommodityTariffTimeShift4h                  // CommodityTariffTestEventTriggerHandler.h:52
	triggerTariffTimeShiftDisable   = energy.TriggerCommodityTariffTimeShiftDisable             // CommodityTariffTestEventTriggerHandler.h:54
	triggerMeteringAttributesUpdate = energy.TriggerCommodityMeteringAttributesValueUpdate      // CommodityMeteringTestEventTriggerHandler.h:48
	triggerMeteringAttributesClear  = energy.TriggerCommodityMeteringAttributesValueUpdateClear // CommodityMeteringTestEventTriggerHandler.h:50
	// The EnergyReporting triggers (src/app/clusters/
	// electrical-energy-measurement-server/EnergyReportingTestEventTriggerHandler.h
	// at 043d5633), in the ElectricalEnergyMeasurement cluster id's space.
	triggerFakeReadingsStop      = measurement.TriggerEnergyReportingFakeReadingsStop           // EnergyReportingTestEventTriggerHandler.h:47
	triggerFakeReadingsLoadStart = measurement.TriggerEnergyReportingFakeReadingsLoadStart1kW2s // EnergyReportingTestEventTriggerHandler.h:49, 1 kW load, 2 s updates
	triggerFakeReadingsGenStart  = measurement.TriggerEnergyReportingFakeReadingsGenStart3kW5s  // EnergyReportingTestEventTriggerHandler.h:51, 3 kW generator, 5 s updates
)

// --- the tariff's test clock ---------------------------------------------------

// tariffTestClock is the app's TestTimeManager
// (commodity-tariff/src/CommodityTariffEventTriggers.cpp:42-195): while
// enabled the clock stands still at a set time and moves only when a
// trigger advances it, as chip's MockClock does. chip swaps the whole
// app's system clock; here it is the CommodityTariff server's time alone,
// its declared TimeSource, read ahead of the node's Matter time, which it
// leaves untouched (issue 491). It notifies when it moved, and the server
// derives the current attributes again (TariffTimeAttrsSync).
type tariffTestClock struct {
	notifier

	mu      sync.Mutex
	enabled bool
	at      time.Time
}

// Now implements [ct.TimeSource]: the tariff's time.
func (c *tariffTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.enabled {
		return c.at
	}
	return time.Now()
}

// enable is EnableTestTime (CommodityTariffEventTriggers.cpp:142-172): enabling an enabled clock changes
// nothing; enabling starts it at unixS, or at the real time when unixS
// is 0 (InitializeMockClock, :64-104); disabling returns to the real
// time.
func (c *tariffTestClock) enable(on bool, unixS int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if on == c.enabled {
		return
	}
	c.enabled = on
	if on {
		c.at = time.Now()
		if unixS != 0 {
			c.at = time.Unix(unixS, 0)
		}
	}
}

// advance is AdvanceTestTime (CommodityTariffEventTriggers.cpp:174-195) up to the sync: the clock moves
// only while enabled.
func (c *tariffTestClock) advance(ctx context.Context, d time.Duration) {
	c.mu.Lock()
	moved := c.enabled
	if moved {
		c.at = c.at.Add(d)
	}
	c.mu.Unlock()
	if moved {
		c.notify(ctx)
	}
}

// --- the ElectricalEnergyTariff ----------------------------------------------

// demoEnergyTariff is the ElectricalEnergyTariff device: CommodityPrice with
// Forecasting and both detailed requests (CommodityPriceMain.cpp:60-62;
// commodity-price-server/CodegenIntegration.cpp:35-45 opts into both), ElectricalGridConditions
// with Forecasting (ElectricalGridConditionsMain.cpp:62), and
// CommodityTariff with all six features (CommodityTariffMain.cpp:73-76).
type demoEnergyTariff struct {
	name  string
	clock tariffTestClock

	mu          sync.Mutex
	presetIndex int
	price       *cp.Server
	grid        *egc.Server
	tariff      *ct.Server
}

func newDemoEnergyTariff(name string) *demoEnergyTariff { return &demoEnergyTariff{name: name} }

// device builds the ElectricalEnergyTariff: CommodityPrice in GBP with 5
// decimal points (AppInit, commodity-price/src/CommodityPriceDelegate.cpp:
// 38, :56-60; kCurrencyGBP = 826, src/app/clusters/commodity-price-server/
// CodegenIntegration.h:43), ElectricalGridConditions with local generation
// available (AppInit, electrical-grid-conditions/src/
// ElectricalGridConditionsDelegate.cpp:41-46), and CommodityTariff on the
// test clock — the kit's server syncs itself every 30 s, the app's
// kTimerPollIntervalInSec (commodity-tariff/include/
// CommodityTariffInstance.h:27).
func (d *demoEnergyTariff) device(ctx context.Context, opts device.Options) (*device.ElectricalEnergyTariff, error) {
	currency, available := cp.Currency{Currency: 826, DecimalPoints: 5}, true
	dev, err := device.NewElectricalEnergyTariff(ctx, opts,
		cp.Declare{
			Features: cp.FeatureForecasting,
			Commands: cp.Commands{GetDetailedPriceRequest: true, GetDetailedForecastRequest: true},
			Initial:  cp.Patch{Currency: new(spec.ValueOf(currency))},
		},
		egc.Declare{Features: egc.FeatureForecasting, Initial: egc.Patch{LocalGenerationAvailable: new(spec.ValueOf(available))}},
		ct.Declare{
			Features: ct.FeaturePricing | ct.FeatureFriendlyCredit | ct.FeatureAuxiliaryLoad |
				ct.FeaturePeakPeriod | ct.FeaturePowerThreshold | ct.FeatureRandomization,
			TimeSource: &d.clock,
		})
	if err != nil {
		return withheldOr(dev, err)
	}
	d.mu.Lock()
	d.price = dev.CommodityPrice()
	d.grid = dev.ElectricalGridConditions()
	d.tariff = dev.CommodityTariff()
	d.mu.Unlock()
	return dev, nil
}

// setPriceUpdate is SetTestEventTrigger_PriceUpdate
// (commodity-price/src/CommodityPriceEventTriggers.cpp:34-76): 15.916 p/kWh
// for 30 minutes from now, level 3, "Medium", ExVAT 95 % and VAT 5 %.
func (d *demoEnergyTariff) setPriceUpdate(ctx context.Context) {
	start := matterEpochNow()
	amount := int64(15916)
	p := cp.CommodityPriceStruct{
		PeriodStart: start, PeriodEnd: spec.ValueOf(start + 30*60),
		Price: &amount, PriceLevel: ptr(int16(3)), Description: ptr(priceDescription(amount)),
		Components: ptr(priceComponents(amount)),
	}
	if err := d.price.Set(ctx, cp.Patch{CurrentPrice: new(spec.ValueOf(p))}); err != nil {
		slog.Warn("tariff.price", slog.String("device", d.name), slog.Any("err", err))
	}
}

// priceDescription is the triggers' description (CommodityPriceEventTriggers.cpp:55, :119).
func priceDescription(amount int64) string {
	switch {
	case amount < 10000:
		return "Low"
	case amount < 24000:
		return "Medium"
	}
	return "High"
}

// priceComponents splits a price as the triggers do, 95 % net and 5 % tax
// (CommodityPriceEventTriggers.cpp:59-67, :123-131).
func priceComponents(amount int64) []cp.CommodityPriceComponentStruct {
	return []cp.CommodityPriceComponentStruct{
		{Price: amount * 95 / 100, Source: cp.TariffPriceTypeStandard, Description: ptr("ExVAT")},
		{Price: amount * 5 / 100, Source: cp.TariffPriceTypeStandard, Description: ptr("VAT")},
	}
}

// setForecastUpdate is SetTestEventTrigger_ForecastUpdate (CommodityPriceEventTriggers.cpp:78-142): 56
// half-hour entries from now, each a random 4 p to 32 p.
func (d *demoEnergyTariff) setForecastUpdate(ctx context.Context) {
	start := matterEpochNow()
	forecast := make([]cp.CommodityPriceStruct, 56)
	for i := range forecast {
		amount := int64(4000 + rand.IntN(32000-4000+1)) //nolint:gosec // demo data, as the app's rand()
		level := int16(3)
		switch {
		case amount < 10000:
			level = 1
		case amount < 24000:
			level = 2
		}
		forecast[i] = cp.CommodityPriceStruct{
			PeriodStart: start, PeriodEnd: spec.ValueOf(start + 30*60 - 1),
			Price: &amount, PriceLevel: &level, Description: ptr(priceDescription(amount)),
			Components: ptr(priceComponents(amount)),
		}
		start += 30 * 60
	}
	if err := d.price.Set(ctx, cp.Patch{PriceForecast: &forecast}); err != nil {
		slog.Warn("tariff.forecast", slog.String("device", d.name), slog.Any("err", err))
	}
}

// carbonLevel is the triggers' level of an intensity
// (electrical-grid-conditions/src/ElectricalGridConditionsEventTriggers.cpp:95-102).
func carbonLevel(level int16) egc.ThreeLevelEnum {
	switch {
	case level < 100:
		return egc.ThreeLevelLow
	case level < 300:
		return egc.ThreeLevelMedium
	}
	return egc.ThreeLevelHigh
}

// setGridCurrentConditions is SetTestEventTrigger_CurrentConditionsUpdate
// (ElectricalGridConditionsEventTriggers.cpp:31-60): 230 g/kWh Medium on
// the grid, 0 g/kWh Low locally, for 30 minutes from now.
func (d *demoEnergyTariff) setGridCurrentConditions(ctx context.Context) {
	start := matterEpochNow()
	c := egc.ElectricalGridConditionsStruct{
		PeriodStart: start, PeriodEnd: spec.ValueOf(start + 30*60),
		GridCarbonIntensity: 230, GridCarbonLevel: egc.ThreeLevelMedium,
		LocalCarbonIntensity: 0, LocalCarbonLevel: egc.ThreeLevelLow,
	}
	if err := d.grid.Set(ctx, egc.Patch{CurrentConditions: new(spec.ValueOf(c))}); err != nil {
		slog.Warn("tariff.grid", slog.String("device", d.name), slog.Any("err", err))
	}
}

// setGridForecastConditions is SetTestEventTrigger_ForecastConditionsUpdate
// (ElectricalGridConditionsEventTriggers.cpp:62-114): 48 half-hour entries from now, each a random 0 to 600 g/kWh.
func (d *demoEnergyTariff) setGridForecastConditions(ctx context.Context) {
	start := matterEpochNow()
	forecast := make([]egc.ElectricalGridConditionsStruct, 48)
	for i := range forecast {
		level := int16(rand.IntN(601)) //nolint:gosec // demo data, as the app's rand()
		forecast[i] = egc.ElectricalGridConditionsStruct{
			PeriodStart: start, PeriodEnd: spec.ValueOf(start + 30*60 - 1),
			GridCarbonIntensity: level, GridCarbonLevel: carbonLevel(level),
			LocalCarbonIntensity: level, LocalCarbonLevel: carbonLevel(level),
		}
		start += 30 * 60
	}
	if err := d.grid.Set(ctx, egc.Patch{ForecastConditions: &forecast}); err != nil {
		slog.Warn("tariff.gridforecast", slog.String("device", d.name), slog.Any("err", err))
	}
}

// setTariffDataUpdated is SetTestEventTrigger_TariffDataUpdated
// (commodity-tariff/src/CommodityTariffEventTriggers.cpp:207-284): the next
// of the two presets, alternating, with the test clock enabled at the
// preset's TariffTestTimestamp (a no-op while it already runs, :142-156).
func (d *demoEnergyTariff) setTariffDataUpdated(ctx context.Context) {
	d.mu.Lock()
	preset := tariffPresets[d.presetIndex]
	d.presetIndex = (d.presetIndex + 1) % len(tariffPresets) // GetNextPreset, CommodityTariffEventTriggers.cpp:200-205
	d.mu.Unlock()
	d.clock.enable(true, preset.testTimestamp)
	if err := d.tariff.Set(ctx, preset.tariff()); err != nil {
		slog.Warn("tariff.update", slog.String("device", d.name), slog.Any("err", err))
	}
}

// shiftTariffTime is SetTestEventTrigger_TimeShift24h and _TimeShift4h
// (CommodityTariffEventTriggers.cpp:297-311): enable the test clock (at the real time, unless it runs) and
// advance it; the server derives the current attributes again.
func (d *demoEnergyTariff) shiftTariffTime(ctx context.Context, by time.Duration) {
	d.clock.enable(true, 0)
	d.clock.advance(ctx, by)
}

// testEventTrigger handles the CommodityPrice, ElectricalGridConditions
// and CommodityTariff triggers as the energy-gateway app's handlers do
// (CommodityPriceEventTriggers.cpp:144-164,
// ElectricalGridConditionsEventTriggers.cpp:116-136,
// CommodityTariffEventTriggers.cpp:318-349). False for any other.
func (d *demoEnergyTariff) testEventTrigger(ctx context.Context, trigger uint64) bool {
	d.mu.Lock()
	built := d.price != nil && d.grid != nil && d.tariff != nil
	d.mu.Unlock()
	if !built {
		// Not built — withheld by --spec-level: no such device, so not
		// handled, as demoDem answers unbuilt.
		return false
	}
	switch trigger & smokeTriggerMask {
	case triggerPriceUpdate:
		d.setPriceUpdate(ctx)
	case triggerPriceForecastUpdate:
		d.setForecastUpdate(ctx)
	case triggerGridCurrentConditions:
		d.setGridCurrentConditions(ctx)
	case triggerGridForecastConditions:
		d.setGridForecastConditions(ctx)
	case triggerTariffDataUpdated:
		d.setTariffDataUpdated(ctx)
	case triggerTariffDataClear: // CommodityTariffEventTriggers.cpp:286-291
		// Every tariff attribute null is the server's ClearTariff.
		if err := d.tariff.Set(ctx, tariffCleared); err != nil {
			slog.Warn("tariff.clear", slog.String("device", d.name), slog.Any("err", err))
		}
	case triggerTariffTimeShift24h:
		d.shiftTariffTime(ctx, 24*time.Hour)
	case triggerTariffTimeShift4h:
		d.shiftTariffTime(ctx, 4*time.Hour)
	case triggerTariffTimeShiftDisable: // CommodityTariffEventTriggers.cpp:313-316
		d.clock.enable(false, 0)
	default:
		return false
	}
	return true
}

// --- the tariff presets ------------------------------------------------------

// tariffPreset is a TariffDataSet
// (commodity-tariff/include/CommodityTariffSamples.h:354-368).
type tariffPreset struct {
	tariff        func() ct.Patch
	testTimestamp int64
}

// tariffCleared sets the eleven attributes a tariff sets to null.
var tariffCleared = ct.Patch{
	TariffUnit: new(spec.NullOf[ct.TariffUnitEnum]()), StartDate: new(spec.NullOf[uint32]()),
	DefaultRandomizationOffset: new(spec.NullOf[int16]()), DefaultRandomizationType: new(spec.NullOf[ct.DayEntryRandomizationTypeEnum]()),
	TariffInfo: new(spec.NullOf[ct.TariffInformationStruct]()), DayEntries: new(spec.NullOf[[]ct.DayEntryStruct]()),
	DayPatterns: new(spec.NullOf[[]ct.DayPatternStruct]()), TariffComponents: new(spec.NullOf[[]ct.TariffComponentStruct]()),
	TariffPeriods: new(spec.NullOf[[]ct.TariffPeriodStruct]()), IndividualDays: new(spec.NullOf[[]ct.DayStruct]()),
	CalendarPeriods: new(spec.NullOf[[]ct.CalendarPeriodStruct]()),
}

// tariffPresets are kTariffPresets (CommodityTariffSamples.h:373-415):
// Sample 1 at 01-Dec-2024, Sample 2 at 01-Jun-2025 (Unix seconds, :393,
// :413).
var tariffPresets = [...]tariffPreset{
	{tariff: tariffSample1, testTimestamp: 1733011200},
	{tariff: tariffSample2, testTimestamp: 1748736000},
}

// tariffDayEntry is one sample day entry: a duration, randomization 0 and
// None (CommodityTariffSamples.h:47-123, :227-263).
func tariffDayEntry(id uint32, start, duration uint16) ct.DayEntryStruct {
	return ct.DayEntryStruct{
		DayEntryId: id, StartTime: start, Duration: ptr(duration),
		RandomizationOffset: ptr(int16(0)), RandomizationType: ptr(ct.DayEntryRandomizationTypeNone),
	}
}

// tariffSampleComponent is one sample tariff component: a Standard price,
// no friendly credit, auxiliary load 1 Off, a Low peak of 1, a Contract
// power threshold (CommodityTariffSamples.h:143-177, :278-329).
func tariffSampleComponent(id uint32, price int64, level int16, power int64, threshold spec.Nullable[int64], label string) ct.TariffComponentStruct {
	return ct.TariffComponentStruct{
		TariffComponentId: id,
		Price:             ptr(spec.ValueOf(ct.TariffPriceStruct{PriceType: ct.TariffPriceTypeStandard, Price: &price, PriceLevel: &level})),
		FriendlyCredit:    ptr(false),
		AuxiliaryLoad:     &ct.AuxiliaryLoadSwitchSettingsStruct{Number: 1, RequiredState: ct.AuxiliaryLoadSettingOff},
		PeakPeriod:        &ct.PeakPeriodStruct{Severity: ct.PeakPeriodSeverityLow, PeakPeriod: 1},
		// PowerThreshold and ApparentPowerThreshold are a choice of one,
		// "O.b" (chip's sample sets both).
		PowerThreshold: &ct.PowerThresholdStruct{
			PowerThreshold: &power, PowerThresholdSource: spec.ValueOf(ct.PowerThresholdSourceContract),
		},
		Threshold: threshold,
		Label:     ptr(spec.ValueOf(label)),
		Predicted: ptr(false),
	}
}

func tariffSamplePeriod(label string, dayEntries []uint32, components ...uint32) ct.TariffPeriodStruct {
	return ct.TariffPeriodStruct{Label: spec.ValueOf(label), DayEntryIds: dayEntries, TariffComponentIds: components}
}

// tariffSampleHead is what both presets share: kWh, StartDate 0,
// DefaultRandomizationOffset 0 and Type None (CommodityTariffSamples.h:
// 376-379, :397-400).
func tariffSampleHead() ct.Patch {
	return ct.Patch{
		TariffUnit: ptr(spec.ValueOf(ct.TariffUnitKWh)), StartDate: ptr(spec.ValueOf(uint32(0))),
		DefaultRandomizationOffset: ptr(spec.ValueOf(int16(0))), DefaultRandomizationType: ptr(spec.ValueOf(ct.DayEntryRandomizationTypeNone)),
	}
}

// tariffSample1 is Sample1 (CommodityTariffSamples.h:29-209): two day
// patterns, Sunday-Tuesday-Thursday-Saturday and Monday-Wednesday-Friday,
// one Holiday, two components without thresholds, five periods.
func tariffSample1() ct.Patch {
	t := tariffSampleHead()
	t.TariffInfo = new(spec.ValueOf(ct.TariffInformationStruct{ // CommodityTariffSamples.h:33-40
		TariffLabel: spec.ValueOf("Full Tariff One"), ProviderName: spec.ValueOf("Default Provider"),
		Currency:  ptr(spec.ValueOf(ct.Currency{Currency: 120, DecimalPoints: 0})),
		BlockMode: spec.ValueOf(ct.BlockModeNoBlock),
	}))
	t.DayEntries = new(spec.ValueOf([]ct.DayEntryStruct{ // CommodityTariffSamples.h:47-123
		tariffDayEntry(10, 0, 240), tariffDayEntry(11, 240, 240), tariffDayEntry(12, 480, 240), tariffDayEntry(13, 720, 240),
		tariffDayEntry(14, 960, 240), tariffDayEntry(15, 1200, 240), tariffDayEntry(16, 1440, 60),
		tariffDayEntry(20, 0, 240), tariffDayEntry(21, 240, 240), tariffDayEntry(22, 480, 240), tariffDayEntry(23, 720, 240),
		tariffDayEntry(24, 960, 240), tariffDayEntry(25, 1200, 240), tariffDayEntry(26, 1440, 60),
		tariffDayEntry(30, 0, 1500),
	}))
	t.DayPatterns = new(spec.ValueOf([]ct.DayPatternStruct{ // CommodityTariffSamples.h:126-131
		{DayPatternId: 0, DaysOfWeek: 0x55, DayEntryIds: []uint32{10, 11, 12, 13, 14, 15, 16}},
		{DayPatternId: 1, DaysOfWeek: 0x2A, DayEntryIds: []uint32{20, 21, 22, 23, 24, 25, 26}},
	}))
	t.CalendarPeriods = new(spec.ValueOf([]ct.CalendarPeriodStruct{{StartDate: spec.ValueOf(uint32(0)), DayPatternIds: []uint32{0, 1}}})) // CommodityTariffSamples.h:136-137
	t.IndividualDays = new(spec.ValueOf([]ct.DayStruct{{Date: 1745427104, DayType: ct.DayTypeHoliday, DayEntryIds: []uint32{30}}}))       // CommodityTariffSamples.h:139-141
	t.TariffComponents = new(spec.ValueOf([]ct.TariffComponentStruct{                                                                     // CommodityTariffSamples.h:143-178
		tariffSampleComponent(10, 15, 1, 2400000, spec.NullOf[int64](), "Tariff Component 1"),
		tariffSampleComponent(20, 20, 0, 4800000, spec.NullOf[int64](), "Tariff Component 2"),
	}))
	t.TariffPeriods = new(spec.ValueOf([]ct.TariffPeriodStruct{ // CommodityTariffSamples.h:180-207
		tariffSamplePeriod("Period 1", []uint32{10, 14, 21, 25}, 10),
		tariffSamplePeriod("Period 2", []uint32{11, 15, 22, 26}, 20),
		tariffSamplePeriod("Period 3", []uint32{12, 16, 23}, 10),
		tariffSamplePeriod("Period 4", []uint32{13, 20, 24}, 20),
		tariffSamplePeriod("Period 5", []uint32{30}, 10),
	}))
	return t
}

// tariffSample2 is Sample2 (CommodityTariffSamples.h:211-352): one pattern
// for every day, three components with thresholds under BlockMode
// Combined, three periods, no individual days.
func tariffSample2() ct.Patch {
	t := tariffSampleHead()
	t.TariffInfo = new(spec.ValueOf(ct.TariffInformationStruct{ // CommodityTariffSamples.h:215-222
		TariffLabel: spec.ValueOf("Full Tariff Two"), ProviderName: spec.ValueOf("Example Provider"),
		Currency:  ptr(spec.ValueOf(ct.Currency{Currency: 200, DecimalPoints: 1})),
		BlockMode: spec.ValueOf(ct.BlockModeCombined),
	}))
	t.DayEntries = new(spec.ValueOf([]ct.DayEntryStruct{ // CommodityTariffSamples.h:227-263
		tariffDayEntry(10, 0, 240), tariffDayEntry(11, 240, 240), tariffDayEntry(12, 480, 240), tariffDayEntry(13, 720, 240),
		tariffDayEntry(14, 960, 240), tariffDayEntry(15, 1200, 240), tariffDayEntry(16, 1440, 60),
	}))
	t.DayPatterns = new(spec.ValueOf([]ct.DayPatternStruct{{DayPatternId: 0, DaysOfWeek: 0x7F, DayEntryIds: []uint32{10, 11, 12, 13, 14, 15, 16}}})) // CommodityTariffSamples.h:266-268
	t.CalendarPeriods = new(spec.ValueOf([]ct.CalendarPeriodStruct{{StartDate: spec.ValueOf(uint32(0)), DayPatternIds: []uint32{0}}}))               // CommodityTariffSamples.h:273-275
	third := tariffSampleComponent(30, 50, 0, 3200000, spec.ValueOf(int64(320)), "Tariff Component 3")                                               // CommodityTariffSamples.h:313-329
	third.FriendlyCredit, third.Predicted = ptr(true), ptr(true)
	t.TariffComponents = new(spec.ValueOf([]ct.TariffComponentStruct{ // CommodityTariffSamples.h:278-330
		tariffSampleComponent(10, 15, 1, 2400000, spec.ValueOf(int64(120)), "Tariff Component 1"),
		tariffSampleComponent(20, 20, 0, 4800000, spec.ValueOf(int64(240)), "Tariff Component 2"),
		third,
	}))
	t.TariffPeriods = new(spec.ValueOf([]ct.TariffPeriodStruct{ // CommodityTariffSamples.h:332-350
		tariffSamplePeriod("Period 1", []uint32{10, 13, 16}, 10),
		tariffSamplePeriod("Period 2", []uint32{11, 14}, 20),
		tariffSamplePeriod("Period 3", []uint32{12, 15}, 30),
	}))
	return t
}

// --- the ElectricalMeter -----------------------------------------------------

// demoElectricalMeter is the ElectricalMeter device: ElectricalPowerMeasurement
// and ElectricalEnergyMeasurement with the charger's unobserved readings
// (electricalDeclarations) and CommodityMetering with the energy-gateway
// app's test data. Every CommodityMetering attribute starts null
// (CommodityMeteringCluster.h:72-75 at 043d5633), so the first
// AttributesValueUpdate changes all four (TC_COMMTR_3_1.py steps 9-12).
// The EnergyReporting triggers start and stop fake readings on the two
// measurement clusters (fakeReadings).
type demoElectricalMeter struct {
	name string

	// readings are the fake readings the EnergyReporting triggers drive,
	// one per measurement endpoint (the meter's and its sensor part's),
	// set once by device under mu; each locks itself.
	readings []*fakeReadings

	// The trigger file's TestDataManager (commodity-metering/src/
	// CommodityMeteringEventTriggers.cpp:65-259): whether it has read the
	// instance (mInstance), and its TariffUnit, which UpdAttrs toggles.
	mu       sync.Mutex
	metering *commtr.Server
	saved    bool
	unit     *commtr.TariffUnitEnum
}

func newDemoElectricalMeter(name string) *demoElectricalMeter {
	return &demoElectricalMeter{name: name}
}

// meteredQuantitySamples are MeteredQuantitySamples (CommodityMeteringEventTriggers.cpp:
// 32-61): each entry's Quantity is the length of its component id array.
// Sample2's third entry takes TariffComponents3 with the length of
// TariffComponents2 (:57), so its ids are 2031 and 2032 beside Quantity 3.
var meteredQuantitySamples = [2][]commtr.MeteredQuantityStruct{
	{
		{TariffComponentIds: []uint32{1011, 1012}, Quantity: 2},
		{TariffComponentIds: []uint32{1021, 1022, 1023}, Quantity: 3},
	},
	{
		{TariffComponentIds: []uint32{2011}, Quantity: 1},
		{TariffComponentIds: []uint32{2021, 2023}, Quantity: 2},
		{TariffComponentIds: []uint32{2031, 2032}, Quantity: 3},
	},
}

// meteringCleared sets the four CommodityMetering attributes to null.
var meteringCleared = commtr.Patch{
	MeteredQuantity: new(spec.NullOf[[]commtr.MeteredQuantityStruct]()), MeteredQuantityTimestamp: new(spec.NullOf[uint32]()),
	TariffUnit: new(spec.NullOf[commtr.TariffUnitEnum]()), MaximumMeteredQuantities: new(spec.NullOf[uint16]()),
}

// update is TestDataManager::Update (CommodityMeteringEventTriggers.cpp:244-252): save the attributes on
// the first update (SaveAttributes, :166-174), then UpdAttrs (:195-238) —
// the timestamp is now, the tariff unit toggles kWh/kVAh (starting kVAh
// from null), the sample is the first for kVAh and the second for kWh, and
// MaximumMeteredQuantities is its length. The app ignores the setters'
// results.
func (m *demoElectricalMeter) update(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.metering == nil {
		return
	}
	if !m.saved {
		m.saved, m.unit = true, m.metering.Get(ctx).TariffUnit
	}
	ts := matterEpochNow()
	unit := commtr.TariffUnitKVAh
	if m.unit != nil && *m.unit == commtr.TariffUnitKVAh {
		unit = commtr.TariffUnitKWh
	}
	m.unit = &unit
	sample := meteredQuantitySamples[0]
	if unit == commtr.TariffUnitKWh {
		sample = meteredQuantitySamples[1]
	}
	// MaximumMeteredQuantities first: MeteredQuantity is constrained by it
	// ("max maximumMeteredQuantities"), as the app's setters run in that
	// order.
	maximum := uint16(len(sample)) //nolint:gosec // two or three
	m.log(m.metering.Set(ctx, commtr.Patch{MaximumMeteredQuantities: new(spec.ValueOf(maximum))}))
	m.log(m.metering.Set(ctx, commtr.Patch{MeteredQuantity: new(spec.ValueOf(sample)), MeteredQuantityTimestamp: new(spec.ValueOf(ts)), TariffUnit: new(spec.ValueOf(unit))}))
}

// clear is TestDataManager::Clear (CommodityMeteringEventTriggers.cpp:254-258): ClearAttributes nulls the
// saved values before RestoreAttributes writes them, so every attribute
// becomes null; the saved state stays (mInstance is not reset).
func (m *demoElectricalMeter) clear(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.metering == nil {
		return
	}
	m.unit = nil
	m.log(m.metering.Set(ctx, meteringCleared))
}

func (m *demoElectricalMeter) log(err error) {
	if err != nil {
		slog.Warn("meter.metering", slog.String("device", m.name), slog.Any("err", err))
	}
}

// testEventTrigger handles the CommodityMetering triggers as
// HandleCommodityMeteringTestEventTrigger does (CommodityMeteringEventTriggers.cpp:264-283), the endpoint
// bits cleared, and offers the EnergyReporting triggers to the fake
// readings of the meter's two measurement endpoints (fakeReadingsTrigger).
func (m *demoElectricalMeter) testEventTrigger(ctx context.Context, trigger uint64) bool {
	switch trigger & smokeTriggerMask {
	case triggerMeteringAttributesUpdate, triggerMeteringAttributesClear:
		m.mu.Lock()
		built := m.metering != nil
		m.mu.Unlock()
		if !built {
			// Not built — withheld by --spec-level: no such device, so not
			// handled, as the tariff answers unbuilt.
			return false
		}
		if trigger&smokeTriggerMask == triggerMeteringAttributesUpdate {
			m.update(ctx)
		} else {
			m.clear(ctx)
		}
	default:
		return m.fakeReadingsTrigger(ctx, trigger)
	}
	return true
}

// fakeReadingsEndpointMask cuts the endpoint out of a trigger code; the
// readings are started on every endpoint if that leaves 0.
// Mirrors matter.js support/chip-testing/src/cluster/FakeElectricalReadingsHandler.ts:13-14
// at effbe2151 (TRIGGER_ENDPOINT_MASK).
const fakeReadingsEndpointMask = contract.TestEventTriggerEndpointMask

// What the start triggers simulate: a 1 kW consumer with a reading each 2 s,
// or a 3 kW generator with one each 5 s. Mirrors matter.js
// FakeElectricalReadingsHandler.ts:35-53 at effbe2151 (LOAD_1KW,
// GENERATOR_3KW).
var (
	fakeLoad1kW = fakeLoad{
		power: 1_000_000, powerRandomness: 20_000, voltage: 230_000, voltageRandomness: 1_000,
		current: 4_348, currentRandomness: 500, interval: 2 * time.Second,
	}
	fakeGenerator3kW = fakeLoad{
		power: -3_000_000, powerRandomness: 20_000, voltage: 230_000, voltageRandomness: 1_000,
		current: -13_043, currentRandomness: 500, interval: 5 * time.Second,
	}
)

// fakeReadingsTrigger is each measurement endpoint's
// handleTestEventTrigger: a trigger whose endpoint bits name another
// endpoint is not this endpoint's; the three EnergyReporting codes stop,
// start the load or start the generator; any other code is not handled.
// Mirrors matter.js FakeElectricalReadingsHandler.ts:67-87 at effbe2151
// (handleTestEventTrigger), the codes :16-19. Endpoint bits of 0 reach
// both of the meter's measurement endpoints — a divergence, see the branch.
func (m *demoElectricalMeter) fakeReadingsTrigger(ctx context.Context, trigger uint64) bool {
	code := trigger &^ fakeReadingsEndpointMask
	if code != triggerFakeReadingsStop && code != triggerFakeReadingsLoadStart && code != triggerFakeReadingsGenStart {
		return false
	}
	endpoint := datatype.EndpointNumber((trigger & fakeReadingsEndpointMask) >> 32) //nolint:gosec // the 16 endpoint bits
	m.mu.Lock()
	readings := m.readings
	m.mu.Unlock()
	handled := false
	for _, r := range readings {
		// Divergence: with endpoint bits 0 every one of the meter's measurement
		// endpoints (the meter's and its ElectricalSensor part's) takes the
		// trigger. matter.js's dispatcher stops at the first endpoint whose
		// handler accepts
		// (support/chip-testing/src/cluster/TestGeneralDiagnosticsServer.ts:28
		// at effbe2151, !handled), chip's delegate at the first handler
		// (src/app/TestEventTriggerDelegate.h:78-85 at 043d5633), whose
		// energy-management app reads on the fixed endpoint 1
		// (EnergyReportingEventTriggers.cpp:38, :52). The two endpoints are
		// one meter's, and the CSA cases trigger with endpoint bits 0
		// whichever endpoint they read.
		if endpoint != 0 && !r.at(endpoint) {
			continue
		}
		handled = true
		switch code {
		case triggerFakeReadingsStop:
			r.stop()
		case triggerFakeReadingsLoadStart:
			r.start(ctx, fakeLoad1kW)
		case triggerFakeReadingsGenStart:
			r.start(ctx, fakeGenerator3kW)
		}
	}
	return handled
}

// device builds the grid meter. ElectricalMeter requires an
// ElectricalSensor device type, min 1 (matter.js
// packages/model/src/standard/elements/electrical-meter.element.ts:21):
// the meter's sensor is a part, as the charger's is (fleet_evse.go).
func (m *demoElectricalMeter) device(ctx context.Context, opts device.Options) (*device.ElectricalMeter, error) {
	meter, err := device.NewElectricalMeter(ctx, opts, append(electricalDeclarations(), commtr.Declare{})...)
	if err != nil {
		return withheldOr(meter, err)
	}
	sensor, err := device.NewElectricalSensor(ctx, partOf(opts, "demo:electricalmeter:sensor"), electricalSensorDeclarations()...)
	if err != nil {
		return nil, err
	}
	if err := meter.AddPart(sensor.Device); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.metering = meter.CommodityMetering()
	m.mu.Unlock()
	// The fake readings land on both endpoints that carry the measurement
	// clusters: the meter's, which TC-EEM-2.2 and TC-EPM-2.2 read, and its
	// sensor part's (chip's app has the one electrical-sensor endpoint 1,
	// EnergyReportingEventTriggers.cpp:38).
	m.mu.Lock()
	m.readings = []*fakeReadings{
		{target: measurementTarget{endpoint: meter.EndpointNumber, power: meter.ElectricalPowerMeasurement(), energy: meter.ElectricalEnergyMeasurement()}},
		{target: measurementTarget{endpoint: sensor.EndpointNumber, power: sensor.ElectricalPowerMeasurement(), energy: sensor.ElectricalEnergyMeasurement()}},
	}
	m.mu.Unlock()
	return meter, nil
}

// --- the EnergyReporting fake readings ---------------------------------------

// fakeLoadSteps is how many values a reading steps through, from the base
// minus the randomness to the base plus it. Mirrors matter.js
// FakeElectricalReadingsHandler.ts:21-22 at effbe2151 (STEP_COUNT).
const fakeLoadSteps = 9

// fakeLoad is one start trigger's load: the base power, voltage and
// current with their randomness, and the reading interval. A positive
// power is a load (imported energy), a negative one a generator (exported
// energy). Mirrors matter.js FakeElectricalReadingsHandler.ts:24-33 at
// effbe2151 (FakeLoad).
type fakeLoad struct {
	power, voltage, current                               int64 // mW, mV, mA
	powerRandomness, voltageRandomness, currentRandomness int64 // mW, mV, mA
	interval                                              time.Duration
}

// measurementTarget is one endpoint's two measurement servers and its
// endpoint number (device.Device.EndpointNumber; false before the node
// assembled it).
type measurementTarget struct {
	endpoint func() (datatype.EndpointNumber, bool)
	power    *epmdef.Server
	energy   *eemdef.Server
}

// fakeReadings is matter.js's FakeElectricalReadingsHandler on one endpoint
// (support/chip-testing/src/cluster/FakeElectricalReadingsHandler.ts:55-165 at
// effbe2151): start stops a running load, resets the energy totals and reads
// at once, then every interval; stop ends the readings and the last ones stay.
// The values go round in nine steps about the base, which makes every reading
// a change, unlike a random one (FakeElectricalReadingsHandler.ts:61-62); the
// step runs on across starts (Internal.step,
// FakeElectricalReadingsHandler.ts:156, is not reset by #start,
// FakeElectricalReadingsHandler.ts:89-100).
type fakeReadings struct {
	mu     sync.Mutex
	target measurementTarget
	load   fakeLoad
	loaded bool
	// step is the next reading's step, 0 to fakeLoadSteps-1.
	step    int64
	running bool
	timer   func()
	// gen counts starts and stops, so a reading a stopped or restarted
	// run's timer still delivers is dropped.
	gen uint64
	// The energy totals in mWh (cumulativeImportedMwh/ExportedMwh).
	imported, exported int64
	// schedule arms the next reading and returns its cancel; time.AfterFunc
	// unless a test replaces it.
	schedule func(d time.Duration, fn func()) (cancel func())
}

// afterFunc is fakeReadings' default schedule.
func afterFunc(d time.Duration, fn func()) func() {
	t := time.AfterFunc(d, fn)
	return func() { t.Stop() }
}

// at reports whether the readings are endpoint n's.
func (r *fakeReadings) at(n datatype.EndpointNumber) bool {
	got, ok := r.target.endpoint()
	return ok && got == n
}

// start is #start (FakeElectricalReadingsHandler.ts:89-100 at effbe2151):
// stop, take the load, reset the totals, read at once and then every
// interval.
func (r *fakeReadings) start(ctx context.Context, load fakeLoad) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelLocked()
	r.load, r.loaded, r.running = load, true, true
	r.imported, r.exported = 0, 0
	r.readLocked(ctx)
}

// stop is #stop (FakeElectricalReadingsHandler.ts:102-105): no further reading; the readings stay.
func (r *fakeReadings) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancelLocked()
	r.running = false
}

func (r *fakeReadings) cancelLocked() {
	r.gen++
	if r.timer != nil {
		r.timer()
		r.timer = nil
	}
}

// stepped is the reading at the current step: base + ⌊step × 2 ×
// randomness / 8⌋ − randomness, from base − randomness at step 0 to base +
// randomness at step 8 (FakeElectricalReadingsHandler.ts:114-115).
func (r *fakeReadings) stepped(base, randomness int64) int64 {
	return base + r.step*2*randomness/(fakeLoadSteps-1) - randomness
}

// readLocked is #read (FakeElectricalReadingsHandler.ts:107-150): the stepped power, voltage and current,
// then the next step; the energy of the interval at that power,
// ⌊|power| × interval / 3600⌋ mWh, imported for a positive power and
// exported otherwise, added to the totals; ActivePower, Voltage and
// ActiveCurrent set; the measurement set (snapshot); then the next
// reading armed, as the periodic timer of :97-99 runs it.
func (r *fakeReadings) readLocked(ctx context.Context) {
	if !r.running || !r.loaded {
		return
	}
	power := r.stepped(r.load.power, r.load.powerRandomness)
	voltage := r.stepped(r.load.voltage, r.load.voltageRandomness)
	current := r.stepped(r.load.current, r.load.currentRandomness)
	r.step = (r.step + 1) % fakeLoadSteps

	abs := power
	if abs < 0 {
		abs = -abs
	}
	period := abs * int64(r.load.interval/time.Second) / 3600
	if power > 0 {
		r.imported += period
	} else {
		r.exported += period
	}

	if err := r.target.power.Set(ctx, epmdef.Patch{ActivePower: new(spec.ValueOf(power)), Voltage: new(spec.ValueOf(voltage)), ActiveCurrent: new(spec.ValueOf(current))}); err != nil {
		slog.Warn("meter.fakereadings", slog.String("cluster", "power"), slog.Any("err", err))
	}
	r.snapshot(ctx, matterEpochNow())

	gen := r.gen
	schedule := r.schedule
	if schedule == nil {
		schedule = afterFunc
	}
	r.timer = schedule(r.load.interval, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.gen == gen {
			r.readLocked(ctx)
		}
	})
}

// snapshot is the reading's setMeasurement call (FakeElectricalReadingsHandler.ts:140-149) on the meter's
// feature set: the meter declares ImportedEnergy and CumulativeEnergy
// only (electricalDeclarations; the narrower set is the daemon's
// composition), so of the cumulative and periodic, imported and exported measurements only the cumulative
// imported one has an attribute. As matter.js's setMeasurement, every reading sets it with its end
// timestamp and emits a CumulativeEnergyMeasured event with it
// (packages/node/src/behaviors/electrical-energy-measurement/ElectricalEnergyMeasurementServer.ts:44-63
// at effbe2151), a generator's reading included, whose imported total stays 0. The end timestamp is
// Matter epoch seconds, the attribute's epoch-s type.
func (r *fakeReadings) snapshot(ctx context.Context, now uint32) {
	imported := eemdef.EnergyMeasurementStruct{Energy: r.imported, EndTimestamp: &now}
	if err := r.target.energy.Set(ctx, eemdef.Patch{CumulativeEnergyImported: new(spec.ValueOf(imported))}); err != nil {
		slog.Warn("meter.fakereadings", slog.String("cluster", "energy"), slog.Any("err", err))
		return
	}
	// Before the meter is mounted the event has no log to go to
	// (specserver.ErrNotMounted); a reading is not worth a warning then.
	if err := r.target.energy.RecordCumulativeEnergyMeasured(ctx, eemdef.CumulativeEnergyMeasuredEvent{EnergyImported: &imported}); err != nil && !errors.Is(err, specserver.ErrNotMounted) {
		slog.Warn("meter.fakereadings", slog.String("event", "CumulativeEnergyMeasured"), slog.Any("err", err))
	}
}

// --- the electrical readings -------------------------------------------------

// Accuracy bounds: one range over the whole int64 domain the cluster
// allows (-2^62 to 2^62) with FixedMax 1, as cluster/measurement's
// elPwrAccuracy has it. Matter requires AccuracyRanges to hold at least
// one entry (ElectricalPowerMeasurement.Accuracy,
// MeasurementAccuracyStruct, min 1).
const (
	accuracyMin int64 = -(1 << 62)
	accuracyMax int64 = 1 << 62
)

// electricalDeclarations are an electrical sensor's two measurement
// clusters as the charger's app has them without an observed reading:
// ElectricalPowerMeasurement on AC with ActivePower, Voltage, ActiveCurrent
// and Frequency null, and ElectricalEnergyMeasurement with imported,
// cumulative energy null.
//
// ElectricalPowerMeasurement's Accuracy holds one entry per measurement
// type the daemon serves — the three the fake readings set
// (fakeReadings.readLocked: Voltage, ActiveCurrent, ActivePower), in
// MeasurementType order — and NumberOfMeasurementTypes is the list's
// length, the rule cluster/measurement's elPwrAccuracy follows and
// docs/guides/embed-in-a-daemon.md states. Frequency is declared but
// never set, so it carries no entry.
func electricalDeclarations() []device.Declaration {
	fixed := uint64(1)
	mode := epmdef.PowerModeAc
	entry := func(t epmdef.MeasurementTypeEnum) epmdef.MeasurementAccuracyStruct {
		return epmdef.MeasurementAccuracyStruct{
			MeasurementType: t, Measured: true,
			MinMeasuredValue: accuracyMin, MaxMeasuredValue: accuracyMax,
			AccuracyRanges: []epmdef.MeasurementAccuracyRangeStruct{{RangeMin: accuracyMin, RangeMax: accuracyMax, FixedMax: &fixed}},
		}
	}
	power := []epmdef.MeasurementAccuracyStruct{
		entry(epmdef.MeasurementTypeVoltage),
		entry(epmdef.MeasurementTypeActiveCurrent),
		entry(epmdef.MeasurementTypeActivePower),
	}
	types := uint8(len(power)) //nolint:gosec // G115: three entries
	energyAccuracy := eemdef.MeasurementAccuracyStruct{
		MeasurementType: eemdef.MeasurementTypeElectricalEnergy, Measured: true,
		MinMeasuredValue: accuracyMin, MaxMeasuredValue: accuracyMax,
		AccuracyRanges: []eemdef.MeasurementAccuracyRangeStruct{{RangeMin: accuracyMin, RangeMax: accuracyMax, FixedMax: &fixed}},
	}
	return []device.Declaration{
		epmdef.Declare{
			Features: epmdef.FeatureAlternatingCurrent,
			Initial: epmdef.Patch{
				PowerMode: &mode, NumberOfMeasurementTypes: &types, Accuracy: &power,
				ActivePower: new(spec.NullOf[int64]()), Voltage: new(spec.NullOf[int64]()),
				ActiveCurrent: new(spec.NullOf[int64]()), Frequency: new(spec.NullOf[int64]()),
			},
		},
		eemdef.Declare{
			Features: eemdef.FeatureImportedEnergy | eemdef.FeatureCumulativeEnergy,
			Initial:  eemdef.Patch{Accuracy: &energyAccuracy, CumulativeEnergyImported: new(spec.NullOf[eemdef.EnergyMeasurementStruct]())},
		},
	}
}

// electricalSensorDeclarations are an ElectricalSensor's: the two
// measurement clusters and PowerTopology on a node.
func electricalSensorDeclarations() []device.Declaration {
	return append(electricalDeclarations(), ptdef.Declare{Features: ptdef.FeatureNodeTopology})
}
