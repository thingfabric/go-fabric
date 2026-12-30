// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2024 Project CHIP Authors, Apache-2.0.

// Structure: parallel to examples/evse-app/evse-common/src/EVSEManufacturerImpl.cpp (connectedhomeip) — pin lifts are followed function by function.

package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/energy"
	"thingfabric.dev/go-fabric/cluster/spec"
	dem "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagement"
	demmdef "thingfabric.dev/go-fabric/cluster/spec/deviceenergymanagementmode"
	evse "thingfabric.dev/go-fabric/cluster/spec/energyevse"
	evsemdef "thingfabric.dev/go-fabric/cluster/spec/energyevsemode"
	psdef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/surface"
)

// --- device: an EV charger ---------------------------------------------------
//
// demoEvse is a port of connectedhomeip's EVSE app
// (examples/evse-app/evse-common), made at 6170af84 and cited at the
// harness pin 043d5633, the device the EEVSE, EEVSEM, DEM and DEMM
// certification cases run against, transcribed onto this module's servers: the
// EnergyEvse state machine is the server's (cluster/energy/evse.go); what stays
// here is the app's configuration, its charging-schedule computation
// (EVSEManufacturerImpl.cpp) and its test event triggers
// (EnergyEvseEventTriggers.cpp;
// examples/energy-management/energy-management-triggers/DEMTestEventTriggers.cpp).
// The app at the pin also sets 32 A hardware limits and a 20 A circuit capacity
// when it starts (EVSEManufacturerImpl.cpp:86-98); here they are 0 until the
// basic-functionality trigger.
//
// chip's app serves everything on one endpoint (evse-app.zap: endpoint 1
// carries EnergyEvse, EnergyEvseMode, DeviceEnergyManagement(Mode),
// PowerSource, the electrical measurement clusters and PowerTopology).
// EnergyEvse (0x050C) lists PowerSource, DeviceEnergyManagement and
// ElectricalSensor as device types it requires (parity/schema.json), so
// here each is a part of the charger's endpoint.

// Device types (parity/schema.json).
const (
	deviceTypeEnergyEvse             uint16 = 0x050C
	deviceTypeDeviceEnergyManagement uint16 = 0x050D
	deviceTypeElectricalSensor       uint16 = 0x0510
)

// conditionControllableEsa is the DeviceEnergyManagement condition under
// which DeviceEnergyManagementMode is mandatory ("ControllableEsa, O").
const conditionControllableEsa = "ControllableEsa"

// EnergyEvseMode's modes (examples/evse-app/evse-common/include/
// energy-evse-modes.h:31-63).
const (
	evseModeManual                    uint8 = 0
	evseModeTimeOfUse                 uint8 = 1
	evseModeSolarCharging             uint8 = 2
	evseModeTimeOfUseAndSolarCharging uint8 = 3
)

// DeviceEnergyManagementMode's modes (examples/energy-management/
// device-energy-management/include/device-energy-management-modes.h:31-72).
const (
	demModeNoOptimization             uint8 = 0
	demModeDeviceOnlyOptimization     uint8 = 1
	demModeDeviceAndLocalOptimization uint8 = 2
	demModeDeviceAndGridOptimization  uint8 = 3
	demModeAllOptimization            uint8 = 4
)

// The EnergyEvse test event triggers (src/app/clusters/energy-evse-server/
// EnergyEvseTestEventTriggerHandler.h:44-82); the handler clears the
// endpoint bits first (EnergyEvseTestEventTriggerHandler.h:95), the mask the SmokeCoAlarm triggers use here.
const (
	triggerEvseBasicFunctionality      = energy.TriggerEvseBasicFunctionality
	triggerEvseBasicFunctionalityClear = energy.TriggerEvseBasicFunctionalityClear
	triggerEvsePluggedIn               = energy.TriggerEvseEVPluggedIn
	triggerEvsePluggedInClear          = energy.TriggerEvseEVPluggedInClear
	triggerEvseChargeDemand            = energy.TriggerEvseEVChargeDemand
	triggerEvseChargeDemandClear       = energy.TriggerEvseEVChargeDemandClear
	triggerEvseTimeOfUseMode           = energy.TriggerEvseEVTimeOfUseMode
	triggerEvseGroundFault             = energy.TriggerEvseGroundFault
	triggerEvseOverTemperatureFault    = energy.TriggerEvseOverTemperatureFault
	triggerEvseFaultClear              = energy.TriggerEvseFaultClear
	triggerEvseDiagnosticsComplete     = energy.TriggerEvseDiagnosticsComplete
	triggerEvseTimeOfUseModeClear      = energy.TriggerEvseEVTimeOfUseModeClear
	triggerEvseSetSoCLow               = energy.TriggerEvseSetSoCLow
	triggerEvseSetSoCHigh              = energy.TriggerEvseSetSoCHigh
	triggerEvseSetSoCClear             = energy.TriggerEvseSetSoCClear
	triggerEvseSetVehicleID            = energy.TriggerEvseSetVehicleID
	triggerEvseTriggerRFID             = energy.TriggerEvseTriggerRFID
)

// The DeviceEnergyManagement test event triggers (connectedhomeip
// DeviceEnergyManagementTestEventTriggerHandler.h:43-83).
const (
	triggerDemPowerAdjustment                = energy.TriggerDemPowerAdjustment
	triggerDemPowerAdjustmentClear           = energy.TriggerDemPowerAdjustmentClear
	triggerDemUserOptOutLocalOptimization    = energy.TriggerDemUserOptOutLocalOptimization
	triggerDemUserOptOutGridOptimization     = energy.TriggerDemUserOptOutGridOptimization
	triggerDemUserOptOutClearAll             = energy.TriggerDemUserOptOutClearAll
	triggerDemStartTimeAdjustment            = energy.TriggerDemStartTimeAdjustment
	triggerDemStartTimeAdjustmentClear       = energy.TriggerDemStartTimeAdjustmentClear
	triggerDemPausable                       = energy.TriggerDemPausable
	triggerDemPausableNextSlot               = energy.TriggerDemPausableNextSlot
	triggerDemPausableClear                  = energy.TriggerDemPausableClear
	triggerDemForecastAdjustment             = energy.TriggerDemForecastAdjustment
	triggerDemForecastAdjustmentNextSlot     = energy.TriggerDemForecastAdjustmentNextSlot
	triggerDemForecastAdjustmentClear        = energy.TriggerDemForecastAdjustmentClear
	triggerDemConstraintBasedAdjustment      = energy.TriggerDemConstraintBasedAdjustment
	triggerDemConstraintBasedAdjustmentClear = energy.TriggerDemConstraintBasedAdjustmentClear
	triggerDemForecast                       = energy.TriggerDemForecast
	triggerDemForecastClear                  = energy.TriggerDemForecastClear
	triggerDemPowerRangeAdjustment           = energy.TriggerDemPowerRangeAdjustment
	triggerDemPowerRangeAdjustmentClear      = energy.TriggerDemPowerRangeAdjustmentClear
)

// kMaxRequiredEnergy_mWh (EVSEManufacturerImpl.cpp:49): 1000 MWh.
const evseMaxRequiredEnergy int64 = 1000000000000

// evseTriggerSave is EVSETestEventSaveData (EnergyEvseEventTriggers.cpp:
// 29-39).
type evseTriggerSave struct {
	maxHwCharge, maxHwDischarge, circuit, userMax, cable int64
	hwBasic, hwPluggedIn, hwDemand                       evse.StateEnum
}

// demoEvse is the charger. Its EnergyEvse is the module's state machine
// with the app as its host (energy.EvseHost), mounted as the declaration's
// HostServer: the cluster's delegate model is not in the declarations yet.
// The mode cluster, the DeviceEnergyManagement part, the PowerSource and
// the ElectricalSensor are declared.
type demoEvse struct {
	version surface.Version
	name    string
	now     func() time.Time

	once     sync.Once
	evse     *energy.EvseServer
	dem      *demoDem
	power    *device.PowerSource
	saved    evseTriggerSave
	triggers sync.Mutex
}

var (
	_ energy.EvseHost      = (*demoEvse)(nil)
	_ evsemdef.ModeChanger = (*demoEvse)(nil)
)

func newDemoEvse(v surface.Version, name string) *demoEvse {
	return &demoEvse{version: v, name: name, now: time.Now}
}

func (e *demoEvse) build() {
	e.once.Do(func() {
		// The app's EnergyEvse: PREF, RFID, SOC, PNC and V2X, the three
		// optional attributes and StartDiagnostics (EnergyEvseMain.cpp:
		// 106-114).
		srv, err := energy.NewEnergyEvse(energy.EvseConfig{
			Version: matterProfile(e.version),
			Features: evse.FeatureChargingPreferences | evse.FeatureRfid | evse.FeatureSoCReporting |
				evse.FeaturePlugAndCharge | evse.FeatureV2X,
			UserMaximumChargeCurrent: true, RandomizationDelayWindow: true, ApproximateEvEfficiency: true,
			StartDiagnostics: true,
			Host:             e,
			Clock:            nowClock{now: e.now},
		})
		if err != nil {
			panic(fmt.Sprintf("evse EnergyEvse: %v", err))
		}
		e.evse = srv
		e.dem = newDemoDem(e.name, demFeatures)
	})
}

// nowClock is a [clock.Clock] whose Now is the charger's own reading; its
// timers run on the system clock.
type nowClock struct {
	clock.System
	now func() time.Time
}

// Now is the charger's reading.
func (c nowClock) Now() time.Time { return c.now() }

// device builds the charger with its parts: PowerSource,
// DeviceEnergyManagement (stating ControllableEsa, so
// DeviceEnergyManagementMode is mounted) and the ElectricalSensor. The
// app's four EnergyEvseMode modes; the zap file sets no CurrentMode, the
// first is taken.
func (e *demoEvse) device(ctx context.Context, opts device.Options) (*device.EnergyEvse, error) {
	e.build() //nolint:contextcheck // assembly: the charger's constructor reads no request
	mode := func(label string, m uint8, tags ...evsemdef.ModeTag) evsemdef.ModeOptionStruct {
		o := evsemdef.ModeOptionStruct{Label: label, Mode: m}
		for _, t := range tags {
			o.ModeTags = append(o.ModeTags, evsemdef.ModeTagStruct{Value: t})
		}
		return o
	}
	modes := []evsemdef.ModeOptionStruct{
		mode("Manual", evseModeManual, evsemdef.ModeTagManual),
		mode("Auto-scheduled", evseModeTimeOfUse, evsemdef.ModeTagTimeOfUse),
		mode("Solar", evseModeSolarCharging, evsemdef.ModeTagSolarCharging),
		mode("Auto-scheduled with Solar charging", evseModeTimeOfUseAndSolarCharging, evsemdef.ModeTagTimeOfUse, evsemdef.ModeTagSolarCharging),
	}
	current := evseModeManual
	charger, err := device.NewEnergyEvse(ctx, opts,
		evse.Declare{HostServer: e.evse},
		evsemdef.Declare{ModeChanger: e, Initial: evsemdef.Patch{SupportedModes: &modes, CurrentMode: &current}})
	if err != nil {
		return nil, err
	}
	power, err := device.NewPowerSource(ctx, partOf(opts, "demo:evse:power"), wiredPowerSource())
	if err != nil {
		return nil, err
	}
	esa, err := e.dem.device(ctx, partOf(opts, "demo:evse:dem", conditionControllableEsa))
	if err != nil {
		return nil, err
	}
	meter, err := device.NewElectricalSensor(ctx, partOf(opts, "demo:evse:meter"), electricalSensorDeclarations()...)
	if err != nil {
		return nil, err
	}
	for _, p := range []*device.Device{power.Device, esa.Device, meter.Device} {
		if err := charger.AddPart(p); err != nil {
			return nil, err
		}
	}
	e.power = power
	return charger, nil
}

// ChangeToMode implements [evsemdef.ModeChanger]: every supported mode is
// taken (energy-evse-mode.cpp:37-40).
func (e *demoEvse) ChangeToMode(_ context.Context, newMode uint8) (status evsemdef.ModeChangeStatus, text string, err error) {
	slog.Info("evse.mode", slog.String("device", e.name), slog.Int("mode", int(newMode)))
	return evsemdef.ModeChangeStatusSuccess, "", nil
}

// EvseEnergyMeter implements [energy.EvseHost]: the app's meter readings
// stay 0 (EVSEManufacturerImpl.cpp:515-525; EVSEManufacturerImpl.h:
// 208-209 never move).
func (e *demoEvse) EvseEnergyMeter(context.Context, bool) int64 { return 0 }

// EvseChanged implements [energy.EvseHost]: the app recomputes the
// charging schedule on a state, current-limit or preferences change
// (EVSEManufacturerImpl.cpp:495-535).
func (e *demoEvse) EvseChanged(ctx context.Context, change energy.EvseChange) {
	switch change {
	case energy.EvseStateChanged, energy.EvseChargeCurrentChanged, energy.EvseChargingPreferencesChanged:
		e.computeChargingSchedule(ctx)
	case energy.EvseDischargeCurrentChanged:
	}
}

// computeChargingSchedule is ComputeChargingSchedule
// (EVSEManufacturerImpl.cpp:345-433): with the EV plugged in and charging
// enabled, the next target — today's after now, else tomorrow's earliest —
// sets NextChargeTargetTime, and the energy it needs NextChargeStartTime.
func (e *demoEvse) computeChargingSchedule(ctx context.Context) {
	now := e.now()
	local := now.Local()
	dayMap := uint8(1) << uint(local.Weekday())            // GetLocalDayOfWeekNow (EnergyTimeUtils.cpp:73-86)
	minutesNow := uint16(local.Hour()*60 + local.Minute()) //nolint:gosec // < 1440; GetMinutesPastMidnight (EnergyTimeUtils.cpp:94-113)
	nowEpoch := matterEpochAt(now)
	var sched energy.ChargeSchedule
	if e.evse.IsPluggedIn() && e.evse.SupplyState() == evse.SupplyStateChargingEnabled { // EVSEManufacturerImpl.cpp:385
		var (
			minutes uint16
			soc     *uint8
			added   *int64
			found   bool
		)
		searchDay := uint32(0)
		for searchDay < 2 { // EVSEManufacturerImpl.cpp:388-408
			minutes, soc, added, found = e.findNextTarget(dayMap, minutesNow, searchDay != 0)
			if found {
				break
			}
			searchDay++
			dayMap = (dayMap << 1) & 0x7F
			if dayMap == 0 {
				dayMap = uint8(evse.TargetDayOfWeekSunday)
			}
		}
		if found { // EVSEManufacturerImpl.cpp:410-423
			target := ((nowEpoch / 60) + uint32(minutes) + searchDay*1440 - uint32(minutesNow)) * 60
			sched.TargetTime = &target
			sched.StartTime = e.startTime(target, nowEpoch, e.requiredEnergy(&soc, &added))
		}
		sched.TargetSoC, sched.RequiredEnergy = soc, added // EVSEManufacturerImpl.cpp:427-430
	}
	if err := e.evse.SetChargeSchedule(ctx, sched); err != nil {
		slog.Warn("evse.schedule", slog.String("device", e.name), slog.Any("err", err))
	}
}

// findNextTarget is FindNextTarget (EVSEManufacturerImpl.cpp:139-204):
// the earliest target of the first schedule holding a day of dayMap,
// skipping targets before now unless allowPast.
func (e *demoEvse) findNextTarget(dayMap uint8, minutesNow uint16, allowPast bool) (minutes uint16, soc *uint8, added *int64, found bool) {
	best := uint16(24 * 60)
	for _, sch := range e.evse.Targets() {
		if uint8(sch.DayOfWeekForSequence)&dayMap != 0 {
			for _, t := range sch.ChargingTargets {
				if t.TargetTimeMinutesPastMidnight < minutesNow && !allowPast {
					continue
				}
				if t.TargetTimeMinutesPastMidnight < best {
					found, best = true, t.TargetTimeMinutesPastMidnight
					minutes, soc, added = t.TargetTimeMinutesPastMidnight, t.TargetSoC, t.AddedEnergy
				}
			}
		}
		if found {
			break
		}
	}
	return minutes, soc, added, found
}

// requiredEnergy is DetermineRequiredEnergy (EVSEManufacturerImpl.cpp:
// 213-281), which always succeeds; it clears the target field the
// computation did not use.
func (e *demoEvse) requiredEnergy(soc **uint8, added **int64) int64 {
	if *soc != nil {
		if e.evse.HasFeature(evse.FeatureSoCReporting) {
			vehicle, capacity := e.evse.StateOfCharge(), e.evse.BatteryCapacity()
			if vehicle != nil && capacity != nil { // EVSEManufacturerImpl.cpp:227-240
				*added = nil
				return max(0, (int64(**soc)-int64(*vehicle))*(*capacity)/100)
			}
		} else { // EVSEManufacturerImpl.cpp:244-258
			return evseMaxRequiredEnergy
		}
	}
	if *added == nil { // EVSEManufacturerImpl.cpp:263-271
		return evseMaxRequiredEnergy
	}
	*soc = nil // EVSEManufacturerImpl.cpp:273-278
	return **added
}

// startTime is ComputeStartTime (EVSEManufacturerImpl.cpp:287-339): the
// charging time at the present power, plus 15 minutes, before the target;
// not before now.
func (e *demoEvse) startTime(target, now uint32, required int64) *uint32 {
	if required == 0 {
		return nil
	}
	powerW := uint32((e.evse.NominalMainsVoltage() * e.evse.MaximumChargeCurrent()) / 1000000) //nolint:gosec // as chip's static_cast
	if powerW == 0 {
		return nil
	}
	duration := uint32((uint64(required) * 36) / (uint64(powerW) * 10)) //nolint:gosec // as chip's static_cast
	duration += 15 * 60
	start := target - duration
	if start < now {
		start = now
	}
	return &start
}

// testEventTrigger handles the EVSE and DEM triggers as the app does
// (EnergyEvseEventTriggers.cpp:196-275; DEMTestEventTriggers.cpp:366-463);
// false for a trigger that is not one of them.
func (e *demoEvse) testEventTrigger(ctx context.Context, trigger uint64) bool { //nolint:funlen // a flat dispatch table: one case per trigger
	e.build() //nolint:contextcheck // assembly: the charger's constructor reads no request
	e.triggers.Lock()
	defer e.triggers.Unlock()
	trigger &= smokeTriggerMask
	if trigger>>48 == 0x0098 {
		return e.dem.testEventTrigger(ctx, trigger)
	}
	if trigger>>48 != 0x0099 {
		return false
	}
	s := e.evse
	logged := func(err error) {
		if err != nil {
			slog.Warn("evse.trigger", slog.String("device", e.name), slog.Any("err", err))
		}
	}
	switch trigger {
	case triggerEvseBasicFunctionality: // EnergyEvseEventTriggers.cpp:53-71
		e.saved.maxHwCharge, e.saved.maxHwDischarge = s.MaxHardwareChargeCurrent(), s.MaxHardwareDischargeCurrent()
		e.saved.circuit, e.saved.userMax, e.saved.hwBasic = s.CircuitCapacity(), s.UserMaximumChargeCurrent(), s.HardwareState()
		logged(s.SetMaxHardwareChargeCurrent(ctx, 32000))
		logged(s.SetMaxHardwareDischargeCurrent(ctx, 32000))
		logged(s.SetCircuitCapacity(ctx, 32000))
		logged(s.SetUserMaximumChargeCurrent(ctx, 32000))
		logged(s.SetHardwareState(ctx, evse.StateNotPluggedIn))
	case triggerEvseBasicFunctionalityClear: // EnergyEvseEventTriggers.cpp:72-83
		logged(s.SetMaxHardwareChargeCurrent(ctx, e.saved.maxHwCharge))
		logged(s.SetMaxHardwareDischargeCurrent(ctx, e.saved.maxHwDischarge))
		logged(s.SetCircuitCapacity(ctx, e.saved.circuit))
		logged(s.SetUserMaximumChargeCurrent(ctx, e.saved.userMax))
		logged(s.SetHardwareState(ctx, e.saved.hwBasic))
	case triggerEvsePluggedIn: // EnergyEvseEventTriggers.cpp:84-93
		e.saved.cable, e.saved.hwPluggedIn = s.CableAssemblyLimit(), s.HardwareState()
		logged(s.SetCableAssemblyLimit(ctx, 63000))
		logged(s.SetHardwareState(ctx, evse.StatePluggedInNoDemand))
	case triggerEvsePluggedInClear: // EnergyEvseEventTriggers.cpp:94-99
		logged(s.SetCableAssemblyLimit(ctx, e.saved.cable))
		logged(s.SetHardwareState(ctx, e.saved.hwPluggedIn))
	case triggerEvseChargeDemand: // EnergyEvseEventTriggers.cpp:101-107
		e.saved.hwDemand = s.HardwareState()
		logged(s.SetHardwareState(ctx, evse.StatePluggedInDemand))
	case triggerEvseChargeDemandClear: // EnergyEvseEventTriggers.cpp:108-113
		logged(s.SetHardwareState(ctx, e.saved.hwDemand))
	case triggerEvseTimeOfUseMode, triggerEvseTimeOfUseModeClear: // EnergyEvseEventTriggers.cpp:114-121, a TODO in chip
	case triggerEvseGroundFault: // EnergyEvseEventTriggers.cpp:122-127
		logged(s.SetFault(ctx, evse.FaultStateGroundFault))
	case triggerEvseOverTemperatureFault: // EnergyEvseEventTriggers.cpp:129-134
		logged(s.SetFault(ctx, evse.FaultStateOverTemperature))
	case triggerEvseFaultClear: // EnergyEvseEventTriggers.cpp:136-141
		logged(s.SetFault(ctx, evse.FaultStateNoError))
	case triggerEvseDiagnosticsComplete: // EnergyEvseEventTriggers.cpp:143-148
		logged(s.DiagnosticsComplete(ctx))
	case triggerEvseSetSoCLow, triggerEvseSetSoCHigh: // EnergyEvseEventTriggers.cpp:150-169: 20 % or 95 % of 70 kWh
		soc, capacity := uint8(20), int64(70000000)
		if trigger == triggerEvseSetSoCHigh {
			soc = 95
		}
		logged(s.SetStateOfCharge(ctx, &soc))
		logged(s.SetBatteryCapacity(ctx, &capacity))
	case triggerEvseSetSoCClear: // EnergyEvseEventTriggers.cpp:170-179
		logged(s.SetStateOfCharge(ctx, nil))
		logged(s.SetBatteryCapacity(ctx, nil))
	case triggerEvseSetVehicleID: // EnergyEvseEventTriggers.cpp:180-186
		logged(s.SetVehicleID(ctx, "Test-Vehicle-ID-012345789-ABCDEF"))
	case triggerEvseTriggerRFID: // EnergyEvseEventTriggers.cpp:187-194
		logged(s.ReportRFID(ctx, []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}))
	default:
		return false
	}
	return true
}

// --- the charger's DeviceEnergyManagement part ---------------------------------

// demFeatures are PA, PFR, STA, PAU, FA and CON: the app's default feature
// map (examples/evse-app/linux/main.cpp:60-62).
const demFeatures = dem.FeaturePowerAdjustment | dem.FeaturePowerForecastReporting | dem.FeatureStartTimeAdjustment |
	dem.FeaturePausable | dem.FeatureForecastAdjustment | dem.FeatureConstraintBasedAdjustment

// demoDem is a DeviceEnergyManagement endpoint: the cluster with the
// app's features and its mode cluster. The app's manufacturer hooks do
// nothing (EVSEManufacturerImpl.cpp:543-617) and report 300 mWh used
// (:538-541).
type demoDem struct {
	name     string
	features dem.Feature

	mu  sync.Mutex
	srv *dem.Server

	// The trigger file's statics (DEMTestEventTriggers.cpp:30-49).
	slots    [10]dem.SlotStruct
	forecast dem.ForecastStruct
	savedMin int64
	savedMax int64
	saved    bool
}

var (
	_ dem.DemManager      = (*demoDem)(nil)
	_ demmdef.ModeChanger = (*demoDem)(nil)
)

func newDemoDem(name string, features dem.Feature) *demoDem {
	return &demoDem{name: name, features: features}
}

// device builds the DeviceEnergyManagement endpoint: ESAState Online,
// ESAType EVSE, 1.2 kW to 7.6 kW (EVSEManufacturerImpl.cpp:73-78), and the
// five modes of device-energy-management-modes.h, starting without
// optimisation.
func (d *demoDem) device(ctx context.Context, opts device.Options) (*device.DeviceEnergyManagement, error) {
	esaType, state, minPower, maxPower := dem.ESATypeEvse, dem.ESAStateOnline, int64(1200000), int64(7600000)
	mode := func(label string, m uint8, tags ...demmdef.ModeTag) demmdef.ModeOptionStruct {
		o := demmdef.ModeOptionStruct{Label: label, Mode: m}
		for _, t := range tags {
			o.ModeTags = append(o.ModeTags, demmdef.ModeTagStruct{Value: t})
		}
		return o
	}
	modes := []demmdef.ModeOptionStruct{
		mode("No energy management (forecast only)", demModeNoOptimization, demmdef.ModeTagNoOptimization),
		mode("Device optimizes on its own", demModeDeviceOnlyOptimization, demmdef.ModeTagDeviceOptimization),
		mode("Optimized within building", demModeDeviceAndLocalOptimization, demmdef.ModeTagLocalOptimization, demmdef.ModeTagDeviceOptimization),
		mode("Optimized for grid", demModeDeviceAndGridOptimization, demmdef.ModeTagDeviceOptimization, demmdef.ModeTagGridOptimization),
		mode("Optimized for grid and building", demModeAllOptimization,
			demmdef.ModeTagLocalOptimization, demmdef.ModeTagDeviceOptimization, demmdef.ModeTagGridOptimization),
	}
	current := demModeNoOptimization
	dev, err := device.NewDeviceEnergyManagement(ctx, opts,
		dem.Declare{Features: d.features, DemManager: d, Initial: dem.Patch{
			EsaType: &esaType, EsaState: &state, AbsMinPower: &minPower, AbsMaxPower: &maxPower,
		}},
		demmdef.Declare{ModeChanger: d, Initial: demmdef.Patch{SupportedModes: &modes, CurrentMode: &current}})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.srv = dev.DeviceEnergyManagement()
	d.mu.Unlock()
	return dev, nil
}

// server is the built cluster server; nil before device.
func (d *demoDem) server() *dem.Server {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.srv
}

// ApproxEnergyDuringSession implements [dem.DemManager]
// (EVSEManufacturerImpl.cpp:538-541).
func (d *demoDem) ApproxEnergyDuringSession(_ context.Context) int64 { return 300 }

// PowerAdjust implements [dem.DemManager]: the app's hook does nothing.
func (d *demoDem) PowerAdjust(context.Context, int64, uint32, dem.AdjustmentCauseEnum) error {
	return nil
}

// PowerAdjustCompleted implements [dem.DemManager].
func (d *demoDem) PowerAdjustCompleted(_ context.Context) error { return nil }

// CancelPowerAdjust implements [dem.DemManager].
func (d *demoDem) CancelPowerAdjust(context.Context, dem.CauseEnum) error { return nil }

// StartTimeAdjust implements [dem.DemManager].
func (d *demoDem) StartTimeAdjust(context.Context, uint32, dem.AdjustmentCauseEnum) error {
	return nil
}

// Pause implements [dem.DemManager].
func (d *demoDem) Pause(context.Context, uint32, dem.AdjustmentCauseEnum) error { return nil }

// PauseCompleted implements [dem.DemManager].
func (d *demoDem) PauseCompleted(_ context.Context) error { return nil }

// CancelPause implements [dem.DemManager].
func (d *demoDem) CancelPause(context.Context, dem.CauseEnum) error { return nil }

// CancelRequest implements [dem.DemManager].
func (d *demoDem) CancelRequest(context.Context) error { return nil }

// ModifyForecast implements [dem.DemManager].
func (d *demoDem) ModifyForecast(context.Context, uint32, []dem.SlotAdjustmentStruct, dem.AdjustmentCauseEnum) error {
	return nil
}

// RequestConstraintBasedForecast implements [dem.DemManager].
func (d *demoDem) RequestConstraintBasedForecast(context.Context, []dem.ConstraintsStruct, dem.AdjustmentCauseEnum) error {
	return nil
}

// ChangeToMode implements [demmdef.ModeChanger]: every supported mode is
// taken (device-energy-management-mode.cpp:47-50).
func (d *demoDem) ChangeToMode(_ context.Context, newMode uint8) (status demmdef.ModeChangeStatus, text string, err error) {
	slog.Info("evse.dem.mode", slog.String("device", d.name), slog.Int("mode", int(newMode)))
	return demmdef.ModeChangeStatusSuccess, "", nil
}

// matterEpochNow is the host clock in Matter epoch seconds
// (clock.MatterTimeOf); 0 before the epoch.
func matterEpochNow() uint32 {
	s, _ := clock.MatterTimeOf(nil)()
	return s
}

// matterEpochAt is t in Matter epoch seconds, 0 before the epoch.
func matterEpochAt(t time.Time) uint32 {
	return uint32(max(t.Sub(matterEpoch)/time.Second, 0)) //nolint:gosec // a clock before 2136
}

// configureForecast is ConfigureForecast (DEMTestEventTriggers.cpp:51-135).
// The slots persist between calls as chip's static array does, and slot
// n's MinPauseDuration is twice slot n-1's SlotIsPausable (:114), as
// written there.
func (d *demoDem) configureForecast(ctx context.Context, numSlots int) {
	now := matterEpochNow()
	earliest, latest := spec.ValueOf(now), now*3
	f := &d.forecast
	f.StartTime, f.EarliestStartTime, f.EndTime, f.LatestEndTime = now+60, &earliest, now*3, &latest
	f.IsPausable, f.ActiveSlotNumber = true, spec.ValueOf(uint16(0))
	pfr, sfr := d.features&dem.FeaturePowerForecastReporting != 0, d.features&dem.FeatureStateForecastReporting != 0
	s0 := &d.slots[0]
	s0.MinDuration, s0.MaxDuration, s0.DefaultDuration, s0.ElapsedSlotTime, s0.RemainingSlotTime = 10, 20, 15, 0, 0
	s0.SlotIsPausable, s0.MinPauseDuration, s0.MaxPauseDuration = ptr(true), ptr(uint32(10)), ptr(uint32(60))
	if pfr {
		s0.NominalPower, s0.MinPower, s0.MaxPower = ptr(int64(2500000)), ptr(int64(1200000)), ptr(int64(7600000))
	}
	s0.NominalEnergy = ptr(int64(2000))
	if sfr {
		s0.ManufacturerEsaState = ptr(uint16(23))
	}
	for n := 1; n < numSlots; n++ {
		p, s := &d.slots[n-1], &d.slots[n]
		s.MinDuration, s.MaxDuration, s.DefaultDuration = 2*p.MinDuration, 2*p.MaxDuration, 2*p.DefaultDuration
		s.ElapsedSlotTime, s.RemainingSlotTime = 2*p.ElapsedSlotTime, 2*p.RemainingSlotTime
		s.SlotIsPausable = ptr(n&1 == 0)
		prevPausable := uint32(0)
		if p.SlotIsPausable != nil && *p.SlotIsPausable {
			prevPausable = 1
		}
		s.MinPauseDuration, s.MaxPauseDuration = ptr(2*prevPausable), ptr(2**p.MaxPauseDuration)
		if pfr {
			s.NominalPower, s.MinPower, s.MaxPower = ptr(*p.NominalPower), ptr(*p.MinPower), ptr(*p.MaxPower)
			s.NominalEnergy = ptr(2 * *p.NominalEnergy)
		}
		if sfr {
			s.ManufacturerEsaState = ptr(*p.ManufacturerEsaState + 1)
		}
	}
	f.Slots = append([]dem.SlotStruct(nil), d.slots[:numSlots]...)
	d.setForecast(ctx, f)
}

func ptr[T any](v T) *T { return &v }

// conform is a copy of a trigger's forecast held to the fields'
// conformance under the device's features, which the server holds every
// stored value to: chip's trigger file asks for PFR before the power fields
// and for SFR before the manufacturer state
// (DEMTestEventTriggers.cpp:90-102, :117-129) and fills the others whatever
// the features. EarliestStartTime and LatestEndTime are "STA" — a cleared one
// is null and the EndTime under STA, absent without; the pause fields "PAU",
// the power fields "PFR", the manufacturer state "SFR", the duration
// adjustments "FA" and the power adjustments "FA & PFR", which take
// ForecastAdjustment's values (DEMTestEventTriggers.cpp:261-275) on a slot that
// names none.
func (d *demoDem) conform(f dem.ForecastStruct) dem.ForecastStruct {
	f = f.Clone()
	has := func(feature dem.Feature) bool { return d.features&feature != 0 }
	sta, pau, pfr, sfr, fa := has(dem.FeatureStartTimeAdjustment), has(dem.FeaturePausable),
		has(dem.FeaturePowerForecastReporting), has(dem.FeatureStateForecastReporting), has(dem.FeatureForecastAdjustment)
	switch {
	case !sta:
		f.EarliestStartTime, f.LatestEndTime = nil, nil
	default:
		if f.EarliestStartTime == nil {
			f.EarliestStartTime = ptr(spec.NullOf[uint32]())
		}
		if f.LatestEndTime == nil {
			f.LatestEndTime = ptr(f.EndTime)
		}
	}
	if f.Slots == nil {
		f.Slots = []dem.SlotStruct{}
	}
	for i := range f.Slots {
		s := &f.Slots[i]
		if !pau {
			s.SlotIsPausable, s.MinPauseDuration, s.MaxPauseDuration = nil, nil, nil
		}
		if !pfr {
			s.NominalPower, s.MinPower, s.MaxPower, s.NominalEnergy = nil, nil, nil, nil
		}
		if !sfr {
			s.ManufacturerEsaState = nil
		}
		if !fa {
			s.MinDurationAdjustment, s.MaxDurationAdjustment = nil, nil
		} else if s.MinDurationAdjustment == nil || s.MaxDurationAdjustment == nil {
			s.MinDurationAdjustment, s.MaxDurationAdjustment = ptr(uint32(120)), ptr(uint32(240))
		}
		if !fa || !pfr {
			s.MinPowerAdjustment, s.MaxPowerAdjustment = nil, nil
		} else if s.MinPowerAdjustment == nil || s.MaxPowerAdjustment == nil {
			s.MinPowerAdjustment, s.MaxPowerAdjustment = ptr(int64(20)), ptr(int64(2000))
		}
	}
	return f
}

func (d *demoDem) setForecast(ctx context.Context, f *dem.ForecastStruct) {
	conformed := d.conform(*f)
	if err := d.srv.Set(ctx, dem.Patch{Forecast: new(spec.ValueOf(conformed))}); err != nil {
		slog.Warn("evse.dem.forecast", slog.String("device", d.name), slog.Any("err", err))
	}
}

// current is GetDEMDelegate()->GetForecast().Value(), copied into the
// trigger file's static; a null forecast leaves the static as it was.
func (d *demoDem) current(ctx context.Context) *dem.ForecastStruct {
	if f := d.srv.Get(ctx).Forecast; f != nil {
		d.forecast = *f
	}
	return &d.forecast
}

// setCapability is SetTestEventTrigger_PowerAdjustment and _ClearForecast
// (DEMTestEventTriggers.cpp:137-177). A device without the PowerAdjustment
// feature serves no PowerAdjustmentCapability and keeps none, as conform
// holds the forecast to the features.
func (d *demoDem) setCapability(ctx context.Context, minPower, maxPower int64, minDuration, maxDuration uint32) {
	if d.features&dem.FeaturePowerAdjustment == 0 {
		return
	}
	c := &dem.PowerAdjustCapabilityStruct{
		PowerAdjustCapability: spec.ValueOf([]dem.PowerAdjustStruct{{MinPower: minPower, MaxPower: maxPower, MinDuration: minDuration, MaxDuration: maxDuration}}),
		Cause:                 dem.PowerAdjustReasonNoAdjustment,
	}
	if err := d.srv.Set(ctx, dem.Patch{PowerAdjustmentCapability: new(spec.ValueOf(*c))}); err != nil {
		slog.Warn("evse.dem.capability", slog.String("device", d.name), slog.Any("err", err))
	}
}

func (d *demoDem) optOut(ctx context.Context, state dem.OptOutStateEnum) {
	if err := d.srv.Set(ctx, dem.Patch{OptOutState: &state}); err != nil {
		slog.Warn("evse.dem.optout", slog.String("device", d.name), slog.Any("err", err))
	}
}

// testEventTrigger is HandleDeviceEnergyManagementTestEventTrigger
// (DEMTestEventTriggers.cpp:366-463).
func (d *demoDem) testEventTrigger(ctx context.Context, trigger uint64) bool { //nolint:funlen // a flat dispatch table: one case per trigger
	if d.server() == nil {
		return false
	}
	switch trigger {
	case triggerDemPowerAdjustment: // DEMTestEventTriggers.cpp:137-155: 5 kW to 30 kW, 10 s to 60 s
		d.setCapability(ctx, 5000*1000, 30000*1000, 10, 60)
	case triggerDemPowerAdjustmentClear, triggerDemPausableClear, triggerDemForecastAdjustmentClear,
		triggerDemConstraintBasedAdjustmentClear: // DEMTestEventTriggers.cpp:157-177
		d.setCapability(ctx, 0, 0, 0, 0)
	case triggerDemUserOptOutLocalOptimization: // DEMTestEventTriggers.cpp:382-385
		d.optOut(ctx, dem.OptOutStateLocalOptOut)
	case triggerDemUserOptOutGridOptimization: // DEMTestEventTriggers.cpp:386-389
		d.optOut(ctx, dem.OptOutStateGridOptOut)
	case triggerDemUserOptOutClearAll: // DEMTestEventTriggers.cpp:390-393
		d.optOut(ctx, dem.OptOutStateNoOptOut)
	case triggerDemStartTimeAdjustment: // DEMTestEventTriggers.cpp:179-208
		d.configureForecast(ctx, 2)
		f := d.current(ctx)
		now := matterEpochNow()
		earliest, latest := spec.ValueOf(now-60), now*3+60
		f.StartTime, f.EarliestStartTime, f.EndTime, f.LatestEndTime = now, &earliest, now*3, &latest
		d.setForecast(ctx, f)
	case triggerDemStartTimeAdjustmentClear: // DEMTestEventTriggers.cpp:210-222
		f := d.current(ctx)
		f.StartTime, f.EndTime, f.EarliestStartTime, f.LatestEndTime = 0, 0, nil, nil
		d.setForecast(ctx, f)
	case triggerDemPausable, triggerDemForecast: // DEMTestEventTriggers.cpp:229-232, :243-246
		d.configureForecast(ctx, 2)
	case triggerDemPausableNextSlot: // DEMTestEventTriggers.cpp:234-241
		f := d.current(ctx)
		f.ActiveSlotNumber = spec.ValueOf(uint16(1))
		d.setForecast(ctx, f)
	case triggerDemForecastClear: // DEMTestEventTriggers.cpp:248-259: the static, not the current forecast
		f := &d.forecast
		f.StartTime, f.EndTime, f.EarliestStartTime, f.LatestEndTime = 0, 0, nil, nil
		f.IsPausable, f.ActiveSlotNumber, f.Slots = false, spec.NullOf[uint16](), nil
		d.setForecast(ctx, f)
	case triggerDemForecastAdjustment: // DEMTestEventTriggers.cpp:261-275
		d.configureForecast(ctx, 2)
		f := d.current(ctx)
		s0 := &d.slots[0]
		s0.MinPowerAdjustment, s0.MaxPowerAdjustment = ptr(int64(20)), ptr(int64(2000))
		s0.MinDurationAdjustment, s0.MaxDurationAdjustment = ptr(uint32(120)), ptr(uint32(240))
		f.Slots = append([]dem.SlotStruct(nil), d.slots[:2]...)
		d.setForecast(ctx, f)
	case triggerDemForecastAdjustmentNextSlot: // DEMTestEventTriggers.cpp:277-283
		f := d.current(ctx)
		if !f.ActiveSlotNumber.Null {
			f.ActiveSlotNumber = spec.ValueOf(f.ActiveSlotNumber.Value + 1)
		}
		d.setForecast(ctx, f)
	case triggerDemConstraintBasedAdjustment: // DEMTestEventTriggers.cpp:285-288
		d.configureForecast(ctx, 4)
	case triggerDemPowerRangeAdjustment: // DEMTestEventTriggers.cpp:290-329: AbsMinPower 1 kW, AbsMaxPower 7.6 kW
		if !d.saved {
			st := d.srv.Get(ctx)
			d.savedMin, d.savedMax, d.saved = st.AbsMinPower, st.AbsMaxPower, true
		}
		minPower, maxPower := int64(1000000), int64(7600000)
		_ = d.srv.Set(ctx, dem.Patch{AbsMinPower: &minPower, AbsMaxPower: &maxPower})
	case triggerDemPowerRangeAdjustmentClear: // DEMTestEventTriggers.cpp:331-364
		if d.saved {
			_ = d.srv.Set(ctx, dem.Patch{AbsMinPower: &d.savedMin, AbsMaxPower: &d.savedMax})
			d.saved = false
		}
	default:
		return false
	}
	return true
}

// --- the charger's PowerSource and ElectricalSensor parts ---------------------

// wiredPowerSource is the charger's mains supply, as the app sets it
// (EVSEManufacturerImpl.cpp:454-478): WIRED, Active, "Primary Mains
// Power", AC at 230 V and 32 A. Order is the zap file's empty default, 0.
// EndpointList names the part's own endpoint once the node has numbered
// it (powerSourceEndpointList), as the batteries' do.
func wiredPowerSource() device.Declaration {
	status, order, description := psdef.PowerSourceStatusActive, uint8(0), "Primary Mains Power"
	current, voltage, maximum := psdef.WiredCurrentTypeAc, uint32(230000), uint32(32000)
	return psdef.Declare{Features: psdef.FeatureWired, Initial: psdef.Patch{
		Status: &status, Order: &order, Description: &description, WiredCurrentType: &current,
		WiredNominalVoltage: &voltage, WiredMaximumCurrent: &maximum, EndpointList: &[]datatype.EndpointNumber{},
	}}
}
